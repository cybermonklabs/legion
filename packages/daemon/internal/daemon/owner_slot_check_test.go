package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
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
// claim.
func ownerCheckReading(t *testing.T, r *ownerHoldRig) podDrift {
	t.Helper()
	s, group := ownerCheckSweep(r)
	return s.groupDrift(context.Background(), "LEGION-1", group, "pod-1", nil)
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
// of the owner's `implementer:owner` step has waited on the launcher of pod-1, the sweep's reading
// of pod-1 carries one reason of runtime.DriftCredentialCheck naming the owner's slot and the pod,
// which opens a round and breaks nothing, and the waits on the pod are dated from that ask
// (waitBegan). The wait is recorded on the pod whose launcher answered no check, pod-1 here
// (slotCheckWaits). The first reading by the issue of a round found open at the daemon's boot
// carries the same reason once the owner-step asked again since the boot (bootIssuePodDrift). Once
// the pod's launcher answers the check, as the launchers of the pod that replaces it do, the
// owner-step is published, its wait ends, and the reading carries no reason.
//
// The controls: before any act waits, the reading has no reason; an owner-step of the owner's own
// App, the acceptance's, waits for nothing on that launcher, so its reading has none either; a boot
// reading that leaves out the owner's wait (bootIssuePodDrift with no ownerCheckDrift) fails the
// boot row; and a published owner-step that leaves its wait standing fails the check that the wait
// ended.
func TestAnOwnersActOnALauncherThatCannotCheckOpensThePodsRound(t *testing.T) {
	t.Parallel()
	t.Run("a step of another App", func(t *testing.T) {
		t.Parallel()
		r := newOwnerHoldRig(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, "implementer:owner", "reviewer")
		r.started(t, record.PlaceStep, 1, false)
		rt := &podCheckRuntime{Runtime: r.rt, pod: "pod-1"}
		r.runner.supervisor.deps.Runtime = rt
		r.rt.ScriptSlotHolds(runtime.ErrAwaitsPodUpdate)
		if drift := ownerCheckReading(t, r); drift.reading != podRead || len(drift.reasons) != 0 {
			t.Fatalf("the sweep reads the pod before any act waits as %+v, want no reason", drift)
		}

		row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Reason: "Step 1 of 2: implementer:owner.", OwnerStep: &record.NoticeStep{Task: "a", Kind: record.PlaceStep, Place: 1, Starts: 1}}, r.now))
		if err := r.runner.execute(context.Background(), row); !errors.Is(err, errNoticeWaits) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the implementer's owner-step on a launcher that cannot check = %v, want it held for the slot", err)
		}
		if waits := r.runner.supervisor.slotChecks.of("LEGION-1", time.Now()); len(waits) != 1 || waits[0].pod != "pod-1" {
			t.Fatalf("the owner's waits after the ask = %+v, want one recorded on pod-1", waits)
		}
		drift := ownerCheckReading(t, r)
		want := runtime.DriftReasons{{Kind: runtime.DriftCredentialCheck, Text: credentialCheckReason(claim.Agent(claim.RoleArchitect), "pod-1")}}
		if drift.reading != podRead || !slices.Equal(drift.reasons, want) || !drift.reasons.OpensRound() || drift.reasons.Breaks() {
			t.Fatalf("the sweep reads the pod the owner-step waits on as %+v, want the reasons %+v, which open a round and break nothing", drift, want)
		}
		if boot := ownerCheckBootReading(t, r); !slices.Equal(boot, want) {
			t.Fatalf("the boot reading of the pod the owner-step asked again on since the boot = %+v, want %+v", boot, want)
		}
		s, _ := ownerCheckSweep(r)
		if began := waitBegan(rt, "LEGION-1", "pod-1", nil, nil, podPlanRoles{}, s.ownerCheckWaits("LEGION-1", "pod-1")); began.IsZero() {
			t.Fatalf("the waits on the pod began at the zero time, want the owner-step's ask")
		}

		rt.answers("pod-1", true)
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
		r.started(t, record.PlaceStep, 2, false)
		r.runner.supervisor.deps.Runtime = &podCheckRuntime{Runtime: r.rt, pod: "pod-1"}
		r.rt.ScriptSlotHolds(runtime.ErrAwaitsPodUpdate)
		if err := r.told(t, record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleAcceptance, Phase: phase.Accepting, Reason: "Step 2 of 2: acceptance:owner.",
			OwnerStep: &record.NoticeStep{Task: "a", Kind: record.PlaceStep, Place: 2, Starts: 1}}); err != nil {
			t.Fatalf("the acceptance's owner-step on a launcher that cannot check = %v, want it published", err)
		}
		if drift := ownerCheckReading(t, r); len(drift.reasons) != 0 {
			t.Fatalf("the sweep reads the pod after the acceptance's owner-step as %+v, want no reason", drift)
		}
	})
}

