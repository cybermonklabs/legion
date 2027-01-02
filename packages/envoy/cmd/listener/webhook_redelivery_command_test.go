package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const commandTestClientID = "Iv1.listener-redelivery-command"

func redeliveryCommandEnvironment(t *testing.T, url string) (map[string]string, *githubtest.Webhook) {
	t.Helper()
	key, keyText := githubtest.Key(t)
	webhook := githubtest.NewWebhook(t, &key.PublicKey, commandTestClientID, nil)
	return map[string]string{
		"NATS_URLS":                  url,
		"XDG_CONFIG_HOME":            t.TempDir(),
		webhookRedeliveryEnv:         "on",
		webhookRedeliveryClientIDEnv: commandTestClientID,
		webhookRedeliveryKeyEnv:      keyText,
		webhookRedeliveryAPIBaseEnv:  webhook.URL(),
	}, webhook
}

func redeliveryCommandLookup(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, set := env[name]
		return value, set
	}
}

func tryRedeliveryDryRun(t *testing.T, env map[string]string) (int, string) {
	t.Helper()
	var output bytes.Buffer
	code := runRedeliverWebhooks(t.Context(), []string{"--since", "1h", "--dry-run"}, redeliveryCommandLookup(env), &output, bustest.Logger(t))
	return code, output.String()
}

func TestRedeliverWebhooksManualModesCheckDispatchAppHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args []string
	}{
		{"live", []string{"--since", "1h"}},
		{"dry_run", []string{"--since", "1h", "--dry-run"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			env, webhook := redeliveryCommandEnvironment(t, url)
			webhook.Record(githubtest.Attempt{GUID: "failed-delivery", Event: "push"}, "", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
			client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
			admitted := make(chan bus.DispatchRedeliveryRequest, 1)
			until := time.Now().Add(time.Hour)
			stop, err := bus.ServeDispatchRedelivery(t.Context(), client, func(_ context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
				select {
				case admitted <- request:
				default:
				}
				return bus.DispatchRedeliveryAnswer{Held: true, Wait: time.Hour, Until: until}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			if err := client.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			code := runRedeliverWebhooks(t.Context(), row.args, redeliveryCommandLookup(env), &output, bustest.Logger(t))
			if listed, posted := webhook.Listings(), webhook.Requests(); listed != 0 || len(posted) != 0 {
				t.Errorf("the held command sent %d GitHub listings and redelivery requests %v", listed, posted)
			}
			if code != 1 || !strings.Contains(output.String(), "rate_limited_until=") {
				t.Errorf("the held command returned %d, %q, want a rate-limit exit", code, output.String())
			}
			select {
			case request := <-admitted:
				if request.Operation != bus.RedeliveryAdmit || request.Hook != "" {
					t.Errorf("Dispatch received %+v, want admission for the default hook", request)
				}
			default:
				t.Error("Dispatch received no admission request")
			}
		})
	}
}

func TestRedeliverWebhooksReadsNATSURLsFromEnvoyJSON(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	env, webhook := redeliveryCommandEnvironment(t, url)
	delete(env, "NATS_URLS")
	configDir := filepath.Join(env["XDG_CONFIG_HOME"], "legion")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "envoy.json"), fmt.Appendf(nil, `{"envoy":{"enabled":false,"natsUrls":[%q]}}`, url), 0600); err != nil {
		t.Fatal(err)
	}
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	if code, output := tryRedeliveryDryRun(t, env); code != 0 || webhook.Listings() != 1 {
		t.Fatalf("dry run with envoy.json: exit %d, listings %d, output %q, want success and one listing", code, webhook.Listings(), output)
	}
}

// NATS_URLS is read as Dispatch's redeliver-webhooks read it (config.NATSURLs): each entry loses
// the spaces around its comma, and an empty entry is refused before the command lists anything.
func TestRedeliverWebhooksReadsNATSURLsAsDispatchDid(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	env, webhook := redeliveryCommandEnvironment(t, url)
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	env["NATS_URLS"] = " " + url + " , " + url
	if code, output := tryRedeliveryDryRun(t, env); code != 0 || webhook.Listings() != 1 {
		t.Fatalf("dry run with NATS_URLS %q: exit %d, listings %d, output %q, want success and one listing", env["NATS_URLS"], code, webhook.Listings(), output)
	}
	env["NATS_URLS"] = url + ","
	if code, output := tryRedeliveryDryRun(t, env); code != 1 || !strings.Contains(output, "NATS_URLS entry 2 of 2 is empty") || webhook.Listings() != 1 {
		t.Fatalf("dry run with NATS_URLS %q: exit %d, listings %d, output %q, want exit 1 naming the empty entry and no listing", env["NATS_URLS"], code, webhook.Listings(), output)
	}
}

