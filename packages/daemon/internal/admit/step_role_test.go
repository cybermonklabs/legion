package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// checker is a role the deployment defines: no phase of Legion's is its, so a step of it runs as
// the phase step, and the plan rows name it as the role of the issue's running step
// (record.Issue.Running).
const checker claim.Role = "checker"

// checkerDeployment is Legion's own roles and checker, of the type testing: the deployment a test
// of a checker's step runs its engine under. A step of a role the deployment does not define is a
// lost role's, whose start the workflow core refuses (workflow's lostWork, handLostStart).
func checkerDeployment() plan.Deployment {
	roles := plan.BuiltinRoles()
	roles[string(checker)] = plan.RoleDef{Name: string(checker), Type: plan.TypeTesting}
	return plan.Deployment{Roles: roles}
}

// quietChecker is quiet's admission of cap whose engine runs under checkerDeployment.
func quietChecker(t *testing.T, cap int) *Admission {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Deployment: checkerDeployment(), Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	admission := New(record.NewStore(), engine, cap, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	return admission
}

// A custom step needs plan rows before the phase seed can place its task and open its run.
func runAtCheckerStep(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		project, err := claim.ProjectToken(claim.ProjectOfKey(key))
		if err != nil {
			t.Fatal(err)
		}
		architect, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: fixedNow}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: generation, Task: "a", Position: 2, Role: string(checker), Type: "testing"},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			t.Fatalf("seed the checker's plan of %s: %v", key, err)
		}
	})
}

func standInFinishingTree(t *testing.T, pool *pgxpool.Pool, key string, held bool) {
	t.Helper()
	member := issue(t, pool, key)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().DeletePlan(t.Context(), tx, key, member.Generation); err != nil {
			t.Fatalf("replace the plan of %s: %v", key, err)
		}
	})
	runAtCheckerStep(t, pool, key, member.Generation)
	member.Phase, member.Hold, member.Status, member.DispatchStatus = phase.Step, nil, "in_progress", "in_progress"
	if held {
		member.Phase, member.Hold = phase.Held, &record.Hold{From: phase.Step}
	}
	putIssue(t, pool, member)
}

func standing(issue record.Issue, atChecker bool) record.Issue {
	copy := record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}
	if atChecker {
		issue.Running = record.RunningOf(copy, true, []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 2, Role: string(checker), At: 2}})
		return issue
	}
	issue.Running = record.RunningOf(copy, false, nil)
	return issue
}