// declineRuntime is podCheckRuntime with the pod's lacks of podLacksFake: a pod pod-1 of LEGION-1
// made before the deployment defined the implementer, whose launchers answer no credential check.
type declineRuntime struct {
	*podCheckRuntime
	podLacksFake
}

// While a decline of the pod holds its round back (podKeepStands), the walk tells the controller of
// each wait on the pod once (tellWaitHeld), and an act told to the owner that waits on its slot's
// launcher, which cannot answer a credential check, is one: LEGION-1's decline of pod-1 stands for
// work the read found, the implementer's launch waits on the pod, and the owner's act waits on the
// launcher of the slot architect. One pod-wait-held notice names both: the implementer cannot
// start, the daemon cannot tell the architect its act, and the pod was made before its launchers
// answered a credential check. The next sweep under the same decline tells nothing more.
//
// The control: words that name every waiting role as one that cannot start (the notice before the
// owner's act was told apart) say "architect of LEGION-1 cannot start" and say nothing of its act.
func TestADeclineThatHoldsBackTheRoundTellsTheOwnersActThatWaitsOnTheCheck(t *testing.T) {
	t.Parallel()
	s, owner, told := ownerActWaitWalk(t, map[claim.Role]string{claim.RoleImplementer: "pod-1"})
	implementer := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
	group := []supervise.Claim{
		{Token: owner, Issue: "LEGION-1", Role: claim.RoleArchitect, State: supervise.StateWorking, Locator: podUpdateLocator(owner, "LEGION-1", "pod-1")},
		{Token: implementer, Issue: "LEGION-1", Role: claim.RoleImplementer, AwaitsPod: podUpdateLocator(implementer, "LEGION-1", "pod-1")},
	}
	declined := pods.IdleDecline{PodUID: "pod-1", Reason: pods.DeclineUnpushedWork, At: time.Now().Add(-time.Minute)}

	s.tellWaitHeld(context.Background(), "LEGION-1", "pod-1", group, nil, podPlanRoles{}, declined)
	if len(*told) != 1 || (*told)[0].Kind != record.PodWaitHeldNotice {
		t.Fatalf("the sweep under the decline told the controller %+v, want one pod-wait-held notice", *told)
	}
	for _, want := range []string{
		"implementer of LEGION-1 cannot start.",
		"The daemon cannot tell architect of LEGION-1 its next step, retro or merge forward",
		"The pod pod-1 of LEGION-1 was made before the deployment defined implementer, and before " + launchersAnsweredCredentialCheck + ".",
		"work that no branch or tag on origin holds",
		"opens no update round for implementer, architect while that read stands",
	} {
		if !strings.Contains((*told)[0].Reason, want) {
			t.Errorf("the notice %q does not say %q", (*told)[0].Reason, want)
		}
	}
	if strings.Contains((*told)[0].Reason, "architect of LEGION-1 cannot start") {
		t.Errorf("the notice %q says the architect cannot start, want its act named: its claim runs", (*told)[0].Reason)
	}

	s.tellWaitHeld(context.Background(), "LEGION-1", "pod-1", group, nil, podPlanRoles{}, declined)
	if len(*told) != 1 {
		t.Fatalf("the next sweep under the same decline told the controller %d notices, want the one: each wait is told once for each decline", len(*told))
	}
}

