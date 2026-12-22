package workflow

import (
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// intakeSeed is the seed of a run of the plan intake property: LEGION_TEST_PLAN_INTAKE_SEED where
// it is set, to run a failing case again, and the clock otherwise.
func intakeSeed(t *testing.T) int64 {
	t.Helper()
	if s := os.Getenv("LEGION_TEST_PLAN_INTAKE_SEED"); s != "" {
		seed, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatalf("LEGION_TEST_PLAN_INTAKE_SEED=%q: %v", s, err)
		}
		return seed
	}
	return time.Now().UnixNano()
}

// drawnTask is one task the property draws: its steps, where it stands, and the work it holds.
type drawnTask struct {
	planTask
	branch string
	pr     record.PullRequestState
	number int
	run    bool
}

// worked says whether the record holds implementation work of the task: a branch of its own, a
// pull request or a run, the boot opening the run of a running task's step that has none.
func (d drawnTask) worked() bool {
	return d.branch != "" || d.pr != "" || d.run || d.state == record.TaskRunning
}

// drawTasks draws the tasks of a plan in force: a, running at a step, then one or two of b and c in
// any state but held, each with any work its state can hold, and z, waiting with no work, which
// needs them all and merges.
func drawTasks(draw *rand.Rand) []drawnTask {
	states := []record.TaskState{record.TaskWaiting, record.TaskRunning, record.TaskPassed, record.TaskStopped, record.TaskDone}
	ids := []string{"a", "b", "c"}[:2+draw.IntN(2)]
	tasks := make([]drawnTask, 0, len(ids)+1)
	for i, id := range ids {
		task := drawnTask{planTask: planTask{id: id, steps: []string{"implementer:" + id}, agents: []claim.Agent{claim.Agent("impl-" + id)}}}
		if draw.IntN(2) == 0 {
			task.steps, task.agents = append(task.steps, "reviewer:r"+id), append(task.agents, claim.Agent("rev-"+id))
		}
		task.state = states[draw.IntN(len(states))]
		if i == 0 {
			task.state = record.TaskRunning
		}
		switch task.state {
		case record.TaskRunning:
			task.place = stepPlace(1 + draw.IntN(len(task.steps)))
		case record.TaskStopped:
			if draw.IntN(2) == 0 {
				task.place = stepPlace(1 + draw.IntN(len(task.steps)))
			}
		case record.TaskPassed, record.TaskDone:
			task.place = stepPlace(len(task.steps))
		}
		if draw.IntN(2) == 0 {
			task.branch = "legion/LEGION-208." + id
			if draw.IntN(2) == 0 {
				task.pr, task.number = []record.PullRequestState{record.PullRequestOpen, record.PullRequestClosed}[draw.IntN(2)], 10+i
			}
		}
		task.run = task.state != record.TaskRunning && draw.IntN(3) == 0
		tasks = append(tasks, task)
	}
	return append(tasks, drawnTask{planTask: planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: ids,
		state: record.TaskWaiting}})
}

// drawVersion draws a later version over tasks: a new task n is added or not, z needs every task
// the version holds but itself, and each other task is kept as it is, given new text, given new
// steps, or removed. A version refused for a change of a running, passed or done task shows nothing
// of a removal, so those are mostly kept or given new text, and a waiting or stopped task, whose
// removal only the work check refuses, is removed half the time.
func drawVersion(t *testing.T, draw *rand.Rand, tasks []drawnTask) []plan.Task {
	t.Helper()
	var blocks []plan.Task
	var needs []string
	for _, task := range tasks[:len(tasks)-1] {
		change := draw.IntN(4)
		switch task.state {
		case record.TaskWaiting, record.TaskStopped:
			if draw.IntN(2) == 0 {
				change = 3
			} else {
				change = draw.IntN(3)
			}
		case record.TaskDone:
			change = 0
		default:
			if change == 2 {
				change = 1
			}
		}
		switch change {
		case 0:
			blocks = append(blocks, keyed(t, task.id, "", task.steps))
		case 1:
			blocks = append(blocks, keyed(t, task.id, " Again.", task.steps))
		case 2:
			steps := []string{task.steps[0], "reviewer:r" + task.id}
			if len(task.steps) == 2 {
				steps = steps[:1]
			}
			blocks = append(blocks, keyed(t, task.id, "", steps))
		default:
			continue
		}
		needs = append(needs, task.id)
	}
	if draw.IntN(3) == 0 {
		blocks = append(blocks, keyed(t, "n", "", []string{"implementer:n"}))
		needs = append(needs, "n")
	}
	return append(blocks, keyed(t, "z", "", []string{"reviewer:z"}, needs...))
}

// keptWork is what a task with implementation work keeps through a version taken over it: the
// branch it held and the rows of its pull request.
type keptWork struct {
	branch string
	prs    int
}

