package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// outboxRowStands is whether the outbox still holds row id: a finished row is deleted.
func outboxRowStands(t *testing.T, r *ownerHoldRig, id int64) bool {
	t.Helper()
	var stands bool
	if err := r.pool.QueryRow(context.Background(), "select exists (select 1 from outbox where id = $1)", id).Scan(&stands); err != nil {
		t.Fatalf("read whether row %d stands: %v", id, err)
	}
	return stands
}

// A write-back of the owner's slot whose every attempt fails, as a render of the owner's own App
// fails once that App's installation has left the repository's owner, holds a notice to the owner
// queued after it for slotWriteBackAttempts attempts and no longer. Each attempt but the last is
// retried on the row's backoff, and the notice waits as a notice held for its architect. The last
// attempt's failure finishes the row, with one line that says the slot was not written back
// (slotWriteBackDroppedLine), and the notice is published.
//
// The control retries every failure without an attempt bound. The row remains after its last
// allowed attempt and still holds the notice.
func TestAWriteBackThatAlwaysFailsHoldsLaterNoticesForItsAttemptsAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newOwnerHoldRig(t, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, "implementer:owner", "reviewer")
	r.started(t, record.PlaceStep, 1, true)
	r.rt.ScriptSlotWrite(errors.New("render the review App's credential: the App has no installation on acme"))
	slot := r.slotCredentialRow(t)
	notice := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer,
		Phase: phase.Reviewing, Summary: "approved"}, r.now))
	for attempt := range slotWriteBackAttempts {
		if err := r.runner.execute(ctx, notice); !errors.Is(err, errNoticeWaits) {
			t.Fatalf("the notice before attempt %d of the write-back = %v, want a notice held for its architect", attempt+1, err)
		}
		slot.Attempts, slot.LeaseToken = attempt, leaseOutboxRow(t, r.pool, slot.ID)
		r.runner.settle(ctx, slot, r.runner.execute(ctx, slot))
		if stands := outboxRowStands(t, r, slot.ID); stands != (attempt+1 < slotWriteBackAttempts) {
			t.Fatalf("the write-back stands %t after its attempt %d of %d, want it to stand until its last", stands, attempt+1, slotWriteBackAttempts)
		}
	}
	if calls := slotCalls(r.rt, r.owner); len(calls) != slotWriteBackAttempts {
		t.Fatalf("the write-back asked the runtime %q of the owner's slot, want %d writes", calls, slotWriteBackAttempts)
	}
	dropped := loggedMessages(t, r.logged.String(), slotWriteBackDroppedLine)
	if len(dropped) != 1 || dropped[0]["claim"] != string(r.owner) || !strings.Contains(dropped[0]["error"].(string), "no installation on acme") {
		t.Fatalf("the write-back logged %v, want one line naming the owner's claim and the last attempt's failure", dropped)
	}
	notice.LeaseToken = leaseOutboxRow(t, r.pool, notice.ID)
	r.ran(t, notice, "the notice after the write-back's last attempt")
	if got := r.published(); len(got) != 1 {
		t.Fatalf("the notice after the write-back's last attempt published %v, want one", got)
	}
}

// A daemon stop ends the context of a write-back that runs, and the lane settles the row on a fresh
// context. On the write-back's last attempt that end is no failure of the write: the attempt's error
// is the cancelled context's, which a retry repairs, so the row stands to run again after the
// restart, and no line says the slot was dropped.
//
// The control: the last attempt's error wrapped as the write-back's last failure
// (slotWriteBackDropped) finishes the row and logs slotWriteBackDroppedLine.
func TestAWriteBackCutOffByAStopOnItsLastAttemptRunsAgain(t *testing.T) {
	t.Parallel()
	r := newOwnerHoldRig(t, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, "implementer:owner", "reviewer")
	r.started(t, record.PlaceStep, 1, true)
	r.rt.ScriptSlotWrite(context.Canceled)
	slot := r.slotCredentialRow(t)
	slot.Attempts, slot.LeaseToken = slotWriteBackAttempts-1, leaseOutboxRow(t, r.pool, slot.ID)
	stopped, stop := context.WithCancel(context.Background())
	stop()
	err := r.runner.execute(stopped, slot)
	if err == nil || permanentRefusal(slot, err) {
		t.Fatalf("the last attempt cut off by the stop = %v, want an error a retry repairs", err)
	}
	r.runner.settle(context.Background(), slot, err)
	if !outboxRowStands(t, r, slot.ID) {
		t.Fatal("the write-back cut off on its last attempt was finished, want it to stand and run again")
	}
	if dropped := loggedMessages(t, r.logged.String(), slotWriteBackDroppedLine); len(dropped) != 0 {
		t.Fatalf("the write-back cut off by the stop logged %v, want no line that says it was dropped", dropped)
	}
}

// A write-back reads the App of the role the owner's slot acts as now (sameApp, over the outbox's
// roleApp). While the owner does `coder:owner`, a step of a role its issue's plan defines, a read of
// that plan that fails is the row's error and no answer: the row writes nothing and stands, to be
// retried on its backoff, and the notice queued after it still waits. Once the read answers coder
// of the type testing, which acts as the review App, the owner's own, the row writes the slot back
// once, and the notice is published.
//
// The control treats a failed App read as another App. It finishes without writing the slot and
// lets the notice publish.
func TestAWriteBackRetriesAReadOfItsRolesAppThatFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newOwnerHoldRig(t, phase.Step, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, "coder:owner", "reviewer")
	r.started(t, record.PlaceStep, 1, false)
	var down atomic.Bool
	down.Store(true)
	r.runner.roleApp = appauth.RoleApps{Plan: func(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		if down.Load() {
			return appauth.Planned{}, errors.New("read the plan of " + issue + ": the store is down")
		}
		return appauth.Planned{Defines: role == "coder", Type: planwords.TypeTesting}, nil
	}}.Of
	slot := r.slotCredentialRow(t)
	notice := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer,
		Phase: phase.Reviewing, Summary: "approved"}, r.now))

	err := r.runner.execute(ctx, slot)
	if err == nil || !strings.Contains(err.Error(), "the store is down") || permanentRefusal(slot, err) {
		t.Fatalf("the write-back while the plan cannot be read = %v, want the read's failure, retried", err)
	}
	if calls := slotCalls(r.rt, r.owner); len(calls) != 0 {
		t.Fatalf("the write-back while the plan cannot be read asked the runtime %q, want nothing", calls)
	}
	if err := r.runner.execute(ctx, notice); !errors.Is(err, errNoticeWaits) {
		t.Fatalf("the notice behind the write-back = %v, want a notice held for its architect", err)
	}

	down.Store(false)
	r.ran(t, slot, "the write-back once the plan is read")
	if calls := slotCalls(r.rt, r.owner); len(calls) != 1 || calls[0] != "WriteSlotCredential" {
		t.Fatalf("the write-back once the plan is read asked the runtime %q, want one write", calls)
	}
	notice.LeaseToken = leaseOutboxRow(t, r.pool, notice.ID)
	r.ran(t, notice, "the notice after the write-back")
	if got := r.published(); len(got) != 1 {
		t.Fatalf("the notice after the write-back published %v, want one", got)
	}
}
