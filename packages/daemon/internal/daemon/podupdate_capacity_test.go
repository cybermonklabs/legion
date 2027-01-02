package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type clusterRoomTestRuntime struct {
	*fake.Runtime
	waiting *atomic.Int64
}

func (r clusterRoomTestRuntime) WaitingForClusterRoom() (int, error) {
	return int(r.waiting.Load()), nil
}

type capacityFleetRuntime struct {
	*fake.Runtime
	pods *sandbox.Runtime
}

func (r capacityFleetRuntime) WaitingForClusterRoom() (int, error) {
	return r.pods.WaitingForClusterRoom()
}

func (r capacityFleetRuntime) ReplacePod(ctx context.Context, process runtime.Known, due func(context.Context) error) error {
	issue, _ := process.Claim.IssueKey()
	return r.Runtime.ReplacePod(ctx, process, func(ctx context.Context) error {
		return r.pods.ReplaceIssuePod(ctx, issue, podOf(process.Locator), due)
	})
}

func seedCapacitySandbox(t *testing.T, cluster *issueSandboxAPI, issue string) (name, uid string) {
	t.Helper()
	name = issueSandboxNamed(t, issue)
	s := issueSandbox(name, "sandbox-"+name, issue, issue)
	s["spec"].(map[string]any)["podTemplate"] = map[string]any{
		"metadata": map[string]any{"labels": s["metadata"].(map[string]any)["labels"]},
		"spec": map[string]any{
			"initContainers": []any{map[string]any{"name": "workspace-init", "image": "fixture",
				"command": []any{"/opt/legion/bin/legion", "workspace-init", "provision", "--issue", issue, "--repo", podUpdateRepo, "--default-branch", "main"}}},
			"containers": []any{map[string]any{"name": runtime.IssuePodContainer, "image": "fixture"}},
		},
	}
	cluster.mu.Lock()
	defer cluster.mu.Unlock()
	cluster.putLocked("sandboxes", name, s)
	return name, cluster.createPodLocked(name, s)
}

func setCapacityWait(t *testing.T, cluster *issueSandboxAPI, pods *sandbox.Runtime, name string, full bool) {
	t.Helper()
	cluster.mu.Lock()
	pod := kubeClone(cluster.objects["pods"][name])
	spec := pod["spec"].(map[string]any)
	want := 0
	if full {
		want = 1
		delete(spec, "nodeName")
		pod["status"] = map[string]any{"phase": "Pending", "conditions": []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Minute)),
			Message:            "192 Insufficient cpu, 192 Insufficient memory, 2 node(s) were unschedulable, 227 node(s) had untolerated taint(s), 44 node(s) didn't match Pod's node affinity/selector",
		}}}
	} else {
		spec["nodeName"] = "fixture-node"
		pod["status"] = sandboxPodStatus(spec)
	}
	cluster.putLocked("pods", name, pod)
	cluster.mu.Unlock()
	testwait.Eventually(t, fmt.Sprintf("the runtime to read %d pods waiting for cluster room", want), func() bool {
		got, err := pods.WaitingForClusterRoom()
		return err == nil && got == want
	})
}

func clusterRoomFor(rig *podUpdateRig, waiting *atomic.Int64) {
	rig.s.runtime = clusterRoomTestRuntime{Runtime: rig.rt, waiting: waiting}
}

func sweepCapacityRound(rig *podUpdateRig) {
	rig.t.Helper()
	rig.sweepSettled()
	rig.settleAll()
}

func wantNoCapacityPodAction(t *testing.T, rig *podUpdateRig) {
	t.Helper()
	wantCapacityPodKept(t, rig, 0)
}

func wantCapacityPodKept(t *testing.T, rig *podUpdateRig, wantRefusals int) {
	t.Helper()
	refusals := 0
	for _, call := range rig.rt.Calls() {
		if call.Method == "ReplacePodNotDue" && podOf(call.Pod.Locator) == podUpdatePod {
			refusals++
			continue
		}
		if strings.HasPrefix(call.Method, "Replace") || call.Method == "Release" || call.Method == "EndIssuePod" {
			t.Errorf("the runtime was asked to %s while the update must not touch its pod or volume", call.Method)
		}
	}
	if refusals != wantRefusals {
		t.Errorf("the runtime refused %d replacements of the original pod, want %d", refusals, wantRefusals)
	}
	if !rig.rt.IssueKeepsVolume(podUpdateIssue, rig.clock.Now()) {
		t.Error("the issue's kept volume is gone")
	}
}

func capacityReason(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "cluster") && (strings.Contains(text, "room") || strings.Contains(text, "capacity"))
}

func wantCapacityLog(t *testing.T, logs, action string) map[string]any {
	t.Helper()
	for _, entry := range loggedLines(t, logs, `"msg":`) {
		text := strings.ToLower(fmt.Sprint(entry))
		if entry["issue"] == podUpdateIssue && entry["pod"] == podUpdatePod && capacityReason(text) && strings.Contains(text, action) {
			return entry
		}
	}
	t.Errorf("no log named %s and its pod %s with the capacity reason and action %q:\n%s", podUpdateIssue, podUpdatePod, action, logs)
	return nil
}

func wantUnaskedRound(t *testing.T, rig *podUpdateRig, role claim.Role) supervise.Claim {
	t.Helper()
	c := rig.claimOf(role)
	if c.UpdateRound == "" || c.UpdateOpenedAt == nil {
		t.Fatalf("the %s records no new round on the first eligible sweep: round=%q opened=%v", role, c.UpdateRound, c.UpdateOpenedAt)
	}
	if asks := rig.asks(); c.UpdateTaskedAt != nil || c.UpdateSignalledAt != nil || c.UpdateHead != "" || len(asks) != 0 {
		t.Errorf("the due round %q asks for or carries consent: asked=%v answered=%v head=%q asks=%+v",
			c.UpdateRound, c.UpdateTaskedAt, c.UpdateSignalledAt, c.UpdateHead, asks)
	}
	return c
}

func wantCapacityLimit(t *testing.T, log map[string]any, want time.Time) {
	t.Helper()
	if got := log["limit_at_if_unpaused"]; got != want.Format(time.RFC3339) {
		t.Errorf("the cluster room log gives the limit at %v, want %v if the project keeps running: %+v", got, want, log)
	}
}

type unreadClusterRoomTestRuntime struct {
	*fake.Runtime
}

func (unreadClusterRoomTestRuntime) WaitingForClusterRoom() (int, error) {
	return 0, errors.New("the scheduler watch could not be read")
}

func TestUnknownClusterRoomHoldExpiresFromItsFirstReading(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	t.Run("opening", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(worker))
		rig.ownsKeptVolume(roundPodMadeAt)
		rig.drifts(podUpdateDrift)
		rig.s.runtime = unreadClusterRoomTestRuntime{Runtime: rig.rt}
		first := rig.clock.Now()

		sweepCapacityRound(rig)
		rig.wantNoRound("before the unknown room hold expires")
		room, err := rig.st.ReadPodUpdateRoom(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod, first)
		if err != nil || !room.Since.Equal(first) {
			t.Errorf("the first failed room read recorded its hold from %v, %v, want %v", room.Since, err, first)
		}
		rig.clock.advance(3*time.Hour - time.Second)
		sweepCapacityRound(rig)
		rig.wantNoRound("one second before the unknown room hold expires")
		rig.clock.advance(time.Second)
		sweepCapacityRound(rig)
		wantUnaskedRound(t, rig, worker)
	})
	t.Run("replacement", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(worker))
		rig.ownsKeptVolume(roundPodMadeAt)
		rig.drifts(podUpdateDrift)
		var waiting atomic.Int64
		clusterRoomFor(rig, &waiting)
		sweepCapacityRound(rig)
		rig.awaitRound(worker, podUpdateRound)
		rig.reportsNothingRunning(worker)
		first := rig.clock.Now()
		if err := rig.st.StartPodUpdateRoom(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod, first); err != nil {
			t.Fatal(err)
		}
		rig.s.runtime = unreadClusterRoomTestRuntime{Runtime: rig.rt}

		rig.clock.advance(3*time.Hour - time.Second)
		sweepCapacityRound(rig)
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("unknown room triggered replacement before the three-hour limit: %+v", calls)
		}
		rig.clock.advance(time.Second)
		sweepCapacityRound(rig)
		if calls := rig.replacements(); len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
			t.Fatalf("the expired unknown room hold replaced %+v, want exactly the original pod %s", calls, podUpdatePod)
		}
	})
}

