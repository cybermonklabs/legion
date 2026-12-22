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

// factLocks counts the statements a pool's connections send that take the project barrier
// (treelock.Take, through the tree_locks functions), which every transaction ApplyFact opens takes
// first.
type factLocks struct{ taken atomic.Int64 }

func (l *factLocks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "legion_take_exclusive(") || strings.Contains(data.SQL, "legion_take_trees(") {
		l.taken.Add(1)
	}
	return ctx
}

func (l *factLocks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A repository the daemon hears carries far more GitHub events than Legion's own pull requests: other pull
// requests opened and pushed to, their reviews and CI settlements, and every workflow its CI runs.
// A pull request event on a branch that is no issue's and a run of any workflow, which wakes
// nothing, cannot change a record, so each is acknowledged with no fact transaction, no fact lock
// and no GitHub read. A review or a checks settlement of a pull request the daemon does not record
// is kept for the path that records it (kept.go): one fact transaction each, which writes its mark
// and its kept row and runs no handler, and still no GitHub read. Once the daemon records the pull
// request, the same review and settlement are applied under the lock, the review's author's
// permission read first, and so is a pull request event on an issue's branch. A notice Envoy stored for another project's daemon never reaches this one:
// its kept durable delivers it nothing, so it takes no transaction, while a notice stored for this
// project's daemon is applied under the lock.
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
	// A failure here prints a count, and a count alone cannot tell a late progress report from a
	// nak: each makes the message due again at the server. The cleanup below prints what
	// separates them - the consumer's own log, and for each durable its delivery count, its
	// delivery sequence, its acknowledgement floor and its counts of pending and redelivered
	// messages. It is registered after testJetStream, so it runs before that fixture's own
	// cleanup closes the connection its consumer reads go through and before the shared server is
	// released to the next test, which empties it: cleanups run last in, first out.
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
	// A hang guard, not the subject: this row asserts exact counts of the fact lock's statements
	// and of the permission reads, so nothing of its own may be cut short and tried again.
	// AckWait bounds each read the handler makes - whether the pull request is recorded
	// (recordedPullRequest) and the review author's permission (resolveReviewPermission) - and
	// any fixed window lets the machine decide whether a read is cut: consumerSpec's 200 ms is
	// about the length of this handler's own work on a loaded runner, and a minute is cut by a
	// read of 61 s, such as the counted pool's first, which opens its first connection. So the
	// window, and the row's wait for each acknowledgement (waitAcknowledged), are
	// testwait.Remaining (testwait.DefaultSpan unless the binary's deadline is nearer): a read a
	// loaded machine makes slow is waited out, and only one that outlasts the window fails the
	// row, by name, before the binary's own timeout. The window is also what makes these counts
	// sound: a redelivery the counts would see needs the whole window to pass before the
	// handling's acknowledgement reaches the server.
	// The campaign of dispatch://INFRA-1113 measured that trip at 516.8 ms at its largest,
	// under 16 busy loops on 2 CPUs, and the handler's own work and that trip together, about
	// 717 ms, are far below this window. The progress keeper reports nothing here: it ticks at a
	// third of the window (spec.AckWait/3 in consume.go), and each handling of this row
	// acknowledges in about 200 ms, long before the first tick is due (keepInProgress,
	// ackprogress.go).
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
	var kept int
	for _, event := range []struct {
		name, subject string
		body          []byte
		kept          bool
	}{
		{"a pull request opened on a branch that is no issue's", prSubject, onOtherBranch("pr-opened.json"), false},
		{"a push to such a pull request", prSubject, onOtherBranch("pr-synchronized.json"), false},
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
		// Each is published under the id of its first publication, which the kept fact marked, so
		// the review and the settlement go under ids of their own here (factID: the dedupe_key of a
		// webhook delivery, the event_id otherwise).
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

// publishAt publishes data on subject and returns its stream sequence. The publish waits as
// publish's does, until the row's hang guards end (testwait.Remaining).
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

// waitAcknowledged waits until consumer has acknowledged every message up to the stream sequence
// last, with nothing pending or waiting for its acknowledgement: a nak'd message would still be
// waiting, so this is every message handled for good. Its bound is testwait.Remaining, so a
// handling whose store read is slow is waited out, and one that never ends fails the row here, by
// name, before the binary's own timeout. Its reads of the consumer end there too, in place of the
// five seconds nats.go gives a request whose context has no deadline, though a read that fails
// only makes the next poll read again.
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

// recordPullRequest records key, on sjawhar/legion, standing in implementing as its walk leaves it
// there (recordtest.SeedAt), with its open pull request number on its issue branch, as the
// workflow records one from its opened event.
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
