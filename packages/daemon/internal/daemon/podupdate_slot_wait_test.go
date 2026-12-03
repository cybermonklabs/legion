package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A start whose claim runs in a slot the pod was built without, though the pod holds the role of
// its step, waits on the pod and dates the round the walk opens: waitsOnPod and waitBegan ask the
// pod for the slot of the claim (runtime.PodLacks), not for the role alone. The control, asked for
// the role the pod holds, waits on nothing. Without the slot, a start of a second implementer
// `…-implementer-2` into a pod that holds `implementer` would never open a round, and a decline on
// record would hold a round that did open back with a zero date.
func TestAWaitingStartIsReadByTheSlotOfItsClaim(t *testing.T) {
	t.Parallel()
	const issue, pod = "LEGION-208", "pod-1"
	rt := podRolesRuntime{Runtime: fake.NewRuntime(), lacks: map[claim.Role]string{"implementer-2": pod}}
	if !waitsOnPod(rt, issue, pod, "implementer-2", claim.RoleImplementer) {
		t.Error("waitsOnPod for a start whose claim runs in the slot implementer-2 the pod lacks = false, want true")
	}
	if waitsOnPod(rt, issue, pod, claim.Agent(claim.RoleImplementer), claim.RoleImplementer) {
		t.Error("waitsOnPod asked for the role implementer the pod holds = true, want false")
	}
	began := time.Now().UTC().Add(-time.Minute)
	waiting := []record.WaitingStart{{Role: claim.RoleImplementer, Slot: "implementer-2", Since: began}}
	if got := waitBegan(rt, issue, pod, nil, waiting); !got.Equal(began) {
		t.Errorf("waitBegan for a start waiting on the slot implementer-2 = %s, want %s: the slot wait is never dated", got, began)
	}
}

// The sweep and the boot readings ask a runtime that answers runtime.PlanSlotsDrift for the slots
// the issue's plan names that its pod was built without (planSlotsDrift): a slot reason opens a
// round over the pod with no waiting start, and a plan read that fails is returned, so the caller
// reads the pod as unread and ends nothing. A runtime that does not answer it adds nothing.
func TestTheSweepReadsThePlansSlotsAsDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "slots architect, now architect, implementer-2"}
	opens := &supervision{log: quietLogger(), runtime: podRolesRuntime{Runtime: fake.NewRuntime(),
		slotsDrift: func(string) (runtime.DriftReasons, error) { return runtime.DriftReasons{reason}, nil }}}
	switch got, err := opens.planSlotsDrift(ctx, "LEGION-208"); {
	case err != nil:
		t.Fatalf("planSlotsDrift of a pod that lacks a slot its plan names = %v, want the slot reason", err)
	case len(got) != 1 || !got.OpensRound():
		t.Fatalf("planSlotsDrift = %v (opens a round %t), want the one slot reason that opens a round", got, got.OpensRound())
	}

	fail := errors.New("the database is not answering")
	unread := &supervision{log: quietLogger(), runtime: podRolesRuntime{Runtime: fake.NewRuntime(),
		slotsDrift: func(string) (runtime.DriftReasons, error) { return nil, fail }}}
	if _, err := unread.planSlotsDrift(ctx, "LEGION-208"); !errors.Is(err, fail) {
		t.Errorf("planSlotsDrift with a failed plan read = %v, want the read's error so the caller reads the pod as unread", err)
	}

	none := &supervision{log: quietLogger(), runtime: fake.NewRuntime()}
	if got, err := none.planSlotsDrift(ctx, "LEGION-208"); err != nil || got != nil {
		t.Errorf("planSlotsDrift of a runtime that answers no plan slots = %v, %v; want nothing", got, err)
	}
}
