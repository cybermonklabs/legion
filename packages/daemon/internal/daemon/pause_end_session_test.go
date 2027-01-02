package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLegacyPauseStopIsCancelledWhileTheReadyRoleStaysActive(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t, claim.RoleArchitect)
	sup, rt := r.supervisor()
	architect := launchedClaim(t, sup, pauseIssue, pauseIssue, claim.RoleArchitect)
	machine, _ := sup.Machine(architect)
	original := machine.Claim()
	if original.Locator == nil {
		t.Fatal("the ready architect has no process")
	}
	held := r.pauseLegion()
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}

	if err := runner.execute(r.ctx, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
		Role: claim.RoleArchitect, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now())); err != nil {
		t.Fatalf("the pause's stop of the ready architect: %v", err)
	}
	if c := machine.Claim(); c.State != original.State || c.Session != original.Session ||
		c.Generation != original.Generation || c.Locator == nil || c.Locator.Incarnation != original.Locator.Incarnation {
		t.Fatalf("the old Pause row changed the original architect: before %+v, after %+v", original, c)
	}
	if observed, err := rt.Probe(r.ctx, *original.Locator); err != nil || observed.Kind != runtime.Alive {
		t.Fatalf("the old Pause row left the original architect %+v, %v, want alive", observed, err)
	}
	if got := r.stops(held.ID, claim.RoleArchitect); len(got) != 1 || got[0].end != store.PauseStopCancelled {
		t.Fatalf("the architect's existing stop = %+v, want one cancelled", got)
	}
}