func TestAWithdrawnControllerRequestReopensWithoutAProcessInItsPod(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	member := podlessMember(worker, supervise.StateQueued, false)
	member.reasons, member.unasked = requestedPodUpdateReasons, true
	rig := newPodUpdateRig(t, member)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.clockAt(podUpdateBound)
	var waiting atomic.Int64
	waiting.Store(1)
	clusterRoomFor(rig, &waiting)
	sweepCapacityRound(rig)
	if c := rig.claimOf(worker); c.UpdateRound != "" || c.Locator != nil {
		t.Fatalf("the withdrawn request left round %q and process %+v, want neither", c.UpdateRound, c.Locator)
	}
	requests, err := rig.st.PodUpdateRoomRequests(rig.ctx, podUpdateProject)
	if err != nil || len(requests[podUpdateIssue]) != 1 || requests[podUpdateIssue][0] != podUpdatePod {
		t.Fatalf("withdrawal did not preserve the request for the original pod: %v, %v", requests, err)
	}
	if calls := rig.issueReplacements(); len(calls) != 0 {
		t.Fatalf("the controller's request replaced its pod while the cluster was full: %+v", calls)
	}

	waiting.Store(0)
	rig.clock.advance(time.Second)
	sweepCapacityRound(rig)
	c := rig.claimOf(worker)
	if supervise.PodOfRound(c.UpdateRound) != podUpdatePod || c.UpdateReasons != requestedPodUpdateReasons || c.Locator != nil {
		t.Fatalf("the first sweep with room reopened round %q with reasons %q and process %+v, want the stored controller request on pod %s without a process", c.UpdateRound, c.UpdateReasons, c.Locator, podUpdatePod)
	}
	sweepCapacityRound(rig)
	if calls := rig.issueReplacements(); len(calls) != 1 || calls[0].PodUID != podUpdatePod {
		t.Fatalf("the recovered controller request replaced %+v, want exactly the original pod %s", calls, podUpdatePod)
	}
}

func TestAWithdrawnControllerRequestReportsItsLastWorkersFailureOnce(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	unregistered := queuedRole(claim.RoleTester)
	unregistered.session = false
	rig := newPodUpdateRig(t, readyWorker(worker), unregistered)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	newPodUpdateRoute(t, rig.s, rig.sup, rig.log).answered(podUpdateIssue, requestedRound)
	rig.awaitInRound(worker, podUpdateRound)
	rig.reportsNothingRunning(worker)

	waiting.Store(1)
	sweepCapacityRound(rig)
	rig.wantNoRound("after the request was withdrawn")
	sweepCapacityRound(rig)
	rig.wantNoControllerNotice("while a worker can still answer the request")
	rig.handle(worker, supervise.SessionConflict{Claim: rig.tokens[worker], Reason: "the worker lost its session name"})
	if c := rig.claimOf(worker); c.State != supervise.StateFailed {
		t.Fatalf("the last worker is %s, want failed", c.State)
	}

	waiting.Store(0)
	sweepCapacityRound(rig)
	sweepCapacityRound(rig)
	rig = rig.restart()
	clusterRoomFor(rig, &waiting)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	sweepCapacityRound(rig)
	var words []string
	for _, notice := range rig.notices() {
		if notice.Kind == record.PodWaitHeldNotice {
			words = append(words, notice.Reason)
		}
	}
	if len(words) != 1 || !strings.Contains(words[0], podUpdateIssue) || !strings.Contains(words[0], podUpdatePod) ||
		!strings.Contains(words[0], "last worker failed") {
		t.Fatalf("the controller's notices about the waiting request = %q, want one naming the pod and the last worker's failure", words)
	}
	requests, err := rig.st.PodUpdateRoomRequests(rig.ctx, podUpdateProject)
	if err != nil || !slices.Equal(requests[podUpdateIssue], []string{podUpdatePod}) {
		t.Fatalf("the notice left requests %v, %v; want the original request kept for a worker to retry", requests, err)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the outstanding request replaced a pod without an eligible worker: %+v", calls)
	}
}

func TestUpgradeRestatesTheControllerRoundOpenedByARollback(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name     string
		atLaunch bool
	}{
		{name: "the sweep restates the old controller request"},
		{name: "the launch fence keeps the old controller request", atLaunch: true},
	} {
		t.Run(check.name, func(t *testing.T) {
			const worker = claim.RoleImplementer
			rig := newPodUpdateRig(t, readyWorker(worker))
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.ownsKeptVolume(roundPodMadeAt)
			rig.drifts(podUpdateDrift)
			var waiting atomic.Int64
			clusterRoomFor(rig, &waiting)
			sweepCapacityRound(rig)
			rig.awaitInRound(worker, podUpdateRound)
			rig.reportsNothingRunning(worker)
			waiting.Store(1)
			sweepCapacityRound(rig)
			rig.wantNoRound("after the automatic round was withdrawn")
			requests, err := rig.st.PodUpdateRoomRequests(rig.ctx, podUpdateProject)
			if err != nil || len(requests) != 0 {
				t.Fatalf("the automatic round recorded controller requests %v, %v; want none", requests, err)
			}

			rig.clock.advance(time.Second)
			opened := rig.clock.Now()
			if _, err := rig.pool.Exec(rig.ctx, `update claims set update_round = $2, update_reasons = $3, update_opened_at = $4,
		update_tasked_at = $4, update_signalled_at = $4, update_head = 'a1b2c3d' where token = $1`,
				string(rig.tokens[worker]), podUpdateRound, requestedPodUpdateReasons, opened); err != nil {
				t.Fatalf("write the controller's round as the old daemon did: %v", err)
			}
			rig = rig.restart()
			clusterRoomFor(rig, &waiting)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.ownsKeptVolume(roundPodMadeAt)
			before := rig.claimOf(worker)
			if before.UpdateWireRound() != podUpdateRound || before.UpdateReasons != requestedPodUpdateReasons || before.UpdateSignalledAt == nil {
				t.Fatalf("the upgrade did not read the legacy controller round and its answer: %+v", before)
			}
			if _, err := rig.st.PutClaim(rig.ctx, supervise.StoredClaim(before)); err != nil {
				t.Fatalf("write the restored claim before deciding its round: %v", err)
			}
			if check.atLaunch {
				err := rig.s.roundRoomLastWord(rig.ctx, podUpdateIssue, before.UpdateWireRound(), rig.snapshot())
				if !errors.Is(err, errPodUpdateWithdrawn) {
					t.Fatalf("the launch fence for the old packet name returned %v, want it withdrawn", err)
				}
				rig.settleAll()
			} else {
				sweepCapacityRound(rig)
			}
			rig.wantNoRound("once the legacy packet name has been fenced")
			requests, err = rig.st.PodUpdateRoomRequests(rig.ctx, podUpdateProject)
			if err != nil || !slices.Equal(requests[podUpdateIssue], []string{podUpdatePod}) {
				t.Fatalf("the upgrade discarded the controller's request while fencing its old packet name: %v, %v", requests, err)
			}
			waiting.Store(0)
			rig.clock.advance(time.Second)
			sweepCapacityRound(rig)
			fresh := wantUnaskedRound(t, rig, worker)
			if fresh.UpdateWireRound() != podUpdateRound+"/2" || fresh.UpdateReasons != requestedPodUpdateReasons || fresh.UpdateRound != podUpdateRound {
				t.Fatalf("the upgrade restated the controller's request as %+v, want a fresh epoch of the same pod", fresh)
			}
			wantStaleCapacityAnswerAndAskIgnored(t, rig, before.UpdateWireRound(), fresh)
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("the old answer authorized a pod replacement: %+v", calls)
			}
		})
	}
}

