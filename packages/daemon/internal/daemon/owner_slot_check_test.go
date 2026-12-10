package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// podCheckRuntime is the fake runtime that answers SlotChecksCredential for every slot with the
// live pod and whether its launcher answers a credential check, as answers last set them
// (runtime.SlotCredentialChecks).
type podCheckRuntime struct {
	*fake.Runtime
	mu     sync.Mutex
	pod    string
	checks bool
}

func (r *podCheckRuntime) SlotChecksCredential(string, claim.Agent) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pod, r.checks, nil
}

// answers makes every later SlotChecksCredential name pod as the live pod, its launcher answering
// a credential check where checks holds.
func (r *podCheckRuntime) answers(pod string, checks bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pod, r.checks = pod, checks
}

// An owner's act that waits on a launcher that answers no credential check waits on that
// launcher's pod alone. The owner-step of `implementer:owner` asks its slot while the live pod is
// pod-1, whose launcher answers no check: the wait stands on pod-1 and its drift names pod-1. Then
// pod-2 replaces pod-1 and its launcher has not connected yet, so the runtime names pod-2 and says
// it answers no check (sandbox's SlotChecksCredential): the wait recorded on pod-1 is no wait on
// pod-2, and pod-2 has no drift, so no round opens over a pod built to answer the check.
//
// The control: the owner-step's next ask on pod-2 meets a launcher that answers no check, so the
// wait stands on pod-2, begun at that ask, not at the ask on pod-1, and the drift names pod-2.
func TestAnOwnersWaitOnALauncherThatCannotCheckIsAWaitOnItsOwnPod(t *testing.T) {
	t.Parallel()
	r := newOwnerHoldRig(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, "implementer:owner", "reviewer")
	r.started(t, record.PlaceStep, 1, false)
	rt := &podCheckRuntime{Runtime: r.rt, pod: "pod-1"}
	sup := r.runner.supervisor
	sup.deps.Runtime = rt
	r.rt.ScriptSlotHolds(runtime.ErrAwaitsPodUpdate)
	row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Reason: "Step 1 of 2: implementer:owner.", OwnerStep: &record.NoticeStep{Task: "a", Kind: record.PlaceStep, Place: 1, Starts: 1}}, r.now))
	ask := func(on string) {
		t.Helper()
		if err := r.runner.execute(context.Background(), row); !errors.Is(err, errNoticeWaits) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the implementer's owner-step on %s, whose launcher answers no check, = %v, want it held for the slot", on, err)
		}
	}
	drift := func(pod string) runtime.DriftReasons {
		return runtime.DriftReasons{{Kind: runtime.DriftCredentialCheck, Text: credentialCheckReason(claim.Agent(claim.RoleArchitect), pod)}}
	}

	ask("pod-1")
	first := ownerCheckWaitsOn(rt, sup, "LEGION-1", "pod-1", time.Now())
	if len(first) != 1 || first[0].owner != r.owner || first[0].pod != "pod-1" {
		t.Fatalf("the owner's waits on pod-1 = %+v, want the owner's on pod-1", first)
	}
	if got := ownerCheckDrift(rt, sup, "LEGION-1", "pod-1", time.Now()); !slices.Equal(got, drift("pod-1")) {
		t.Fatalf("the drift of pod-1 = %+v, want %+v", got, drift("pod-1"))
	}

	rt.answers("pod-2", false)
	if waits := ownerCheckWaitsOn(rt, sup, "LEGION-1", "pod-2", time.Now()); len(waits) != 0 {
		t.Fatalf("the owner's waits on pod-2, whose launcher has not connected, = %+v, want none: the wait was met on pod-1", waits)
	}
	if got := ownerCheckDrift(rt, sup, "LEGION-1", "pod-2", time.Now()); len(got) != 0 {
		t.Fatalf("the drift of pod-2, whose launcher has not connected, = %+v, want none", got)
	}

	before := time.Now()
	row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)
	ask("pod-2")
	second := ownerCheckWaitsOn(rt, sup, "LEGION-1", "pod-2", time.Now())
	if len(second) != 1 || second[0].owner != r.owner || second[0].pod != "pod-2" {
		t.Fatalf("the owner's waits on pod-2 once its launcher answered no check = %+v, want the owner's on pod-2", second)
	}
	if second[0].since.Before(before) {
		t.Fatalf("the wait on pod-2 began at %s, before its ask at %s: a wait met on another pod begins again", second[0].since, before)
	}
	if got := ownerCheckDrift(rt, sup, "LEGION-1", "pod-2", time.Now()); !slices.Equal(got, drift("pod-2")) {
		t.Fatalf("the drift of pod-2 once its launcher answered no check = %+v, want %+v", got, drift("pod-2"))
	}
}
