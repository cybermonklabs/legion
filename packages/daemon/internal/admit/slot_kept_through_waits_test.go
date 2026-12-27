package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const declaredCIWait = "the CI run on head-42"

func judgedLineFacts(t *testing.T, pool *pgxpool.Pool, admission *Admission) record.LineFacts {
	t.Helper()
	var judged record.LineFacts
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		issues, err := records.LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list the issues: %v", err)
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list the slots: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, admission.engine.GatedSteps())
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		if _, judged, _, _, err = blockers.JudgeLine(ctx, tx, records, testProject, issues, record.OwnSlots(issues, slots), facts, nil, fixedNow); err != nil {
			t.Fatalf("judge the line: %v", err)
		}
	})
	return judged
}

func slotWaitSince(t *testing.T, pool *pgxpool.Pool, key string) *time.Time {
	t.Helper()
	for _, slot := range slots(t, pool) {
		if slot.Issue == key {
			return slot.WaitsSince
		}
	}
	t.Fatalf("%s holds no slot, want the one it held before its wait: slots %+v", key, slots(t, pool))
	return nil
}

func TestASlotHolderKeepsItsSlotThroughEveryWait(t *testing.T) {
	t.Parallel()
	t.Run("a wait on blockers Dispatch reports unfinished", func(t *testing.T) {
		const (
			holder = "LEGION-10"
			behind = "LEGION-20"
		)
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedStarted(t, pool, holder, phase.Implementing, nil)
		seedMirror(t, pool, holder, "in_progress")
		seedWaiting(t, pool, behind, behind)
		seedMirror(t, pool, behind, "todo")

		observedTick(t, pool, admission, "before-the-wait")
		assertRowHolders(t, pool, holder)
		if since := slotWaitSince(t, pool, holder); since != nil {
			t.Fatalf("%s's slot is marked waiting since %s before anything holds it, want no mark", holder, since)
		}

		began := fixedNow.Add(time.Hour)
		admission.now = func() time.Time { return began }
		eligibility(t, pool, admission, "the-wait-begins", holder, 2, false)
		observedTick(t, pool, admission, "the-wait-stands")

		if wait := judgedLineFacts(t, pool, admission).Waits[holder]; !wait.Blocked || len(wait.Issues) != 0 {
			t.Fatalf("%s waits on %+v, want it blocked with no issue named: the premise of this case", holder, wait)
		}
		assertRowHolders(t, pool, holder)
		if since := slotWaitSince(t, pool, holder); since == nil || !since.Equal(began) {
			t.Fatalf("%s's slot is marked waiting since %v, want %s, the pass that found it not eligible", holder, since, began)
		}

		eligibility(t, pool, admission, "the-wait-ends", holder, 3, true)
		observedTick(t, pool, admission, "after-the-wait")

		assertRowHolders(t, pool, holder)
		if since := slotWaitSince(t, pool, holder); since != nil {
			t.Fatalf("%s's slot is marked waiting since %s once Dispatch reports it eligible, want no mark", holder, since)
		}
	})

	t.Run("a wait on an eligibility Dispatch has not reported", func(t *testing.T) {
		const (
			holder = "LEGION-70"
			behind = "LEGION-80"
		)
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedStarted(t, pool, holder, phase.Implementing, nil, withNoDispatchAnswer())
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: holder, Project: testProject, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry("")}); err != nil {
				t.Fatalf("seed the mirror of %s with no eligibility: %v", holder, err)
			}
		})
		seedWaiting(t, pool, behind, behind)
		seedMirror(t, pool, behind, "todo")

		observedTick(t, pool, admission, "the-wait-stands")

		if wait := judgedLineFacts(t, pool, admission).Waits[holder]; !wait.Blocked {
			t.Fatalf("%s waits on %+v, want it blocked until Dispatch reports it: the premise of this case", holder, wait)
		}
		assertRowHolders(t, pool, holder)
		if since := slotWaitSince(t, pool, holder); since == nil || !since.Equal(fixedNow) {
			t.Fatalf("%s's slot is marked waiting since %v, want %s: Dispatch has not reported it eligible", holder, since, fixedNow)
		}

		eligibility(t, pool, admission, "the-report", holder, 2, true)
		observedTick(t, pool, admission, "after-the-report")

		assertRowHolders(t, pool, holder)
		if since := slotWaitSince(t, pool, holder); since != nil {
			t.Fatalf("%s's slot is marked waiting since %s once Dispatch reports it eligible, want no mark", holder, since)
		}
	})

	t.Run("a wait on an open child", func(t *testing.T) {
		const (
			parent = "LEGION-30"
			child  = "LEGION-31"
			behind = "LEGION-40"
		)
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedStarted(t, pool, parent, phase.AwaitingChildren, func(issue *record.Issue) {
			waiting := quietRootRecord(parent, parent, phase.AwaitingChildren)
			issue.ChildrenWait, issue.ChildrenWaitedAt = waiting.ChildrenWait, waiting.ChildrenWaitedAt
		})
		seedMirror(t, pool, parent, "in_progress")
		seedMirrorChild(t, pool, child, "backlog", parent)
		seedWaiting(t, pool, behind, behind)
		seedMirror(t, pool, behind, "todo")

		observedTick(t, pool, admission, "the-wait-stands")

		if got := issue(t, pool, parent).Phase; got != phase.AwaitingChildren {
			t.Fatalf("%s stands in %s, want awaiting_children while %s is open: the premise of this case", parent, got, child)
		}
		open := judgedLineFacts(t, pool, admission).StartedParentWaits[parent].Open
		if !slices.ContainsFunc(open, func(waited record.OpenChild) bool { return waited.Key == child }) {
			t.Fatalf("the open children %s waits on = %+v, want %s: the premise of this case", parent, open, child)
		}
		assertRowHolders(t, pool, parent)
		if since := slotWaitSince(t, pool, parent); since == nil || !since.Equal(fixedNow) {
			t.Fatalf("%s's slot is marked waiting since %v, want %s: a slot holder in awaiting_children waits on its open child %s",
				parent, since, fixedNow, child)
		}
	})

	t.Run("a wait its worker declared", func(t *testing.T) {
		const (
			holder = "LEGION-50"
			behind = "LEGION-60"
		)
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedStarted(t, pool, holder, phase.Implementing, nil)
		seedMirror(t, pool, holder, "in_progress")
		pwPullRequest(t, pool, holder, record.PullRequestOpen)
		implementer := putWorkerClaim(t, pool, holder, holder, claim.RoleImplementer, 1, supervise.StateIdle)
		session := pnSession(t, pool, implementer)
		seedWaiting(t, pool, behind, behind)
		seedMirror(t, pool, behind, "todo")

		observedTick(t, pool, admission, "before-the-wait")
		assertRowHolders(t, pool, holder)

		var run record.Run
		inTx(t, pool, func(tx pgx.Tx) {
			var found bool
			var err error
			run, found, err = record.NewStore().RunOfClaim(context.Background(), tx, holder, 1, implementer)
			if err != nil || !found || run.Mark != record.RunOpen {
				t.Fatalf("the run %s works = %+v (found %t, %v), want its open implementing run", implementer, run, found, err)
			}
		})
		pwApplied(t, pool, admission, "api", "the-wait-begins", intake.WaitDeclared{Run: run.Ref, Claim: implementer, Session: session,
			ID: "ci-wait", WaitingOn: declaredCIWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry})
		observedTick(t, pool, admission, "the-wait-stands")

		if wait := judgedLineFacts(t, pool, admission).Waits[holder]; wait.WaitingOn != declaredCIWait {
			t.Fatalf("%s waits on %+v, want its worker's declared wait %q: the premise of this case", holder, wait, declaredCIWait)
		}
		assertRowHolders(t, pool, holder)
		if writes := statusWrites(t, pool, holder); writes != 0 {
			t.Fatalf("%s, which waits on its worker's declared wait in the slot it holds, has %d status writes, want none: a "+
				"status-only waiter keeps its slot and needs no status write or second reservation (the owner's ruling of "+
				"2026-12-27 17:55:41Z, R58)", holder, writes)
		}
	})
}
