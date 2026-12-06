package workflow

// The record's ask names the launch a row of it was last delivered to
// (record.MergeForward.SentLaunch), which every send of the ask again reads: a launch it names is
// told already. So it names a launch only once a row reached it, at the row's delivered end
// (MergeForwardAskEnded), never at the queue: a row that then ends undelivered leaves nothing to
// take back, and the launch it was sent at is told again.

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// askRowEnds is the daemon's executor ending LEGION-208's queued ask row, whatever role it asks:
// under the fact lock (intake.SerializeFacts) the row leaves the outbox, and the workflow settles
// its end (MergeForwardAskEnded) with the claim the row reached, its role's own claim, the one the
// executor publishes the row to (the daemon's roleToken, claim.NewToken), delivered and told, the
// launch the delivery reached (0 for an undelivered row), and launch, the claim's launch as the
// executor reads it at the end.
func askRowEnds(t *testing.T, pool *pgxpool.Pool, engine *Engine, delivered bool, told, launch uint64) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		var payload []byte
		if err := tx.QueryRow(ctx, `delete from outbox where kind = $1 and issue = 'LEGION-208' and payload->>'step' = $2 returning payload`,
			string(record.OutboxKindMergeForward), string(record.MergeForwardAsk)).Scan(&payload); err != nil {
			return err
		}
		var ask record.MergeForwardMessage
		if err := json.Unmarshal(payload, &ask); err != nil {
			return err
		}
		reached, err := claim.NewToken("legion", "LEGION-208", ask.Role)
		if err != nil {
			return err
		}
		_, err = MergeForwardAskEnded(ctx, engine.store, tx, "LEGION-208", ask, reached, delivered, told, launch, engine.now())
		return err
	})
}

// sentAgainAtLaunch2 is LEGION-208 on the default steps in testing with the implementer asked and
// the tester held by a daemon before this one (testerHeldWhileTheImplementerMerges), the ask
// delivered to the implementer's launch 1, and the ready of its launch 2 sending the ask again: one
// ask row queued for launch 2, and the record's ask still told launch 1, since no row has reached
// launch 2 yet.
func sentAgainAtLaunch2(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testerHeldWhileTheImplementerMerges(t)
	asksDelivered(t, pool, 1)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), implementerReady(2))
	why := record.ConflictRequiresCurrent
	want := []record.MergeForwardMessage{heldIn(claim.RoleTester, phase.Testing, why), sentAgain(implementerAsked(phase.Testing, why), 2)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the ready of launch 2 the merge-forward messages are %+v, want %+v", got, want)
	}
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.SentLaunch != 1 {
		t.Fatalf("after the ready of launch 2 the record's ask is %+v, want it still told launch 1", mf)
	}
	return pool
}

// The row sent again at launch 2 ends undelivered while the merge is still owed and the claim is
// still at launch 2: the executor read the row as ending, and by the end, under the fact lock, the
// ask is owed again. Nothing told launch 2, and the record does not name it, so the end sends it
// the ask once more, as a row sent at launch 2. A record that named launch 2 from the queue on
// would skip launch 2 at the end, and no ready of launch 2 comes again.
func TestAnAskRowEndedUndeliveredLeavesItsLaunchToBeToldAgain(t *testing.T) {
	t.Parallel()
	pool := sentAgainAtLaunch2(t)
	askRowEnds(t, pool, readsAfter(3*time.Minute), false, 0, 2)
	why := record.ConflictRequiresCurrent
	want := []record.MergeForwardMessage{heldIn(claim.RoleTester, phase.Testing, why), sentAgain(implementerAsked(phase.Testing, why), 2)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("after the undelivered end the merge-forward messages are %+v, want %+v: launch 2 is told the ask", got, want)
	}
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.SentLaunch != 1 {
		t.Errorf("after the undelivered end the record's ask is %+v, want it still told launch 1", mf)
	}
}

