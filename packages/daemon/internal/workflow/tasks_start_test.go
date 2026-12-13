package workflow

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stopTasks stops each of tasks of the plan of key at generation for its owner, as the store
// writes a stop (record.Store.StopTask).
func stopTasks(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, tasks ...string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range tasks {
			if err := record.NewStore().StopTask(t.Context(), tx, key, generation, task, "task "+task+" of "+key+" was stopped by its owner"); err != nil {
				return err
			}
		}
		return nil
	})
}

// laterVersion is register_plan's fact for key at its generation: version of the document the
// plan seedTasks writes ("plan-artifact"), holding tasks, given by the architect of LEGION-208.
func laterVersion(t *testing.T, key string, generation uint64, version int, tasks ...plan.Task) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: key, Generation: generation, GivenBy: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)),
		Plan: plan.Plan{ArtifactID: "plan-artifact", Version: version, Tasks: tasks}}
}

// block is the plan_task block of task id as a version gives it: "Do <id>." with text added, the
// steps of one implementer of key id, and needs.
func block(id, text string, needs ...string) plan.Task {
	return plan.Task{ID: id, Text: "Do " + id + "." + text, Needs: needs, Steps: []plan.Step{{Role: "implementer", Key: id}}}
}

// A task stopped before its first step went out starts again with its pass where it was, since no
// run of it ended: task a runs, b, which needs a, waits and is stopped there, at no act, and a
// later version that changes b ends its stop. b waits for a again, its stop's reason gone and its
// pass still 0 (startAtFirstStep raises the pass only where the task's place started).
//
// The fault it catches is a pass raised for a run that never was (its control: the pass raised by
// the task's state, for every task that was not waiting, which raises b's to 1).
func TestAStoppedTaskAtNoActKeepsItsPassWhenItStartsAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	stopTasks(t, pool, root.Key, root.Generation, "b")

	mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, block("a", ""), block("b", " Again.", "a"))))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskWaiting, record.TaskPlace{})
	if b := tasks["b"]; b.Counts.Pass != 0 || b.StoppedReason != "" {
		t.Fatalf("task b after version 2 counts pass %d and is stopped for %q, want pass 0 and no stop's reason: no run of it ended", b.Counts.Pass, b.StoppedReason)
	}
}

