package admit

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestProviderCapacityHoldLeavesTheNativeSlotThroughBothWaits(t *testing.T) {
	t.Parallel()
	const active, next, blocker = "LEGION-920", "LEGION-921", "OTHER-55"
	pool := migratedPool(t)
	seedSlotted(t, pool, active, "A")
	seedWaiting(t, pool, next, "B")
	seedNoRankRoute(t, pool)
	if _, err := pool.Exec(t.Context(), `insert into task_issue_custody (issue) values ($1)`, active); err != nil {
		t.Fatal(err)
	}

	admission := quiet(t, 2)
	held := true
	admission.UseProviderCapacityHold(func() bool { return held }, nil)
	var link []string
	var wait *report.TaskWait
	admission.UseTaskAdmission(func(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
		view := dispatch.WorkflowSnapshot{Issue: issue, Project: testProject, Revision: 13, Open: true,
			Labeled: true, Status: "todo", Admission: dispatch.WorkflowAdmission{Eligible: true}}
		if issue == active {
			view.Status = "in_progress"
			view.Admission = dispatch.WorkflowAdmission{Eligible: len(link) == 0 && wait == nil, BlockedBy: link}
			view.Tasks = []dispatch.WorkflowTaskSlot{{Key: "implement", Role: "implementer", Ready: view.Admission.Eligible}}
			if wait != nil {
				view.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: wait}}}
			}
		}
		return view, nil
	}, func(string) {})
	admission.UseTaskWaitOwnership(func(_ context.Context, view dispatch.WorkflowSnapshot) (bool, error) {
		return slices.ContainsFunc(view.TaskWaits(), func(wait report.TaskWait) bool { return wait.EndedAt == nil }), nil
	})
	admission.UseTaskWorkReadiness(func(_ context.Context, view dispatch.WorkflowSnapshot) (bool, error) {
		return len(view.Tasks) == 1 && view.Tasks[0].Ready, nil
	})
	want := []record.Slot{{Issue: active, Index: 0, AdmittedAt: fixedNow}}
	pass := func(fact intake.Fact) context.Context {
		t.Helper()
		ctx := admission.ReadTaskAdmission(t.Context(), []string{active, next})
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Apply(ctx, tx, fact)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ctx
	}
	assertWaitingSlot := func() {
		t.Helper()
		assertSlots(t, pool, want)
		if got := issue(t, pool, active); got.Rank != "A" || got.ReleasedForWaitAt != nil {
			t.Fatalf("committed issue changed rank or was requeued during a wait: %+v", got)
		}
		if got := issue(t, pool, next); got.Status != "todo" || got.Rank != "B" || architectStarts(t, pool, next) != 0 {
			t.Fatalf("the hold let the eligible issue start or change rank: %+v", got)
		}
	}

	link = []string{blocker}
	pass(intake.ControllerTick{})
	visible, err := store.ReadOnly(t.Context(), pool, "read the linked blocker", func(ctx context.Context, tx pgx.Tx) (map[string]record.VisibleBlockers, error) {
		return record.NewStore().VisibleBlockers(ctx, tx, testProject)
	})
	if err != nil || !slices.Equal(visible[active].Keys, []string{blocker}) {
		t.Fatalf("the issue's linked wait did not enter the admission view: %+v (%v)", visible, err)
	}
	assertWaitingSlot()

	link = nil
	ctx := pass(intake.ControllerTick{})
	if read, ok := knownTaskAdmission(ctx, issue(t, pool, active)); !ok || !read.readyTaskWork || !read.canResumeInSlot {
		t.Fatalf("the link wait ended without runnable work in the same slot: %+v (known %t)", read, ok)
	}
	assertWaitingSlot()

	wait = &report.TaskWait{ID: "provider-control-wait"}
	ctx = pass(intake.ControllerTick{})
	if read, ok := knownTaskAdmission(ctx, issue(t, pool, active)); !ok || !read.ownsStandingWait {
		t.Fatalf("the declared task wait did not reach the admission pass: %+v (known %t)", read, ok)
	}
	assertWaitingSlot()

	wait = nil
	ctx = pass(intake.ControllerTick{})
	if read, ok := knownTaskAdmission(ctx, issue(t, pool, active)); !ok || !read.readyTaskWork || !read.canResumeInSlot {
		t.Fatalf("the task did not become runnable in its existing slot: %+v (known %t)", read, ok)
	}
	assertWaitingSlot()

	inTx(t, pool, func(tx pgx.Tx) {
		marked, err := record.NewStore().MarkStopped(t.Context(), tx, []string{active}, active)
		if err != nil || !slices.Equal(marked, []string{active}) {
			t.Fatalf("stop the originally slotted issue: marked %v, error %v", marked, err)
		}
	})
	pass(intake.ControllerTick{})
	assertSlots(t, pool, nil)

	held = false
	admission.now = func() time.Time { return fixedNow.Add(2 * time.Minute) }
	pass(intake.CapacityHoldEnded{})
	assertSlots(t, pool, []record.Slot{{Issue: next, Index: 0, AdmittedAt: fixedNow.Add(2 * time.Minute)}})
	if got := architectStarts(t, pool, next); got != 1 {
		t.Fatalf("eligible issue has %d architect starts after the hold ended, want one", got)
	}
}

