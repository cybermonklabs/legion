package workflow

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// twoRunningTasks writes key's plan at generation of three tasks, each with the steps `implementer
// reviewer tester` of agents of its own: a running at the implementer's step 1, b running at the
// reviewer's step 2, and c stopped at the tester's step 3. A plan of two tasks cannot be registered
// in this release, so the rows are written through the record directly. It answers the issue as the
// store reads it, whose running steps are the implementer's and the reviewer's: a stopped task's
// step is no running step.
func twoRunningTasks(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) record.Issue {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	roles := plan.BuiltinRoles()
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for i, task := range []string{"a", "b", "c"} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}})
		for position, role := range []string{"implementer", "reviewer", "tester"} {
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task, Position: position + 1, Role: role,
				Type: roles[role].Type, Agent: claim.Agent(role + "-" + task)})
		}
	}
	var read *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		if err := store.PutPlan(t.Context(), tx, v, tasks, steps); err != nil {
			return err
		}
		if err := store.StopTask(t.Context(), tx, key, generation, "c", "the owner stopped it"); err != nil {
			return err
		}
		var err error
		read, err = store.Issue(t.Context(), tx, key)
		return err
	})
	if read == nil {
		t.Fatalf("premise: %s is not recorded", key)
	}
	var running []claim.Role
	for _, step := range read.Running {
		running = append(running, step.Role)
	}
	if want := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}; !slices.Equal(running, want) || len(OpenStepsOf(*read)) != 2 {
		t.Fatalf("premise: %s reads the running steps %+v, want the implementer's and the reviewer's, each taking work", key, read.Running)
	}
	return *read
}