// A stopped task's restart takes this generation's reported defects before waiting for unfinished
// needs, and discloses them when its first step can start, through a later wait for children too.
// A changed task keeps a at pass 1; a replacement starts b at pass 0. Neither starts before its
// need finishes, and neither tells the fixing worker another generation's defect or a request.
// The need's implementer and an unrelated sibling that also waits for the need name none of those
// reports or the request.
//
// The faults it catches are disclosure lost at no act or a child wait, and disclosure rebuilt
// from generation-wide responsibility and given to an unrelated task.
func TestARestartedTaskDisclosesCarriedDefectsAfterItsNeedsAreDone(t *testing.T) {
	t.Parallel()
	for _, selection := range []struct {
		name, task string
		pass       int
	}{
		{name: "retained task", task: "a", pass: 1},
		{name: "replacement task", task: "b"},
	} {
		t.Run(selection.name, func(t *testing.T) {
			for _, held := range []bool{false, true} {
				name := "ready start"
				if held {
					name = "later child wait"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					pool := migratedPool(t)
					engine := returnEngine()
					root := stepRoot(t, pool, phase.Merging)
					seedTasks(t, pool, root.Key, root.Generation,
						planTask{id: "a", steps: []string{"implementer:a", "tester:a"}, agents: []claim.Agent{"implementer", "tester"},
							state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}})
					const text = "The retry still runs after its budget expires."
					const earlier = "An earlier generation's unrelated report."
					const request = "A separate request for later work."
					reasons := []record.Defect{
						{Issue: root.Key, Generation: root.Generation, Kind: record.DefectKindDefect, Role: claim.RoleMerger,
							Text: text, Head: headOne, ReportedAt: stepClock},
						{Issue: root.Key, Generation: root.Generation - 1, Kind: record.DefectKindDefect, Role: claim.RoleMerger,
							Text: earlier, Head: headOne, ReportedAt: stepClock},
						{Issue: root.Key, Generation: root.Generation, Kind: record.DefectKindRequest, Role: claim.RoleController,
							Text: request, ReportedAt: stepClock},
					}
					seedRecord(t, pool, func(tx pgx.Tx) error {
						for i := range reasons {
							var err error
							if reasons[i].ID, err = record.NewStore().PutDefect(t.Context(), tx, reasons[i]); err != nil {
								return err
							}
						}
						return nil
					})
					apply := applyFacts(t, pool, engine)
					mustTake(t, "the owner's stop of a", apply("stop-a", ownersStop(t, root, "a")))
					// The internal fact exercises needs without changing register_plan's public gate.
					given := laterVersion(t, root.Key, root.Generation, 2,
						keyed(t, selection.task, " Fix the retry.", []string{"implementer:" + selection.task, "tester:" + selection.task}, "need"),
						keyed(t, "need", "", []string{"implementer:need"}),
						keyed(t, "sibling", "", []string{"implementer:sibling"}, "need"))
					mustTake(t, "version 2", apply("version-2", given))

					identity := func() map[string]record.PlanTask {
						t.Helper()
						issue := issueOf(t, pool, engine, root.Key)
						tasks := tasksOf(t, pool, engine, root.Key)
						if issue.Generation != root.Generation || issue.NextChange != root.NextChange ||
							len(tasks) != 3 || tasks[selection.task].Task != selection.task || tasks[selection.task].Counts.Pass != selection.pass ||
							tasks["need"].Task != "need" || tasks["sibling"].Task != "sibling" {
							t.Fatalf("the fixing issue = %+v, tasks %+v; want generation %d, no next change, task %s pass %d, its need and unrelated sibling",
								issue, tasks, root.Generation, selection.task, selection.pass)
						}
						return tasks
					}
					tasks := identity()
					assertTask(t, tasks, selection.task, record.TaskWaiting, record.TaskPlace{})
					assertTask(t, tasks, "need", record.TaskRunning, stepPlace(1))
					// The need is another task that starts in the same fact, after the restart carried the defect.
					// Only the restarted task's own start takes that defect; the need's start names none of it.
					needStarts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "need")
					if len(needStarts) != 1 {
						t.Fatalf("the need's implementer starts = %+v, want one", needStarts)
					}
					lacks(t, "need implementer", needStarts[0].Task, text, earlier, request)
					if tasks[selection.task].StoppedReason != "" {
						t.Fatalf("the restarted task still has its stop's reason: %+v", tasks[selection.task])
					}
					if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, selection.task); len(starts) != 0 {
						t.Fatalf("the fixing starts before the need finishes = %+v, want none", starts)
					}
					assertTask(t, tasks, "sibling", record.TaskWaiting, record.TaskPlace{})
					if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "sibling"); len(starts) != 0 {
						t.Fatalf("the sibling starts before the need finishes = %+v, want none", starts)
					}
					var carried []record.Defect
					seedRecord(t, pool, func(tx pgx.Tx) error {
						var err error
						carried, err = record.NewStore().Defects(t.Context(), tx, root.Key)
						return err
					})
					if len(carried) != len(reasons) {
						t.Fatalf("the reasons before the need finishes = %+v, want all %d", carried, len(reasons))
					}
					for _, defect := range carried {
						var want uint64
						if defect.ID == reasons[0].ID {
							want = root.Generation
						}
						if defect.CarriedBy != want || !defect.Open() {
							t.Fatalf("responsibility before the need finishes: %+v, want open and carried by %d", defect, want)
						}
					}
					discloses := func(work string) {
						t.Helper()
						lines := daemonsLines(t, "fixing implementer", work, given.Plan.Tasks[0].Text)
						if !strings.Contains(lines, strconv.FormatInt(reasons[0].ID, 10)) || !strings.Contains(lines, text) ||
							strings.Contains(lines, earlier) || strings.Contains(lines, request) {
							t.Fatalf("the fixing worker's disclosure = %q, want only defect %d, %q", lines, reasons[0].ID, text)
						}
					}
					if held {
						mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
					}

					taskMoves(t, pool, engine, root.Key, "need", TriggerImplementationReady, "")

					tasks = identity()
					assertTask(t, tasks, "need", record.TaskDone, stepPlace(1))
					assertTask(t, tasks, selection.task, record.TaskRunning, stepPlace(1))
					if held {
						issue := issueOf(t, pool, engine, root.Key)
						wait := tasks[selection.task].HeldStart
						if issue.Phase != phase.AwaitingChildren || issue.ChildrenWait == nil || wait.Start != phase.Implementing ||
							tasks["need"].HeldStart != (record.HeldStart{}) {
							t.Fatalf("the ready task's child wait = %+v, tasks %+v; want task %s's implementing start held and no held start for its need",
								issue, tasks, selection.task)
						}
						if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, selection.task); len(starts) != 0 {
							t.Fatalf("the fixing starts while the child is open = %+v, want none", starts)
						}
						discloses(wait.Task)
						returnsFromChildren(t, pool, engine, root.Key)
					}
					tasks = identity()
					assertTask(t, tasks, selection.task, record.TaskRunning, stepPlace(1))
					if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.ChildrenWait != nil ||
						tasks[selection.task].HeldStart != (record.HeldStart{}) {
						t.Fatalf("after readiness and any child wait: issue %+v, task %+v; want implementing with no held start",
							issue, tasks[selection.task])
					}
					starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, selection.task)
					if len(starts) != 1 || starts[0].Generation != root.Generation || starts[0].Phase != phase.Implementing {
						t.Fatalf("the eventual fixing starts = %+v, want one implementing start at generation %d", starts, root.Generation)
					}
					discloses(starts[0].Task)
					siblingStarts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "sibling")
					if len(siblingStarts) != 1 || siblingStarts[0].Generation != root.Generation || siblingStarts[0].Phase != phase.Implementing {
						t.Fatalf("the eventual sibling starts = %+v, want one implementing start at generation %d", siblingStarts, root.Generation)
					}
					lacks(t, "later-ready sibling implementer", siblingStarts[0].Task, text, earlier, request)

					taskMoves(t, pool, engine, root.Key, selection.task, TriggerImplementationReady, "")
					testers := startsOfTask(t, pool, root.Key, claim.RoleTester, selection.task)
					if len(testers) != 1 {
						t.Fatalf("the later tester starts = %+v, want one", testers)
					}
					lacks(t, "later tester", testers[0].Task, text, earlier, request)
				})
			}
		})
	}
}

