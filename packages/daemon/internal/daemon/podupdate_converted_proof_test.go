package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/api"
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
	pod := podOfRealLaunchers(t, rig, runs, states, url, make(chan reportRoundEviction, 4), false)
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
	for _, name := range []string{"sender-authority-revoked", "dispatch-launch-retired", "session-binding-delayed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testConvertedReportAuthority(t, name)
		})
	}

	t.Run("unreadable-file", func(t *testing.T) {
		t.Parallel()
		rig := podlessBreakingRound(t)
		states, request := savedConvertedProofRequest(t)
		if err := os.Symlink(filepath.Join(filepath.Dir(request), "absent"), request); err != nil {
			t.Fatal(err)
		}
		runs := newTaskwayRuns()
		runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, rig.log)
		pod := podOfRealLaunchers(t, rig, runs, states, "", nil, false)
		rig.s.runtime = pod
		expectConvertedReportCount(t, pod, 0)
		rig.sweepSettled()
		if calls := rig.issueReplacements(); len(calls) != 1 || calls[0].PodUID != podUpdatePod {
			t.Fatalf("unreadable request produced replacement calls %+v, want one for UID %s", calls, podUpdatePod)
		}
	})
	for _, obsoleteFirst := range []bool{false, true} {
		name := "holding-file-first"
		if obsoleteFirst {
			name = "obsolete-file-first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testMixedConvertedReports(t, obsoleteFirst)
		})
	}
}

func convertedLaunchReport(t *testing.T, launch store.SavedTaskLaunch, key string, number uint64, savedAt time.Time) []byte {
	t.Helper()
	return savedReportFile(t, launch.Launch, func(saved *launcherwire.SavedReport) {
		saved.Issue, saved.Path, saved.Key, saved.Number = launch.Issue, podUpdateReportPath, key, number
		saved.Attempt, saved.BindingID, saved.Session, saved.SavedAt = launch.Attempt, launch.BindingID, launch.Session, savedAt
		saved.Body = fmt.Sprintf(`{"summary":"Done.","body":"{}","launch":%d,"binding_id":%q}`, launch.Launch, launch.BindingID)
	})
}

func endConvertedReportLaunch(t *testing.T, rig *podUpdateRig, launch store.SavedTaskLaunch) {
	t.Helper()
	result, err := rig.st.Pool().Exec(rig.ctx, `update task_agent_launches set ended_at = $6
		where issue = $1 and attempt = $2::uuid and launch = $3 and binding_id = $4::uuid and claim_token = $5 and ended_at is null`,
		launch.Issue, launch.Attempt, launch.Launch, launch.BindingID, string(launch.Claim), rig.clock.Now())
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("record the end of the original launch %+v: %v, %v", launch.TaskLaunch, result, err)
	}
}

func supersedeConvertedReportLaunch(t *testing.T, rig *podUpdateRig, old store.SavedTaskLaunch) store.SavedTaskLaunch {
	t.Helper()
	next := old.TaskLaunch
	next.Launch++
	current, err := rig.st.ReserveTaskLaunch(rig.ctx, next, old.TeamRun, old.Claim)
	if err != nil {
		t.Fatalf("reserve the still-authorized launch: %v", err)
	}
	worker := rig.claimOf(convertedProofRole)
	current.Session = worker.Session
	if err := rig.st.BindTaskProcess(rig.ctx, current, worker.Generation); err != nil {
		t.Fatalf("bind the still-authorized launch's process: %v", err)
	}
	if err := rig.st.RecordTaskSession(rig.ctx, current, current.Session); err != nil {
		t.Fatalf("record the still-authorized launch's session: %v", err)
	}
	return current
}

