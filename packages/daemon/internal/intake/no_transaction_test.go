package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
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

// factLocks counts the statements a pool's connections send that take the fact lock
// (SerializeFacts), which every transaction ApplyFact opens takes first.
type factLocks struct{ taken atomic.Int64 }

func (l *factLocks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_advisory_xact_lock") {
		l.taken.Add(1)
	}
	return ctx
}

func (l *factLocks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Foreign branch events and unwatched workflow runs must not add a fact transaction.
// An unrecorded settlement needs one transaction to keep it for later. A review refresh
// goes through the handler immediately without keeping the webhook payload.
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
	// Exact lock counts cannot distinguish a retry from an extra transaction for a fact.
	// Let a slow transaction finish within the test's remaining time.
	spec.AckWait = testwait.Remaining(t)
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
	var kept, applied int
	for _, event := range []struct {
		name, subject string
		body          []byte
		kept, applied bool
	}{
		{"a pull request opened on a branch that is no issue's", prSubject, onOtherBranch("pr-opened.json"), false, false},
		{"a push to such a pull request", prSubject, onOtherBranch("pr-synchronized.json"), false, false},
		{"a review refresh of an unrecorded pull request", reviewSubject, capturedGitHubEnvelope(t, "review.json"), false, true},
		{"a checks settlement of such a pull request", checksSubject, capturedGitHubEnvelope(t, "checks.json"), true, false},
		{"a completed run of a workflow", runSubject, run("ci-run", ".github/workflows/ci.yaml"), false, false},
		{"a completed run of a workflow that deploys", "notifications.github.sjawhar.legion.workflow.deploy_yaml.completed", run("deploy-run", ".github/workflows/deploy.yaml"), false, false},
	} {
		waitAcknowledged(t, stream, githubConsumerName(spec.Project), publishAt(t, js, event.subject, event.body))
		if event.kept {
			kept++
		}
		if event.applied {
			applied++
		}
		if taken := locks.taken.Load(); taken != int64(kept+applied) {
			t.Fatalf("%s: the fact lock was taken %d times, want %d: once for each applied or kept fact", event.name, taken, kept+applied)
		}
		if processed, writes := processedEvents(t, pool), writeCount(t, pool); processed != kept+applied || writes != applied {
			t.Fatalf("%s left %d processed events and %d handler writes, want %d and %d",
				event.name, processed, writes, kept+applied, applied)
		}
	}
	recordPullRequest(t, pool, "LEGION-208", 42)
	for i, event := range []struct {
		name, subject string
		body          []byte
	}{
		{"the review refresh of the recorded pull request", reviewSubject, capturedGitHubEnvelope(t, "review.json")},
		{"its checks settlement", checksSubject, capturedGitHubEnvelope(t, "checks.json")},
		{"a pull request opened on an issue's branch", prSubject, capturedGitHubEnvelope(t, "pr-opened.json")},
	} {
		// Use new delivery identities so deduplication does not hide the recorded-pull-request case.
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
		wantWrites := applied + i + 1
		if taken := locks.taken.Load(); taken != int64(kept+wantWrites) {
			t.Fatalf("after %s the fact lock was taken %d times, want %d: once for each applied or kept fact", event.name, taken, kept+wantWrites)
		}
		if processed, writes := processedEvents(t, pool), writeCount(t, pool); processed != kept+wantWrites || writes != wantWrites {
			t.Fatalf("after %s, %d processed events and %d handler writes, want %d and %d", event.name, processed, writes, kept+wantWrites, wantWrites)
		}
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
// waiting, so this is every message handled for good. Its bound is what is left of the test
// binary's deadline less 30 s (testwait.Remaining), so a handling whose store read is slow is
// waited out, and one that never ends fails the row here, by name, before the binary's own
// timeout. Its reads of the consumer end there too, in place of the five seconds nats.go gives a
// request whose context has no deadline, though a read that fails only makes the next poll read
// again.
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