func TestUpgradeDoesNotRequeueARetiredControllerRoundOpenedByTheCurrentDaemon(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.ownsKeptVolume(roundPodMadeAt)
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	newPodUpdateRoute(t, rig.s, rig.sup, rig.log).answered(podUpdateIssue, requestedRound)
	before := rig.awaitInRound(worker, podUpdateRound)
	if before.UpdateWireRound() != podUpdateRound || before.UpdateReasons != requestedPodUpdateReasons {
		t.Fatalf("the first controller round was not recorded: %+v", before)
	}
	if err := rig.st.AdvancePodUpdateRoomEpoch(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod, 0, false); err != nil {
		t.Fatalf("retire the first epoch before its claims clear: %v", err)
	}

	rig = rig.restart()
	clusterRoomFor(rig, &waiting)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.ownsKeptVolume(roundPodMadeAt)
	if afterBoot := rig.claimOf(worker); afterBoot.UpdateWireRound() != podUpdateRound {
		t.Fatalf("the restart did not read the still-recorded retired round: %+v", afterBoot)
	}
	sweepCapacityRound(rig)
	rig.wantNoRound("once the retired round's claim clears")
	requests, err := rig.st.PodUpdateRoomRequests(rig.ctx, podUpdateProject)
	if err != nil || len(requests) != 0 {
		t.Fatalf("restart requeued a controller round this daemon intentionally retired: %v, %v", requests, err)
	}
	sweepCapacityRound(rig)
	rig.wantNoRound("on the next sweep with room")
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the retired request replaced a pod after restart: %+v", calls)
	}
}

func TestAPodlessWithdrawnRequestIsForgottenWhenItsPodLeaves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, current string
		lastClaimLeft bool
	}{
		{name: "absent"},
		{name: "different pod", current: "another-pod"},
		{name: "last claim left", lastClaimLeft: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const worker = claim.RoleImplementer
			member := podlessMember(worker, supervise.StateQueued, false)
			member.reasons, member.unasked = requestedPodUpdateReasons, true
			rig := newPodUpdateRig(t, member)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.clockAt(podUpdateBound)
			var waiting atomic.Int64
			waiting.Store(1)
			clusterRoomFor(rig, &waiting)
			sweepCapacityRound(rig)
			rig.wantNoRound("after withdrawal")

			rig.rt.ScriptIssuePod(podUpdateIssue, tc.current)
			waiting.Store(0)
			if tc.lastClaimLeft {
				rig.s.walkPodUpdates(rig.ctx, nil)
			} else {
				sweepCapacityRound(rig)
			}
			room, err := rig.st.ReadPodUpdateRoom(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod, rig.clock.Now())
			if err != nil || !room.Since.IsZero() {
				t.Fatalf("the original pod left, but its requested hold remains: %+v, %v", room, err)
			}
			rig.wantNoRound("after the original pod left")
			if calls := rig.issueReplacements(); len(calls) != 0 {
				t.Fatalf("the departed pod's request replaced %+v", calls)
			}
		})
	}
}

func TestARoundDoesNotOpenWhileAPodWaitsForRoom(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.ownsKeptVolume(roundPodMadeAt)
	rig.drifts(podUpdateDrift)
	var waiting atomic.Int64
	waiting.Store(7)
	clusterRoomFor(rig, &waiting)

	sweepCapacityRound(rig)
	rig.wantNoRound("the sweep while pods wait for cluster room")
	wantNoCapacityPodAction(t, rig)
	if opened, inFlight := charged(rig.s); !opened.IsZero() || len(inFlight) != 0 {
		t.Errorf("the held sweep charged an opening at %v with %v in flight, want neither", opened, inFlight)
	}
	if logged := wantCapacityLog(t, rig.logs.String(), ""); logged != nil {
		start, count, drift := false, false, false
		for _, value := range logged {
			switch v := value.(type) {
			case string:
				start = start || v == podUpdateStart.Format(time.RFC3339)
				drift = drift || strings.Contains(v, podUpdateDrift)
			case float64:
				count = count || v == 7
			}
		}
		if !start || !count || !drift {
			t.Errorf("the capacity hold log = %+v, want its start %s, wait count 7, and would-be drift %q", logged, podUpdateStart, podUpdateDrift)
		}
		wantCapacityLimit(t, logged, podUpdateStart.Add(3*time.Hour))
	}
	answer, asked, err := rig.s.postRequestedPodUpdate(rig.ctx, podUpdateIssue)
	if err == nil || !capacityReason(err.Error()) || answer.Opened || len(asked) != 0 {
		t.Errorf("the controller's request answered %+v, named %v, error %v; want a capacity refusal with no round or recipients", answer, asked, err)
	}
	rig.settleAll()
	rig.wantNoRound("after the controller's request while pods wait for room")

	waiting.Store(0)
	rig.clock.advance(time.Minute)
	sweepCapacityRound(rig)
	opened := wantUnaskedRound(t, rig, worker)
	if !opened.UpdateOpenedAt.Equal(rig.clock.Now()) || podOf(opened.Locator) != podUpdatePod {
		t.Errorf("the round opened at %v on pod %s, want this sweep at %v on %s", opened.UpdateOpenedAt, podOf(opened.Locator), rig.clock.Now(), podUpdatePod)
	}
	rig.reportsNothingRunning(worker)
	rig.awaitReplacement(1, "when room returns and the fresh round is otherwise due")
}

func TestARoundAtItsEndIsWithdrawnWhileAPodWaitsForRoom(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	for _, tc := range []struct {
		name, route string
		answered    bool
	}{
		{name: "sweep with legacy answers before the old grace", route: "sweep", answered: true},
		{name: "launch without answers after the old grace", route: "launch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := readyWorker(worker)
			member.round, member.reasons, member.owes = podUpdateRound, recordedReasons(podUpdateDrift), true
			members := []podUpdateRole{member}
			if tc.route == "launch" {
				member.state, member.inPod = supervise.StateQueued, false
				members[0] = member
			} else {
				peer := readyWorker(claim.RoleTester)
				peer.round, peer.reasons = member.round, member.reasons
				peer.unasked = true
				members = append(members, peer)
			}
			rig := newPodUpdateRig(t, members...)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.ownsKeptVolume(roundPodMadeAt)
			rig.drifts(podUpdateDrift)
			original := rig.awaitRound(worker, podUpdateRound)
			if original.Pending == nil || original.Pending.Begun() {
				t.Fatalf("fixture must hold one task that has not reached the worker: %+v", original.Pending)
			}
			if sent := promptsOf(rig.workers[worker], original.Pending.ID); len(sent) != 0 {
				t.Fatalf("the old round did not hold the next task: %+v", sent)
			}
			if original.UpdateSignalledAt != nil {
				t.Fatal("the fixture already recorded an answer")
			}
			if tc.answered {
				rig.answersWithoutReport(worker, "a1b2c3d")
				rig.answersWithoutReport(claim.RoleTester, "b1b2c3d")
				if c := rig.claimOf(worker); c.UpdateSignalledAt == nil || !c.UpdateSignalledAt.Before(podUpdateBound) {
					t.Fatalf("the worker did not answer before the old grace expired: %v", c.UpdateSignalledAt)
				}
			} else {
				rig.clockAt(podUpdateBound)
			}
			rig.reportsNothingRunning(worker)
			if tc.route == "sweep" {
				rig.reportsNothingRunning(claim.RoleTester)
			}
			var waiting atomic.Int64
			waiting.Store(2)
			clusterRoomFor(rig, &waiting)
			logStart := len(rig.logs.String())
			wantRefusals := 0
			if tc.route == "launch" {
				rig.intoRoundPod(worker)
				rig.handle(worker, supervise.RequestSpawn{Claim: original.Token, Exempt: true})
				launched := rig.awaitClaim(worker, "its launch to record a process", func(c supervise.Claim) bool { return c.Locator != nil })
				if pod := podOf(launched.Locator); pod != podUpdatePod {
					t.Fatalf("the launch entered %s, want the original pod %s kept", pod, podUpdatePod)
				}
				rig.registerInto(worker, podUpdatePod)
			} else {
				rig.sweepSettled()
				wantRefusals = 1
			}
			rig.settleAll()
			wantCapacityPodKept(t, rig, wantRefusals)
			room, err := rig.st.ReadPodUpdateRoom(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod, rig.clock.Now())
			if err != nil || room.Withdrawals != 1 || !room.Since.Equal(rig.clock.Now()) || rig.replacementRecords() != 0 {
				t.Fatalf("capacity hold %+v, error %v, replacement records %d; want one withdrawal starting now and no pending replacement", room, err, rig.replacementRecords())
			}
			for _, role := range members {
				c := rig.claimOf(role.role)
				if c.UpdateRound != "" || podOf(c.Locator) != podUpdatePod || c.UpdateSignalledAt != nil || c.UpdateTaskedAt != nil {
					t.Fatalf("the %s after withdrawal records round=%q pod=%s answered=%v asked=%v, want the round and consent gone and pod %s kept",
						role.role, c.UpdateRound, podOf(c.Locator), c.UpdateSignalledAt, c.UpdateTaskedAt, podUpdatePod)
				}
			}
			wantCapacityLimit(t, wantCapacityLog(t, rig.logs.String()[logStart:], "withdraw"), rig.clock.Now().Add(3*time.Hour))
			wantCapacityWithdrawalNotices(t, rig)
			c := rig.awaitClaim(worker, "the task that the round held to be acknowledged", func(c supervise.Claim) bool {
				return c.Pending != nil && c.Pending.ID == original.Pending.ID && !c.Pending.DeliveredAt.IsZero()
			})
			sent := promptsOf(rig.workers[worker], original.Pending.ID)
			if len(sent) != 1 || !strings.Contains(sent[0].Message, original.Pending.Task) || c.Session != original.Session {
				t.Fatalf("the original task reached session %q as %+v, want one delivery of %q in %q", c.Session, sent, original.Pending.Task, original.Session)
			}

			waiting.Store(0)
			rig.clock.advance(time.Minute)
			sweepCapacityRound(rig)
			fresh := wantUnaskedRound(t, rig, worker)
			if fresh.UpdateRound != original.UpdateRound || fresh.UpdateWireRound() == original.UpdateWireRound() {
				t.Fatal("the reopened round did not keep the stored pod name and advance the packet epoch")
			}
			wantStaleCapacityRoundMessagesIgnored(t, rig, original.UpdateRound, fresh)
			for _, member := range members {
				rig.reportsNothingRunning(member.role)
			}
			rig.awaitReplacement(1, "the fresh round that opened when room returned")
			rig.awaitClaim(worker, "the fresh round to end with the replacement", func(c supervise.Claim) bool {
				return c.UpdateRound == ""
			})
		})
	}
}