func TestProjectPauseKeepsTheRunningWorkerAndController(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	sup, rt := r.supervisor()
	workerToken := launchedClaim(t, sup, pauseIssue, pauseIssue, claim.RoleImplementer)
	worker, _ := sup.Machine(workerToken)
	controller := launchedClaimAs(t, sup, "", "", claim.RoleController, "ses-controller", claim.ControllerToken("legion"))
	originals := map[*supervise.Machine]supervise.Claim{
		worker: worker.Claim(), controller: controller.Claim(),
	}
	for _, original := range originals {
		if original.Locator == nil {
			t.Fatalf("the %s must already have a process", original.Role)
		}
		if _, err := r.st.PutClaim(r.ctx, original); err != nil {
			t.Fatalf("store the running %s: %v", original.Role, err)
		}
	}

	held, err := r.pauses.service.Pause(r.ctx, pauseOperator, "hold new work during a provider outage")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := r.pool.Query(r.ctx, `select id, issue, payload from outbox
		where kind = 'supervise' and payload->>'op' = 'pause_stop' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var stops []record.OutboxRow
	for rows.Next() {
		row := record.OutboxRow{Kind: record.OutboxKindSupervise}
		if err := rows.Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		stops = append(stops, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	for _, row := range stops {
		if err := runner.execute(r.ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if id, open := r.pauses.service.Paused(); !open || id != held.ID {
		t.Fatalf("the hold is not in effect: %d, %t", id, open)
	}
	for machine, before := range originals {
		after := machine.Claim()
		if after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
			after.Generation != before.Generation || after.Session != before.Session {
			t.Errorf("project Pause ended the original %s process: before generation %d and session %q, afterward %s at generation %d and session %q",
				before.Role, before.Generation, before.Session, after.State, after.Generation, after.Session)
		}
	}
	if stops := len(rt.CallsOf("Stop")); stops != 0 {
		t.Errorf("project Pause called the runtime to stop %d live processes", stops)
	}
}

type commandPauseRuntime struct {
	*pauseRuntime
	taskway.Launcher
}

func TestProjectPauseHoldsCommandTaskAndKeepsBacklogStoppedOnResume(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unpaused", "operator", "controller"} {
		t.Run(mode, func(t *testing.T) { checkPauseAndBacklog(t, mode) })
	}
}

func checkPauseAndBacklog(t *testing.T, mode string) {
	t.Helper()
	const taskText = "Update the issue's deployment manifest."
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
		cfg.WorkerWakesPerMinute = 0
		cfg.AdmissionCap = 8
	})
	rt := commandPauseRuntime{pauseRuntime: r.rt, Launcher: agentProgramRuntime{Runtime: r.rt}}
	r.o.runtime = fakeRuntime(rt, r.built).runtime
	active, parked, queued := r.issue(1), r.issue(2), r.issue(3)
	work := r.taskWorkForBacklog(parked)
	var tasks *taskIssueQueue
	r.o.taskQueue = func(q *taskIssueQueue) { tasks = q }
	worker := r.running(active, claim.RoleImplementer, supervise.StateIdle)
	backlog := inIssueWorkspace(r.running(parked, claim.RoleImplementer, supervise.StateIdle))
	r.seed(r.root(active, phase.Implementing), worker)
	r.seed(r.taskRoot(parked), backlog)
	r.seed(r.taskRoot(queued))
	waiting := r.token(queued, claim.RoleImplementer)
	parkedAttempt := work.giveTask(parked, claim.RoleImplementer, "")
	r.boot()
	work.awaitGiven(claim.RoleImplementer, parked)
	parkedLaunches, err := r.st.TaskClaimLaunches(r.ctx, backlog.Token)
	if err != nil || len(parkedLaunches) != 1 || parkedLaunches[0].Attempt != parkedAttempt ||
		parkedLaunches[0].ProcessGeneration != backlog.Generation || parkedLaunches[0].Session != backlog.Session {
		t.Fatalf("before Pause, the Backlog control holds %+v (%v), want its one task launch for attempt %s on %s", parkedLaunches, err, parkedAttempt, backlog.Session)
	}
	parkedLaunch := parkedLaunches[0]
	_, secret := r.controllerUpWithSecret()
	controller := r.claim(r.controller())

	reconcile := func(issue string) {
		t.Helper()
		if err := tasks.work.readAffectedTaskIssue(t.Context(), issue); err != nil {
			t.Fatalf("reconcile %s: %v", issue, err)
		}
	}
	assertLive := func(when string) {
		t.Helper()
		for _, before := range []supervise.Claim{worker, controller} {
			r.settled(before.Token)
			after := r.claim(before.Token)
			if before.Locator == nil {
				t.Fatalf("the live %s has no initial process", before.Role)
			}
			observation, err := r.rt.Probe(r.ctx, *before.Locator)
			if after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
				after.Generation != before.Generation || after.Session != before.Session || r.rt.suspendedOf(before.Token) != 0 ||
				err != nil || observation.Kind != runtime.Alive {
				t.Errorf("%s changed the live %s: before %+v, after %+v, original process probe %+v (%v)", when, before.Role, before, after, observation, err)
			}
		}
	}
	launchesFor := func(issue string, token claim.Token) []runtime.SpawnSpec {
		var starts []runtime.SpawnSpec
		for _, method := range []string{"Spawn", "Resume"} {
			for _, call := range r.rt.CallsOf(method) {
				if call.Spec.Issue == issue || call.Spec.Claim == token {
					starts = append(starts, call.Spec)
				}
			}
		}
		return starts
	}
	announceTask := func() string {
		attempt := work.giveTask(queued, claim.RoleImplementer, taskText)
		work.notifyTaskChanged(queued)
		return attempt
	}
	assertOneCommandStart := func(attempt string) {
		t.Helper()
		r.awaitLaunch(waiting, 1)
		reconcile(queued)
		r.settled(waiting)
		starts := launchesFor(queued, waiting)
		if len(starts) != 1 {
			t.Fatalf("the eligible task produced %d process starts, want exactly one", len(starts))
		}
		start := starts[0]
		if start.Claim != waiting || start.AgentProgram != shimwire.AgentProgramOhMyPi {
			t.Fatalf("the eligible task started claim %s with program %q, want %s with %q", start.Claim, start.AgentProgram, waiting, shimwire.AgentProgramOhMyPi)
		}
		rows, err := r.st.TaskClaimLaunches(r.ctx, waiting)
		if err != nil || len(rows) != 1 || rows[0].Task != "build" || rows[0].Attempt != attempt ||
			rows[0].Launch != 1 || rows[0].ProcessGeneration != start.Generation {
			t.Fatalf("launches for the eligible task = %+v, %v, want the first launch of attempt %s bound to process generation %d", rows, err, attempt, start.Generation)
		}
		launch := rows[0]
		bindings := work.bindingsFor(queued)
		if len(bindings) == 0 || launch.BindingID == "" {
			t.Fatalf("Dispatch received %d binding requests for the command-task launch %q, want one binding identity", len(bindings), launch.BindingID)
		}
		var text string
		for _, binding := range bindings {
			if binding.launch.Attempt != attempt || binding.launch.Number != 1 ||
				binding.BindingID != launch.BindingID || binding.TeamRun != launch.TeamRun {
				t.Fatalf("Dispatch received a binding request for attempt %s launch %d binding %s on team %s, want only attempt %s launch 1 binding %s on team %s",
					binding.launch.Attempt, binding.launch.Number, binding.BindingID, binding.TeamRun, attempt, launch.BindingID, launch.TeamRun)
			}
			if binding.TaskText != nil {
				text = binding.TaskText.Text
			}
		}
		if !strings.Contains(text, taskText) {
			t.Fatalf("Dispatch has command text %q for binding %s, want the eligible task's text %q", text, launch.BindingID, taskText)
		}
		if got := r.claim(waiting).Pending; got != nil {
			t.Fatalf("the command-task process has a typed delivery %+v", got)
		}
		t.Logf("attempt %s bound command text and made one %s start in generation %d", attempt, start.AgentProgram, start.Generation)
	}
	if mode == "unpaused" {
		assertOneCommandStart(announceTask())
		return
	}

	beforePause := len(r.rt.launches())
	pauseProject, resumeProject := r.pauseProject, r.resumeProject
	actor := api.PauseActorView{Kind: "operator"}
	if mode == "controller" {
		status, body := r.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
			SessionID: controller.Session, Secret: secret,
		}, false)
		var grant api.GrantResponse
		if err := json.Unmarshal(body, &grant); err != nil || status != http.StatusOK || grant.GrantID == "" {
			t.Fatalf("mint the running controller's grant: HTTP %d, decode %v", status, err)
		}
		actor = api.PauseActorView{Kind: "controller", Session: controller.Session}
		pauseProject = func() api.PauseView {
			status, body := r.d.request(http.MethodPost, "/legion/v1/project/pause",
				api.ProjectPauseRequest{GrantID: grant.GrantID, Reason: pauseRigReason}, false)
			var pause api.ProjectPauseResponse
			if err := json.Unmarshal(body, &pause); err != nil || status != http.StatusOK {
				t.Fatalf("pause with the controller's grant: HTTP %d, decode %v", status, err)
			}
			return pause.Pause
		}
		resumeProject = func() api.ProjectResumeResponse {
			status, body := r.d.request(http.MethodPost, "/legion/v1/project/resume",
				api.ProjectResumeRequest{GrantID: grant.GrantID}, false)
			var resume api.ProjectResumeResponse
			if err := json.Unmarshal(body, &resume); err != nil || status != http.StatusOK {
				t.Fatalf("resume with the controller's grant: HTTP %d, decode %v", status, err)
			}
			return resume
		}
	}
	held := pauseProject()
	if held.ID == 0 || held.By != actor {
		t.Fatalf("Pause = %+v, want an active Pause by %+v", held, actor)
	}
	attempt := announceTask()
	reconcile(queued)
	if n := r.count(`select count(*) from project_pause_task_starts where pause_id = $1 and issue = $2`, held.ID, queued); n != 1 {
		t.Fatalf("the pause persisted %d held starts for %s, want one", n, queued)
	}
	var heldID int64
	var heldAttempt string
	var heldClaim claim.Token
	err = r.pool.QueryRow(r.ctx, `select id, attempt, claim from project_pause_task_starts
		where pause_id = $1 and issue = $2 and task = 'build'`, held.ID, queued).Scan(&heldID, &heldAttempt, &heldClaim)
	if err != nil || heldID <= 0 || heldAttempt != attempt || heldClaim != waiting {
		t.Fatalf("the completed reconcile persisted held start %d for attempt %q and claim %q (%v), want attempt %s and claim %s", heldID, heldAttempt, heldClaim, err, attempt, waiting)
	}
	t.Logf("pause %d durably held one start, %d, for attempt %s", held.ID, heldID, attempt)
	state := r.state()
	if state.Paused == nil || state.Paused.ID != held.ID {
		t.Fatalf("project state reports pause %+v, want pause %d", state.Paused, held.ID)
	}
	if rows := heldIn(state.Paused.Held, "supervise", queued); len(rows) != 1 || rows[0].ID != heldID || rows[0].Claim != waiting {
		t.Fatalf("project state lists held rows %+v, want the persisted start %d for %s", rows, heldID, waiting)
	}
	if rows, err := r.st.TaskClaimLaunches(r.ctx, waiting); err != nil || len(rows) != 0 {
		t.Fatalf("during pause, the held task has launches %+v, %v, want none", rows, err)
	}
	if bindings := work.bindingsFor(queued); len(bindings) != 0 {
		t.Fatalf("during pause, Dispatch received %d binding requests for the held task, want zero", len(bindings))
	}
	assertLive("project Pause")
	if got := len(r.rt.launches()); got != beforePause {
		t.Errorf("the project launched %d processes during Pause, want zero", got-beforePause)
	}

	original := *backlog.Locator
	if observed, err := r.rt.Probe(r.ctx, original); err != nil || observed.Kind != runtime.Alive {
		t.Fatalf("the Backlog control's original process must still be alive during Pause: %+v, %v", observed, err)
	}
	r.board.show(parked, "backlog")
	r.applyFact("dispatch", "backlog-during-pause", asTheIssueWorkerReads(t, r.pool, intake.DispatchIssue{
		Key: parked, Seq: pauseTaskWorkRevision + 1, Type: "issue.updated", Status: "backlog", Title: parked, Rank: "U",
		HandedOver: true, ResolvedRepo: liveRepo, PersonActor: "a-person", StatusMoveSeq: pauseTaskWorkRevision + 1,
	}))
	testwait.Eventually(t, "Backlog to end its original process and release its pod", func() bool {
		deleted, _ := r.rt.podReads()
		for _, issue := range deleted {
			if issue == parked {
				observed, err := r.rt.Probe(r.ctx, original)
				return err == nil && observed.Kind == runtime.Gone
			}
		}
		return false
	})
	if stoppedBy, err := r.st.IssueStopSource(r.ctx, parked); err != nil || stoppedBy != parked {
		t.Fatalf("Backlog persisted stop source %q, %v, want %s before Resume", stoppedBy, err, parked)
	}
	testwait.Eventually(t, "Backlog to end the exact original task launch", func() bool {
		launch, err := r.st.ReadTaskLaunch(r.ctx, parkedLaunch.TaskLaunch, parkedLaunch.TeamRun)
		return err == nil && launch.BindingID == parkedLaunch.BindingID && launch.EndedAt != nil
	})
	parkedStarts := len(launchesFor(parked, backlog.Token))
	resumed := resumeProject()
	if ended := resumed.Pause; ended.ID != held.ID || ended.EndedAt == nil || ended.EndedBy == nil || *ended.EndedBy != actor {
		t.Fatalf("Resume = %+v, want Pause %d ended by %+v", ended, held.ID, actor)
	}
	if resumed.Released != 1 {
		t.Errorf("Resume released %d held starts, want one", resumed.Released)
	}
	assertOneCommandStart(attempt)
	reconcile(parked)
	r.settled(backlog.Token)
	assertLive("project Resume")
	if allowed, err := tasks.work.taskLaunchAllowed(r.ctx, parked); allowed || err != nil {
		t.Errorf("the daemon allowed a Backlog task launch after Resume: %t, %v, want stopped", allowed, err)
	}
	if starts := launchesFor(parked, backlog.Token); len(starts) != parkedStarts {
		t.Fatalf("Resume launched the Backlog issue %d times, want none", len(starts)-parkedStarts)
	}
	if observed, err := r.rt.Probe(r.ctx, original); err != nil || observed.Kind != runtime.Gone {
		t.Errorf("the Backlog worker's original process after Resume is %+v, %v, want gone", observed, err)
	}
	if stoppedBy, err := r.st.IssueStopSource(r.ctx, parked); err != nil || stoppedBy != parked {
		t.Errorf("Backlog persisted stop source %q, %v, want %s after Resume", stoppedBy, err, parked)
	}
	if launches, err := r.st.TaskClaimLaunches(r.ctx, backlog.Token); err != nil || len(launches) != 0 {
		t.Errorf("after Resume the Backlog task holds launches %+v, %v, want none open", launches, err)
	}
	if n := r.count(`select count(*) from project_pause_task_starts where pause_id = $1 and issue = $2`, held.ID, queued); n != 0 {
		t.Errorf("the ended pause still has %d held starts for %s, want none", n, queued)
	}
	t.Logf("resume released pause %d and left Backlog issue %s stopped with no new starts", held.ID, parked)
	r.settled(waiting)
	if starts := launchesFor(queued, waiting); len(starts) != 1 {
		t.Fatalf("the eligible task had %d process starts at the end of Resume, want exactly one", len(starts))
	}
}
