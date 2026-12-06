package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Each reader of the workflow that decides what a held or a stopped task's work does decides it on
// the task the decision is about, never on the phase another task keeps the issue standing in, nor on
// the first step of a role in task id order: task a held or stopped at its retro, its merge, its
// acceptance or a working step, beside task b at the same phase, at its retro or at a working step of
// the same role or of another.
//
//   - The stranded report reads every step the claim works (strandedStep): each running step of its
//     role whose own phases row names it, each judged by record.Issue.HoldsStep, so a failed
//     implementer whose start of b's retro is queued beside a held at its implementer's or its
//     tester's step is no stranded claim, and neither is one given b's retro's entry whose start of
//     a's step, of an older entry, is queued at a's phase, since that start wakes the same claim;
//     one with no start queued at either step's phase is stranded; and so is a stopped step of the
//     run whatever the issue's own hold, so a's failed tester stopped beside b's implementer is
//     stranded.
//   - A settlement wakes the owner of an acceptance no hold holds, of its own task's pull request
//     (taskAtAcceptance, record.Issue.TaskWorksAt) and of a pull request that reaches the whole
//     issue (issueAtAcceptance), whatever hold of another phase the issue stands in.
//   - The restart of a failed owner reads the task that stands at its acceptance by the task rule, on
//     that task's copy, and the run's stopped tasks (restartFailedOwner, ownersAcceptanceOf,
//     stoppedAtAcceptance): a's owner starts again while b works its implementer's step, and not
//     once a's acceptance is stopped. So do the owner-step owed (owedOwnersStep), the forget of whom
//     it reached at the owner's failure (forgetOwnerTold) and the boot's repair of a failed owner
//     (ownersAcceptanceRepair): a's acceptance beside b's implementer's step is owed, forgotten and
//     repaired as the acceptance of a plan of one task is.
//   - A failure of the claim, and the operator's restart of it, reach the claim's own step, the task
//     whose work it holds (intake.ClaimFailed.Task, intake.RestartPhase.Task, scopeOfRoleOn), not a
//     held at the role's first step: b is held by its own claim's failure, and the restart of b's
//     claim leaves a held.
//   - A person's todo on a root releases the held task and starts the stopped one of a plan whose
//     other task keeps the root standing in its retro or its merge (dispatchIssue).
//   - A merge-forward message of a stopped task's pull request is judged on that task's own copy and
//     ends undelivered (lateMergeForwardView, leftMergeForwardAt).
//   - The worker a merge forward holds at step is the pull request's task's own (heldWorker,
//     record.Issue.WorkerOf over record.PullRequest.Task), held or not, never another task's step
//     before it in task id order, and of a run with no plan rows the role of its phase.
//
// b's own work goes on in each; and in a plan of one task, or a run with no plan rows, the one task
// stands where the issue does, so each reader's decision on that task is its decision on the issue
// (the rows that name those cases).
//
// The fault it catches is each of those readers judging a held or stopped task on the issue's
// standing or on the role's first step (its controls: each site reading the issue's own hold or
// phase, or the first step of the role in task id order, in place of the task its decision is
// about, under which the rows that name a's hold or stop beside b's step at another phase, of
// another role or on the claim b's work holds, fail).
func TestEachReaderOfAHeldOrStoppedTaskJudgesTheTaskItsDecisionIsAbout(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	t.Run("the stranded report reads every step the claim works", func(t *testing.T) {
		t.Parallel()
		retro := func(task string, held bool) pods.RunningRow {
			return pods.RunningRow{Task: task, Held: held, Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), At: 1, Agent: "impl-" + task}
		}
		step := func(task string, role claim.Role, position int, held bool) pods.RunningRow {
			return pods.RunningRow{Task: task, Held: held, Kind: record.PlaceStep, Position: position, Role: string(role), At: position,
				Agent: string(role) + "-" + task}
		}
		standing := func(at phase.Phase, hold *record.Hold, rows ...pods.RunningRow) record.Issue {
			issue := strandedIssue(key, key, at)
			issue.Hold = hold
			issue.Running = record.RunningOf(issue, true, rows)
			return issue
		}
		steps := func(task string) []record.PlanStep {
			return []record.PlanStep{{Issue: key, Task: task, Position: 1, Role: string(claim.RoleImplementer)},
				{Issue: key, Task: task, Position: 2, Role: string(claim.RoleTester)}}
		}
		stoppedBeside := &record.StoredPlan{
			Tasks: []record.PlanTask{{Issue: key, Task: "a", State: record.TaskStopped, Place: stepPlace(2)},
				{Issue: key, Task: "b", State: record.TaskRunning, Place: stepPlace(1)}},
			Steps: map[string][]record.PlanStep{"a": steps("a"), "b": steps("b")},
		}
		// twoTasks is the plan of a and b, a held at its implementer's step or at its retro, b
		// running its retro.
		twoTasks := func(a record.TaskPlace) *record.StoredPlan {
			return &record.StoredPlan{
				Tasks: []record.PlanTask{{Issue: key, Task: "a", State: record.TaskHeld, Place: a},
					{Issue: key, Task: "b", State: record.TaskRunning, Place: atRetro}},
				Steps: map[string][]record.PlanStep{"a": steps("a"), "b": steps("b")},
			}
		}
		implementer := strandedClaim(t, key, key, claim.RoleImplementer, supervise.StateFailed)
		pendingB := implementer
		pendingB.Pending = &supervise.Delivery{PlanTask: "b", Phase: phase.Retro}
		givenB := implementer
		givenB.GivenEntry = 2
		tester := strandedClaim(t, key, key, claim.RoleTester, supervise.StateFailed)
		retroOfB := []record.QueuedSupervise{{ID: 7, Request: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Retro, PlanTask: "b"}}}
		// rowsOfB are the implementer's rows of a's step, on entry 1, and of b's retro, on entry 2.
		rowsOfB := []record.PhaseRow{{Issue: key, Role: claim.RoleImplementer, Entry: 1, StepTask: "a", StepPlace: 1},
			{Issue: key, Role: claim.RoleImplementer, Entry: 2, StepTask: "b"}}
		stoppedAtRetro := &record.StoredPlan{
			Tasks: []record.PlanTask{{Issue: key, Task: "a", State: record.TaskStopped, Place: atRetro},
				{Issue: key, Task: "b", State: record.TaskRunning, Place: atRetro}},
			Steps: map[string][]record.PlanStep{"a": steps("a"), "b": steps("b")},
		}
		// bothRun is the plan of a at its implementer's step and b at its retro, both running, and
		// startOfA the start of a's implementer's step on the entry of a's row, 1, below the entry of
		// b's row the claim was given, as the entry repair queues one.
		bothRun := &record.StoredPlan{
			Tasks: []record.PlanTask{{Issue: key, Task: "a", State: record.TaskRunning, Place: stepPlace(1)},
				{Issue: key, Task: "b", State: record.TaskRunning, Place: atRetro}},
			Steps: map[string][]record.PlanStep{"a": steps("a"), "b": steps("b")},
		}
		startOfA := []record.QueuedSupervise{{ID: 8, Request: record.SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Implementing,
			PlanTask: "a", Entry: 1}}}
		for _, tc := range []struct {
			name   string
			issue  record.Issue
			plan   *record.StoredPlan
			claim  supervise.Claim
			rows   []record.PhaseRow
			queued []record.QueuedSupervise
			want   bool
		}{
			{"a held at its implementer's step beside b at its retro, the claim given b's retro's entry: the start of b's retro wakes it",
				standing(phase.Held, &record.Hold{From: phase.Implementing}, step("a", claim.RoleImplementer, 1, true), retro("b", false)),
				twoTasks(stepPlace(1)), givenB, rowsOfB, retroOfB, false},
			{"a held at its implementer's step beside b at its retro, the claim's pending task b's: the start of b's retro wakes it",
				standing(phase.Held, &record.Hold{From: phase.Implementing}, step("a", claim.RoleImplementer, 1, true), retro("b", false)),
				twoTasks(stepPlace(1)), pendingB, nil, retroOfB, false},
			{"a held at its tester's step beside b at its retro: the start of b's retro wakes the implementer",
				standing(phase.Held, &record.Hold{From: phase.Testing}, step("a", claim.RoleTester, 2, true), retro("b", false)),
				nil, implementer, nil, retroOfB, false},
			{"a held at its retro beside b at its retro, the claim given b's retro's entry: the start of b's retro wakes the implementer",
				standing(phase.Retro, nil, retro("a", true), retro("b", false)), twoTasks(atRetro), givenB, rowsOfB, retroOfB, false},
			{"a stopped at its tester's step beside b at its implementer's step: its failed tester is stranded",
				standing(phase.Implementing, nil, step("b", claim.RoleImplementer, 1, false)), stoppedBeside, tester, nil, nil, true},
			{"b's own: a stopped at its retro beside b at its retro, the claim given b's retro's entry, the start of b's retro wakes the implementer",
				standing(phase.Retro, nil, retro("b", false)), stoppedAtRetro, givenB, rowsOfB, retroOfB, false},
			{"a at its implementer's step beside b at its retro, the claim given b's retro's entry, the start of a's step of an older entry queued: it wakes the implementer",
				standing(phase.Implementing, nil, step("a", claim.RoleImplementer, 1, false), retro("b", false)), bothRun, givenB, rowsOfB, startOfA, false},
			{"a at its implementer's step beside b at its retro, the claim given b's retro's entry, no start queued at either step's phase: the implementer is stranded",
				standing(phase.Implementing, nil, step("a", claim.RoleImplementer, 1, false), retro("b", false)), bothRun, givenB, rowsOfB, nil, true},
			{"a plan of one task held at its tester's step: its failed tester is stranded",
				standing(phase.Held, &record.Hold{From: phase.Testing}, step("a", claim.RoleTester, 2, true)), nil, tester, nil, nil, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				s := &strandedStore{issues: []record.Issue{tc.issue}, slots: slotsOf(key), claims: map[claim.Token]supervise.Claim{tc.claim.Token: tc.claim},
					queued: map[claim.Token][]record.QueuedSupervise{tc.claim.Token: tc.queued}, plans: map[string]*record.StoredPlan{key: tc.plan},
					phases: map[string][]record.PhaseRow{key: tc.rows}}
				got, err := Stranded(t.Context(), nil, s, "LEGION", nil, []supervise.Claim{tc.claim}, nil, strandedNow)
				if err != nil {
					t.Fatalf("Stranded: %v", err)
				}
				if stranded := len(got) == 1; stranded != tc.want {
					t.Fatalf("the failed %s of %s standing in %s (hold %+v) with the running steps %+v is stranded %t, want %t",
						tc.claim.Role, key, tc.issue.Phase, tc.issue.Hold, tc.issue.Running, stranded, tc.want)
				}
			})
		}
	})

	t.Run("a settlement wakes the owner of an acceptance no hold holds", func(t *testing.T) {
		t.Parallel()
		accepts := func(task string, held bool) pods.RunningRow {
			return pods.RunningRow{Task: task, Held: held, Kind: record.PlaceStep, Position: 2, Role: "acceptance", Key: "owner", At: 2}
		}
		implements := func(task string, held bool) pods.RunningRow {
			return pods.RunningRow{Task: task, Held: held, Kind: record.PlaceStep, Position: 1, Role: string(claim.RoleImplementer), At: 1, Agent: "impl-" + task}
		}
		standing := func(at phase.Phase, hold *record.Hold, rows ...pods.RunningRow) record.Issue {
			issue := strandedIssue(key, key, at)
			issue.Hold = hold
			issue.Running = record.RunningOf(issue, true, rows)
			return issue
		}
		// heldFromImplementing is the issue held from implementing for b's held step while a's
		// acceptance runs: the rule's own case, a hold from another phase, which holds no step of
		// accepting (record.Issue.HoldsStep).
		heldFromImplementing := standing(phase.Held, &record.Hold{From: phase.Implementing}, accepts("a", false), implements("b", true))
		for _, tc := range []struct {
			name  string
			issue record.Issue
			task  string
			want  []claim.Role
		}{
			{"a's acceptance beside b held at its implementer's step: a's pull request wakes a's owner", heldFromImplementing, "a",
				[]claim.Role{claim.RoleArchitect}},
			{"a's acceptance beside b held at its implementer's step: a pull request of no one task wakes a's owner", heldFromImplementing, "",
				[]claim.Role{claim.RoleArchitect}},
			{"a held at its acceptance beside b at its implementer's step: a's pull request wakes nobody",
				standing(phase.Implementing, nil, accepts("a", true), implements("b", false)), "a", nil},
			{"a stopped at its acceptance beside b at its implementer's step: a's pull request wakes nobody",
				standing(phase.Implementing, nil, implements("b", false)), "a", nil},
			{"b's own: a held at its acceptance beside b at its implementer's step: b's pull request wakes b's implementer",
				standing(phase.Implementing, nil, accepts("a", true), implements("b", false)), "b", []claim.Role{claim.RoleImplementer}},
			{"a plan of one task at its acceptance wakes its owner", standing(phase.Accepting, nil, accepts("a", false)), "",
				[]claim.Role{claim.RoleArchitect}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var got []claim.Role
				if task, named := record.TaskOf(tc.task); named {
					got = settlementWakeRoles(tc.issue, tc.issue, task)
				} else {
					got = settlementWakeRolesOfIssue(tc.issue, tc.issue)
				}
				if !slices.Equal(got, tc.want) {
					t.Fatalf("a settlement of task %q's pull request of %s standing in %s (hold %+v) with the running steps %+v wakes %v, want %v",
						tc.task, key, tc.issue.Phase, tc.issue.Hold, tc.issue.Running, got, tc.want)
				}
			})
		}
	})

	t.Run("the restart of a failed owner reads the task at its acceptance", func(t *testing.T) {
		t.Parallel()
		accepting := func(id string, place record.TaskPlace) planTask {
			return planTask{id: id, steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{claim.Agent("impl-" + id), ""},
				state: record.TaskRunning, place: place}
		}
		for _, tc := range []struct {
			name    string
			tasks   []planTask
			stopped string
			held    string
			at      phase.Phase
			hold    *record.Hold
			want    ownerRestart
		}{
			{"a at its acceptance beside b at its implementer's step: a's owner starts again",
				[]planTask{accepting("a", stepPlace(2)), accepting("b", stepPlace(1))}, "", "", phase.Implementing, nil, ownerRestarted},
			{"a stopped at its acceptance beside b at its implementer's step: nothing starts a's owner",
				[]planTask{accepting("a", stepPlace(2)), accepting("b", stepPlace(1))}, "a", "", phase.Implementing, nil, ownerStopped},
			{"a held at its acceptance beside b at its implementer's step: a's owner waits for the hold's retry",
				[]planTask{accepting("a", stepPlace(2)), accepting("b", stepPlace(1))}, "", "a", phase.Implementing, nil, ownerElsewhere},
			{"b's own: b at its acceptance beside a held at its implementer's step: b's owner starts again",
				[]planTask{accepting("a", stepPlace(1)), accepting("b", stepPlace(2))}, "", "a", phase.Accepting, nil, ownerRestarted},
			{"a plan of one task at its acceptance: its owner starts again",
				[]planTask{accepting("a", stepPlace(2))}, "", "", phase.Accepting, nil, ownerRestarted},
			{"a plan of one task stopped at its acceptance: nothing starts its owner",
				[]planTask{accepting("a", stepPlace(2))}, "a", "", phase.Held, &record.Hold{From: phase.Accepting, Reason: record.HoldTaskStopped}, ownerStopped},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := returnEngine()
				root := standingRoot(t, pool, tc.at, tc.hold)
				seedTasks(t, pool, root.Key, root.Generation, tc.tasks...)
				holdOrStop(t, pool, root, tc.held, tc.stopped)
				var got ownerRestart
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					issue, err := engine.store.Issue(ctx, tx, root.Key)
					if err != nil {
						return err
					}
					got, err = engine.restartFailedOwner(ctx, tx, *issue)
					return err
				})
				if got != tc.want {
					t.Fatalf("the restart of %s's failed owner = %d, want %d (restarted %d, stopped %d, elsewhere %d)",
						root.Key, got, tc.want, ownerRestarted, ownerStopped, ownerElsewhere)
				}
			})
		}
	})

	t.Run("the acceptance of a task beside another task's step is owed, forgotten and repaired", func(t *testing.T) {
		t.Parallel()
		accepting := func(id string, place record.TaskPlace) planTask {
			return planTask{id: id, steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{claim.Agent("impl-" + id), ""},
				state: record.TaskRunning, place: place}
		}
		place := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}
		for _, tc := range []struct {
			name  string
			tasks []planTask
			at    phase.Phase
		}{
			{"a at its acceptance beside b at its implementer's step", []planTask{accepting("a", stepPlace(2)), accepting("b", stepPlace(1))}, phase.Implementing},
			{"a plan of one task at its acceptance", []planTask{accepting("a", stepPlace(2))}, phase.Accepting},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := returnEngine()
				root := standingRoot(t, pool, tc.at, nil)
				seedTasks(t, pool, root.Key, root.Generation, tc.tasks...)
				onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.startStandingStep(ctx, tx, s)
				})

				// The owner-step owed (owedOwnersStep).
				var owed owedStep
				var isOwed bool
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					issue, err := engine.store.Issue(ctx, tx, root.Key)
					if err != nil {
						return err
					}
					owed, isOwed, err = engine.owedOwnersStep(ctx, tx, *issue)
					return err
				})
				if !isOwed || owed.step.place != place {
					t.Errorf("the owner-step owed of %s = %+v (owed %t), want a's acceptance %+v", root.Key, owed.step.place, isOwed, place)
				}

				// The forget of whom its owner-step reached (forgetOwnerTold).
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					start, err := engine.store.StepStarts(ctx, tx, root.Key, place)
					if err != nil {
						return err
					}
					if err := engine.store.MarkOwnerStepTold(ctx, tx, root.Key, stepRun(place, start.Starts), record.OwnerTold{Launch: 1, Session: "ses-owner"}); err != nil {
						return err
					}
					issue, err := engine.store.Issue(ctx, tx, root.Key)
					if err != nil {
						return err
					}
					return engine.forgetOwnerTold(ctx, tx, *issue)
				})
				var told record.OwnerTold
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					told, err = engine.store.OwnerStepTold(ctx, tx, root.Key, place)
					return err
				})
				if told != (record.OwnerTold{}) {
					t.Errorf("a's acceptance after the owner's failure is told to %+v, want nobody: the failure forgets it", told)
				}

				// The boot's repair of a failed owner (ownersAcceptanceRepair).
				seedIssuesArchitect(t, pool, root.Key, supervise.StateFailed, "")
				before := len(architectStartsOf(t, pool, root.Key))
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.ownersAcceptanceRepair(ctx, tx)
				})
				if got := len(architectStartsOf(t, pool, root.Key)) - before; got != 1 {
					t.Errorf("the boot's repair queued %d starts of %s's failed owner, want one: a's acceptance waits on it", got, root.Key)
				}
			})
		}
	})

	t.Run("a failure of the claim and its restart reach the claim's own step", func(t *testing.T) {
		t.Parallel()
		ofB := func(fact intake.ClaimFailed) intake.ClaimFailed {
			fact.Task = "b"
			return fact
		}
		for _, tc := range []struct {
			name string
			// a and b are where tasks a and b stand, both implementer's places; one alone where b is
			// the zero place.
			a, b    record.TaskPlace
			stopped string
			held    string
			at      phase.Phase
			hold    *record.Hold
			fact    intake.Fact
			// wantA and wantB are the states tasks a and b stand in after the fact.
			wantA, wantB record.TaskState
		}{
			{"the failure of the claim of b's retro beside a held at its retro holds b", atRetro, atRetro, "", "a", phase.Retro, nil,
				ofB(failedClaim(key, claim.RoleImplementer)), record.TaskHeld, record.TaskHeld},
			{"the failure of the claim of b's retro beside a held at its implementer's step holds b", stepPlace(1), atRetro, "", "a",
				phase.Held, &record.Hold{From: phase.Implementing}, ofB(failedClaim(key, claim.RoleImplementer)), record.TaskHeld, record.TaskHeld},
			{"b's own: the failure of the claim of b's retro beside a stopped at its retro holds b", atRetro, atRetro, "a", "", phase.Retro, nil,
				ofB(failedClaim(key, claim.RoleImplementer)), record.TaskStopped, record.TaskHeld},
			{"the operator's restart of the claim of b's retro beside a held at its retro leaves a held", atRetro, atRetro, "", "a", phase.Retro, nil,
				intake.RestartPhase{Issue: key, Role: claim.RoleImplementer, Task: "b"}, record.TaskHeld, record.TaskRunning},
			{"a plan of one task: a failure that names no task holds it", atRetro, record.TaskPlace{}, "", "", phase.Retro, nil,
				failedClaim(key, claim.RoleImplementer), record.TaskHeld, ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := returnEngine()
				root := standingRoot(t, pool, tc.at, tc.hold)
				if tc.b == (record.TaskPlace{}) {
					seedTasks(t, pool, root.Key, root.Generation,
						planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: tc.a})
				} else {
					seedMergingPair(t, pool, root, tc.a, tc.b, true)
				}
				holdOrStop(t, pool, root, tc.held, tc.stopped)

				mustTake(t, "the fact", applyFacts(t, pool, engine)("fact", tc.fact))

				tasks := tasksOf(t, pool, engine, root.Key)
				if got := tasks["a"].State; got != tc.wantA {
					t.Errorf("task a after the fact is %s, want %s", got, tc.wantA)
				}
				if got := tasks["b"].State; got != tc.wantB {
					t.Errorf("task b after the fact is %s, want %s", got, tc.wantB)
				}
			})
		}
	})

	t.Run("a todo on the root releases its held task and starts its stopped one", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			place   record.TaskPlace
			two     bool
			stopped string
			held    string
			at      phase.Phase
			hold    *record.Hold
			wantA   record.TaskState
			wantB   record.TaskState
			// wantAt is where task a stands after the todo.
			wantAt record.TaskPlace
		}{
			{"a held at its retro beside b at its retro is released", atRetro, true, "", "a", phase.Retro, nil,
				record.TaskRunning, record.TaskRunning, atRetro},
			{"a stopped at its merge beside b at its merge starts again at its first step", atMerge, true, "a", "", phase.Merging, nil,
				record.TaskRunning, record.TaskRunning, stepPlace(1)},
			{"a plan of one task held at its retro is released", atRetro, false, "", "a", phase.Held, &record.Hold{From: phase.Retro},
				record.TaskRunning, "", atRetro},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := returnEngine()
				root := standingRoot(t, pool, tc.at, tc.hold)
				if tc.two {
					seedMergingPair(t, pool, root, tc.place, tc.place, true)
				} else {
					seedTasks(t, pool, root.Key, root.Generation,
						planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: tc.place})
				}
				holdOrStop(t, pool, root, tc.held, tc.stopped)

				mustTake(t, "the person's todo", applyFacts(t, pool, engine)("todo", personsTodo(root.Key)))

				tasks := tasksOf(t, pool, engine, root.Key)
				if got := tasks["a"]; got.State != tc.wantA || got.Place != tc.wantAt {
					t.Errorf("task a after the todo is %s at %+v, want %s at %+v", got.State, got.Place, tc.wantA, tc.wantAt)
				}
				if got := tasks["b"].State; got != tc.wantB {
					t.Errorf("task b after the todo is %s, want %s", got, tc.wantB)
				}
			})
		}
	})

	t.Run("a merge-forward message of a stopped task's pull request ends undelivered", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			two     bool
			stopped string
			held    string
			at      phase.Phase
			hold    *record.Hold
			// asked is the task whose pull request holds the merger's ask, and number and head that
			// pull request's.
			asked  string
			number int
			head   string
			ends   bool
		}{
			{"the merger's ask on a's pull request, a stopped at its merge beside b at its merge", true, "a", "", phase.Merging, nil, "a", 42, "head", true},
			{"the merger's ask on a's pull request, a held at its merge beside b at its merge, is due", true, "", "a", phase.Merging, nil, "a", 42, "head", false},
			{"b's own: the merger's ask on b's pull request beside a stopped at its merge is due", true, "a", "", phase.Merging, nil, "b", 45, "head-b", false},
			{"a plan of one task stopped at its merge: its ask is due", false, "a", "", phase.Held,
				&record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}, "a", 42, "head", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := returnEngine()
				root := standingRoot(t, pool, tc.at, tc.hold)
				if tc.two {
					seedMergingPair(t, pool, root, atMerge, atMerge, true)
				} else {
					seedTasks(t, pool, root.Key, root.Generation,
						planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: atMerge})
					seedRecord(t, pool, func(tx pgx.Tx) error {
						_, err := record.NewStore().AssignTaskBranch(t.Context(), tx, root.Key, root.Generation, "a")
						return err
					})
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					store := record.NewStore()
					asked, _ := record.TaskOf(tc.asked)
					pr, err := store.PullRequestOfTask(t.Context(), tx, root.Key, asked)
					if err != nil || pr == nil {
						t.Fatalf("the pull request of task %s: %+v, %v", tc.asked, pr, err)
					}
					pr.MergeForward = &record.MergeForward{Head: pr.HeadSHA, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
						Why: record.ConflictMergeNext, AskedAt: stepClock}
					return store.PutPullRequest(t.Context(), tx, *pr)
				})
				holdOrStop(t, pool, root, tc.held, tc.stopped)

				var why string
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					_, _, why, err = MergeForwardAt(ctx, engine.store, tx, engine.Deployment(), root.Key, tc.number, claim.RoleMerger, record.MergeForwardAsk, tc.head)
					return err
				})
				if ends := why != ""; ends != tc.ends {
					t.Fatalf("the merger's ask on #%d ends undelivered %t (%q), want %t", tc.number, ends, why, tc.ends)
				}
			})
		}
	})

	// The ready of a later launch of the merger's claim asks a merge forward again on the pull
	// request of the task that claim works (askAgain, agentTask: the entry the claim was given names
	// its row's task), and asks nothing on the pull request of a stopped task of a plan of several
	// (stoppedTaskView), which its own copy judges: the merger's claim given the entry of a's merge,
	// a stopped there beside b at its merge, sends no ask for a's #42; given b's, it asks again for
	// b's #45.
	t.Run("a merger's ready asks nothing again on a stopped task's pull request", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			// given is the task whose merge's row stands on the entry the merger's claim was given,
			// and number its pull request, which holds the merger's ask.
			given  string
			number int
			asks   bool
		}{
			{"the claim given a's entry, a stopped at its merge beside b at its merge", "a", 42, false},
			{"b's own: the claim given b's entry beside a stopped at its merge", "b", 45, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := returnEngine()
				root := standingRoot(t, pool, phase.Merging, nil)
				seedMergingPair(t, pool, root, atMerge, atMerge, true)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					store := record.NewStore()
					given, _ := record.TaskOf(tc.given)
					pr, err := store.PullRequestOfTask(t.Context(), tx, root.Key, given)
					if err != nil || pr == nil || pr.Number != tc.number {
						t.Fatalf("the pull request of task %s: %+v, %v, want #%d", tc.given, pr, err, tc.number)
					}
					pr.MergeForward = &record.MergeForward{Head: pr.HeadSHA, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
						Why: record.ConflictMergeNext, AskedAt: stepClock}
					return store.PutPullRequest(t.Context(), tx, *pr)
				})
				holdOrStop(t, pool, root, "", "a")
				token := seedPhaseWorker(t, pool, root.Key, claim.RoleMerger, "")
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: token, Entry: 1, StepTask: "a", EntryRaisedAt: stepClock})
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: token, Entry: 2, StepTask: "b", EntryRaisedAt: stepClock})
				given := map[string]int64{"a": 1, "b": 2}[tc.given]
				seedGivenEntry(t, pool, token, given)

				mustTake(t, "the merger's ready", applyFacts(t, pool, engine)("merger-ready", intake.ClaimReady{Issue: root.Key, Role: claim.RoleMerger, Launch: 2}))

				asked := slices.ContainsFunc(mergeForwardMessages(t, pool), func(m record.MergeForwardMessage) bool {
					return m.PullRequest == tc.number && m.Role == claim.RoleMerger && m.Step == record.MergeForwardAsk
				})
				if asked != tc.asks {
					t.Fatalf("the merger's ready of launch 2, its claim given task %s's entry, asked again on #%d %t, want %t: %+v",
						tc.given, tc.number, asked, tc.asks, mergeForwardMessages(t, pool))
				}
			})
		}
	})

	t.Run("the worker a merge forward holds at step is the pull request's task's", func(t *testing.T) {
		t.Parallel()
		step := func(task, role string, held bool) pods.RunningRow {
			return pods.RunningRow{Task: task, Held: held, Kind: record.PlaceStep, Position: 1, Role: role, At: 1}
		}
		standing := func(at phase.Phase, hold *record.Hold, rows ...pods.RunningRow) record.Issue {
			issue := strandedIssue(key, key, at)
			issue.Hold = hold
			issue.Running = record.RunningOf(issue, true, rows)
			return issue
		}
		noPlanRows := strandedIssue(key, key, phase.Testing)
		noPlanRows.Running = record.RunningOf(noPlanRows, false, nil)
		pullRequestOf := func(task string) record.PullRequest {
			return record.PullRequest{Issue: key, Task: task, State: record.PullRequestOpen, Number: 45, HeadSHA: "head-b",
				MergeForward: &record.MergeForward{Head: "head-b", Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing}}
		}
		for _, tc := range []struct {
			name  string
			issue record.Issue
			// task is the task whose branch the pull request is on, "" for a run with no plan rows.
			task string
			want claim.Role
		}{
			{"a held at a designer's step beside b at an auditor's step: b's pull request holds b's auditor",
				standing(phase.Step, nil, step("a", "designer", true), step("b", "auditor", false)), "b", "auditor"},
			{"a held at a designer's step beside b at an auditor's step: a's pull request holds a's designer",
				standing(phase.Step, nil, step("a", "designer", true), step("b", "auditor", false)), "a", "designer"},
			{"a at a checker's step beside b at a linter's step: b's pull request holds b's linter, not a's checker",
				standing(phase.Step, nil, step("a", "checker", false), step("b", "linter", false)), "b", "linter"},
			{"a stopped at a designer's step beside b at an auditor's step: b's pull request holds b's auditor",
				standing(phase.Step, nil, step("b", "auditor", false)), "b", "auditor"},
			{"a plan of one task held at a designer's step: its pull request holds its designer",
				standing(phase.Held, &record.Hold{From: phase.Step}, step("a", "designer", true)), "a", "designer"},
			{"a run with no plan rows in testing: its pull request holds its tester",
				noPlanRows, "", claim.RoleTester},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got, held := heldWorker(tc.issue, pullRequestOf(tc.task)); !held || got != tc.want {
					t.Fatalf("the worker the merge forward of task %q's pull request holds of %s with the running steps %+v = %q (held %t), want %q",
						tc.task, key, tc.issue.Running, got, held, tc.want)
				}
			})
		}
	})
}

// standingRoot is stepRoot standing at at with hold, written as the store holds it.
func standingRoot(t *testing.T, pool *pgxpool.Pool, at phase.Phase, hold *record.Hold) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, at)
	if hold != nil {
		root.Hold = hold
		seedIssue(t, pool, root)
	}
	return root
}

// holdOrStop holds task held of root's plan for a failed claim and stops task stopped, each where it
// stands, as the store's own writes leave them; "" names none.
func holdOrStop(t *testing.T, pool *pgxpool.Pool, root record.Issue, held, stopped string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		if held != "" {
			if err := store.HoldTask(t.Context(), tx, root.Key, root.Generation, held, ""); err != nil {
				return err
			}
		}
		if stopped != "" {
			return store.StopTask(t.Context(), tx, root.Key, root.Generation, stopped, "task "+stopped+" was stopped by its owner")
		}
		return nil
	})
}