func TestAWithdrawnControllerRequestOpensAFreshRoundWhenRoomReturns(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.ownsKeptVolume(roundPodMadeAt)
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)
	route.answered(podUpdateIssue, requestedRound)
	original := rig.awaitInRound(worker, podUpdateRound)
	rig.reportsNothingRunning(worker)

	waiting.Store(1)
	sweepCapacityRound(rig)
	rig.awaitClaim(worker, "the controller's withdrawn round to end", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
	wantCapacityWithdrawalNotices(t, rig)
	sweepCapacityRound(rig)
	rig.wantNoRound("after withdrawing the controller's request while the cluster is still full")
	wantCapacityPodKept(t, rig, 1)

	waiting.Store(0)
	rig.clock.advance(time.Second)
	sweepCapacityRound(rig)
	fresh := wantUnaskedRound(t, rig, worker)
	if fresh.UpdateRound != original.UpdateRound || fresh.UpdateWireRound() == original.UpdateWireRound() || fresh.UpdateReasons != original.UpdateReasons ||
		!fresh.UpdateOpenedAt.Equal(rig.clock.Now()) || podOf(fresh.Locator) != podUpdatePod {
		t.Fatalf("the first sweep with room reopened %+v, want a fresh controller-requested round on the kept pod", fresh)
	}
	rig.reportsNothingRunning(worker)
	calls := rig.awaitReplacement(1, "when the fresh controller-requested round is due")
	if len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
		t.Fatalf("the fresh round replaced %+v, want exactly the kept pod %s", calls, podUpdatePod)
	}
}

type roomWithOutsideScope struct {
	clusterRoomTestRuntime
	stops atomic.Int64
}

func (r *roomWithOutsideScope) StopTaskScope(context.Context, runtime.Locator, uint64) error {
	r.stops.Add(1)
	return nil
}

func TestRoomDisappearingDuringReplacementPreparationKeepsOutsideTasks(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	gate := newLastWordGate()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		return &heldPreparationStore{Store: st, gate: gate}
	}}, readyWorker(worker))
	rig.ownsKeptVolume(roundPodMadeAt)
	scopeEnded := rig.bindOutsideTask(rig.claimOf(worker))
	var waiting atomic.Int64
	rt := &roomWithOutsideScope{clusterRoomTestRuntime: clusterRoomTestRuntime{Runtime: rig.rt, waiting: &waiting}}
	rig.s.runtime = rt
	rig.drifts(podUpdateDrift)
	sweepCapacityRound(rig)
	rig.awaitInRound(worker, podUpdateRound)
	rig.reportsNothingRunning(worker)

	swept := rig.sweepHeldAt(gate.entered)
	waiting.Store(1)
	close(gate.release)
	testwait.Receive(t, "the replacement preparation to finish", swept)
	if stopped, recorded := rt.stops.Load(), scopeEnded(); stopped != 0 || recorded {
		t.Fatalf("the withdrawn round stopped %d outside task scopes (recorded end %t), want no stops or recorded ends", stopped, recorded)
	}
	rig.awaitClaim(worker, "the capacity withdrawal to end the round", func(c supervise.Claim) bool {
		return c.UpdateRound == "" && c.PodReplacement == (supervise.PodReplacementHold{})
	})
	if n := rig.replacementRecords(); n != 0 {
		t.Fatalf("the withdrawn round left %d replacement records, want none", n)
	}
	wantCapacityPodKept(t, rig, 1)
	wantCapacityWithdrawalNotices(t, rig)
}

func wantCapacityWithdrawalNotices(t *testing.T, rig *podUpdateRig) {
	t.Helper()
	notices := map[string]int{}
	published := rig.drain().publishes()
	for _, sent := range published {
		if text := strings.ToLower(sent.message); capacityReason(text) && strings.Contains(text, "withdraw") && strings.Contains(text, "pod") {
			notices[sent.topic]++
		}
	}
	for role := range rig.tokens {
		if n := notices[rig.roleTopic(role)]; n != 1 {
			t.Errorf("the outbox published %d withdrawal notices naming capacity to the %s, want one: %+v", n, role, published)
		}
	}
}

func wantStaleCapacityRoundMessagesIgnored(t *testing.T, rig *podUpdateRig, old string, fresh supervise.Claim) {
	t.Helper()
	wantStaleCapacityAnswerAndAskIgnored(t, rig, old, fresh)
	rig.handle(fresh.Role, supervise.PodUpdateEnded{Claim: fresh.Token, Round: old})
	rig.handle(fresh.Role, supervise.PodUpdateOpen{Claim: fresh.Token, Round: old, Reasons: podUpdateDrift})
	if c := rig.claimOf(fresh.Role); c.UpdateRound != fresh.UpdateRound || c.UpdateTaskedAt != nil || c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Errorf("stale messages changed the new round: round=%q asked=%v answered=%v head=%q; want round %q with no consent",
			c.UpdateRound, c.UpdateTaskedAt, c.UpdateSignalledAt, c.UpdateHead, fresh.UpdateRound)
	}
}

func wantStaleCapacityAnswerAndAskIgnored(t *testing.T, rig *podUpdateRig, old string, fresh supervise.Claim) {
	t.Helper()
	err := rig.machineOf(fresh.Role).Handle(rig.ctx, supervise.PodUpdateSignalled{
		Claim: fresh.Token, Generation: fresh.Generation, Session: fresh.Session, Round: old, Head: "a1b2c3d",
	})
	if !errors.Is(err, supervise.ErrForeignUpdateRound) {
		t.Errorf("the answer to the withdrawn round returned %v, want a refusal because the answer names an old round", err)
	}
	ask := record.UpdateAsk{Role: fresh.Role, Claim: fresh.Token, Round: old, Pod: podUpdatePod, Text: "An ask of the withdrawn round"}
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, podUpdateIssue, ask, rig.clock.Now()))
	queued := rig.rows(record.OutboxKindUpdateAsk)
	if len(queued) != 1 {
		t.Fatalf("the outbox holds %d update asks, want only the delayed ask of the withdrawn round", len(queued))
	}
	published := rig.deliveredTo(fresh.Role)
	rig.runAsk(queued[0])
	if n := rig.deliveredTo(fresh.Role); n != published {
		t.Errorf("the delayed ask of the withdrawn round reached the %s", fresh.Role)
	}
}

