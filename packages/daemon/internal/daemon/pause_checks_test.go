package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	gotrace "runtime/trace"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestPauseHoldsEveryStart checks the paths by which the daemon can start work while a project is paused.
// X starts with a planner running work delivered by the previous daemon. Dispatch's report makes the next
// task ready. Its workflow.task.changed notification makes the daemon read that task during the pause.
// The check follows the task launch through the hold and until its process is bound after resume.
func TestPauseHoldsEveryStart(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.AdmissionCap = 8 })
	X, Y, W, V, Z := r.issue(1), r.issue(2), r.issue(4), r.issue(5), r.issue(6)
	A, B := r.token(X, claim.RolePlanner), r.token(X, claim.RoleArchitect)
	C := r.token(Y, claim.RoleImplementer)
	D, E := r.token(W, claim.RoleImplementer), r.token(V, claim.RoleImplementer)
	controller := r.controller()
	now := r.clock.Now().UTC()
	planning := supervise.Delivery{ID: "outbox:101", Task: "Plan " + X + ".", Phase: phase.Planning, Generation: 1, Entry: 1,
		QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}
	a := r.running(X, claim.RolePlanner, supervise.StateWorking)
	a.Pending = &planning
	xRoot := r.root(X, phase.Planning)
	xRoot.LastDispatchSeq = pauseTaskWorkRevision
	r.seed(xRoot, a, r.running(X, claim.RoleArchitect, supervise.StateIdle))
	r.seed(r.root(Y, phase.Implementing), r.stopped(Y, claim.RoleImplementer))
	r.seed(r.taskRoot(W), r.readyInIssueWorkspace(W, claim.RoleImplementer))
	r.seed(r.root(V, phase.Implementing), r.unfinished(V, claim.RoleImplementer))
	q := "Q" + randomSuffix(t)
	qRow := r.enqueue(q+"-1", record.SuperviseRequest{Op: "start", Tree: q + "-1", Role: claim.RoleImplementer, Generation: 1,
		Task: "Q's own start.", WakeKind: pods.WakeRoleMessage})
	// D's work comes by task launch: the task workflow owns a ready phase worker's step
	// (workflow/catch_up.go claimReady), and the task-synchronized engine resumes no positional step by
	// rule (workflow/resume.go).
	work := r.taskWork()
	work.give(W, claim.RoleImplementer)
	trace := r.traced()
	r.boot()
	work.awaitGiven(claim.RoleImplementer, W)
	if known, err := r.st.PutClaimActivity(r.ctx, A, 1, claim.SessionActivity{At: now,
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}); err != nil || !known {
		t.Fatalf("record A's report of background work = %v, %v", known, err)
	}
	controllerShim := r.controllerUp()

	dShim := r.dialShim(pauseRigBootToken(D))
	given := r.claim(D).Pending.Task
	dPrompt := r.startTurn(dShim, given)
	r.awaitState(D, supervise.StateWorking, "D's turn has started")
	r.parkRelaunch(E)
	if started := r.linesOf(turnStartedLine(), A); len(started) != 0 {
		t.Fatalf("A's turn started in this daemon's life %d times, want none: A's turn is the one the boot found", len(started))
	}

	original := make(map[claim.Token]supervise.Claim)
	for _, token := range []claim.Token{B, C, E, controller} {
		original[token] = r.claim(token)
	}
	launchesBefore := len(r.rt.launches())
	paused := r.mark()
	pause := r.pauseProject()

	for token, before := range original {
		after := r.claim(token)
		if after.Generation != before.Generation || after.State != before.State || after.Session != before.Session ||
			!reflect.DeepEqual(after.Locator, before.Locator) || r.rt.suspendedOf(token) != 0 {
			t.Fatalf("Pause changed the process or claim of %s: before %+v, after %+v", token, before, after)
		}
	}
	for _, token := range []claim.Token{A, D} {
		if c := r.claim(token); c.State != supervise.StateWorking {
			t.Fatalf("%s is %s once the pause asked its stop, want it still in its turn", token, c.State)
		}
	}

	r.applyFact("listener", "wake-b", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(B), At: r.clock.Now(), Report: "report-b"})
	r.enqueue(Y, record.RoleMessage{Role: string(C), Body: "Read the issue before you continue."})
	r.enqueue(X, record.HookPrompt{Hook: "back-to-planning", Role: claim.RolePlanner, From: phase.Implementing, To: phase.Planning,
		Count: 1, Counts: map[string]int{phase.Pair(phase.Implementing, phase.Planning): 1}, Prompt: "Read the thread first."})
	work.give(X, claim.RoleImplementer)
	xWorkflow := "/api/v2/issues/" + X + "/workflow"
	r.board.startCountingReads()
	work.notifyTaskChanged(X)
	r.eventually("the daemon to read X's workflow on Dispatch's notification while the pause holds X", func() bool {
		return r.board.pathReads(xWorkflow) > 0
	})
	r.board.show(Z, "todo")
	r.applyFact("dispatch", "issue-z", intake.DispatchIssue{Key: Z, Seq: 1, Type: "task", Status: "todo", Title: Z, Rank: "U",
		HandedOver: true, ResolvedRepo: liveRepo})
	r.deliver(controller, "Read the state and report.")
	r.noPrompt(controllerShim, "the controller is sent nothing while an operator's pause holds it")

	implementerOfX := r.token(X, claim.RoleImplementer)
	letOut := func() string {
		if launched := r.rt.launches()[launchesBefore:]; len(launched) != 0 {
			return fmt.Sprintf("%d launches since the pause (%+v), want none: the pause holds every start", len(launched), launched)
		}
		if deleted, read := r.rt.podReads(); len(deleted) != 0 || len(read) != 0 {
			return fmt.Sprintf("the runtime deleted the pods of %v and read the workspaces of %v while the project is paused, want none", deleted, read)
		}
		state := r.state()
		if slices.Contains(state.Admission.Active, Z) || r.count(`select count(*) from slots where issue = $1`, Z) != 0 {
			return fmt.Sprintf("Z (%s) was admitted while the project is paused: the admission slots are %v", Z, state.Admission.Active)
		}
		if !slices.Contains(state.Admission.Waiting, Z) {
			return fmt.Sprintf("Z (%s) is not in the admission line %v, want it waiting there for the resume", Z, state.Admission.Waiting)
		}
		if state.Paused == nil || state.Paused.ID != pause.ID {
			return fmt.Sprintf("the state's pause = %+v, want pause %d", state.Paused, pause.ID)
		}
		for _, want := range []struct {
			what, issue, kind string
			claim             claim.Token
		}{
			{"C's role message", Y, string(record.OutboxKindRoleMessage), C},
			{"A's notice", X, string(record.OutboxKindHookPrompt), A},
		} {
			if !slices.ContainsFunc(heldIn(state.Paused.Held, want.kind, want.issue), func(row api.PauseHeldView) bool { return row.Claim == want.claim }) {
				return fmt.Sprintf("%s (a %s row of %s for %s) is not among the rows the pause holds: %+v", want.what, want.kind, want.issue, want.claim, state.Paused.Held)
			}
		}
		if launches, err := r.st.TaskClaimLaunches(r.ctx, implementerOfX); err != nil || len(launches) != 0 {
			return fmt.Sprintf("X's next task has launches %+v (%v), want the pause to hold its launch", launches, err)
		}
		if b, before := r.claim(B), original[B]; b.Generation != before.Generation ||
			!reflect.DeepEqual(b.Locator, before.Locator) || r.rt.suspendedOf(B) != 0 {
			return fmt.Sprintf("B's wake changed its original process: before %+v, after %+v", before, b)
		}
		r.noneDue(state.Paused.Held)
		if starts := r.startRows(Y, claim.RoleImplementer); len(starts) != 0 {
			return fmt.Sprintf("C's starts = %v, want none: its role message is work the pause holds", starts)
		}
		return ""
	}
	r.advanceTicked(trace, 10*time.Minute, func() string {
		for _, token := range []claim.Token{A, D} {
			if c := r.claim(token); c.State != supervise.StateWorking {
				return fmt.Sprintf("%s is %s ten minutes into the pause, want its turn still running: no deadline cuts it off", token, c.State)
			}
			if got := r.rt.suspendedOf(token); got != 0 {
				return fmt.Sprintf("%s's process was stopped %d times while its turn ran, want none", token, got)
			}
		}
		return letOut()
	})

	r.handle(A, supervise.StreamTurnEnd{Claim: A})
	if a := r.claim(A); a.State != supervise.StateIdle || a.Pending == nil || a.Pending.ID != planning.ID {
		t.Fatalf("A after its turn's end = %s holding %+v, want idle holding %s until its result comes",
			a.State, a.Pending, planning.ID)
	}
	r.handle(A, supervise.StreamPromptResult{Claim: A, DeliveryID: planning.ID, AgentInvoked: true})
	if background := r.count(`select count(*) from claims where token = $1 and activity_background`, string(A)); background != 1 {
		t.Fatalf("A's claim records no background work, want the report its session made")
	}
	r.handle(D, supervise.StreamTurnEnd{Claim: D})
	dDelivery := runtime.SendDelivery(dPrompt.ID)
	r.handle(D, supervise.StreamPromptResult{Claim: D, DeliveryID: dDelivery, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
	d := r.claim(D)
	if d.ProviderErrorRun != 1 {
		t.Fatalf("D's claim counts %d provider errors after its turn ended in a 529, want its one failed turn", d.ProviderErrorRun)
	}
	if d.Pending == nil || d.Pending.TaskLaunch == nil || d.Pending.Task != given {
		t.Fatalf("D after its turn failed holds %+v, want its task launch's brief", d.Pending)
	}

	r.advanceTicked(trace, 20*time.Minute, func() string {
		if later := r.claim(D); later.Pending == nil || later.Pending.Task != d.Pending.Task {
			return fmt.Sprintf("D holds %+v thirty minutes into the pause, want the task its failed turn left it, %q", later.Pending, d.Pending.Task)
		}
		return letOut()
	})
	r.noPrompt(dShim, "D is sent nothing while the project is paused")

	if fault := letOut(); fault != "" {
		t.Fatal(fault)
	}
	if launched := r.rt.launchesOf(E); len(launched) != 1 {
		t.Fatalf("E was launched %d times, want only its boot launch: its parked relaunch does not run", len(launched))
	}

	if deleted := r.rt.deletedPods(); len(deleted) != 0 {
		t.Fatalf("the runtime deleted the pods of %v while the project is paused, want none", deleted)
	}
	held := r.state().Paused.Held
	var nativeHeld []api.PauseHeldView
	for _, row := range heldIn(held, "supervise", X) {
		if row.Claim == implementerOfX {
			nativeHeld = append(nativeHeld, row)
		}
	}
	if len(nativeHeld) != 1 || nativeHeld[0].ID <= 0 {
		t.Errorf("the pause view lists %+v, want exactly one held native start of %s for %s", held, X, implementerOfX)
	}

	r.claimsRowOf(q, qRow)

	if lines := r.linesAfter(paused, pausePausedLine); len(lines) != 1 {
		t.Fatalf("%d `%s` lines, want one", len(lines), pausePausedLine)
	}
	if n := r.count(`select count(*) from project_pause_stops where pause_id = $1`, pause.ID); n != 0 {
		t.Fatalf("the fresh pause wrote %d stop rows, want zero", n)
	}

	started := r.linesAfter(paused, turnStartedLine())
	if len(started) != 0 {
		t.Fatalf("%d turns started after the pause (%v), want none: an operator's pause holds the controller too", len(started), started)
	}

	stops := len(r.linesAfter(paused, pauseStoppedLine))
	t.Logf("k1: held rows=%d, stopped roles=%d, turns started after the pause=%d",
		len(held), stops, len(started))
	if len(held) == 0 || stops != 0 {
		t.Fatalf("k1 read %d held rows and %d stopped roles, want held work and zero stops", len(held), stops)
	}

	if resumed := r.resumeProject(); resumed.Released != len(held) {
		t.Errorf("the resume released %d rows, want the view's %d held rows", resumed.Released, len(held))
	}
	r.awaitLaunch(implementerOfX, 1)
	if launches, err := r.st.TaskClaimLaunches(r.ctx, implementerOfX); err != nil || len(launches) != 1 || launches[0].Issue != X || launches[0].ProcessGeneration == 0 {
		t.Fatalf("after the resume X's implementer has launches %+v (%v), want its one task launch bound to a process", launches, err)
	}
	t.Logf("after resume, the native start of %s for %s is bound to its process", X, implementerOfX)
}

type pauseHeldKey struct {
	kind  record.OutboxKind
	claim claim.Token
}

func (r *pauseDaemonRig) awaitHeldRows(t *testing.T, want map[pauseHeldKey]int) []api.PauseHeldView {
	t.Helper()
	var held []api.PauseHeldView
	testwait.Eventually(t, "the pause to list the expected notices and task starts", func() bool {
		held = r.state().Paused.Held
		return len(held) >= len(want)
	})
	got := make(map[pauseHeldKey]int, len(held))
	for _, row := range held {
		got[pauseHeldKey{record.OutboxKind(row.Kind), row.Claim}]++
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the pause holds %v, want each notice and task start once: %v", got, want)
	}
	return held
}

func TestAQueuedPauseWaveIsPacedOnlyAtAConfiguredRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, setting string
		started, held int
	}{
		{"no rate", "", 40, 0},
		{"zero rate", "worker_wakes_per_minute: 0\n", 40, 0},
		{"eight per minute", "worker_wakes_per_minute: 8\n", 1, 39},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "legion.yaml")
			yaml := "project: DEMO\nstate_dir: .\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"
			if err := os.WriteFile(path, []byte(yaml+tc.setting), 0o600); err != nil {
				t.Fatal(err)
			}
			loaded, err := config.Load(path, func(string) string { return "" })
			if err != nil {
				t.Fatalf("load legion.yaml: %v", err)
			}
			r := newPauseDaemonRig(t, func(cfg *config.Config) {
				cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = loaded.WorkerWakesPerMinute, loaded.WorkerWakeBurst
				cfg.ControllerLaunch = config.ControllerLaunchOperator
				cfg.AdmissionCap = waveSize
			})
			tokens := make(map[claim.Token]int, waveSize)
			wantHeld := make(map[pauseHeldKey]int, waveSize)
			issues := make([]string, 0, waveSize)
			for n := 1; n <= waveSize; n++ {
				issue := r.issue(n)
				token := r.token(issue, claim.RoleImplementer)
				issues = append(issues, issue)
				tokens[token] = 0
				wantHeld[pauseHeldKey{record.OutboxKindSupervise, token}]++
			}
			r.bootTaskImplementers(issues...)
			paused := r.pauseProject()
			for token := range tokens {
				r.runLegacyPauseStop(paused.ID, token)
			}
			for n := 1; n <= waveSize; n++ {
				token := r.token(r.issue(n), claim.RoleImplementer)
				report := fmt.Sprintf("wake-%d", n)
				r.applyFact("listener", report, intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token),
					At: r.clock.Now(), Report: report})
			}
			held := r.awaitHeldRows(t, wantHeld)
			before, now := len(r.rt.launches()), r.clock.Now()
			if got := r.resumeProject().Released; got != len(held) {
				t.Fatalf("resume released %d rows, want the %d the pause held", got, len(held))
			}
			var waiting []api.WakeWaiting
			var launches []waveLaunch
			testwait.Eventually(t, "all 40 held starts to launch or wait in the pacer", func() bool {
				waiting, launches = r.state().WakesWaiting, r.rt.launches()[before:]
				return len(waiting)+len(launches) >= waveSize
			})
			if len(launches) != tc.started || len(waiting) != tc.held {
				t.Fatalf("before advancing the clock: %d starts launched, %d waiting in the pacer; want %d launched, %d waiting",
					len(launches), len(waiting), tc.started, tc.held)
			}
			count := func(token claim.Token) {
				if _, ok := tokens[token]; !ok {
					t.Fatalf("unexpected claim %s in the released wave", token)
				}
				tokens[token]++
			}
			for _, launch := range launches {
				if !launch.at.Equal(now) {
					t.Fatalf("%s launched at %s, want the resume's instant %s", launch.claim, launch.at, now)
				}
				count(launch.claim)
			}
			for _, wake := range waiting {
				if wake.Kind != "launch" || !wake.DueAt.After(now) {
					t.Fatalf("wake %+v did not wait for a launch turn after the resume", wake)
				}
				count(wake.Claim)
			}
			for token, seen := range tokens {
				if seen != 1 {
					t.Fatalf("%s appears %d times among starts launched or held, want once", token, seen)
				}
			}
		})
	}
}

