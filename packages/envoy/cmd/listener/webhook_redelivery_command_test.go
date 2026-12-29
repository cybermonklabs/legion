package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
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

func tryRedeliveryDryRun(t *testing.T, env map[string]string) (int, string) {
	t.Helper()
	var output bytes.Buffer
	code := runRedeliverWebhooks(t.Context(), []string{"--since", "1h", "--dry-run"}, func(name string) string { return env[name] }, &output)
	return code, output.String()
}

func TestRedeliverWebhooksDryRunSelectsOnlyTheNamedHook(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.AnsweredOnTheWallClock(t)...)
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
		code := runRedeliverWebhooks(t.Context(), append([]string{"--since", "30m"}, args...), func(name string) string { return env[name] }, &output)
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
	env, webhook := redeliveryCommandEnvironment(t, url)
	now := time.Now()
	for i := range 100 {
		webhook.Record(githubtest.Attempt{GUID: fmt.Sprintf("guid-ok-%d", i), Event: "push"}, "", 7, http.StatusOK, now.Add(-2*time.Minute))
	}
	failed := webhook.Record(githubtest.Attempt{GUID: "guid-known-failure", Event: "push"}, "", 7, http.StatusServiceUnavailable, now.Add(-time.Minute))
	webhook.FailListingAfter(1, http.StatusInternalServerError)
	var output bytes.Buffer
	code := runRedeliverWebhooks(t.Context(), []string{"--since", "1h"}, func(name string) string { return env[name] }, &output)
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
	if code := runRedeliverWebhooks(t.Context(), []string{"--since", "1h"}, func(name string) string { return env[name] }, &output); code != 0 {
		t.Fatalf("live run returned %d, %q", code, output.String())
	}
	if _, err := state.Get("hold"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the successful live run left its expired hold: lookup returned %v", err)
	}
	if lists, posts := webhook.Listings(), webhook.Requests(); lists != 2 || len(posts) != 0 {
		t.Errorf("the preview and live run listed %d times and sent POSTs %v, want one listing each and no POST", lists, posts)
	}
}
