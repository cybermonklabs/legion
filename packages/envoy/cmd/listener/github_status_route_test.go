package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
)

// The listener's GitHub route records a commit status only from the webhook of the App
// ENVOY_MERGE_WINDOW_APP_ID names (webhook.GitHubWebhook.MergeWindowAppID): a `status` delivery of
// that App's webhook goes onto pull request 7's record of its commit, delivered again until the
// listener's copy holds that record, and then a newer status of another App's webhook goes onto no
// record.
func TestTheGitHubRouteRecordsAStatusOnlyOfTheMergeWindowAppsWebhook(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	ctx := testwait.Context(t)
	ciStore, err := cistore.Open(ctx, client.Conn, logging.New("test"), cistore.WithReplicas(1), cistore.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ciStore.StopWatch)
	const (
		app   = "901"
		owner = "status-route-owner"
		sha   = "5a75e5a75e5a75e5a75e5a75e5a75e5a75e5a75e"
	)
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion", MergeWindowAppID: app},
		BodyBudget: bodybudget.DefaultBodyBudget,
	}, nil, nil, nil)
	gate := newStartingGate("webhook", logging.New("test"))
	openWebhooks(gate, hooks, client, nil, ciStore, nil, nil, nil)

	key := cistore.Key(owner, "widgets", "7", sha)
	if _, err := ciStore.Record(ctx, contracts.CIObservation{Owner: owner, Repo: "widgets", Number: "7", SHA: sha,
		CheckName: "build", CheckRunID: 4101, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-17T05:04:00Z"}); err != nil {
		t.Fatalf("record pull request 7's check run: %v", err)
	}
	js, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	bucket, err := js.KeyValue(ctx, bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	statuses := func(t *testing.T) map[string]cistore.Status {
		t.Helper()
		entry, err := bucket.Get(ctx, key)
		if err != nil {
			t.Fatalf("read pull request 7's record: %v", err)
		}
		var record cistore.State
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			t.Fatalf("decode pull request 7's record: %v", err)
		}
		return record.Statuses
	}
	post := func(t *testing.T, delivery, target string, id int, state, at string) {
		t.Helper()
		req := githubDelivery("status", delivery, fmt.Sprintf(`{
			"id": %d, "sha": %q, "context": "ci/preview", "state": %q, "created_at": %q,
			"target_url": "https://ci.example.com/%d", "branches": [{"name": "feature", "commit": {"sha": %q}}],
			"sender": {"login": "preview-bot[bot]", "id": 41, "type": "Bot"},
			"repository": {"name": "widgets", "owner": {"login": %q}, "full_name": "%s/widgets"}
		}`, id, sha, state, at, id, sha, owner, owner))
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", target)
		response := httptest.NewRecorder()
		gate.ServeHTTP(response, req.WithContext(ctx))
		if response.Code != http.StatusOK {
			t.Fatalf("the status delivery %s answered %d %q, want 200", delivery, response.Code, response.Body.String())
		}
	}

	testwait.Until(t, "a status of the merge window App's webhook on pull request 7's record", func() (cistore.Status, bool) {
		post(t, "d-app", app, 4021, "success", "2026-11-17T05:06:00Z")
		got := statuses(t)["ci/preview"]
		return got, got.State == "success" && got.ID == "4021"
	})
	post(t, "d-other-app", "902", 4022, "failure", "2026-11-17T05:07:00Z")
	if got := statuses(t)["ci/preview"]; got.State != "success" || got.ID != "4021" {
		t.Fatalf("a newer status of another App's webhook left pull request 7's record holding %+v, want the success 4021", statuses(t))
	}
}
