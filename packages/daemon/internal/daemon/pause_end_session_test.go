package daemon

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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

func TestProjectPauseHoldsCommandTaskAndKeepsBacklogStoppedOnResume(t *testing.T) {
	t.Parallel()
	t.Run("operator", func(t *testing.T) { checkPauseAndBacklog(t, false) })
	t.Run("controller", func(t *testing.T) { checkPauseAndBacklog(t, true) })
}

func checkPauseAndBacklog(t *testing.T, controllerActs bool) {
	t.Helper()
	r := newPauseDaemonRig(t, nil)
	active, parked, queued := r.issue(1), r.issue(2), r.issue(3)
	worker := r.running(active, claim.RoleImplementer, supervise.StateIdle)
	backlog := r.running(parked, claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(active, phase.Implementing), worker)
	r.seed(r.root(parked, phase.Implementing), backlog)
	r.boot()
	_, secret := r.controllerUpWithSecret()
	controller := r.claim(r.controller())

	launch := startTaskLaunchRow(worker.Token, worker.Session, worker.Generation)
	launch.Issue = active
	registry := taskway.NewRegistry()
	registry.Ordered(worker.Token, taskway.Run{Generation: worker.Generation, PodUID: worker.Locator.Sandbox.PodUID})
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		&endRecorder{}, r.clock.Now, quietLogger())
	authority := &startTaskAuthority{eligible: true, current: []store.SavedTaskLaunch{launch}}
	w := &workflowRuntime{bootStore: r.st, dispatchProject: r.cfg.Project, projectID: r.project}
	runs.decide(startTaskLaunches{rows: []store.SavedTaskLaunch{launch}}, func(token claim.Token) (supervise.Claim, bool) {
		m, found := r.supervisor().Machine(token)
		if !found {
			return supervise.Claim{}, false
		}
		return m.Published(), true
	}, w.taskWorkHold, authority)
	ask := func(id string) shimwire.LauncherStartTaskAnswer {
		return runs.StartTask(r.ctx, worker.Token, worker.Locator.Sandbox.PodUID,
			shimwire.LauncherStartTask{ID: id, Generation: worker.Generation, Session: worker.Session})
	}

	beforePause := len(r.rt.launches())
	pauseProject, resumeProject := r.pauseProject, r.resumeProject
	actor := api.PauseActorView{Kind: "operator"}
	if controllerActs {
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
	r.board.show(queued, "todo")
	r.applyFact("dispatch", "queue-during-pause", intake.DispatchIssue{
		Key: queued, Seq: 1, Type: "task", Status: "todo", Title: queued, Rank: "U", HandedOver: true, ResolvedRepo: liveRepo,
	})
	r.settled(worker.Token)
	r.settled(controller.Token)
	for _, before := range []supervise.Claim{worker, controller} {
		after := r.claim(before.Token)
		if before.Locator == nil || after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
			after.Generation != before.Generation || after.Session != before.Session || r.rt.suspendedOf(before.Token) != 0 {
			t.Errorf("project Pause changed the live %s from generation %d on %q to %s at generation %d on %q",
				before.Role, before.Generation, before.Session, after.State, after.Generation, after.Session)
		}
	}
	if got := ask("while-paused"); got.State != shimwire.StartTaskWait || got.Launch != nil || authority.asked != 0 {
		t.Errorf("during Pause the command task answered %+v and asked Dispatch %d times, want wait without authority read", got, authority.asked)
	}
	if allowed, err := w.taskLaunchAllowed(r.ctx, queued); allowed || err != nil {
		t.Errorf("the task launch before Resume = %t, %v, want held", allowed, err)
	}
	if got := len(r.rt.launches()); got != beforePause {
		t.Errorf("the project launched %d processes during Pause, want zero", got-beforePause)
	}

	original := *backlog.Locator
	if observed, err := r.rt.Probe(r.ctx, original); err != nil || observed.Kind != runtime.Alive {
		t.Fatalf("the Backlog control's original process must still be alive during Pause: %+v, %v", observed, err)
	}
	r.board.show(parked, "backlog")
	r.applyFact("dispatch", "backlog-during-pause", asTheIssueWorkerReads(t, r.pool, intake.DispatchIssue{
		Key: parked, Seq: 2, Type: "issue.updated", Status: "backlog", Title: parked, Rank: "U",
		HandedOver: true, ResolvedRepo: liveRepo, PersonActor: "a-person", StatusMoveSeq: 2,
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
	afterBacklog := len(r.rt.launches())
	if resumed := resumeProject().Pause; resumed.ID != held.ID || resumed.EndedAt == nil ||
		resumed.EndedBy == nil || *resumed.EndedBy != actor {
		t.Fatalf("Resume = %+v, want Pause %d ended by %+v", resumed, held.ID, actor)
	}
	if got := ask("after-resume"); got.State != shimwire.StartTaskMayStart || got.Launch == nil ||
		got.Launch.TaskLaunch != launch.TaskLaunch || got.Launch.BindingID != launch.BindingID || authority.asked != 1 {
		t.Errorf("after Resume the command task answered %+v and asked Dispatch %d times, want its original binding read once", got, authority.asked)
	}
	if allowed, err := w.taskLaunchAllowed(r.ctx, parked); allowed || err != nil {
		t.Errorf("the Backlog task launch after Resume = %t, %v, want stopped", allowed, err)
	}
	for _, started := range r.rt.launches()[afterBacklog:] {
		if started.claim == backlog.Token {
			t.Errorf("Resume revived the Backlog worker: %+v", started)
		}
	}
}
