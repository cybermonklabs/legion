package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// checklessRuntime is the fake runtime whose issue pod pod-1 has launchers that answer a
// credential check where checks holds true, and otherwise answer none (runtime.SlotCredentialChecks),
// as a pod built before the check has.
type checklessRuntime struct {
	*fake.Runtime
	checks *atomic.Bool
}

func (c checklessRuntime) SlotChecksCredential(string, claim.Agent) (string, bool, error) {
	return "pod-1", c.checks != nil && c.checks.Load(), nil
}

// ownerCheckSweep is the supervision of the sweep over the runtime of r's outbox, on the wall
// clock, and the group of LEGION-1's pod pod-1: the owner's claim, which records its process in
// that pod.
func ownerCheckSweep(r *ownerHoldRig) (*supervision, []supervise.Claim) {
	sup := r.runner.supervisor
	s := &supervision{cfg: config.Config{Project: "LEGION"}, plan: plan{project: "legion", clock: supervise.RealClock{}}, log: quietLogger(),
		runtime: sup.deps.Runtime, supervisor: sup}
	group := []supervise.Claim{{Token: r.owner, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
		State: supervise.StateWorking, Locator: podUpdateLocator(r.owner, "LEGION-1", "pod-1")}}
	return s, group
}

// ownerCheckReading is the sweep's reading of LEGION-1's pod pod-1 (groupDrift), over the owner's
// claim, and the moment the oldest wait on the pod began (waitBegan).
func ownerCheckReading(t *testing.T, r *ownerHoldRig) podDrift {
	t.Helper()
	s, group := ownerCheckSweep(r)
	return s.groupDrift(context.Background(), "LEGION-1", group, nil)
}

// ownerCheckBootReading is the first reading since the daemon's boot of LEGION-1's pod pod-1, made
// by the issue for an update round found open there (bootIssuePodDrift), over the owner's claim.
func ownerCheckBootReading(t *testing.T, r *ownerHoldRig) runtime.DriftReasons {
	t.Helper()
	s, group := ownerCheckSweep(r)
	r.rt.ScriptIssuePod("LEGION-1", "pod-1")
	reader, ok := s.runtime.(runtime.IssuePodDriftReader)
	if !ok {
		t.Fatal("the runtime reads no pod's drift by its issue")
	}
	reasons, err := s.bootIssuePodDrift(context.Background(), reader, "LEGION-1", group, "", "pod-1", nil)
	if err != nil {
		t.Fatalf("the boot reading of pod-1 = %v", err)
	}
	return reasons
}

