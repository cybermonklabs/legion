package workflow

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

// A stopped task's restart takes this generation's reported defects for that task, and each later
// start of it names them from the record: the fixing task, a at pass 1 where version 2 changes it
// and b at pass 0 where version 2 replaces it, waits for its need, and once the need is done its
// first start names the defect, as a child wait's held task does, also where the owner stopped it
// while it waited and a later version, or a person's todo on the held root, restarted it. A version
// that removes the waiting fixing task and keeps another gives the defect back: no generation
// carries it, no start names it, the merge leaves it open and the next change carries it. A version
// that replaces the whole plan restarts its first new task naming the defect, through a child wait
// too, and its merge ends the defect. No start of the need, the sibling or another new task names
// the defect, another generation's defect or a request. The faults it catches are a disclosure lost
// at no act, at a child wait, at a stop of the waiting task or at a later version, a disclosure
// given to an unrelated task, and a merge that ends a defect no start named.
func TestARestartedTaskDisclosesCarriedDefectsAfterItsNeedsAreDone(t *testing.T) {
	t.Parallel()
	type restart int
	const (
		needFinishes restart = iota
		stoppedThenLaterVersion
		stoppedThenTodo
		removedBesideAnother
		planReplaced
	)
	restarts := []struct {
		name string
		how  restart
	}{
		{"its need finishes", needFinishes},
		{"stopped, then restarted by a later version", stoppedThenLaterVersion},
		{"stopped, then restarted by a todo", stoppedThenTodo},
		{"removed by a version that keeps another task", removedBesideAnother},
		{"the plan replaced whole", planReplaced},
	}
	for _, selection := range []struct {
		name, task string
		pass       int
	}{
		{name: "retained task", task: "a", pass: 1},
		{name: "replacement task", task: "b"},
	} {
		t.Run(selection.name, func(t *testing.T) {
			t.Parallel()
			for _, held := range []bool{false, true} {
				name := "ready start"
				if held {
					name = "later child wait"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					for _, row := range restarts {
						t.Run(row.name, func(t *testing.T) {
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
							fixing := func(text string) plan.Task {
								return keyed(t, selection.task, text, []string{"implementer:" + selection.task, "tester:" + selection.task}, "need")
							}
							need := keyed(t, "need", "", []string{"implementer:need"})
							sibling := keyed(t, "sibling", "", []string{"implementer:sibling"}, "need")
							// The internal fact exercises needs without changing register_plan's public gate.
							given := laterVersion(t, root.Key, root.Generation, 2, fixing(" Fix the retry."), need, sibling)
							mustTake(t, "version 2", apply("version-2", given))
							fixText := given.Plan.Tasks[0].Text

							identity := func(ids ...string) map[string]record.PlanTask {
								t.Helper()
								issue := issueOf(t, pool, engine, root.Key)
								tasks := tasksOf(t, pool, engine, root.Key)
								fixingTask, kept := tasks[selection.task]
								if issue.Generation != root.Generation || issue.NextChange != root.NextChange ||
									!slices.Equal(slices.Sorted(maps.Keys(tasks)), ids) || kept && fixingTask.Counts.Pass != selection.pass {
									t.Fatalf("the fixing issue = %+v, tasks %+v; want generation %d, no next change, the tasks %v, task %s at pass %d where kept",
										issue, tasks, root.Generation, ids, selection.task, selection.pass)
								}
								return tasks
							}
							tasks := identity(selection.task, "need", "sibling")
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
							discloses := func(who, work, owners string) {
								t.Helper()
								lines := daemonsLines(t, who, work, owners)
								if !strings.Contains(lines, strconv.FormatInt(reasons[0].ID, 10)) || !strings.Contains(lines, text) ||
									strings.Contains(lines, earlier) || strings.Contains(lines, request) {
									t.Fatalf("the %s's disclosure = %q, want only defect %d, %q", who, lines, reasons[0].ID, text)
								}
							}
							defectStands := func(when string, carriedBy uint64, merged bool) {
								t.Helper()
								var rows []record.Defect
								seedRecord(t, pool, func(tx pgx.Tx) error {
									var err error
									rows, err = record.NewStore().Defects(t.Context(), tx, root.Key)
									return err
								})
								for _, row := range rows {
									if row.ID == reasons[0].ID && row.CarriedBy == carriedBy && (row.MergedAt != nil) == merged && row.WithdrawnAt == nil {
										return
									}
								}
								t.Fatalf("the defects %s = %+v, want defect %d carried by generation %d (0 for none), merged %t",
									when, rows, reasons[0].ID, carriedBy, merged)
							}
							onlyStart := func(task string) record.SuperviseRequest {
								t.Helper()
								starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, task)
								if len(starts) != 1 || starts[0].Generation != root.Generation || starts[0].Phase != phase.Implementing {
									t.Fatalf("the starts of task %s's implementer = %+v, want one implementing start at generation %d", task, starts, root.Generation)
								}
								return starts[0]
							}
							heldStart := func(task string) record.HeldStart {
								t.Helper()
								wait := tasksOf(t, pool, engine, root.Key)[task].HeldStart
								if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.AwaitingChildren || issue.ChildrenWait == nil ||
									wait.Start != phase.Implementing {
									t.Fatalf("the child wait = %+v, task %s's held start %+v; want its implementing start held", issue, task, wait)
								}
								if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, task); len(starts) != 0 {
									t.Fatalf("task %s's implementer starts while the child is open = %+v, want none", task, starts)
								}
								return wait
							}
							merges := func(task string) {
								t.Helper()
								taskMoves(t, pool, engine, root.Key, task, TriggerImplementationReady, "")
								merging := tasksOf(t, pool, engine, root.Key)
								assertTask(t, merging, task, record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
								pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 44,
									Branch: merging[task].BranchOf(root.Key), Base: "main", HeadSHA: "head-" + task, Failing: []string{}}
								seedPR(t, pool, pr)
								mustSpend(t, "the merge of task "+task+"'s pull request", apply("merged-"+task,
									intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, MergeSHA: "merge-" + task, HeadSHA: pr.HeadSHA}))
								if got := issueAt(t, pool, root.Key); got != phase.Verifying {
									t.Fatalf("%s after the merge of task %s's pull request stands in %s, want verifying", root.Key, task, got)
								}
							}

							switch row.how {
							case stoppedThenLaterVersion:
								mustTake(t, "the owner's stop of the waiting fixing task", apply("stop-fixing", ownersStop(t, root, selection.task)))
								again := laterVersion(t, root.Key, root.Generation, 3, fixing(" Fix the retry and its budget."), need, sibling)
								mustTake(t, "version 3", apply("version-3", again))
								fixText = again.Plan.Tasks[0].Text
							case stoppedThenTodo:
								mustTake(t, "the owner's stop of the waiting fixing task", apply("stop-fixing", ownersStop(t, root, selection.task)))
								mustTake(t, "the owner's stop of the need", apply("stop-need", ownersStop(t, root, "need")))
								if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held {
									t.Fatalf("%s with its fixing task and its need stopped stands in %s, want held", root.Key, issue.Phase)
								}
								mustTake(t, "the person's todo", apply("todo", personsTodo(root.Key)))
							case removedBesideAnother:
								mustTake(t, "version 3", apply("version-3", laterVersion(t, root.Key, root.Generation, 3, need, sibling,
									keyed(t, "c", "", []string{"implementer:c"}, "sibling"))))
								assertTask(t, identity("c", "need", "sibling"), "c", record.TaskWaiting, record.TaskPlace{})
								defectStands("after a version removed the task a return carried it for", 0, false)
								if held {
									mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
								}
								taskMoves(t, pool, engine, root.Key, "need", TriggerImplementationReady, "")
								if held {
									lacks(t, "held sibling implementer", heldStart("sibling").Task, text, earlier, request)
									returnsFromChildren(t, pool, engine, root.Key)
								}
								lacks(t, "sibling implementer", onlyStart("sibling").Task, text, earlier, request)
								taskMoves(t, pool, engine, root.Key, "sibling", TriggerImplementationReady, "")
								lacks(t, "added task's implementer", onlyStart("c").Task, text, earlier, request)
								defectStands("before the merge", 0, false)
								merges("c")
								defectStands("after the merge", 0, false)
								// No merger completes here, so the change starts at the completion's fallback (changeDue).
								engine.cfg.Clock = func() time.Time { return stepClock.Add(MergerCompletionBound) }
								mustSpend(t, "the read of the checks after the merge", apply("read", passingRead(root.Key, root.Generation)))
								if issue := issueOf(t, pool, engine, root.Key); issue.Generation != root.Generation+1 || issue.NextChange != root.Generation+1 {
									t.Fatalf("%s after the read stands at generation %d with next change %d, want the change %d started",
										root.Key, issue.Generation, issue.NextChange, root.Generation+1)
								}
								defectStands("once the next change started", root.Generation+1, false)
								return
							case planReplaced:
								mustTake(t, "the owner's stop of the need", apply("stop-need", ownersStop(t, root, "need")))
								if held {
									mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
								}
								replacing := laterVersion(t, root.Key, root.Generation, 3, keyed(t, "d", " Fix the retry.", []string{"implementer:d"}),
									keyed(t, "e", "", []string{"implementer:e"}, "d"))
								mustTake(t, "version 3", apply("version-3", replacing))
								tasks = identity("d", "e")
								assertTask(t, tasks, "d", record.TaskRunning, stepPlace(1))
								assertTask(t, tasks, "e", record.TaskWaiting, record.TaskPlace{})
								defectStands("after a version replaced the plan", root.Generation, false)
								if held {
									discloses("held first new task's implementer", heldStart("d").Task, replacing.Plan.Tasks[0].Text)
									returnsFromChildren(t, pool, engine, root.Key)
								}
								discloses("first new task's implementer", onlyStart("d").Task, replacing.Plan.Tasks[0].Text)
								taskMoves(t, pool, engine, root.Key, "d", TriggerImplementationReady, "")
								lacks(t, "second new task's implementer", onlyStart("e").Task, text, earlier, request)
								merges("e")
								defectStands("after the merge", root.Generation, true)
								return
							}
							if row.how != needFinishes {
								tasks = identity(selection.task, "need", "sibling")
								assertTask(t, tasks, selection.task, record.TaskWaiting, record.TaskPlace{})
								assertTask(t, tasks, "need", record.TaskRunning, stepPlace(1))
								if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, selection.task); len(starts) != 0 {
									t.Fatalf("the fixing starts before the need finishes again = %+v, want none", starts)
								}
								defectStands("after the restart", root.Generation, false)
							}
							if held {
								mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
							}

							taskMoves(t, pool, engine, root.Key, "need", TriggerImplementationReady, "")

							tasks = identity(selection.task, "need", "sibling")
							assertTask(t, tasks, "need", record.TaskDone, stepPlace(1))
							assertTask(t, tasks, selection.task, record.TaskRunning, stepPlace(1))
							for _, start := range startsOfTask(t, pool, root.Key, claim.RoleImplementer, "need") {
								lacks(t, "need implementer", start.Task, text, earlier, request)
							}
							if held {
								if tasks["need"].HeldStart != (record.HeldStart{}) {
									t.Fatalf("the need holds the start %+v, want none", tasks["need"].HeldStart)
								}
								discloses("held fixing implementer", heldStart(selection.task).Task, fixText)
								lacks(t, "held sibling implementer", heldStart("sibling").Task, text, earlier, request)
								returnsFromChildren(t, pool, engine, root.Key)
							}
							tasks = identity(selection.task, "need", "sibling")
							assertTask(t, tasks, selection.task, record.TaskRunning, stepPlace(1))
							if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.ChildrenWait != nil ||
								tasks[selection.task].HeldStart != (record.HeldStart{}) {
								t.Fatalf("after readiness and any child wait: issue %+v, task %+v; want implementing with no held start",
									issue, tasks[selection.task])
							}
							discloses("fixing implementer", onlyStart(selection.task).Task, fixText)
							lacks(t, "later-ready sibling implementer", onlyStart("sibling").Task, text, earlier, request)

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
