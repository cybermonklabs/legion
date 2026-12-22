package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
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
// then leaves the row unclaimed (claim: the rewrite runs in the lane's hold, which runRow calls on
// the listed row before its claim, outside every transaction), or unchanged by the lease's renewal
// and the settle's finish or retry (finish and retry: the rewrite commits while the run's publish
// is held). Each row keeps its attempts, next_at and last_error, and once a lease it holds runs
// out, the next list leaves it unread and logs one line for it. In every case the board lane of
// the same issue runs its message and settles it, so a lane that does nothing cannot pass.
func TestARowARewriteMakesUnreadableAfterItsListIsNeitherClaimedNorSettled(t *testing.T) {
	t.Parallel()

	t.Run("claim", func(t *testing.T) {
		t.Parallel()
		publisher := &holderPublisher{}
		r := newRewriteRace(t, publisher)
		r.runner.hold = func(row record.OutboxRow) bool {
			if row.ID == r.prompt {
				r.rewrite()
			}
			return false
		}
		runLanes(t, r.runner, r.clock)
		testwait.Eventually(t, "the board ran, the prompt's lane logged its row and every lane exited", func() bool {
			return r.boardRan() && r.lines() >= 1 && liveLanes(r.runner) == 0
		})
		if !r.rewritten.Load() {
			t.Fatal("the hold never saw the prompt's row, so nothing rewrote it")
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
			publisher := &gatedPublisher{holderPublisher: &holderPublisher{}, gate: newGate()}
			if settle.absent {
				publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleReviewer)))
			}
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
				attempts, _ := publisher.snapshot()
				return attempts == 1 && liveLanes(r.runner) == 0
			})
			r.kept("after the settle", true)
			r.lapse()
			r.kept("after the lapse", true)
		})
	}
}

