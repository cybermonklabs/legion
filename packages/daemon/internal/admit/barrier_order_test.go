package admit

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// waitBehindOrDone waits until a backend waits on a lock the backend pid() holds, or done answers,
// and reports whether done answered first, with its error.
func waitBehindOrDone(t *testing.T, direct *pgxpool.Pool, what string, pid func() int32, done <-chan error) (bool, error) {
	t.Helper()
	var ended bool
	var err error
	testwait.Eventually(t, what, func() bool {
		select {
		case err = <-done:
			ended = true
			return true
		default:
		}
		var blocked bool
		if scan := direct.QueryRow(context.Background(), "select exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))",
			pid()).Scan(&blocked); scan != nil {
			t.Fatalf("read whether a backend waits on backend %d: %v", pid(), scan)
		}
		return blocked
	})
	return ended, err
}

// A rank read applies, through intake.ApplyFact with admission's handler, with its commit held on
// the server (commitGate) while a rank ask is outstanding. A Dispatch issue fact of the holder,
// whose sequence the answer's read set names, applies through a second store pool on the same
// database, so the two meet only at the database's barrier and not at one process's fact gate: it
// waits on the barrier (pg_locks) until the test opens the gate. Then it applies, reads the
// committed decision, and marks it unread with the reason "A newer Dispatch observation changed
// <key>." The negative control gives the rank read and the issue fact the shared barrier with no
// fence (treelock.SharedUnfencedForTests): the issue fact then takes it while the rank read's
// commit is held, reads no decision yet, writes no Unread and appends to the journal, which the
// rank read's commit hook then clears; the stale decision stays accepted, and the test fails.
func TestARankObservationDuringARankReadIsNotLost(t *testing.T) {
	t.Parallel()
	const holder = "LEGION-9"
	dsn := testpg.Clone(t, "legion_admit_test")
	direct := openOutcomePool(t, dsn)
	reading := testpg.ForProject(openOutcomePool(t, dsn), testpg.Project).(*store.Pool)
	observing := testpg.ForProject(openOutcomePool(t, dsn), testpg.Project).(*store.Pool)
	a := quiet(t, 1)
	seedQuietRoot(t, direct, holder, "C", phase.Implementing)
	seedWaiting(t, direct, rankFirst, "A")
	rankBoot(t, direct, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, direct, a, ask, record.PriorityFirst)
	gate := newCommitGate(t, direct)

	var pid atomic.Int32
	read := applying(reading, "test-rank", "rank-read-held", intake.RankDecisionRead{Ask: ask, Answer: &answer}, a, gateWrite{pid: &pid})
	gate.waitBlockedBy(t, "the rank read's commit to wait at the commit gate", pid.Load, gate.pid)
	row := issue(t, direct, holder)
	move := applying(observing, "rank-test", "move-during-read", intake.DispatchIssue{Key: holder, Seq: answer.ReadSet.Issues[holder] + 1,
		Type: "issue.updated", Status: row.DispatchStatus, Title: row.Title, Rank: "D", ResolvedRepo: row.Repo, HandedOver: handed}, a.engine, a)
	moved, err := waitBehindOrDone(t, direct, "the holder's issue fact to wait behind the rank read or to end", pid.Load, move)
	if moved && err != nil {
		t.Fatalf("the holder's issue fact = %v", err)
	}
	gate.open(t)
	if err := testwait.Receive(t, "the rank read to return", read); err != nil {
		t.Fatalf("the rank read = %v", err)
	}
	if !moved {
		if err := testwait.Receive(t, "the holder's issue fact to return", move); err != nil {
			t.Fatalf("the holder's issue fact = %v", err)
		}
	}
	const reason = "A newer Dispatch observation changed " + holder + "."
	if got := readTestRank(t, direct, a); got.Unread == nil || got.Unread.Reason != reason {
		t.Fatalf("the rank state after the read and the holder's newer fact = decision %+v, unread %+v; want it unread for %q", got.Decision, got.Unread, reason)
	}
}

// An owed pass takes the moment it began (the fact's start, read after its barrier and keys are
// held) as the latest an unsettled pass can have committed. That holds because every pass holds
// the barrier exclusive, and PostgreSQL grants the barrier, shared or exclusive, only once an
// exclusive holder's transaction has ended on the server, even one whose commit reply was lost.
// Here a tick's commit is held on the server (commitGate) and its reply is lost, so the tick is
// unsettled; the owed pass applied next waits on the barrier until the test opens the gate at
// second 3, and the bound its commit records ends there, not before. The facts apply through
// intake.ApplyFact on store pools, so the runner and the barrier apply. The negative control gives
// the tick and the owed pass the shared barrier with no fence (treelock.SharedUnfencedForTests):
// the owed pass then takes it while the tick's commit is still held, its bound comes out at second
// 2, before the gate opened, and the test fails.
func TestAnOwedPassBoundsAnAmbiguousPassAfterItsCommit(t *testing.T) {
	t.Parallel()
	r := newOutcomeRig(t)
	gate := newCommitGate(t, r.direct)
	r.owe(t, r.direct, 2)

	r.clock.Set(second(1))
	var pid atomic.Int32
	tick := r.tick("tick-held-at-its-commit", gateWrite{pid: &pid})
	gate.waitBlockedBy(t, "the tick's commit to wait at the commit gate", pid.Load, gate.pid)
	r.fault.Refuse(true)
	if err := testwait.Receive(t, "the tick to return", tick); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the tick whose commit was held = %v, want pg.ErrCommitOutcomeUnknown", err)
	}

	r.clock.Set(second(2))
	owed := applying(r.shared, "owed-pass", "owed-behind-the-held-commit", intake.OwedPass{}, r.admission)
	// The owed pass either waits on the barrier the tick's transaction holds, or, where nothing
	// holds it back, has applied already.
	done, err := waitBehindOrDone(t, r.direct, "the owed pass to wait behind the tick's transaction or to end", pid.Load, owed)
	if done && err != nil {
		t.Fatalf("the owed pass = %v", err)
	}
	r.clock.Set(second(3))
	gate.open(t)
	if !done {
		if err := testwait.Receive(t, "the owed pass to return", owed); err != nil {
			t.Fatalf("the owed pass behind the held commit = %v, want nil", err)
		}
	}
	_, passes := r.timer.told()
	if len(passes) != 1 {
		t.Fatalf("the timer was told of %+v, want the tick's bound alone", passes)
	}
	if bound := passes[0]; bound.Fact != "intake.ControllerTick" || bound.Ended.Before(second(3)) {
		t.Fatalf("the owed pass bounded the tick's end at %s, before the gate opened at %s: it took the barrier while the tick's commit was held",
			bound.Ended.Format("15:04:05"), second(3).Format("15:04:05"))
	}
}
