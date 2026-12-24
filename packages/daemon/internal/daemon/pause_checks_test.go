package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPauseHoldsEveryStart(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.AdmissionCap = 8 })
	X, Y, U, W, V, Z := r.issue(1), r.issue(2), r.issue(3), r.issue(4), r.issue(5), r.issue(6)
	A, B := r.token(X, claim.RolePlanner), r.token(X, claim.RoleArchitect)
	C, F := r.token(Y, claim.RoleImplementer), r.token(U, claim.RoleImplementer)
	D, E := r.token(W, claim.RoleImplementer), r.token(V, claim.RoleImplementer)
	controller := r.controller()
	stopped := []claim.Token{A, B, D, E}

	now := r.clock.Now().UTC()
	planning := supervise.Delivery{ID: "outbox:101", Task: "Plan " + X + ".", Phase: phase.Planning, Generation: 1, Entry: 1,
		QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}
	a := r.running(X, claim.RolePlanner, supervise.StateWorking)
	a.Pending = &planning
	r.seed(r.root(X, phase.Planning), a, r.running(X, claim.RoleArchitect, supervise.StateIdle))
	r.seed(r.root(Y, phase.Implementing), r.released(Y, claim.RoleImplementer))
	head := strings.Repeat("c", 40)
	r.pullRequest(Y, 4201, head)
	r.seed(r.root(U, phase.Implementing), r.released(U, claim.RoleImplementer))
	if err := r.st.ArmPodBackstop(r.ctx, store.PodWakeBackstop{Project: r.project, Issue: U, Role: claim.RoleImplementer,
		Claim:   r.token(U, claim.RoleImplementer),
		ArmedAt: now, DueAt: now.Add(20 * time.Minute)}); err != nil {
		t.Fatalf("arm F's backstop: %v", err)
	}
	r.seed(r.root(W, phase.Implementing), r.running(W, claim.RoleImplementer, supervise.StateReady))
	r.seed(r.root(V, phase.Implementing), r.unfinished(V, claim.RoleImplementer))
	q := "Q" + randomSuffix(t)
	qRow := r.enqueue(q+"-1", record.SuperviseRequest{Op: "start", Tree: q + "-1", Role: claim.RoleImplementer, Generation: 1,
		Task: "Q's own start.", WakeKind: pods.WakeRoleMessage})
	trace := r.traced()
	r.boot()
	if known, err := r.st.PutClaimActivity(r.ctx, A, 1, claim.SessionActivity{At: now,
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}); err != nil || !known {
		t.Fatalf("record A's report of background work = %v, %v", known, err)
	}
	controllerShim := r.controllerUp()

	dShim := r.dialShim(pauseRigBootToken(D))
	const resume = "Resume the existing phase work.\n\n" +
		"If this repository skips CI on drafts, open the pull request as a draft with the first push. " +
		"When work returns to implementation, make its open pull request a draft with `gh pr ready --undo`. " +
		"Mark it ready at the point your task names, or before completion if it names none.\n\n" +
		"Stack only for code you need from another open issue in this repository. " +
		"Do not stack on an ancestor issue. Your task's steps must include `acceptance:owner`. " +
		"In the pull request body's `Chain` line, record the base branch and starting commit. " +
		"After the prerequisite merges, retarget to the default branch if GitHub did not. Retargeting alone starts no merge."
	guidance := stepGuidanceAfterMarker(t, claim.RoleImplementer, phase.Implementing, 6)
	dPrompt := r.startTurn(dShim, resume+guidance)
	r.awaitState(D, supervise.StateWorking, "D's turn has started")
	r.parkRelaunch(E)
	if started := r.linesOf(turnStartedLine(), A); len(started) != 0 {
		t.Fatalf("A's turn started in this daemon's life %d times, want none: A's turn is the one the boot found", len(started))
	}

	launchesBefore := len(r.rt.launches())
	paused := r.mark()
	pause := r.pauseProject()

	b := r.awaitState(B, supervise.StateSuspended, "the pause stops an idle role at once")
	if !b.Released() || b.Session != "ses-"+string(B) || b.SessionFile != "/sessions/"+string(B)+".jsonl" {
		t.Fatalf("B after its stop = %s by %s, session %q file %q; want released with its conversation kept",
			b.State, b.SuspendedBy, b.Session, b.SessionFile)
	}
	if got := r.rt.suspendedOf(B); got != 1 {
		t.Fatalf("B's process was stopped %d times, want once", got)
	}
	if e := r.awaitState(E, supervise.StateSuspended, "the pause stops a launch the pacing parked"); !e.Released() {
		t.Fatalf("E after its stop is suspended by %s, want released", e.SuspendedBy)
	}
	for _, token := range []claim.Token{A, D} {
		if c := r.claim(token); c.State != supervise.StateWorking {
			t.Fatalf("%s is %s once the pause asked its stop, want it still in its turn", token, c.State)
		}
	}

	r.applyFact("listener", "wake-b", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(B), At: r.clock.Now(), Report: "report-b"})
	r.applyFact("github", "checks-c", intake.PullRequestChecks{Repo: liveRepo, Number: 4201, HeadSHA: head, Failing: []string{"build"}})
	r.enqueue(X, record.HookPrompt{Hook: "back-to-planning", Role: claim.RolePlanner, From: phase.Implementing, To: phase.Planning,
		Count: 1, Counts: map[string]int{phase.Pair(phase.Implementing, phase.Planning): 1}, Prompt: "Read the thread first."})
	r.applyFact("api", "handoff-a", intake.HandoffComplete{Issue: X, Role: claim.RolePlanner, Claim: A, Generation: 1,
		Summary: "the plan", HandoffRecord: "plan-1", HandoffVersion: 1, Report: `{"note":"the plan"}`})
	r.board.show(Z, "todo")
	r.applyFact("dispatch", "issue-z", intake.DispatchIssue{Key: Z, Seq: 1, Type: "task", Status: "todo", Title: Z, Rank: "U",
		HandedOver: true, ResolvedRepo: liveRepo})
	r.deliver(controller, "Read the state and report.")
	r.startTurn(controllerShim, "Read the state and report.")
	r.awaitState(controller, supervise.StateWorking, "the controller's task is delivered while the project is paused")

	r.advanceTicked(trace, 10*time.Minute)
	for _, token := range []claim.Token{A, D} {
		if c := r.claim(token); c.State != supervise.StateWorking {
			t.Fatalf("%s is %s ten minutes into the pause, want its turn still running: no deadline cuts it off", token, c.State)
		}
		if got := r.rt.suspendedOf(token); got != 0 {
			t.Fatalf("%s's process was stopped %d times while its turn ran, want none", token, got)
		}
	}

	r.handle(A, supervise.StreamTurnEnd{Claim: A})
	if a := r.claim(A); a.State != supervise.StateIdle || a.Pending == nil || a.Pending.ID != planning.ID {
		t.Fatalf("A after its turn's end = %s holding %+v, want idle holding %s until its result comes",
			a.State, a.Pending, planning.ID)
	}
	r.handle(A, supervise.StreamPromptResult{Claim: A, DeliveryID: planning.ID, AgentInvoked: true})
	if a := r.awaitState(A, supervise.StateSuspended, "A stops when its turn ends"); !a.Released() {
		t.Fatalf("A after its turn is suspended by %s, want released", a.SuspendedBy)
	}
	if got := r.rt.suspendedOf(A); got != 1 {
		t.Fatalf("A's process was stopped %d times, want once at its turn's end", got)
	}
	if background := r.count(`select count(*) from claims where token = $1 and activity_background`, string(A)); background != 1 {
		t.Fatalf("A's claim records no background work, want the report its session made")
	}
	r.handle(D, supervise.StreamTurnEnd{Claim: D})
	dDelivery := runtime.SendDelivery(dPrompt.ID)
	r.handle(D, supervise.StreamPromptResult{Claim: D, DeliveryID: dDelivery, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
	d := r.awaitState(D, supervise.StateSuspended, "D stops when its turn ends")
	if !d.Released() || d.Pending == nil || !strings.HasSuffix(d.Pending.Task, resume) {
		t.Fatalf("D after its turn = %s by %s holding %+v; want released and holding its task", d.State, d.SuspendedBy, d.Pending)
	}

	r.advanceTicked(trace, 20*time.Minute)

	if later := r.claim(D); later.Pending == nil || later.Pending.Task != d.Pending.Task {
		t.Fatalf("D holds %+v thirty minutes into the pause, want the task it kept at its stop, %q", later.Pending, d.Pending.Task)
	}
	r.noPrompt(dShim, "D's task is not sent again while the project is paused")

	if launched := r.rt.launches()[launchesBefore:]; len(launched) != 0 {
		t.Fatalf("%d launches since the pause (%+v), want none: the pause holds every start", len(launched), launched)
	}
	if launched := r.rt.launchesOf(E); len(launched) != 1 {
		t.Fatalf("E was launched %d times, want only its boot launch: its parked relaunch does not run", len(launched))
	}

	deleted, read := r.rt.podReads()
	if len(deleted) != 0 || len(read) != 0 {
		t.Fatalf("the runtime deleted the pods of %v and read the workspaces of %v while the project is paused, want none", deleted, read)
	}
	for _, issue := range []string{X, W} {
		if !r.openPodHold(issue) {
			t.Fatalf("no pause holds %s's pod, want the pause's hold over the pod it stopped", issue)
		}
	}
	if declined := r.count(`select count(*) from idle_release_declines`); declined != 0 {
		t.Fatalf("%d releases declined while the project is paused, want none: the pause marks no release", declined)
	}

	state := r.state()
	if slices.Contains(state.Admission.Active, Z) || r.count(`select count(*) from slots where issue = $1`, Z) != 0 {
		t.Fatalf("Z (%s) was admitted while the project is paused: the admission slots are %v", Z, state.Admission.Active)
	}
	if !slices.Contains(state.Admission.Waiting, Z) {
		t.Fatalf("Z (%s) is not in the admission line %v, want it waiting there for the resume", Z, state.Admission.Waiting)
	}

	if state.Paused == nil || state.Paused.ID != pause.ID {
		t.Fatalf("the state's pause = %+v, want pause %d", state.Paused, pause.ID)
	}
	held := state.Paused.Held
	implementerOfX := r.token(X, claim.RoleImplementer)
	for _, want := range []struct {
		what, issue, kind string
		claim             claim.Token
	}{
		{"B's wake", X, string(record.OutboxKindSupervise), B},
		{"C's CI settlement", Y, string(record.OutboxKindSupervise), C},
		{"F's backstop", U, string(record.OutboxKindSupervise), F},
		{"A's notice", X, string(record.OutboxKindHookPrompt), A},
		{"the start of X's next phase", X, string(record.OutboxKindSupervise), implementerOfX},
	} {
		if !slices.ContainsFunc(heldIn(held, want.kind, want.issue), func(row api.PauseHeldView) bool { return row.Claim == want.claim }) {
			t.Fatalf("%s (a %s row of %s for %s) is not among the rows the pause holds: %+v", want.what, want.kind, want.issue, want.claim, held)
		}
	}
	r.noneDue(held)
	if starts := r.startRows(Y, claim.RoleImplementer); len(starts) != 1 || starts[0] != fmt.Sprintf("%s/%d", pods.WakeChecks, pause.ID) {
		t.Fatalf("C's starts = %v, want the one CI wake the pause holds", starts)
	}
	if starts := r.startRows(U, claim.RoleImplementer); len(starts) != 1 || starts[0] != fmt.Sprintf("%s/%d", pods.WakeBackstop, pause.ID) {
		t.Fatalf("F's starts = %v, want the one backstop wake the pause holds", starts)
	}

	r.claimsRowOf(q, qRow)

	stranded := strandedRoles(state)
	for _, role := range stranded {
		for _, token := range stopped {
			if c := r.claim(token); role == c.Issue+" "+string(c.Role) {
				t.Fatalf("the state names %s stranded, want no role the pause stopped among them: %v", role, stranded)
			}
		}
	}

	if lines := r.linesAfter(paused, pausePausedLine); len(lines) != 1 {
		t.Fatalf("%d `%s` lines, want one", len(lines), pausePausedLine)
	}
	for _, token := range stopped {
		if lines := r.linesOf(pauseStoppedLine, token); len(lines) != 1 {
			t.Fatalf("%d `%s` lines name %s, want one", len(lines), pauseStoppedLine, token)
		}
	}
	if lines := r.linesAfter(paused, pauseStoppedLine); len(lines) != len(stopped) {
		t.Fatalf("%d `%s` lines, want one for each of the %d roles the pause stopped", len(lines), pauseStoppedLine, len(stopped))
	}

	started := r.linesAfter(paused, turnStartedLine())
	for _, line := range started {
		if line["claim"] != string(controller) {
			t.Fatalf("a turn started after the pause for %v, want none but the controller's: %v", line["claim"], line)
		}
	}
	if len(started) == 0 {
		t.Fatal("no turn of the controller started after the pause, want the one its task started")
	}

	stops := len(r.linesAfter(paused, pauseStoppedLine))
	t.Logf("k1: held rows=%d, stopped roles=%d, stranded checked=%d, turns started after the pause=%d (controller's)",
		len(held), stops, len(stranded), len(started))
	if len(held) == 0 || stops == 0 {
		t.Fatalf("k1 read %d held rows and %d stopped roles, want both above 0", len(held), stops)
	}
}

// A pause can hold a full wave even when wake pacing is off. Resume may let
// each start reach its issue's runtime without waiting for a pacing turn.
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
			for n := 1; n <= waveSize; n++ {
				issue := r.issue(n)
				c := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
				r.seed(r.root(issue, phase.Implementing), c)
				tokens[c.Token] = 0
			}
			r.boot()
			r.pauseProject()
			testwait.Eventually(t, "the pause to stop every role", func() bool {
				return r.count(`select count(*) from claims where project = $1 and state = 'suspended' and suspended_by = 'released'`, r.project) == waveSize
			})
			for n := 1; n <= waveSize; n++ {
				token := r.token(r.issue(n), claim.RoleImplementer)
				report := fmt.Sprintf("wake-%d", n)
				r.applyFact("listener", report, intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token),
					At: r.clock.Now(), Report: report})
			}
			before, now := len(r.rt.launches()), r.clock.Now()
			if got := r.resumeProject().Released; got != waveSize {
				t.Fatalf("resume released %d starts, want %d", got, waveSize)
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
		launches   = 94
	)
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.AdmissionCap = roles + 10
		cfg.ControllerWakeInterval = time.Hour
	})
	worker := func(n int) claim.Token { return r.token(r.issue(n), claim.RoleImplementer) }
	noticed := []int{1, 2, 3, noticeOnly}
	for n := 1; n <= roles; n++ {
		c := r.running(r.issue(n), claim.RoleImplementer, supervise.StateIdle)
		switch n {
		case unfinished:
			c = r.running(r.issue(n), claim.RoleImplementer, supervise.StateReady)
		case parked:
			c = r.unfinished(r.issue(n), claim.RoleImplementer)
		}
		r.seed(r.root(r.issue(n), phase.Implementing), c)
	}
	queued := r.issue(roles + 1)
	queuedArchitect := r.token(queued, claim.RoleArchitect)
	trace := r.traced()
	r.boot()

	testwait.Eventually(t, "the boot to hand role 92 its phase's task", func() bool { return r.claim(worker(unfinished)).Pending != nil })
	r.parkRelaunch(worker(parked))

	r.pauseProject()
	testwait.WithinPolling(t, 3*time.Minute, 100*time.Millisecond, "the pause to stop all 101 roles", func() bool {
		return r.count(`select count(*) from claims where project = $1 and state = 'suspended' and suspended_by = 'released'`, r.project) == roles
	})
	for n := 1; n <= woken; n++ {
		r.applyFact("listener", fmt.Sprintf("wake-%d", n), intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(worker(n)),
			At: r.clock.Now(), Report: fmt.Sprintf("report-%d", n)})
	}
	for _, n := range noticed {
		r.enqueue(r.issue(n), record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing,
			To: phase.Implementing, Count: 1, Counts: map[string]int{phase.Pair(phase.Reviewing, phase.Implementing): 1}, Prompt: "Read the review."})
	}
	r.board.show(queued, "todo")
	r.applyFact("dispatch", "issue-queued", intake.DispatchIssue{Key: queued, Seq: 1, Type: "task", Status: "todo", Title: queued, Rank: "U",
		HandedOver: true, ResolvedRepo: liveRepo})
	state := r.state()
	if !slices.Contains(state.Admission.Waiting, queued) || slices.Contains(state.Admission.Active, queued) {
		t.Fatalf("issue %s is not waiting in the admission line while the project is paused: %+v", queued, state.Admission)
	}
	held := state.Paused.Held
	if want := woken + len(noticed) + 2; len(held) != want {
		t.Fatalf("the pause holds %d rows, want %d: %+v", len(held), want, held)
	}

	before, resumedAt, mark := len(r.rt.launches()), r.clock.Now(), r.mark()
	resumed := r.resumeProject()
	if resumed.Released != len(held) {
		t.Fatalf("the resume released %d held rows, want the %d the pause held", resumed.Released, len(held))
	}

	testwait.WithinPolling(t, 3*time.Minute, 200*time.Millisecond, "every held row to run and raise its launch", func() bool {
		return len(r.rt.launches())-before+len(r.state().WakesWaiting) == launches
	})
	reads := 0
	notStranded := func(stranded []api.StrandedClaim) {
		t.Helper()
		now := r.clock.Now()
		for _, c := range stranded {
			let := r.rt.launchesOf(r.token(c.Issue, c.Role))
			if len(let) == 0 || !let[len(let)-1].at.After(resumedAt) || now.Sub(let[len(let)-1].at) < 10*time.Minute {
				t.Fatalf("%s %s is named stranded %s after the resume, less than ten minutes after the pacing let its launch out (launches %+v)",
					c.Issue, c.Role, now.Sub(resumedAt), let)
			}
		}
		reads++
	}
	notStranded(r.strandedClaims())
	r.runPacing(before, launches, func(launch waveLaunch) {
		for _, n := range noticed {
			if launch.claim == worker(n) {
				r.ready(launch.claim)
				r.envoy.hold(launch.claim)
			}
		}
		notStranded(r.strandedClaims())
	}, nil)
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
		want := 1
		if n > parked {
			want = 0
		}
		if got := count[worker(n)]; got != want {
			t.Fatalf("role %d launched %d times after the resume, want %d", n, got, want)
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
		t.Fatalf("the last launch leaves %s after the resume, want more than ten minutes: the stuck clock is then tested past its bound", last)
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

	for first := true; first || r.clock.Now().Before(resumedAt.Add(20*time.Minute)); first = false {
		if !first {
			r.clock.advance(30 * time.Second)
			r.awaitWakeTick(trace, r.clock.Now())
		}
		state := r.state()
		notStranded(state.StrandedClaims)
		r.sameStrandedAsTheState(state)
	}
	stuck := r.linesAfter(mark, "wake: a released pod's resume has had no first turn since its wake")
	for _, line := range stuck {
		issue, _ := line["issue"].(string)
		role, _ := line["role"].(string)
		clock, err := time.Parse(time.RFC3339, fmt.Sprint(line["clock"]))
		if err != nil {
			t.Fatalf("a stuck warning names the clock %v: %v", line["clock"], err)
		}
		after, err := time.ParseDuration(fmt.Sprint(line["after"]))
		if err != nil {
			t.Fatalf("a stuck warning names the wait %v: %v", line["after"], err)
		}
		let, launched := launchedAt[r.token(issue, claim.Role(role))]
		if !launched {
			t.Fatalf("%s %s is warned stuck with no launch of it let out: %v", issue, role, line)
		}
		if warned := clock.Add(after); warned.Before(let.Add(10*time.Minute - 2*time.Second)) {
			t.Fatalf("%s %s is warned stuck %s after the pacing let its launch out at %s, want no warning before ten minutes: %v",
				issue, role, warned.Sub(let), let, line)
		}
	}
	if len(stuck) == 0 {
		t.Fatal("no wake was warned stuck in twenty minutes, want the launches let out in the first ten warned ten minutes after each: the stuck pass read nothing")
	}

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
		if notice.at.Before(launchedAt[token]) || !strings.HasPrefix(notice.message, "Legion hook ") {
			t.Fatalf("role %d's notice %q was delivered at %s, want the hook's prompt delivered after its launch at %s",
				n, notice.message, notice.at, launchedAt[token])
		}
		delivered++
	}

	t.Logf("k2: launches=%d (93 roles and the admitted issue's first), released rows=%d, first minute=%d, busiest later minute=%d, last launch %s after the resume, stuck warnings=%d (none before ten minutes), state reads for stranded roles=%d, notices delivered after their launch=%d",
		len(made), len(released), minutes[0], busiest, last.Truncate(time.Second), len(stuck), reads, delivered)
	if len(made) == 0 || len(released) == 0 || reads == 0 {
		t.Fatalf("k2 read %d launches, %d released rows and %d states, want each above 0", len(made), len(released), reads)
	}
}

