package intake

//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestAnEventTheDaemonCannotActOnIsAcknowledgedWithNoTransaction publishes notices internal/bus's TestWriteTheKeptDaemonNoticeFixture writes (keptNoticeCases)

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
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
		for _, name := range []string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project), WakeConsumerName(spec.Project), keptConsumerName(spec.Project)} {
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
		runSubject    = "notifications.github.sjawhar.legion.workflow.ci_yaml.completed"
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
		{"a completed run of a workflow that deploys", "notifications.github.sjawhar.legion.workflow.deploy_yaml.completed", run("deploy-run", ".github/workflows/deploy.yaml"), false},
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
	if len(asked) != 1 || asked[0] != "reviewer" {
		t.Fatalf("the permission was read for %v, want once, for the recorded pull request's reviewer", asked)
	}
	mu.Unlock()

	// The stream refuses a second message under an id it holds, whatever its subject, so the
	// notice stored for this project is the one no other publish here carries the id of.
	keptName := keptConsumerName(spec.Project)
	takenBefore, processedBefore, writesBefore := locks.taken.Load(), processedEvents(t, pool), writeCount(t, pool)
	own := keptNoticeNamed(t, "expired")
	for _, other := range keptNoticeCases(t) {
		if other.NatsMsgID != own.NatsMsgID {
			publishKeptNotice(t, js, other.Subject, other.NatsMsgID, []byte(other.Body))
		}
	}
	waitAcknowledged(t, stream, keptName, publishKeptNotice(t, js, keptNoticeOn(t, own, spec.Project), own.NatsMsgID, []byte(own.Body)).Sequence)
	consumer, err := stream.Consumer(context.Background(), keptName)
	if err != nil {
		t.Fatalf("read %s: %v", keptName, err)
	}
	if delivered := consumer.CachedInfo().Delivered.Consumer; delivered != 1 {
		t.Fatalf("%s delivered %d notices, want the one stored for its own project", keptName, delivered)
	}
	if taken, processed, writes := locks.taken.Load(), processedEvents(t, pool), writeCount(t, pool); taken != takenBefore+1 || processed != processedBefore+1 || writes != writesBefore+1 {
		t.Fatalf("after the stored notices the fact lock was taken %d times, with %d processed events and %d handler writes; want %d, %d and %d: one more of each, for this project's notice alone",
			taken, processed, writes, takenBefore+1, processedBefore+1, writesBefore+1)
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