// The end of a row sends the ask again on the pull request the row names by its number, whatever
// task its branch holds or none. LEGION-208, a run with no plan rows, has its row of #42 sent again
// at launch 2 (sentAgainAtLaunch2); #42 stands on legion/LEGION-208.b, a branch no task holds, as
// an earlier generation's task left it, beside #41 open on the issue's own branch with no ask, and
// neither names a task. The row ends undelivered at launch 2, so the end sends #42's ask to launch
// 2 once more.
//
// The fault it catches is the end reading the issue's first pull request that names no task
// (askAgainNamingNoTask) in place of the one its row names: #41, which owes no merge, so launch 2
// is never told #42's ask.
func TestAnAskRowsEndAsksAgainOnThePullRequestItNames(t *testing.T) {
	t.Parallel()
	pool := sentAgainAtLaunch2(t)
	if _, err := pool.Exec(t.Context(), "update pull_requests set branch = 'legion/LEGION-208.b' where issue = 'LEGION-208' and number = 42"); err != nil {
		t.Fatalf("move #42 onto a branch no task holds: %v", err)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 41,
		Branch: "legion/LEGION-208", HeadSHA: "other-head", Failing: []string{}})
	askRowEnds(t, pool, readsAfter(3*time.Minute), false, 0, 2)
	why := record.ConflictRequiresCurrent
	want := []record.MergeForwardMessage{heldIn(claim.RoleTester, phase.Testing, why), sentAgain(implementerAsked(phase.Testing, why), 2)}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("after the undelivered end the merge-forward messages are %+v, want %+v: launch 2 is told #42's ask", got, want)
	}
}

// The row sent again at launch 2 is delivered and its end names no launch told. It is still taken
// as told to the launch it was sent at: the record's ask names launch 2, and the end sends launch 2
// nothing more. Recording nothing for it would send the ask to launch 2 again at this end, and at
// the end of every such row after it.
func TestASentAgainRowDeliveredWithNoLaunchToldIsToldItsLaunch(t *testing.T) {
	t.Parallel()
	pool := sentAgainAtLaunch2(t)
	askRowEnds(t, pool, readsAfter(3*time.Minute), true, 0, 2)
	if got := toldWho(mergeForwardMessages(t, pool)); !reflect.DeepEqual(got, []string{"tester hold"}) {
		t.Errorf("after the delivery the merge-forward messages are %v, want [tester hold]: launch 2 was told", got)
	}
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.SentLaunch != 2 {
		t.Errorf("after the delivery the record's ask is %+v, want it told launch 2", mf)
	}
}

// A newer ask replaced the one the row was sent for before the row was delivered: the head moved,
// and a daemon before this one asked a merge forward of the new head and told the implementer's
// launch 1. The older row's delivery to launch 2 told launch 2 the old head's merge, not the new
// one's, so it records nothing on the newer ask, and the end sends the newer ask to launch 2.
func TestAnOlderAskRowDeliveredRecordsNothingOnANewerAsk(t *testing.T) {
	t.Parallel()
	pool := sentAgainAtLaunch2(t)
	pr := recordedPR(t, pool, "LEGION-208")
	newer := *pr.MergeForward
	newer.Head, newer.SentLaunch, newer.AskedAt = forwardHead, 1, newer.AskedAt.Add(time.Minute)
	pr.HeadSHA, pr.MergeForward = forwardHead, &newer
	seedPR(t, pool, pr)
	askRowEnds(t, pool, readsAfter(3*time.Minute), true, 2, 2)
	why := record.ConflictRequiresCurrent
	toNewer := sentAgain(implementerAsked(phase.Testing, why), 2)
	toNewer.Head = forwardHead
	want := []record.MergeForwardMessage{heldIn(claim.RoleTester, phase.Testing, why), toNewer}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("after the older row's delivery the merge-forward messages are %+v, want %+v: the newer ask is sent to launch 2", got, want)
	}
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.Head != forwardHead || mf.SentLaunch != 1 {
		t.Errorf("after the older row's delivery the record's ask is %+v, want the newer ask of %s, still told launch 1", mf, forwardHead)
	}
}