func TestAClaimMissAtAnUnreadableHeadStopsOnlyItsLane(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const laterBody = "Publish the next independently claimable prompt."
	for _, tc := range []struct {
		name  string
		path  string
		value string
		why   record.UnreadableWhy
	}{
		{"sql-predicate", "crit", `["future"]`, record.UnreadableCrit},
		{"locked-decode", "claim", `"` + outOfGrammarClaim + `"`, record.UnreadableValue},
	} {
		for _, once := range []bool{false, true} {
			mode := "drain"
			if once {
				mode = "RunOnce"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				publisher := &holderPublisher{}
				r := newRewriteRace(t, publisher)
				enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, issue, record.CapPrompt{
					Role: claim.RoleReviewer, Claim: mustClaimToken(t, issue, claim.RoleReviewer), Body: laterBody,
				}, r.started))
				rows, err := r.runner.listDue(ctx, issue, record.LaneRoleMessage, nil, r.started)
				if err != nil || len(rows) != 2 || rows[0].ID != r.prompt {
					t.Fatalf("role lane listed %+v, error %v; want the prompt %d first, then another due prompt", rows, err, r.prompt)
				}
				later := rows[1].ID
				before, ok := keptColumnsOf(t, r.pool, later)
				if !ok {
					t.Fatalf("later row %d was not queued", later)
				}
				r.runner.hold = func(row record.OutboxRow) bool {
					if row.ID == r.prompt && r.rewritten.CompareAndSwap(false, true) {
						if _, err := r.pool.Exec(ctx, `update outbox set payload = jsonb_set(payload, $2, $3) where id = $1`,
							row.ID, []string{tc.path}, tc.value); err != nil {
							t.Errorf("rewrite row %d: %v", row.ID, err)
						}
					}
					return false
				}
				if once {
					if err := r.runner.RunOnce(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					runLanes(t, r.runner, r.clock)
					testwait.Eventually(t, "the board ran, the role lane logged the unreadable prompt, and both lanes exited", func() bool {
						return r.boardRan() && r.lines() != 0 && liveLanes(r.runner) == 0
					})
				}
				if got, ok := keptColumnsOf(t, r.pool, later); !ok || got != before {
					t.Errorf("stale list ran or changed later row %d: present=%t, got %+v, want %+v", later, ok, got, before)
				}
				if publishes, _ := publisher.snapshot(); publishes != 0 {
					t.Errorf("unreadable head or its later row was published: got %d, want none", publishes)
				}
				if !r.boardRan() {
					t.Error("the readable board lane of the same issue did not finish")
				}
				head, ok := keptColumnsOf(t, r.pool, r.prompt)
				if !ok || head.Attempts != r.queued.Attempts || !head.NextAt.Equal(r.queued.NextAt) ||
					head.LastError != r.queued.LastError || head.LeaseToken != "" || head.LeaseUntil != nil {
					t.Fatalf("unreadable head changed beyond the rewrite: present=%t, stored=%+v", ok, head)
				}
				_, verdict := record.DecodeOutboxPayload(record.OutboxRow{ID: r.prompt, Issue: issue,
					Kind: record.OutboxKindCapPrompt, Payload: json.RawMessage(head.Payload)})
				if verdict == nil || verdict.Why != tc.why {
					t.Errorf("head's unreadable verdict = %v, want %s", verdict, tc.why)
				}
				if counts := r.runner.UnreadableRows(); len(counts) != 1 || counts[string(record.OutboxKindCapPrompt)] != 1 || r.lines() != 1 {
					t.Errorf("unreadable rows = %v, head warning lines = %d, want one prompt counted and logged once", counts, r.lines())
				}

				if _, err := r.pool.Exec(ctx, `update outbox set payload = $2 where id = $1`, r.prompt, r.queued.Payload); err != nil {
					t.Fatal(err)
				}
				if once {
					if err := r.runner.RunOnce(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					fireSweep(t, r.clock)
					testwait.Eventually(t, "both restored role-lane rows ran", func() bool {
						publishes, _ := publisher.snapshot()
						return publishes == 2 && liveLanes(r.runner) == 0
					})
				}
				if publishes, _ := publisher.snapshot(); publishes != 2 || r.lines() != 1 || len(r.runner.UnreadableRows()) != 0 {
					t.Errorf("after restoring the head: publishes=%d, warnings=%d, unreadable=%v; want both prompts, one warning, and no unreadable rows",
						publishes, r.lines(), r.runner.UnreadableRows())
				}
			})
		}
	}
}

// A real claim admits the row before the rewrite. Expose the rewritten payload in
// the returned row to exercise the descriptor's independent unreadable outcome.
type rewriteAtRunStore struct {
	record.Store
	first int64
}

func (s rewriteAtRunStore) ClaimRow(ctx context.Context, tx pgx.Tx, id int64, now time.Time, lease time.Duration) (record.OutboxRow, bool, error) {
	row, claimed, err := s.Store.ClaimRow(ctx, tx, id, now, lease)
	if err != nil || !claimed || id != s.first {
		return row, claimed, err
	}
	err = tx.QueryRow(ctx, `update outbox set payload = jsonb_set(payload, '{claim}', to_jsonb($2::text))
		where id = $1 returning payload`, id, outOfGrammarClaim).Scan(&row.Payload)
	return row, claimed, err
}