func TestResumeReleasesHeldWorkAtThePace(t *testing.T) {
	t.Parallel()
	const (
		roles      = 101
		woken      = 90
		noticeOnly = 91
		unfinished = 92
		parked     = 93
		launches   = roles + 1
	)
	phaseStarted := time.Now()
	pausePhase := func(name string) {
		now := time.Now()
		t.Logf("pause phase: %s duration=%s", name, now.Sub(phaseStarted))
		phaseStarted = now
	}
	t.Cleanup(func() { pausePhase("fixture cleanup") })
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.AdmissionCap = roles + 10 })
	pausePhase("rig setup")
	worker := func(n int) claim.Token { return r.token(r.issue(n), claim.RoleImplementer) }
	noticed := []int{1, 2, 3, noticeOnly}
	wantHeld := make(map[pauseHeldKey]int, len(noticed)+roles-1)
	for n := 1; n <= roles; n++ {
		c := inIssueWorkspace(r.running(r.issue(n), claim.RoleImplementer, supervise.StateIdle))
		switch n {
		case unfinished:
			c = r.readyInIssueWorkspace(r.issue(n), claim.RoleImplementer)
		case parked:
			c = r.unfinished(r.issue(n), claim.RoleImplementer)
		}
		root := r.root(r.issue(n), phase.Implementing)
		root.LastDispatchSeq = pauseTaskWorkRevision
		r.seed(root, c)
	}
	queued := r.issue(roles + 1)
	queuedArchitect := r.token(queued, claim.RoleArchitect)
	// Each role's work but the parked one's comes by task launch: the task workflow owns its step
	// (workflow/catch_up.go claimReady), and the task-synchronized engine resumes no positional step by
	// rule (workflow/resume.go).
	r.rt.profile = true
	work := r.taskWork()
	for n := 1; n <= roles; n++ {
		if n != parked {
			work.give(r.issue(n), claim.RoleImplementer)
			wantHeld[pauseHeldKey{record.OutboxKindSupervise, worker(n)}]++
		}
	}
	pausePhase("seed roles and tasks")
	trace := r.traced()
	trace.sql = true
	r.boot()
	pausePhase("daemon boot")

	testwait.WithinPolling(t, 3*time.Minute, 500*time.Millisecond, "the boot to give each role but the parked one its task's launch", func() bool {
		for n := 1; n <= roles; n++ {
			if n == parked {
				continue
			}
			if !work.bound(r.issue(n), "ses-"+string(worker(n))) {
				return false
			}
			if c := r.claim(worker(n)); c.Pending == nil || c.Pending.TaskLaunch == nil {
				return false
			}
		}
		return true
	})
	r.parkRelaunch(worker(parked))
	pausePhase("boot task binding and parking")

	paused := r.pauseProject()
	pausePhase("pause request")
	stopProfile := startPauseLaunchProfile(t)
	var legacyStopTime [4]time.Duration
	legacyStops := 0
	for n := 1; n <= roles; n++ {
		r.runLegacyPauseStop(paused.ID, worker(n), &legacyStopTime)
		legacyStops++
	}
	t.Logf("pause legacy stop observations: calls=%d open=%s handle=%s await=%s close=%s",
		legacyStops, legacyStopTime[0], legacyStopTime[1], legacyStopTime[2], legacyStopTime[3])
	pausePhase("legacy stop replay")
	for n := 1; n <= woken; n++ {
		_, wake := gotrace.NewTask(r.ctx, "paced resume listener wake")
		r.applyFact("listener", fmt.Sprintf("wake-%d", n), intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(worker(n)),
			At: r.clock.Now(), Report: fmt.Sprintf("report-%d", n)})
		wake.End()
	}
	stopProfile()
	pausePhase("listener wakes")
	for _, n := range noticed {
		r.enqueue(r.issue(n), record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing,
			To: phase.Implementing, Count: 1, Counts: map[string]int{phase.Pair(phase.Reviewing, phase.Implementing): 1}, Prompt: "Read the review."})
		wantHeld[pauseHeldKey{record.OutboxKindHookPrompt, worker(n)}]++
	}
	pausePhase("enqueue held notices")
	r.board.show(queued, "todo")
	r.applyFact("dispatch", "issue-queued", intake.DispatchIssue{Key: queued, Seq: 1, Type: "task", Status: "todo", Title: queued, Rank: "U",
		HandedOver: true, ResolvedRepo: liveRepo})
	state := r.state()
	if !slices.Contains(state.Admission.Waiting, queued) || slices.Contains(state.Admission.Active, queued) {
		t.Fatalf("issue %s is not waiting in the admission line while the project is paused: %+v", queued, state.Admission)
	}
	pausePhase("queued issue and paused admission read")
	held := r.awaitHeldRows(t, wantHeld)
	pausePhase("full held list")

	before, resumedAt, mark := len(r.rt.launches()), r.clock.Now(), r.mark()
	resumed := r.resumeProject()
	pausePhase("resume request")
	if resumed.Released != len(held) {
		t.Fatalf("the resume released %d held rows, want the %d the pause held", resumed.Released, len(held))
	}

	var queuePacerTime, queueStateTime time.Duration
	queuePolls, queueStateReads := 0, 0
	queueComplete := r.d.stateMeets(func(s api.State) bool {
		return len(r.rt.launches())-before+len(s.WakesWaiting) == launches
	})
	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "every held row to run and raise its launch", func() bool {
		started := time.Now()
		ready := len(r.rt.launches())-before+len(r.pacedLaunches()) >= launches
		queuePacerTime += time.Since(started)
		queuePolls++
		if !ready {
			return false
		}
		started = time.Now()
		complete := queueComplete()
		queueStateTime += time.Since(started)
		queueStateReads++
		return complete
	})
	t.Logf("pause guarded queue observations: polls=%d pacer=%s state reads=%d duration=%s",
		queuePolls, queuePacerTime, queueStateReads, queueStateTime)
	pausePhase("queue all paced launches")
	r.runPacing(before, launches, func(launch waveLaunch) {
		for _, n := range noticed {
			if launch.claim == worker(n) {
				r.ready(launch.claim)
				r.envoy.hold(launch.claim)
			}
		}
	}, nil)
	pausePhase("pace all launches")
	made := r.rt.launches()[before:]
	if len(made) != launches {
		t.Fatalf("%d launches after the resume, want %d", len(made), launches)
	}
	launchedAt := map[claim.Token]time.Time{}
	count := map[claim.Token]int{}
	for _, launch := range made {
		count[launch.claim]++
		launchedAt[launch.claim] = launch.at
	}
	for n := 1; n <= roles; n++ {
		if got := count[worker(n)]; got != 1 {
			t.Fatalf("role %d launched %d times after the resume, want once", n, got)
		}
	}
	if got := count[queuedArchitect]; got != 1 {
		t.Fatalf("the admitted issue's architect launched %d times, want its first launch", got)
	}
	if !slices.Contains(r.state().Admission.Active, queued) {
		t.Fatalf("issue %s is not admitted after the resume: %+v", queued, r.state().Admission)
	}

	if !made[1].at.After(made[0].at) {
		t.Fatalf("the second launch after the resume, %s's, is at %s, the moment of the first: want it held to its turn in the pacing",
			made[1].claim, made[1].at)
	}
	minutes := map[int]int{}
	for _, launch := range made {
		minutes[int(launch.at.Sub(resumedAt)/time.Minute)]++
	}
	busiest := 0
	for minute, n := range minutes {
		limit := 8
		if minute == 0 {
			limit = 9
		}
		if n > limit {
			t.Fatalf("minute %d after the resume holds %d launches, want at most %d", minute, n, limit)
		}
		if minute > 0 && n > busiest {
			busiest = n
		}
	}
	last := made[len(made)-1].at.Sub(resumedAt)
	if last <= 10*time.Minute {
		t.Fatalf("the last launch leaves %s after the resume, want more than ten minutes", last)
	}

	wakes := r.linesAfter(mark, supervise.WakeRanMessage)
	if len(wakes) != launches {
		t.Fatalf("%d `%s` lines after the resume, want one for each of the %d launches", len(wakes), supervise.WakeRanMessage, launches)
	}
	for _, line := range wakes {
		if line["paced"] != true || line["kind"] != string(supervise.WakeLaunch) {
			t.Fatalf("a wake line after the resume says paced %v kind %v, want a paced launch: %v", line["paced"], line["kind"], line)
		}
	}
	released := r.linesAfter(mark, pauseReleasedLine)
	if len(released) != len(held) {
		t.Fatalf("%d `%s` lines, want one for each of the %d rows the pause held", len(released), pauseReleasedLine, len(held))
	}
	for _, row := range held {
		if row.Claim == "" || !slices.ContainsFunc(released, func(line map[string]any) bool {
			return line["row"] == float64(row.ID) && line["claim"] == string(row.Claim)
		}) {
			t.Fatalf("no `%s` line names held row %d and its claim %q", pauseReleasedLine, row.ID, row.Claim)
		}
	}

	pausePhase("check launches and released rows")
	for r.clock.Now().Before(resumedAt.Add(20 * time.Minute)) {
		r.clock.advance(30 * time.Second)
		r.awaitPodPass(trace, r.clock.Now())
	}

	pausePhase("remaining sweep passes")
	keys := []string{}
	for _, n := range noticed {
		keys = append(keys, r.issue(n))
	}
	r.makeDue(record.OutboxKindHookPrompt, keys...)
	delivered := 0
	for _, n := range noticed {
		token := worker(n)
		testwait.WithinPolling(t, 4*time.Minute, 200*time.Millisecond, fmt.Sprintf("role %d's held notice to be delivered", n), func() bool {
			return len(r.envoy.publishedTo(token)) > 0
		})
		notice := r.envoy.publishedTo(token)[0]
		if notice.at.Before(launchedAt[token]) || !strings.HasPrefix(notice.Message, "Legion hook ") {
			t.Fatalf("role %d's notice %q was delivered at %s, want the hook's prompt delivered after its launch at %s",
				n, notice.Message, notice.at, launchedAt[token])
		}
		delivered++
	}

	pausePhase("held notices delivered")
	t.Logf("k2: launches=%d (the %d roles and the admitted issue's first), released rows=%d, first minute=%d, busiest later minute=%d, last launch %s after the resume, notices delivered after their launch=%d",
		len(made), roles, len(released), minutes[0], busiest, last.Truncate(time.Second), delivered)
	if len(made) == 0 || len(released) == 0 {
		t.Fatalf("k2 read %d launches and %d released rows, want each above 0", len(made), len(released))
	}
}