// A settlement on a run that takes no fix commits through Apply even when no task of its plan
// merges. Its released workers get one durable wake each, and its other recipients get the same
// settlement message as a run with no plan. A task-owned branch still reaches only that task's
// steps, and a run whose stored fix choice is enabled still refuses an unresolved scope, whatever
// today's default.
//
// The fault it catches is tellChecks requiring a merging task after wakeOnSettlement has queued
// the wakes: Apply then fails and rolls both the settlement and those wakes back.
func TestASettlementWithoutASingleMergingTaskCommitsItsWakeAndNews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		task         string
		selectedOff  bool
		enabled      bool
		live         claim.Role
		wantWakes    []claim.Role
		wantMessages []claim.Role
	}{
		{name: "unselected run", wantWakes: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, wantMessages: []claim.Role{claim.RoleArchitect}},
		{name: "selected off run", selectedOff: true, wantWakes: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, wantMessages: []claim.Role{claim.RoleArchitect}},
		{name: "live implementer", selectedOff: true, live: claim.RoleImplementer, wantWakes: []claim.Role{claim.RoleReviewer}, wantMessages: []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{name: "a owns the branch", task: "a", wantWakes: []claim.Role{claim.RoleImplementer}, wantMessages: []claim.Role{claim.RoleArchitect}},
		{name: "b owns the branch", task: "b", wantWakes: []claim.Role{claim.RoleReviewer}, wantMessages: []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{name: "b owns the branch and its reviewer is live", task: "b", live: claim.RoleReviewer, wantMessages: []claim.Role{claim.RoleArchitect, claim.RoleReviewer, claim.RoleImplementer}},
		{name: "enabled run refuses unresolved scope", enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			const key = "LEGION-208"
			twoRunningTasks(t, rig.pool, key, wakeIssueGeneration)
			seedReleasedClaim(t, rig.pool, claim.RoleReviewer, "session-reviewer")
			seedReleasedClaim(t, rig.pool, claim.RoleTester, "session-tester")
			if tc.task != "" {
				seedTaskBranch(t, rig.pool, key, "a", "legion/LEGION-208.a")
				seedTaskBranch(t, rig.pool, key, "b", "legion/LEGION-208.b")
				seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208." + tc.task, HeadSHA: "head1", Failing: []string{}})
			}
			if tc.live != "" {
				tag, err := rig.pool.Exec(t.Context(), `update claims set state = 'idle', suspended_by = '' where token = $1`, string(wakeToken(t, tc.live)))
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("make the %s live: %d claims changed, %v", tc.live, tag.RowsAffected(), err)
				}
			}
			if tc.enabled || tc.selectedOff {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					if tc.enabled {
						return rig.engine.store.MarkRunFixesCI(t.Context(), tx, key, wakeIssueGeneration)
					}
					return rig.engine.store.SettleRunFixesCI(t.Context(), tx, key, wakeIssueGeneration)
				})
			}
			// Consumption reads the stored choice, not the opposite current default.
			rig.engine.cfg.FixesCI = new(!tc.enabled)
			var before map[int]record.PullRequest
			if tc.enabled {
				before = pullRequestsOf(t, rig.pool, key)
			}
			fact := settlement("head1", "build")
			result, err := intake.ApplyFact(t.Context(), rig.pool, "github", "settled", fact, rig.engine, admissionStub{})
			if tc.enabled {
				const diagnostic = "read LEGION-208 at generation 7: its plan of 3 tasks holds no one task that merges"
				if err == nil || !strings.Contains(err.Error(), diagnostic) {
					t.Fatalf("enabled settlement error = %v, want %q", err, diagnostic)
				}
				if after := pullRequestsOf(t, rig.pool, key); !reflect.DeepEqual(after, before) {
					t.Fatalf("the refused settlement changed its pull request: before %+v, after %+v", before, after)
				}
			} else {
				if err != nil {
					t.Fatalf("apply the settlement through Engine.Apply: %v", err)
				}
				mustTake(t, "the settlement", result)
				pr := pullRequestsOf(t, rig.pool, key)[42]
				if pr.Task != tc.task || pr.CheckedHead != fact.HeadSHA || pr.Generation != fact.Generation ||
					pr.Snapshot != fact.Snapshot || !slices.Equal(pr.Failing, fact.Failing) ||
					len(pr.CheckRuns) != 1 || pr.CheckRuns[0].Name != "build" || pr.CheckRuns[0].ID != 1 {
					t.Fatalf("the committed settlement = %+v, want task %q at %s with snapshot %s and build failed", pr, tc.task, fact.HeadSHA, fact.Snapshot)
				}
			}
			starts := superviseRowsOf(t, rig.pool, key, "start")
			var started []claim.Role
			var wantResumes [][2]string
			for _, start := range starts {
				started = append(started, start.Role)
				if start.WakeKind != pods.WakeChecks || start.WakeDetail != "head1 failed build" ||
					!strings.Contains(start.Task, "head1 failed build") {
					t.Fatalf("the committed wake = %+v, want a checks-settled wake naming head1 failed build", start)
				}
			}
			for _, role := range tc.wantWakes {
				wantResumes = append(wantResumes, [2]string{string(role), pods.WakeChecks})
			}
			if !slices.Equal(started, tc.wantWakes) {
				t.Fatalf("the committed wakes started %v, want %v: each released worker of the reached steps once", started, tc.wantWakes)
			}
			if resumes := wakeResumes(t, rig.pool); !slices.Equal(resumes, wantResumes) {
				t.Fatalf("the committed pod resumes = %v, want %v", resumes, wantResumes)
			}
			var wantBodies, wantRows []record.RoleMessage
			for _, role := range tc.wantMessages {
				token := string(wakeToken(t, role))
				wantBodies = append(wantBodies, record.RoleMessage{Role: token, Body: toldBody(`CI settled at head1: "build" failed`)})
				wantRows = append(wantRows, settledHead("head1", "build=failed").to(token))
			}
			assertRoleMessages(t, rig.pool, key, wantBodies)
			assertToldRows(t, rig.pool, key, wantRows)
			if news := issueOutboxOf(t, rig.pool, key, string(record.OutboxKindCINews)); len(news) != 0 {
				t.Fatalf("the settlement queued CI news %+v, want only the unmarked run's wake and role-message outcomes", news)
			}
		})
	}
	t.Run("a resolved scope still names the next act", func(t *testing.T) {
		t.Parallel()
		engine := returnEngine()
		engine.cfg.FixesCI = new(false)
		r := newFixRig(t, engine, []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady)
		r.testerCompletedAt(fixHead)
		r.engine.cfg.FixesCI = new(true)
		r.engine.cfg.Pods = wakePods(t, r.pool)
		r.releasedBesideTheFix(claim.RoleTester)
		r.settles(settledAt(fixHead, 1))
		assertStrings(t, "the committed next-act reports", r.news(record.CINewsRuns),
			[]string{"architect next=testing-move", "implementer next=testing-move", "tester next=testing-move"})
		for _, role := range newsRoles {
			assertStrings(t, "the "+string(role)+"'s role messages", r.told(role), nil)
		}
		if resumes := wakeResumes(t, r.pool); !slices.Equal(resumes, [][2]string{{string(claim.RoleTester), pods.WakeChecks}}) {
			t.Fatalf("the committed pod resumes = %v, want the tester's settlement wake alone", resumes)
		}
		var wakes int
		for _, start := range superviseRowsOf(t, r.pool, "LEGION-208", "start") {
			if start.WakeKind == pods.WakeChecks {
				wakes++
				if start.Role != claim.RoleTester || !strings.Contains(start.WakeDetail, "Legion decides the testing step of task a") ||
					!strings.Contains(start.Task, start.WakeDetail) {
					t.Fatalf("the committed next-act wake = %+v, want the tester's task and detail to name Legion's testing decision", start)
				}
			}
		}
		if wakes != 1 {
			t.Fatalf("the committed next-act wakes = %d, want one", wakes)
		}
	})
}