// The record holds a newer ask of the same head and role, as made by a daemon before this one.
// The newer ask's own row told launch 2. The older row then ends undelivered while the claim is
// still at launch 2: launch 2 was told, by the newer ask's row, so the end sends it nothing and
// the record keeps launch 2. An end that read the newer ask as the row's own and took its launch
// back would send launch 2 the ask a second time.
func TestAnOlderAskRowEndedUndeliveredLeavesANewerAskOfItsHeadAsItIs(t *testing.T) {
	t.Parallel()
	pool := sentAgainAtLaunch2(t)
	pr := recordedPR(t, pool, "LEGION-208")
	newer := *pr.MergeForward
	newer.SentLaunch, newer.AskedAt = 2, newer.AskedAt.Add(time.Minute)
	pr.MergeForward = &newer
	seedPR(t, pool, pr)
	askRowEnds(t, pool, readsAfter(3*time.Minute), false, 0, 2)
	if got := toldWho(mergeForwardMessages(t, pool)); !reflect.DeepEqual(got, []string{"tester hold"}) {
		t.Errorf("after the older row's end the merge-forward messages are %v, want [tester hold]: the newer ask's row told launch 2", got)
	}
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || !mf.AskedAt.Equal(newer.AskedAt) || mf.SentLaunch != 2 {
		t.Errorf("after the older row's end the record's ask is %+v, want the newer ask, told launch 2", mf)
	}
}

// The pull request closes while the row sent again at launch 2 is queued, and the row ends
// undelivered on the closed pull request, which sends nothing. A same-head reopen keeps the
// recorded ask and sends it again to launch 2 with the tester held (askAtReopen). Reconfirming
// the conflict asks nothing afresh: the merge is still owed and a new ask does not interrupt
// the tester's round (classify.ConflictDefersForRound).
func TestAnAskRowEndedOnAClosedPullRequestIsAskedAgainAfterTheReopen(t *testing.T) {
	t.Parallel()
	pool := sentAgainAtLaunch2(t)
	closed := firstConflictRead.Add(4 * time.Minute)
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), closedAt(conflictHead, closed))
	askRowEnds(t, pool, readsAfter(5*time.Minute), false, 0, 2)
	if got := toldWho(mergeForwardMessages(t, pool)); !reflect.DeepEqual(got, []string{"tester hold"}) {
		t.Errorf("after the row's end on the closed pull request the merge-forward messages are %v, want [tester hold]: the end sends nothing", got)
	}
	applyRefusingNothing(t, pool, readsAfter(6*time.Minute), intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: conflictHead, UpdatedAt: closed.Add(2 * time.Minute), Reopened: true})
	if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.Asked() != claim.RoleImplementer || mf.SentLaunch != 1 {
		t.Fatalf("after the reopen the record's ask is %+v, want the implementer's ask kept, still told launch 1", mf)
	}
	after := mergeForwardMessages(t, pool)
	if got := toldWho(after); !reflect.DeepEqual(got, []string{"tester hold", "implementer ask", "tester hold"}) {
		t.Errorf("after the reopen the merge-forward messages are %v, want the existing [tester hold] followed by [implementer ask tester hold]", got)
	}
	applyRefusingNothing(t, pool, readsAfter(10*time.Minute), conflictingRead(requiresCurrent))
	applyRefusingNothing(t, pool, readsAfter(10*time.Minute+conflictConfirmWait), conflictingRead(requiresCurrent))
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, after) {
		t.Errorf("after the reopened head's conflict was confirmed the merge-forward messages are %v, want the reopen's %v with no further messages", toldWho(got), toldWho(after))
	}
	if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != conflictHead ||
		pr.MergeForward == nil || pr.MergeForward.Asked() != claim.RoleImplementer || pr.MergeForward.SentLaunch != 1 {
		t.Errorf("after the reopened head's conflict the record holds %q conflicting and the ask %+v, want the conflict recorded and the implementer's ask kept, told launch 1",
			pr.ConflictingHead, pr.MergeForward)
	}
}