func startPauseLaunchProfile(t *testing.T) func() {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	file, err := os.Create(filepath.Join(dir, "paced-resume-pause-work.trace"))
	if err != nil {
		t.Fatal(err)
	}
	if err := gotrace.Start(file); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		gotrace.Stop()
		if err := file.Close(); err != nil {
			t.Error(err)
		}
		t.Log("paced-resume pause work trace: paced-resume-pause-work.trace")
	})
	t.Cleanup(stop)
	return stop
}

func (r *pauseDaemonRig) runPacing(since, want int, made func(waveLaunch), read func(api.State)) {
	r.t.Helper()
	turns, launchPolls := 0, 0
	var pendingWait, clockAdvance, launchWork, launchObservation time.Duration
	defer func() {
		r.t.Logf("pause pacing turns: turns=%d launch polls=%d pending=%s clock=%s work=%s observation=%s",
			turns, launchPolls, pendingWait, clockAdvance, launchWork, launchObservation)
	}()
	deadline := time.Now().Add(10 * time.Minute)
	handled := 0
	compared := read != nil
	for {
		launched := r.rt.launches()[since:]
		for ; handled < len(launched); handled++ {
			made(launched[handled])
		}
		if len(launched) >= want {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%d of %d launches made in ten minutes of the wall clock", len(launched), want)
		}
		pendingStarted := time.Now()
		waiting := testwait.Until(r.t, fmt.Sprintf("a launch the wake pacing holds, or %d launches since launch %d", want, since), func() ([]api.WakeWaiting, bool) {
			var waiting []api.WakeWaiting
			if read != nil {
				state := r.d.state()
				read(state)
				waiting = state.WakesWaiting
			} else {
				waiting = r.pacedLaunches()
				if !compared {
					r.sameWakesAsTheState(waiting)
					compared = true
				}
			}
			return waiting, len(waiting) != 0 || len(r.rt.launches())-since >= want
		})
		pendingWait += time.Since(pendingStarted)
		if len(waiting) == 0 {
			continue
		}
		slices.SortStableFunc(waiting, func(a, b api.WakeWaiting) int { return a.DueAt.Compare(b.DueAt) })
		before := len(r.rt.launches())
		var turn *gotrace.Task
		if r.rt.profile {
			var turnCtx context.Context
			turnCtx, turn = gotrace.NewTask(r.ctx, "paced resume due turn")
			gotrace.Log(turnCtx, "due claim", string(waiting[0].Claim))
		}
		advanceStarted := time.Now()
		r.clock.advanceTo(waiting[0].DueAt)
		waitStarted := time.Now()
		clockAdvance += waitStarted.Sub(advanceStarted)
		testwait.Eventually(r.t, fmt.Sprintf("the launch of %s at its turn, %s", waiting[0].Claim, waiting[0].DueAt), func() bool {
			launchPolls++
			return len(r.rt.launches()) > before
		})
		elapsed := time.Since(waitStarted)
		work := max(0, r.rt.launchRecorded(before).Sub(waitStarted))
		launchWork += work
		launchObservation += elapsed - work
		turns++
		if turn != nil {
			turn.End()
		}
	}
}

