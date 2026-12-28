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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	declaredCIWait = "the CI run on head-42"
	slotsRuling    = "Main's ruling of 2026-12-28 10:47:26Z (R58 keeps the slot through typed waits; release it on stop, " +
		"close or refusal of the uncommitted grant)"
)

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
	t.Fatalf("%s holds no slot, want the one it held before its wait (%s): slots %+v", key, slotsRuling, slots(t, pool))
	return nil
}

func mirrorBlockers(t *testing.T, pool *pgxpool.Pool, key string, seq int64, waits ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: key, Project: testProject, Seq: seq,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry(waits)}); err != nil {
			t.Fatalf("mirror the blockers %v of %s: %v", waits, key, err)
		}
	})
}

func seedSlottedChildrenWait(t *testing.T, pool *pgxpool.Pool, parent string) {
	t.Helper()
	seedStarted(t, pool, parent, phase.AwaitingChildren, func(issue *record.Issue) {
		waiting := quietRootRecord(parent, parent, phase.AwaitingChildren)
		issue.ChildrenWait, issue.ChildrenWaitedAt = waiting.ChildrenWait, waiting.ChildrenWaitedAt
	})
}

func TestASlotHolderKeepsItsSlotThroughEveryWait(t *testing.T) {
	t.Parallel()
	t.Run("a wait on a blocker Dispatch reports unfinished", func(t *testing.T) {
		const (
			holder  = "LEGION-10"
			blocker = "LEGION-11"
			behind  = "LEGION-20"
		)
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedStarted(t, pool, holder, phase.Implementing, nil)
		seedMirror(t, pool, holder, "in_progress")
		seedMirror(t, pool, blocker, "in_progress")
		seedWaiting(t, pool, behind, behind)
		seedMirror(t, pool, behind, "todo")

		observedTick(t, pool, admission, "before-the-wait")
		assertRowHolders(t, pool, holder)
		if since := slotWaitSince(t, pool, holder); since != nil {
			t.Fatalf("%s's slot is marked waiting since %s before anything holds it, want no mark", holder, since)
		}

		began := fixedNow.Add(time.Hour)
		admission.now = func() time.Time { return began }
		mirrorBlockers(t, pool, holder, 2, blocker)
		observedTick(t, pool, admission, "the-wait-stands")

		if wait := judgedLineFacts(t, pool, admission).Waits[holder]; !slices.Equal(wait.Issues, []string{blocker}) {
			t.Fatalf("%s waits on %+v, want it waiting on %s: the premise of this case", holder, wait, blocker)
		}
		assertRowHolders(t, pool, holder)
		if since := slotWaitSince(t, pool, holder); since == nil || !since.Equal(began) {
			t.Fatalf("%s's slot is marked waiting since %v, want %s, the pass that found it waiting on %s", holder, since, began, blocker)
		}

		mirrorBlockers(t, pool, holder, 3)
		observedTick(t, pool, admission, "after-the-wait")

		assertRowHolders(t, pool, holder)
		if since := slotWaitSince(t, pool, holder); since != nil {
			t.Fatalf("%s's slot is marked waiting since %s once its blocker is gone, want no mark", holder, since)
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
		seedSlottedChildrenWait(t, pool, parent)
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
				"status-only waiter keeps its slot and needs no status write or second reservation (%s)", holder, writes, slotsRuling)
		}
	})
}

func TestAWaitingSlotHolderGivesItsSlotBackWhenItIsStoppedOrClosed(t *testing.T) {
	t.Parallel()
	const (
		parent = "LEGION-30"
		child  = "LEGION-31"
		behind = "LEGION-40"
	)
	for _, end := range []struct {
		name, typ, status string
	}{
		{name: "stop", typ: "issue.updated", status: "backlog"},
		{name: "close", typ: "issue.closed", status: "done"},
	} {
		t.Run(end.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedSlottedChildrenWait(t, pool, parent)
			seedMirror(t, pool, parent, "in_progress")
			seedMirrorChild(t, pool, child, "backlog", parent)
			seedWaiting(t, pool, behind, behind)
			seedMirror(t, pool, behind, "todo")

			observedTick(t, pool, admission, "the-wait-stands")
			if !holdsSlot(t, pool, parent) || holdsSlot(t, pool, behind) {
				t.Fatalf("while %s waits on its open child %s the slots are %+v, want %s to keep its slot and %s to wait (%s)",
					parent, child, slots(t, pool), parent, behind, slotsRuling)
			}

			applyMirrored(t, pool, admission, "the-"+end.name, intake.DispatchIssue{Key: parent, ResolvedRepo: "acme/widgets", Seq: 2,
				Type: end.typ, Status: end.status, Title: parent, Rank: parent, HandedOver: true, PersonActor: "smoke", StatusChanged: true}, engine)
			if holdsSlot(t, pool, parent) {
				t.Fatalf("%s holds its slot after a person moved it to %s, want the %s to release it (%s)", parent, end.status, end.name, slotsRuling)
			}
			if !holdsSlot(t, pool, behind) {
				t.Fatalf("the slots after %s's %s are %+v, want the freed slot on %s, next in the line", parent, end.name, slots(t, pool), behind)
			}
		})
	}
}
