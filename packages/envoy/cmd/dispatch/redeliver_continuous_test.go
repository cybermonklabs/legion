package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRedeliverWebhooksRefusesAFlagItWouldNotObey(t *testing.T) {
	t.Parallel()
	for refusal, args := range map[string][]string{
		"--continuous takes neither --since": {"--continuous", "--since", "1h"},
		"nor --dry-run":                      {"--continuous", "--dry-run"},
		`unexpected argument "true"`:         {"--continuous", "true", "--dry-run"},
		`unexpected argument "false"`:        {"--since", "1h", "false", "--dry-run"},
	} {
		var out bytes.Buffer
		if code := redeliverWebhooks(t.Context(), args, envGetter(map[string]string{"DATABASE_URL": "postgres://dispatch@127.0.0.1:1/nonexistent"}), &out); code != 2 || !strings.Contains(out.String(), refusal) {
			t.Errorf("%q: exit %d, %q; want 2 and %q", args, code, out.String(), refusal)
		}
	}
}

func continuousSettings(t *testing.T, natsURL string, database *store.Store, pemText string, github *githubtest.Webhook) settingValues {
	t.Helper()
	return envGetter(map[string]string{
		"NATS_URLS": natsURL, "DATABASE_URL": database.Pool.Config().ConnString(), "XDG_CONFIG_HOME": t.TempDir(), "DISPATCH_PORT": "tcp://10.0.0.1:80",
		"DISPATCH_APP_CLIENT_ID": "Iv1.continuous", "DISPATCH_APP_ID": "4242", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": github.URL(),
	})
}

func TestRedeliverWebhooksContinuousRecordsAGitHubLimitWhereTheServersSweepReadsIt(t *testing.T) {
	t.Parallel()
	const address = "_INBOX.notifications."
	for place, hub := range testnats.StorePlaces(address + ">") {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			stores, url := hub(t)
			database := storetest.Open(t)
			key, pemText := githubtest.Key(t)
			github := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.continuous", func(githubtest.Attempt) int { return http.StatusOK })
			github.Record(githubtest.Attempt{GUID: "guid-0", Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour))
			github.Limit(http.MethodPost, http.StatusForbidden, http.Header{"Retry-After": {"600"}})
			creates := testnats.FollowConsumerCreates(t, testnats.Connect(t, stores), "KV_"+bus.WebhookRedeliveryBucket)
			ctx, cancel := context.WithCancel(context.Background())
			var out logtest.Buffer
			ended := make(chan int, 1)
			go func() {
				ended <- runSubcommand(ctx, []string{"redeliver-webhooks", "--continuous"}, continuousSettings(t, url, database, pemText, github), &out, &out)
			}()
			testwait.Until(t, "the run to report the pass that GitHub limited", func() (string, bool) {
				limited := strings.Index(out.String(), `msg="webhook redelivery rate-limited by GitHub"`)
				return out.String(), limited >= 0 && strings.Contains(out.String()[limited:], `msg="webhook redelivery sweep"`)
			})
			cancel()
			if code := testwait.Receive(t, "the cancelled run to exit", ended); code != 1 {
				t.Errorf("the cancelled run: exit %d, want 1\n%s", code, out.String())
			}
			scans := creates.Take(t)
			if len(scans) == 0 {
				t.Error("the run read its records without a scan")
			}
			for _, scan := range scans {
				if !strings.HasPrefix(scan.DeliverSubject, address) {
					t.Errorf("the run has its records sent to %q, want an address under %s", scan.DeliverSubject, address)
				}
			}
			limits := ratelimit.New(database.Pool)
			if limit, found, err := limits.InForce(t.Context(), githubapp.AppScope); err != nil || !found {
				t.Errorf("the limit in the scope that the server's sweep reads: %+v, found %t, %v; want the one GitHub answered the run with\n%s", limit, found, err, out.String())
			}
			if limit, found, err := limits.InForce(t.Context(), githubapp.AppIDScope(4242)); err != nil || found {
				t.Errorf("the limit in the App ID's own scope: %+v, found %t, %v; want none", limit, found, err)
			}
		})
	}
}

//nolint:paralleltest // it sends this process the SIGTERM the command must catch.
func TestRedeliverWebhooksContinuousEndsOnSIGTERMAndANewRunCompletes(t *testing.T) {
	_, url := testnats.Start(t)
	database := storetest.Open(t)
	key, pemText := githubtest.Key(t)
	terminate := true
	github := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.continuous", func(githubtest.Attempt) int {
		if terminate {
			terminate = false
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Errorf("send SIGTERM: %v", err)
			}
		}
		return http.StatusOK
	})
	var failed []int64
	for i := range 3 {
		failed = append(failed, github.Record(githubtest.Attempt{GUID: fmt.Sprintf("guid-%d", i), Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour)).ID)
	}
	settings := continuousSettings(t, url, database, pemText, github)
	run := func() (int, string) {
		var stdout, stderr logtest.Buffer
		code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--continuous"}, settings, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}

	if code, out := run(); code != 1 || len(github.Requests()) != 1 {
		t.Fatalf("the run that got SIGTERM at its first request: exit %d after %d requests, want 1 and 1\n%s", code, len(github.Requests()), out)
	}
	code, out := run()
	if code != 0 || strings.Count(out, `msg="webhook redelivery sweep"`) != 1 || !strings.Contains(out, "complete=true") {
		t.Errorf("the next run: exit %d, want 0 after one complete pass and its line\n%s", code, out)
	}
	asked := github.Requests()
	slices.Sort(asked)
	if !slices.Equal(slices.Compact(asked), failed) {
		t.Errorf("the two runs asked for %v, want each of %v", asked, failed)
	}
	var succeeded bool
	if err := database.Pool.QueryRow(t.Context(), `select succeeded from github_read_attempts where read = 'webhook_redelivery'`).Scan(&succeeded); err != nil || !succeeded {
		t.Errorf("the recorded GitHub read: succeeded %t, %v; want the complete pass recorded as a success", succeeded, err)
	}
}

func TestRedeliverUntilCompleteEndsOnceItsNATSConnectionIsClosedForGood(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	database := storetest.Open(t)
	key, pemText := githubtest.Key(t)
	client, err := bus.Connect([]string{url}, redeliveryClient(func(string) (string, bool) { return "", false })...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	conn := client.Conn
	github := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.continuous", func(githubtest.Attempt) int {
		conn.Close()
		return http.StatusOK
	})
	for i := range 2 {
		github.Record(githubtest.Attempt{GUID: fmt.Sprintf("guid-%d", i), Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour))
	}
	sweeper, err := webhookSweeper(client, database, &auth.AppConfig{ClientID: "Iv1.continuous", PEM: pemText}, github.URL(), 1, "", serverSweepAppID, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- redeliverUntilComplete(t.Context(), sweeper, database, conn) }()
	if err := testwait.Receive(t, "the run to end with its connection", ended); !errors.Is(err, errNATSClosed) {
		t.Errorf("the run answered %v, want %v", err, errNATSClosed)
	}
}
