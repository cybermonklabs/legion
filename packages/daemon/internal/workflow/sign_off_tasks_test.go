package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner names the task its sign-off and its move back are of: of a plan with two tasks at
// acceptance (a and b each at their owner's acceptance in `implementer acceptance:owner tester`, c
// implementing, and d, which needs all three, waiting), a sign-off that names no task is refused
// TASK_REQUIRED, naming a and b, and one that names c, which implements, or z, which the plan does
// not hold, TASK_NOT_AT_PHASE; none moves anything. The sign-off of a moves a to its tester and
// leaves b at its acceptance. With b alone at acceptance, a move back of a, now testing, is refused
// TASK_NOT_AT_PHASE, and a move back that names no task moves b back to its implementer while a
// tests; a sign-off that names no task with one of two tasks at acceptance moves that one task.
// The sign_off route's judgement (SignOffRefusal), which it reads before it writes anything in
// Dispatch, reads the named task as the fact does: of the same plan, one that names no task is
// refused TASK_REQUIRED, one that names c TASK_NOT_AT_PHASE, and the sign-off of a is refused
// nothing and accepts nothing, since a's acceptance comes before its tester.
//
// Of a plan of one task, a sign-off at acceptance moves the task whether or not it names the task,
// a sign-off that names no task outside acceptance is refused SIGNOFF_OUTSIDE_ACCEPTING as on the
// base, and one that names a task not at acceptance (or absent from the plan) is refused
// TASK_NOT_AT_PHASE and moves nothing.
//
// The fault it catches is an owner's call that acts on whichever task the issue's own phase reads
// (its control: signOff acting on the issue's own phase, implementing while c implements, so the
// call that names no task is refused SIGNOFF_OUTSIDE_ACCEPTING, not TASK_REQUIRED), and so is a
// judgement that reads that phase in place of the named task.
func TestASignOffNamesItsTask(t *testing.T) {
	t.Parallel()
	accepting := []string{"implementer", "acceptance:owner", "tester"}

	t.Run("two tasks at acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: accepting, agents: []claim.Agent{"implementer-2", "", "test-c"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
		apply := applyFacts(t, pool, engine)

		signOff := rootsSignOff(t, pool, engine, root.Key)
		mustRefuse(t, "a sign-off that names no task", apply("sign-off-none", signOff),
			"TASK_REQUIRED", "tasks a, b of LEGION-208 each stand at accepting: name the task with task.")
		signOff.Task = "c"
		mustRefuse(t, "a sign-off of c", apply("sign-off-c", signOff),
			"TASK_NOT_AT_PHASE", "task c of LEGION-208 stands at implementing, not at accepting.")
		signOff.Task = "z"
		mustRefuse(t, "a sign-off of z", apply("sign-off-z", signOff),
			"TASK_NOT_AT_PHASE", "the plan of LEGION-208 holds no task z, so it stands at no accepting.")
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))

		signOff = rootsSignOff(t, pool, engine, root.Key)
		signOff.Task = "a"
		mustTake(t, "the sign-off of a", apply("sign-off-a", signOff))
		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(3))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))

		back := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, "the evidence does not cover the migration")
		back.Task = "a"
		mustRefuse(t, "a move back of a", apply("back-a", back),
			"TASK_NOT_AT_PHASE", "task a of LEGION-208 stands at testing, not at accepting.")
		back.Task = ""
		mustTake(t, "a move back that names no task", apply("back-none", back))
		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(3))
	})

	t.Run("the judgement reads the named task", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: accepting, agents: []claim.Agent{"implementer-2", "", "test-c"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
		judge := func(task string) (*intake.Refusal, bool) {
			t.Helper()
			fact := rootsSignOff(t, pool, engine, root.Key)
			fact.Task = task
			var refusal *intake.Refusal
			var accepts bool
			if err := pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				var err error
				refusal, accepts, err = engine.SignOffRefusal(context.Background(), tx, fact)
				return err
			}); err != nil {
				t.Fatalf("judge the sign-off of task %q read-only: %v", task, err)
			}
			return refusal, accepts
		}
		for _, tc := range []struct{ task, code string }{{"", "TASK_REQUIRED"}, {"c", "TASK_NOT_AT_PHASE"}} {
			if refusal, accepts := judge(tc.task); refusal == nil || refusal.Code != tc.code || accepts {
				t.Fatalf("the judgement of a sign-off of task %q = %+v, accepts %v; want %s, accepts false", tc.task, refusal, accepts, tc.code)
			}
		}
		if refusal, accepts := judge("a"); refusal != nil || accepts {
			t.Fatalf("the judgement of the sign-off of a = %+v, accepts %v; want none, accepts false: a's acceptance comes before its tester", refusal, accepts)
		}
	})

	t.Run("one of two tasks at acceptance, no task named", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: accepting, agents: []claim.Agent{"implementer-2", "", "test-c"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		apply := applyFacts(t, pool, engine)

		mustTake(t, "a sign-off that names no task", apply("sign-off-one", rootsSignOff(t, pool, engine, root.Key)))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(3))
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	})

	t.Run("plan of one task, no task named", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Accepting)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)})
		apply := applyFacts(t, pool, engine)

		mustTake(t, "a sign-off that names no task", apply("sign-off-one-unnamed", rootsSignOff(t, pool, engine, root.Key)))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(3))
	})

	t.Run("plan of one task, task named and not at acceptance", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Accepting)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: accepting, agents: []claim.Agent{"implementer", "", "tester"}, state: record.TaskRunning, place: stepPlace(2)})
		apply := applyFacts(t, pool, engine)

		signOff := rootsSignOff(t, pool, engine, root.Key)
		signOff.Task = "b"
		mustRefuse(t, "a sign-off naming an unknown task", apply("sign-off-unknown", signOff),
			"TASK_NOT_AT_PHASE", "the plan of LEGION-208 holds no task b, so it stands at no accepting.")
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))

		signOff = rootsSignOff(t, pool, engine, root.Key)
		signOff.Task = "a"
		mustTake(t, "a sign-off naming its one task", apply("sign-off-named", signOff))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(3))

		// Outside accepting: no task named is refused SIGNOFF_OUTSIDE_ACCEPTING as on the base;
		// naming the task itself is refused TASK_NOT_AT_PHASE.
		outside := rootsSignOff(t, pool, engine, root.Key)
		mustRefuse(t, "a sign-off outside accepting naming no task", apply("sign-off-outside-none", outside),
			"SIGNOFF_OUTSIDE_ACCEPTING", "LEGION-208 is in phase testing, not accepting; this sign-off changed nothing")
		outside.Task = "a"
		mustRefuse(t, "a sign-off outside accepting naming a", apply("sign-off-outside-a", outside),
			"TASK_NOT_AT_PHASE", "task a of LEGION-208 stands at testing, not at accepting.")
	})
}

