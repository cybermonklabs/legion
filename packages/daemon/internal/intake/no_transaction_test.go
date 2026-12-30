package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type factLocks struct{ taken atomic.Int64 }

func (l *factLocks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "legion_take_exclusive(") || strings.Contains(data.SQL, "legion_take_trees(") {
		l.taken.Add(1)
	}
	return ctx
}

func (l *factLocks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAnEventTheDaemonCannotActOnIsAcknowledgedWithNoTransaction(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	locks := &factLocks{}
	traced := pool.Config().Copy()
	traced.ConnConfig.Tracer = locks
	counted, err := pgxpool.NewWithConfig(context.Background(), traced)
	if err != nil {
		t.Fatalf("open the counted pool: %v", err)
	}
	t.Cleanup(counted.Close)

	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		t.Logf("the consumer's log:\n%s", logs.String())
		for _, name := range []string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project), WakeConsumerName(spec.Project)} {
			consumer, err := stream.Consumer(context.Background(), name)
			if err != nil {
				t.Logf("look up consumer %s: %v", name, err)
				continue
			}
			info, err := consumer.Info(context.Background())
			if err != nil {
				t.Logf("consumer %s info: %v", name, err)
				continue
			}
			t.Logf("%s delivered %d messages, through stream sequence %d, acknowledged through %d, with %d pending and %d redelivered",
				name, info.Delivered.Consumer, info.Delivered.Stream, info.AckFloor.Stream, info.NumPending, info.NumRedelivered)
		}
	})
	spec.AckWait = testwait.Remaining(t)
	var mu sync.Mutex
	var asked []string
	spec.ReviewPermission = func(_ context.Context, review PullRequestReview) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, review.Author)
		return true, nil
	}
	stop := startConsume(t, js, spec, counted, writeHandler("applied", nil))
	defer stop()

	onOtherBranch := func(name string) []byte {
		t.Helper()
		data := capturedGitHubEnvelope(t, name)
		other := bytes.ReplaceAll(data, []byte("legion/LEGION-208"), []byte("dependabot/go_modules/x"))
		if bytes.Equal(other, data) {
			t.Fatalf("%s names no issue branch to replace", name)
		}
		return other
	}
	run := func(eventID, path string) []byte {
		return envelopeJSON(t, eventID, "github", `{"kind":"workflow","repo":"sjawhar/legion","action":"completed","run_id":"40203304600",`+
			`"run_attempt":"1","path":"`+path+`","head_branch":"main","status":"completed","conclusion":"success"}`)
	}
	const (
		prSubject     = "notifications.github.sjawhar.legion.pr.42"
		reviewSubject = "notifications.github.sjawhar.legion.pr.42.review"
		checksSubject = "notifications.github.sjawhar.legion.pr.42.checks"
		runSubject    = "notifications.github.sjawhar.legion.default_branch.workflow.ci_yaml.completed.push"
	)
	badCount := settlementPayload([]record.AttemptRun{{Name: "unit", ID: 2}}, []string{"unit"}, nil)
	badCount["failed"] = map[string]any{"count": 2, "checks": []string{"unit"}}
	badGeneration := settlementPayload([]record.AttemptRun{{Name: "build", ID: 1}}, nil, nil)
	badGeneration["generation"] = "4"
	badSettlement := settlementEnvelope(t, "checks-refused", badCount)
	var kept int
	for _, event := range []struct {
		name, subject string
		body          []byte
		kept          bool
	}{
		{"a pull request opened on a branch that is no issue's", prSubject, onOtherBranch("pr-opened.json"), false},
		{"a push to such a pull request", prSubject, onOtherBranch("pr-synchronized.json"), false},
		{"a fork's pull request on an issue branch", prSubject, envelopeJSON(t, "fork-pr", "github", string(headRepositoryPayload(t, "sjawhar/legion", "opened", "contributor/legion"))), false},
		{"a pull request on an issue branch without a head repository", prSubject, envelopeJSON(t, "no-head-pr", "github", string(headRepositoryPayload(t, "sjawhar/legion", "opened", noHeadRepo{}))), false},
		{"a settlement with a mismatched failure count", checksSubject, badSettlement, false},
		{"a second delivery of the malformed settlement", checksSubject, badSettlement, false},
		{"a third delivery of the malformed settlement", checksSubject, badSettlement, false},
		{"a settlement with an unreadable generation", checksSubject, settlementEnvelope(t, "checks-refused-again", badGeneration), false},
		{"a review of a pull request the daemon does not record", reviewSubject, capturedGitHubEnvelope(t, "review.json"), true},
		{"a checks settlement of such a pull request", checksSubject, capturedGitHubEnvelope(t, "checks.json"), true},
		{"a completed run of a workflow", runSubject, run("ci-run", ".github/workflows/ci.yaml"), false},
		{"a completed run of a workflow that deploys", "notifications.github.sjawhar.legion.default_branch.workflow.deploy_yaml.completed.push", run("deploy-run", ".github/workflows/deploy.yaml"), false},
	} {
		waitAcknowledged(t, stream, githubConsumerName(spec.Project), publishAt(t, js, event.subject, event.body))
		if event.kept {
			kept++
		}
		if taken := locks.taken.Load(); taken != int64(kept) {
			t.Fatalf("%s: the fact lock was taken %d times, want %d: once for each fact kept", event.name, taken, kept)
		}
		if processed, writes := processedEvents(t, pool), writeCount(t, pool); processed != kept || writes != 0 {
			t.Fatalf("%s left %d processed events and %d handler writes, want %d and none: only a kept fact opens a transaction, and it runs no handler",
				event.name, processed, writes, kept)
		}
	}
	mu.Lock()
	if len(asked) != 0 {
		t.Fatalf("the review's author's permission was read for %v, want no GitHub read for a pull request the daemon does not record", asked)
	}
	mu.Unlock()

	recordPullRequest(t, pool, "LEGION-208", 42)
	for i, event := range []struct {
		name, subject string
		body          []byte
	}{
		{"the review of the recorded pull request", reviewSubject, capturedGitHubEnvelope(t, "review.json")},
		{"its checks settlement", checksSubject, capturedGitHubEnvelope(t, "checks.json")},
		{"a pull request opened on an issue's branch", prSubject, capturedGitHubEnvelope(t, "pr-opened.json")},
	} {
		var envelope map[string]any
		if err := json.Unmarshal(event.body, &envelope); err != nil {
			t.Fatalf("%s: decode its envelope: %v", event.name, err)
		}
		for _, key := range []string{"event_id", "dedupe_key", "source_event_id"} {
			if value, ok := envelope[key].(string); ok {
				envelope[key] = strings.Replace(value, "github.", "github.recorded-", 1) + "-recorded"
			}
		}
		body, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		waitAcknowledged(t, stream, githubConsumerName(spec.Project), publishAt(t, js, event.subject, body))
		if taken := locks.taken.Load(); taken != int64(kept+i+1) {
			t.Fatalf("after %s the fact lock was taken %d times, want %d: once for each event a record takes", event.name, taken, kept+i+1)
		}
		if processed, writes := processedEvents(t, pool), writeCount(t, pool); processed != kept+i+1 || writes != i+1 {
			t.Fatalf("after %s, %d processed events and %d handler writes, want %d and %d", event.name, processed, writes, kept+i+1, i+1)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 || asked[0] != "reviewer" {
		t.Fatalf("the permission was read for %v, want once, for the recorded pull request's reviewer", asked)
	}
}

func TestLiveCheckStatesPassTheHeldFactGateBeforeAnOrdinaryEvent(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	raw := migratedPool(t)
	createWrites(t, raw)
	pool := testpg.ForProject(raw).(*store.Pool)
	js, stream := testJetStream(t)
	feed := newDispatchFeed()
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = testwait.Remaining(t)
	spec.ReadDispatchEvent = feed.read
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	name := dispatchConsumerName(spec.Project)
	item, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatal(err)
	}

	const n = 5_000
	const key = "CAPTURE-3"
	const prefix = "notifications.dispatch.issue." + key + "."
	fixture := readCheckStateChangedFixture(t)
	var check map[string]any
	if err := json.Unmarshal(fixture.CheckForm, &check); err != nil {
		t.Fatal(err)
	}
	check["issue"] = key
	var lastCheck uint64
	for seq := 1; seq <= n; seq++ {
		check["serial"] = seq
		lastCheck = publish(t, js, prefix+fixture.Type, dispatchEventEnvelope(t, feed, seq, fixture.Type, check)).Sequence
	}
	ordinary := publish(t, js, prefix+"issue.claimed", dispatchEventEnvelope(t, feed, n+1, "issue.claimed", map[string]any{
		"claim": map[string]any{"actor": map[string]string{"kind": "session", "id": "ses-1"}},
	}))
	gate, err := pool.FactGate(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer gate()
	started := time.Now()
	runConsumers(t, consumers, writeHandler("applied", nil))

	testwait.Eventually(t, "an event queues for the held fact gate", func() bool { return pool.FactGateWaiting() > 0 })
	info, err := item.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	through := info.AckFloor.Stream
	t.Logf("while the fact gate was held, the durable acknowledged through %d/%d check deliveries in %s",
		through, lastCheck, time.Since(started))
	if through != lastCheck || info.Delivered.Stream != ordinary.Sequence {
		t.Fatalf("ack floor %d and delivery %d, want all %d check states acknowledged and only the ordinary fact waiting at %d",
			through, info.Delivered.Stream, lastCheck, ordinary.Sequence)
	}
	if got := processedEvents(t, raw); got != 0 {
		t.Fatalf("%d processed events with the fact gate held, want none", got)
	}
	if got, want := feed.reads(), []feedRead{{key, n + 1}}; !slices.Equal(got, want) {
		t.Fatalf("Dispatch read-backs %v, want only the ordinary fact %v", got, want)
	}
	released := time.Now()
	gate()
	assertAcknowledgedThrough(t, stream, name, ordinary)
	t.Logf("the ordinary fact applied in %s after the gate was released (%s including the 5,000 queued check states)",
		time.Since(released), time.Since(started))
	if got, writes := processedEvents(t, raw), writeCount(t, raw); got != 1 || writes != 1 {
		t.Fatalf("%d processed events and %d handler writes, want exactly one of each for the ordinary fact", got, writes)
	}
}

func publishAt(t *testing.T, js jetstream.JetStream, subject string, data []byte) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	ack, err := js.Publish(ctx, subject, data)
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

func waitAcknowledged(t *testing.T, stream jetstream.Stream, consumer string, last uint64) {
	t.Helper()
	bound := testwait.Remaining(t)
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	testwait.WithinPolling(t, bound, testwait.Poll, consumer+" acknowledged every message", func() bool {
		item, err := stream.Consumer(ctx, consumer)
		if err != nil {
			return false
		}
		info, err := item.Info(ctx)
		return err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0 && info.NumPending == 0
	})
}

func processedEvents(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from processed_events`).Scan(&count); err != nil {
		t.Fatalf("count processed events: %v", err)
	}
	return count
}

func recordPullRequest(t *testing.T, pool *pgxpool.Pool, key string, number int) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Implementing,
			Generation: 1, Status: "in_progress", Rank: "U", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"},
			phase.Implementing); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "sjawhar/legion", Number: number, Branch: "legion/" + key,
			HeadSHA: "head-captured", State: record.PullRequestOpen, Generation: 1})
	}); err != nil {
		t.Fatalf("record %s's pull request #%d: %v", key, number, err)
	}
}