// A role's configured type must not hide its step from promotion, silence repair or entry repair.
// Stored claims that work no open step regain their sessions without receiving another step's work.
func TestTheAdmissionReadsTheRunningDeploymentRole(t *testing.T) {
	t.Parallel()
	t.Run("a promotion starts the checker", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		const atStep = planning
		closeFinishingTree(t, pool, admission, engine)
		standInFinishingTree(t, pool, atStep, false)
		reopenFinishingTree(t, pool, admission, engine)

		if root := issue(t, pool, finishedRoot); root.Generation != 2 || root.Lingers() {
			t.Fatalf("the reopened root = %#v, want generation 2, no longer lingering: the promotion this case reads did not run", root)
		}
		got := issue(t, pool, atStep)
		var runs []record.Run
		inTx(t, pool, func(tx pgx.Tx) {
			var err error
			if runs, err = record.NewStore().OpenRuns(t.Context(), tx, []string{atStep}); err != nil {
				t.Fatal(err)
			}
		})
		if got.Phase != phase.Step || got.RunWorkerAt(runs, "a", phase.Step) != checker {
			t.Fatalf("%s after the promotion = %s with runs %+v, want step with checker", atStep, got.Phase, runs)
		}
		starts := roleStarts(t, pool, atStep, checker)
		if len(starts) != 1 || starts[0].Phase != phase.Step || starts[0].Task == "" {
			t.Errorf("the promotion's starts of %s's checker = %+v, want one at step carrying its phase's work", atStep, starts)
		}
	})

	t.Run("the stored claims a promotion brings back", func(t *testing.T) {
		before := slices.Clone(claim.Roles)
		roles := append(slices.Clone(claim.Roles), checker)
		for _, c := range []struct {
			name     string
			at       phase.Phase
			heldFrom phase.Phase
			planned  bool
		}{
			{"at step", phase.Step, "", true},
			{"held from step", phase.Held, phase.Step, true},
			{"at testing", phase.Testing, "", false},
			{"held from testing", phase.Held, phase.Testing, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				pool := migratedPool(t)
				var put func(*testing.T, *pgxpool.Pool, string)
				if c.planned {
					put = func(t *testing.T, pool *pgxpool.Pool, key string) {
						runAtCheckerStep(t, pool, key, 1)
					}
				}
				var hold *record.Hold
				if c.heldFrom != "" {
					hold = &record.Hold{From: c.heldFrom}
				}
				member := promoteMemberOfTasks(t, pool, c.at, hold, put, roles...)
				// effects omits task-less phase starts, which this case must count too.
				startsByRole := make(map[claim.Role][]record.SuperviseRequest, len(roles))
				for _, start := range memberStartRequests(t, pool, member) {
					startsByRole[start.Role] = append(startsByRole[start.Role], start)
				}
				for _, role := range roles {
					starts := startsByRole[role]
					work := c.at == phase.Step && c.planned && role == checker ||
						c.at == phase.Testing && role == claim.RoleTester
					at := phase.Phase("")
					if work {
						at = c.at
					}
					if len(starts) != 1 || starts[0].Phase != at || (starts[0].Task != "") != work {
						t.Errorf("the promotion's starts of %s's %s = %+v, want one at %q with work %t", member, role, starts, at, work)
					}
				}
			})
		}
		if !slices.Equal(claim.Roles, before) {
			t.Errorf("claim.Roles = %v after the promotion, want %v unchanged", claim.Roles, before)
		}
	})

	t.Run("the silent list names the checker", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		admission.UseWorkerSilence(silenceBound, backgroundBound)
		registerController(t, pool)
		const key = "LEGION-720"
		runAtCheckerStep(t, pool, key, 1)
		working := seedQuietRoot(t, pool, key, "A", phase.Step)
		silentStep := fixedNow.Add(-2 * time.Hour)
		steppedAt(t, pool, putWorkerClaim(t, pool, key, key, checker, working.Generation, supervise.StateReady), silentStep)

		tick(t, pool, admission, "tick-1")

		silent := tickNotice(t, pool).Silent
		if len(silent) != 1 || silent[0].Issue != key || silent[0].Role != checker || !silent[0].LastStep.Equal(silentStep) {
			t.Fatalf("the tick names %#v as silent, want %s's checker, last stepped at %s: the role that runs the issue's step", silent, key, silentStep)
		}
	})

	t.Run("the entry repair sends the checker its entry's work", func(t *testing.T) {
		pool := migratedPool(t)
		const root, key = "LEGION-740", "LEGION-741"
		runAtCheckerStep(t, pool, key, 1)
		seedTreeAndMember(t, pool, root, key, phase.Step, 1, false)
		takeSlot(t, pool, key)
		project, err := claim.ProjectToken(testProject)
		if err != nil {
			t.Fatal(err)
		}
		token, err := claim.NewToken(project, key, checker)
		if err != nil {
			t.Fatal(err)
		}
		seedStandingEntry(t, pool, record.PhaseRow{Issue: key, Role: checker, Claim: token}, seededEntry, seededEntryTask(key), fixedNow)

		tick(t, pool, quietChecker(t, 1), "converge-pass-1")

		starts := convergeStarts(t, pool, key)
		if want := (convergeStart{role: checker, task: seededEntryTask(key), entry: seededEntry}); len(starts) != 1 ||
			(convergeStart{role: starts[0].role, task: starts[0].task, entry: starts[0].entry}) != want {
			t.Fatalf("the start rows of %s = %+v, want the one start of its checker carrying the work of entry %d: the checker holds no claim, so it was given nothing", key, starts, seededEntry)
		}
	})

	t.Run("the stalled text gives the checker the turn", func(t *testing.T) {
		members := []record.Issue{
			standing(record.Issue{Key: "LEGION-730", Phase: phase.Step}, true),
			standing(record.Issue{Key: "LEGION-731", Phase: phase.Held, Hold: &record.Hold{From: phase.Step}}, true),
			standing(record.Issue{Key: "LEGION-732", Phase: phase.Testing}, false),
		}
		reason := stalledTreeReason("LEGION-730", record.TreeQuiet{Quiet: 3 * time.Hour}, members, nil)
		for _, want := range []string{
			"\nLEGION-730 is in step. The checker has the turn. ",
			"\nLEGION-731 is in held. The checker has the turn. ",
			"\nLEGION-732 is in testing. The tester has the turn. ",
		} {
			if !strings.Contains(reason, want) {
				t.Errorf("the stalled-tree notice is\n%s\nwant it to hold %q", reason, want)
			}
		}
	})
}

// The notice gives the turn to every running role, including one from a different task's phase.
func TestTheStalledTextGivesTheTurnToTheRoleOfEachRunningStep(t *testing.T) {
	t.Parallel()
	ofTasks := func(issue record.Issue, rows ...pods.RunningRow) record.Issue {
		issue.Running = record.RunningOf(record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, true, rows)
		return issue
	}
	heldFrom := func(p phase.Phase) *record.Hold { return &record.Hold{From: p, Reason: record.HoldEscalated} }
	members := []record.Issue{
		ofTasks(record.Issue{Key: "LEGION-733", Phase: phase.Implementing},
			pods.RunningRow{Task: "a", Kind: record.PlaceStep, Position: 1, Role: string(claim.RoleImplementer), At: 1},
			pods.RunningRow{Task: "b", Kind: record.PlaceStep, Position: 2, Role: string(checker), At: 2}),
		ofTasks(record.Issue{Key: "LEGION-734", Phase: phase.Held, Hold: heldFrom(phase.Implementing)},
			pods.RunningRow{Task: "a", Held: true, Kind: record.PlaceStep, Position: 2, Role: string(claim.RoleTester), At: 2}),
		ofTasks(record.Issue{Key: "LEGION-735", Phase: phase.Held, Hold: heldFrom(phase.Testing)}),
		ofTasks(record.Issue{Key: "LEGION-736", Phase: phase.Admitted}),
	}
	reason := stalledTreeReason("LEGION-733", record.TreeQuiet{Quiet: 3 * time.Hour}, members, nil)
	for _, want := range []string{
		"\nLEGION-733 is in implementing. The implementer has the turn. The checker has the turn. The record holds no pull request.",
		"\nLEGION-734 is in held. The tester has the turn. The record holds no pull request.",
		"\nLEGION-735 is in held. No role works this phase. The record holds no pull request.",
		"\nLEGION-736 is in admitted. No role works this phase. The record holds no pull request.",
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("the stalled-tree notice is\n%s\nwant it to hold %q", reason, want)
		}
	}
}
