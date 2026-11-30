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

// noPhasesRows is a phases reader of an issue with no phases rows, whose worker of each role is the
// role's own claim (record.WorkerClaim).
type noPhasesRows struct{}

func (noPhasesRows) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return nil, nil
}

// Each path that gives a claim work at a boot or a wake reaches each running step of an issue:
// with task a at the implementer's step 1, task b at the reviewer's step 2 and task c stopped at the
// tester's step 3, while the issue stands in implementing, each path reaches the claim of the
// implementer's step and of the reviewer's, each once, and not the tester's, whose task runs no
// step. The paths are the base's readers of the worker of an issue's open phase:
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
// An issue of one task reaches its one role on each path, as
// TestTheResumePathsGiveTheRunningDeploymentRoleItsWork holds, and the steps of an issue of one
// task are the base's open role in every phase (record's
// TestTheRunningStepOfAnIssueOfOneTaskIsTheBasesOpenRoleInEveryPhase). Each path that composes a
// step's start (the boot's start, the ready's start, the silence repair's prompt) is held at its
// selection here: that start reads the walk of the issue's run, which reads the one task of a plan.
//
// The fault it catches is a running step that no resume path reaches (its control: one path read
// through the role of the issue's phase, as the base's OpenRoleOf did, which gives the reviewer
// nothing on that path).
func TestEachResumePathReachesEachRunningStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	roles := []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester}
	reached := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}
	// stepPhase is the phase each reached role's step runs as.
	stepPhase := map[claim.Role]phase.Phase{claim.RoleImplementer: phase.Implementing, claim.RoleReviewer: phase.Reviewing}
	tokens := func(t *testing.T, issue string, roles ...claim.Role) []claim.Token {
		t.Helper()
		var out []claim.Token
		for _, role := range roles {
			out = append(out, claim.Token(treeRoleToken(t, issue, role)))
		}
		return out
	}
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

	t.Run("a resume's backstop", func(t *testing.T) {
		got, err := OpenWorkers(t.Context(), noPhasesRows{}, nil, "legion", stored)
		if want := tokens(t, key, reached...); err != nil || !slices.Equal(got, want) {
			t.Fatalf("the workers a resume arms a backstop for = %v, %v; want %v, each running step's worker once", got, err, want)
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
		if want := tokens(t, "LEGION-208", reached...); !slices.Equal(woke, want) {
			t.Fatalf("the settlement woke %v, want %v: each running step's released worker once", woke, want)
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
		view := pods.IdleView{Issue: key, Project: "legion", Phase: stored.Phase, Generation: stored.Generation, Planned: true,
			Running: []pods.RunningRow{
				{Task: "a", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), At: 1},
				{Task: "b", Kind: "step", Position: 2, Role: string(claim.RoleReviewer), At: 2},
			}}
		for i, role := range roles {
			c := pods.IdleClaim{Token: tokens(t, key, roles...)[i], Role: role, ServingGeneration: stored.Generation}
			if got, want := idlePhaseOpen(view, idleOpenSteps(view), c), slices.Contains(reached, role); got != want {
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
// The fault it catches is a release that reads the role of the issue's phase alone, as the base's
// OpenRoleOf did (its control: idlePhaseOpen on phase.RoleFor(view.Phase), which releases the pod
// and takes the reviewer's claim under its due reminder).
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
		c.Role, c.Token = role, claim.Token("legion-legion-legion-209-"+string(role))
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