func TestRedeliverWebhooksDryRunSelectsOnlyTheNamedHook(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	state, err := redeliver.OpenState(t.Context(), client.Connection(), client.JS(), 1)
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]natsgo.KeyValueEntry{}
	for key, guid := range map[string]string{"other-app.guid.guid-other": "guid-other", "guid.guid-app": "guid-app"} {
		value, err := json.Marshal(map[string]any{"attempts": 0, "refusals": 0, "delivery": map[string]any{
			"id": 7, "guid": guid, "delivered_at": time.Now().Add(-30 * time.Minute).UTC(), "redelivery": false,
			"status": "Invalid HTTP Response: 503", "status_code": 503, "event": "check_run", "action": "completed", "repository_id": 1,
		}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := state.Put(key, value); err != nil {
			t.Fatal(err)
		}
		before[key], err = state.Get(key)
		if err != nil {
			t.Fatal(err)
		}
	}
	env, webhook := redeliveryCommandEnvironment(t, url)
	env[webhookRedeliveryHookEnv] = "other-app"
	code, output := tryRedeliveryDryRun(t, env)
	if code != 0 || !strings.Contains(output, "guid-other") || strings.Contains(output, "guid-app") {
		t.Fatalf("dry run of other-app: exit %d, output %q, want guid-other alone", code, output)
	}
	if requested := webhook.Requests(); len(requested) != 0 {
		t.Fatalf("dry run sent redelivery requests %v", requested)
	}
	for key, entry := range before {
		after, err := state.Get(key)
		if err != nil || after.Revision() != entry.Revision() || !slices.Equal(after.Value(), entry.Value()) {
			t.Fatalf("dry run changed sweep record %s: %v", key, err)
		}
	}
}

func TestRedeliverWebhooksDryRunRefusesInvalidReplicaSettings(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	env, _ := redeliveryCommandEnvironment(t, url)
	for value, want := range map[string]string{"3": "ENVOY_NATS_REPLICAS=3: ", "6": `invalid ENVOY_NATS_REPLICAS "6"`} {
		env[bus.ReplicasEnvVar] = value
		code, output := tryRedeliveryDryRun(t, env)
		if code != 1 || !strings.Contains(output, want) {
			t.Errorf("dry run with %s=%s: exit %d, output %q, want exit 1 naming %q", bus.ReplicasEnvVar, value, code, output, want)
		}
	}
}

func TestRedeliverWebhooksRaisesAnR1RedeliveryBucketToTheReplicaSetting(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client := bustest.Client(t, cluster.URL(), bustest.AnsweredOnTheWallClock(t)...)
	conn := client.Connection()
	serveTestRedeliveryAdmission(t, conn)
	buckets, err := conn.JetStream(natsgo.MaxWait(bus.RequestTimeout))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := redeliver.OpenState(t.Context(), conn, buckets, 1); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitBucket(t, bus.WebhookRedeliveryBucket)
	js := cluster.JetStream(t)
	stream := "KV_" + bus.WebhookRedeliveryBucket
	if info := testnats.AwaitSettledStream(t, js, stream); testnats.Copies(info.Cluster) != 1 {
		t.Fatalf("the redelivery bucket has %d copies, want 1", testnats.Copies(info.Cluster))
	}
	env, _ := redeliveryCommandEnvironment(t, cluster.URL())
	env[bus.ReplicasEnvVar] = "3"
	if code, output := tryRedeliveryDryRun(t, env); code != 0 {
		t.Fatalf("dry run: exit %d, output %q", code, output)
	}
	if info := testnats.AwaitSettledStream(t, js, stream); info.Config.Replicas != 3 || testnats.Copies(info.Cluster) != 3 {
		t.Fatalf("the redelivery bucket has replicas %d with %d copies, want 3", info.Config.Replicas, testnats.Copies(info.Cluster))
	}
}

func TestRedeliverWebhooksConsidersAnOpenRetryOlderThanTheWindow(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	state, err := redeliver.OpenState(t.Context(), client.Connection(), client.JS(), 1)
	if err != nil {
		t.Fatal(err)
	}
	env, webhook := redeliveryCommandEnvironment(t, url)
	const guid = "guid-older-retry"
	const key = "guid." + guid
	now := time.Now()
	first := now.Add(-3 * time.Hour)
	last := now.Add(-2 * time.Hour)
	failed := webhook.Record(githubtest.Attempt{GUID: guid, Event: "push", Payload: []byte(`{}`)}, "", 7, http.StatusServiceUnavailable, first)
	value, err := json.Marshal(map[string]any{
		"attempts": 1, "last_attempt_at": last, "next_attempt_at": now.Add(-time.Hour), "awaiting": last,
		"delivery": map[string]any{"id": failed.ID, "guid": guid, "event": "push", "delivered_at": first, "status_code": 503},
	})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := state.Put(key, value)
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (int, string) {
		t.Helper()
		var output bytes.Buffer
		code := runRedeliverWebhooks(t.Context(), append([]string{"--since", "30m"}, args...), redeliveryCommandLookup(env), &output, bustest.Logger(t))
		return code, output.String()
	}
	if code, output := run("--dry-run"); code != 0 || !strings.Contains(output, "would-redeliver=1") {
		t.Errorf("the dry run of the older due record returned %d, %q, want would-redeliver=1", code, output)
	}
	if entry, err := state.Get(key); err != nil || entry.Revision() != revision {
		t.Fatalf("the dry run changed the older due record: %v", err)
	}
	if listed, requested := webhook.Listings(), webhook.Requests(); listed != 1 || len(requested) != 0 {
		t.Fatalf("after preview GitHub saw %d pages and redelivery requests %v, want one page and no redelivery", listed, requested)
	}
	if code, output := run(); code != 0 || !strings.Contains(output, "redelivered=1") {
		t.Errorf("the live run of the older due record returned %d, %q, want redelivered=1", code, output)
	}
	if listed, requested := webhook.Listings(), webhook.Requests(); listed != 2 || !slices.Equal(requested, []int64{failed.ID}) {
		t.Errorf("after the live run GitHub saw %d pages and redelivery requests %v, want two pages and %d", listed, requested, failed.ID)
	}
}

func TestRedeliverWebhooksRequestsAKnownFailureWhenTheNextPageFails(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	env, webhook := redeliveryCommandEnvironment(t, url)
	now := time.Now()
	for i := range 100 {
		webhook.Record(githubtest.Attempt{GUID: fmt.Sprintf("guid-ok-%d", i), Event: "push"}, "", 7, http.StatusOK, now.Add(-2*time.Minute))
	}
	failed := webhook.Record(githubtest.Attempt{GUID: "guid-known-failure", Event: "push"}, "", 7, http.StatusServiceUnavailable, now.Add(-time.Minute))
	webhook.FailListingAfter(1, http.StatusInternalServerError)
	var output bytes.Buffer
	code := runRedeliverWebhooks(t.Context(), []string{"--since", "1h"}, redeliveryCommandLookup(env), &output, bustest.Logger(t))
	if code != 1 || !strings.Contains(output.String(), "status 500") {
		t.Fatalf("failed second page returned %d, %q, want exit 1 with status 500", code, output.String())
	}
	if requested := webhook.Requests(); !slices.Equal(requested, []int64{failed.ID}) {
		t.Errorf("after the failed page GitHub got requests %v, want only %d", requested, failed.ID)
	}
}

func TestRedeliverWebhooksClearsAnExpiredHoldAfterALiveRun(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	state, err := redeliver.OpenState(t.Context(), client.Connection(), client.JS(), 1)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	value, err := json.Marshal(map[string]any{"strikes": 1, "until": now.Add(-time.Minute), "struck_at": now.Add(-2 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := state.Put("hold", value)
	if err != nil {
		t.Fatal(err)
	}
	env, webhook := redeliveryCommandEnvironment(t, url)
	if code, output := tryRedeliveryDryRun(t, env); code != 0 {
		t.Fatalf("dry run returned %d, %q", code, output)
	}
	if entry, err := state.Get("hold"); err != nil || entry.Revision() != revision {
		t.Fatalf("the dry run changed the expired hold: %v", err)
	}
	var output bytes.Buffer
	if code := runRedeliverWebhooks(t.Context(), []string{"--since", "1h"}, redeliveryCommandLookup(env), &output, bustest.Logger(t)); code != 0 {
		t.Fatalf("live run returned %d, %q", code, output.String())
	}
	if _, err := state.Get("hold"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the successful live run left its expired hold: lookup returned %v", err)
	}
	if lists, posts := webhook.Listings(), webhook.Requests(); lists != 2 || len(posts) != 0 {
		t.Errorf("the preview and live run listed %d times and sent POSTs %v, want one listing each and no POST", lists, posts)
	}
}

func TestRedeliverWebhooksRefusesExplicitlyBlankCredentials(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	for _, setting := range []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE", webhookRedeliveryKeyFileEnv} {
		t.Run(setting, func(t *testing.T) {
			for _, blank := range []string{"", " \t "} {
				env, webhook := redeliveryCommandEnvironment(t, url)
				env[setting] = blank
				code, output := tryRedeliveryDryRun(t, env)
				if code != 2 || !strings.Contains(output, setting+" is set but empty") {
					t.Errorf("explicit %q credential %s: exit %d, output %q, want a refusal naming the setting", blank, setting, code, output)
				}
				if listings := webhook.Listings(); listings != 0 {
					t.Errorf("blank credential %s leaked through to %d GitHub listings", setting, listings)
				}
			}
		})
	}
}

func TestRedeliverWebhooksRequiresAnAppBeforeOpeningConnections(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		missing []string
	}{
		{name: "neither setting", missing: []string{webhookRedeliveryClientIDEnv, webhookRedeliveryKeyEnv}},
		{name: "client ID alone", missing: []string{webhookRedeliveryKeyEnv}},
		{name: "private key alone", missing: []string{webhookRedeliveryClientIDEnv}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env, webhook := redeliveryCommandEnvironment(t, "nats://127.0.0.1:1")
			for _, name := range row.missing {
				delete(env, name)
			}
			code, output := tryRedeliveryDryRun(t, env)
			settings := strings.Fields(output)
			if code != 1 || !slices.Contains(settings, webhookRedeliveryClientIDEnv) ||
				!slices.Contains(settings, webhookRedeliveryKeyEnv) || !slices.Contains(settings, webhookRedeliveryKeyFileEnv) ||
				webhook.Listings() != 0 {
				t.Fatalf("redelivery without an App: exit %d, output %q, GitHub listings %d; want the client ID and both key settings", code, output, webhook.Listings())
			}
		})
	}
}

func TestRedeliverWebhooksStoresARateHoldOnlyForTheSelectedHook(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	env, webhook := redeliveryCommandEnvironment(t, url)
	env[webhookRedeliveryHookEnv] = "other-app"
	webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	if code, output := tryRedeliveryDryRun(t, env); code != 1 || !strings.Contains(output, "rate-limited") {
		t.Fatalf("preview of a rate-limited hook: exit %d, output %q", code, output)
	}
	state, err := redeliver.OpenState(t.Context(), client.Connection(), client.JS(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Get("other-app.hold"); err != nil {
		t.Errorf("the selected hook has no hold: %v", err)
	}
	if _, err := state.Get("hold"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the default hook's hold lookup returned %v, want no hold", err)
	}
}

func TestRedeliverWebhooksAcceptsDigitsButRefusesALeadingPlus(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
	serveTestRedeliveryAdmission(t, client.Connection())
	env, webhook := redeliveryCommandEnvironment(t, url)
	env[bus.ReplicasEnvVar] = " 01 "
	if code, output := tryRedeliveryDryRun(t, env); code != 0 || webhook.Listings() != 1 {
		t.Fatalf("replica count with digits and surrounding space: exit %d, output %q, listings %d", code, output, webhook.Listings())
	}
	env[bus.ReplicasEnvVar] = "+1"
	if code, output := tryRedeliveryDryRun(t, env); code != 1 || !strings.Contains(output, bus.ReplicasEnvVar) || webhook.Listings() != 1 {
		t.Fatalf("signed replica count: exit %d, output %q, listings %d, want a refusal before another listing", code, output, webhook.Listings())
	}
}

func TestRedeliverWebhooksReadsItsNATSSeedFileOnce(t *testing.T) {
	seed, public := testnats.User(t)
	url := testnats.StartNkeyAuthorized(t, public)
	env, webhook := redeliveryCommandEnvironment(t, url)
	file := filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	env["NATS_NKEY_SEED_FILE"] = file
	env["NATS_NKEY_SEED"] = seed
	if code, output := tryRedeliveryDryRun(t, env); code == 0 || !strings.Contains(output, "NATS_NKEY_SEED_FILE names a file that is empty") || strings.Contains(output, file) || webhook.Listings() != 0 {
		t.Fatalf("empty seed file: exit %d, output %q, GitHub listings %d, want a path-free refusal without falling back", code, output, webhook.Listings())
	}
	conn, err := testnats.ConnectSeed(t, url, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	serveTestRedeliveryAdmission(t, conn)

	fifo := filepath.Join(t.TempDir(), "seed.fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if r, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = r.Close()
		}
	})
	env["NATS_NKEY_SEED_FILE"] = fifo
	delete(env, "NATS_NKEY_SEED")
	writes := make(chan error, 1)
	go func() { writes <- os.WriteFile(fifo, []byte(seed+"\n"), 0600) }()
	type result struct {
		code   int
		output string
	}
	done := make(chan result, 1)
	go func() {
		code, output := tryRedeliveryDryRun(t, env)
		done <- result{code, output}
	}()
	answer := testwait.Receive(t, "the listener to finish after one read of the seed file", done)
	if err := testwait.Receive(t, "write the NATS seed", writes); err != nil {
		t.Fatal(err)
	}
	if answer.code != 0 || webhook.Listings() != 1 {
		t.Fatalf("single-read seed file: exit %d, output %q, listings %d, want success and one listing", answer.code, answer.output, webhook.Listings())
	}
}
