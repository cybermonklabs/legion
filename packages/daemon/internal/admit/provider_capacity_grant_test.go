package admit

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func useCapacityGate(admission *Admission) *atomic.Bool {
	held := new(atomic.Bool)
	admission.UseCapacityAdmission(func() (func(), bool) {
		if held.Load() {
			return nil, false
		}
		return func() {}, true
	})
	return held
}

// A provider capacity hold keeps a native issue in its slot through a linked wait and a declared
// task wait, and admits no other issue to a slot that a stop frees until the hold ends.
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
	held := useCapacityGate(admission)
	held.Store(true)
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
	pass := func() context.Context {
		t.Helper()
		ctx := admission.ReadTaskAdmission(t.Context(), []string{active, next})
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return ctx
	}
	assertWaitingSlot := func(during string) {
		t.Helper()
		assertSlots(t, pool, want)
		if got := issue(t, pool, active); got.Rank != "A" || got.ReleasedForWaitAt != nil {
			t.Fatalf("%s under the hold, the slotted issue is %+v; want rank A and no release for its wait", during, got)
		}
		if got := issue(t, pool, next); got.Status != "todo" || got.Rank != "B" || architectStarts(t, pool, next) != 0 {
			t.Fatalf("%s under the hold, the eligible issue is %+v with %d architect starts; want todo at rank B and none",
				during, got, architectStarts(t, pool, next))
		}
	}

	link = []string{blocker}
	pass()
	visible, err := store.ReadOnly(t.Context(), pool, "read the linked blocker", func(ctx context.Context, tx pgx.Tx) (map[string]record.VisibleBlockers, error) {
		return record.NewStore().VisibleBlockers(ctx, tx, testProject)
	})
	if err != nil || !slices.Equal(visible[active].Keys, []string{blocker}) {
		t.Fatalf("the linked wait of %s reached the admission view as %+v (%v); want %s", active, visible, err, blocker)
	}
	assertWaitingSlot("during the linked wait")

	link = nil
	ctx := pass()
	if read, ok := knownTaskAdmission(ctx, issue(t, pool, active)); !ok || !read.readyTaskWork || !read.canResumeInSlot {
		t.Fatalf("after the linked wait ended, the read of %s is %+v (known %t); want runnable work in its slot", active, read, ok)
	}
	assertWaitingSlot("after the linked wait")

	wait = &report.TaskWait{ID: "provider-control-wait"}
	ctx = pass()
	if read, ok := knownTaskAdmission(ctx, issue(t, pool, active)); !ok || !read.ownsStandingWait {
		t.Fatalf("during the declared wait, the read of %s is %+v (known %t); want the standing wait", active, read, ok)
	}
	assertWaitingSlot("during the declared wait")

	wait = nil
	ctx = pass()
	if read, ok := knownTaskAdmission(ctx, issue(t, pool, active)); !ok || !read.readyTaskWork || !read.canResumeInSlot {
		t.Fatalf("after the declared wait ended, the read of %s is %+v (known %t); want runnable work in its slot", active, read, ok)
	}
	assertWaitingSlot("after the declared wait")

	inTx(t, pool, func(tx pgx.Tx) {
		marked, err := record.NewStore().MarkStopped(t.Context(), tx, []string{active}, active)
		if err != nil || !slices.Equal(marked, []string{active}) {
			t.Fatalf("stop %s: marked %v, error %v", active, marked, err)
		}
	})
	pass()
	assertSlots(t, pool, nil)
	if got := architectStarts(t, pool, next); got != 0 {
		t.Fatalf("the hold let %s take the freed slot with %d architect starts; want none until the hold ends", next, got)
	}

	held.Store(false)
	admission.now = func() time.Time { return fixedNow.Add(2 * time.Minute) }
	pass()
	assertSlots(t, pool, []record.Slot{{Issue: next, Index: 0, AdmittedAt: fixedNow.Add(2 * time.Minute)}})
	if got := architectStarts(t, pool, next); got != 1 {
		t.Fatalf("after the hold ended, %s has %d architect starts; want one", next, got)
	}
}

// A provider capacity hold that begins after Dispatch checked a reserved slot sends nothing more
// and converts nothing while it lasts. After the hold the admission uses the same reservation.
func TestProviderCapacityHoldDefersCheckedGrantEffectsWithTheSameIdentity(t *testing.T) {
	t.Parallel()
	testProviderCapacityCheckedGrant(t, "unchanged")
}

// A reservation that Dispatch refused before a provider capacity hold began is released by a pass
// during the hold, and its architect does not start.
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

// A grant whose reply was lost keeps its reservation through a provider capacity hold, and the
// admission after the hold asks Dispatch again under the same reservation.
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
	held := useCapacityGate(admission)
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
		t.Fatalf("before the hold, the reservations are %+v; want one that moves %s to in_progress", before, child)
	}
	assertSlots(t, pool, nil)
	checked := check(read(), before)
	if !slices.Equal(sent, []string{before[0].ID}) {
		t.Fatalf("before the hold, Dispatch was asked under %v; want %s once", sent, before[0].ID)
	}
	held.Store(true)
	if mode == "unknown reply" {
		if _, err := pool.Exec(t.Context(), `update issues set last_dispatch_seq = $2, status = $3, dispatch_status = $3 where key = $1`,
			child, revision, status); err != nil {
			t.Fatal(err)
		}
		checked = read()
	}
	check(read(), before)
	if len(sent) != 1 {
		t.Fatalf("during the hold, Dispatch was asked under %v; want no request after the first", sent)
	}
	pass(checked)
	assertSlots(t, pool, nil)
	if mode == "refused" {
		if got := reservations(); len(got) != 0 || architectStarts(t, pool, child) != 0 {
			t.Fatalf("during the hold, the refused grant left the reservations %+v and %d architect starts; want none",
				got, architectStarts(t, pool, child))
		}
		return
	}
	if got := reservations(); len(got) != 1 || got[0].ID != before[0].ID || architectStarts(t, pool, child) != 0 {
		t.Fatalf("during the hold, the reservations are %+v with %d architect starts; want %s alone and no start",
			got, architectStarts(t, pool, child), before[0].ID)
	}

	held.Store(false)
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
		t.Fatalf("after the hold, Dispatch was asked under %v, with the reservations %+v and %d architect starts; want %d requests under %s, no reservation and one start",
			sent, reservations(), architectStarts(t, pool, child), wantSends, before[0].ID)
	}
}