// Acceptance alone reads its task's joined head, not a report from another task. Task a walks
// implementer tester, then z starts acceptance:owner after its join. Its owner-step names z's
// branch and pull request. Sign-off records no attestation and forwards no report. The existing
// ancestry read still gates the merge: after that read, sink z starts its merger and owner retro.
// When y needs z, sign-off passes z and starts y instead, without a merger or retro for z.
//
// Control in workflow/engine.go, acceptedRoleOn:
// old: if ok && place.Position == 1 && len(w.Needs) > 0 {
// new: if false {
// fails at: "the owner's sign-off of z" in both subtests, with no step before its acceptance.
func TestAnAcceptanceOnlyTaskSignsOffItsOwnJoinedHead(t *testing.T) {
	t.Parallel()
	for _, dependent := range []bool{false, true} {
		name := "z merges"
		if dependent {
			name = "y needs z"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tasks := []planTask{
				{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"},
					state: record.TaskRunning, place: stepPlace(1)},
				{id: "z", steps: []string{"acceptance:owner"}, agents: []claim.Agent{""},
					needs: []string{"a"}, state: record.TaskWaiting},
			}
			if dependent {
				tasks = append(tasks, planTask{id: "y", steps: []string{"implementer", "tester"},
					agents: []claim.Agent{"implementer-2", "tester-2"}, needs: []string{"z"}, state: record.TaskWaiting})
			}
			f := newAttestationFixture(t, tasks...)
			key := f.issue.Key
			apply := applyFactsRaw(t, f.pool, f.engine)
			deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
			mustTake(t, "a's implementation", f.complete("a", claim.RoleImplementer, "implementer", "", "a-implemented"))
			deliverStart(t, f.pool, key, "a", claim.RoleTester)
			mustTake(t, "a's passing test", f.complete("a", claim.RoleTester, "tester", "pass", "a-tested"))
			z := tasksOf(t, f.pool, f.engine, key)["z"]
			if z.State != record.TaskRunning || z.Place != stepPlace(1) || z.StepWait != record.StepWaitJoin {
				t.Fatalf("after a's tester passed, z stands %+v, want its first acceptance waiting for the join", z)
			}
			proveTaskHead(t, f.pool, f.engine, key, "a")
			// Deliver the existing branch executor's join result on z's own pull request.
			pr := f.pulls["z"]
			pr.HeadSHA = "joined-z"
			seedPR(t, f.pool, pr)
			var joined intake.TaskJoined
			onTask(t, f.pool, f.engine, key, "z", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
				row, _ := s.plan.TaskOf("z")
				inputs, ready := s.plan.JoinInputs("z")
				if !ready {
					t.Fatal("z's passed input is not ready to join")
				}
				joined = intake.TaskJoined{Issue: key, Generation: 1, Task: "z", Branch: row.BranchOf(key),
					Needs: row.Needs, Attempt: row.JoinAttempt, Head: pr.HeadSHA, Inputs: inputs, SourceHeads: inputs}
				return nil
			})
			mustTake(t, "z's joined work", apply("joined-z", joined))
			z = tasksOf(t, f.pool, f.engine, key)["z"]
			if z.StepWait != record.StepWaitNone || issueAt(t, f.pool, key) != phase.Accepting {
				t.Fatalf("after the join, z stands %+v, want accepting with no wait", z)
			}
			told := ownerSteps(t, f.pool, key)
			want := record.NoticeStep{Task: "z", Kind: "step", Place: 1, Starts: 1}
			if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != want ||
				told[0].Phase != phase.Accepting || told[0].Role != "acceptance" {
				t.Fatalf("z's acceptance told %+v, want one owner-step %+v", told, want)
			}
			for _, data := range []string{z.BranchOf(key), fmt.Sprintf("%s#%d", pr.Repo, pr.Number), pr.HeadSHA} {
				if !strings.Contains(told[0].Reason, data) {
					t.Fatalf("z's owner-step omitted %q: %s", data, told[0].Reason)
				}
			}
			if strings.Contains(told[0].Reason, handoffLabel+":") {
				t.Fatalf("z's first acceptance invented an earlier report: %s", told[0].Reason)
			}
			before := f.evidence()
			if tested, ok := evidenceOf(before, "a", "a", 2); !ok || tested.Verdict != "pass" {
				t.Fatalf("a's tester left evidence %+v, want its pass before the owner's sign-off", before)
			}
			signOff := rootsSignOff(t, f.pool, f.engine, key)
			signOff.Task = "z"
			mustTake(t, "the owner's sign-off of z", apply("sign-off-z", signOff))
			if after := f.evidence(); !reflect.DeepEqual(after, before) {
				t.Fatalf("the owner's sign-off wrote attestation rows: before %+v, after %+v", before, after)
			}
			z = tasksOf(t, f.pool, f.engine, key)["z"]
			if z.PassedHead != pr.HeadSHA || z.JoinedHead != pr.HeadSHA {
				t.Fatalf("z accepted %+v, want its own pull request head %s", z, pr.HeadSHA)
			}
			if dependent {
				assertTask(t, tasksOf(t, f.pool, f.engine, key), "z", record.TaskPassed, stepPlace(1))
				y := tasksOf(t, f.pool, f.engine, key)["y"]
				if y.State != record.TaskRunning || y.Place != stepPlace(1) || y.StepWait != record.StepWaitJoin {
					t.Fatalf("z's pass left y at %+v, want its first step waiting for the join", y)
				}
				if starts := startsOfTask(t, f.pool, key, claim.RoleMerger, "z"); len(starts) != 0 {
					t.Fatalf("non-final z started mergers %+v, want none", starts)
				}
				if retros := besideMergeRetros(t, f); retros != 0 {
					t.Fatalf("non-final z opened %d retros, want none", retros)
				}
				onTask(t, f.pool, f.engine, key, "y", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
					inputs, ready := s.plan.JoinInputs("y")
					if !ready {
						t.Fatal("y's signed-off input is not ready to join")
					}
					joined = intake.TaskJoined{Issue: key, Generation: 1, Task: "y", Branch: y.BranchOf(key),
						Needs: y.Needs, Attempt: y.JoinAttempt, Head: f.heads["y"], Inputs: inputs, SourceHeads: inputs}
					return nil
				})
				mustTake(t, "y's join after z passed", apply("joined-y", joined))
				if starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "y"); len(starts) != 1 {
					t.Fatalf("y's joined input started %+v, want its implementer", starts)
				}
				return
			}
			// The unchanged merge gate asks the outbox to prove z's own current head.
			proveTaskHead(t, f.pool, f.engine, key, "z")
			z = tasksOf(t, f.pool, f.engine, key)["z"]
			if z.Place.Kind != record.PlaceMerge || issueAt(t, f.pool, key) != phase.Merging {
				t.Fatalf("the signed-off joined head left z at %+v, want merging", z)
			}
			starts := startsOfTask(t, f.pool, key, claim.RoleMerger, "z")
			if len(starts) != 1 || !strings.Contains(starts[0].Task, fmt.Sprintf("%s#%d", pr.Repo, pr.Number)) ||
				strings.Contains(starts[0].Task, handoffLabel+":") {
				t.Fatalf("z's merger starts = %+v, want its own pull request and no earlier report", starts)
			}
			var retros []record.SuperviseRequest
			for _, start := range superviseRowsOf(t, f.pool, key, "start") {
				if start.RetroRun != 0 {
					retros = append(retros, start)
				}
			}
			if len(retros) != 1 || retros[0].Role != claim.RoleImplementer || retros[0].PlanTask != "z" ||
				startClaim(t, key, retros[0]) != claim.Token(treeRoleToken(t, key, claim.RoleArchitect)) {
				t.Fatalf("z's retro starts = %+v, want one for its owner beside the merger", retros)
			}
			if after := f.evidence(); !reflect.DeepEqual(after, before) {
				t.Fatalf("the acceptance's merge wrote attestation rows: before %+v, after %+v", before, after)
			}
		})
	}
}