func TestProviderCapacityHoldDefersCheckedGrantEffectsWithTheSameIdentity(t *testing.T) {
	t.Parallel()
	testProviderCapacityCheckedGrant(t, "unchanged")
}

func TestProviderCapacityHoldReleasesARefusedUncommittedGrant(t *testing.T) {
	t.Parallel()
	testProviderCapacityCheckedGrant(t, "refused")
}

func TestProviderCapacityHoldKeepsTheCommittedGrantAcrossANewerWait(t *testing.T) {
	t.Parallel()
	testProviderCapacityCheckedGrant(t, "newer wait")
}

func TestProviderCapacityHoldRepaysTheCommittedGrantAtANewerActiveStatus(t *testing.T) {
	t.Parallel()
	testProviderCapacityCheckedGrant(t, "newer testing")
}

func TestProviderCapacityHoldKeepsTheGrantAfterAnUnknownReply(t *testing.T) {
	t.Parallel()
	testProviderCapacityCheckedGrant(t, "unknown reply")
}

func testProviderCapacityCheckedGrant(t *testing.T, mode string) {
	t.Helper()
	const child = "LEGION-930"
	pool := migratedPool(t)
	seedWaiting(t, pool, child, "A")
	seedNoRankRoute(t, pool)
	admission := quiet(t, 1)
	var held bool
	admission.UseProviderCapacityHold(func() bool { return held }, nil)
	status, revision := "todo", int64(7)
	compatible := dispatch.WorkflowAdmission{Eligible: true}
	var sent []string
	admission.UseTaskAdmission(func(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
		return dispatch.WorkflowSnapshot{Issue: issue, Project: testProject, Revision: revision, Open: true,
			Labeled: true, Status: status, Admission: compatible}, nil
	}, func(string) {})
	admission.UseTaskGrantFence(func(_ context.Context, reservation record.SlotReservation) (int64, error) {
		sent = append(sent, reservation.ID)
		if mode == "refused" {
			return 0, nil
		}
		if revision == 7 {
			status, revision = "in_progress", 8
			if mode == "unknown reply" {
				return 0, errors.New("the accepted Dispatch grant lost its reply")
			}
		}
		return 8, nil
	})
	read := func() context.Context {
		return admission.ReadTaskAdmission(t.Context(), []string{child})
	}
	pass := func(ctx context.Context) {
		t.Helper()
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	reservations := func() []record.SlotReservation {
		t.Helper()
		rows, err := store.ReadOnly(t.Context(), pool, "read the pending grant", record.NewStore().SlotReservations)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	check := func(ctx context.Context, rows []record.SlotReservation) context.Context {
		t.Helper()
		checked, err := admission.ReadTaskGrantChecks(ctx, rows)
		if err != nil {
			t.Fatal(err)
		}
		return checked
	}

	pass(read())
	before := reservations()
	if len(before) != 1 || before[0].Issue != child || !before[0].MoveToActive || before[0].ID == "" {
		t.Fatalf("expected one actual reservation before the hold: %+v", before)
	}
	assertSlots(t, pool, nil)
	checked := check(read(), before)
	if !slices.Equal(sent, []string{before[0].ID}) {
		t.Fatalf("did not send the checked grant before the hold: %v", sent)
	}
	held = true
	if mode == "unknown reply" {
		if _, err := pool.Exec(t.Context(), `update issues set last_dispatch_seq = $2, status = $3, dispatch_status = $3 where key = $1`,
			child, revision, status); err != nil {
			t.Fatal(err)
		}
		checked = read()
	}
	check(read(), before)
	if len(sent) != 1 {
		t.Fatalf("the hold sent the grant again: %v", sent)
	}
	pass(checked)
	assertSlots(t, pool, nil)
	if mode == "refused" {
		if got := reservations(); len(got) != 0 || architectStarts(t, pool, child) != 0 {
			t.Fatalf("the refused uncommitted grant kept a reservation or started work: %+v", got)
		}
		return
	}
	if got := reservations(); len(got) != 1 || got[0].ID != before[0].ID || architectStarts(t, pool, child) != 0 {
		t.Fatalf("the hold lost the pending grant or queued its architect: %+v", got)
	}

	held = false
	wantSends := 2
	if mode == "newer wait" {
		revision = 9
		compatible = dispatch.WorkflowAdmission{BlockedBy: []string{"OTHER-55"}}
		if _, err := pool.Exec(t.Context(), `update issues set last_dispatch_seq = $2, status = 'in_progress' where key = $1`, child, revision); err != nil {
			t.Fatal(err)
		}
		pass(check(read(), reservations()))
		if got := reservations(); len(got) != 1 || got[0].ID != before[0].ID || architectStarts(t, pool, child) != 0 {
			t.Fatalf("newer blocked read lost the committed checked grant or started work: %+v", got)
		}
		assertSlots(t, pool, nil)
		revision = 10
		compatible = dispatch.WorkflowAdmission{Eligible: true}
		wantSends = 3
	}
	if mode == "newer testing" {
		status, revision = "testing", 9
		if _, err := pool.Exec(t.Context(), `update issues set last_dispatch_seq = $2, status = $3, dispatch_status = $3 where key = $1`,
			child, revision, status); err != nil {
			t.Fatal(err)
		}
		admission.now = func() time.Time { return fixedNow.Add(time.Minute) }
	}
	replayed := check(read(), reservations())
	pass(replayed)
	if mode == "newer testing" {
		if got := reservations(); len(got) != 0 || !holdsSlot(t, pool, child) {
			t.Fatalf("newer eligible testing read did not repay the committed checked grant: pending %+v", got)
		}
		if got := issue(t, pool, child); got.Status != "testing" || got.DispatchStatus != "testing" || got.LastDispatchSeq != 9 {
			t.Fatalf("repaying the checked grant overwrote testing at revision 9: %+v", got)
		}
		pass(replayed)
		if got := statusWrites(t, pool, child); got != 0 {
			t.Fatalf("repaying the checked grant queued %d ordinary Dispatch status writes", got)
		}
	}
	assertSlots(t, pool, []record.Slot{before[0].Slot})
	if len(sent) != wantSends || slices.ContainsFunc(sent, func(id string) bool { return id != before[0].ID }) ||
		len(reservations()) != 0 || architectStarts(t, pool, child) != 1 {
		t.Fatalf("expected one admission on the original checked grant, sends were %v", sent)
	}
}
