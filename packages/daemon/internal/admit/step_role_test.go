package admit

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// checker is a role the deployment defines: no phase of Legion's is its, so a step of it runs as
// the phase step, and the plan rows name it as the role of the issue's running step
// (record.Issue.Running).
const checker claim.Role = "checker"

// runAtCheckerStep writes key's plan `implementer checker` at generation, its task a running at
// step 2, so the role the store reads with key is the checker wherever key stands at step or is
// held from it.
func runAtCheckerStep(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		project, err := claim.ProjectToken(testProject)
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
		for _, put := range []error{
			records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps),
			records.MoveTask(ctx, tx, key, generation, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning),
		} {
			if put != nil {
				t.Fatalf("seed the checker's step of %s: %v", key, put)
			}
		}
	})
}

// standInFinishingTree moves key, a member of the finishing tree (seedFinishingTree), to stand at
// step, or held from it, with the checker running its step.
func standInFinishingTree(t *testing.T, pool *pgxpool.Pool, key string, held bool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		member, err := records.Issue(ctx, tx, key)
		if err != nil || member == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		member.Phase, member.Hold, member.Status, member.DispatchStatus = phase.Step, nil, "in_progress", "in_progress"
		if held {
			member.Phase, member.Hold = phase.Held, &record.Hold{From: phase.Step}
		}
		if err := records.PutIssue(ctx, tx, *member); err != nil {
			t.Fatalf("put %s at step: %v", key, err)
		}
	})
	runAtCheckerStep(t, pool, key, 1)
}

// standing is issue with the running steps a read of its plan rows gives it (record.RunningOf):
// the checker's step 2 of task a where atChecker, and otherwise the one step of the task default
// of a run with no plan rows, at the phase the issue works.
func standing(issue record.Issue, atChecker bool) record.Issue {
	if atChecker {
		issue.Running = record.RunningOf(issue, true, []pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 2, Role: string(checker), At: 2}})
		return issue
	}
	issue.Running = record.RunningOf(issue, false, nil)
	return issue
}

// The admission reads the role that works an issue with the issue (record.Issue.Running, through
// workflow.OpenStepsOf and workflow.PromotedOwners or step by step), so at step it is the role of
// the running step, which no phase of Legion's names (phase.RoleFor answers none for step):
//   - a re-admission's promotion (startMidPhaseMembers) starts the checker of a member at step
//     with its phase's work;
//   - a promotion brings back every stored claim (record.Store.IssueClaims), including a checker
//     held from step or no longer working the member's current phase, beside Legion's own roles;
//     only the worker of an open step receives that step's work;
//   - the tick's silent list (silentWorkers, through phaseWorkersOf) names a silent checker of an
//     issue at step, and the entry repair (owedEntryRoles, through the same selection) sends the
//     checker of a slotted issue at step the work of the entry its phases row names;
//   - the stalled-tree notice (TreeStalledNotice) gives the checker the turn of a member at step
//     and of one held from it, as it gives the tester the turn of a member at testing.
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
		if got := issue(t, pool, atStep); got.Phase != phase.Step || got.WorkerAt(phase.Step) != checker {
			t.Fatalf("%s after the promotion = %s with the %q step running, want step with checker", atStep, got.Phase, got.WorkerAt(phase.Step))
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
			{"at step with no plan rows", phase.Step, "", false},
		} {
			t.Run(c.name, func(t *testing.T) {
				pool := migratedPool(t)
				member := promoteMemberOfTasks(t, pool, func(t *testing.T, pool *pgxpool.Pool, key string) {
					inTx(t, pool, func(tx pgx.Tx) {
						ctx, records := context.Background(), record.NewStore()
						issue, err := records.Issue(ctx, tx, key)
						if err != nil || issue == nil {
							t.Fatalf("read %s: %v", key, err)
						}
						issue.Phase = c.at
						if c.heldFrom != "" {
							issue.Hold = &record.Hold{From: c.heldFrom}
						}
						if err := records.PutIssue(ctx, tx, *issue); err != nil {
							t.Fatalf("put %s at %s: %v", key, c.at, err)
						}
					})
					if c.planned {
						runAtCheckerStep(t, pool, key, 1)
					}
				}, roles...)
				// effects omits task-less phase starts, which this case must count too.
				startsByRole := make(map[claim.Role][]record.SuperviseRequest, len(roles))
				for _, start := range memberStartRequests(t, pool, member) {
					startsByRole[start.Role] = append(startsByRole[start.Role], start)
				}
				for _, role := range roles {
					starts := startsByRole[role]
					work := c.at == phase.Step && c.planned && role == checker ||
						c.at == phase.Testing && role == claim.RoleTester
					if len(starts) != 1 || starts[0].Phase != c.at || (starts[0].Task != "") != work {
						t.Errorf("the promotion's starts of %s's %s = %+v, want one at %s with work %t", member, role, starts, c.at, work)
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
		working := seedQuietRoot(t, pool, key, "A", phase.Step)
		runAtCheckerStep(t, pool, key, working.Generation)
		silentStep := fixedNow.Add(-2 * time.Hour)
		steppedAt(t, pool, putWorkerClaim(t, pool, key, key, checker, working.Generation, supervise.StateReady, ""), silentStep)

		tick(t, pool, admission, "tick-1")

		silent := tickNotice(t, pool).Silent
		if len(silent) != 1 || silent[0].Issue != key || silent[0].Role != checker || !silent[0].LastStep.Equal(silentStep) {
			t.Fatalf("the tick names %#v as silent, want %s's checker, last stepped at %s: the role that runs the issue's step", silent, key, silentStep)
		}
	})

	t.Run("the entry repair sends the checker its entry's work", func(t *testing.T) {
		pool := migratedPool(t)
		const root, key = "LEGION-740", "LEGION-741"
		seedTreeAndMember(t, pool, root, key, phase.Step, 1, false)
		takeSlot(t, pool, key)
		runAtCheckerStep(t, pool, key, 1)
		project, err := claim.ProjectToken(testProject)
		if err != nil {
			t.Fatal(err)
		}
		token, err := claim.NewToken(project, key, checker)
		if err != nil {
			t.Fatal(err)
		}
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: key, Role: checker, Claim: token,
				Entry: seededEntry, EntryTask: seededEntryTask(key), EntryRaisedAt: fixedNow}); err != nil {
				t.Fatalf("record the checker's phases row of %s: %v", key, err)
			}
		})

		tick(t, pool, quiet(t, 1), "converge-pass-1")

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
		notice := TreeStalledNotice("LEGION-730", record.TreeQuiet{Quiet: 3 * time.Hour}, members, nil, nil)
		want := []texts.TreeMember{
			{Key: "LEGION-730", Phase: phase.Step, Turns: []claim.Role{checker}},
			{Key: "LEGION-731", Phase: phase.Held, Turns: []claim.Role{checker}},
			{Key: "LEGION-732", Phase: phase.Testing, Turns: []claim.Role{claim.RoleTester}},
		}
		if !reflect.DeepEqual(notice.Members, want) {
			t.Errorf("the stalled-tree members = %+v, want %+v", notice.Members, want)
		}
	})
}

