package workflow

// A landed merge forward reaches every pushing worker the daemon told the hold of its ask, and no
// pushing worker that neither the ask nor the hold reached (mergeForwardLanded, Design 9). The
// wait's end can hold a worker while the ask itself reaches no launch (askAtWaitEnd: the asked role
// has no live launch), which leaves the ask marked never sent (record.MergeForward.Unsent); the hold
// it sent is recorded on the ask by the role it reached (record.MergeForward.HoldTold).

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The wait's end sends the hold of the worker an owed ask keeps waiting (askAtWaitEnd,
// holdStartedWorker) even where the asked role has no live launch, so no row of the ask is queued
// and the ask stays marked never sent (record.MergeForward.Unsent). The hold tells the worker to
// wait for the landed message. A merge that lands after the wait's end must then reach that
// worker: it was told the hold, which is the case Design 9 keeps the landed message for. Here the
// implementer's ask, carried from reviewing into merging, was recorded during the wait, the
// implementer has no claim, and the merger is held at the wait's end; a person's forward merge
// then lands.
//
// The fault it catches is a landed message dropped for every pushing worker of an ask never sent
// (its control: mergeForwardLanded reading Unsent alone, under which the merger, told the hold,
// is told no landing and waits for a message that never comes).
func TestAWorkerHeldAtTheWaitsEndIsToldTheLanding(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, PhaseStatus(phase.Merging), settledGreen("lint"))
	waitsOnThePerson(t, pool)
	engine := readsAfter(time.Minute)
	onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		pr, err := engine.store.PullRequest(ctx, tx, issue.Key)
		if err != nil || pr == nil {
			return err
		}
		pr.MergeForward = &record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Reviewing,
			Why: record.ConflictCheckNotGreen, AskedAt: firstConflictRead, Unsent: true}
		return engine.store.PutPullRequest(ctx, tx, *pr)
	})
	closesTheQuestion(t, pool, readsAfter(2*time.Minute))
	held := false
	for _, message := range mergeForwardMessages(t, pool) {
		if message.Role == claim.RoleMerger && message.Step == record.MergeForwardHold {
			held = true
		}
	}
	if !held {
		t.Fatalf("premise: the wait's end queued %+v, want the merger's hold", mergeForwardMessages(t, pool))
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "a-person"})
	for _, message := range mergeForwardMessages(t, pool) {
		if message.Role == claim.RoleMerger && message.Step == record.MergeForwardLanded {
			return
		}
	}
	t.Fatalf("merge-forward messages %+v after the landing, want a landed message to the merger, which the wait's end told the hold", mergeForwardMessages(t, pool))
}

// unsentAskHeldFor seeds LEGION-208 in merging, the tree waiting on the person, with the
// implementer's ask carried from reviewing, never sent (record.MergeForward.Unsent), whose hold
// reached told (record.MergeForward.HoldTold; "" for no worker).
func unsentAskHeldFor(t *testing.T, told claim.Role) *pgxpool.Pool {
	t.Helper()
	pool := seedConflictIssue(t, phase.Merging, PhaseStatus(phase.Merging), settledGreen("lint"))
	waitsOnThePerson(t, pool)
	engine := readsAfter(time.Minute)
	onStored(t, pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		pr, err := engine.store.PullRequest(ctx, tx, issue.Key)
		if err != nil || pr == nil {
			return err
		}
		pr.MergeForward = &record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Reviewing,
			Why: record.ConflictCheckNotGreen, AskedAt: firstConflictRead, Unsent: true, HoldTold: told}
		return engine.store.PutPullRequest(ctx, tx, *pr)
	})
	return pool
}

// A landing during the wait of an ask never sent is told to the pushing worker of the phase only
// where the hold of that ask reached that worker (record.MergeForward.HoldTold): in merging the
// merger. A hold that reached another pushing worker, the tester at the end of an earlier wait,
// tells the merger nothing of it, since the merger was never told to wait for this merge; neither
// does an ask whose hold reached nobody. Each dropped landing is logged, and the record keeps the
// landed head either way.
//
// The fault it catches is the mark read as whether any hold was sent (its control: the landing
// told wherever HoldTold is set, under which the merger is told a landing the tester's hold
// covered), and the landing told to a worker no message of the ask reached.
func TestALandingReachesOnlyTheWorkerTheHoldWasToldTo(t *testing.T) {
	t.Parallel()
	landed := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardLanded, Head: conflictHead, Landed: forwardHead,
		Base: "main", Phase: phase.Merging, Repo: "sjawhar/legion", PullRequest: 42, Why: record.ConflictCheckNotGreen}
	for _, tc := range []struct {
		name string
		told claim.Role
		want []record.MergeForwardMessage
	}{
		{name: "the hold reached no worker", told: "", want: []record.MergeForwardMessage{}},
		{name: "the hold reached the tester, another pushing worker", told: claim.RoleTester, want: []record.MergeForwardMessage{}},
		{name: "control: the hold reached the merger", told: claim.RoleMerger, want: []record.MergeForwardMessage{landed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := unsentAskHeldFor(t, tc.told)
			var logged bytes.Buffer
			applyRefusingNothing(t, pool, loggingEngine(3*time.Minute, &logged), intake.PullRequestSynchronized{Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "a-person"})
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("merge-forward messages %+v after the head moved, want %+v", got, tc.want)
			}
			dropped := 0
			if len(tc.want) == 0 {
				dropped = 1
			}
			if got := strings.Count(logged.String(), landedUntoldLine); got != dropped {
				t.Errorf("the landing logged %d dropped landed messages, want %d", got, dropped)
			}
			if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.Landed != forwardHead {
				t.Fatalf("the record's merge forward = %+v, want it landed at %s", mf, forwardHead)
			}
		})
	}
}

// The hold the wait's end sends a pushing worker for an ask never sent is recorded on the ask by
// that worker's role (record.MergeForward.HoldTold), in the transaction that queues it, and the
// ask stays never sent: its role was told nothing. The control, a wait that ended with the ask's
// role at a live launch, queues the ask, which clears Unsent.
func TestTheWaitsEndRecordsWhichWorkerItsHoldReached(t *testing.T) {
	t.Parallel()
	pool := unsentAskHeldFor(t, "")
	closesTheQuestion(t, pool, readsAfter(2*time.Minute))
	mf := recordedPR(t, pool, "LEGION-208").MergeForward
	if mf == nil || mf.HoldTold != claim.RoleMerger || !mf.Unsent {
		t.Fatalf("the record's ask after the wait's end = %+v, want it never sent, its hold told to the merger", mf)
	}
}