// Each path that gives a claim work at a boot or a wake reaches each running step of an issue:
// with task a at the implementer's step 1, task b at the reviewer's step 2 and task c stopped at the
// tester's step 3, while the issue stands in implementing, each path reaches the claim of the
// implementer's step and of the reviewer's, each once, and not the tester's, whose task runs no
// step. The paths are the readers of the worker of an issue's open step:
//   - the boot's resume by rule names each step's suspended claim as an owner, at the phase its step
//     runs as (suspendedPhaseOwners);
//   - a resume, a release and a pause's stop arm a backstop for each step's worker (OpenWorkers);
//   - a CI settlement wakes each step's released claim (wakeOnSettlement);
//   - the catch-up gives the ready claim of each step its step's task (readyStep, which
//     readyWorkerTask reads), at the phase its step runs as (IssueAtStep);
//   - the silence repair names each step's worker its unprompted worker (unpromptedPhaseWorker,
//     which phaseWorkerRecord's guard shares);
//   - the stranded-claim report names each step's failed claim (Stranded);
//   - a promotion brings back each step's role (PromotedOwners);
//   - the idle release keeps each step's claim under its phase reminder (idlePhaseOpen).
//
// An issue of one task reaches its one role on each path, since the steps of an issue of one
// task that take work name the role of the phase it stands in, and at step the role of its step
// (TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole). Each path
// that composes a step's start (the boot's start, the ready's start, the silence repair's prompt)
// is held at its selection here: that start reads the walk of the issue's run, which reads the one
// task of a plan.
//
// The fault it catches is a running step that no resume path reaches (its control: one path read
// through the role of the issue's phase alone, phase.RoleFor, which gives the reviewer
// nothing on that path).
func TestEachResumePathReachesEachRunningStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	roles := []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester}
	reached := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}
	// stepPhase is the phase each reached role's step runs as.
	stepPhase := map[claim.Role]phase.Phase{claim.RoleImplementer: phase.Implementing, claim.RoleReviewer: phase.Reviewing}
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: "LEGION", Title: "a root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
	stored := twoRunningTasks(t, pool, key, 1)

	t.Run("the boot's resume by rule", func(t *testing.T) {
		seedTreeLifecycle(t, pool, key)
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			t.Fatal(err)
		}
		for _, role := range roles {
			seedRuleSuspendedOwner(t, pool, project, key, role)
		}
		engine := testEngine(config.DesignGateRootIssues, nil)
		var owners phaseOwners
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			var err error
			owners, err = engine.suspendedPhaseOwners(t.Context(), tx)
			return err
		}); err != nil {
			t.Fatalf("read the boot's owners: %v", err)
		}
		var got []claim.Role
		for _, owner := range owners.suspended {
			if owner.scope.issue.Key == key {
				got = append(got, owner.role)
				if owner.scope.issue.Phase != stepPhase[owner.role] {
					t.Errorf("the boot's owner %s of %s stands at %s, want %s, the phase its step runs as", owner.role, key, owner.scope.issue.Phase, stepPhase[owner.role])
				}
			}
		}
		if !slices.Equal(got, reached) {
			t.Fatalf("the boot's owners of %s = %v, want %v: each running step's worker once", key, got, reached)
		}
	})

	// An issue of one task at a step of a role the deployment defines: the boot's resume by rule
	// starts its suspended worker again, at step.
	t.Run("the boot's resume of a step of the deployment", func(t *testing.T) {
		const atStep = "LEGION-210"
		seedIssue(t, pool, record.Issue{Key: atStep, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: atStep, Project: "LEGION", Title: "a root at a step of the deployment", Phase: phase.Step, Generation: 1,
			Status: "in_progress", Rank: "V"})
		seedSlot(t, pool, record.Slot{Issue: atStep, Index: 1})
		v := record.PlanVersion{Issue: atStep, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: claim.Token(treeRoleToken(t, atStep, claim.RoleArchitect)), GivenAt: stepClock}
		task := record.PlanTask{Issue: atStep, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Check the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
		steps := []record.PlanStep{{Issue: atStep, Generation: 1, Task: "a", Position: 1, Role: "checker", Type: "review"}}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
		})
		seedTreeLifecycle(t, pool, atStep)
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			t.Fatal(err)
		}
		seedRuleSuspendedOwner(t, pool, project, atStep, "checker")
		engine := testEngine(config.DesignGateRootIssues, nil)
		var owners phaseOwners
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			var err error
			owners, err = engine.suspendedPhaseOwners(t.Context(), tx)
			return err
		}); err != nil {
			t.Fatalf("read the boot's owners: %v", err)
		}
		var got []claim.Role
		for _, owner := range owners.suspended {
			if owner.scope.issue.Key == atStep {
				got = append(got, owner.role)
				if owner.scope.issue.Phase != phase.Step {
					t.Errorf("the boot's owner %s of %s stands at %s, want step", owner.role, atStep, owner.scope.issue.Phase)
				}
			}
		}
		if want := []claim.Role{"checker"}; !slices.Equal(got, want) {
			t.Fatalf("the boot's owners of %s at a step of the deployment = %v, want %v: the suspended worker of its step", atStep, got, want)
		}
	})

	t.Run("a resume's backstop", func(t *testing.T) {
		if got := OpenWorkers(stored); !slices.Equal(got, reached) {
			t.Fatalf("the workers a resume arms a backstop for = %v; want %v, each running step's worker once", got, reached)
		}
	})

	t.Run("a CI settlement's wake", func(t *testing.T) {
		rig := newWakeRig(t)
		twoRunningTasks(t, rig.pool, "LEGION-208", wakeIssueGeneration)
		seedReleasedClaim(t, rig.pool, claim.RoleReviewer, "session-reviewer")
		seedReleasedClaim(t, rig.pool, claim.RoleTester, "session-tester")
		var woke []claim.Token
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			woke, err = rig.engine.wakeOnSettlement(ctx, tx, settlement("head1", "build"))
			return err
		}); err != nil {
			t.Fatalf("wake on the settlement: %v", err)
		}
		// Each running step's worker is its role's own claim here: no row names another.
		var wantWoken []claim.Token
		for _, role := range reached {
			wantWoken = append(wantWoken, wakeToken(t, role))
		}
		if !slices.Equal(woke, wantWoken) {
			t.Fatalf("the settlement woke %v, want %v: each running step's released worker once", woke, wantWoken)
		}
		var started []claim.Role
		for _, start := range wakeStarts(t, rig.pool) {
			started = append(started, start.Role)
		}
		if !slices.Equal(started, reached) {
			t.Fatalf("the settlement's wakes started %v, want %v", started, reached)
		}
	})

	t.Run("the catch-up's ready of each claim", func(t *testing.T) {
		for _, role := range roles {
			step, ok := readyStep(stored, role)
			if want := slices.Contains(reached, role); ok != want {
				t.Fatalf("the ready of the %s reaches a running step %t, want %t", role, ok, want)
			}
			if ok && (step.Role != role || IssueAtStep(stored, step).Phase != stepPhase[role]) {
				t.Fatalf("the ready of the %s reaches %+v, standing at %s", role, step, IssueAtStep(stored, step).Phase)
			}
		}
	})

	t.Run("the silence repair", func(t *testing.T) {
		for _, role := range roles {
			s := aSilentImplementer()
			s.issue.Running, s.role = stored.Running, role
			if got, want := unpromptedPhaseWorker(s.issue, s.root, s.gate, s.role, s.run), slices.Contains(reached, role); got != want {
				t.Errorf("the %s, up between turns with no task, is named the unprompted worker of a running step %t, want %t", role, got, want)
			}
		}
	})

	t.Run("the stranded claim", func(t *testing.T) {
		issue := strandedIssue(key, key, phase.Implementing)
		issue.Running = stored.Running
		var claims []supervise.Claim
		saved := map[claim.Token]supervise.Claim{}
		for _, role := range roles {
			c := strandedClaim(t, key, key, role, supervise.StateFailed)
			claims = append(claims, c)
			saved[c.Token] = c
		}
		s := &strandedStore{issues: []record.Issue{issue}, slots: slotsOf(key), claims: saved}
		got, err := Stranded(t.Context(), nil, s, "LEGION", nil, claims, nil, strandedNow)
		if err != nil {
			t.Fatalf("Stranded: %v", err)
		}
		if want := claims[:2]; !slices.Equal(names(got), names(want)) {
			t.Fatalf("stranded = %v, want %v: each running step's failed claim once", names(got), names(want))
		}
	})

	t.Run("a promotion", func(t *testing.T) {
		if got := PromotedOwners(stored); !slices.Equal(got, reached) {
			t.Fatalf("the promotion's owners of %s = %v, want %v", key, got, reached)
		}
	})

	t.Run("the idle release", func(t *testing.T) {
		// Each role's claim is its own, the claim the record gives a step whose row names none
		// (record.WorkerClaim).
		view := pods.IdleView{Issue: key, Project: wakeProjectToken(t), StepStanding: pods.StepStanding{Phase: stored.Phase, Planned: true,
			Running: []pods.RunningRow{
				{Task: "a", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), At: 1},
				{Task: "b", Kind: "step", Position: 2, Role: string(claim.RoleReviewer), At: 2},
			}}, Generation: stored.Generation}
		for _, role := range roles {
			c := pods.IdleClaim{Token: wakeTokenOf(t, key, role), Role: role, ServingGeneration: stored.Generation}
			if got, want := idlePhaseOpen(view, IdleOpenSteps(view), c), slices.Contains(reached, role); got != want {
				t.Errorf("the %s's claim is the worker of an open step of the idle view %t, want %t", role, got, want)
			}
		}
	})
}