func testConvertedReportAuthority(t *testing.T, treatment string) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(convertedProofRole))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	launch := recordsLaunchersTask(t, rig.st, rig.claimOf(convertedProofRole), podUpdateIssue)
	states, request := savedConvertedProofRequest(t)
	original := convertedLaunchReport(t, launch, savedReportKey, 1, time.Now().UTC())
	writeRoleFile(t, request, string(original))
	arrived, answer, bindingPending, refused, deliver := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	markArrived := sync.OnceFunc(func() { close(arrived) })
	markRefused := sync.OnceFunc(func() { close(refused) })
	allowAnswer := sync.OnceFunc(func() { close(answer) })
	const (
		activeLaunch = iota
		unreadWorkflow
		otherBindingRetired
		reportingBindingRetired
	)
	const workflowToken = "daemon-workflow-test"
	var snapshotPhase atomic.Int32
	var snapshotReads [reportingBindingRetired + 1]atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+launch.Issue+"/workflow" {
			if r.Header.Get("Authorization") != "Bearer "+workflowToken {
				t.Error("the workflow read did not use the daemon token")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			stage := snapshotPhase.Load()
			snapshotReads[stage].Add(1)
			if stage == unreadWorkflow {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			entry := dispatch.WorkflowLaunch{
				Number: launch.Launch, BindingID: launch.BindingID, Agent: "plan-role-build", Retired: stage != activeLaunch,
			}
			if stage == otherBindingRetired {
				entry.BindingID = "f3b48288-bc9b-4e00-a45a-dfd15a372ef3"
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
				Issue: launch.Issue, Project: "LEGION",
				Attempts: []dispatch.WorkflowAttempt{{ID: launch.Attempt, Launches: []dispatch.WorkflowLaunch{entry}}},
			}); err != nil {
				t.Errorf("write the workflow snapshot: %v", err)
			}
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/claims/activity" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body report.Submission
		if r.Method != http.MethodPut || r.URL.Path != podUpdateReportPath || r.Header.Get("Authorization") != "Bearer report-test" ||
			r.Header.Get("Idempotency-Key") != savedReportKey || json.NewDecoder(r.Body).Decode(&body) != nil ||
			body.Launch != launch.Launch || body.BindingID != launch.BindingID {
			t.Errorf("unexpected report request %s %s for launch %+v", r.Method, r.URL.Path, body)
			http.NotFound(w, r)
			return
		}
		markArrived()
		select {
		case <-r.Context().Done():
			return
		case <-answer:
		}
		w.Header().Set("Content-Type", "application/json")
		select {
		case <-deliver:
			w.Header().Set("Idempotency-Key", savedReportKey)
			_, _ = fmt.Fprint(w, `{"id":"receipt","status":"accepted"}`)
		default:
			select {
			case <-bindingPending:
				w.WriteHeader(http.StatusForbidden)
				_, _ = fmt.Fprint(w, `{"code":"RUN_REPORT_FORBIDDEN","error":"The sender has no session binding for this launch."}`)
				markRefused()
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprint(w, `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"Dispatch cannot confirm the identity of the pull request yet."}`)
			}
		}
	}))
	t.Cleanup(func() {
		allowAnswer()
		server.Close()
	})
	rig.s.plan.reportWorkflows = dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport(workflowToken, nil))
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, rig.log)
	runs.refusals.tellLate = lateNoticeKeeper(rig.st)
	pod := podOfRealLaunchers(t, rig, runs, states, server.URL, make(chan reportRoundEviction, 4), false)
	rig.s.runtime = pod
	loc := *podUpdateLocator(launch.Claim, launch.Issue, pod.uid)
	loc.Sandbox.Name = pod.name
	testwait.ReceiveWithin(t, reportStateBound, "the report request", "no request reached Dispatch", arrived)
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the launcher tells of an unanswered report", func() bool {
		n, known := pod.pods.UnansweredReports(loc)
		return known && n == 1
	})
	newPodUpdateRoute(t, rig.s, rig.sup, rig.log).answered(podUpdateIssue, requestedRound)
	rig.sweepSettled()
	expectConvertedPodRetained(t, pod, "while Dispatch still owes an answer")
	allowAnswer()
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the still-authorized 503 has reached the launcher", func() bool {
		return strings.Contains(pod.logs.String(), "503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	})
	rig.sweepSettled()
	expectConvertedPodRetained(t, pod, "after the temporary 503")
	close(bindingPending)
	testwait.ReceiveWithin(t, reportStateBound, "the coded 403", "no 403 request reached Dispatch", refused)
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the launcher receives RUN_REPORT_FORBIDDEN", func() bool {
		return strings.Contains(pod.logs.String(), "403 RUN_REPORT_FORBIDDEN")
	})
	rig.sweepSettled()
	expectConvertedPodRetained(t, pod, "after a coded 403 with no durable end")
	t.Logf("issue %s, attempt %s, launch %d, binding %s, original pod UID %s: both 503 and 403 RUN_REPORT_FORBIDDEN held the pod before any durable end",
		launch.Issue, launch.Attempt, launch.Launch, launch.BindingID, pod.uid)
	if treatment != "session-binding-delayed" {
		endConvertedReportLaunch(t, rig, launch)
		rig.sweepSettled()
		expectConvertedPodRetained(t, pod, "after recording only the local launch end")
		releasedBy := "the same claim recording a successor launch"
		if treatment == "dispatch-launch-retired" {
			assertHeldAfterRead := func(stage int32, why string) {
				t.Helper()
				before := snapshotReads[stage].Load()
				snapshotPhase.Store(stage)
				testwait.WithinPolling(t, reportStateBound, testwait.Poll, "a workflow read "+why, func() bool {
					rig.sweepSettled()
					return snapshotReads[stage].Load() > before
				})
				expectConvertedPodRetained(t, pod, why)
				t.Logf("original pod %s stayed %s", pod.uid, why)
			}
			assertHeldAfterRead(activeLaunch, "while Dispatch still showed the reporting binding as active")
			assertHeldAfterRead(unreadWorkflow, "when the Dispatch workflow could not be read")
			assertHeldAfterRead(otherBindingRetired, "when Dispatch showed retirement for a different binding")
			expectConvertedReportCount(t, pod, 1)
			snapshotPhase.Store(reportingBindingRetired)
			releasedBy = "Dispatch retiring the exact reporting binding with its native plan role key"
		} else {
			current := supersedeConvertedReportLaunch(t, rig, launch)
			t.Logf("durable launch %d, binding %s, superseded launch %d in issue %s, attempt %s",
				current.Launch, current.BindingID, launch.Launch, launch.Issue, launch.Attempt)
		}
		testwait.Holds(reportStateBound, testwait.Poll, func() bool {
			rig.sweepSettled()
			return len(pod.evictions) > 0
		})
		expectConvertedPodEvicted(t, rig, pod, "after "+releasedBy)
		if treatment == "dispatch-launch-retired" && snapshotReads[reportingBindingRetired].Load() == 0 {
			t.Fatal("the daemon evicted the original pod without reading the retired reporting binding")
		}
		preserved, err := os.ReadFile(request)
		if err != nil || !bytes.Equal(preserved, original) {
			t.Fatalf("the saved report changed or disappeared from the pod's backing state: %v", err)
		}
		return
	}

	noticeCount := func() int {
		var count int
		if err := rig.st.Pool().QueryRow(rig.ctx, `select count(*) from processed_events
			where source = 'dispatch-report-refused' and event_id = $1`, "unanswered/"+savedReportKey).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if n := noticeCount(); n != 0 {
		t.Fatalf("got %d notices before the report was late, want zero", n)
	}
	aged := convertedLaunchReport(t, launch, savedReportKey, 1, time.Now().UTC().Add(-31*time.Minute))
	writeRoleFile(t, request+".tmp", string(aged))
	if err := os.Rename(request+".tmp", request); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the actual late-report notice is recorded", func() bool {
		return noticeCount() == 1
	})
	notices := noticesOfKind(t, rig.st.Pool(), podUpdateIssue, "message-refused")
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, "403 RUN_REPORT_FORBIDDEN") {
		t.Fatalf("want exactly one architect notice with the last error, got %+v", notices)
	}
	t.Logf("one architect notice for %s recorded the coded 403 while pod %s was still held", savedReportKey, pod.uid)
	rig.sweepSettled()
	expectConvertedPodRetained(t, pod, "after the thirty-minute notice for the still-sendable report")
	close(deliver)
	expectConvertedReportCount(t, pod, 0)
	expectConvertedPodEvicted(t, rig, pod, "after the binding landed and Dispatch accepted the report")
}