// The stalled-tree notice gives the turn to the role of each running step of a member, of every
// task of it and not only of the task at the phase it stands in, each role once, in task id order:
// LEGION-733, in implementing with task a at the implementer's step 1 and task b at the checker's
// step 2, names the implementer and then the checker. The role of the step a stop ended comes after
// them: LEGION-734, held from implementing for its stopped task b while task a is held at the
// tester's step 2, names the tester and then the implementer, the role of b's step. A member with
// no running step names the role of the step a stop ended, or no role, as before: LEGION-735, held
// from testing for its stopped task, names the tester, and LEGION-736, at admitted, names none.
//
// Reading only roles at the member's current phase loses the checker's turn on LEGION-733
// and the tester's on LEGION-734. Each recorded pull request must survive the same projection.
func TestTheStalledTextGivesTheTurnToTheRoleOfEachRunningStep(t *testing.T) {
	t.Parallel()
	ofTasks := func(issue record.Issue, rows ...pods.RunningRow) record.Issue {
		issue.Running = record.RunningOf(issue, true, rows)
		return issue
	}
	stoppedFrom := func(p phase.Phase) *record.Hold { return &record.Hold{From: p, Reason: record.HoldTaskStopped} }
	members := []record.Issue{
		ofTasks(record.Issue{Key: "LEGION-733", Phase: phase.Implementing},
			pods.RunningRow{Task: "a", Kind: record.PlaceStep, Position: 1, Role: string(claim.RoleImplementer), At: 1},
			pods.RunningRow{Task: "b", Kind: record.PlaceStep, Position: 2, Role: string(checker), At: 2}),
		ofTasks(record.Issue{Key: "LEGION-734", Phase: phase.Held, Hold: stoppedFrom(phase.Implementing)},
			pods.RunningRow{Task: "a", Held: true, Kind: record.PlaceStep, Position: 2, Role: string(claim.RoleTester), At: 2}),
		ofTasks(record.Issue{Key: "LEGION-735", Phase: phase.Held, Hold: stoppedFrom(phase.Testing)}),
		ofTasks(record.Issue{Key: "LEGION-736", Phase: phase.Admitted}),
	}
	stopped := map[string]claim.Role{"LEGION-734": claim.RoleImplementer, "LEGION-735": claim.RoleTester}
	requests := map[string][]record.PullRequest{
		"LEGION-733": {
			{Repo: "acme/widgets", Number: 42, State: record.PullRequestOpen},
			{Repo: "acme/gadgets", Number: 17, State: record.PullRequestMerged},
		},
	}
	notice := TreeStalledNotice("LEGION-733", record.TreeQuiet{Quiet: 3 * time.Hour}, members, requests, stopped)
	want := []texts.TreeMember{
		{Key: "LEGION-733", Phase: phase.Implementing, Turns: []claim.Role{claim.RoleImplementer, checker},
			PullRequests: []texts.TreePullRequest{{PullRequest: "acme/widgets#42", State: "open"}, {PullRequest: "acme/gadgets#17", State: "merged"}}},
		{Key: "LEGION-734", Phase: phase.Held, Turns: []claim.Role{claim.RoleTester, claim.RoleImplementer}},
		{Key: "LEGION-735", Phase: phase.Held, Turns: []claim.Role{claim.RoleTester}},
		{Key: "LEGION-736", Phase: phase.Admitted},
	}
	if !reflect.DeepEqual(notice.Members, want) {
		t.Errorf("the stalled-tree members = %+v, want %+v", notice.Members, want)
	}
}