func TestAReopenedRoundStoresThePodNameAndFencesEarlierReadyPackets(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.ownsKeptVolume(roundPodMadeAt)
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)
	route.answered(podUpdateIssue, requestedRound)
	original := rig.awaitInRound(worker, podUpdateRound)
	rig.reportsNothingRunning(worker)

	waiting.Store(1)
	sweepCapacityRound(rig)
	rig.awaitClaim(worker, "the withdrawn round to end", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
	waiting.Store(0)
	rig.clock.advance(time.Second)
	sweepCapacityRound(rig)
	fresh := wantUnaskedRound(t, rig, worker)
	if fresh.UpdateRound != podUpdateRound || rig.storedRound(worker) != podUpdateRound {
		t.Errorf("reopening stored round %q, want the published daemon's round name %q", rig.storedRound(worker), podUpdateRound)
	}
	if fresh.Generation != original.Generation || fresh.Session != original.Session || podOf(fresh.Locator) != podUpdatePod {
		t.Fatalf("the reopened round changed the original worker: before %+v, after %+v", original, fresh)
	}
	wantStaleCapacityAnswerAndAskIgnored(t, rig, original.UpdateRound, fresh)

	wireRound := podUpdateRound + "/2"
	text := "Answer update round " + wireRound
	ask := record.UpdateAsk{Role: fresh.Role, Claim: fresh.Token, Round: wireRound, Pod: podUpdatePod, Text: text}
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, podUpdateIssue, ask, rig.clock.Now()))
	rows := rig.rows(record.OutboxKindUpdateAsk)
	if len(rows) != 1 {
		t.Fatalf("the outbox holds %d asks, want the one for the current packet epoch", len(rows))
	}
	published := rig.deliveredTo(fresh.Role)
	rig.runAsk(rows[0])
	if delivered := rig.deliveredTo(fresh.Role); delivered != published+1 {
		t.Fatalf("the ask naming the current wire epoch reached the worker %d times, want once", delivered-published)
	}
	answer := supervise.PodUpdateSignalled{Claim: fresh.Token, Generation: fresh.Generation,
		Session: fresh.Session, Round: wireRound, Head: "e4f5a6b"}
	if err := rig.machineOf(worker).Handle(rig.ctx, answer); err != nil {
		t.Fatalf("the answer naming the current wire epoch %q returned %v, want acceptance", wireRound, err)
	}
	c := rig.claimOf(worker)
	if c.UpdateRound != podUpdateRound || c.UpdateSignalledAt == nil || c.UpdateHead != answer.Head {
		t.Fatalf("the current answer recorded round %q, signalled %v and head %q, want %q and head %q", c.UpdateRound, c.UpdateSignalledAt, c.UpdateHead, podUpdateRound, answer.Head)
	}
	raw := []supervise.Claim{original}
	if withdrawn, err := rig.s.recoverRoomWithdrawal(rig.ctx, podUpdateIssue, podUpdateRound, raw); err != nil || !withdrawn {
		t.Fatalf("recover the previous epoch: withdrawn=%t, %v", withdrawn, err)
	}
	done := make(chan struct{})
	rig.sup.drained(c.Token, done)
	testwait.Receive(t, "the delayed withdrawal to finish", done)
	if got := rig.claimOf(worker); got.UpdateWireRound() != wireRound || got.UpdateHead != answer.Head {
		t.Errorf("a delayed end of %q cleared report %q from %q: round=%q head=%q",
			original.UpdateWireRound(), answer.Head, wireRound, got.UpdateWireRound(), got.UpdateHead)
	}
	if err := rig.st.ForgetPodUpdateRoom(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod); err != nil {
		t.Fatal(err)
	}
	rig.handle(worker, supervise.PodUpdateOpen{Claim: c.Token, Round: original.UpdateWireRound(), Reasons: requestedPodUpdateReasons})
	if got := rig.claimOf(worker); got.UpdateWireRound() != wireRound || got.UpdateHead != answer.Head {
		t.Errorf("a delayed opening of %q replaced the report for %q after the room row was removed: round=%q head=%q",
			original.UpdateWireRound(), wireRound, got.UpdateWireRound(), got.UpdateHead)
	}
}

func TestReopeningAfterADiskBlockDoesNotReuseACapacityRound(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.ownsKeptVolume(roundPodMadeAt)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)
	route.answered(podUpdateIssue, requestedRound)
	rig.awaitInRound(worker, podUpdateRound)
	rig.reportsNothingRunning(worker)

	waiting.Store(1)
	sweepCapacityRound(rig)
	rig.awaitClaim(worker, "the withdrawn round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	waiting.Store(0)
	rig.clock.advance(time.Second)
	sweepCapacityRound(rig)
	fresh := wantUnaskedRound(t, rig, worker)
	if fresh.UpdateWireRound() != podUpdateRound+"/2" {
		t.Fatalf("the capacity reopen named %q, want /2", fresh.UpdateWireRound())
	}
	rig.s.settleBlockedPodRound(rig.ctx, podUpdateIssue, []supervise.Claim{fresh}, podUpdateRound, podDeparture{diskBlocked: "disk unread"})
	rig.awaitClaim(worker, "the disk-blocked round to end with its pod kept", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.clock.advance(time.Second)
	sweepCapacityRound(rig)
	next := wantUnaskedRound(t, rig, worker)
	if next.UpdateRound != podUpdateRound || next.UpdateWireRound() != podUpdateRound+"/3" {
		t.Errorf("the round after the disk block uses stored %q and wire %q, want %q and /3",
			next.UpdateRound, next.UpdateWireRound(), podUpdateRound)
	}
	wantStaleCapacityAnswerAndAskIgnored(t, rig, fresh.UpdateWireRound(), next)
}

func TestAQueuedReplacementCannotUseAReopenedRoundsConsent(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.ownsKeptVolume(roundPodMadeAt)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)
	route.answered(podUpdateIssue, requestedRound)
	rig.awaitInRound(worker, podUpdateRound)
	rig.reportsNothingRunning(worker)
	waiting.Store(1)
	sweepCapacityRound(rig)
	rig.wantNoRound("after withdrawing the first round")

	waiting.Store(0)
	rig.clock.advance(time.Second)
	sweepCapacityRound(rig)
	old := wantUnaskedRound(t, rig, worker)
	rig.reportsNothingRunning(worker)
	oldPlans := rig.s.walkPodUpdates(rig.ctx, rig.sweptClaims())
	if len(oldPlans) != 1 {
		t.Fatalf("the old round queued %d replacements, want one", len(oldPlans))
	}
	record, err := roundRecordOf(oldPlans[0])
	if err != nil {
		t.Fatal(err)
	}
	var stored replacementRecord
	if err := json.Unmarshal(record.Record, &stored); err != nil || stored.Round != podUpdateRound || stored.WireRound != podUpdateRound+"/2" {
		t.Fatalf("recorded replacement has stored name %q and packet name %q, want the pod name and /2: %v", stored.Round, stored.WireRound, err)
	}
	rig.s.settleBlockedPodRound(rig.ctx, podUpdateIssue, []supervise.Claim{old}, podUpdateRound, podDeparture{diskBlocked: "disk unread"})
	rig.settleAll()
	rig.wantNoRound("after the disk block ended the queued replacement's round")
	rig.clock.advance(time.Second)
	sweepCapacityRound(rig)
	next := wantUnaskedRound(t, rig, worker)
	if next.UpdateWireRound() != podUpdateRound+"/3" {
		t.Fatalf("the reopened packet name is %q, want /3", next.UpdateWireRound())
	}
	rig.reportsNothingRunning(worker)
	rig.s.replacePodForRound(rig.ctx, oldPlans[0])
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("a replacement queued by %q used consent from %q: %+v", old.UpdateWireRound(), next.UpdateWireRound(), calls)
	}
	sweepCapacityRound(rig)
	rig.awaitReplacement(1, "the newly decided replacement to complete")
}