func (r *pauseDaemonRig) runPacing(since, want int, made func(waveLaunch), read func(api.State)) {
	r.t.Helper()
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
		if len(waiting) == 0 {
			continue
		}
		slices.SortStableFunc(waiting, func(a, b api.WakeWaiting) int { return a.DueAt.Compare(b.DueAt) })
		before := len(r.rt.launches())
		r.clock.advanceTo(waiting[0].DueAt)
		testwait.Eventually(r.t, fmt.Sprintf("the launch of %s at its turn, %s", waiting[0].Claim, waiting[0].DueAt), func() bool {
			return len(r.rt.launches()) > before
		})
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

func (r *pauseDaemonRig) sameStrandedAsTheState(state api.State) {
	r.t.Helper()
	judged := r.strandedClaims()
	byClaim := func(a, b api.StrandedClaim) int {
		return cmp.Or(strings.Compare(a.Issue, b.Issue), strings.Compare(string(a.Role), string(b.Role)))
	}
	mine, theirs := slices.SortedStableFunc(slices.Values(judged), byClaim), slices.SortedStableFunc(slices.Values(state.StrandedClaims), byClaim)
	if !slices.Equal(mine, theirs) {
		r.t.Fatalf("the daemon judges %+v stranded, the state names %+v: want the same claims", mine, theirs)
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
	r.seed(r.root(issues[2], phase.Implementing), r.running(issues[2], claim.RoleImplementer, supervise.StateIdle))
	r.seed(r.root(issues[3], phase.Implementing), r.running(issues[3], claim.RoleImplementer, supervise.StateReady))
	r.seed(r.root(issues[4], phase.Implementing), r.unfinished(issues[4], claim.RoleImplementer))
	trace := r.traced()
	r.boot()

	testwait.Eventually(t, "the boot to hand T its phase's task", func() bool { return r.claim(T).Pending != nil })
	r.parkRelaunch(R)

	pause := r.pauseProject()
	for _, token := range []claim.Token{H, S, T, R} {
		r.awaitState(token, supervise.StateSuspended, "the pause stops it at once")
	}
	if c := r.claim(G); c.State != supervise.StateWorking {
		t.Fatalf("G is %s once the pause asked its stop, want its turn still running", c.State)
	}
	r.applyFact("listener", "wake-h", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(H), At: r.clock.Now(), Report: "report-h"})

	restarted := len(r.rt.launches())
	stored := r.restart()
	deaths := recordedDeaths(stored)
	for _, c := range stored {
		relaunched := c.UnfinishedLaunch() || c.State == supervise.StateLaunchUncertain || slices.Contains(deaths, c.Token)
		if relaunched && c.Token != controller {
			t.Fatalf("the restart relaunches %s, stored %s, want each role stored suspended or with its process recorded", c.Token, c.State)
		}
	}
	testwait.Eventually(t, "the second boot to apply its boot fact", func() bool {
		return r.count(`select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`) == 2
	})
	for _, token := range []claim.Token{G, H, S, T, R, controller} {
		r.settled(token)
	}
	bootLaunches := r.rt.launches()[restarted:]

	state := r.state()
	if p := state.Paused; p == nil || p.ID != pause.ID || !p.Since.Equal(pause.Since) || p.By != pause.By || p.Reason != pause.Reason {
		t.Fatalf("the state's pause after the restart = %+v, want pause %+v", p, pause)
	}
	for _, launch := range bootLaunches {
		if launch.claim != controller {
			t.Fatalf("the restarted daemon launched %s, want no role launched but the controller", launch.claim)
		}
	}
	if starts := r.startRows(issues[2], claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the restart queued the starts %v for S, the worker the pause stopped with nothing held, want none", starts)
	}
	if s := r.claim(S); s.State != supervise.StateSuspended || !s.Released() {
		t.Fatalf("S after the restart is %s by %s, want it still stopped by the pause", s.State, s.SuspendedBy)
	}
	if !slices.ContainsFunc(state.Paused.Held, func(row api.PauseHeldView) bool { return row.Claim == H }) {
		t.Fatalf("H's start is not among the rows the pause holds after the restart: %+v", state.Paused.Held)
	}

	r.handle(G, supervise.StreamTurnEnd{Claim: G})
	if c := r.claim(G); c.State != supervise.StateIdle || c.Pending == nil || c.Pending.ID != "outbox:201" {
		t.Fatalf("G after its turn's end = %s holding %+v, want idle holding outbox:201 until its result comes",
			c.State, c.Pending)
	}
	r.handle(G, supervise.StreamPromptResult{Claim: G, DeliveryID: "outbox:201", AgentInvoked: true})
	if c := r.awaitState(G, supervise.StateSuspended, "G stops when its turn ends after the restart"); !c.Released() {
		t.Fatalf("G after its turn is suspended by %s, want released", c.SuspendedBy)
	}

	before := map[claim.Token]int{}
	for _, token := range []claim.Token{H, S, T, R} {
		before[token] = len(r.rt.launchesOf(token))
	}
	r.resumeProject()
	for _, token := range []claim.Token{H, T, R} {
		r.awaitLaunch(token, before[token]+1)
	}
	r.advanceTicked(trace, time.Minute)
	launched := 0
	for _, token := range []claim.Token{H, T, R} {
		got := len(r.rt.launchesOf(token)) - before[token]
		if got != 1 {
			t.Fatalf("%s launched %d times after the resume, want once", token, got)
		}
		lines := r.linesOf(supervise.WakeRanMessage, token)
		if len(lines) == 0 || lines[len(lines)-1]["paced"] != true {
			t.Fatalf("%s's launch after the resume wrote %v, want a wake line that says paced", token, lines)
		}
		launched += got
	}
	if got := len(r.rt.launchesOf(S)) - before[S]; got != 0 {
		t.Fatalf("S launched %d times after the resume, want none: nothing was held for it", got)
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
	pods := []string{r.issue(1), r.issue(2), r.issue(3), r.issue(4), r.issue(5), r.issue(6)}
	worker := func(n int) claim.Token { return r.token(pods[n-1], claim.RoleImplementer) }
	architect := func(n int) claim.Token { return r.token(pods[n-1], claim.RoleArchitect) }
	opened := r.clock.Now().UTC().Add(-time.Minute)
	r.seed(r.root(pods[0], phase.Implementing), r.running(pods[0], claim.RoleImplementer, supervise.StateIdle))
	r.seed(r.root(pods[1], phase.Implementing), inPodRound(r.running(pods[1], claim.RoleImplementer, supervise.StateIdle), opened))
	r.seed(r.root(pods[2], phase.Implementing), r.running(pods[2], claim.RoleImplementer, supervise.StateIdle),
		r.running(pods[2], claim.RoleArchitect, supervise.StateWorking))
	r.seed(r.root(pods[3], phase.Implementing), r.running(pods[3], claim.RoleArchitect, supervise.StateIdle))
	r.seed(r.root(pods[4], phase.Implementing), r.running(pods[4], claim.RoleImplementer, supervise.StateIdle))
	r.seed(r.root(pods[5], phase.Implementing), inPodRound(r.running(pods[5], claim.RoleImplementer, supervise.StateIdle), opened),
		inPodRound(r.running(pods[5], claim.RoleArchitect, supervise.StateWorking), opened))
	r.rt.ScriptWorkspaceWork(pods[0], runtime.WorkspaceWork{Changed: true})
	trace := r.traced()
	r.boot()

	pause := r.pauseProject()
	for _, token := range []claim.Token{worker(1), worker(2), worker(3), architect(4), worker(5), worker(6)} {
		if c := r.awaitState(token, supervise.StateSuspended, "the pause stops an idle role at once"); !c.Released() {
			t.Fatalf("%s after its stop is suspended by %s, want released", token, c.SuspendedBy)
		}
	}
	for _, token := range []claim.Token{architect(3), architect(6)} {
		if c := r.claim(token); c.State != supervise.StateWorking {
			t.Fatalf("%s is %s once the pause asked its stop, want its turn still running", token, c.State)
		}
	}
	for _, n := range []int{1, 2, 4, 5} {
		if !r.openPodHold(pods[n-1]) {
			t.Fatalf("no pause holds pod %d once the pause stopped its roles", n)
		}
	}
	backstop := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer' and not fired`, pods[2])
	if backstop != 1 {
		t.Fatalf("pod 3's worker has %d backstops armed at its stop, want one: it is the worker of an open phase owed no launch", backstop)
	}

	r.board.show(pods[4], "backlog")
	r.applyFact("dispatch", "close-5", intake.DispatchIssue{Key: pods[4], Seq: 2, Type: "task", Status: "backlog", Title: pods[4],
		Rank: "U", HandedOver: true, ResolvedRepo: liveRepo})
	testwait.Eventually(t, "the close of pod 5's issue to delete its pod", func() bool {
		deleted, _ := r.rt.podReads()
		return slices.Contains(deleted, pods[4])
	})
	testwait.Eventually(t, "the pause's hold of pod 5 to end with its deletion", func() bool {
		return r.count(`select count(*) from project_pause_pod_holds where issue = $1 and ended_why = 'deleted'`, pods[4]) == 1
	})

	r.handle(architect(3), supervise.StreamTurnEnd{Claim: architect(3)})
	r.awaitState(architect(3), supervise.StateSuspended, "pod 3's architect stops at its turn's end")
	kept := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = 'implementer' and not fired`, pods[2])
	if kept != 1 {
		t.Fatalf("pod 3's worker has %d backstops armed once its architect stopped, want the one its own stop armed", kept)
	}

	r.advanceTicked(trace, pauseRigPodUpdateGrace+time.Minute)
	r.advanceTicked(trace, pauseRigIdleMinutes*time.Minute)
	deleted, read := r.rt.podReads()
	if !slices.Equal(deleted, []string{pods[4]}) || len(read) != 0 {
		t.Fatalf("while the project is paused the runtime deleted the pods of %v and read the workspaces of %v, want pod 5's deletion alone",
			deleted, read)
	}
	if declined := r.count(`select count(*) from idle_release_declines`); declined != 0 {
		t.Fatalf("%d releases declined while the project is paused, want none: the pause marks no release", declined)
	}
	roundsHeld := 0
	for _, n := range []int{2, 6} {
		issue := pods[n-1]
		replaced := r.replacedPods(issue)
		if replaced != 0 {
			t.Fatalf("pod %d's update round replaced its pod %d times while the pause held it, want none", n, replaced)
		}
		c := r.claim(worker(n))
		if !c.InPodRound() || c.UpdateToldAt != nil {
			t.Fatalf("pod %d's worker is in round %q told at %v while the pause holds the pod, want the round open and its bound not reached",
				n, c.UpdateRound, c.UpdateToldAt)
		}
		told := r.count(`select count(*) from outbox where kind = 'controller_notice' and payload->>'kind' = 'update-stalled'
			and issue = $1`, issue)
		if told != 0 {
			t.Fatalf("pod %d's round was told past its bound %d times while the pause held the pod, want never", n, told)
		}
		if replaced == 0 && c.InPodRound() && c.UpdateToldAt == nil && told == 0 {
			roundsHeld++
		}
	}
	if c := r.claim(architect(6)); c.State != supervise.StateWorking {
		t.Fatalf("pod 6's architect is %s, want its turn still running in the pod the pause holds", c.State)
	}
	for _, n := range []int{3, 6} {
		if !r.openPodHold(pods[n-1]) {
			t.Fatalf("no pause holds pod %d, whose worker the pause stopped while its architect's turn ran", n)
		}
	}

	resumed := r.resumeProject()
	if resumed.Pause.ID != pause.ID {
		t.Fatalf("the resume ended pause %d, want %d", resumed.Pause.ID, pause.ID)
	}
	r.advanceTicked(trace, pauseRigIdleMinutes*time.Minute+time.Minute)
	r.advanceTicked(trace, time.Minute)
	wantDeleted := []string{pods[2], pods[3], pods[4]}
	testwait.Eventually(t, "the post-pause pass to release both unused clean pods", func() bool {
		deleted, read = r.rt.podReads()
		return slices.Contains(deleted, pods[2]) && slices.Contains(deleted, pods[3]) && slices.Contains(read, pods[0])
	})
	slices.Sort(deleted)
	slices.Sort(wantDeleted)
	wantRead := []string{pods[0], pods[2], pods[3]}
	slices.Sort(read)
	slices.Sort(wantRead)
	if !slices.Equal(deleted, wantDeleted) || !slices.Equal(read, wantRead) {
		t.Fatalf("after resume deleted %v and read %v, want deleted %v and launcher reads %v", deleted, read, wantDeleted, wantRead)
	}
	readsBeforeWake := len(read)
	for _, issue := range []string{pods[0], pods[1]} {
		if !r.openPodHold(issue) {
			t.Fatalf("no pause holds %s's pod after the resume, want its unpushed work or open round kept", issue)
		}
	}
	held := r.count(`select count(*) from project_pause_pod_holds where issue = any($1) and ended_at is null`, pods[:4])

	launches := len(r.rt.launchesOf(worker(1)))
	r.enqueue(pods[0], record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer, From: phase.Reviewing,
		To: phase.Implementing, Count: 1, Counts: map[string]int{phase.Pair(phase.Reviewing, phase.Implementing): 1}, Prompt: "Read the review."})
	r.awaitLaunch(worker(1), launches+1)
	launch := lastLaunch(t, r.rt.Runtime, worker(1))
	if launch.ResumeSessionFile != "/sessions/"+string(worker(1))+".jsonl" {
		t.Fatalf("pod 1's worker was launched on session file %q, want its own session", launch.ResumeSessionFile)
	}
	if _, present := r.rt.IssueSandbox(pods[0]); !present {
		t.Fatal("pod 1's Sandbox is gone at the wake, want the worker launched in the pod that holds its work")
	}
	deleted, read = r.rt.podReads()
	if slices.Contains(deleted, pods[0]) || len(read) != readsBeforeWake {
		t.Fatalf("pod 1 deleted (%v) or a workspace read (%v) at the wake, want the disk kept", deleted, read)
	}
	r.ready(worker(1))
	testwait.Eventually(t, "the hold on pod 1 to end at its worker's ready", func() bool {
		return r.count(`select count(*) from project_pause_pod_holds where issue = $1 and ended_why = 'ready'`, pods[0]) == 1
	})
	if r.openPodHold(pods[0]) {
		t.Fatal("the pause still holds pod 1 once its worker is ready")
	}

	t.Logf("k4: pods=%d, deleted=%v, held after the resume=%d, rounds held=%d, backstops kept=%d", len(pods), deleted, held, roundsHeld, kept)
	if held == 0 || roundsHeld == 0 || kept == 0 {
		t.Fatalf("k4 read %d pods held after the resume, %d rounds held and %d backstops kept, want each above 0", held, roundsHeld, kept)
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
