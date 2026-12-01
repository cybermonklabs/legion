package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The entries rwSeedRows records on LEGION-208's rows, and the task of the implementer's.
const (
	rwImplementerEntry = 3
	rwTesterEntry      = 2
	rwArchitectEntry   = 4
	rwImplementerTask  = "Continue parent. Issue: LEGION-208. Phase: implementing. Reason: a review asked for changes."
)

// rwSeedRows records the phases rows of LEGION-208's implementer, tester and architect.
func rwSeedRows(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedPhase(t, pool, record.PhaseRow{Issue: cwParent, Role: claim.RoleImplementer, Entry: rwImplementerEntry, EntryTask: rwImplementerTask,
		EntryRaisedAt: cwAt.Add(-2 * time.Hour)})
	seedPhase(t, pool, record.PhaseRow{Issue: cwParent, Role: claim.RoleTester, Entry: rwTesterEntry, EntryTask: "test it",
		EntryRaisedAt: cwAt.Add(-2 * time.Hour)})
	seedPhase(t, pool, record.PhaseRow{Issue: cwParent, Role: claim.RoleArchitect, Entry: rwArchitectEntry, EntryTask: "design it",
		EntryRaisedAt: cwAt.Add(-3 * time.Hour)})
}

// rwFence is LEGION-208's fence as the store holds it now (record.ReadFence).
func rwFence(t *testing.T, pool *pgxpool.Pool) record.Fence {
	t.Helper()
	var fence record.Fence
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		fence, err = record.ReadFence(t.Context(), tx, record.NewStore(), cwParent, false)
		return err
	})
	return fence
}

// rwStopAndReturn applies a person's backlog on LEGION-208 and then a person's todo, and answers
// the fence the issue stood at before the stop and the suspends the stop queued.
func rwStopAndReturn(t *testing.T, pool *pgxpool.Pool, engine *Engine) (record.Fence, []record.SuperviseRequest) {
	t.Helper()
	before := rwFence(t, pool)
	apply := applyFacts(t, pool, engine)
	apply("moved-to-backlog", intake.DispatchIssue{Key: cwParent, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "parent", Rank: "U"})
	stops := superviseRowsOf(t, pool, cwParent, "suspend")
	apply("returned", intake.DispatchIssue{Key: cwParent, Seq: 3, Type: "issue.updated", Status: "todo", Title: "parent", Rank: "U"})
	return before, stops
}

// rwAssertRaised holds the return's raise of LEGION-208's entry (raiseReturnEntry, R20 of
// dispatch://INFRA-3320): the fence stands one entry above where it stood before the stop, and
// every suspend the stop queued is late there; the row of role is on the entry after was, raised by
// a move back from from, with no task, since no role is handed it; the architect's row stands as it
// was, so the entry sweep owes the architect nothing; and no start the return queued hands any
// role a task or an entry.
func rwAssertRaised(t *testing.T, pool *pgxpool.Pool, before record.Fence, stops []record.SuperviseRequest, role claim.Role, was int64, from phase.Phase) {
	t.Helper()
	fence := rwFence(t, pool)
	if fence.Generation != before.Generation || fence.Entry != before.Entry+1 {
		t.Fatalf("LEGION-208 stands at %+v after the return, want %+v one entry up: the return raises the entry as a move back raises one", fence, before)
	}
	if len(stops) == 0 {
		t.Fatal("premise: the person's backlog queued no suspend")
	}
	for _, stop := range stops {
		if !record.LateAt(fence, stop) {
			t.Errorf("the stop's suspend of the %s at %d/%d is not late at %+v after the return", stop.Role, stop.Generation, stop.Entry, fence)
		}
	}
	row := phaseRowOf(t, pool, role)
	if row.Entry != was+1 || !row.EntryMovedBack || row.EntryFrom != from || row.EntryTask != "" || !row.EntryRaisedAt.Equal(cwAt) {
		t.Fatalf("the %s's row after the return = entry %d, moved back %t, from %q, task %q, raised at %s; want entry %d raised by a move back from %s at %s with no task",
			role, row.Entry, row.EntryMovedBack, row.EntryFrom, row.EntryTask, row.EntryRaisedAt, was+1, from, cwAt)
	}
	if architect := phaseRowOf(t, pool, claim.RoleArchitect); architect.Entry != rwArchitectEntry || architect.EntryTask != "design it" {
		t.Fatalf("the architect's row after the return = entry %d, task %q; want entry %d and its task as they were", architect.Entry, architect.EntryTask, rwArchitectEntry)
	}
	for _, start := range superviseRowsOf(t, pool, cwParent, "start") {
		if start.Task != "" || start.Entry != 0 {
			t.Fatalf("the return queued a start of the %s with entry %d and task %q, want none that hands work: no worker is started", start.Role, start.Entry, start.Task)
		}
	}
}