// Each task with implementation work keeps its work, or the version is refused and changes
// nothing, and no refusal names a task without work as one with work. The property gives
// register_plan's fact (with the route's own check of the version, plan.Refusals, first) over drawn
// plans: task a running, one or two more in any state but held with any work their state can hold,
// and z, which merges, and a later version that keeps, retexts, resteps or removes each task and
// may add one. The root's pull request #42 is taken out first, so each pull request is one the draw
// gave. Where the version is refused, the issue and its plan stand as they stood, and no reason says
// that a task the draw gave no work has implementation work; where it is taken, each task that held
// work is still in the plan, on the branch it held, with its pull request's rows, and the version
// queued no close of a pull request and no removal of a working copy.
//
// The faults it catches are a version that removes a task with implementation work (its control:
// compareVersion without the work check, under which a drawn case whose version removes a waiting
// or stopped task with work is taken and the task's rows go), and a refusal of a task with no work
// (its control: issueWork.of naming every task's state as work). A failing case names its seed,
// which LEGION_TEST_PLAN_INTAKE_SEED runs again.
func TestEachTaskWithImplementationWorkKeepsItsWorkOrTheVersionIsRefused(t *testing.T) {
	t.Parallel()
	seed := intakeSeed(t)
	t.Logf("seed %d", seed)
	for n := range 48 {
		caseSeed := seed + int64(n)
		t.Run(fmt.Sprintf("case %d seed %d", n, caseSeed), func(t *testing.T) {
			t.Parallel()
			versionOverWork(t, rand.New(rand.NewPCG(uint64(caseSeed), 0)))
		})
	}
}

func versionOverWork(t *testing.T, draw *rand.Rand) {
	t.Helper()
	tasks := drawTasks(draw)
	newPool, attests := migratedPool, false
	for _, task := range tasks {
		if task.state == record.TaskPassed {
			newPool, attests = attestationPool, true
			break
		}
	}
	pool, engine := newPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	execSQL(t, pool, `delete from pull_requests where number = 42`)
	rows := make([]planTask, len(tasks))
	for i, task := range tasks {
		rows[i] = task.planTask
	}
	if attests {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true)
		})
	}
	seedTasks(t, pool, root.Key, root.Generation, rows...)
	for i := range tasks {
		task := &tasks[i]
		if task.branch != "" {
			task.branch = giveTaskBranch(t, pool, root.Key, root.Generation, task.id)
		} else if task.place.Started() {
			task.branch = taskBranch(t, pool, root.Key, task.id)
		}
		if task.pr != "" {
			seedPR(t, pool, record.PullRequest{State: task.pr, Issue: root.Key, Repo: "sjawhar/legion", Number: task.number,
				Branch: task.branch, Base: "main", HeadSHA: "head-" + task.id, Failing: []string{}})
		}
		if task.run {
			seedRun(t, pool, root.Key, root.Generation, task.id, 1, claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), false)
		}
	}
	blocks := drawVersion(t, draw, tasks)
	t.Logf("tasks %+v; version %+v", tasks, blocks)
	version := laterVersion(t, root.Key, root.Generation, 2, blocks...)
	if refused := plan.Refusals(version.Plan, engine.cfg.Deployment); len(refused) != 0 {
		t.Logf("the route refuses the version: %+v", refused)
		return
	}
	apply := applyFacts(t, pool, engine)
	// The boot's open of each run no start counted comes before the fact, so the standing read
	// before it is read after that open.
	bootBefore(t, pool, engine)
	before := planStandingOf(t, pool, engine, root.Key, root.Generation)
	kept := map[string]keptWork{}
	for _, task := range tasks {
		if task.worked() {
			kept[task.id] = keptWork{branch: task.branch, prs: pullRequestRows(t, pool, task.number)}
		}
	}

	result := apply(planID(root.Key, root.Generation, 2), version)

	if result.Refusal != nil {
		t.Logf("refused: %s", result.Refusal.Message)
		if after := planStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(after, before) {
			t.Fatalf("the refused version changed the issue or its plan:\n before %+v (issue %+v)\n after  %+v (issue %+v)", before, before.issue, after, after.issue)
		}
		// A task the draw gave no work is named only where it passed, by the refusal of a change of
		// a task that stands at its place (plan.RunningTaskChanged): a running task is drawn with work.
		for _, reason := range result.Refusal.Reasons {
			for _, task := range tasks {
				if reason.Task == task.id && !task.worked() && (task.state != record.TaskPassed || reason != plan.RunningTaskChanged(task.id)) {
					t.Fatalf("the refusal gives task %s, drawn with no work, the reason %q", task.id, reason.Reason)
				}
			}
		}
		return
	}
	after := tasksOf(t, pool, engine, root.Key)
	for _, task := range tasks {
		work, worked := kept[task.id]
		if !worked {
			continue
		}
		stored, ok := after[task.id]
		if !ok {
			t.Fatalf("task %s held implementation work and the version taken removed it", task.id)
		}
		now := keptWork{branch: stored.Branch, prs: pullRequestRows(t, pool, task.number)}
		if work.branch == "" {
			// A restart gives a task that held no branch its first one; that takes no work away.
			now.branch = ""
		}
		if now != work {
			t.Fatalf("task %s held implementation work and holds %+v after the version taken, want %+v as it stood", task.id, now, work)
		}
	}
	for _, kind := range []record.OutboxKind{record.OutboxKindTaskPullRequestsClose, record.OutboxKindTaskCopyRemove} {
		if queued := issueOutboxOf(t, pool, root.Key, string(kind)); len(queued) != 0 {
			t.Fatalf("the version taken queued %d rows of %s, want none", len(queued), kind)
		}
	}
}
