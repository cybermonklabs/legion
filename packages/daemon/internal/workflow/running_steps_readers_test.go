package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
// reviewer's step 2, and c stopped at the tester's step 3; and z, `implementer`, needing the three
// and never started, the plan's one task that no task needs, as intake requires
// (record.HoldPlanSinks). The rows are written through the record directly, so each task stands
// where the case puts it without driving its moves, and then the copy of where they put key
// (standAsRows). It answers the issue as the store reads it, whose running steps are the
// implementer's and the reviewer's: a stopped task's step is no running step.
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
	tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: "z", PlanVersion: 1, BlockText: "Do z.",
		State: record.TaskWaiting, Needs: []string{"a", "b", "c"}})
	steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: "z", Position: 1, Role: "implementer",
		Type: roles["implementer"].Type, Agent: "implementer-z"})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		if err := store.PutPlan(t.Context(), tx, v, tasks, steps); err != nil {
			return err
		}
		return store.StopTask(t.Context(), tx, storedTaskID(t, tx, store, key, generation, "c"), "the owner stopped it")
	})
	standAsRows(t, pool, key)
	read := issueRecord(t, pool, key)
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

// Each path that gives a claim work at a boot or a wake reaches each running step of an issue:
// with task a at the implementer's step 1, task b at the reviewer's step 2 and task c stopped at the
// tester's step 3, while the issue stands in implementing, each path reaches the claim of the
// implementer's step and of the reviewer's, each once, and not the tester's, whose task runs no
// step. The paths are the readers of the worker of an issue's open step:
//   - the boot's resume by rule names each step's suspended claim as an owner, at the phase its step
//     runs as (suspendedPhaseOwners);
//   - a paused release's cancel selects each open step's worker for its backstop (OpenStepsOf, StepWorker);
//   - a CI settlement wakes each step's released claim (wakeOnSettlement);
//   - the catch-up gives the ready claim of each step its step's task (readyStep, which
//     readyWorkerTask reads), at the phase its step runs as (record.RunningStep.Phase);
//   - the silence repair names each step's worker its unprompted worker (unpromptedPhaseWorker,
//     which phaseWorkerRecord's guard shares);
//   - the stranded-claim report names each step's failed claim (Stranded);
//   - a promotion selects each step's worker and task scope (OpenStepWorkers);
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
// through the role of the issue's phase alone, recordtest.LineRole, which gives the reviewer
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
				if at := owner.scope.at(); at != stepPhase[owner.role] {
					t.Errorf("the boot's owner %s of %s stands at %s, want %s, the phase its step runs as", owner.role, key, at, stepPhase[owner.role])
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
		standAsRows(t, pool, atStep)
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
				if at := owner.scope.at(); at != phase.Step {
					t.Errorf("the boot's owner %s of %s stands at %s, want step", owner.role, atStep, at)
				}
			}
		}
		if want := []claim.Role{"checker"}; !slices.Equal(got, want) {
			t.Fatalf("the boot's owners of %s at a step of the deployment = %v, want %v: the suspended worker of its step", atStep, got, want)
		}
	})

	t.Run("a paused release cancel's backstop workers", func(t *testing.T) {
		var got []claim.Token
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			runs, err := record.NewStore().OpenRuns(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			for _, step := range OpenStepsOf(stored) {
				worker, err := StepWorker(wakeProjectToken(t), key, step, runs)
				if err != nil {
					return err
				}
				if !slices.Contains(got, worker) {
					got = append(got, worker)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var want []claim.Token
		for _, role := range reached {
			want = append(want, wakeTokenOf(t, key, role))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the workers a paused release cancel considers for a backstop = %v; want %v, each running step's worker once", got, want)
		}
	})

	t.Run("a CI settlement's wake", func(t *testing.T) {
		rig := newWakeRigOn(t, func(pool *pgxpool.Pool) { twoRunningTasks(t, pool, "LEGION-208", wakeIssueGeneration) })
		seedRun(t, rig.pool, "LEGION-208", wakeIssueGeneration, "a", 1, wakeToken(t, claim.RoleImplementer), true)
		seedRun(t, rig.pool, "LEGION-208", wakeIssueGeneration, "b", 2, wakeToken(t, claim.RoleReviewer), true)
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
			if ok && (step.Role != role || step.Phase != stepPhase[role]) {
				t.Fatalf("the ready of the %s reaches %+v, standing at %s", role, step, step.Phase)
			}
		}
	})

	t.Run("the silence repair", func(t *testing.T) {
		for _, role := range roles {
			s := aSilentImplementer()
			s.issue.Running, s.role = stored.Running, role
			step, _ := readyStep(s.issue, s.role)
			if got, want := unpromptedPhaseWorker(s.issue, s.root, s.gate, s.role, step.Phase, s.run), slices.Contains(reached, role); got != want {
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
		seedRun(t, pool, key, stored.Generation, "a", 1, wakeTokenOf(t, key, claim.RoleImplementer), true)
		seedRun(t, pool, key, stored.Generation, "b", 2, wakeTokenOf(t, key, claim.RoleReviewer), true)
		var owners []OpenStepWorker
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			ctx, records := t.Context(), record.NewStore()
			plans, err := records.PlansOf(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			rows, err := records.PhasesOf(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			runs, err := records.OpenRuns(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			owners, err = OpenStepWorkers(stored, plans[key], rows[key], runs)
			return err
		}); err != nil {
			t.Fatalf("read the promotion's workers of %s: %v", key, err)
		}
		var got []claim.Role
		var gotClaims, wantClaims []claim.Token
		for _, owner := range owners {
			got = append(got, owner.Step.Role)
			gotClaims = append(gotClaims, owner.Token)
		}
		for _, role := range reached {
			wantClaims = append(wantClaims, wakeTokenOf(t, key, role))
		}
		if !slices.Equal(got, reached) || !slices.Equal(gotClaims, wantClaims) {
			t.Fatalf("the promotion's workers of %s = %v on %v, want %v on %v", key, got, gotClaims, reached, wantClaims)
		}
	})

	t.Run("the idle release", func(t *testing.T) {
		// The idle view carries the work of each claim's stored run.
		view := pods.IdleView{Issue: key, Project: wakeProjectToken(t), StepStanding: pods.StepStanding{Phase: stored.Phase, Planned: true,
			Running: []pods.RunningRow{
				{Task: "a", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), At: 1},
				{Task: "b", Kind: "step", Position: 2, Role: string(claim.RoleReviewer), At: 2},
			}}, Generation: stored.Generation}
		for _, role := range roles {
			c := pods.IdleClaim{Token: wakeTokenOf(t, key, role), Role: role, ServingGeneration: stored.Generation}
			if role == claim.RoleImplementer {
				c.WorkTask, c.WorkRole, c.WorkPhase = "a", role, phase.Implementing
			} else if role == claim.RoleReviewer {
				c.WorkTask, c.WorkRole, c.WorkPhase = "b", role, phase.Reviewing
			}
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
// idlePhaseOpen on recordtest.LineRole(view.Phase), which releases the pod and takes the reviewer's
// claim under its due reminder).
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
		c.WorkTask, c.WorkRole, c.WorkPhase = "", "", ""
		if role == claim.RoleImplementer {
			c.WorkTask, c.WorkRole, c.WorkPhase = "a", role, phase.Implementing
		} else if role == claim.RoleReviewer {
			c.WorkTask, c.WorkRole, c.WorkPhase = "b", role, phase.Reviewing
		}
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
// in each hold the issue can take, name the role of the phase it stands in (recordtest.LineRole) and, at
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
		key := ""
		if role == "acceptance" {
			key = "owner"
		}
		return []pods.RunningRow{{Task: "a", Kind: kind, Position: position, Role: role, Key: key, At: at}}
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
			// A held task's row carries its hold, as pods.RunningColumn reads it; the owner's
			// acceptance likewise carries its owner key rather than a phase worker's agent.
			for i := range tc.rows {
				tc.rows[i].Held = tc.at == phase.Held
			}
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