// The no-needs guard in acceptedRoleOn remains even for a stored walk.
// Control in workflow/engine.go, acceptedRoleOn:
// old: len(w.Needs) > 0
// new: true
// fails at: "the first acceptance without needs", which must return an error.
func TestTheFirstAcceptanceWithoutNeedsStillHasNoAcceptedRole(t *testing.T) {
	t.Parallel()
	w := Walk{Stored: true, Task: "z", Steps: []record.PlanStep{{Position: 1, Role: "acceptance", AgentKey: "owner"}},
		Line: []phase.Phase{phase.Accepting}}
	if role, err := acceptedRoleOn(record.Issue{Key: "LEGION-208"}, w); err == nil || role != "" {
		t.Fatalf("the first acceptance without needs = %q, %v; want no role and an error", role, err)
	}
	w.Needs = []string{"a"}
	if role, err := acceptedRoleOn(record.Issue{Key: "LEGION-208"}, w); err != nil || role != "" {
		t.Fatalf("the first acceptance with needs = %q, %v; want no earlier role or error", role, err)
	}
}

// A first acceptance can also precede another step. It forwards no report to that step.
// Control in workflow/engine.go, acceptedRoleOn:
// old: if ok && place.Position == 1 && len(w.Needs) > 0 {
// new: if false {
// fails at: "the first acceptance before testing", with no step before its acceptance.
func TestAFirstAcceptanceForwardsNoReportToItsNextStep(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"},
			state: record.TaskPassed, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"acceptance:owner", "tester"}, agents: []claim.Agent{"", "tester-2"},
			needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	signOff := rootsSignOff(t, f.pool, f.engine, f.issue.Key)
	signOff.Task = "z"
	mustTake(t, "the first acceptance before testing", applyFactsRaw(t, f.pool, f.engine)("first-sign-off", signOff))
	assertTask(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "z", record.TaskRunning, stepPlace(2))
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "z")
	if len(starts) != 1 || strings.Contains(starts[0].Task, handoffLabel+":") {
		t.Fatalf("the next tester starts = %+v, want one with no earlier report", starts)
	}
	if evidence := f.evidence(); len(evidence) != 0 {
		t.Fatalf("the first acceptance wrote attestation rows %+v, want none", evidence)
	}
}