func TestABlockedFirstRoundRetiresItsPacketNameBeforeAnyCapacityHold(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.ownsKeptVolume(roundPodMadeAt)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	route := newPodUpdateRoute(t, rig.s, rig.sup, rig.log)
	route.answered(podUpdateIssue, requestedRound)
	first := rig.awaitInRound(worker, podUpdateRound)
	rig.s.settleBlockedPodRound(rig.ctx, podUpdateIssue, []supervise.Claim{first}, podUpdateRound, podDeparture{diskBlocked: "disk unread"})
	rig.settleAll()
	rig.wantNoRound("after the disk block ended the first round")
	rig.clock.advance(time.Second)
	reopened := requestedRound
	reopened.Round += "/2"
	route.answered(podUpdateIssue, reopened)
	next := wantUnaskedRound(t, rig, worker)
	room, err := rig.st.ReadPodUpdateRoom(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod, rig.clock.Now())
	if err != nil || !room.Since.IsZero() {
		t.Fatalf("retiring a round without a capacity wait began its hold: %+v, %v", room, err)
	}
	if next.UpdateRound != podUpdateRound || next.UpdateWireRound() != podUpdateRound+"/2" {
		t.Errorf("the reopened round has stored name %q and packet name %q, want the original name and /2", next.UpdateRound, next.UpdateWireRound())
	}
	wantStaleCapacityAnswerAndAskIgnored(t, rig, first.UpdateWireRound(), next)
	waiting.Store(1)
	rig.reportsNothingRunning(worker)
	sweepCapacityRound(rig)
	room, err = rig.st.ReadPodUpdateRoom(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod, rig.clock.Now())
	if err != nil || !room.Since.Equal(rig.clock.Now()) {
		t.Fatalf("the first actual capacity wait did not start its own hold at %v: %+v, %v", rig.clock.Now(), room, err)
	}
	if !slices.ContainsFunc(rig.drain().publishes(), func(sent outboxPublish) bool {
		return strings.Contains(sent.message, "Update round "+next.UpdateWireRound()+" for "+podUpdateIssue+" was withdrawn")
	}) {
		t.Error("the capacity notice did not name the reopened round")
	}
}

func TestAnEarlierBootReadingCannotEraseAReopenedControllerRequest(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.ownsKeptVolume(roundPodMadeAt)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	first := rig.claimOf(worker)
	rig.handle(worker, supervise.PodUpdateOpen{Claim: first.Token, Round: podUpdateRound, Reasons: recordedReasons(podUpdateDrift)})
	first = rig.awaitInRound(worker, podUpdateRound)
	rig.s.restateRoundReasons(podUpdateIssue, []supervise.Claim{first}, podUpdateRound, runtime.DriftReasons{
		{Kind: runtime.DriftRepository, Text: podUpdateDrift},
	})
	rig.settleAll()
	rig.reportsNothingRunning(worker)
	waiting.Store(1)
	sweepCapacityRound(rig)
	rig.wantNoRound("after withdrawing the boot round")

	waiting.Store(0)
	rig.clock.advance(time.Second)
	reopened := requestedRound
	reopened.Round += "/2"
	newPodUpdateRoute(t, rig.s, rig.sup, rig.log).answered(podUpdateIssue, reopened)
	next := wantUnaskedRound(t, rig, worker)
	if next.UpdateWireRound() != podUpdateRound+"/2" {
		t.Fatalf("the reopened controller round's packet name is %q, want /2", next.UpdateWireRound())
	}
	rig.reportsNothingRunning(worker)
	waiting.Store(1)
	sweepCapacityRound(rig)
	requests, err := rig.st.PodUpdateRoomRequests(rig.ctx, podUpdateProject)
	if err != nil || len(requests[podUpdateIssue]) != 1 || requests[podUpdateIssue][0] != podUpdatePod {
		t.Fatalf("the second withdrawal did not preserve the controller's request for %s: %v, %v", podUpdatePod, requests, err)
	}
}

func TestAWithdrawnRoundRefusesOldPacketsBeforeItsEndIsApplied(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	member := readyWorker(worker)
	member.round, member.reasons, member.unasked = podUpdateRound, recordedReasons(podUpdateDrift), true
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		return pruning(st, t.TempDir(), quietLogger())
	}}, member)
	rig.ownsKeptVolume(roundPodMadeAt)
	original := rig.awaitRound(worker, podUpdateRound)
	if _, err := rig.pool.Exec(rig.ctx, `insert into pod_update_room (project, issue, pod_uid, began_at, withdrawals)
		values ($1, $2, $3, $4, 1)`, podUpdateProject, podUpdateIssue, podUpdatePod, rig.clock.Now()); err != nil {
		t.Fatal(err)
	}
	var waiting atomic.Int64
	clusterRoomFor(rig, &waiting)
	wantStaleCapacityAnswerAndAskIgnored(t, rig, podUpdateRound, original)
	sweepCapacityRound(rig)
	if c := rig.claimOf(worker); c.UpdateRound != "" || c.UpdateSignalledAt != nil || c.UpdateTaskedAt != nil || podOf(c.Locator) != podUpdatePod {
		t.Fatalf("after recovery the worker records round %q, answer %v, ask %v and pod %q; want only the original pod", c.UpdateRound, c.UpdateSignalledAt, c.UpdateTaskedAt, podOf(c.Locator))
	}
	if asks := rig.asks(); len(asks) != 1 || asks[0].Round != original.UpdateRound || len(rig.rows(record.OutboxKindUpdateAsk)) != 0 {
		t.Fatalf("after recovery the ask history is %+v, want only the injected stale ask and none pending", asks)
	}
	wantNoCapacityPodAction(t, rig)
}