func testMixedConvertedReports(t *testing.T, obsoleteFirst bool) {
	t.Helper()
	const obsoleteKey = "998dfb0c-5706-49b6-97f8-eac095715847"
	rig := newPodUpdateRig(t, readyWorker(convertedProofRole))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	old := recordsLaunchersTask(t, rig.st, rig.claimOf(convertedProofRole), podUpdateIssue)
	endConvertedReportLaunch(t, rig, old)
	current := supersedeConvertedReportLaunch(t, rig, old)
	launches := map[string]store.SavedTaskLaunch{obsoleteKey: old, savedReportKey: current}
	order := []string{savedReportKey, obsoleteKey}
	if obsoleteFirst {
		order[0], order[1] = order[1], order[0]
	}
	states, request := savedConvertedProofRequest(t)
	for i, key := range order {
		launch := launches[key]
		file := filepath.Join(filepath.Dir(request), key+launcherwire.SavedRequestSuffix)
		writeRoleFile(t, file, string(convertedLaunchReport(t, launch, key, uint64(i+1), time.Now().UTC())))
	}
	arrived := make(chan string, len(order))
	accept := make(chan struct{})
	reportOnce := map[string]func(){}
	for _, key := range order {
		reportOnce[key] = sync.OnceFunc(func() { arrived <- key })
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/claims/activity" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		launch := launches[key]
		var body report.Submission
		if r.Method != http.MethodPut || r.URL.Path != podUpdateReportPath || r.Header.Get("Authorization") != "Bearer report-test" ||
			reportOnce[key] == nil || json.NewDecoder(r.Body).Decode(&body) != nil || body.Launch != launch.Launch || body.BindingID != launch.BindingID {
			t.Errorf("unexpected request %s %s with key %s and launch %+v", r.Method, r.URL.Path, key, body)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch key {
		case obsoleteKey:
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"code":"RUN_REPORT_FORBIDDEN","error":"The sender no longer has authority for the launch."}`)
		case savedReportKey:
			select {
			case <-accept:
				w.Header().Set("Idempotency-Key", key)
				_, _ = fmt.Fprint(w, `{"id":"receipt","status":"accepted"}`)
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprint(w, `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"Dispatch cannot confirm the identity of the pull request yet."}`)
			}
		}
		reportOnce[key]()
	}))
	t.Cleanup(server.Close)
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, rig.log)
	pod := podOfRealLaunchers(t, rig, runs, states, server.URL, make(chan reportRoundEviction, 4), false)
	rig.s.runtime = pod
	for _, want := range order {
		if got := testwait.ReceiveWithin(t, reportStateBound, "a mixed report", "Dispatch has not received each file", arrived); got != want {
			t.Fatalf("the launcher submitted %s, want %s in saved order %v", got, want, order)
		}
	}
	newPodUpdateRoute(t, rig.s, rig.sup, rig.log).answered(podUpdateIssue, requestedRound)
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, "both nonfinal Dispatch answers reach the launcher", func() bool {
		log := pod.logs.String()
		return strings.Contains(log, "403 RUN_REPORT_FORBIDDEN") && strings.Contains(log, "503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	})
	rig.sweepSettled()
	expectConvertedPodRetained(t, pod, "with one retryable report beside the unauthorized report")
	t.Logf("issue %s, attempt %s, original pod UID %s: launch 2 still holds after HTTP 503, launch 1 cannot send after HTTP 403, send order %v",
		podUpdateIssue, custodyTestAttempt, pod.uid, order)
	close(accept)
	receiptPath := filepath.Join(filepath.Dir(request), savedReportKey+launcherwire.SavedAnswerSuffix)
	testwait.WithinPolling(t, reportStateBound, testwait.Poll, "the authorized report has an accepted answer on disk", func() bool {
		data, err := os.ReadFile(receiptPath)
		var answer launcherwire.SavedAnswer
		return err == nil && json.Unmarshal(data, &answer) == nil && answer.Status == http.StatusOK
	})
	testwait.Holds(reportStateBound, testwait.Poll, func() bool {
		rig.sweepSettled()
		return len(pod.evictions) > 0
	})
	expectConvertedPodEvicted(t, rig, pod, "after the still-authorized report was accepted")
}