func (r *pauseDaemonRig) pacedLaunches() []api.WakeWaiting {
	return api.PacedWakes(api.WakesWaitingOf((&supervision{supervisor: r.supervisor()}).waitingWakes(), nil))
}

func (r *pauseDaemonRig) sameWakesAsTheState(waiting []api.WakeWaiting) {
	r.t.Helper()
	state := r.d.state().WakesWaiting
	byClaim := func(a, b api.WakeWaiting) int { return strings.Compare(string(a.Claim), string(b.Claim)) }
	mine, theirs := slices.SortedStableFunc(slices.Values(waiting), byClaim), slices.SortedStableFunc(slices.Values(state), byClaim)
	if !slices.EqualFunc(mine, theirs, func(a, b api.WakeWaiting) bool {
		return a.Claim == b.Claim && a.Kind == b.Kind && a.DueAt.Equal(b.DueAt)
	}) {
		r.t.Fatalf("the machines hold the wakes %+v, the state names %+v: want the same wakes at the same moments", mine, theirs)
	}
}

func TestPauseHoldsAcrossRestart(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.AdmissionCap = 8 })
	issues := []string{r.issue(1), r.issue(2), r.issue(3), r.issue(4), r.issue(5)}
	G, H := r.token(issues[0], claim.RoleImplementer), r.token(issues[1], claim.RoleArchitect)
	S, T, R := r.token(issues[2], claim.RoleImplementer), r.token(issues[3], claim.RoleImplementer), r.token(issues[4], claim.RoleImplementer)
	controller := r.controller()
	now := r.clock.Now().UTC()
	g := r.running(issues[0], claim.RoleImplementer, supervise.StateWorking)
	g.Pending = &supervise.Delivery{ID: "outbox:201", Task: "Implement " + issues[0] + ".", Phase: phase.Implementing, Generation: 1,
		Entry: 1, QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}
	r.seed(r.root(issues[0], phase.Implementing), g)
	r.seed(r.root(issues[1], phase.Implementing), r.running(issues[1], claim.RoleArchitect, supervise.StateIdle))
	r.seed(r.taskRoot(issues[2]), inIssueWorkspace(r.running(issues[2], claim.RoleImplementer, supervise.StateIdle)))
	r.seed(r.taskRoot(issues[3]), r.readyInIssueWorkspace(issues[3], claim.RoleImplementer))
	r.seed(r.root(issues[4], phase.Implementing), r.unfinished(issues[4], claim.RoleImplementer))
	// S's and T's work comes by task launch: the task-synchronized engine resumes no positional step by
	// rule (workflow/resume.go).
	work := r.taskWork()
	work.give(issues[2], claim.RoleImplementer)
	work.give(issues[3], claim.RoleImplementer)
	trace := r.traced()
	r.boot()

	work.awaitGiven(claim.RoleImplementer, issues[2], issues[3])
	r.parkRelaunch(R)

	original := map[claim.Token]supervise.Claim{G: r.claim(G), H: r.claim(H)}
	r.envoy.hold(H)
	pause := r.pauseProject()
	if n := r.count(`select count(*) from project_pause_stops where pause_id = $1`, pause.ID); n != 0 {
		t.Fatalf("fresh Pause wrote %d stops, want none", n)
	}
	for _, token := range []claim.Token{S, T, R} {
		r.runLegacyPauseStop(pause.ID, token)
	}
	const message = "Read this after the daemon restarts and the project resumes."
	heldMessage := r.enqueue(issues[1], record.RoleMessage{Role: string(H), Body: message})

	restarted := len(r.rt.launches())
	stored := r.restart()
	deaths := recordedDeaths(stored)
	for _, c := range stored {
		relaunched := c.UnfinishedLaunch() || slices.Contains(deaths, c.Token)
		if relaunched && c.Token != controller {
			t.Fatalf("the restart relaunches %s, stored %s, want each role stored queued or with its process recorded", c.Token, c.State)
		}
	}
	testwait.Eventually(t, "the second boot to apply its boot fact", func() bool {
		return r.count(`select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`) == 2
	})
	for _, token := range []claim.Token{G, H, S, T, R, controller} {
		r.settled(token)
	}
	pauseHeld := func() string {
		p := r.state().Paused
		if p == nil || p.ID != pause.ID || !p.Since.Equal(pause.Since) || p.By != pause.By || p.Reason != pause.Reason {
			return fmt.Sprintf("the state's pause after the restart = %+v, want pause %+v", p, pause)
		}
		if !slices.ContainsFunc(p.Held, func(row api.PauseHeldView) bool { return row.ID == heldMessage }) {
			return fmt.Sprintf("H's role message is not among the rows the pause holds after the restart: %+v", p.Held)
		}
		for _, token := range []claim.Token{S, T, R} {
			if n := r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and launch_owed`,
				pause.ID, string(token)); n != 1 {
				return fmt.Sprintf("the pause owes %s its launch %d times after the restart, want once", token, n)
			}
		}
		return ""
	}
	unmoved := func() string {
		for _, launch := range r.rt.launches()[restarted:] {
			if launch.claim != controller {
				return fmt.Sprintf("the restarted daemon launched %s, want no role launched but the controller", launch.claim)
			}
		}
		if starts := r.startRows(issues[2], claim.RoleImplementer); len(starts) != 0 {
			return fmt.Sprintf("S has the starts %v after the restart, want none: its task launch gave it its work, and the boot resumes no step by rule", starts)
		}
		for token, before := range original {
			after := r.claim(token)
			if after.Generation != before.Generation || after.Session != before.Session ||
				!reflect.DeepEqual(after.Locator, before.Locator) || r.rt.suspendedOf(token) != 0 {
				return fmt.Sprintf("Pause or restart changed %s's original process: before %+v, after %+v", token, before, after)
			}
		}
		if sent := r.envoy.publishedTo(H); len(sent) != 0 {
			return fmt.Sprintf("H's held role message was published before Resume: %+v", sent)
		}
		if s := r.claim(S); s.State != supervise.StateQueued {
			return fmt.Sprintf("S after the restart is %s, want the earlier stop to stand while paused", s.State)
		}
		return ""
	}
	var broken, missing string
	if !testwait.Holds(time.Second, testwait.Poll, func() bool {
		broken, missing = unmoved(), pauseHeld()
		return broken != "" || missing == ""
	}) {
		t.Fatal(missing)
	}
	if broken != "" {
		t.Fatal(broken)
	}
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		if broken = unmoved(); broken == "" {
			broken = pauseHeld()
		}
		return broken != ""
	}) {
		t.Fatal(broken)
	}
	bootLaunches := r.rt.launches()[restarted:]

	if fault := pauseHeld(); fault != "" {
		t.Fatal(fault)
	}
	state := r.state()

	r.handle(G, supervise.StreamTurnEnd{Claim: G})
	if c := r.claim(G); c.State != supervise.StateIdle || c.Pending == nil || c.Pending.ID != "outbox:201" {
		t.Fatalf("G after its turn's end = %s holding %+v, want idle holding outbox:201 until its result comes",
			c.State, c.Pending)
	}
	r.handle(G, supervise.StreamPromptResult{Claim: G, DeliveryID: "outbox:201", AgentInvoked: true})

	before := map[claim.Token]int{}
	for _, token := range []claim.Token{S, T, R} {
		before[token] = len(r.rt.launchesOf(token))
	}
	r.resumeProject()
	for _, token := range []claim.Token{S, T, R} {
		r.awaitLaunch(token, before[token]+1)
	}
	testwait.Eventually(t, "H's held role message to reach the original session after Resume", func() bool {
		sent := r.envoy.publishedTo(H)
		return len(sent) == 1 && sent[0].Message == message
	})
	r.advanceTicked(trace, time.Minute, func() string {
		for _, token := range []claim.Token{S, T, R} {
			if got := len(r.rt.launchesOf(token)) - before[token]; got != 1 {
				return fmt.Sprintf("%s launched %d times after the resume, want once", token, got)
			}
		}
		h := r.claim(H)
		if before := original[H]; h.Generation != before.Generation || h.Session != before.Session ||
			!reflect.DeepEqual(h.Locator, before.Locator) || r.rt.suspendedOf(H) != 0 {
			return fmt.Sprintf("H did not keep its original process after Resume: %+v", h)
		}
		return ""
	})
	launched := 0
	for _, token := range []claim.Token{S, T, R} {
		lines := r.linesOf(supervise.WakeRanMessage, token)
		if len(lines) == 0 || lines[len(lines)-1]["paced"] != true {
			t.Fatalf("%s's launch after the resume wrote %v, want a wake line that says paced", token, lines)
		}
		launched += len(r.rt.launchesOf(token)) - before[token]
	}
	t.Logf("k3: launched after the resume=%d, held rows after the restart=%d, launches the restart made=%d (none but the controller's allowed)",
		launched, len(state.Paused.Held), len(bootLaunches))
	if launched == 0 || len(state.Paused.Held) == 0 {
		t.Fatalf("k3 read %d launches and %d held rows, want both above 0", launched, len(state.Paused.Held))
	}
}

func TestPauseKeepsThePods(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.AdmissionCap = 8 })
	r.o.orphanSweep = 200 * time.Millisecond
	stopped, turning, closed := r.issue(1), r.issue(2), r.issue(3)
	opened := r.clock.Now().UTC().Add(-time.Minute)
	architect := r.token(turning, claim.RoleArchitect)
	r.seed(r.root(stopped, phase.Implementing), inPodRound(r.running(stopped, claim.RoleImplementer, supervise.StateIdle), opened))
	r.seed(r.root(turning, phase.Implementing), inPodRound(r.running(turning, claim.RoleImplementer, supervise.StateIdle), opened),
		inPodRound(r.running(turning, claim.RoleArchitect, supervise.StateWorking), opened))
	r.seed(r.root(closed, phase.Implementing), r.running(closed, claim.RoleImplementer, supervise.StateIdle))
	trace := r.traced()
	// The test is about a round that stands when the pause lands. A sweep can find stopped's round
	// complete before the pause, and that replacement is no fault of the pause. So each replacement
	// call waits here until the pause has landed. The held call then replaces nothing: its last word
	// reads the pause, or its bound (orphanSweep) runs out while it waits. This test is no evidence
	// that the last word reads the pause; TestAPauseThatLandsAfterTheLastWordReadItKeepsThePod is.
	landed := make(chan struct{})
	var land sync.Once
	defer land.Do(func() { close(landed) })
	r.rt.HoldReplacePod(func() { <-landed })
	r.rt.HoldReplaceIssuePod(func() { <-landed })
	r.boot()

	original := make(map[claim.Token]supervise.Claim)
	for _, issue := range []string{stopped, turning} {
		token := r.token(issue, claim.RoleImplementer)
		original[token] = r.claim(token)
	}
	r.pauseProject()
	land.Do(func() { close(landed) })

	r.board.show(closed, "backlog")
	r.applyFact("dispatch", "close-3", intake.DispatchIssue{Key: closed, Seq: 2, Type: "task", Status: "backlog", Title: closed,
		Rank: "U", HandedOver: true, ResolvedRepo: liveRepo})
	testwait.Eventually(t, "the close of "+closed+" to delete its pod", func() bool {
		deleted, _ := r.rt.podReads()
		return slices.Contains(deleted, closed)
	})

	kept := func() string {
		if deleted, read := r.rt.podReads(); !slices.Equal(deleted, []string{closed}) || len(read) != 0 {
			return fmt.Sprintf("while the project is paused the runtime deleted the pods of %v and read the workspaces of %v, want only %s's deletion",
				deleted, read, closed)
		}
		if declined := r.count(`select count(*) from idle_release_declines`); declined != 0 {
			return fmt.Sprintf("%d releases declined while the project is paused, want none", declined)
		}
		for _, issue := range []string{stopped, turning} {
			if n := r.replacedPods(issue); n != 0 {
				return fmt.Sprintf("%s's update round replaced its pod %d times while the project is paused, want none", issue, n)
			}
			c := r.claim(r.token(issue, claim.RoleImplementer))
			if !c.InPodRound() || c.UpdateToldAt != nil {
				return fmt.Sprintf("%s's worker is in round %q told at %v while the project is paused, want the round open and its bound not reached",
					issue, c.UpdateRound, c.UpdateToldAt)
			}
			before := original[c.Token]
			if c.Generation != before.Generation || c.Session != before.Session ||
				!reflect.DeepEqual(c.Locator, before.Locator) || r.rt.suspendedOf(c.Token) != 0 {
				return fmt.Sprintf("%s's worker did not keep its process under Pause: %+v", issue, c)
			}
			if told := r.count(`select count(*) from outbox where issue = $1 and (kind = 'controller_notice' and payload->>'kind' = 'update-stalled'
				or kind = 'notice' and payload->>'kind' = 'message-refused' and payload->>'reason' like 'The update round %')`, issue); told != 0 {
				return fmt.Sprintf("%s's round was told past its bound %d times while the project is paused, want never", issue, told)
			}
		}
		if c := r.claim(architect); c.State != supervise.StateWorking {
			return fmt.Sprintf("%s is %s, want its turn still running in the pod of a paused project", architect, c.State)
		}
		return ""
	}
	r.advanceTicked(trace, pauseRigPodUpdateGrace+time.Minute, kept)
	r.advanceTicked(trace, 10*time.Minute, kept)
	r.awaitFullSweep()
	var broken string
	if testwait.Holds(2*r.o.orphanSweep, testwait.Poll, func() bool {
		broken = kept()
		return broken != ""
	}) {
		t.Fatal(broken)
	}
}

func TestTheResumeLetsAnArchitectOnlyPodsOpenRoundReleaseItsCleanDisk(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.o.orphanSweep = 200 * time.Millisecond
	issue := r.issue(1)
	architect := r.token(issue, claim.RoleArchitect)
	running := inPodRound(r.running(issue, claim.RoleArchitect, supervise.StateIdle), r.clock.Now().Add(-time.Minute))
	r.seed(r.root(issue, phase.Implementing), running)
	r.rt.ScriptIssuePod(issue, running.Locator.Sandbox.PodUID)
	trace := r.traced()
	// The round is due from the boot on: its drift breaks the pod. So a sweep soon after the boot
	// can replace the pod before the pause lands, and that replacement is no fault of the pause. Each
	// replacement call waits here until the pause has landed, as in TestPauseKeepsThePods. The held
	// call then replaces nothing: its last word reads the pause, or its bound (orphanSweep) runs out
	// while it waits. Once the pause has landed the calls no longer wait, so each sweep while paused
	// meets the checks below unheld. This test is no evidence that the last word reads the pause;
	// TestAPauseThatLandsAfterTheLastWordReadItKeepsThePod is.
	landed := make(chan struct{})
	var land sync.Once
	defer land.Do(func() { close(landed) })
	r.rt.HoldReplacePod(func() { <-landed })
	r.rt.HoldReplaceIssuePod(func() { <-landed })
	r.boot()
	paused := r.pauseProject()
	land.Do(func() { close(landed) })
	r.runLegacyPauseStop(paused.ID, architect)

	kept := func() string {
		if n := r.replacedPods(issue); n != 0 {
			return fmt.Sprintf("the paused architect's pod was replaced %d times, want none", n)
		}
		if c := r.claim(architect); !c.InPodRound() || c.State != supervise.StateQueued {
			return fmt.Sprintf("the paused architect is %s in round %q, want it stopped with its round open", c.State, c.UpdateRound)
		}
		return ""
	}
	r.advanceTicked(trace, pauseRigPodUpdateGrace+time.Minute, kept)
	r.awaitFullSweep()
	var broken string
	if testwait.Holds(2*r.o.orphanSweep, testwait.Poll, func() bool {
		broken = kept()
		return broken != ""
	}) {
		t.Fatal(broken)
	}

	before := len(r.rt.launchesOf(architect))
	r.resumeProject()
	oneReplacement := func() string {
		if got := len(r.rt.launchesOf(architect)); got != before {
			return fmt.Sprintf("the resume or the round launched the architect %d times, want none", got-before)
		}
		if n := r.replacedPods(issue); n > 1 {
			return fmt.Sprintf("the round replaced the architect's pod %d times after the resume, want once", n)
		}
		return ""
	}
	r.advanceTicked(trace, pauseRigPodUpdateGrace+time.Minute, oneReplacement)
	testwait.Eventually(t, "the architect-only pod's open round to replace its pod and end after the resume", func() bool {
		return r.replacedPods(issue) == 1 && r.claim(architect).UpdateRound == ""
	})
	if fault := oneReplacement(); fault != "" {
		t.Fatal(fault)
	}
	calls := r.rt.Calls()
	if read := slices.IndexFunc(calls, func(call fake.Call) bool { return call.Method == "PodWorkspaceWork" && call.Issue == issue }); read >= 0 {
		t.Fatalf("the round read the architect's disk at call %d, want its pod replaced with no read of the workspace", read)
	}
}

func (r *pauseDaemonRig) replacedPods(issue string) int {
	count := 0
	for _, call := range r.rt.CallsOf("ReplacePod") {
		if strings.Contains(string(call.Pod.Claim), "-"+strings.ToLower(issue)+"-") {
			count++
		}
	}
	for _, call := range r.rt.CallsOf("ReplaceIssuePod") {
		if call.Issue == issue {
			count++
		}
	}
	return count
}

func (r *pauseDaemonRig) awaitLaunch(token claim.Token, want int) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("launch %d of %s", want, token), func() bool {
		if len(r.rt.launchesOf(token)) >= want {
			return true
		}
		for _, wake := range r.state().WakesWaiting {
			if wake.Claim == token {
				r.clock.advanceTo(wake.DueAt)
			}
		}
		return false
	})
}

func (r *pauseDaemonRig) ready(token claim.Token) {
	r.t.Helper()
	c := r.claim(token)
	r.handle(token, supervise.StreamHello{Claim: token, Generation: c.Generation})
	r.handle(token, supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: c.Session, SessionFile: c.SessionFile,
		PluginContract: api.DaemonAPIVersion()})
	r.handle(token, supervise.RequestReady{Claim: token, Generation: c.Generation, Session: c.Session})
	r.awaitState(token, supervise.StateReady, "the woken role is ready")
}

func turnStartedLine() string { return "supervise: a turn started" }

func (r *pauseDaemonRig) pullRequest(issue string, number int, head string) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(r.ctx, tx, record.PullRequest{Issue: issue, Repo: liveRepo, Number: number,
			Branch: "legion/" + issue, HeadSHA: head, HeadUpdatedAt: r.clock.Now().Add(-time.Hour).UTC(), State: record.PullRequestOpen})
	}); err != nil {
		r.t.Fatalf("record the pull request of %s: %v", issue, err)
	}
}

func (r *pauseDaemonRig) noPrompt(sh *shim, why string) {
	r.t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		if err := sh.conn.SetReadDeadline(deadline); err != nil {
			r.t.Fatalf("set the read deadline: %v", err)
		}
		line, err := sh.lines.ReadBytes('\n')
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		if err != nil {
			r.t.Fatalf("%s: the connection ended before the second was out: %v", why, err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			r.t.Fatalf("decode %q: %v", line, err)
		}
		if prompt, ok := frame.(shimwire.Prompt); ok {
			r.t.Fatalf("%s: the daemon prompted %q", why, prompt.Message)
		}
	}
}

func (r *pauseDaemonRig) noneDue(held []api.PauseHeldView) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		due, err := r.records.DueRows(r.ctx, tx, r.cfg.Project, "", nil, r.later())
		if err != nil {
			return err
		}
		for _, row := range due {
			if slices.ContainsFunc(held, func(h api.PauseHeldView) bool { return h.ID == row.ID }) {
				return fmt.Errorf("held row %d (%s of %s) is due to the project's lanes", row.ID, row.Kind, row.Issue)
			}
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *pauseDaemonRig) claimsRowOf(project string, id int64) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		now := r.later()
		due, err := r.records.DueRows(r.ctx, tx, project, "", nil, now)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(due, func(row record.OutboxRow) bool { return row.ID == id }) {
			return fmt.Errorf("project %s's row %d is not due to its lanes (due: %+v)", project, id, due)
		}
		if _, claimed, err := r.records.ClaimRow(r.ctx, tx, id, now, time.Minute); err != nil || !claimed {
			return fmt.Errorf("claim project %s's row %d = %v, %v; want it claimed", project, id, claimed, err)
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
}