func TestAPodsUpdateHoldEndsAfterThreeHours(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	t.Run("two pods keep separate first holds across a restart and pause", func(t *testing.T) {
		const role = claim.RoleImplementer
		cluster := newIssueSandboxAPI()
		nameA, podA := seedCapacitySandbox(t, cluster, fleetIssueA)
		nameB, podB := seedCapacitySandbox(t, cluster, fleetIssueB)
		roomName, _ := seedCapacitySandbox(t, cluster, "LEGION-421")
		cluster.run(t)
		issueA, issueB := limitIssue(1, fleetIssueA), limitIssue(2, fleetIssueB)
		issueA.pod, issueB.pod = podA, podB
		issueA.roles, issueB.roles = []claim.Role{role}, []claim.Role{role}
		var pause orderPause
		rig := newFleetRig(t, issueA, issueB)
		rig.sup.deps.Paused = pause.Paused
		pods := issueSandboxRuntime(t, cluster, rig.sup.store)
		rig.s.runtime = capacityFleetRuntime{Runtime: rig.rt, pods: pods}
		first := rig.clock.Now()
		tick := func(at time.Time) {
			t.Helper()
			rig.clock.advance(at.Sub(rig.clock.Now()))
			rig.tick()
			for _, token := range rig.tokens {
				done := make(chan struct{})
				rig.sup.drained(token, done)
				testwait.Receive(t, string(token)+" to take the sweep's events", done)
			}
		}
		wantHeld := func(issue, name string) {
			t.Helper()
			c := rig.claimOf(issue, role)
			if c.UpdateRound != "" || podOf(c.Locator) != rig.pods[issue] || len(rig.replacementsOf(rig.pods[issue])) != 0 {
				t.Fatalf("%s left its capacity hold at %v: round %q, pod %s", issue, rig.clock.Now(), c.UpdateRound, podOf(c.Locator))
			}
			if got := cluster.podUIDOf(name); got != rig.pods[issue] || cluster.mode(name) != "Running" {
				t.Fatalf("%s has pod %q in Sandbox mode %q while held; want original working pod %q", issue, got, cluster.mode(name), rig.pods[issue])
			}
		}
		refuseRequest := func(issue string) {
			t.Helper()
			answer, err := rig.s.requestPodUpdate(rig.ctx, issue)
			if err == nil || !capacityReason(err.Error()) || answer.Opened || answer.Round != "" {
				t.Fatalf("controller request of %s before its deadline: %+v, %v; want only a cluster-room refusal", issue, answer, err)
			}
		}
		openByRequest := func(at time.Time, issue string) supervise.Claim {
			t.Helper()
			rig.clock.advance(at.Sub(rig.clock.Now()))
			answer, err := rig.s.requestPodUpdate(rig.ctx, issue)
			if err != nil || !answer.Opened {
				t.Fatalf("controller request of %s at its deadline: %+v, %v; want a fresh round", issue, answer, err)
			}
			c, _, err := rig.sup.store.ReadClaim(rig.ctx, rig.token(issue, role))
			if err != nil || c.UpdateRound == "" || c.UpdateWireRound() != answer.Round || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(at) {
				t.Fatalf("%s records wire round %q (stored as %q) opened at %v (%v); want requested round %q at %v",
					issue, c.UpdateWireRound(), c.UpdateRound, c.UpdateOpenedAt, err, answer.Round, at)
			}
			return c
		}
		reportIdle := func(issue string) {
			t.Helper()
			c := rig.claimOf(issue, role)
			if known, err := rig.sup.store.PutClaimActivity(rig.ctx, c.Token, c.Generation, claim.SessionActivity{At: rig.clock.Now()}); err != nil || !known {
				t.Fatalf("report that nothing holds %s's pod: known=%t, %v", issue, known, err)
			}
		}
		wantEnded := func(issue, name, uid string) {
			t.Helper()
			if c := rig.claimOf(issue, role); c.UpdateRound != "" {
				t.Fatalf("%s still records round %q after replacement", issue, c.UpdateRound)
			}
			if calls := rig.replacementsOf(uid); len(calls) != 1 {
				t.Fatalf("%s's original pod %s has %d replacements, want one", issue, uid, len(calls))
			}
			if got := cluster.podUIDOf(name); got == "" || got == uid || cluster.mode(name) != "Running" {
				t.Fatalf("%s has pod %q and Sandbox mode %q after replacement of %s, want a new pod on the running template", issue, got, cluster.mode(name), uid)
			}
			cluster.mu.Lock()
			spec := kubeClone(cluster.objects["pods"][name]["spec"].(map[string]any))
			cluster.mu.Unlock()
			projected := false
			for _, raw := range spec["volumes"].([]any) {
				v := raw.(map[string]any)
				if v["name"] != "provision" {
					continue
				}
				secret := v["secret"].(map[string]any)
				for _, raw := range secret["items"].([]any) {
					item := raw.(map[string]any)
					if item["path"] == "replacement" && strings.HasPrefix(item["key"].(string), "replacement-") && secret["optional"] != true {
						projected = true
					}
				}
			}
			if !projected {
				t.Fatalf("the replacement pod for %s does not require the new provision key", issue)
			}
			meta := cluster.sandbox(name)["metadata"].(map[string]any)
			marks, _ := meta["annotations"].(map[string]any)
			if marks["legion.dev/round-displaced-pod"] != uid || marks["legion.dev/displaced-pod"] != uid {
				t.Fatalf("%s's Sandbox does not record the round's exact displaced pod %s", issue, uid)
			}
			if count, err := pods.WaitingForClusterRoom(); err != nil || count != 1 {
				t.Fatalf("cluster pressure during replacement of %s: %d waits, %v; want the pending pod still unschedulable", issue, count, err)
			}
		}

		rig.drifts(fleetIssueA, fleetDrift)
		setCapacityWait(t, cluster, pods, roomName, true)
		tick(first)
		wantHeld(fleetIssueA, nameA)

		setCapacityWait(t, cluster, pods, roomName, false)
		tick(first.Add(5 * time.Minute))
		initial := rig.awaitRound(fleetIssueA, role)
		reportIdle(fleetIssueA)
		version := cluster.sandbox(nameA)["metadata"].(map[string]any)["resourceVersion"]
		setCapacityWait(t, cluster, pods, roomName, true)
		tick(first.Add(10 * time.Minute))
		wantHeld(fleetIssueA, nameA)
		room, err := rig.sup.store.ReadPodUpdateRoom(rig.ctx, podUpdateProject, fleetIssueA, podA, rig.clock.Now())
		if err != nil || room.Withdrawals != 1 || !room.Since.Equal(first) {
			t.Fatalf("pressure returned with room hold %+v, error %v, want one withdrawal and the original hold at %v", room, err, first)
		}
		cluster.mu.Lock()
		_, provisioned := cluster.objects["secrets"][nameA+"-boot"]
		cluster.mu.Unlock()
		if provisioned || cluster.sandbox(nameA)["metadata"].(map[string]any)["resourceVersion"] != version {
			t.Fatal("the withdrawn round changed the working Sandbox or provisioned its successor")
		}

		second := first.Add(15 * time.Minute)
		rig.drifts(fleetIssueB, fleetDrift)
		tick(second)
		reportIdle(fleetIssueB)
		wantHeld(fleetIssueA, nameA)
		wantHeld(fleetIssueB, nameB)

		began := first.Add(30 * time.Minute)
		tick(began)
		id := openLegionPause(t, rig.pool, began)
		pause.id.Store(id)
		rig.clock.advance(30 * time.Minute)
		rig = rig.restart()
		rig.s.runtime = capacityFleetRuntime{Runtime: rig.rt, pods: pods}
		rig.drifts(fleetIssueA, fleetDrift)
		rig.drifts(fleetIssueB, fleetDrift)
		tick(rig.clock.Now())
		wantHeld(fleetIssueA, nameA)
		wantHeld(fleetIssueB, nameB)

		resumed := began.Add(time.Hour)
		endLegionPause(t, rig.pool, id, resumed)
		pause.id.Store(0)
		tick(first.Add(4*time.Hour - time.Second))
		refuseRequest(fleetIssueA)
		refuseRequest(fleetIssueB)
		wantHeld(fleetIssueA, nameA)
		wantHeld(fleetIssueB, nameB)

		firstBound := first.Add(4 * time.Hour)
		a := openByRequest(firstBound, fleetIssueA)
		if a.UpdateRound != initial.UpdateRound || a.UpdateWireRound() == initial.UpdateWireRound() {
			t.Fatalf("%s did not reopen the same pod round with a new packet name at its bound: stored=%q packet=%q opened=%v",
				fleetIssueA, a.UpdateRound, a.UpdateWireRound(), a.UpdateOpenedAt)
		}
		wantHeld(fleetIssueB, nameB)
		rig.signal(fleetIssueA, role, "a1b2c3d")
		if c := rig.claimOf(fleetIssueA, role); c.UpdateSignalledAt == nil || !c.UpdateSignalledAt.Before(firstBound.Add(podUpdateGrace)) {
			t.Fatalf("%s did not record the legacy answer before the old grace expired", fleetIssueA)
		}
		tick(firstBound)
		wantEnded(fleetIssueA, nameA, podA)
		wantHeld(fleetIssueB, nameB)

		launchCtx, stop := context.WithCancel(t.Context())
		defer stop()
		starts := make(chan shimwire.LauncherStart, 1)
		replacedA := cluster.podUIDOf(nameA)
		cluster.mu.Lock()
		key := cluster.launcherTokensLocked(nameA)[string(role)]
		bound := cluster.launchersBoundLocked(nameA, startingPod{uid: replacedA, unbound: []string{string(role)}})
		cluster.mu.Unlock()
		if key == "" || !bound {
			t.Fatalf("the replacement pod %s has no bound implementer launcher", replacedA)
		}
		go func() { _ = readImplementerOrder(launchCtx, pods, nameA, replacedA, key, starts) }()
		prompt := filepath.Join(t.TempDir(), "role.md")
		writeRoleFile(t, prompt, "You implement.")
		loc, err := pods.Spawn(launchCtx, runtime.SpawnSpec{
			Claim: a.Token, Project: podUpdateProject, Tree: fleetIssueA, Issue: fleetIssueA,
			Role: role, Generation: a.Generation + 1, BootToken: "boot", Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}},
			Repository: ghrepo.MustParse(podUpdateRepo), DefaultBranch: "main", PhaseCommits: builtinCommits(role),
		})
		if err != nil {
			t.Fatalf("launch %s after its completed round: %v", fleetIssueA, err)
		}
		newA := podOf(&loc)
		if newA != replacedA || cluster.podUIDOf(nameA) != newA {
			t.Fatalf("%s's launch records pod %q, Kubernetes shows %q; want a new pod replacing %s", fleetIssueA, newA, cluster.podUIDOf(nameA), podA)
		}
		seen, found := cluster.controllerSandboxPodOf(nameA)
		wantImage := issueSandboxOptions(t, rig.sup.store, quietLogger()).Image
		if !found || seen.uid != newA || len(seen.pod.Spec.Containers) == 0 || seen.pod.Spec.Containers[0].Image != wantImage {
			t.Fatalf("%s's replacement pod %s does not run the new template's worker image %s", fleetIssueA, newA, wantImage)
		}
		wantHeld(fleetIssueB, nameB)

		secondBound := second.Add(4 * time.Hour)
		tick(secondBound.Add(-time.Second))
		wantHeld(fleetIssueB, nameB)
		refuseRequest(fleetIssueB)
		b := openByRequest(secondBound, fleetIssueB)
		if b.UpdateSignalledAt != nil {
			t.Fatalf("%s unexpectedly answered its round at %v", fleetIssueB, b.UpdateSignalledAt)
		}
		tick(secondBound.Add(podUpdateGrace + time.Second))
		wantEnded(fleetIssueB, nameB, podB)
		if got, calls := cluster.podUIDOf(nameA), rig.replacementsOf(podA); got != newA || len(calls) != 1 {
			t.Fatalf("%s's expiry changed %s again: pod %q, replacements %d; want %s and one replacement", fleetIssueB, fleetIssueA, got, len(calls), newA)
		}
	})
	t.Run("first hold survives restart and excludes the pause", func(t *testing.T) {
		var pause orderPause
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: pause.Paused}, readyWorker(worker))
		rig.drifts(podUpdateDrift)
		rig.ownsKeptVolume(roundPodMadeAt)
		var waiting atomic.Int64
		waiting.Store(1)
		clusterRoomFor(rig, &waiting)
		first := podUpdateStart.Add(17 * time.Minute)
		rig.clockAt(first)
		sweepCapacityRound(rig)
		rig.wantNoRound("at the first capacity hold")
		wantNoCapacityPodAction(t, rig)

		beganPause := first.Add(30 * time.Minute)
		rig.clockAt(beganPause)
		pauseID := openLegionPause(t, rig.pool, beganPause)
		pause.id.Store(pauseID)
		rig.clockAt(first.Add(time.Hour))
		rig = rig.restart()
		rig.s.log = rig.log
		rig.drifts(podUpdateDrift)
		rig.ownsKeptVolume(roundPodMadeAt)
		clusterRoomFor(rig, &waiting)
		sweepCapacityRound(rig)
		rig.wantNoRound("at the restart during the pause")
		resumed := beganPause.Add(time.Hour)
		rig.clockAt(resumed)
		endLegionPause(t, rig.pool, pauseID, resumed)
		pause.id.Store(0)

		bound := first.Add(4 * time.Hour)
		for _, at := range []time.Time{first.Add(3 * time.Hour), bound.Add(-time.Second)} {
			logStart := len(rig.logs.String())
			rig.clockAt(at)
			sweepCapacityRound(rig)
			rig.wantNoRound("before three running hours of the capacity hold")
			wantNoCapacityPodAction(t, rig)
			wantCapacityLimit(t, wantCapacityLog(t, rig.logs.String()[logStart:], "no update round"), bound)
		}
		rig.clockAt(bound)
		logStart := len(rig.logs.String())
		sweepCapacityRound(rig)
		c := wantUnaskedRound(t, rig, worker)
		if !c.UpdateOpenedAt.Equal(bound) {
			t.Errorf("the capacity hold let the round open at %v, want exactly %s", c.UpdateOpenedAt, bound)
		}
		wantCapacityLog(t, rig.logs.String()[logStart:], "expir")
		rig.reportsNothingRunning(worker)
		rig.awaitReplacement(1, "once the capacity bound expires without another hold")
	})

	for _, tc := range []struct {
		name     string
		answered bool
	}{
		{"a legacy answer before grace cannot release an unfinished task", true},
		{"elapsed grace without an answer cannot release an unfinished task", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, _ := aWorkerWithItsLaunchedTask(t)
			launch := rig.latest()
			rig.handle(worker, supervise.StreamTurnStart{Claim: launch.Claim, DeliveryID: launch.BindingID})
			rig.awaitClaim(worker, "the agent to take the task", func(c supervise.Claim) bool {
				return c.Pending != nil && !c.Pending.ConfirmedAt.IsZero()
			})
			rig.handle(worker, supervise.StreamTurnEnd{Claim: launch.Claim})
			rig.handle(worker, supervise.StreamPromptResult{Claim: launch.Claim, DeliveryID: launch.BindingID, AgentInvoked: true, Status: "completed"})
			rig.awaitClaim(worker, "the worker to be between turns with its task unfinished", func(c supervise.Claim) bool {
				return c.State != supervise.StateWorking && c.Pending != nil && c.Pending.ID == launch.BindingID
			})
			rig.reportsNothingRunning(worker)
			rig.ownsKeptVolume(roundPodMadeAt)
			rig.drifts(podUpdateDrift)
			var waiting atomic.Int64
			waiting.Store(1)
			clusterRoomFor(rig.podUpdateRig, &waiting)
			sweepCapacityRound(rig.podUpdateRig)
			rig.wantNoRound("at the first capacity hold over an unfinished task")
			rig.clockAt(podUpdateStart.Add(3 * time.Hour))
			sweepCapacityRound(rig.podUpdateRig)
			opened := wantUnaskedRound(t, rig.podUpdateRig, worker)
			sweepCapacityRound(rig.podUpdateRig)
			wantNoCapacityPodAction(t, rig.podUpdateRig)
			if c := rig.claimOf(worker); c.UpdateRound != opened.UpdateRound || c.Pending == nil || c.Pending.ID != launch.BindingID || podOf(c.Locator) != podUpdatePod {
				t.Fatalf("the expired capacity hold changed the unfinished task or its round or pod: round=%q task=%+v pod=%s", c.UpdateRound, c.Pending, podOf(c.Locator))
			}
			if tc.answered {
				rig.answersWithoutReport(worker, "a1b2c3d")
			} else {
				rig.clockAt(opened.UpdateOpenedAt.Add(podUpdateGrace + time.Second))
			}
			if c := rig.claimOf(worker); (c.UpdateSignalledAt != nil) != tc.answered {
				t.Fatalf("answer recorded at %v, want answered=%t", c.UpdateSignalledAt, tc.answered)
			}
			logStart := len(rig.logs.String())
			sweepCapacityRound(rig.podUpdateRig)
			wantNoCapacityPodAction(t, rig.podUpdateRig)
			if c := rig.claimOf(worker); c.UpdateRound != opened.UpdateRound || c.Pending == nil ||
				c.Pending.ID != launch.BindingID || podOf(c.Locator) != podUpdatePod {
				t.Fatalf("a legacy round bypassed the unfinished task: round=%q task=%+v pod=%s",
					c.UpdateRound, c.Pending, podOf(c.Locator))
			}
			lines := loggedLines(t, rig.logs.String()[logStart:], backgroundWaitLine)
			if len(lines) == 0 {
				t.Fatal("the sweep did not identify the unfinished task as the remaining hold")
			}
			wantField(t, lines[len(lines)-1], "unfinishedTask", worker)
			rig.s.plan.taskEnds = &taskEnds{}
			rig.readsTakenReport(launch)
			sweepCapacityRound(rig.podUpdateRig)
			if calls := rig.replacements(); len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
				t.Fatalf("first sweep after the accepted report replaced %+v, want exactly the original pod %s", calls, podUpdatePod)
			}
		})
	}
}