func TestAnUnreadableClaimedRowStopsOnlyItsLane(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, mode := range []string{"drain", "RunOnce"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			publisher := &holderPublisher{}
			r := newRewriteRace(t, publisher)
			r.runner.now, r.runner.clock = r.clock.Now, r.clock
			enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, issue, record.CapPrompt{
				Role: claim.RoleReviewer, Claim: mustClaimToken(t, issue, claim.RoleReviewer), Body: "The next role-lane prompt.",
			}, r.started))
			rows, err := r.runner.listDue(ctx, issue, record.LaneRoleMessage, nil, r.started)
			if err != nil || len(rows) != 2 || rows[0].ID != r.prompt {
				t.Fatalf("role lane listed %+v, error %v; want both prompts with %d first", rows, err, r.prompt)
			}
			later := rows[1].ID
			before, ok := keptColumnsOf(t, r.pool, later)
			if !ok {
				t.Fatalf("later row %d was not queued", later)
			}
			base := r.runner.records
			r.runner.records = rewriteAtRunStore{Store: base, first: r.prompt}
			pass := func() {
				t.Helper()
				if mode == "RunOnce" {
					if err := r.runner.RunOnce(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					r.runner.drain(ctx, record.LaneKey{Issue: issue, Lane: record.LaneRoleMessage}, nil)
					r.runner.drain(ctx, record.LaneKey{Issue: issue, Lane: record.LaneBoard}, nil)
				}
			}
			held := func() {
				t.Helper()
				if got, ok := keptColumnsOf(t, r.pool, later); !ok || got != before {
					t.Errorf("the unreadable claimed row let the lane change later row %d: present=%t, got %+v, want %+v", later, ok, got, before)
				}
				if publishes, _ := publisher.snapshot(); publishes != 0 {
					t.Errorf("the unreadable claimed row or its later row was published: got %d, want none", publishes)
				}
			}
			pass()
			r.kept("after the descriptor refused the claimed row", true)
			held()
			if !r.boardRan() {
				t.Error("the board lane did not run beside the held role lane")
			}
			enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, issue, record.MessagePost{
				Body: "The board lane runs while the refused claim is leased.",
			}, r.started))
			pass()
			r.kept("after a second wake during the refused claim's lease", true)
			held()
			if posted := r.client.postsTo(issue); posted != 2 || outboxRowsOfKind(t, r.pool, issue, record.OutboxKindDispatchMessage) != 0 {
				t.Errorf("the board lane posted %d messages on the two wakes, want two and none queued", posted)
			}
			r.runner.records = base
			r.clock.advance(outboxLease + time.Microsecond)
			pass()
			held()
			if counts := r.runner.UnreadableRows(); len(counts) != 1 || counts[string(record.OutboxKindCapPrompt)] != 1 || r.lines() != 1 {
				t.Errorf("after the lease expired: unreadable rows=%v, warning lines=%d; want one prompt counted and logged once", counts, r.lines())
			}
		})
	}
}

// rewriteBeforeReleaseHold commits a rewrite after the lane has claimed and
// decided to put back the readable snapshot, but before the store tries to put it back.
type rewriteBeforeReleaseHold struct {
	record.Store
	race *rewriteRace
}

func (s rewriteBeforeReleaseHold) HoldOutbox(ctx context.Context, tx pgx.Tx, id int64, token string, due time.Time, lastErr string) (bool, error) {
	if id == s.race.prompt {
		s.race.rewrite()
	}
	return s.Store.HoldOutbox(ctx, tx, id, token, due, lastErr)
}

