package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func reportPluginActivity(t *testing.T, rig *podUpdateRig, role claim.Role) func(claim.BackgroundWork) {
	t.Helper()
	const secret = "pod-update-plugin-secret"
	worker := rig.claimOf(role)
	capability := sha256.Sum256([]byte(secret))
	rig.handle(role, supervise.RequestRegister{
		Claim: worker.Token, Generation: worker.Generation, Session: worker.Session, SessionFile: worker.SessionFile,
		CapabilityHash: capability[:], PluginContract: api.DaemonAPIVersion(),
	})
	server := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: rig.sup, Project: podUpdateProject, DispatchProject: "LEGION", ClaimActivity: rig.st, Log: quietLogger(),
	})
	return func(work claim.BackgroundWork) {
		t.Helper()
		body, err := json.Marshal(claim.ActivityRequest{
			ClaimToken: worker.Token, SessionID: worker.Session, Secret: secret,
			Activity: claim.SessionActivity{At: rig.clock.Now(), BackgroundWork: work},
		})
		if err != nil {
			t.Fatal(err)
		}
		reply := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(rig.ctx, http.MethodPost, "/legion/v1/claims/activity", bytes.NewReader(body))
		server.Handler.ServeHTTP(reply, request)
		if reply.Code != http.StatusNoContent {
			t.Fatalf("the plugin's activity report returned %d: %s", reply.Code, reply.Body)
		}
	}
}

func TestPodUpdatePluginWriterHoldsUntilItsActivityClears(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role), readyWorker(claim.RoleTester))
	postActivity := reportPluginActivity(t, rig, role)

	rig.envoyTurn(role)
	rig.clock.advance(time.Second)
	postActivity(claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}})
	rig.handle(role, supervise.StreamTurnEnd{Claim: rig.claimOf(role).Token})
	if c := rig.claimOf(role); c.State == supervise.StateWorking {
		t.Fatalf("the plugin worker is still in its turn: %s", c.State)
	}
	wantKept := func() {
		t.Helper()
		rig.sweepSettled()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("the due pod was replaced while the plugin still reported a background writer: %+v", calls)
		}
	}
	rig.drifts(podUpdateDrift)
	wantKept()
	rig.awaitRound(role, podUpdateRound)

	rig.clock.advance(podUpdateGrace + time.Minute)
	wantKept()
	lines := heldLines(t, rig)
	if len(lines) == 0 {
		t.Fatal("no sweep recorded the plugin writer's hold")
	}
	wantHold(t, lines[len(lines)-1], map[claim.Role][]string{role: {"async-job"}})

	postActivity(claim.BackgroundWork{})
	rig.sweepSettled()
	calls := rig.replacements()
	if len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
		t.Fatalf("the first sweep after the writer ended replaced %+v, want one replacement of %s", calls, podUpdatePod)
	}
}

func TestPodUpdateConvertedSavedReportHoldsUntilDispatchAcceptsIt(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	worker := rig.claimOf(role)
	states := t.TempDir()
	state := filepath.Join(states, string(role), "agent")
	leaveAnAgentsFiles(t, state)
	kept, err := journal.Open(filepath.Join(state, "journal"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := kept.BeginTurn(journal.KindWork, "", "", 0, false, true)
	if err != nil {
		_ = kept.Close()
		t.Fatal(err)
	}
	_, endErr := kept.EndTurn(turn.ID, journal.Ending{Reason: launcherwire.EndReasonCompleted}, []string{savedReportKey})
	closeErr := kept.Close()
	if endErr != nil || closeErr != nil {
		t.Fatalf("seed the converted worker's journal: finish turn: %v, close: %v", endErr, closeErr)
	}
	writeRoleFile(t, filepath.Join(state, "saved", savedReportKey+launcherwire.SavedRequestSuffix), string(savedReportFile(t, 1, func(report *launcherwire.SavedReport) {
		report.Issue, report.Path = podUpdateIssue, podUpdateReportPath
		report.Session = "ses-1"
	})))

	url, received, answer := holdDispatchReport(t)
	evictions := make(chan reportRoundEviction, 10)
	runs := newTaskwayRuns()
	agents := taskway.NewAgents()
	runs.serve(agents, taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, quietLogger())
	pod := podOfRealLaunchers(t, rig, runs, states, url, evictions, false)
	if err := runs.Ordered(rig.ctx, worker.Token, pod.uid, worker.Generation, "ses-1"); err != nil {
		t.Fatal(err)
	}
	agents.Took(worker.Token, taskway.AgentState{Connection: 1, Generation: worker.Generation})
	rig.s.plan.agentRuns = runs
	rig.s.runtime = pod

	if key := testwait.ReceiveWithin(t, reportStateBound, "the converted worker's report", "Dispatch has not received it", received); key != savedReportKey {
		t.Fatalf("Dispatch received report %q, want %s", key, savedReportKey)
	}
	reportCount := func(want int) {
		t.Helper()
		testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the launcher tells the report count", func() bool {
			got := pod.UnsentReports(podUpdateIssue, podUpdatePod)
			return got.Count == want && len(got.Unknown) == 0
		})
	}
	turnEndSaved := func() bool {
		t.Helper()
		var saved bool
		if err := rig.pool.QueryRow(rig.ctx, `select exists (
			select 1 from taskway_turn_ends where claim_token = $1 and turn = $2 and record->'saved' ? $3
		)`, string(worker.Token), turn.ID, savedReportKey).Scan(&saved); err != nil {
			t.Fatal(err)
		}
		return saved
	}
	wantKept := func() {
		t.Helper()
		rig.sweepSettled()
		if live, ok := pod.cluster.controllerSandboxPodOf(pod.name); !ok || live.uid != pod.uid || len(evictions) != 0 {
			t.Fatalf("while Dispatch held its answer: pod UID %q, live %t, %d evictions, want the original %s and no eviction", live.uid, ok, len(evictions), pod.uid)
		}
	}
	reportCount(1)
	rig.drifts(podUpdateDrift)
	wantKept()
	rig.awaitRound(role, podUpdateRound)
	rig.clock.advance(podUpdateGrace + time.Minute)
	wantKept()
	if turnEndSaved() {
		t.Fatal("the daemon recorded the end of the converted worker's turn before Dispatch answered its report")
	}

	answer()
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the daemon to record the report's turn end", turnEndSaved)
	reportCount(0)
	rig.sweepSettled()
	if pod.cluster.pod(pod.name) || len(evictions) != 1 {
		t.Fatalf("the first sweep after delivery: original pod live %t, %d evictions, want the pod gone and one eviction", pod.cluster.pod(pod.name), len(evictions))
	}
	eviction := <-evictions
	options := eviction.DeleteOptions
	if eviction.Name != pod.name || options == nil || options.Preconditions == nil ||
		options.Preconditions.UID == nil || string(*options.Preconditions.UID) != pod.uid {
		t.Fatalf("the eviction was %+v, want pod %s with UID precondition %s", eviction, pod.name, pod.uid)
	}
}