func TestTheUpdateRoundKeepsAPodWithAnUnconfirmedStopAfterRestart(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"launch", "sweep"} {
		t.Run(route, func(t *testing.T) {
			member := func(role claim.Role) podUpdateRole {
				c := readyWorker(role)
				c.round, c.reasons, c.unasked = podUpdateRound, requestedPodUpdateReasons, true
				c.state, c.inPod = supervise.StateQueued, false
				return c
			}
			rig := newPodUpdateRig(t, member(claim.RoleImplementer), member(claim.RoleTester))
			stopped := rig.claimOf(claim.RoleTester)
			loc := podUpdateLocator(stopped.Token, podUpdateIssue, podUpdatePod)
			receipt := map[string]any{
				"id": "one-unconfirmed-stop", "stage": "stop", "boundary": "kubernetes", "class": "permanent",
				"code": "Forbidden", "cause": "stop_refused", "at": podUpdateStart,
				"pendingStop": map[string]any{"locator": loc},
			}
			if _, err := rig.pool.Exec(rig.ctx, `update claims set state = 'failed', infrastructure_failure = $2::jsonb where token = $1`, stopped.Token, receipt); err != nil {
				t.Fatal(err)
			}
			rig = rig.restart()
			rig.s.log = rig.log
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.ownsKeptVolume(roundPodMadeAt)
			if got := rig.claimOf(claim.RoleTester); got.Locator != nil || podOf(got.UnconfirmedInfrastructureStop()) != podUpdatePod {
				t.Fatalf("the restarted claim does not hold the old pod only through its refused stop: %+v", got)
			}
			if route == "launch" {
				if replace, err := rig.s.roundPodEndsAtLaunch(rig.ctx, rig.claimOf(claim.RoleImplementer).Token, podUpdatePod, roundTestRepository); err != nil || replace {
					t.Fatalf("the launcher can replace a pod whose stop was refused: replace=%t, %v", replace, err)
				}
			} else {
				sweepCapacityRound(rig)
			}
			wantNoCapacityPodAction(t, rig)
			rig.awaitRound(claim.RoleImplementer, podUpdateRound)
			if !strings.Contains(rig.logs.String(), "has not confirmed the stop") {
				t.Fatalf("the %s did not identify the unconfirmed stop as the hold", route)
			}
		})
	}
}
