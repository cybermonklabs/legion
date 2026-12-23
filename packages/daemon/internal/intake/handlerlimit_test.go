package intake

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxTimerWindow = 2_147_483 * time.Second

// What this row proves is the whole of HandlerLimitFor's contract, over every window a deployment
// can reach it with: both of its answers exactly, and, for every row alike, the relation those
// answers exist for — each of a fact's bounded reads has a whole window of the limit, and a whole
// window is still left over for the part nothing bounds. Asserting the relation beside the exact
// values is what keeps the row honest if the derivation is ever rewritten: a new formula that
// happens to agree with one table entry still has to leave the reads their windows for every
// other.
//
// It then drives normalizedSpec, because that, not HandlerLimitFor, is what the daemon's own
// configuration reaches: a caller of OpenConsumers that sets no HandlerLimit gets the derivation,
// and one that sets its own keeps exactly what it set, which is what the package's own rigs rely
// on when they cut a handler in under a second (ackprogress_test.go:175, :535, :601, :666).
func TestTheIntakeHandlerLimitCoversTheReadsItsWindowBounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		window  time.Duration
		limit   time.Duration
		derived bool
	}{
		{"the daemon's default worker_rpc_timeout_seconds", 5 * time.Second, defaultHandlerLimit, false},
		{"the widest window any caller in this tree passes today", 30 * time.Second, defaultHandlerLimit, false},
		{"the last window the floor covers", 200 * time.Second, defaultHandlerLimit, false},
		{"a window just above the floor", 300 * time.Second, 900 * time.Second, true},
		{"a window of a quarter of an hour", 15 * time.Minute, 45 * time.Minute, true},
		{"the largest window a legion.yaml may carry", maxTimerWindow, 3 * maxTimerWindow, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			limit, derived := HandlerLimitFor(row.window)
			if limit != row.limit || derived != row.derived {
				t.Fatalf("HandlerLimitFor(%s) = %s, %t; want %s, %t", row.window, limit, derived, row.limit, row.derived)
			}
			reads := boundedReadsPerFact * row.window
			if limit < reads {
				t.Errorf("a window of %s derives a limit of %s, which is less than the %d bounded reads of %s it has to hold (%s)",
					row.window, limit, boundedReadsPerFact, row.window, reads)
			}
			if limit-reads < row.window {
				t.Errorf("a window of %s derives a limit of %s, which leaves %s above its bounded reads, less than the one whole window the unbounded part is owed",
					row.window, limit, limit-reads)
			}
			if limit < defaultHandlerLimit {
				t.Errorf("a window of %s derives a limit of %s, below the floor of %s", row.window, limit, defaultHandlerLimit)
			}
		})
	}

	withWindow := func(ackWait, handlerLimit time.Duration) ConsumerSpec {
		spec := consumerSpec(&lockedBuffer{})
		spec.AckWait, spec.HandlerLimit = ackWait, handlerLimit
		return spec
	}
	for _, row := range []struct {
		name string
		spec ConsumerSpec
		want time.Duration
	}{
		{"a window above the floor derives the limit the daemon runs under", withWindow(300*time.Second, 0), 900 * time.Second},
		{"a window the floor covers leaves the floor in place", withWindow(5*time.Second, 0), defaultHandlerLimit},
		{"a caller that sets a limit keeps exactly what it set", withWindow(300*time.Second, 600*time.Millisecond), 600 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			normalized, err := normalizedSpec(row.spec)
			if err != nil {
				t.Fatalf("normalizedSpec: %v", err)
			}
			if normalized.HandlerLimit != row.want {
				t.Errorf("a spec with AckWait %s and HandlerLimit %s normalizes to a handler limit of %s, want %s",
					row.spec.AckWait, row.spec.HandlerLimit, normalized.HandlerLimit, row.want)
			}
		})
	}
}

type recordedDeadline struct {
	mu          sync.Mutex
	called      bool
	hasDeadline bool
	remaining   time.Duration
}

func (r *recordedDeadline) record(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.called = true
	deadline, ok := ctx.Deadline()
	r.hasDeadline = ok
	if ok {
		r.remaining = time.Until(deadline)
	}
}