// A person's todo on a root held for the stopped task of a plan of several writes the Dispatch
// status of the phase the root then stands in over the todo Dispatch shows, as it does for a plan of
// one: task a, which b needs, is stopped at its step, so no task runs and the root is held from
// implementing; the record keeps in_progress, that phase's status. The todo starts a again at its
// first step, and one status write puts in_progress over the todo.
//
// The fault it catches is a status judged against the record's status, which the hold kept, rather
// than against the status Dispatch shows (its control: startAtFirstStep comparing with Status,
// which writes nothing, so the board stays at todo).
func TestATodoOnARootHeldForAStoppedTaskOfSeveralWritesItsStatusOverTheTodo(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	apply := applyFacts(t, pool, engine)
	if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop of a was refused: %+v", result.Refusal)
	}
	held := issueOf(t, pool, engine, root.Key)
	if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped, Since: new(engine.now())}) || held.Status != "in_progress" {
		t.Fatalf("%s after the stop stands in %s (hold %+v) with status %q, want held from implementing for the stopped task since the engine's %s, keeping in_progress",
			root.Key, held.Phase, held.Hold, held.Status, engine.now())
	}
	statuses := len(statusWrites(t, pool, root.Key))

	if result := apply("todo", personsTodo(root.Key)); result.Refusal != nil {
		t.Fatalf("the todo was refused: %+v", result.Refusal)
	}

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil || issue.DispatchStatus != "todo" {
		t.Fatalf("%s after the todo stands in %s (hold %+v), Dispatch at %q, want implementing with no hold, Dispatch at todo", root.Key, issue.Phase, issue.Hold, issue.DispatchStatus)
	}
	if got := statusWrites(t, pool, root.Key)[statuses:]; len(got) != 1 || got[0] != record.OrdinaryStatusWrite("in_progress", "todo", "") {
		t.Fatalf("the todo queued the status writes %+v, want the one of in_progress over the todo Dispatch shows", got)
	}
}