func TestAReleaseHoldRefusesARewrittenRowAndStopsOnlyItsLane(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, mode := range []string{"drain", "RunOnce"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			publisher := &holderPublisher{}
			r := newRewriteRace(t, publisher)
			r.runner.now, r.runner.clock = r.clock.Now, r.clock
			r.runner.release = releasedMark(t)
			enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, issue, record.CapPrompt{
				Role: claim.RoleImplementer, Claim: mustClaimToken(t, issue, claim.RoleImplementer), Body: "The later prompt.",
			}, r.started))
			rows, err := r.runner.listDue(ctx, issue, record.LaneRoleMessage, nil, r.started)
			if err != nil || len(rows) != 2 || rows[0].ID != r.prompt {
				t.Fatalf("role lane listed %+v, error %v; want both prompts with %d first", rows, err, r.prompt)
			}
			later := rows[1].ID
			before, ok := keptColumnsOf(t, r.pool, later)
			if !ok {
				t.Fatalf("later row %d was not queued", later)
			}
			r.runner.records = rewriteBeforeReleaseHold{Store: r.runner.records, race: r}
			run := func() {
				t.Helper()
				if mode == "RunOnce" {
					if err := r.runner.RunOnce(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					r.runner.drain(ctx, record.LaneKey{Issue: issue, Lane: record.LaneRoleMessage}, nil)
					r.runner.drain(ctx, record.LaneKey{Issue: issue, Lane: record.LaneBoard}, nil)
				}
			}
			run()
			r.kept("after the release hold met the rewrite", true)
			if got, ok := keptColumnsOf(t, r.pool, later); !ok || got != before {
				t.Errorf("the refused release hold let the lane change later row %d: present=%t, got %+v, want %+v", later, ok, got, before)
			}
			if !r.boardRan() {
				t.Error("the board lane did not run beside the held role lane")
			}
			// A new wake while the first row's lease is still live must not make it
			// safe to act on a later row that now heads the due list.
			enqueueOutbox(t, r.pool, r.runner.records, mustOutboxRow(t, issue, record.MessagePost{
				Body: "The board lane runs on the second wake too.",
			}, r.started))
			run()
			r.kept("after a second wake during the lease", true)
			if got, ok := keptColumnsOf(t, r.pool, later); !ok || got != before {
				t.Errorf("a second wake during the lease changed later row %d: present=%t, got %+v, want %+v", later, ok, got, before)
			}
			if posted := r.client.postsTo(issue); posted != 2 || outboxRowsOfKind(t, r.pool, issue, record.OutboxKindDispatchMessage) != 0 {
				t.Errorf("the board lane posted %d messages on the two wakes, want two and none queued", posted)
			}
			if publishes, _ := publisher.snapshot(); publishes != 0 {
				t.Errorf("role-lane publications = %d, want none", publishes)
			}
		})
	}
}

type rewriteBeforeRetry struct {
	record.Store
	before func(int64)
}

func (s rewriteBeforeRetry) RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, lease string, nextAt time.Time, lastErr string, awaitsPodAt *time.Time) error {
	s.before(id)
	return s.Store.RetryOutbox(ctx, tx, id, lease, nextAt, lastErr, awaitsPodAt)
}

func TestARateLimitDeferralRefusesARewrittenRowAndStopsOnlyItsLane(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, mode := range []string{"drain", "RunOnce"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			runner, _, pool := runnerIn(t, phase.Reviewing, "needs_review", &holderPublisher{}, quietLogger())
			clock := microClock()
			now := clock.Now()
			runner.now, runner.clock, runner.tokens = clock.Now, clock, refusingOwnerTokens{}
			client := &postingDispatch{t: t}
			runner.dispatch = client
			runner.limits = map[githubrest.Budget]rateLimit{
				githubrest.BudgetCore: {row: 99, err: errors.New("test GitHub limit"), until: now.Add(2 * outboxLease)},
			}
			for _, number := range []int{7, 8} {
				enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, record.TaskPullRequestsClose{
					Generation: 1, Numbers: []int{number}, Comment: "Close the task pull request.",
				}, now))
			}
			list, err := runner.listDue(ctx, issue, record.LaneLifecycle, nil, now)
			if err != nil || len(list) != 2 {
				t.Fatalf("lifecycle lane listed %v (%v), want two closes", list, err)
			}
			head, later := list[0], list[1]
			before, ok := keptColumnsOf(t, pool, later.ID)
			if !ok {
				t.Fatalf("later row %d was not queued", later.ID)
			}
			rewritten := false
			runner.records = rewriteBeforeRetry{Store: runner.records, before: func(id int64) {
				if id != head.ID || rewritten {
					return
				}
				tag, err := pool.Exec(ctx, `update outbox set payload = payload || '{"crit":["probe-unknown"]}'::jsonb where id = $1`, id)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("rewrite the claimed head: %d rows, %v", tag.RowsAffected(), err)
				}
				rewritten = true
			}}
			for pass := 1; pass <= 3; pass++ {
				if pass == 3 {
					clock.advance(outboxLease + time.Microsecond)
				}
				enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, record.MessagePost{Body: "Other lane."}, now))
				if mode == "RunOnce" {
					if err := runner.RunOnce(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					runner.drain(ctx, record.LaneKey{Issue: issue, Lane: record.LaneLifecycle}, nil)
					runner.drain(ctx, record.LaneKey{Issue: issue, Lane: record.LaneBoard}, nil)
				}
				if !rewritten {
					t.Fatal("the limit did not defer the claimed head")
				}
				if got, ok := keptColumnsOf(t, pool, head.ID); !ok || got.Attempts != 0 || got.LastError != "" ||
					!got.NextAt.Equal(head.NextAt) || got.LeaseUntil == nil || !got.LeaseUntil.Equal(now.Add(outboxLease)) {
					t.Errorf("pass %d changed the refused head %d: present=%t, row=%+v", pass, head.ID, ok, got)
				}
				if got, ok := keptColumnsOf(t, pool, later.ID); !ok || got != before {
					t.Errorf("pass %d after the refused GitHub deferral changed later row %d: present=%t, got %+v, want %+v", pass, later.ID, ok, got, before)
				}
				if posted := client.postsTo(issue); posted != pass {
					t.Errorf("pass %d: the board lane posted %d messages, want %d", pass, posted, pass)
				}
			}
			if counts := runner.UnreadableRows(); counts[string(head.Kind)] != 1 {
				t.Errorf("after the lease lapsed: unreadable rows=%v, want one %s", counts, head.Kind)
			}
		})
	}
}