func (r *recordedDeadline) read() (called, hasDeadline bool, remaining time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.called, r.hasDeadline, r.remaining
}

func reviewApproval(t *testing.T) []byte {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(capturedGitHubEnvelope(t, "review.json"), &envelope); err != nil {
		t.Fatalf("parse the captured review: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(envelope["payload"].(string)), &payload); err != nil {
		t.Fatalf("parse the captured review's payload: %v", err)
	}
	payload["review_id"] = "5325101010"
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the review's payload: %v", err)
	}
	envelope["payload"] = string(text)
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode the review: %v", err)
	}
	return data
}

const readSlack = 5 * time.Second

// This row is the witness on a real consumer that the derived limit is not just arithmetic: a
// review fact, whose handling makes both bounded reads, is published to the daemon's own GitHub
// durable, and each step says what deadline it was handed. The one the spec carries gets a whole
// acknowledgement window, and the handler — the last thing the handling reaches, past every read —
// still has more than both windows left, under the derived limit. That is the claim the issue's
// change makes, and no unit test of HandlerLimitFor can make it: it depends on handleMessage
// nesting each read's bound under the work context and on consumeMessage building that work
// context from the spec's own limit.
//
// It waits for nothing. The window is wide (ten minutes derives thirty) exactly so that no
// deadline here can pass while the row runs, and the fact is handled the moment it is delivered;
// what the row measures are deadlines, not elapsed time.
func TestAReviewFactsBoundedReadsFitTheDerivedLimit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = 10 * time.Minute
	limit, derived := HandlerLimitFor(spec.AckWait)
	if want := 30 * time.Minute; limit != want || !derived {
		t.Fatalf("HandlerLimitFor(%s) = %s, %t; want %s and a derived limit, which is what this row runs the consumer under", spec.AckWait, limit, derived, want)
	}

	var permission, handler recordedDeadline
	spec.ReviewPermission = func(ctx context.Context, _ PullRequestReview) (bool, error) {
		permission.record(ctx)
		return true, nil
	}

	recordPullRequest(t, pool, "LEGION-208", 42)

	stop := startConsume(t, js, spec, pool, handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		handler.record(ctx)
		return Result{}, nil
	}))
	defer stop()

	published := publishAt(t, js, "notifications.github.sjawhar.legion.pr.42.review", reviewApproval(t))
	waitAcknowledged(t, stream, githubConsumerName(spec.Project), published)

	for _, read := range []struct {
		name     string
		recorded *recordedDeadline
	}{
		{"the review author's repository permission", &permission},
	} {
		called, hasDeadline, remaining := read.recorded.read()
		if !called {
			t.Fatalf("%s was never read: the row cannot say what window a read it did not make was given", read.name)
		}
		if !hasDeadline {
			t.Errorf("%s was read under a context with no deadline, where the acknowledgement window bounds nothing", read.name)
			continue
		}
		if remaining > spec.AckWait {
			t.Errorf("%s was given %s, more than the acknowledgement window of %s that is supposed to bound it", read.name, remaining, spec.AckWait)
		}
		if remaining < spec.AckWait-readSlack {
			t.Errorf("%s was given %s, less than the acknowledgement window of %s it is owed (slack %s)", read.name, remaining, spec.AckWait, readSlack)
		}
	}

	called, hasDeadline, remaining := handler.read()
	if !called {
		t.Fatalf("the fact was never applied: the row cannot say what limit a handling that did not happen ran under")
	}
	if !hasDeadline {
		t.Fatalf("the fact was applied under a context with no deadline, so nothing cuts a wedged handler")
	}
	if reads := boundedReadsPerFact * spec.AckWait; remaining <= reads {
		t.Errorf("the handler was given %s, which is no more than the %s a fact's %d bounded reads may take: the derived limit leaves one window above them",
			remaining, reads, boundedReadsPerFact)
	}
	if remaining > limit {
		t.Errorf("the handler was given %s, more than the derived limit of %s the consumer is supposed to run under", remaining, limit)
	}
}