// The gate's opening writes its rows in one order for every plan: the branch row, the status of
// the phase the first task's step puts the issue in, the plan node, the start of that step, and the
// notice of the gate's opening. A root whose Dispatch status is todo opens its gate on a plan of one
// task, and on a plan of two whose second task needs the first, so one task starts in each.
//
// The fault it catches is a plan of several that writes its node before the first task's status
// (its control: the node written before the ready tasks start, which puts plan_record before
// dispatch_status there), or whose gate starts no task at all.
func TestTheGatesOpeningWritesItsRowsInOneOrderForEveryPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tasks []planTask
	}{
		{"a plan of one task", []planTask{
			{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting}}},
		{"a plan of two tasks", []planTask{
			{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
			{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			root.Status = "todo"
			seedIssue(t, pool, root)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedTasks(t, pool, root.Key, root.Generation, tc.tasks...)

			firstStep(t, pool, engine, root.Key)

			assertOutboxKinds(t, pool, []string{"issue_branch", "dispatch_status", "plan_record", "supervise", "notice"})
			assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Status != "in_progress" {
				t.Fatalf("%s after its gate opened stands in %s with status %q, want implementing with in_progress", root.Key, issue.Phase, issue.Status)
			}
		})
	}
}

// The gate's opening starts the role of a ready task's first step whatever role it names, a role
// the deployment defines among them: of the plan `critic implementer`, whose critic's step runs as
// step, the gate's opening moves task a to its step 1 and the issue into step, and starts the
// critic there once, for task a. The role is read on the task's walk at its first step
// (startReady, Walk.endingRole), the step's own role.
//
// The fault it catches is a gate's opening that starts no worker where the phase of the first step
// names no role (its control: startReady reading the role of the phase alone,
// phase.RoleFor(steps[0]), which is none at step, so no critic starts).
func TestTheGatesOpeningStartsADeploymentRoleThatIsATasksFirstStep(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	pool := migratedPool(t)
	engine := returnEngine()
	// The deployment defines the critic, so its step is no step of a role the deployment lost.
	engine.cfg.Deployment = checkerAndCriticDeployment()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedStepsPlan(t, pool, root.Key, root.Generation, string(critic), "implementer")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and task = 'a' and position = 1", root.Key); err != nil {
		t.Fatalf("store the type of the critic: %v", err)
	}

	firstStep(t, pool, engine, root.Key)

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Step || issue.Hold != nil {
		t.Fatalf("%s after its gate opened stands in %s (hold %+v), want step, task a's first step, with no hold", root.Key, issue.Phase, issue.Hold)
	}
	if starts := roleStartsOf(t, pool, root.Key, critic); len(starts) != 1 || starts[0].Phase != phase.Step || starts[0].PlanTask != "a" {
		t.Fatalf("the critic's starts after the gate opened = %+v, want one, of step, for task a", starts)
	}
}

// A task of several whose first step names a role the deployment no longer defines stops where it
// stands when its needs are done, as a move into such a step stops a task: task x's review passes,
// which leaves x done and b, `checker`, ready, so b stops naming step 1 and the checker, the
// checker is never started, and the owner is told once; a runs on, so the issue stands in
// implementing with no hold. The engine's deployment is lostChecker's: Legion's own roles alone,
// so it defines each role of the plan but the checker. A step is lost by its role alone
// (lostRole), so the names of the plan's agents lose no step.
//
// The fault it catches is the start of a role nobody defines (its control: startReady without the
// check of the lost role, which starts b's checker).
func TestALostRoleAtTheFirstStepOfATaskOfSeveralStopsIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"checker"}, agents: []claim.Agent{"checker"}, needs: []string{"x"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting},
		planTask{id: "x", steps: []string{"reviewer:x"}, agents: []claim.Agent{"rev-x"}, state: record.TaskRunning, place: stepPlace(1)})

	taskMoves(t, pool, engine, root.Key, "x", TriggerReviewApproved, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "x", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	const why = "step 1 names the role checker, which the deployment no longer defines"
	if b := tasks["b"]; b.State != record.TaskStopped || b.StoppedReason != why {
		t.Fatalf("task b = %s stopped for %q, want stopped for %q", b.State, b.StoppedReason, why)
	}
	if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 0 {
		t.Fatalf("the checker's starts of %s = %+v, want none: the deployment no longer defines it", root.Key, starts)
	}
	if stopped := noticesOf(t, pool, root.Key, "task-stopped"); len(stopped) != 1 || stopped[0].Role != "checker" || stopped[0].Reason != "task b of LEGION-208 was stopped: "+why {
		t.Fatalf("the task-stopped notices of %s = %+v, want exactly one, the checker's, with the reason", root.Key, stopped)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after b stopped stands in %s (hold %+v), want implementing with no hold: a runs", root.Key, issue.Phase, issue.Hold)
	}
}