// The idle release takes no claim of a running step: with task a at the implementer's step and
// task b at the reviewer's while the issue stands in implementing, the phase reminder of each one's
// claim, due now, holds the pod (IdleHoldReminder, idlePhaseOpen over the view's running steps), and
// a due reminder of the tester's claim, whose role runs no step, holds nothing, so the pod is
// released.
//
// The fault it catches is a release that reads the role of the issue's phase alone (its control:
// idlePhaseOpen on phase.RoleFor(view.Phase), which releases the pod and takes the reviewer's claim
// under its due reminder).
func TestTheIdleReleaseTakesNoClaimOfARunningStep(t *testing.T) {
	t.Parallel()
	view := idleChild()
	view.Planned = true
	view.Running = []pods.RunningRow{
		{Task: "a", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), At: 1},
		{Task: "b", Kind: "step", Position: 2, Role: string(claim.RoleReviewer), At: 2},
	}
	implementer := view.Claims[0]
	liveOf := func(role claim.Role, due bool) pods.IdleClaim {
		c := implementer
		c.Role, c.Token = role, wakeTokenOf(t, view.Issue, role)
		if due {
			c.ActivityNextReminderAt = idleNow.Add(-time.Minute)
		}
		return c
	}
	for _, tc := range []struct {
		name string
		due  claim.Role
		want IdleHold
	}{
		{"the implementer's reminder is due", claim.RoleImplementer, IdleHoldReminder},
		{"the reviewer's reminder is due", claim.RoleReviewer, IdleHoldReminder},
		{"the tester's reminder is due", claim.RoleTester, IdleHoldNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := view
			v.Claims = nil
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester} {
				v.Claims = append(v.Claims, liveOf(role, role == tc.due))
			}
			got := IdleRelease(v, idleNow, idlePeriod, runtime.PodImageConfigured, false)
			if got.Hold != tc.want || got.Release != (tc.want == IdleHoldNone) {
				t.Fatalf("the idle release = %+v, want the hold %s (a release where none)", got, tc.want)
			}
		})
	}
}

