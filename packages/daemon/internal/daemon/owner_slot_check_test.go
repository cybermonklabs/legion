package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// checklessRuntime is the fake runtime whose issue pod pod-1 has launchers that answer no
// credential check (runtime.SlotCredentialChecks), as a pod built before the check has.
type checklessRuntime struct{ *fake.Runtime }

func (checklessRuntime) SlotChecksCredential(string, claim.Agent) (string, bool, error) {
	return "pod-1", false, nil
}

// ownerCheckReading is the sweep's reading of LEGION-1's pod pod-1 (groupDrift), over the owner's
// claim, which records its process in that pod, and the moment the oldest wait on the pod began
// (waitBegan).
func ownerCheckReading(t *testing.T, r *ownerHoldRig) podDrift {
	t.Helper()
	sup := r.runner.supervisor
	s := &supervision{cfg: config.Config{Project: "LEGION"}, plan: plan{project: "legion"}, log: quietLogger(), runtime: sup.deps.Runtime, supervisor: sup}
	group := []supervise.Claim{{Token: r.owner, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
		State: supervise.StateWorking, Locator: podUpdateLocator(r.owner, "LEGION-1", "pod-1")}}
	return s.groupDrift(context.Background(), "LEGION-1", group, nil)
}

// An act told to the owner as a role of another App than its own waits until its slot's launcher
// says the slot's gh files hold that App (slotHoldsApp), and a launcher of an image before the
// credential check never says it (runtime.ErrAwaitsPodUpdate). The row of such an act holds the
// pod from its idle release, so its wait is what opens the pod's update round: once the owner-step
// of the owner's `implementer:owner` step has waited on that launcher, the sweep's reading of the
// pod carries one reason of runtime.DriftCredentialCheck naming the owner's slot and the pod, which
// opens a round and breaks nothing, and the waits on the pod are dated from that ask (waitBegan).
// Once the check answers, as the launchers of the pod that replaces it do, the owner-step is
// published and the reading carries no reason.
//
// The controls: the reading before any act waits carries no reason, the launcher's image alone
// draining; and an owner-step of the owner's own App, the acceptance's, waits for nothing on that
// launcher, so its reading carries none either.
func TestAnOwnersActOnALauncherThatCannotCheckOpensThePodsRound(t *testing.T) {
	t.Parallel()
	t.Run("a step of another App", func(t *testing.T) {
		t.Parallel()
		r := newOwnerHoldRig(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, "implementer:owner", "reviewer")
		r.started(t, "step", 1, false)
		r.runner.supervisor.deps.Runtime = checklessRuntime{r.rt}
		r.rt.ScriptSlotHolds(runtime.ErrAwaitsPodUpdate)
		if drift := ownerCheckReading(t, r); drift.reading != podRead || len(drift.reasons) != 0 {
			t.Fatalf("the sweep reads the pod before any act waits as %+v, want no reason", drift)
		}

		row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Reason: "Step 1 of 2: implementer:owner.", OwnerStep: &record.NoticeStep{Task: "a", Kind: "step", Place: 1, Starts: 1}}, r.now))
		if err := r.runner.execute(context.Background(), row); !errors.Is(err, errNoticeWaits) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the implementer's owner-step on a launcher that cannot check = %v, want it held for the slot", err)
		}
		drift := ownerCheckReading(t, r)
		want := runtime.DriftReasons{{Kind: runtime.DriftCredentialCheck, Text: credentialCheckReason(claim.Agent(claim.RoleArchitect), "pod-1")}}
		if drift.reading != podRead || !slices.Equal(drift.reasons, want) || !drift.reasons.OpensRound() || drift.reasons.Breaks() {
			t.Fatalf("the sweep reads the pod the owner-step waits on as %+v, want the reasons %+v, which open a round and break nothing", drift, want)
		}
		if began := waitBegan(r.runner.supervisor.deps.Runtime, r.runner.supervisor, "LEGION-1", "pod-1", nil, nil); began.IsZero() {
			t.Fatalf("the waits on the pod began at the zero time, want the owner-step's ask")
		}

		r.rt.ScriptSlotHolds(nil)
		row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)
		if err := r.runner.execute(context.Background(), row); err != nil {
			t.Fatalf("the implementer's owner-step once the check answers = %v", err)
		}
		if got := r.published(); len(got) != 1 {
			t.Fatalf("the owner-step once the check answers published %v, want one", got)
		}
		if drift := ownerCheckReading(t, r); len(drift.reasons) != 0 {
			t.Fatalf("the sweep reads the pod once the check answers as %+v, want no reason", drift)
		}
	})

	t.Run("control: a step of the owner's own App", func(t *testing.T) {
		t.Parallel()
		r := newOwnerHoldRig(t, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, "implementer", "acceptance:owner")
		r.started(t, "step", 2, false)
		r.runner.supervisor.deps.Runtime = checklessRuntime{r.rt}
		r.rt.ScriptSlotHolds(runtime.ErrAwaitsPodUpdate)
		if err := r.told(t, record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleAcceptance, Phase: phase.Accepting, Reason: "Step 2 of 2: acceptance:owner.",
			OwnerStep: &record.NoticeStep{Task: "a", Kind: "step", Place: 2, Starts: 1}}); err != nil {
			t.Fatalf("the acceptance's owner-step on a launcher that cannot check = %v, want it published", err)
		}
		if drift := ownerCheckReading(t, r); len(drift.reasons) != 0 {
			t.Fatalf("the sweep reads the pod after the acceptance's owner-step as %+v, want no reason", drift)
		}
	})
}