// While a limit of the project holds back the round that only the owner's act opens
// (ownerCheckDrift), the walk tells the controller of that act as what waits (tellLimitHeldWait):
// LEGION-1's owner's act waits on the launcher of the slot architect, which cannot answer a
// credential check, and no start or claim of the issue waits on pod-1. The one pod-wait-held
// notice says the daemon cannot tell the architect its act, that only the update round lets the
// daemon tell it, and names the limit, and says nothing of a start: the owner's claim runs.
//
// The control: the limit's words that named every waiting role as one that cannot start said
// "architect of LEGION-1 cannot start" and "lets architect start".
func TestALimitThatHoldsBackTheRoundTellsTheOwnersActThatWaitsOnTheCheck(t *testing.T) {
	t.Parallel()
	s, owner, told := ownerActWaitWalk(t, nil)
	group := []supervise.Claim{
		{Token: owner, Issue: "LEGION-1", Role: claim.RoleArchitect, State: supervise.StateWorking, Locator: podUpdateLocator(owner, "LEGION-1", "pod-1")},
	}

	s.tellLimitHeldWait(context.Background(), "LEGION-1", "pod-1", group, nil, podPlanRoles{}, limitPodUpdateOpenRounds, 1, time.Now())
	if len(*told) != 1 || (*told)[0].Kind != record.PodWaitHeldNotice || (*told)[0].Role != claim.RoleArchitect {
		t.Fatalf("the sweep under the limit told the controller %+v, want one pod-wait-held notice of the architect", *told)
	}
	reason := (*told)[0].Reason
	for _, want := range []string{
		"The daemon cannot tell architect of LEGION-1 its next step, retro or merge forward",
		"The pod pod-1 of LEGION-1 was made before " + launchersAnsweredCredentialCheck + ", so only the update round of the pod lets the daemon tell architect its act.",
		"The project's pod_update_max_open_rounds (1) holds back that round now.",
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("the notice %q does not say %q", reason, want)
		}
	}
	if strings.Contains(reason, "cannot start") || strings.Contains(reason, "lets architect start") {
		t.Errorf("the notice %q says the architect cannot start, want its act named: its claim runs", reason)
	}
}

// ownerActWaitWalk is the walk's supervision of LEGION-1's pod pod-1, whose launchers answer no
// credential check and which lacks each role of lacks (podLacksFake), with the act told to
// LEGION-1's owner waiting on the launcher of its slot (slotChecks), and the owner's token. Each
// controller notice of LEGION-1 the walk queues is gathered in told.
func ownerActWaitWalk(t *testing.T, lacks map[claim.Role]string) (*supervision, claim.Token, *[]record.ControllerNotice) {
	t.Helper()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	owner := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
	sup.slotChecks.asked(owner, "pod-1", time.Now())
	told := &[]record.ControllerNotice{}
	checks := declineRuntime{podCheckRuntime: &podCheckRuntime{Runtime: rt, pod: "pod-1"}, podLacksFake: podLacksFake{issue: "LEGION-1", lacks: lacks}}
	s := &supervision{cfg: config.Config{Project: "LEGION"}, log: quietLogger(), runtime: checks, supervisor: sup,
		plan: plan{project: "legion", clock: supervise.RealClock{}, enqueue: func(_ context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
			for _, payload := range payloads {
				if notice, ok := payload.(record.ControllerNotice); ok && issue == "LEGION-1" {
					*told = append(*told, notice)
				}
			}
			return true, nil
		}}}
	return s, owner, told
}