// The steps of an issue of one task that take work (OpenStepsOf), in every phase of phase.All and
// in each hold the issue can take, name the role of the phase it stands in (phase.RoleFor) and, at
// step, the role of the step the plan names. They name none at the architect's admitted and
// accepting, none while the issue is held and none where no role works. Each row reads its running
// steps from the rows the read of its plan rows gives (pods.RunningColumn: one row for its task
// while that task runs, none for a task waiting, stopped or done), as the issue's own record reads
// them (record.IssueStanding).
//
// The fault it catches is a change to OpenStepsOf itself: one that reads a held issue's steps as
// taking work fails the rows of the holds, and one that takes the architect's step fails accepting.
func TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole(t *testing.T) {
	t.Parallel()
	row := func(kind string, position int, role string, at int) []pods.RunningRow {
		return []pods.RunningRow{{Task: "a", Kind: kind, Position: position, Role: role, At: at}}
	}
	step := func(position int, role string) []pods.RunningRow { return row("step", position, role, position) }
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		heldFrom phase.Phase
		rows     []pods.RunningRow
		want     claim.Role
	}{
		{name: "admitted", at: phase.Admitted},
		{name: "awaiting a person", at: phase.AwaitingPerson, rows: step(1, "planner")},
		{name: "awaiting its children", at: phase.AwaitingChildren, rows: step(2, "implementer")},
		{name: "planning", at: phase.Planning, rows: step(1, "planner"), want: claim.RolePlanner},
		{name: "implementing", at: phase.Implementing, rows: step(2, "implementer"), want: claim.RoleImplementer},
		{name: "testing", at: phase.Testing, rows: step(3, "tester"), want: claim.RoleTester},
		{name: "reviewing", at: phase.Reviewing, rows: step(4, "reviewer"), want: claim.RoleReviewer},
		{name: "a step of the deployment", at: phase.Step, rows: step(5, "checker"), want: "checker"},
		{name: "accepting", at: phase.Accepting, rows: step(6, "acceptance")},
		{name: "retro", at: phase.Retro, rows: row("retro", 0, "implementer", 2), want: claim.RoleImplementer},
		{name: "merging", at: phase.Merging, rows: row("merge", 0, "", 0), want: claim.RoleMerger},
		{name: "verifying", at: phase.Verifying, rows: row("merge", 0, "", 0)},
		{name: "done", at: phase.Done},
		{name: "held by a failed claim", at: phase.Held, heldFrom: phase.Implementing, rows: step(2, "implementer")},
		{name: "held for an escalation", at: phase.Held, heldFrom: phase.Step, rows: step(5, "checker")},
		{name: "held for its children", at: phase.Held, heldFrom: phase.Retro, rows: row("retro", 0, "implementer", 2)},
		{name: "held for its stopped task", at: phase.Held, heldFrom: phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := record.IssueStanding("LEGION-208", pods.StepStanding{Phase: tc.at, HeldFrom: tc.heldFrom, Planned: true, Running: tc.rows})
			var got []claim.Role
			for _, step := range OpenStepsOf(issue) {
				got = append(got, step.Role)
			}
			var want []claim.Role
			if tc.want != "" {
				want = []claim.Role{tc.want}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the steps that take work of an issue at %s (held from %q) are of the roles %v, want %v", tc.at, tc.heldFrom, got, want)
			}
		})
	}
}
