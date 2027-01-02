package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	roomPressureIssue = "LEGION-421"
	roomWorkerRole    = claim.RoleImplementer
	roomStarterRole   = claim.RoleTester
	roomSecondRole    = claim.RoleReviewer
	roomThirdRole     = claim.RolePlanner
	roomBootTimeout   = 10 * time.Minute
	roomHeldTaskID    = "outbox:room-held-task"
)

// schedulerNoRoom is a scheduler refusal of the shape a full cluster gives.
const schedulerNoRoom = "192 Insufficient cpu, 192 Insufficient memory, 2 node(s) were unschedulable, " +
	"227 node(s) had untolerated taint(s), 44 node(s) didn't match Pod's node affinity/selector"

type schedulerWait struct {
	message string
	age     time.Duration
	project string
	claim   bool
}

func roomScenarioRuntime(t *testing.T, api *issueSandboxAPI, st sandbox.Store) *sandbox.Runtime {
	t.Helper()
	url := api.serve(t)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	opts := issueSandboxOptions(t, st, quietLogger())
	opts.BootTimeout = roomBootTimeout
	rt, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// setSchedulerWait writes the pod of a Sandbox as the scheduler left it and waits for the runtime's count
// of pods that wait for room to settle. A nil wait puts the pod on a node.
func setSchedulerWait(t *testing.T, cluster *issueSandboxAPI, pods *sandbox.Runtime, name string, wait *schedulerWait, want int) {
	t.Helper()
	cluster.mu.Lock()
	pod := kubeClone(cluster.objects["pods"][name])
	spec := pod["spec"].(map[string]any)
	labels, _ := pod["metadata"].(map[string]any)["labels"].(map[string]any)
	if wait == nil {
		spec["nodeName"] = "fixture-node"
		delete(spec, "volumes")
		labels["legion.dev/project"] = podUpdateProject
		pod["status"] = sandboxPodStatus(spec)
	} else {
		delete(spec, "nodeName")
		if wait.claim {
			spec["volumes"] = []any{map[string]any{"name": "issue",
				"persistentVolumeClaim": map[string]any{"claimName": name + "-issue"}}}
		} else {
			delete(spec, "volumes")
		}
		project := wait.project
		if project == "" {
			project = podUpdateProject
		}
		labels["legion.dev/project"] = project
		pod["status"] = map[string]any{"phase": "Pending", "conditions": []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			LastTransitionTime: metav1.NewTime(time.Now().Add(-wait.age)),
			Message:            wait.message,
		}}}
	}
	cluster.putLocked("pods", name, pod)
	cluster.mu.Unlock()
	testwait.Eventually(t, fmt.Sprintf("the runtime to count %d issue pods that wait for room", want), func() bool {
		got, err := pods.WaitingForClusterRoom()
		return err == nil && got == want
	})
}

func roomLogOf(t *testing.T, logs, issue, pod, action string) map[string]any {
	t.Helper()
	for _, entry := range loggedLines(t, logs, `"msg":`) {
		text := strings.ToLower(fmt.Sprint(entry))
		if entry["issue"] == issue && entry["pod"] == pod && capacityReason(text) && strings.Contains(text, action) {
			return entry
		}
	}
	t.Errorf("no log of %s and its pod %s naming the cluster's room and %q:\n%s", issue, pod, action, logs)
	return nil
}

func roomLogsOf(t *testing.T, logs, issue, pod, action string) int {
	t.Helper()
	found := 0
	for _, entry := range loggedLines(t, logs, `"msg":`) {
		text := strings.ToLower(fmt.Sprint(entry))
		if entry["issue"] == issue && entry["pod"] == pod && capacityReason(text) && strings.Contains(text, action) {
			found++
		}
	}
	return found
}