// The return to Legion's work of a parent a stop left in awaiting_children raises its phase entry
// as a move back raises one (dispatch://INFRA-4730/comment/efdda221-2d06-4e83-8a3a-9288833d3024,
// item (n); R20 of dispatch://INFRA-3320), on the row of the worker of the start its wait holds,
// and on the implementer's for a held acceptance, whose role is the architect. It starts no worker
// and keeps the start its wait holds, and the return from its children, once none is open,
// starts that start at the entry after the raised one.
func TestAReturnOfAWaitingParentRaisesItsEntryAndKeepsItsHeldStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start phase.Phase
		role  claim.Role
		was   int64
		// back is the phase the return from the children takes the parent to, and starts the
		// role whose row then stands on entry backEntry.
		back      phase.Phase
		backRole  claim.Role
		backEntry int64
	}{
		{name: "a held implementing", start: phase.Implementing, role: claim.RoleImplementer, was: rwImplementerEntry,
			back: phase.Implementing, backRole: claim.RoleImplementer, backEntry: rwImplementerEntry + 2},
		{name: "a held testing", start: phase.Testing, role: claim.RoleTester, was: rwTesterEntry,
			back: phase.Testing, backRole: claim.RoleTester, backEntry: rwTesterEntry + 2},
		{name: "a held accepting", start: phase.Accepting, role: claim.RoleImplementer, was: rwImplementerEntry,
			back: phase.Testing, backRole: claim.RoleTester, backEntry: rwTesterEntry + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			waiting := cwSeedWaiting(t, pool, cwParent, tc.start)
			rwSeedRows(t, pool)
			mirrorChild(t, pool, cwChild, cwParent, "todo", 1)

			before, stops := rwStopAndReturn(t, pool, engine)

			got := storedIssue(t, pool, cwParent)
			if got.Phase != phase.AwaitingChildren || got.Generation != waiting.Generation || !sameChildrenWait(got.ChildrenWait, waiting.ChildrenWait) {
				t.Fatalf("the returned parent = phase %s, generation %d, held start %+v; want awaiting_children at generation %d holding %+v",
					got.Phase, got.Generation, got.ChildrenWait, waiting.Generation, waiting.ChildrenWait)
			}
			rwAssertRaised(t, pool, before, stops, tc.role, tc.was, phase.AwaitingChildren)

			returnsFromChildren(t, pool, engine, cwParent)
			if at := issueAt(t, pool, cwParent); at != tc.back {
				t.Fatalf("the parent after its children = %s, want %s: the return from the children finds the start the wait held", at, tc.back)
			}
			row := phaseRowOf(t, pool, tc.backRole)
			if row.Entry != tc.backEntry || row.EntryFrom != phase.AwaitingChildren || row.EntryTask == "" {
				t.Fatalf("the %s's row after the return from the children = entry %d, from %q, task %q; want entry %d from awaiting_children with the task it is handed",
					tc.backRole, row.Entry, row.EntryFrom, row.EntryTask, tc.backEntry)
			}
		})
	}
}

// The return of an issue standing in accepting, which starts no worker, raises the entry on the
// implementer's row the same way, and leaves the architect's row, which the entry sweep reads as
// the work a root's architect is owed, as it stands.
func TestAReturnInAcceptingRaisesTheEntryOnTheImplementersRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	cwSeedParent(t, pool, cwParent, phase.Accepting, 42)
	rwSeedRows(t, pool)

	before, stops := rwStopAndReturn(t, pool, engine)

	if at := issueAt(t, pool, cwParent); at != phase.Accepting {
		t.Fatalf("the returned issue stands in %s, want accepting", at)
	}
	rwAssertRaised(t, pool, before, stops, claim.RoleImplementer, rwImplementerEntry, phase.Accepting)
}
