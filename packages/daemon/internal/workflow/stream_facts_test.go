package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestStreamFactsApplyNothingYet(t *testing.T) {
	t.Parallel()
	const head = "stream-head"
	pool := migratedPool(t)
	openTree(t, pool)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Tree: parent, Parent: &parent, Project: "LEGION", Title: "child",
		Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "V"}, phase.Implementing)
	readAt := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-209", Base: "main",
		HeadSHA: head, HeadUpdatedAt: readAt.Add(-time.Hour), State: record.PullRequestOpen, Failing: []string{}, Generation: 1,
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, ReviewsRequested: new(1),
		HeadChecks: record.HeadChecksConcluded, EvidenceReadAt: readAt, StateReadAt: readAt})
	engine := testEngine(config.DesignGateRootIssues, nil)
	reads := make(chan PullRequestKey, 8)
	engine.cfg.ReadMergeState = func(read PullRequestKey) { reads <- read }
	publish := streamPublisher(t, pool, engine)

	before := snapshot(t, pool)
	if before.PR == nil || before.PR.HeadChecks != record.HeadChecksConcluded || before.PR.ReviewsRequested == nil ||
		*before.PR.ReviewsRequested != 1 || !before.PR.StateReadAt.Equal(readAt) {
		t.Fatalf("the seeded pull request = %s, want its read of %s with the checks concluded and one review request", pullRequestText(before), head)
	}
	for _, message := range []struct {
		streamType, source string
		payload            map[string]any
	}{
		{"read", "envoy", map[string]any{"why": "head_changed", "read_at": readAt.Add(10 * time.Minute).Format(time.RFC3339), "head_sha": head,
			"base_ref": "main", "base_sha": "base-1", "state": "open", "merged": false, "draft": false, "mergeable": true,
			"mergeable_state": "clean", "reviews_requested": 0}},
		{"merge_conflict", "github", map[string]any{"specversion": "1.0", "id": "sse-42", "source": "https://api.github.com",
			"type": "com.github.pull_request.merge_conflict.v1", "time": readAt.Add(11 * time.Minute).Format(time.RFC3339),
			"data": map[string]any{"api_url": "https://api.github.com/repos/sjawhar/legion/pulls/42"}}},
		{"unwatched", "envoy", map[string]any{"reason": "subscription_ended", "at": readAt.Add(12 * time.Minute).Format(time.RFC3339)}},
	} {
		id := publish("notifications.github.sjawhar.legion.stream.42."+message.streamType, message.source, message.payload)
		if !processedEvent(t, pool, id) {
			t.Fatalf("the %s message was not applied as a fact: processed_events holds no %s", message.streamType, id)
		}
		if after := snapshot(t, pool); !reflect.DeepEqual(after, before) {
			t.Fatalf("the %s message changed the record: pull request %s before, %s after; %d outbox rows before, %d after",
				message.streamType, pullRequestText(before), pullRequestText(after), before.Outbox, after.Outbox)
		}
		if len(reads) != 0 {
			t.Fatalf("the %s message queued a read of %+v, want none", message.streamType, <-reads)
		}
	}

	publish("notifications.github.sjawhar.legion.pr.42", "github", map[string]any{"kind": "pr", "action": "synchronize", "repo": "sjawhar/legion",
		"number": "42", "head_ref": "legion/LEGION-209", "head_repo": "sjawhar/legion", "head_sha": "moved-head", "before": head,
		"base_ref": "main", "updated_at": readAt.Add(13 * time.Minute).Format(time.RFC3339)})
	if read := testwait.Receive(t, "the synchronize's read of the merge state", reads); read != (PullRequestKey{Repo: "sjawhar/legion", Number: 42}) {
		t.Fatalf("the synchronize queued a read of %+v, want sjawhar/legion#42", read)
	}
}

func streamPublisher(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(subject, source string, payload map[string]any) string {
	t.Helper()
	return streamPublisherWith(t, pool, engine, nil, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")},
	})
}

func streamPublisherWith(t *testing.T, pool *pgxpool.Pool, engine *Engine, linked []intake.LinkedPullRequest, spec intake.ConsumerSpec) func(subject, source string, payload map[string]any) string {
	t.Helper()
	_, url := testnats.StartInProcess(t)
	js, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatal(err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{
		Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage,
	})
	spec.AckWait, spec.Logger = testwait.Remaining(t), slog.Default()
	spec.ReadDispatchEvent = dispatchtest.NoStoredEventsReader(t, "streamPublisher")
	spec.ReadDispatchProjectEvent = dispatchtest.NoStoredProjectEventsReader(t, "streamPublisher")
	consumers, err := intake.OpenConsumers(t.Context(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	consumers.LoadLinks(linked)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, engine, admissionStub{}) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the stream consumer to stop", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	consumer, err := js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+spec.Project+"-github")
	if err != nil {
		t.Fatal(err)
	}
	next := 0
	return func(subject, source string, payload map[string]any) string {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		next++
		id := fmt.Sprintf("stream-facts-%d-%s", next, subject)
		envelope, err := json.Marshal(map[string]any{"event_id": id, "source": source, "source_event_id": id + "-source",
			"topic": subject, "dedupe_key": id, "issued_at": 1, "payload_summary": subject, "payload": string(body), "trace_id": id})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(t.Context(), subject, envelope)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, subject+" to be acknowledged", func() bool {
			info, err := consumer.Info(t.Context())
			return err == nil && info.AckFloor.Stream >= ack.Sequence && info.NumAckPending == 0
		})
		return id
	}
}
