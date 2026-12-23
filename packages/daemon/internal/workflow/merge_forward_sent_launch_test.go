package workflow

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
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func askRowEnds(t *testing.T, pool *pgxpool.Pool, engine *Engine, delivered bool, told, launch uint64) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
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
		reached, err := roleWorkerIn(ctx, engine.store, tx, record.Issue{Key: "LEGION-208", Project: "LEGION"}, ask.Role)
		if err != nil {
			return err
		}
		_, err = MergeForwardAskEnded(ctx, engine.store, engine.log, tx, "LEGION-208", ask, reached, delivered, told, launch, engine.now())
		return err
	})
}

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