// afterUnfinishedRead runs the publication of a newly noticed lane after the
// sweep has read its snapshot, but before it can reconcile its warning history.
type afterUnfinishedRead struct {
	record.Store
	after func()
}

func (s afterUnfinishedRead) UnfinishedLanes(ctx context.Context, tx pgx.Tx, project string) ([]record.LaneKey, error) {
	lanes, err := s.Store.UnfinishedLanes(ctx, tx, project)
	if err == nil {
		s.after()
	}
	return lanes, err
}

func TestOutboxSweepKeepsWarningsFromANewlyNoticedLane(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := t.Context()
	logs := &syncBuffer{}
	r := &outbox{pool: pool, dispatchProject: "LEGION", log: jsonLogger(logs)}
	old := record.OutboxRow{ID: -1, Kind: "old-kind", Issue: "LEGION-101", Lane: record.LaneBoard}
	r.readableHead(record.LaneKey{Issue: old.Issue, Lane: old.Lane}, []record.OutboxRow{old})

	key := record.LaneKey{Issue: "LEGION-102", Lane: record.LaneBoard}
	var row record.OutboxRow
	r.records = afterUnfinishedRead{Store: record.NewStore(), after: func() {
		id := plantOutboxRow(t, pool, key.Issue, probeUnknownKind, key.Lane, `{}`, time.Now())
		row = record.OutboxRow{ID: id, Kind: probeUnknownKind, Issue: key.Issue, Lane: key.Lane, Payload: json.RawMessage(`{}`)}
		r.readableHead(key, []record.OutboxRow{row})
	}}
	r.wakeUnfinished(ctx)

	if counts := r.UnreadableRows(); len(counts) != 1 || counts[string(row.Kind)] != 1 {
		t.Errorf("sweep counts = %v, want the vanished lane gone and the new lane still counted", counts)
	}
	r.readableHead(key, []record.OutboxRow{row})
	n := 0
	for _, line := range loggedLines(t, logs.String(), outboxUnreadableLine) {
		if id, ok := line["row"].(float64); ok && int64(id) == row.ID {
			n++
		}
	}
	if n != 1 {
		t.Errorf("new row %d was logged %d times, want once", row.ID, n)
	}
}
