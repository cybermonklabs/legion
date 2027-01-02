package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const convertedProofRole = claim.RoleImplementer

func attachConvertedProof(t *testing.T, rig *podUpdateRig) *taskwayRuns {
	t.Helper()
	rig.s.plan.taskEnds = &taskEnds{}
	if err := prepareAgentRuns(rig.ctx, config.Config{}, &rig.s.plan, rig.st, rig.snapshot(), rig.log); err != nil {
		t.Fatal(err)
	}
	runs := rig.s.plan.agentRuns
	c := rig.claimOf(convertedProofRole)
	if runs == nil || rig.s.plan.agentRegistry.Runs()[c.Token].Generation != c.Generation {
		t.Fatalf("the boot failed to restore the converted run of %s, generation %d", c.Token, c.Generation)
	}
	runs.serve(taskway.NewAgents(), rig.s.plan.agentRegistry, rig.sup.post, rig.st, rig.clock.Now, rig.log)
	return runs
}

func tellConvertedProof(rig *podUpdateRig, runs *taskwayRuns, turn string, owesEnd bool) {
	c := rig.claimOf(convertedProofRole)
	rig.workers[convertedProofRole].SetStreaming(turn != "")
	runs.AgentStateTold(c.Token, podUpdatePod, 1, shimwire.LauncherChild{Generation: c.Generation, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: c.Session, Conversation: c.Session, Turn: turn, EndsUnsent: owesEnd}})
	rig.settleAll()
}
func savedConvertedProofRequest(t *testing.T) (states, request string) {
	t.Helper()
	states = t.TempDir()
	state := filepath.Join(states, string(convertedProofRole), "agent")
	leaveAnAgentsFiles(t, state)
	return states, filepath.Join(state, "saved", savedReportKey+launcherwire.SavedRequestSuffix)
}

func saveConvertedProofReport(t *testing.T, request string) {
	t.Helper()
	writeRoleFile(t, request, string(savedReportFile(t, 1, func(saved *launcherwire.SavedReport) {
		saved.Issue, saved.Path = podUpdateIssue, podUpdateReportPath
	})))
}

func expectConvertedReportCount(t *testing.T, pod podWithADisk, want int) {
	t.Helper()
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, fmt.Sprintf("the launchers report %d unsent reports", want), func() bool {
		got := pod.UnsentReports(podUpdateIssue, podUpdatePod)
		return got.Count == want && len(got.Unknown) == 0
	})
}

func expectConvertedPodRetained(t *testing.T, pod podWithADisk, when string) {
	t.Helper()
	before, live := pod.cluster.controllerSandboxPodOf(pod.name)
	if !live || before.uid != pod.uid || len(pod.evictions) != 0 {
		t.Fatalf("%s: UID %q, live %t, evictions %d, want the original UID %s and no eviction",
			when, before.uid, live, len(pod.evictions), pod.uid)
	}
}

func expectConvertedPodEvicted(t *testing.T, rig *podUpdateRig, pod podWithADisk, when string) {
	t.Helper()
	rig.sweepSettled()
	if len(pod.evictions) != 1 || pod.cluster.pod(pod.name) {
		t.Fatalf("%s: pending reports %+v and %d eviction requests, want one taking the original UID %s:\n%s",
			when, pod.UnsentReports(podUpdateIssue, podUpdatePod), len(pod.evictions), pod.uid, rig.logs.String())
	}
	eviction := <-pod.evictions
	if options := eviction.DeleteOptions; eviction.Name != pod.name || options == nil || options.Preconditions == nil ||
		options.Preconditions.UID == nil || string(*options.Preconditions.UID) != pod.uid {
		t.Fatalf("eviction = %+v, want pod %s with UID %s", eviction, pod.name, pod.uid)
	}
	t.Logf("%s: the eviction request named pod %s and original UID %s", when, pod.name, pod.uid)
	pod.cluster.requireServed(t)
}

func TestConvertedPodUpdateDeliversReportAfterProcessExit(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(convertedProofRole), readyWorker(claim.RoleTester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	c := rig.claimOf(convertedProofRole)
	if err := rig.st.RecordTaskwayRun(rig.ctx, store.TaskwayRun{Claim: c.Token, Generation: c.Generation}, rig.clock.Now()); err != nil {
		t.Fatal(err)
	}
	runs := attachConvertedProof(t, rig)
	rig.s.plan.taskEnds.read(dispatch.WorkflowSnapshot{Issue: podUpdateIssue}, nil)
	tellConvertedProof(rig, runs, "", false)
	states, request := savedConvertedProofRequest(t)
	saveConvertedProofReport(t, request)
	url, received, answer := holdDispatchReport(t)
	pod := podOfRealLaunchers(t, rig, runs, states, url, make(chan reportRoundEviction, 4))
	rig.s.runtime = pod
	if key := testwait.ReceiveWithin(t, reportStateBound, "the converted worker's report", "Dispatch has not received it", received); key != savedReportKey {
		t.Fatalf("Dispatch received report %s, want %s", key, savedReportKey)
	}
	expectConvertedReportCount(t, pod, 1)
	newPodUpdateRoute(t, rig.s, rig.sup, rig.log).answered(podUpdateIssue, requestedRound)
	rig.sweepSettled()
	expectConvertedPodRetained(t, pod, "before the process exit")

	rig.goneRefused(rig.refuseLaunches(), convertedProofRole, podUpdatePod, false)
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.sweepSettled()
	expectConvertedPodRetained(t, pod, "after observing the process exit and crossing the old grace period")
	expectConvertedReportCount(t, pod, 1)

	answer()
	answerFile := filepath.Join(filepath.Dir(request), savedReportKey+launcherwire.SavedAnswerSuffix)
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, "Dispatch's accepted receipt reaches the disk before eviction", func() bool {
		data, err := os.ReadFile(answerFile)
		var saved launcherwire.SavedAnswer
		if err != nil || json.Unmarshal(data, &saved) != nil || saved.Status != http.StatusOK {
			return false
		}
		var receipt report.Receipt
		return json.Unmarshal([]byte(saved.Body), &receipt) == nil && receipt.ID == "receipt" && receipt.Status == report.Accepted
	})
	expectConvertedReportCount(t, pod, 0)
	expectConvertedPodEvicted(t, rig, pod, "after Dispatch answered the exited worker's report")
}

func TestConvertedPodUpdateObsoleteReports(t *testing.T) {
	t.Parallel()
	t.Run("unreadable-file", func(t *testing.T) {
		t.Parallel()
		rig := podlessBreakingRound(t)
		states, request := savedConvertedProofRequest(t)
		if err := os.Symlink(filepath.Join(filepath.Dir(request), "absent"), request); err != nil {
			t.Fatal(err)
		}
		runs := newTaskwayRuns()
		runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, rig.log)
		pod := podOfRealLaunchers(t, rig, runs, states, "", nil)
		rig.s.runtime = pod
		expectConvertedReportCount(t, pod, 0)
		rig.sweepSettled()
		if calls := rig.issueReplacements(); len(calls) != 1 || calls[0].PodUID != podUpdatePod {
			t.Fatalf("unreadable request produced replacement calls %+v, want one for UID %s", calls, podUpdatePod)
		}
	})
}
