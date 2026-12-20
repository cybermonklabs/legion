package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// The listener's GitHub route records a commit status only from the webhook of the App
// ENVOY_MERGE_WINDOW_APP_ID names (webhook.GitHubWebhook.MergeWindowAppID): once the listener's
// copy holds pull request 7's record of a commit, a `status` delivery of another App's webhook goes
// onto no record, and one of that App's webhook goes onto pull request 7's.
func TestTheGitHubRouteRecordsAStatusOnlyOfTheMergeWindowAppsWebhook(t *testing.T) {
	client := setupPublishTestClient(t)
	ctx := testwait.Context(t)
	ciStore, err := cistore.Open(ctx, client.Conn, logging.New("test"), cistore.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ciStore.StopWatch)
	const (
		app = "901"
		sha = "0123456789abcdef0123456789abcdef01234567"
	)
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion", MergeWindowAppID: app},
		BodyBudget: webhook.DefaultBodyBudget,
	}, nil, nil)
	gate := newStartingGate("webhook", logging.New("test"))
	openWebhooks(gate, hooks, client, nil, ciStore)

	key := cistore.Key("acme", "widgets", "7", sha)
	if err := ciStore.Record(ctx, contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: sha,
		CheckName: "build", CheckRunID: 4101, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-17T05:04:00Z"}); err != nil {
		t.Fatalf("record pull request 7's check run: %v", err)
	}
	testwait.Until(t, "the CI store's copy to hold pull request 7's record", func() (int, bool) {
		records := ciStore.List()
		for _, st := range records {
			if cistore.Key(st.Owner, st.Repo, st.Number, st.SHA) == key {
				return len(records), true
			}
		}
		return len(records), false
	})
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
			"repository": {"name": "widgets", "owner": {"login": "acme"}, "full_name": "acme/widgets"}
		}`, id, sha, state, at, id, sha))
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", target)
		response := httptest.NewRecorder()
		gate.ServeHTTP(response, req.WithContext(ctx))
		if response.Code != http.StatusOK {
			t.Fatalf("the status delivery %s answered %d %q, want 200", delivery, response.Code, response.Body.String())
		}
	}

	post(t, "d-other-app", "902", 4020, "failure", "2026-11-17T05:05:00Z")
	if got := statuses(t); len(got) != 0 {
		t.Fatalf("a status of another App's webhook left pull request 7's record holding %+v, want no status", got)
	}
	post(t, "d-app", app, 4021, "success", "2026-11-17T05:06:00Z")
	if got := statuses(t)["ci/preview"]; got.State != "success" || got.ID != "4021" {
		t.Fatalf("a status of the merge window App's webhook left pull request 7's record holding %+v, want the success 4021", statuses(t))
	}
}
