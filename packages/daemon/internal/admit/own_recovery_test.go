package admit

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheDaemonRunsItsOwnRecovery(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	compact := admitRecoveryStep{"took-nothing", "compact", 1}
	fresh := admitRecoveryStep{"claim-unreachable", "fresh_session", 1}
	for _, tc := range []struct {
		name         string
		state        supervise.ClaimState
		noController bool
	}{
		{name: "ready", state: supervise.StateReady},
		{name: "idle", state: supervise.StateIdle},
		{name: "idle without a controller", state: supervise.StateIdle, noController: true},
		{name: "working, then idle", state: supervise.StateWorking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := architectWakeRoot(root)
			fixture.state = tc.state
			fixture.queuedAt, fixture.confirmed = fixedNow.Add(-pastTheHandshake), false
			r := newAdmitRecoveryRig(t, fixture, !tc.noController)
			if tc.state == supervise.StateWorking {
				if got := architectStallArmsOf(t, r.pool, r.admission, root); !slices.Equal(got, []record.ArchitectStallArm{record.ArchitectTookNothing}) {
					t.Fatalf("working architect's stall arms = %v, want took-nothing to hold before admission decides to do nothing", got)
				}
				r.sweep("working architect gets no recovery step or notice", 0, nil)
				var messages int
				if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1
					and kind in ('controller_notice', 'notice', 'agent_message', 'role_message', 'dispatch_message', 'hook_prompt')`,
					root).Scan(&messages); err != nil || messages != 0 {
					t.Fatalf("working architect's queued notices and messages = %d, %v; want none", messages, err)
				}
				r.mark()
				if got := architectWakeMarks(t, r.pool, root, fixture.generation); len(got) != 0 {
					t.Fatalf("working architect's notice marks = %v, want none before the claim goes idle", got)
				}
				if _, err := r.pool.Exec(t.Context(), `update claims set state = 'idle' where token = $1`, string(r.token)); err != nil {
					t.Fatal(err)
				}
			}
			r.tookNothingLadder(compact, tc.noController)
		})
	}

	for _, keepSession := range []bool{true, false} {
		name := "queued with a kept session"
		if !keepSession {
			name = "queued without a kept session"
		}
		t.Run(name, func(t *testing.T) {
			fixture := architectWakeRoot(root)
			fixture.state, fixture.queuedAt, fixture.confirmed = supervise.StateQueued, fixedNow.Add(-pastTheHandshake), false
			r := newAdmitRecoveryRig(t, fixture, true)
			if !keepSession {
				if _, err := r.pool.Exec(t.Context(), `update claims set session = '', session_file = '' where token = $1`, string(r.token)); err != nil {
					t.Fatal(err)
				}
				r.session = ""
			}
			r.sweep("queued untaken work queues compaction", 0, []admitRecoveryStep{compact})
			r.mark(admitRecoveryMark{compact, "queued"})
		})
	}

	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		pending bool
		backoff bool
	}{
		{name: "failed architect", state: supervise.StateFailed},
		{name: "failed architect with untaken work", state: supervise.StateFailed, pending: true},
		{name: "queued architect whose start failed and backed off", state: supervise.StateQueued, pending: true, backoff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := architectWakeRoot(root)
			fixture.state, fixture.task = tc.state, tc.pending
			fixture.queuedAt, fixture.confirmed = fixedNow.Add(-pastTheHandshake), false
			r := newAdmitRecoveryRig(t, fixture, true)
			var startIDs []int64
			if tc.backoff {
				inTx(t, r.pool, func(tx pgx.Tx) {
					row, err := record.NewOutboxRow(root, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect,
						Generation: fixture.generation, Task: seededArchitectTask(root), Entry: seededEntry}, r.now)
					if err != nil {
						t.Fatal(err)
					}
					if err := record.NewStore().Enqueue(t.Context(), tx, row); err != nil {
						t.Fatal(err)
					}
				})
				startIDs = r.checkOutbox("ordinary start before its first launch", 1, nil, nil).starts
				r.backOffStart(startIDs[0])
			}
			out := r.sweep("unreachable claim queues only fresh_session", len(startIDs), []admitRecoveryStep{fresh})
			if !slices.Equal(out.starts, startIDs) {
				t.Fatalf("ordinary starts after recovery was queued = %v, want the same rows %v", out.starts, startIDs)
			}
			r.mark(admitRecoveryMark{fresh, "queued"})
			again := r.sweep("unreachable claim already has a queued recovery", len(startIDs), []admitRecoveryStep{fresh})
			if again.steps[0] != out.steps[0] {
				t.Fatalf("second sweep rewrote fresh_session row %d as %d", out.steps[0], again.steps[0])
			}
			r.mark(admitRecoveryMark{fresh, "queued"})
		})
	}

	t.Run("no architect claim", func(t *testing.T) {
		fixture := architectWakeRoot(root)
		fixture.claimed, fixture.task = false, false
		fixture.raisedAt = fixedNow.Add(-pastTheHandshake)
		r := newAdmitRecoveryRig(t, fixture, true)
		out := r.sweep("no claim gets a notice and the ordinary start", 1, nil, record.ArchitectClaimUnreachable)
		if !strings.Contains(out.reasons[0], "no architect claim") {
			t.Fatalf("notice for missing claim = %q, want it to say there is no claim", out.reasons[0])
		}
		r.mark()
	})

	t.Run("a wait on a person, then its answer", func(t *testing.T) {
		fixture := architectWakeRoot(root)
		fixture.state, fixture.task = supervise.StateFailed, false
		fixture.stands, fixture.awaiting = phase.AwaitingPerson, &record.Awaiting{Ask: "ask-q", Since: seqMark(10)}
		r := newAdmitRecoveryRig(t, fixture, false)
		r.sweep("no controller hears the wait before registration", 0, nil)
		r.mark()
		registerController(t, r.pool)
		first := r.sweep("first waiting pass writes one architect-stalled notice", 0, nil, record.ArchitectClaimUnreachable)
		if !strings.Contains(first.reasons[0], "waits on a person") {
			t.Fatalf("waiting notice = %q, want it to name the wait on a person", first.reasons[0])
		}
		r.mark()
		second := r.sweep("second waiting pass writes no second notice", 0, nil, record.ArchitectClaimUnreachable)
		if second.noticeIDs[0] != first.noticeIDs[0] {
			t.Fatalf("second waiting pass replaced notice %d with %d", first.noticeIDs[0], second.noticeIDs[0])
		}
		r.mark()
		if got := architectWakeMarks(t, r.pool, root, fixture.generation); !slices.Equal(got, []record.ArchitectStallArm{record.ArchitectClaimUnreachable}) {
			t.Fatalf("waiting notice mark = %v, want claim-unreachable before the person's answer", got)
		}
		r.finishNotice(first.noticeIDs[0])
		r.sweep("the delivered waiting notice is not sent again", 0, nil)
		r.mark()

		applyFact(t, r.pool, r.admission, "answer", answeredBy("ask-q", 11))
		if got := issue(t, r.pool, root); got.Awaiting != nil || got.TreeRun() != fixture.generation {
			t.Fatalf("answer leaves wait %+v at run %d, want no wait at the original run %d", got.Awaiting, got.TreeRun(), fixture.generation)
		}
		start := r.checkOutbox("the answer's ordinary start", 1, nil, nil).starts[0]
		r.backOffStart(start)
		out := r.sweep("the failed start after the answer queues fresh_session", 1, []admitRecoveryStep{fresh})
		r.mark(admitRecoveryMark{fresh, "queued"})
		// Keep the failed ordinary start in the outbox: it is not the recovery, and the
		// unreachable arm must still hold after the recovery outcome is recorded.
		r.ran(out.steps[0], fresh, "ses_recovered")
		r.now = r.now.Add(11 * time.Minute)
		after := r.sweep("one more architect-stalled notice after the ladder", 1, nil, record.ArchitectClaimUnreachable)
		assertAdmitRecoveryReason(t, after.reasons[0], false)
		r.mark(admitRecoveryMark{fresh, "spent"})
		r.sweep("the spent ladder cannot send a third notice", 1, nil, record.ArchitectClaimUnreachable)
		r.mark(admitRecoveryMark{fresh, "spent"})
		r.finishNotice(after.noticeIDs[0])
		r.sweep("the spent ladder stays quiet after its notice is delivered", 1, nil)
		r.mark(admitRecoveryMark{fresh, "spent"})
	})
}

type admitRecoveryStep struct {
	caseName string
	op       string
	step     int
}

type admitRecoveryMark struct {
	admitRecoveryStep
	outcome string
}

type admitRecoveryRows struct {
	starts, steps, noticeIDs []int64
	reasons                  []string
}

type admitRecoveryRig struct {
	t         *testing.T
	pool      *pgxpool.Pool
	admission *Admission
	root      string
	token     claim.Token
	now       time.Time
	session   string
	claimed   bool
}

func newAdmitRecoveryRig(t *testing.T, fixture architectWakeFixture, controller bool) *admitRecoveryRig {
	t.Helper()
	pool := migratedPool(t)
	if controller {
		registerController(t, pool)
	}
	seedArchitectWakeRoot(t, pool, fixture)
	r := &admitRecoveryRig{t: t, pool: pool, admission: quiet(t, 1), root: fixture.key,
		token: architectToken(t, fixture.key), now: fixedNow, claimed: fixture.claimed}
	if fixture.claimed {
		r.session = "ses_worker"
	}
	r.admission.now = func() time.Time { return r.now }
	return r
}

func (r *admitRecoveryRig) tookNothingLadder(compact admitRecoveryStep, noController bool) {
	r.t.Helper()
	fresh := admitRecoveryStep{"took-nothing", "fresh_session", 2}
	first := r.sweep("took-nothing queues compact", 0, []admitRecoveryStep{compact})
	r.mark(admitRecoveryMark{compact, "queued"})
	r.now = r.now.Add(11 * time.Minute)
	again := r.sweep("elapsed bound without a compaction outcome does not advance", 0, []admitRecoveryStep{compact})
	if again.steps[0] != first.steps[0] {
		r.t.Fatalf("sweep rewrote the pending compaction row %d as %d", first.steps[0], again.steps[0])
	}
	r.mark(admitRecoveryMark{compact, "queued"})
	r.ran(first.steps[0], compact, "")
	r.now = r.now.Add(9 * time.Minute)
	r.sweep("inside the bound after compaction", 0, nil)
	r.mark(admitRecoveryMark{compact, "ran"})
	r.now = r.now.Add(2 * time.Minute)
	second := r.sweep("past the compaction bound queues fresh_session", 0, []admitRecoveryStep{fresh})
	r.mark(admitRecoveryMark{fresh, "queued"})
	r.ran(second.steps[0], fresh, "ses_recovered")
	r.now = r.now.Add(9 * time.Minute)
	r.sweep("inside the bound after fresh_session", 0, nil)
	r.mark(admitRecoveryMark{fresh, "ran"})
	r.now = r.now.Add(2 * time.Minute)
	if noController {
		if got := architectStallArmsOf(r.t, r.pool, r.admission, r.root); !slices.Equal(got, []record.ArchitectStallArm{record.ArchitectTookNothing}) {
			r.t.Fatalf("stall arms with no controller registered = %v, want took-nothing so the exhausted ladder has a notice due", got)
		}
		r.sweep("no controller means no notice or spend", 0, nil)
		r.mark(admitRecoveryMark{fresh, "ran"})
		if got := architectWakeMarks(r.t, r.pool, r.root, architectWakeGeneration); len(got) != 0 {
			r.t.Fatalf("notice marks without a controller = %v, want none before registration", got)
		}
		registerController(r.t, r.pool)
	}
	told := r.sweep("exhausted ladder sends one notice, not another step", 0, nil, record.ArchitectTookNothing)
	assertAdmitRecoveryReason(r.t, told.reasons[0], true)
	r.mark(admitRecoveryMark{fresh, "spent"})
	r.sweep("the spent ladder cannot write a second notice", 0, nil, record.ArchitectTookNothing)
	r.mark(admitRecoveryMark{fresh, "spent"})
}

func (r *admitRecoveryRig) sweep(pass string, starts int, steps []admitRecoveryStep, notices ...record.ArchitectStallArm) admitRecoveryRows {
	r.t.Helper()
	applySweep(r.t, r.pool, r.admission, pass)
	return r.checkOutbox(pass, starts, steps, notices)
}

// Read the session first, then the outbox. The mark assertion must come last so the base
// overlay fails on the old admission decision, not because the recovery table is missing.
func (r *admitRecoveryRig) checkOutbox(pass string, starts int, steps []admitRecoveryStep, notices []record.ArchitectStallArm) admitRecoveryRows {
	r.t.Helper()
	ctx := r.t.Context()
	var session string
	err := r.pool.QueryRow(ctx, `select session from claims where token = $1`, string(r.token)).Scan(&session)
	if r.claimed && (err != nil || session != r.session) || !r.claimed && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("%s: claim session = %q, %v; want claim present %t with session %q", pass, session, err, r.claimed, r.session)
	}
	rows, err := r.pool.Query(ctx, `select id, kind, coalesce(payload->>'op', ''),
		coalesce(payload->'recovery'->>'case', ''), coalesce((payload->'recovery'->>'step')::int, 0),
		coalesce(payload->>'reason', ''), coalesce(payload->>'role', ''), coalesce(payload->>'claim', '')
		from outbox where issue = $1 and
		((kind = 'supervise' and payload->>'op' in ('start', 'compact', 'fresh_session')) or
		 (kind = 'controller_notice' and payload->>'kind' = 'architect-stalled')) order by id`, r.root)
	if err != nil {
		r.t.Fatalf("%s: read admission outbox: %v", pass, err)
	}
	defer rows.Close()
	var out admitRecoveryRows
	var got []admitRecoveryStep
	for rows.Next() {
		var id int64
		var kind, reason, role, token string
		var step admitRecoveryStep
		if err := rows.Scan(&id, &kind, &step.op, &step.caseName, &step.step, &reason, &role, &token); err != nil {
			r.t.Fatalf("%s: read admission outbox row: %v", pass, err)
		}
		if role != string(claim.RoleArchitect) || token != "" && token != string(r.token) {
			r.t.Fatalf("%s: outbox row %d targets role %q claim %q, want the root's architect %s", pass, id, role, token, r.token)
		}
		switch {
		case kind == "controller_notice":
			out.noticeIDs = append(out.noticeIDs, id)
			out.reasons = append(out.reasons, reason)
		case step.op == "start":
			out.starts = append(out.starts, id)
		default:
			out.steps = append(out.steps, id)
			got = append(got, step)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("%s: read admission outbox: %v", pass, err)
	}
	if !slices.Equal(got, steps) || len(out.reasons) != len(notices) || len(out.starts) != starts {
		r.t.Fatalf("%s: outbox has recovery steps %+v, architect-stalled notices %q and %d ordinary starts; want steps %+v, notices %v and %d starts",
			pass, got, out.reasons, len(out.starts), steps, notices, starts)
	}
	for i, arm := range notices {
		if !strings.HasPrefix(out.reasons[i], arm.Words()+":") || !strings.Contains(out.reasons[i], r.root) {
			r.t.Fatalf("%s: notice = %q, want it to name arm %q and issue %s", pass, out.reasons[i], arm, r.root)
		}
	}
	return out
}

func assertAdmitRecoveryReason(t *testing.T, reason string, compacted bool) {
	t.Helper()
	words := strings.NewReplacer("_", " ", "-", " ").Replace(strings.ToLower(reason))
	if compacted && !strings.Contains(words, "compact") || !strings.Contains(words, "fresh session") && !strings.Contains(words, "new session") {
		t.Fatalf("exhausted ladder notice = %q, want it to name fresh_session (and compact when it ran: %t)", reason, compacted)
	}
}

func (r *admitRecoveryRig) mark(want ...admitRecoveryMark) {
	r.t.Helper()
	got, err := recoveryMarkRow(r.t, r.pool, r.token)
	var pgErr *pgconn.PgError
	if len(want) == 0 && errors.As(err, &pgErr) && pgErr.Code == "42P01" {
		// The base cannot have a mark. Let the later outbox assertion find the changed decision.
		return
	}
	if err != nil || !slices.Equal(got, want) {
		r.t.Fatalf("recovery marks for %s = %+v, %v; want %+v", r.token, got, err, want)
	}
}

func recoveryMarkRow(t *testing.T, pool *pgxpool.Pool, token claim.Token) ([]admitRecoveryMark, error) {
	rows, err := pool.Query(t.Context(), `select recovery, op, step, outcome from recoveries where claim = $1 order by recovery`, string(token))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (admitRecoveryMark, error) {
		var mark admitRecoveryMark
		err := row.Scan(&mark.caseName, &mark.op, &mark.step, &mark.outcome)
		return mark, err
	})
}

func (r *admitRecoveryRig) lease(tx pgx.Tx, id int64) record.OutboxRow {
	r.t.Helper()
	row, ok, err := record.NewStore().ClaimRow(r.t.Context(), tx, id, r.now, time.Minute)
	if err != nil || !ok {
		r.t.Fatalf("lease outbox row %d: %t, %v", id, ok, err)
	}
	return row
}

func (r *admitRecoveryRig) finishNotice(id int64) {
	r.t.Helper()
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		row := r.lease(tx, id)
		if err := record.NewStore().FinishLeasedOutbox(r.t.Context(), tx, row.ID, row.LeaseToken); err != nil {
			r.t.Fatalf("finish delivered notice %d: %v", id, err)
		}
	})
}

// backOffStart records a failed ordinary launch using the same outbox retry and last-start
// evidence as the real launcher; the claim's state was seeded separately for each case.
func (r *admitRecoveryRig) backOffStart(id int64) {
	r.t.Helper()
	ctx := r.t.Context()
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		row := r.lease(tx, id)
		if _, err := tx.Exec(ctx, `update claims set last_start_row = $2 where token = $1`, string(r.token), id); err != nil {
			r.t.Fatal(err)
		}
		if err := record.NewStore().RetryOutbox(ctx, tx, row.ID, row.LeaseToken, r.now.Add(time.Minute), "launch failed", nil); err != nil {
			r.t.Fatalf("back off failed start %d: %v", id, err)
		}
	})
}

// ran is the executor's finished-record fixture. This package drives admission only; the
// daemon test drives the operations themselves, including a queued claim's compact fallback.
func (r *admitRecoveryRig) ran(id int64, step admitRecoveryStep, session string) {
	r.t.Helper()
	ctx := r.t.Context()
	inTx(r.t, r.pool, func(tx pgx.Tx) {
		// The admission rule runs independently of a lifecycle lane. Remove only the recovery
		// row we already observed; a backed-off ordinary start of the same claim may still wait.
		tag, err := tx.Exec(ctx, `delete from outbox where id = $1 and kind = 'supervise' and payload->>'op' = $2`, id, step.op)
		if err != nil || tag.RowsAffected() != 1 {
			r.t.Fatalf("finish recovery row %d (%s): %d rows, %v", id, step.op, tag.RowsAffected(), err)
		}
		tag, err = tx.Exec(ctx, `update recoveries set outcome = 'ran', ended_at = $4,
			acting_launch = (select generation from claims where token = $1)
			where claim = $1 and recovery = $2 and step = $3 and outcome = 'queued'`, string(r.token), step.caseName, step.step, r.now)
		if err != nil || tag.RowsAffected() != 1 {
			r.t.Fatalf("record outcome of %+v: %d marks, %v", step, tag.RowsAffected(), err)
		}
		if session != "" {
			if _, err := tx.Exec(ctx, `update claims set session = $2, session_file = $3, generation = generation + 1, last_ready = $4
				where token = $1`, string(r.token), session, "/sessions/"+session+".jsonl", r.now); err != nil {
				r.t.Fatalf("record new session: %v", err)
			}
		}
	})
	if session != "" {
		r.session = session
	}
}
