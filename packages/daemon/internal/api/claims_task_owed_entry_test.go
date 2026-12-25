package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func owedEntryStarts(t *testing.T, h *harness, role claim.Role) int {
	t.Helper()
	var starts int
	if err := h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox where kind = 'supervise'
		and issue = 'LEGION-208' and payload->>'op' = 'start' and payload->>'role' = $1`, string(role)).Scan(&starts); err != nil {
		t.Fatalf("count the %s's starts: %v", role, err)
	}
	return starts
}

func TestClaimTaskQueuesAWorkerBehindItsEntryThatEntrysStart(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:entry-1", "test LEGION-208", 1, 1)
	tester.betweenTurns(t)
	if given, run := tester.claimNow(t).GivenEntryOf(claim.RoleTester), entryRunOf(t, h, "LEGION-208", claim.RoleTester); given != 1 || run.Entry.Entry != 2 {
		t.Fatalf("the tester was given entry %d under a run at entry %d, want 1 under 2: the case's own premise", given, run.Entry.Entry)
	}
	tester.owesNothing(t)

	if got := tester.task(t); got != (taskAnswer{}) {
		t.Fatalf("the tester behind its entry was answered %+v, want no task: its entry's start comes as a delivery", got)
	}
	_, start := queuedStart(t, h, "LEGION-208", claim.RoleTester)
	if start.Entry != 2 || start.Task != "work this phase entry" || start.Generation != 1 || start.Phase != phase.Testing {
		t.Fatalf("the ask queued %+v, want the start of entry 2 with that entry's task", start)
	}
	if got := tester.task(t); got != (taskAnswer{}) || owedEntryStarts(t, h, claim.RoleTester) != 1 {
		t.Fatalf("the second ask was answered %+v with %d tester starts queued, want no task and the one start", got, owedEntryStarts(t, h, claim.RoleTester))
	}

	if entry := takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester); entry != 2 {
		t.Fatalf("the tester took entry %d, want 2", entry)
	}
	tester.owes(t, "the testing phase of LEGION-208")
}

func TestClaimTaskQueuesARootArchitectBehindItsEntryThatEntrysStart(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)})
	}); err != nil {
		t.Fatalf("give LEGION-208 a slot: %v", err)
	}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	takeTask(t, h, architect.token, "outbox:architect-1", "design LEGION-208", 1, 1)
	architect.betweenTurns(t)
	seedEntry(t, h, "LEGION-208", claim.RoleArchitect, 2)
	if given, entry := architect.claimNow(t).GivenEntryOf(claim.RoleArchitect), roleEntry(t, h, "LEGION-208", claim.RoleArchitect); given != 1 || entry != 2 {
		t.Fatalf("the architect was given entry %d under a row at entry %d, want 1 under 2: the case's own premise", given, entry)
	}

	if got := architect.task(t); got != (taskAnswer{}) {
		t.Fatalf("the architect behind its entry was answered %+v, want no task: its entry's start comes as a delivery", got)
	}
	row, start := queuedStart(t, h, "LEGION-208", claim.RoleArchitect)
	if start.Entry != 2 || start.Task == "" {
		t.Fatalf("the ask queued %+v, want the architect's start of entry 2", start)
	}
	if got := architect.task(t); got != (taskAnswer{}) || owedEntryStarts(t, h, claim.RoleArchitect) != 1 {
		t.Fatalf("the second ask was answered %+v with %d architect starts queued, want no task and the one start", got, owedEntryStarts(t, h, claim.RoleArchitect))
	}

	if entry := takeStart(t, h, architect.token, "LEGION-208", claim.RoleArchitect); entry != 2 {
		t.Fatalf("the architect took entry %d, want 2", entry)
	}
	architect.betweenTurns(t)
	if _, err := h.store.Pool().Exec(context.Background(), `delete from outbox where id = $1`, row); err != nil {
		t.Fatalf("drop the start the architect took: %v", err)
	}
	if got := architect.task(t); got != (taskAnswer{}) || owedEntryStarts(t, h, claim.RoleArchitect) != 0 {
		t.Fatalf("the architect level with its entry was answered %+v with %d architect starts queued, want no task and no start",
			got, owedEntryStarts(t, h, claim.RoleArchitect))
	}
}
