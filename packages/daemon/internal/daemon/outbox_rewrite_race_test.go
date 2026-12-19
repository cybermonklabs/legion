package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// outOfGrammarClaim is a claim no issue's agent holds: record's validation of a kept prompt refuses
// it, and the predicate of readable rows, which reads no grammar, admits it. So only
// outboxread.LockReadable's decode keeps a statement off a row rewritten to it.
const outOfGrammarClaim = "probe unknown word"

// rewriteRace is one case's lanes over LEGION-208 in reviewing: a kept prompt to its reviewer on
// the role-message lane, the row a second transaction rewrites to outOfGrammarClaim, and a message
// on the board lane of the same issue, which the rewrite leaves readable.
type rewriteRace struct {
	t         *testing.T
	runner    *outbox
	pool      *store.Pool
	clock     *heldClock
	client    *postingDispatch
	logs      *syncBuffer
	started   time.Time
	prompt    int64
	queued    keptColumns
	rewritten atomic.Bool
}

func newRewriteRace(t *testing.T, publisher outboxNotices) *rewriteRace {
	t.Helper()
	r := &rewriteRace{t: t, clock: microClock(), client: &postingDispatch{t: t}, logs: &syncBuffer{}}
	r.runner, _, r.pool = runnerIn(t, phase.Reviewing, "needs_review", publisher, jsonLogger(r.logs))
	r.runner.dispatch = r.client
	holdSlot(t, r.pool, "LEGION-208")
	r.started = r.clock.Now()
	enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, "LEGION-208", record.CapPrompt{Role: claim.RoleReviewer,
		Claim: mustClaimToken(t, "LEGION-208", claim.RoleReviewer), Body: "Agree one list of every finding still open."}, r.started))
	r.prompt = noticeRowID(t, r.pool)
	enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "the board lane runs beside it"}, r.started))
	var ok bool
	if r.queued, ok = keptColumnsOf(t, r.pool, r.prompt); !ok {
		t.Fatalf("the prompt's row %d is not in the outbox", r.prompt)
	}
	return r
}

// rewrite commits, once, from a transaction of its own, the prompt's claim outside its grammar.
func (r *rewriteRace) rewrite() {
	if !r.rewritten.CompareAndSwap(false, true) {
		return
	}
	if _, err := r.pool.Exec(context.Background(), `update outbox set payload = jsonb_set(payload, '{claim}', to_jsonb($2::text)) where id = $1`,
		r.prompt, outOfGrammarClaim); err != nil {
		r.t.Errorf("rewrite row %d: %v", r.prompt, err)
	}
}

// boardRan is whether the board lane's message was posted once and left the outbox.
func (r *rewriteRace) boardRan() bool {
	return r.client.postsTo("LEGION-208") == 1 && outboxRowsOfKind(r.t, r.pool, "LEGION-208", record.OutboxKindDispatchMessage) == 0
}

// lines is how many lines say this build cannot read the prompt's row.
func (r *rewriteRace) lines() int {
	n := 0
	for _, line := range loggedLines(r.t, r.logs.String(), outboxUnreadableLine) {
		if id, ok := line["row"].(float64); ok && int64(id) == r.prompt {
			n++
		}
	}
	return n
}

// kept fails the case unless the prompt's row is in the outbox, unreadable, with the attempts,
// next_at and last_error it was queued with, leased as leased says: by the claim's own lease, or
// by none.
func (r *rewriteRace) kept(when string, leased bool) {
	r.t.Helper()
	got, ok := keptColumnsOf(r.t, r.pool, r.prompt)
	if !ok {
		r.t.Fatalf("%s: row %d is gone from the outbox, want it left in place", when, r.prompt)
	}
	if got.Attempts != r.queued.Attempts || !got.NextAt.Equal(r.queued.NextAt) || got.LastError != r.queued.LastError {
		r.t.Errorf("%s: row %d has attempts %d, next_at %v and last_error %q; want %d, %v and %q as queued",
			when, r.prompt, got.Attempts, got.NextAt, got.LastError, r.queued.Attempts, r.queued.NextAt, r.queued.LastError)
	}
	claimLease := r.started.Add(outboxLease)
	switch {
	case leased && (got.LeaseToken == "" || got.LeaseUntil == nil || !got.LeaseUntil.Equal(claimLease)):
		r.t.Errorf("%s: row %d is leased %q until %v, want the claim's lease until %v", when, r.prompt, got.LeaseToken, got.LeaseUntil, claimLease)
	case !leased && (got.LeaseToken != "" || got.LeaseUntil != nil):
		r.t.Errorf("%s: row %d is leased %q until %v, want no lease", when, r.prompt, got.LeaseToken, got.LeaseUntil)
	}
	var payload struct {
		Claim string `json:"claim"`
	}
	if err := json.Unmarshal([]byte(got.Payload), &payload); err != nil || payload.Claim != outOfGrammarClaim {
		r.t.Errorf("%s: row %d's payload is %s, want the rewrite's claim %q", when, r.prompt, got.Payload, outOfGrammarClaim)
	}
	if _, unreadable := record.DecodeOutboxPayload(record.OutboxRow{ID: r.prompt, Kind: record.OutboxKindCapPrompt, Issue: "LEGION-208",
		Payload: json.RawMessage(got.Payload)}); unreadable == nil {
		r.t.Errorf("%s: row %d decodes after the rewrite, want a row this build cannot read", when, r.prompt)
	}
}