// TestAFullClusterHoldsEachIssuesPodUpdateUntilItsOwnBoundAndChargesNoAgent carries one project through a
// cluster with no room: the placements it refuses cost no agent its retries and reach the controller once,
// the update rounds of two issues wait for room and then for their own three running hours, and the round
// that ends under the hold leaves its pod, its task and its workers where they were.
func TestAFullClusterHoldsEachIssuesPodUpdateUntilItsOwnBoundAndChargesNoAgent(t *testing.T) {
	t.Parallel()
	cluster := newIssueSandboxAPI()
	nameA, podA := seedCapacitySandbox(t, cluster, fleetIssueA)
	nameB, podB := seedCapacitySandbox(t, cluster, fleetIssueB)
	pressureName, _ := seedCapacitySandbox(t, cluster, roomPressureIssue)
	cluster.run(t)

	issueA, issueB := limitIssue(1, fleetIssueA), limitIssue(2, fleetIssueB)
	issueA.pod, issueB.pod = podA, podB
	issueA.roles, issueB.roles = []claim.Role{roomWorkerRole}, []claim.Role{roomWorkerRole}
	pressure := limitIssue(3, roomPressureIssue)
	pressure.roles = []claim.Role{roomStarterRole, roomSecondRole, roomThirdRole}
	pressure.queued = pressure.roles
	var pause orderPause
	rig := newFleetRig(t, issueA, issueB, pressure)
	rig.sup.deps.Paused = pause.Paused
	pods := roomScenarioRuntime(t, cluster, rig.sup.store)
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
	stored := func(issue string, role claim.Role) supervise.Claim {
		t.Helper()
		c, found, err := rig.sup.store.ReadClaim(rig.ctx, rig.token(issue, role))
		if err != nil || !found {
			t.Fatalf("read the stored claim of %s's %s: found %t, %v", issue, role, found, err)
		}
		return c
	}
	roomOf := func(issue, pod string) (room storeRoom) {
		t.Helper()
		read, err := rig.sup.store.ReadPodUpdateRoom(rig.ctx, podUpdateProject, issue, pod, rig.clock.Now())
		if err != nil {
			t.Fatalf("read the cluster room hold of %s: %v", issue, err)
		}
		return storeRoom{since: read.Since, activeFor: read.ActiveFor, withdrawals: read.Withdrawals}
	}
	wantHeld := func(t *testing.T, issue, name, pod string) {
		t.Helper()
		c := rig.claimOf(issue, roomWorkerRole)
		if c.UpdateRound != "" || podOf(c.Locator) != pod || len(rig.replacementsOf(pod)) != 0 {
			t.Fatalf("%s left its hold at %v: round %q, pod %s, replacements %d",
				issue, rig.clock.Now(), c.UpdateRound, podOf(c.Locator), len(rig.replacementsOf(pod)))
		}
		if got := cluster.podUIDOf(name); got != pod || cluster.mode(name) != "Running" {
			t.Fatalf("%s has pod %q in Sandbox mode %q while held, want its original working pod %q",
				issue, got, cluster.mode(name), pod)
		}
	}
	// The helpers below return what went wrong instead of stopping the story, so that a wrong decision fails the
	// named checkpoint that reads it, and not the story before that checkpoint runs.
	refuseRequest := func(issue string) error {
		t.Helper()
		answer, err := rig.s.requestPodUpdate(rig.ctx, issue)
		if err == nil || answer.Opened || answer.Round != "" {
			return fmt.Errorf("the controller's request for %s opened %+v (error %v); want a refusal with no round", issue, answer, err)
		}
		return err
	}
	openByRequest := func(at time.Time, issue string) (supervise.Claim, error) {
		t.Helper()
		rig.clock.advance(at.Sub(rig.clock.Now()))
		answer, err := rig.s.requestPodUpdate(rig.ctx, issue)
		if err != nil || !answer.Opened {
			return supervise.Claim{}, fmt.Errorf("the controller's request for %s at %v answered %+v, %v; want a fresh round", issue, at, answer, err)
		}
		c := stored(issue, roomWorkerRole)
		if c.UpdateRound == "" || c.UpdateWireRound() != answer.Round || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(at) {
			return c, fmt.Errorf("%s records round %q on the packet %q opened at %v, want the requested packet %q at %v",
				issue, c.UpdateRound, c.UpdateWireRound(), c.UpdateOpenedAt, answer.Round, at)
		}
		return c, nil
	}
	reportIdle := func(issue string) {
		t.Helper()
		c := rig.claimOf(issue, roomWorkerRole)
		if known, err := rig.sup.store.PutClaimActivity(rig.ctx, c.Token, c.Generation, claim.SessionActivity{At: rig.clock.Now().UTC()}); err != nil || !known {
			t.Fatalf("report that nothing holds the pod of %s: known %t, %v", issue, known, err)
		}
	}
	replacedPod := func(issue, name, pod string) (string, error) {
		t.Helper()
		if c := rig.claimOf(issue, roomWorkerRole); c.UpdateRound != "" {
			return "", fmt.Errorf("%s still records the round %q after its replacement", issue, c.UpdateRound)
		}
		if calls := rig.replacementsOf(pod); len(calls) != 1 {
			return "", fmt.Errorf("the original pod %s of %s has %d replacements, want one", pod, issue, len(calls))
		}
		fresh := cluster.podUIDOf(name)
		if fresh == "" || fresh == pod || cluster.mode(name) != "Running" {
			return fresh, fmt.Errorf("%s has pod %q in Sandbox mode %q after the replacement of %s, want a new running pod",
				issue, fresh, cluster.mode(name), pod)
		}
		if count, err := pods.WaitingForClusterRoom(); err != nil || count != 1 {
			return fresh, fmt.Errorf("the cluster during the replacement of %s: %d pods wait for room, %v; want the pressure pod still waiting", issue, count, err)
		}
		return fresh, nil
	}

	// The cluster is full: a third issue's pod cannot be placed at all.
	setSchedulerWait(t, cluster, pods, pressureName, &schedulerWait{message: schedulerNoRoom, age: 30 * time.Minute}, 1)

	// The same full cluster refuses to start that issue's workers.
	starter := rig.machineOf(roomPressureIssue, roomStarterRole)
	second := rig.machineOf(roomPressureIssue, roomSecondRole)
	start := func(m *supervise.Machine, refusal error) error {
		t.Helper()
		rig.rt.OnSpawn = func(context.Context) error { return refusal }
		rig.rt.OnResume = rig.rt.OnSpawn
		err := m.StartTaskProcess(rig.ctx, "", false, supervise.EndsWithIssue, nil)
		if (err == nil) != (refusal == nil) {
			t.Fatalf("the start of %s returned %v with the runtime refusal %v", m.Claim().Token, err, refusal)
		}
		return err
	}
	heldNotices := func() int {
		t.Helper()
		var n int
		err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where kind = $1 and payload->>'kind' = $2`,
			record.OutboxKindControllerNotice, record.InfrastructureFailuresNotice).Scan(&n)
		if err != nil {
			t.Fatalf("count the controller notices of the project's failure run: %v", err)
		}
		return n
	}
	failureRun := func() int {
		t.Helper()
		var n int
		err := rig.pool.QueryRow(rig.ctx, `select coalesce((state->>'failures')::integer, 0) from core_obligation_tables
			where core = 'worker-infrastructure' and project = $1`, "LEGION").Scan(&n)
		if err != nil {
			t.Fatalf("read the project's run of runtime failures: %v", err)
		}
		return n
	}
	placement := &fault.Error{Boundary: fault.KubernetesBoundary, Op: fault.LaunchWorker, Class: fault.Transient,
		Code: "Unschedulable", Err: errors.New("no node can take the pod while the cluster is full")}
	registration := &fault.Error{Boundary: fault.WorkerRuntimeBoundary, Op: fault.RegisterWorker, Class: fault.Transient,
		Code: "RegistrationTimeout", Err: errors.New("the role launcher did not register before its deadline")}
	refusedStop := &fault.Error{Boundary: fault.WorkerRuntimeBoundary, Op: fault.StopWorker, Class: fault.Transient,
		Code: "StopTimeout", Err: errors.New("the process did not end before its deadline")}
	unavailable := apierrors.NewServiceUnavailable("the API server is not ready")
	forbidden := &fault.Error{Boundary: fault.KubernetesBoundary, Op: fault.LaunchWorker, Class: fault.Permanent,
		Code: "Forbidden", Err: errors.New("the namespace refuses this pod for good")}

	failureLogStart := len(rig.logs.String())
	start(starter, placement)
	refusedPlacement := stored(roomPressureIssue, roomStarterRole)
	start(starter, placement)
	retried := stored(roomPressureIssue, roomStarterRole)
	start(starter, registration)
	refusedRegistration := stored(roomPressureIssue, roomStarterRole)
	start(starter, refusedStop)
	refusedTheStop := stored(roomPressureIssue, roomStarterRole)
	failureLogs := rig.logs.String()[failureLogStart:]

	t.Run("a_refused_placement_charges_the_agent_nothing", func(t *testing.T) {
		if refusedPlacement.State != supervise.StateQueued || refusedPlacement.Budgets != (supervise.Budgets{}) {
			t.Errorf("the refused placement left the claim %s with the budgets %+v, want a queued claim that spent nothing",
				refusedPlacement.State, refusedPlacement.Budgets)
		}
		f := refusedPlacement.InfrastructureFailure
		if f == nil || f.Stage != fault.LaunchWorker || f.Boundary != fault.KubernetesBoundary ||
			f.Class != fault.Transient.String() || f.Code != "Unschedulable" || f.Cause != supervise.CauseLaunchRefused {
			t.Fatalf("the stored runtime failure is %+v, want the placement's own stage, boundary, class, code and cause", f)
		}
		line := roomFailureLog(t, failureLogs, "Unschedulable")
		if line["stage"] != string(fault.LaunchWorker) || line["boundary"] != string(fault.KubernetesBoundary) ||
			line["class"] != fault.Transient.String() || line["cause"] != string(supervise.CauseLaunchRefused) {
			t.Errorf("the logged placement failure is %+v, want its stage, boundary, class and cause", line)
		}
	})

	t.Run("only_a_temporary_failure_is_retried", func(t *testing.T) {
		if retried.InfrastructureFailure == nil || retried.InfrastructureFailure.Retry != 1 {
			t.Errorf("the second refusal of the same placement records %+v, want a second try of the same code", retried.InfrastructureFailure)
		}
		f := refusedRegistration.InfrastructureFailure
		if f == nil || f.Stage != fault.RegisterWorker || f.Boundary != fault.WorkerRuntimeBoundary ||
			f.Code != "RegistrationTimeout" || f.Cause != supervise.CauseNeverRegistered || f.Retry != 0 {
			t.Errorf("the registration failure records %+v, want its own stage, boundary, code and cause and a first try", f)
		}
		stop := refusedTheStop.InfrastructureFailure
		if stop == nil || stop.Stage != fault.StopWorker || stop.Cause != supervise.CauseStopRefused || stop.Code != "StopTimeout" {
			t.Errorf("the refused stop records %+v, want the stop's own stage, code and cause", stop)
		}
		if refusedRegistration.Budgets != (supervise.Budgets{}) || refusedTheStop.Budgets != (supervise.Budgets{}) {
			t.Errorf("the registration and stop failures spent %+v and %+v of the agent's budgets, want nothing",
				refusedRegistration.Budgets, refusedTheStop.Budgets)
		}
		if line := roomFailureLog(t, failureLogs, "RegistrationTimeout"); line["boundary"] != string(fault.WorkerRuntimeBoundary) ||
			line["cause"] != string(supervise.CauseNeverRegistered) {
			t.Errorf("the logged registration failure is %+v, want the worker runtime boundary and its cause", line)
		}
	})

	beforeSixth := heldNotices()
	start(starter, unavailable)
	start(starter, unavailable)
	atSixth := heldNotices()

	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	const controllerSession = "ses_room_controller"
	registerProjectControllerAs(t, rig.pool.Config().ConnString(), podUpdateProject, controllerSession)
	listener.answer(controllerSession, notify.StateLive)
	runner := &outbox{pool: rig.pool, project: podUpdateProject, dispatchProject: "LEGION", records: rig.records, log: quietLogger(),
		notices: notify.New(server.URL, ""), now: func() time.Time { return rig.clock.Now().Add(time.Hour) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: rig.clock.Now}
	if err := runner.RunOnce(rig.ctx); err != nil {
		t.Fatalf("deliver the project's held notices: %v", err)
	}
	toldAtSixth := listener.publishes()

	t.Run("the_sixth_refusal_in_a_row_reaches_the_controller_once", func(t *testing.T) {
		if beforeSixth != 0 || atSixth != 1 {
			t.Fatalf("the project held %d notices before the sixth refusal and %d at it, want none and then one", beforeSixth, atSixth)
		}
		if len(toldAtSixth) != 1 || toldAtSixth[0].Topic != controllerRoleTopic || toldAtSixth[0].Payload == nil {
			t.Fatalf("the controller received %+v, want one notice of the run of failures", toldAtSixth)
		}
		var published struct{ Reason string }
		if err := json.Unmarshal([]byte(*toldAtSixth[0].Payload), &published); err != nil {
			t.Fatalf("decode the controller's notice: %v", err)
		}
		for _, want := range []string{string(fault.KubernetesBoundary), fault.Transient.String(), "ServiceUnavailable", string(supervise.CauseLaunchRefused)} {
			if !strings.Contains(published.Reason, want) {
				t.Errorf("the controller's notice says %q, want it to name %q", published.Reason, want)
			}
		}
	})

	// The agent's own failure is not the infrastructure's, and it costs the agent a try.
	third := rig.machineOf(roomPressureIssue, roomThirdRole)
	rig.rt.OnSpawn = func(context.Context) error { return errors.New("the workspace script of the role exited 2") }
	rig.rt.OnResume = rig.rt.OnSpawn
	if err := third.StartTaskProcess(rig.ctx, "", false, supervise.EndsWithIssue, nil); err == nil {
		t.Fatal("the agent's own failed start returned no error")
	}
	agentCharged := stored(roomPressureIssue, roomThirdRole)
	runAfterAgentFailure := failureRun()
	heldAfterAgent := heldNotices()

	t.Run("a_failure_of_the_agents_own_is_charged", func(t *testing.T) {
		if agentCharged.Budgets.LaunchFailures != 1 {
			t.Errorf("the agent's own failed start left the budgets %+v, want one launch failure charged", agentCharged.Budgets)
		}
		if agentCharged.InfrastructureFailure != nil {
			t.Errorf("the agent's own failed start was recorded as the runtime's: %+v", agentCharged.InfrastructureFailure)
		}
		if runAfterAgentFailure != 6 {
			t.Errorf("the project's run of runtime failures stands at %d after the agent's own failure, want the six of the runtime alone", runAfterAgentFailure)
		}
		if n := heldAfterAgent; n != 0 {
			t.Errorf("the project holds %d further notices after the agent's own failure, want none", n)
		}
	})

	// One worker starts and registers, which ends the project's run of failures.
	rig.rt.OnSpawn, rig.rt.OnResume = nil, nil
	if err := starter.StartTaskProcess(rig.ctx, "", false, supervise.EndsWithIssue, nil); err != nil {
		t.Fatalf("start the worker once the runtime answers: %v", err)
	}
	started := starter.Claim()
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: started.Token, Generation: started.Generation},
		supervise.RequestRegister{Claim: started.Token, Generation: started.Generation, Session: "ses_room_worker",
			SessionFile: "/sessions/room-worker.jsonl", CapabilityHash: []byte("capability")},
		supervise.RequestReady{Claim: started.Token, Generation: started.Generation, Session: "ses_room_worker"},
	} {
		if err := starter.Handle(rig.ctx, ev); err != nil {
			t.Fatalf("bring the started worker to ready: %T: %v", ev, err)
		}
	}
	runAfterReady := failureRun()
	start(second, placement)
	start(second, placement)
	runAfterTwoMore := failureRun()
	if err := runner.RunOnce(rig.ctx); err != nil {
		t.Fatalf("deliver any notice written after the successful start: %v", err)
	}
	afterReset := listener.publishes()
	heldAfterReset := heldNotices()

	t.Run("a_start_that_works_clears_the_run_of_failures", func(t *testing.T) {
		if runAfterReady != 0 {
			t.Fatalf("the project's run of runtime failures stands at %d after a worker reached ready, want it cleared", runAfterReady)
		}
		if runAfterTwoMore != 2 {
			t.Errorf("two failures after the cleared run count %d, want them counted from the start", runAfterTwoMore)
		}
		if len(afterReset) != 1 {
			t.Fatalf("the controller received %d notices, want only the one of the first run: two failures after a start that worked send none", len(afterReset))
		}
		if n := heldAfterReset; n != 0 {
			t.Errorf("the project holds %d further notices, want none", n)
		}
	})

	// A failure that cannot pass ends the claim instead of trying again.
	start(second, forbidden)
	ended := stored(roomPressureIssue, roomSecondRole)

	t.Run("a_permanent_failure_ends_the_claim_without_a_retry", func(t *testing.T) {
		if ended.State != supervise.StateFailed || ended.PermanentInfrastructureFailure() == nil {
			t.Fatalf("the permanent refusal left the claim %s with the failure %+v, want an ended claim that records it",
				ended.State, ended.InfrastructureFailure)
		}
		if f := ended.InfrastructureFailure; f == nil || f.Retry != 0 || f.Class != fault.Permanent.String() {
			t.Errorf("the permanent refusal records %+v, want its class and no retry", f)
		}
		if ended.Budgets != (supervise.Budgets{}) {
			t.Errorf("the permanent refusal spent %+v of the agent's budgets, want nothing", ended.Budgets)
		}
	})

	// The same full cluster now meets the update round of the first working issue.
	rig.drifts(fleetIssueA, fleetDrift)
	holdLogStart := len(rig.logs.String())
	tick(first)
	heldA, roomB0 := roomOf(fleetIssueA, podA), roomOf(fleetIssueB, podB)
	refusedRound := refuseRequest(fleetIssueA)
	rig.sent(fleetIssueA, roomWorkerRole)
	holdLogs := rig.logs.String()[holdLogStart:]
	openedCharges, inFlight := charged(rig.s)

	t.Run("no_round_opens_while_a_pod_waits_for_room", func(t *testing.T) {
		wantHeld(t, fleetIssueA, nameA, podA)
		wantHeld(t, fleetIssueB, nameB, podB)
		if room := roomB0; !room.since.IsZero() {
			t.Errorf("%s, whose pod needs no update, holds since %v", fleetIssueB, room.since)
		}
		if !capacityReason(refusedRound.Error()) {
			t.Errorf("the controller's request was refused with %v, want the cluster's room as the reason", refusedRound)
		}
		if !openedCharges.IsZero() || len(inFlight) != 0 {
			t.Errorf("the held sweep charged an opening at %v with %v in flight, want neither", openedCharges, inFlight)
		}
		if !heldA.since.Equal(first) || heldA.withdrawals != 0 {
			t.Fatalf("the hold of %s is %+v, want it to start at %v with no withdrawal", fleetIssueA, heldA, first)
		}
		line := roomLogOf(t, holdLogs, fleetIssueA, podA, "no update round")
		if line == nil {
			return
		}
		if line["since"] != first.Format(time.RFC3339) {
			t.Errorf("the hold of %s is logged since %v, want %v", fleetIssueA, line["since"], first)
		}
		if waits, ok := line["waits"].(float64); !ok || waits != 1 {
			t.Errorf("the hold of %s logs %v pods waiting, want the one pod the scheduler refused", fleetIssueA, line["waits"])
		}
		if !strings.Contains(fmt.Sprint(line), fleetDrift) {
			t.Errorf("the hold of %s does not log the drift it would have repaired: %+v", fleetIssueA, line)
		}
		wantCapacityLimit(t, line, first.Add(podUpdateRoomBound))
		if n := roomLogsOf(t, holdLogs, fleetIssueB, podB, "no update round"); n != 0 {
			t.Errorf("the sweep logged %d holds for %s, whose pod needs no update", n, fleetIssueB)
		}
	})

	// Waits that are not the cluster's room leave the update alone.
	otherWaits := []struct {
		name string
		wait schedulerWait
	}{
		{"a refusal younger than the boot timeout", schedulerWait{message: schedulerNoRoom, age: time.Second}},
		{"a pod of another project", schedulerWait{message: schedulerNoRoom, age: 30 * time.Minute, project: "acme"}},
		{"a volume that is not there", schedulerWait{age: 30 * time.Minute, claim: true,
			message: `0/3 nodes are available: persistentvolumeclaim "` + pressureName + `-issue" not found.`}},
		{"a volume that is not bound yet", schedulerWait{age: 30 * time.Minute, claim: true,
			message: "0/3 nodes are available: pod has unbound immediate PersistentVolumeClaims."}},
		{"a volume another pod holds", schedulerWait{age: 30 * time.Minute, claim: true,
			message: "0/3 nodes are available: PersistentVolumeClaim with ReadWriteOncePod access mode already in-use by another pod."}},
	}
	openedUnderOtherWaits := map[string]supervise.Claim{}
	otherWaitLogs := map[string]int{}
	otherWaitRooms := map[string]storeRoom{}
	for i, arm := range otherWaits {
		wait := arm.wait
		setSchedulerWait(t, cluster, pods, pressureName, &wait, 0)
		armLogStart := len(rig.logs.String())
		tick(first.Add(time.Duration(i+1) * time.Minute))
		openedUnderOtherWaits[arm.name] = rig.claimOf(fleetIssueA, roomWorkerRole)
		otherWaitLogs[arm.name] = roomLogsOf(t, rig.logs.String()[armLogStart:], fleetIssueA, podA, "no update round")
		otherWaitRooms[arm.name] = roomOf(fleetIssueA, podA)
	}

	t.Run("a_wait_that_is_not_the_clusters_room_does_not_hold_an_update", func(t *testing.T) {
		for _, arm := range otherWaits {
			c := openedUnderOtherWaits[arm.name]
			if c.UpdateRound != supervise.PodRound(podA) || c.UpdateOpenedAt == nil {
				t.Errorf("with %s the sweep left %s without its update round: %q", arm.name, fleetIssueA, c.UpdateRound)
			}
			if otherWaitLogs[arm.name] != 0 {
				t.Errorf("with %s the sweep held the update of %s for the cluster's room", arm.name, fleetIssueA)
			}
			if room := otherWaitRooms[arm.name]; room.withdrawals != 0 || !room.since.Equal(first) {
				t.Errorf("with %s the hold of %s changed to %+v, want the first hold untouched", arm.name, fleetIssueA, room)
			}
		}
	})

	// The worker answers the open round, and the answered round holds its next task.
	rig.signal(fleetIssueA, roomWorkerRole, "a1b2c3d")
	openA := rig.claimOf(fleetIssueA, roomWorkerRole)
	rig.handle(fleetIssueA, roomWorkerRole, supervise.RequestDeliver{Claim: openA.Token, ID: roomHeldTaskID,
		Task: "take the next step of the work", Generation: openA.Generation})
	rig.sent(fleetIssueA, roomWorkerRole)
	heldTask := rig.claimOf(fleetIssueA, roomWorkerRole)
	heldPrompts := promptsOf(rig.workers[rig.token(fleetIssueA, roomWorkerRole)], roomHeldTaskID)

	// The cluster fills again before the answered round can replace the pod.
	full := schedulerWait{message: schedulerNoRoom, age: 30 * time.Minute}
	setSchedulerWait(t, cluster, pods, pressureName, &full, 1)
	withdrawLogStart := len(rig.logs.String())
	withdrawn := first.Add(10 * time.Minute)
	tick(withdrawn)
	afterWithdrawal := rig.claimOf(fleetIssueA, roomWorkerRole)
	withdrawnRoom := roomOf(fleetIssueA, podA)
	withdrawLogs := rig.logs.String()[withdrawLogStart:]
	var deliveredTask supervise.Claim
	if afterWithdrawal.UpdateRound == "" && withdrawnRoom.withdrawals == 1 {
		deliveredTask = awaitFleetClaim(rig, fleetIssueA, roomWorkerRole, "the held task to reach its worker", func(c supervise.Claim) bool {
			return c.Pending != nil && c.Pending.ID == roomHeldTaskID && !c.Pending.DeliveredAt.IsZero()
		})
	}
	deliveredPrompts := promptsOf(rig.workers[rig.token(fleetIssueA, roomWorkerRole)], roomHeldTaskID)
	withdrawalNotices := roomWithdrawalNotices(t, rig, fleetIssueA)

	t.Run("a_round_that_ends_under_the_hold_leaves_its_pod_and_frees_its_task", func(t *testing.T) {
		if heldTask.Pending == nil || heldTask.Pending.ID != roomHeldTaskID || !heldTask.Pending.DeliveredAt.IsZero() || len(heldPrompts) != 0 {
			t.Fatalf("the open round did not hold the next task: pending %+v, prompts %+v", heldTask.Pending, heldPrompts)
		}
		wantHeld(t, fleetIssueA, nameA, podA)
		if afterWithdrawal.UpdateRound != "" || afterWithdrawal.UpdateSignalledAt != nil || afterWithdrawal.UpdateTaskedAt != nil {
			t.Fatalf("the withdrawn round left %s with round %q, answered %v, asked %v; want the round and its consent gone",
				fleetIssueA, afterWithdrawal.UpdateRound, afterWithdrawal.UpdateSignalledAt, afterWithdrawal.UpdateTaskedAt)
		}
		if withdrawnRoom.withdrawals != 1 || !withdrawnRoom.since.Equal(first) {
			t.Fatalf("the hold after the withdrawal is %+v, want one withdrawal on the hold that started at %v", withdrawnRoom, first)
		}
		if len(deliveredPrompts) != 1 || deliveredTask.Pending == nil || !strings.Contains(deliveredPrompts[0].Message, deliveredTask.Pending.Task) {
			t.Fatalf("the freed task reached its worker as %+v, want exactly one delivery of it", deliveredPrompts)
		}
		if withdrawalNotices != 1 {
			t.Errorf("the worker of %s received %d notices of the withdrawal, want one", fleetIssueA, withdrawalNotices)
		}
		line := roomLogOf(t, withdrawLogs, fleetIssueA, podA, "withdraw")
		if line != nil {
			wantCapacityLimit(t, line, first.Add(podUpdateRoomBound))
		}
		wantHeld(t, fleetIssueB, nameB, podB)
	})

	// Room returns while a subagent of the worker holds the pod. A fresh round opens at once under a packet of its
	// own, and the answer the worker gave the withdrawn round does not count for it.
	rig.holdsWithSubagent(fleetIssueA, roomWorkerRole)
	setSchedulerWait(t, cluster, pods, pressureName, nil, 0)
	roomBack := first.Add(11 * time.Minute)
	tick(roomBack)
	freshRound := rig.claimOf(fleetIssueA, roomWorkerRole)

	// The cluster fills before anyone answers the fresh round, and that round ends under the same hold once
	// nothing holds the pod.
	setSchedulerWait(t, cluster, pods, pressureName, &full, 1)
	reportIdle(fleetIssueA)
	againLogStart := len(rig.logs.String())
	tick(first.Add(13 * time.Minute))
	afterAgain := rig.claimOf(fleetIssueA, roomWorkerRole)
	againRoom := roomOf(fleetIssueA, podA)
	againLogs := rig.logs.String()[againLogStart:]
	againNotices := roomWithdrawalNotices(t, rig, fleetIssueA)

	t.Run("room_that_returns_opens_a_fresh_round_that_a_full_cluster_withdraws_again", func(t *testing.T) {
		fresh := supervise.PodRoundAfter(podA, 1)
		if freshRound.UpdateRound != supervise.PodRound(podA) || freshRound.UpdateWireRound() != fresh ||
			freshRound.UpdateOpenedAt == nil || !freshRound.UpdateOpenedAt.Equal(roomBack) {
			t.Fatalf("when room returned %s holds round %q on the packet %q opened at %v, want the packet %q opened at %v",
				fleetIssueA, freshRound.UpdateRound, freshRound.UpdateWireRound(), freshRound.UpdateOpenedAt, fresh, roomBack)
		}
		if freshRound.UpdateSignalledAt != nil {
			t.Errorf("the fresh round of %s counts the answer of the withdrawn round, given at %v", fleetIssueA, freshRound.UpdateSignalledAt)
		}
		wantHeld(t, fleetIssueA, nameA, podA)
		if afterAgain.UpdateRound != "" || againRoom.withdrawals != 2 || !againRoom.since.Equal(first) {
			t.Fatalf("the full cluster left %s with round %q and the hold %+v, want no round, two withdrawals and the hold since %v",
				fleetIssueA, afterAgain.UpdateRound, againRoom, first)
		}
		if againNotices != 2 {
			t.Errorf("the worker of %s received %d notices of withdrawal in all, want one for each round", fleetIssueA, againNotices)
		}
		if line := roomLogOf(t, againLogs, fleetIssueA, podA, "withdraw"); line != nil && line["round"] != fresh {
			t.Errorf("the second withdrawal of %s is logged for the round %v, want the fresh packet %s", fleetIssueA, line["round"], fresh)
		}
	})

	// A second issue starts its own hold a quarter of an hour after the first.
	secondHeld := first.Add(15 * time.Minute)
	rig.drifts(fleetIssueB, fleetDrift)
	tick(secondHeld)
	reportIdle(fleetIssueB)
	tick(secondHeld.Add(time.Minute))
	holdB := roomOf(fleetIssueB, podB)

	// The daemon restarts while the project is paused, and the pause does not run the holds down.
	began := first.Add(30 * time.Minute)
	tick(began)
	pauseID := openLegionPause(t, rig.pool, began)
	pause.id.Store(pauseID)
	rig.clock.advance(30 * time.Minute)
	rig = rig.restart()
	rig.s.runtime = capacityFleetRuntime{Runtime: rig.rt, pods: pods}
	rig.drifts(fleetIssueA, fleetDrift)
	rig.drifts(fleetIssueB, fleetDrift)
	tick(rig.clock.Now())
	afterRestart := roomOf(fleetIssueA, podA)
	resumed := began.Add(time.Hour)
	endLegionPause(t, rig.pool, pauseID, resumed)
	pause.id.Store(0)

	boundA := first.Add(podUpdateRoomBound + time.Hour)
	boundB := secondHeld.Add(podUpdateRoomBound + time.Hour)
	tick(boundA.Add(-time.Second))
	earlyA := refuseRequest(fleetIssueA)
	earlyB := refuseRequest(fleetIssueB)

	t.Run("a_hold_survives_a_restart_and_does_not_run_down_while_the_project_is_paused", func(t *testing.T) {
		if !afterRestart.since.Equal(first) || afterRestart.withdrawals != 2 {
			t.Fatalf("the hold of %s after the restart is %+v, want the first hold at %v with its two withdrawals", fleetIssueA, afterRestart, first)
		}
		if !holdB.since.Equal(secondHeld) {
			t.Fatalf("the hold of %s started at %v, want its own start at %v", fleetIssueB, holdB.since, secondHeld)
		}
		if !capacityReason(earlyA.Error()) || !capacityReason(earlyB.Error()) {
			t.Errorf("the requests a second before the bounds were refused with %v and %v, want the cluster's room", earlyA, earlyB)
		}
		wantHeld(t, fleetIssueA, nameA, podA)
		wantHeld(t, fleetIssueB, nameB, podB)
	})

	// The first pod reaches three running hours of its own hold and is replaced while the cluster is still full.
	openedA, openErrA := openByRequest(boundA, fleetIssueA)
	heldBAtBoundA := roomOf(fleetIssueB, podB)
	var staleRefusal error
	var afterStale supervise.Claim
	if openErrA == nil {
		staleRefusal = rig.machineOf(fleetIssueA, roomWorkerRole).Handle(rig.ctx, supervise.PodUpdateSignalled{
			Claim: openedA.Token, Generation: openedA.Generation, Session: openedA.Session,
			Round: supervise.PodRoundAfter(podA, 1), Head: "c3d4e5f",
		})
		afterStale = rig.claimOf(fleetIssueA, roomWorkerRole)
	}
	withdrawnOld, errOld := rig.sup.store.PodUpdateWithdrawn(rig.ctx, podUpdateProject, fleetIssueA, supervise.PodRoundAfter(podA, 1))
	if openErrA == nil {
		rig.signal(fleetIssueA, roomWorkerRole, "a1b2c3d")
	}
	tick(boundA)
	freshPodA, replacedErrA := replacedPod(fleetIssueA, nameA, podA)

	t.Run("the_first_pod_is_replaced_at_its_own_bound_while_the_cluster_stays_full", func(t *testing.T) {
		if openErrA != nil {
			t.Fatal(openErrA)
		}
		if openedA.UpdateRound != supervise.PodRound(podA) || openedA.UpdateWireRound() != supervise.PodRoundAfter(podA, 2) {
			t.Fatalf("the round at the bound of %s is %q on the packet %q, want the stored pod round under the packet %q",
				fleetIssueA, openedA.UpdateRound, openedA.UpdateWireRound(), supervise.PodRoundAfter(podA, 2))
		}
		if replacedErrA != nil {
			t.Fatal(replacedErrA)
		}
		if errOld != nil || !withdrawnOld {
			t.Errorf("while the fresh round is open the store says the withdrawn packet of %s is %t (%v), want it refused", fleetIssueA, withdrawnOld, errOld)
		}
		if !errors.Is(staleRefusal, supervise.ErrForeignUpdateRound) || afterStale.UpdateSignalledAt != nil {
			t.Errorf("an answer naming the withdrawn packet returned %v and left the fresh round answered at %v, want a refusal that counts for nothing",
				staleRefusal, afterStale.UpdateSignalledAt)
		}
		if !heldBAtBoundA.since.Equal(secondHeld) || heldBAtBoundA.withdrawals != holdB.withdrawals {
			t.Errorf("the hold of %s at the bound of %s is %+v, want its own hold unchanged", fleetIssueB, fleetIssueA, heldBAtBoundA)
		}
	})

	// The second pod waits for its own bound, and nothing else changes when it is replaced.
	tick(boundB.Add(-time.Second))
	heldLate := rig.claimOf(fleetIssueB, roomWorkerRole)
	heldLatePod, heldLateReplacements := cluster.podUIDOf(nameB), len(rig.replacementsOf(podB))
	lateB := refuseRequest(fleetIssueB)
	openedB, openErrB := openByRequest(boundB, fleetIssueB)
	tick(boundB.Add(podUpdateGrace + time.Second))
	_, replacedErrB := replacedPod(fleetIssueB, nameB, podB)

	t.Run("the_second_pod_keeps_its_own_bound_and_leaves_every_other_hold_alone", func(t *testing.T) {
		if heldLate.UpdateRound != "" || heldLatePod != podB || heldLateReplacements != 0 {
			t.Fatalf("a second before its own bound %s holds round %q in pod %q after %d replacements, want no round in its pod %q",
				fleetIssueB, heldLate.UpdateRound, heldLatePod, heldLateReplacements, podB)
		}
		if !capacityReason(lateB.Error()) {
			t.Errorf("the request for %s a second before its bound was refused with %v, want the cluster's room", fleetIssueB, lateB)
		}
		if openErrB != nil {
			t.Fatal(openErrB)
		}
		if openedB.UpdateSignalledAt != nil {
			t.Errorf("%s answered its round at %v without being asked", fleetIssueB, openedB.UpdateSignalledAt)
		}
		if replacedErrB != nil {
			t.Fatal(replacedErrB)
		}
		if got, calls := cluster.podUIDOf(nameA), rig.replacementsOf(podA); got != freshPodA || len(calls) != 1 {
			t.Fatalf("the bound of %s changed %s again: pod %q with %d replacements, want %q and one",
				fleetIssueB, fleetIssueA, got, len(calls), freshPodA)
		}
	})
}

type storeRoom struct {
	since       time.Time
	activeFor   time.Duration
	withdrawals int
}

func awaitFleetClaim(rig *fleetRig, issue string, role claim.Role, what string, want func(supervise.Claim) bool) supervise.Claim {
	rig.t.Helper()
	testwait.Eventually(rig.t, what, func() bool { return want(rig.claimOf(issue, role)) })
	return rig.claimOf(issue, role)
}

func roomFailureLog(t *testing.T, logs, code string) map[string]any {
	t.Helper()
	for _, entry := range loggedLines(t, logs, `"code":"`+code+`"`) {
		if entry["stage"] != nil && entry["boundary"] != nil && entry["class"] != nil && entry["cause"] != nil {
			return entry
		}
	}
	t.Fatalf("no logged runtime failure names the code %s with its stage, boundary, class and cause:\n%s", code, logs)
	return nil
}

func roomWithdrawalNotices(t *testing.T, rig *fleetRig, issue string) int {
	t.Helper()
	token := string(rig.token(issue, roomWorkerRole))
	notices := 0
	for _, row := range rig.rows(record.OutboxKindRoleMessage) {
		var message record.RoleMessage
		if err := json.Unmarshal(row.Payload, &message); err != nil {
			t.Fatalf("decode the role message %d: %v", row.ID, err)
		}
		text := strings.ToLower(message.Body)
		if message.Role == token && capacityReason(text) && strings.Contains(text, "withdraw") && strings.Contains(text, "pod") {
			notices++
		}
	}
	return notices
}