// An act told to the owner as a role of another App than its own waits until its slot's launcher
// says the slot's gh files hold that App (slotHoldsApp), and a launcher of an image before the
// credential check never says it (runtime.ErrAwaitsPodUpdate). The row of such an act holds the
// pod from its idle release, so its wait is what opens the pod's update round: once the owner-step
// of the owner's `implementer:owner` step has waited on that launcher, the sweep's reading of the
// pod carries one reason of runtime.DriftCredentialCheck naming the owner's slot and the pod, which
// opens a round and breaks nothing, and the waits on the pod are dated from that ask (waitBegan).
// The outbox asks the runtime to write the slot and whether it holds the implement App; which App
// the write gives a slot whose launcher cannot check is the runtime's to judge, and the sandbox
// runtime keeps the owner's own App there (sandbox's
// TestARefreshKeepsTheOwnersOwnAppOnALauncherThatCannotCheck). The first reading by the issue of a
// round found open at the daemon's boot carries the same reason once the owner-step asked again
// since the boot (bootIssuePodDrift). Once the pod's launcher answers the check, as the launchers of
// the pod that replaces it do, the owner-step is published, its wait ends, and the reading carries
// no reason.
//
// The controls: before any act waits, the reading has no reason; an owner-step of the owner's own
// App, the acceptance's, waits for nothing on that launcher, so its reading has none either; and a
// published owner-step that leaves its wait standing fails the check that the wait ended.
func TestAnOwnersActOnALauncherThatCannotCheckOpensThePodsRound(t *testing.T) {
	t.Parallel()
	t.Run("a step of another App", func(t *testing.T) {
		t.Parallel()
		r := newOwnerHoldRig(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, "implementer:owner", "reviewer")
		r.started(t, "step", 1, false)
		checks := &atomic.Bool{}
		r.runner.supervisor.deps.Runtime = checklessRuntime{Runtime: r.rt, checks: checks}
		r.rt.ScriptSlotHolds(runtime.ErrAwaitsPodUpdate)
		if drift := ownerCheckReading(t, r); drift.reading != podRead || len(drift.reasons) != 0 {
			t.Fatalf("the sweep reads the pod before any act waits as %+v, want no reason", drift)
		}

		row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Reason: "Step 1 of 2: implementer:owner.", OwnerStep: &record.NoticeStep{Task: "a", Kind: "step", Place: 1, Starts: 1}}, r.now))
		if err := r.runner.execute(context.Background(), row); !errors.Is(err, errNoticeWaits) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the implementer's owner-step on a launcher that cannot check = %v, want it held for the slot", err)
		}
		if got, want := slotCalls(r.rt, r.owner), []string{"WriteSlotCredential", "SlotHoldsCredential implementer"}; !slices.Equal(got, want) {
			t.Fatalf("the owner-step on a launcher that cannot check asked the slot %v, want %v: the write, whose App the runtime judges, and the check", got, want)
		}
		drift := ownerCheckReading(t, r)
		want := runtime.DriftReasons{{Kind: runtime.DriftCredentialCheck, Text: credentialCheckReason(claim.Agent(claim.RoleArchitect), "pod-1")}}
		if drift.reading != podRead || !slices.Equal(drift.reasons, want) || !drift.reasons.OpensRound() || drift.reasons.Breaks() {
			t.Fatalf("the sweep reads the pod the owner-step waits on as %+v, want the reasons %+v, which open a round and break nothing", drift, want)
		}
		if boot := ownerCheckBootReading(t, r); !slices.Equal(boot, want) {
			t.Fatalf("the boot reading of the pod the owner-step asked again on since the boot = %+v, want %+v", boot, want)
		}
		if began := waitBegan(r.runner.supervisor.deps.Runtime, r.runner.supervisor, "LEGION-1", "pod-1", nil, nil, podPlanRoles{}, time.Now()); began.IsZero() {
			t.Fatalf("the waits on the pod began at the zero time, want the owner-step's ask")
		}

		checks.Store(true)
		r.rt.ScriptSlotHolds(nil)
		row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)
		if err := r.runner.execute(context.Background(), row); err != nil {
			t.Fatalf("the implementer's owner-step once the check answers = %v", err)
		}
		if got := r.published(); len(got) != 1 {
			t.Fatalf("the owner-step once the check answers published %v, want one", got)
		}
		if waits := r.runner.supervisor.slotChecks.of("LEGION-1", time.Now()); len(waits) != 0 {
			t.Fatalf("the owner's waits once the check answers = %+v, want none: the published owner-step ends its wait", waits)
		}
		if drift := ownerCheckReading(t, r); len(drift.reasons) != 0 {
			t.Fatalf("the sweep reads the pod once the check answers as %+v, want no reason", drift)
		}
	})

	t.Run("control: a step of the owner's own App", func(t *testing.T) {
		t.Parallel()
		r := newOwnerHoldRig(t, phase.Accepting, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, "implementer", "acceptance:owner")
		r.started(t, "step", 2, false)
		r.runner.supervisor.deps.Runtime = checklessRuntime{Runtime: r.rt}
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

// While a decline of the pod holds its round back (podKeepStands), the walk tells the controller of
// each wait on the pod once (tellWaitHeld), and an act told to the owner that waits on its slot's
// launcher, which cannot answer a credential check, is one: LEGION-1's decline of pod-1 stands for
// work the read found, the implementer's launch waits on the pod, and the owner's act waits on the
// launcher of the slot architect. One pod-wait-held notice names both: the implementer cannot
// start, the daemon cannot tell the architect its act, and the pod was made before its launchers
// answered a credential check. The next sweep under the same decline tells nothing more.
//
// The control: tellWaitHeld over the awaiting claims alone names the implementer, and says nothing
// of the architect's act.
func TestADeclineThatHoldsBackTheRoundTellsTheOwnersActThatWaitsOnTheCheck(t *testing.T) {
	t.Parallel()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	owner := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
	sup.slotChecks.asked(owner, time.Now())
	var told []record.ControllerNotice
	s := &supervision{cfg: config.Config{Project: "LEGION"}, log: quietLogger(), runtime: checklessRuntime{Runtime: rt}, supervisor: sup,
		plan: plan{project: "legion", clock: supervise.RealClock{}, enqueue: func(_ context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
			for _, payload := range payloads {
				if notice, ok := payload.(record.ControllerNotice); ok && issue == "LEGION-1" {
					told = append(told, notice)
				}
			}
			return true, nil
		}}}
	implementer := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
	group := []supervise.Claim{
		{Token: owner, Issue: "LEGION-1", Role: claim.RoleArchitect, State: supervise.StateWorking, Locator: podUpdateLocator(owner, "LEGION-1", "pod-1")},
		{Token: implementer, Issue: "LEGION-1", Role: claim.RoleImplementer, AwaitsPod: podUpdateLocator(implementer, "LEGION-1", "pod-1")},
	}
	declined := pods.IdleDecline{PodUID: "pod-1", Reason: pods.DeclineUnpushedWork, At: time.Now().Add(-time.Minute)}

	s.tellWaitHeld(context.Background(), "LEGION-1", "pod-1", group, podPlanRoles{}, declined)
	if len(told) != 1 || told[0].Kind != record.PodWaitHeldNotice {
		t.Fatalf("the sweep under the decline told the controller %+v, want one pod-wait-held notice", told)
	}
	for _, want := range []string{
		"implementer of LEGION-1 cannot start.",
		"The daemon cannot tell architect of LEGION-1 its next step, retro or merge forward",
		"The pod pod-1 of LEGION-1 was made before the deployment defined implementer and before " + launchersAnsweredCredentialCheck + ".",
		"work that no branch or tag on origin holds",
		"opens no update round for implementer, architect while that read stands",
	} {
		if !strings.Contains(told[0].Reason, want) {
			t.Errorf("the notice %q does not say %q", told[0].Reason, want)
		}
	}
	if strings.Contains(told[0].Reason, "architect of LEGION-1 cannot start") {
		t.Errorf("the notice %q says the architect cannot start, want its act named: its claim runs", told[0].Reason)
	}

	s.tellWaitHeld(context.Background(), "LEGION-1", "pod-1", group, podPlanRoles{}, declined)
	if len(told) != 1 {
		t.Fatalf("the next sweep under the same decline told the controller %d notices, want the one: each wait is told once for each decline", len(told))
	}
}