// lapse lets the claim's lease run out on the held clock and sweeps: the list that follows leaves
// the row unread and logs one line for it, where none was logged while the lease held it.
func (r *rewriteRace) lapse() {
	r.t.Helper()
	if got := r.lines(); got != 0 {
		r.t.Errorf("while the lease held row %d: %d lines for it, want none, since no list holds a leased row", r.prompt, got)
	}
	r.clock.advance(outboxLease)
	fireSweep(r.t, r.clock)
	testwait.Eventually(r.t, "the list after the lapse logged the row and its lane exited", func() bool {
		return r.lines() >= 1 && liveLanes(r.runner) == 0
	})
	if got := r.lines(); got != 1 {
		r.t.Errorf("after the lapse: %d lines for row %d, want one", got, r.prompt)
	}
}

// A lane lists and claims in transactions of their own, and settles a row's run in another, so a
// rewrite can commit between the list and the claim, or between the claim and the settle. A
// rewrite that makes the row unreadable by a check SQL cannot make, a claim outside its grammar,
// then leaves the row unclaimed, or unchanged by the settle's finish, its retry and its lease's
// renewal: claim, finish, retry and renewal. Each row keeps its attempts, next_at and last_error,
// and once a lease it holds runs out, the next list leaves it unread and logs one line for it. In
// every case the board lane of the same issue runs its message and settles it, so a lane that does
// nothing cannot pass.
func TestARowARewriteMakesUnreadableAfterItsListIsNeitherClaimedNorSettled(t *testing.T) {
	t.Parallel()

	t.Run("claim", func(t *testing.T) {
		t.Parallel()
		publisher := &holderPublisher{}
		r := newRewriteRace(t, publisher)
		r.runner.afterList = func(rows []record.OutboxRow) {
			if slices.ContainsFunc(rows, func(row record.OutboxRow) bool { return row.ID == r.prompt }) {
				r.rewrite()
			}
		}
		runLanes(t, r.runner, r.clock)
		testwait.Eventually(t, "the board ran, the prompt's lane logged its row and every lane exited", func() bool {
			return r.boardRan() && r.lines() >= 1 && liveLanes(r.runner) == 0
		})
		if !r.rewritten.Load() {
			t.Fatal("no list held the prompt's row, so nothing rewrote it")
		}
		if attempts, _ := publisher.snapshot(); attempts != 0 {
			t.Errorf("the prompt was published %d times, want none: the claim leased nothing", attempts)
		}
		r.kept("after the claim", false)
		if got := r.lines(); got != 1 {
			t.Errorf("%d lines for row %d, want one", got, r.prompt)
		}
	})

	for _, settle := range []struct {
		name string
		// absent is whether the reviewer's topic has no holder, so the prompt's run ends in a
		// retry rather than a finish.
		absent bool
	}{{"finish", false}, {"retry", true}} {
		t.Run(settle.name, func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			if settle.absent {
				publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleReviewer)))
			}
			r := newRewriteRace(t, publisher)
			var settled atomic.Bool
			r.runner.beforeSettle = func(row record.OutboxRow) {
				if row.ID == r.prompt {
					r.rewrite()
					settled.Store(true)
				}
			}
			runLanes(t, r.runner, r.clock)
			testwait.Eventually(t, "the board ran, the prompt's run settled and every lane exited", func() bool {
				return r.boardRan() && settled.Load() && liveLanes(r.runner) == 0
			})
			if attempts, _ := publisher.snapshot(); attempts != 1 {
				t.Errorf("the prompt was published %d times, want the one run's", attempts)
			}
			r.kept("after the settle", true)
			r.lapse()
			r.kept("after the lapse", true)
		})
	}

	t.Run("renewal", func(t *testing.T) {
		t.Parallel()
		publisher := &gatedPublisher{holderPublisher: &holderPublisher{}, gate: newGate()}
		r := newRewriteRace(t, publisher)
		runLanes(t, r.runner, r.clock, publisher.gate.open)
		testwait.Eventually(t, "the board ran and the prompt's publish is held", func() bool {
			return r.boardRan() && publisher.gate.entries() == 1
		})
		r.rewrite()
		renewEvery := outboxLease / 3
		r.clock.advance(renewEvery)
		if fired := r.clock.fire(renewEvery); fired != 1 {
			t.Fatalf("renewal ticks fired = %d, want the running prompt's", fired)
		}
		r.kept("after the renewal's tick", true)
		publisher.gate.open()
		testwait.Eventually(t, "the prompt's run settled and every lane exited", func() bool {
			_, delivered := publisher.snapshot()
			return len(delivered) == 1 && liveLanes(r.runner) == 0
		})
		r.kept("after the settle", true)
		r.lapse()
		r.kept("after the lapse", true)
	})
}
