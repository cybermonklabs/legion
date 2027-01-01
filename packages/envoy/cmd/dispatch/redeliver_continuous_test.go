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

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
		if code := redeliverWebhooks(t.Context(), args, envGetter(map[string]string{"DATABASE_URL": "postgres://dispatch@127.0.0.1:1/nonexistent"}), &out, nil); code != 2 || !strings.Contains(out.String(), refusal) {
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

var redeliverySweepLine = logLine("webhook redelivery sweep")

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestRedeliverWebhooksContinuousRecordsAGitHubLimitWhereTheServersSweepReadsIt(t *testing.T) {
	_, url := testnats.Start(t)
	database := storetest.Open(t)
	key, pemText := githubtest.Key(t)
	github := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.continuous", func(githubtest.Attempt) int { return http.StatusOK })
	github.Record(githubtest.Attempt{GUID: "guid-0", Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Hour))
	github.Limit(http.MethodPost, http.StatusForbidden, http.Header{"Retry-After": {"600"}})
	ctx, cancel := context.WithCancel(context.Background())
	var out, logged logtest.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))
	ended := make(chan int, 1)
	natsLog := envoybustest.Logger(t)
	go func() {
		ended <- redeliverWebhooks(ctx, []string{"--continuous"}, continuousSettings(t, url, database, pemText, github), &out, natsLog)
	}()
	testwait.Until(t, "the run to report the pass that GitHub limited", func() (string, bool) {
		lines := dispatchlog.ServerLines(logged.String())
		limited := slices.IndexFunc(lines, logLine("webhook redelivery rate-limited by GitHub").holds)
		return out.String() + logged.String(), limited >= 0 && slices.ContainsFunc(lines[limited:], redeliverySweepLine.holds)
	})
	cancel()
	if code := testwait.Receive(t, "the cancelled run to exit", ended); code != 1 {
		t.Errorf("the cancelled run: exit %d, want 1\n%s%s", code, out.String(), logged.String())
	}
	limits := ratelimit.New(database.Pool)
	if limit, found, err := limits.InForce(t.Context(), githubapp.AppScope); err != nil || !found {
		t.Errorf("the limit in the scope that the server's sweep reads: %+v, found %t, %v; want the one GitHub answered the run with\n%s%s", limit, found, err, out.String(), logged.String())
	}
	if limit, found, err := limits.InForce(t.Context(), githubapp.AppIDScope(4242)); err != nil || found {
		t.Errorf("the limit in the App ID's own scope: %+v, found %t, %v; want none", limit, found, err)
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
	run := func() (code int, written, log string) {
		var stdout, logged logtest.Buffer
		logtest.SetDefault(t, logging.NewCloudHandler(&logged))
		code = redeliverWebhooks(context.Background(), []string{"--continuous"}, settings, &stdout, envoybustest.Logger(t))
		return code, stdout.String(), logged.String()
	}

	if code, written, log := run(); code != 1 || len(github.Requests()) != 1 {
		t.Fatalf("the run that got SIGTERM at its first request: exit %d after %d requests, want 1 and 1\n%s%s", code, len(github.Requests()), written, log)
	}
	code, written, log := run()
	var passes []dispatchlog.Line
	for _, line := range dispatchlog.ServerLines(log) {
		if redeliverySweepLine.holds(line) {
			passes = append(passes, line)
		}
	}
	if code != 0 || written != "" || len(passes) != 1 || !logLine("webhook redelivery sweep", "complete", "true").holds(passes[0]) {
		t.Errorf("the next run: exit %d, want 0 after one complete pass, its line in the log and nothing on its outputs\n%s%s", code, written, log)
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
	client, err := envoybustest.Connect([]string{url}, append(redeliveryClient(func(string) (string, bool) { return "", false }), envoybustest.WithLogger(envoybustest.Logger(t)))...)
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
