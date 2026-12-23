package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

const (
	pathsRoot, pathsChild = "LEGION-208", "LEGION-209"
	pathsArtifact         = "6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80"
)

// todaysDefaultRoles is the roles of the steps of a project that names no default_steps, in their
// order: today's line up to the owner's acceptance. todaysDefaultWords is those steps as the plan
// writes them (plan.Written), with the tester before the reviewer.
var todaysDefaultRoles = []string{"planner", "implementer", "tester", "reviewer", "acceptance"}

var todaysDefaultWords = []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}

// architectClaim is the claim of the architect of the tree of root, the owner who gives every plan
// of these tests (record.ArchitectOfTree).
func architectClaim(t *testing.T, root string) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// rootArchitectsRead is what an architect route reads of key for the architect of key's tree
// root (api's architectForIssue and openStep): that architect's claim, the issue's generation and
// the run of the step it stands in, which sign_off and request_backward_move name on their facts.
func rootArchitectsRead(t *testing.T, pool *pgxpool.Pool, key string) (claim.Token, uint64, record.StepEntry) {
	t.Helper()
	recorded := issue(t, pool, key)
	return architectClaim(t, recorded.Tree), recorded.Generation, openStepOf(t, pool, key)
}

// openStepOf is the run of the step key stands in, as an architect route reads it
// (record.Store.OpenStep), in a transaction of its own.
func openStepOf(t *testing.T, pool *pgxpool.Pool, key string) record.StepEntry {
	t.Helper()
	var entry record.StepEntry
	inTx(t, pool, func(tx pgx.Tx) {
		recorded, err := record.NewStore().Issue(context.Background(), tx, key)
		if err != nil || recorded == nil {
			t.Fatalf("read %s: %v (recorded %t)", key, err, recorded != nil)
		}
		if entry, err = record.NewStore().OpenStep(context.Background(), tx, key, recorded.Generation, ""); err != nil {
			t.Fatalf("read the open step of %s: %v", key, err)
		}
	})
	return entry
}

// ownersPlanRows is the plan `implementer reviewer` that the architect of root gave for key at
// generation: version 1 of one document, its one task a standing as task says.
func ownersPlanRows(t *testing.T, key, root string, generation uint64, task record.PlanTask) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	t.Helper()
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: pathsArtifact, Source: record.PlanSourceOwner,
		GivenBy: architectClaim(t, root), GivenAt: fixedNow.Add(-time.Hour)}
	task.Issue, task.Generation, task.Task, task.PlanVersion, task.BlockText = key, generation, "a", 1, "Build the widget."
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	return version, []record.PlanTask{task}, steps
}

// seedOwnersPlan replaces the plan of key's run at generation, the default plan its seed wrote
// where it wrote one, with ownersPlanRows, and answers the plan as the store reads it back. A
// running or stopped task of an issue the record holds at generation, not done, is placed by the
// issue's own phase (seedIssueAt), not by task.Place, and a stopped one then takes task's
// StoppedReason (record.Store.StopTask).
func seedOwnersPlan(t *testing.T, pool *pgxpool.Pool, key, root string, generation uint64, task record.PlanTask) *record.StoredPlan {
	t.Helper()
	version, tasks, steps := ownersPlanRows(t, key, root, generation, task)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			t.Fatalf("read %s before replacing its plan: %v", key, err)
		}
		place := issue != nil && issue.Generation == generation && issue.Phase != phase.Done &&
			(task.State == record.TaskRunning || task.State == record.TaskStopped)
		if err := records.DeletePlan(ctx, tx, key, generation); err != nil {
			t.Fatalf("replace the seeded default plan of %s: %v", key, err)
		}
		if place {
			tasks[0].State, tasks[0].Place, tasks[0].StoppedReason = record.TaskWaiting, record.TaskPlace{}, ""
		}
		if err := records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			t.Fatalf("seed the plan of %s at generation %d: %v", key, generation, err)
		}
		if place {
			if err := seedIssueAt(ctx, tx, records, *issue, issue.Phase); err != nil {
				t.Fatalf("place %s on its owner's plan: %v", key, err)
			}
			if task.State == record.TaskStopped && task.StoppedReason != "" {
				if err := records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, generation, "a"), task.StoppedReason); err != nil {
					t.Fatalf("seed the owner's stopped reason for %s: %v", key, err)
				}
			}
		}
	})
	return storedPlanAt(t, pool, key, generation)
}

// seedDefaultPlan records the plan of the default steps that key's run at generation took at its
// first step, its one task default done: a run of this release whose owner gave no plan.
func seedDefaultPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	version := record.PlanVersion{Issue: key, Generation: generation, Source: record.PlanSourceDefault, GivenAt: fixedNow.Add(-time.Hour)}
	tasks := []record.PlanTask{{Issue: key, Generation: generation, Task: "default", BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskDone}}
	types := []plan.Type{plan.TypePlanning, plan.TypeImplementation, plan.TypeTesting, plan.TypeReview, plan.TypeReview}
	steps := make([]record.PlanStep, len(todaysDefaultRoles))
	for i, role := range todaysDefaultRoles {
		steps[i] = record.PlanStep{Issue: key, Generation: generation, Task: "default", Position: i + 1, Role: role, Type: types[i]}
	}
	steps[4].AgentKey = "owner"
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPlan(context.Background(), tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the default plan of %s at generation %d: %v", key, generation, err)
		}
	})
}

// storedPlanAt is the plan of key's run at generation, nil where it holds no plan rows.
func storedPlanAt(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) *record.StoredPlan {
	t.Helper()
	var stored *record.StoredPlan
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if stored, err = record.NewStore().Plan(context.Background(), tx, key, generation); err != nil {
			t.Fatalf("read the plan of %s at generation %d: %v", key, generation, err)
		}
	})
	return stored
}

// workerStarts is each start of a phase worker that carries work queued on key, as
// `role/phase@generation`, oldest first (effects leaves out the task-less ones). The architect's
// start names no phase, so it is not among them.
func workerStarts(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var starts []string
	for _, got := range effects(t, pool) {
		if request, ok := got.payload.(record.SuperviseRequest); ok && got.issue == key && request.Op == "start" && request.Phase != "" {
			starts = append(starts, fmt.Sprintf("%s/%s@%d", request.Role, request.Phase, request.Generation))
		}
	}
	return starts
}

// stepRoles is the roles of the steps of task in stored, in their order.
func stepRoles(stored *record.StoredPlan, task string) []string {
	var roles []string
	for _, step := range stored.Steps[task] {
		roles = append(roles, step.Role)
	}
	return roles
}

// assertTakesOwnersPlan fails unless key's run at generation stands at its first step, implementing,
// on the owner's plan carried from its start (record.Store's CarryPlan without carried): version 1
// of the owner's document, given by the architect of root, its task a running at step 1 with every
// count 0, and its steps implementer and reviewer, no review read; and unless the one worker start
// queued is the implementer's of that generation, so no planner starts.
func assertTakesOwnersPlan(t *testing.T, pool *pgxpool.Pool, key, root string, generation uint64) {
	t.Helper()
	if got := issue(t, pool, key); got.Generation != generation || got.Phase != phase.Implementing || got.Hold != nil {
		t.Fatalf("%s = generation %d in %s (hold %+v), want generation %d implementing, the first step of its owner's plan",
			key, got.Generation, got.Phase, got.Hold, generation)
	}
	stored := storedPlanAt(t, pool, key, generation)
	if stored == nil {
		t.Fatalf("%s at generation %d holds no plan rows, want its owner's plan carried", key, generation)
	}
	if v := stored.Version; v.Source != record.PlanSourceOwner || v.Version != 1 || v.ArtifactID != pathsArtifact || v.GivenBy != architectClaim(t, root) {
		t.Fatalf("the version in force of %s at generation %d = %+v, want version 1 of %s given by the architect of %s", key, generation, v, pathsArtifact, root)
	}
	if len(stored.Tasks) != 1 {
		t.Fatalf("the tasks of %s at generation %d = %+v, want the one task a", key, generation, stored.Tasks)
	}
	task := stored.Tasks[0]
	if task.Task != "a" || task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) ||
		task.Counts.Pass != 0 || len(task.Counts.BackwardMoves) != 0 {
		t.Fatalf("task a of %s at generation %d = %+v, want it running at step 1 with every count 0, carried from its start", key, generation, task)
	}
	if got := stepRoles(stored, "a"); !reflect.DeepEqual(got, []string{"implementer", "reviewer"}) {
		t.Fatalf("the steps of task a = %v, want implementer and reviewer", got)
	}
	if got, want := workerStarts(t, pool, key), []string{fmt.Sprintf("implementer/implementing@%d", generation)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the worker starts of %s = %v, want %v: the first step of the owner's plan, and no planner", key, got, want)
	}
}

// assertTakesDefaultSteps fails unless key's run at generation stands at planning on the project's
// default steps, stored at its first step, and the one worker start queued is the planner's
// of that generation: today's line.
func assertTakesDefaultSteps(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	if got := issue(t, pool, key); got.Generation != generation || got.Phase != phase.Planning || got.Hold != nil {
		t.Fatalf("%s = generation %d in %s (hold %+v), want generation %d planning, the first of the default steps",
			key, got.Generation, got.Phase, got.Hold, generation)
	}
	stored := storedPlanAt(t, pool, key, generation)
	if stored == nil || stored.Version.Source != record.PlanSourceDefault || stored.Version.Version != 0 || stored.Version.GivenBy != "" ||
		len(stored.Tasks) != 1 || stored.Tasks[0].Task != "default" || stored.Tasks[0].State != record.TaskRunning ||
		stored.Tasks[0].Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("the plan of %s at generation %d = %+v, want the default steps, their task running at step 1", key, generation, stored)
	}
	if got := stepRoles(stored, "default"); !reflect.DeepEqual(got, todaysDefaultRoles) {
		t.Fatalf("the default steps of %s = %v, want %v", key, got, todaysDefaultRoles)
	}
	if got := plan.Written(record.NamedSteps(stored.Steps["default"])); !reflect.DeepEqual(got, todaysDefaultWords) {
		t.Fatalf("the default steps of %s are written %q, want %q", key, got, todaysDefaultWords)
	}
	if got, want := workerStarts(t, pool, key), []string{fmt.Sprintf("planner/planning@%d", generation)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the worker starts of %s = %v, want %v", key, got, want)
	}
}

// assertPlanUnchanged fails unless the plan of key at generation is still want: a new run copies
// the plan of an earlier one, and leaves it as it was.
func assertPlanUnchanged(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, want *record.StoredPlan) {
	t.Helper()
	if got := storedPlanAt(t, pool, key, generation); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan of %s at generation %d = %+v, want it as it was: %+v", key, generation, got, want)
	}
}

// liveTreeWithDoneChild records the tree of pathsRoot running, implementing on a slot of its own
// with its design gate approved, and pathsChild done at generation 1 beneath it, and answers an
// admission with a slot to spare, so a run the child opens takes a slot of its own at once. The
// child closed with no merge in its record, and a person confirmed that its work never merged
// (D17), so each path's todo re-enters it as today.
func liveTreeWithDoneChild(t *testing.T, pool *pgxpool.Pool) *Admission {
	t.Helper()
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedSlottedInPhase(t, pool, testProject, pathsRoot, "A", phase.Implementing, nil)
	seedGate(t, pool, record.DesignGate{Issue: pathsRoot, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: new(1)})
	parent := pathsRoot
	putIssue(t, pool, record.Issue{Key: pathsChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: pathsRoot,
		Project: testProject, Title: "child", Parent: &parent, Phase: phase.Done, Generation: 1, Status: "done", Rank: "B", LastDispatchSeq: 2})
	confirmNeverMerged(t, pool, pathsChild)
	return admission
}

// rerunChild is rerun_child on pathsChild (ownTodoOnChild).
func rerunChild(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	ownTodoOnChild(t, pool, admission, "rerun")
}

// ownTodoOnChild is the daemon's own todo on pathsChild, which rerun_child and release_children
// make: the route writes todo on the child in Dispatch and applies the event its own write makes
// in the request (api's recordOwnStatusWrite).
func ownTodoOnChild(t *testing.T, pool *pgxpool.Pool, admission *Admission, route string) {
	t.Helper()
	parent := pathsRoot
	written := dispatch.Issue{Key: pathsChild, Project: testProject, Title: "child", Status: "todo", Parent: &parent, Rank: "B",
		LastSeq: 3, ResolvedRepo: "acme/widgets"}
	event := intake.OwnStatusWrite(written, "", "")
	fact := intake.ObservedIssue(written)
	fact.Delivered = &event
	if _, err := applyRankedFact(t, context.Background(), pool, "api", "status/own-write/"+route, fact, admission.engine, admission); err != nil {
		t.Fatalf("apply the %s of %s: %v", route, pathsChild, err)
	}
}

// personsTodo is a person's move of pathsChild to todo in Dispatch, as its live event carries it.
func personsTodo(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "child-todo", intake.DispatchIssue{Key: pathsChild, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: pathsRoot, Rank: "B"}, admission.engine)
}

// assertChildStarted fails unless the tree's architect was told the child runs again and that it
// starts its first step, first.
func assertChildStarted(t *testing.T, pool *pgxpool.Pool, first phase.Phase) {
	t.Helper()
	want := []string{pathsChild + " is todo; it runs again under " + pathsRoot,
		fmt.Sprintf("%s starts %s under %s: it reached the front of the waiting line and took an admission slot", pathsChild, first, pathsRoot) + childStartedOwnership}
	if got := joinedNotices(t, pool, pathsChild); !reflect.DeepEqual(got, want) {
		t.Fatalf("the child-status notices of %s = %q, want %q", pathsChild, got, want)
	}
}

// lingeringRoot records pathsRoot done at generation 1, lingering after its close, holding no slot.
func lingeringRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	pathsRootUntil(t, pool, fixedNow.Add(time.Hour))
}

// pathsRootUntil records pathsRoot done at generation 1 with its linger's deadline at until,
// holding no slot.
func pathsRootUntil(t *testing.T, pool *pgxpool.Pool, until time.Time) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: pathsRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: pathsRoot,
		Project: testProject, Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", HandedOver: true, LingerUntil: &until, LastDispatchSeq: 1})
}

// readmitAndOpen is a person's todo on the lingering or closed pathsRoot, which re-admits it as
// generation 2 with its architect started (readmitPathsRoot), and then the opening of its design
// gate, which starts its first step (the workflow's gateOpened).
func readmitAndOpen(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	readmitPathsRoot(t, pool, admission)
	applyFact(t, pool, admission, "root-gate", intake.GateRegistered{Issue: pathsRoot, ArtifactID: "artifact-root", Version: 3, ApprovedVersion: 3,
		ApprovedMark: record.EventMark{Seq: 9, At: reviewedAt}})
}

// readmitPathsRoot is a person's todo on the lingering or closed pathsRoot, which re-admits it as
// generation 2 with its architect started (readmit, not carried), at admitted before its first
// step. The root closed with no merge in its record, so the person first confirms that its work
// never merged (D17).
func readmitPathsRoot(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	confirmNeverMerged(t, pool, pathsRoot)
	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: pathsRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: handed}, admission.engine)
	if got := issue(t, pool, pathsRoot); got.Generation != 2 || got.Phase != phase.Admitted || got.LingerUntil != nil {
		t.Fatalf("re-admitted %s = %#v, want generation 2 at admitted with no linger: the fixture must re-admit the root", pathsRoot, got)
	}
}

// orphanOfLingeringTree records pathsChild at generation 1 of pathsRoot's tree, whose linger has
// ended, standing as shape says, with its open pull request and its hand-over, and answers the
// event of the hand-over that carries its run to a root of its own (readmit with carry).
func orphanOfLingeringTree(t *testing.T, pool *pgxpool.Pool, shape func(*record.Issue)) intake.DispatchIssue {
	t.Helper()
	// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
	pathsRootUntil(t, pool, fixedNow.Add(-time.Hour))
	parent := pathsRoot
	child := record.Issue{Key: pathsChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: pathsRoot, Project: testProject,
		Title: pathsChild, Parent: &parent, Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}
	shape(&child)
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		for _, put := range []error{
			seedPut(ctx, tx, records, child),
			records.PutGate(ctx, tx, record.DesignGate{Issue: pathsRoot, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 2, ApprovedVersion: new(2)}),
			records.PutPullRequest(ctx, tx, record.PullRequest{Issue: pathsChild, Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head-42",
				Generation: 1, State: record.PullRequestOpen}),
			records.PutHandover(ctx, tx, record.Handover{Issue: pathsChild, Tree: pathsRoot, Generation: 1}),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})
	return intake.DispatchIssue{Key: pathsChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: pathsChild,
		Parent: pathsRoot, Rank: "B", HandedOver: true, DaemonActor: true}
}

// assertCarriedOrphan fails unless pathsChild is a root of its own at generation 2 that still
// stands where its run stood, at want, with the hold it had.
func assertCarriedOrphan(t *testing.T, pool *pgxpool.Pool, want phase.Phase, hold *record.Hold) {
	t.Helper()
	if got := issue(t, pool, pathsChild); got.Tree != pathsChild || got.Generation != 2 || got.Phase != want || !reflect.DeepEqual(got.Hold, hold) {
		t.Fatalf("handed-over %s = tree %s, generation %d, %s (hold %+v), want its own tree at generation 2, still %s (hold %+v)",
			pathsChild, got.Tree, got.Generation, got.Phase, got.Hold, want, hold)
	}
}

// carriedPlan is stored as it stands at generation 1, copied to generation 2 with each task where
// it stood and each role of the plan (record.Store's CarryPlan with carried), each task's id the
// one the plan at generation 2 holds, read once.
func carriedPlan(t *testing.T, pool *pgxpool.Pool, stored *record.StoredPlan) *record.StoredPlan {
	t.Helper()
	carried := &record.StoredPlan{Version: stored.Version, Steps: map[string][]record.PlanStep{}, Roles: []record.PlanRole{}}
	carried.Version.Generation = 2
	inTx(t, pool, func(tx pgx.Tx) {
		read, err := record.NewStore().Plan(context.Background(), tx, stored.Version.Issue, 2)
		if err != nil {
			t.Fatalf("read the plan of %s at generation 2: %v", stored.Version.Issue, err)
		}
		for _, task := range stored.Tasks {
			row, ok := read.TaskOf(task.Task)
			if !ok {
				t.Fatalf("read task %s of %s at generation 2: the plan holds no such task", task.Task, task.Issue)
			}
			task.Generation, task.ID = 2, row.ID
			carried.Tasks = append(carried.Tasks, task)
		}
	})
	for task, steps := range stored.Steps {
		for _, step := range steps {
			step.Generation = 2
			carried.Steps[task] = append(carried.Steps[task], step)
		}
	}
	for _, role := range stored.Roles {
		role.Generation = 2
		carried.Roles = append(carried.Roles, role)
	}
	return carried
}

// Each path that opens a generation of an issue says what happens to its plan, and each
// subtest asserts the first step that starts. A rerun of a child (rerun_child), a person's move
// of a done child to todo and the re-admission of a root that carries no run open a run whose
// first step takes the newest plan its owner gave, of any generation, from its start: generation
// 2 starts at implementing, the first step of `implementer reviewer`, with every count 0, and no
// planner starts (the workflow's planFirstStep, at StartFirstPhase and gateOpened). Each one's
// control is the same path for an issue whose last run took the default steps, because its owner
// gave no plan: generation 2 starts planning on the default steps. A carried orphan, handed over
// with its run, goes on at the step it stood at: generation 2 stands at reviewing with the task
// at the same place and counts (CarryPlan with carried, in readmit), and the reviewer is the step
// that starts; its control is a carried orphan held for its stopped task, which stays held with
// its task stopped and starts no step. The twin: an issue that ran before the release holds no
// plan its owner gave, and each path goes on as today on the default steps: a new run starts
// planning, and a carried orphan carries the default plan its seed wrote and goes on at its phase.
func TestEachPathThatOpensAGenerationSaysItsPlan(t *testing.T) {
	t.Parallel()
	childPaths := []struct {
		name string
		open func(*testing.T, *pgxpool.Pool, *Admission)
	}{
		{"a rerun of a child", rerunChild},
		{"a person's move of a done child to todo", personsTodo},
	}
	for _, path := range childPaths {
		t.Run(path.name+" takes its owner's newest plan from its start", func(t *testing.T) {
			pool := migratedPool(t)
			admission := liveTreeWithDoneChild(t, pool)
			old := seedOwnersPlan(t, pool, pathsChild, pathsRoot, 1, record.PlanTask{State: record.TaskDone,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Counts: record.ReturnCounts{Pass: 1}})

			path.open(t, pool, admission)

			assertTakesOwnersPlan(t, pool, pathsChild, pathsRoot, 2)
			assertPlanUnchanged(t, pool, pathsChild, 1, old)
			assertChildStarted(t, pool, phase.Implementing)
		})
		t.Run(path.name+", control: a child whose last run took the default steps starts planning on them", func(t *testing.T) {
			pool := migratedPool(t)
			admission := liveTreeWithDoneChild(t, pool)
			seedDefaultPlan(t, pool, pathsChild, 1)

			path.open(t, pool, admission)

			assertTakesDefaultSteps(t, pool, pathsChild, 2)
			assertChildStarted(t, pool, phase.Planning)
		})
	}

	t.Run("a re-admission of a root, not carried, takes its owner's newest plan from its start", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		old := seedOwnersPlan(t, pool, pathsRoot, pathsRoot, 1, record.PlanTask{State: record.TaskDone,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Counts: record.ReturnCounts{Pass: 1}})

		readmitAndOpen(t, pool, admission)

		assertTakesOwnersPlan(t, pool, pathsRoot, pathsRoot, 2)
		assertPlanUnchanged(t, pool, pathsRoot, 1, old)
	})
	t.Run("a re-admission of a root, control: a root whose last run took the default steps starts planning on them", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedDefaultPlan(t, pool, pathsRoot, 1)

		readmitAndOpen(t, pool, admission)

		assertTakesDefaultSteps(t, pool, pathsRoot, 2)
	})

	t.Run("a new generation takes serial defaults and leaves the stored joined generation unchanged", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedDefaultPlan(t, pool, pathsRoot, 1)
		if _, err := pool.Exec(t.Context(), `update plan_steps set together = true
			where issue = $1 and generation = 1 and task = 'default' and position = 4`, pathsRoot); err != nil {
			t.Fatalf("seed the earlier generation's stored join: %v", err)
		}
		old := storedPlanAt(t, pool, pathsRoot, 1)

		readmitAndOpen(t, pool, admission)

		assertTakesDefaultSteps(t, pool, pathsRoot, 2)
		assertPlanUnchanged(t, pool, pathsRoot, 1, old)
	})

	t.Run("a carried orphan goes on at the step it stood at, with the same place and counts", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		handover := orphanOfLingeringTree(t, pool, func(*record.Issue) {})
		old := seedOwnersPlan(t, pool, pathsChild, pathsRoot, 1, record.PlanTask{State: record.TaskRunning,
			Place:  record.TaskPlace{Kind: record.PlaceStep, Position: 2},
			Counts: record.ReturnCounts{Pass: 2, BackwardMoves: map[string]int{"reviewing-implementing": 1}}})

		apply(t, pool, admission, "handover", handover, admission.engine)

		assertCarriedOrphan(t, pool, phase.Reviewing, nil)
		if got, want := storedPlanAt(t, pool, pathsChild, 2), carriedPlan(t, pool, old); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan of the carried orphan at generation 2 = %+v, want its task where it stood, with its place and counts: %+v", got, want)
		}
		assertPlanUnchanged(t, pool, pathsChild, 1, old)
		if got, want := workerStarts(t, pool, pathsChild), []string{"reviewer/reviewing@2"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the worker starts of the carried orphan = %v, want %v: the step it stood at, and no first step", got, want)
		}
	})
	t.Run("a carried orphan, control: one held for its stopped task stays held and starts no step", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		hold := &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}
		handover := orphanOfLingeringTree(t, pool, func(child *record.Issue) { child.Phase, child.Hold = phase.Held, hold })
		old := seedOwnersPlan(t, pool, pathsChild, pathsRoot, 1, record.PlanTask{State: record.TaskStopped, StoppedReason: "The owner stopped it.",
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		hold = issue(t, pool, pathsChild).Hold

		apply(t, pool, admission, "handover", handover, admission.engine)

		assertCarriedOrphan(t, pool, phase.Held, hold)
		if got, want := storedPlanAt(t, pool, pathsChild, 2), carriedPlan(t, pool, old); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan of the held orphan at generation 2 = %+v, want its task stopped where it stood: %+v", got, want)
		}
		if got := workerStarts(t, pool, pathsChild); len(got) != 0 {
			t.Fatalf("the worker starts of the held orphan = %v, want none", got)
		}
	})

	t.Run("a tree readmission resets only legacy phases-owned counts", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			owner  bool
			legacy bool
		}{
			{name: "owner plan", owner: true},
			{name: "native default"},
			{name: "converted started no-plan", legacy: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
				lingeringRoot(t, pool)
				parent := pathsRoot
				putIssue(t, pool, record.Issue{Key: pathsChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: testProject, Title: pathsChild, Tree: pathsRoot, Parent: &parent, Phase: phase.Reviewing,
					Generation: 2, Status: "needs_review", Rank: "B", LastDispatchSeq: 1})
				counts := record.ReturnCounts{Pass: 3, BackwardMoves: map[string]int{"reviewing-implementing": 2}}
				if tc.owner {
					seedOwnersPlan(t, pool, pathsChild, pathsRoot, 2, record.PlanTask{State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Counts: counts})
				}
				old := seedOwnersPlan(t, pool, pathsChild, pathsRoot, 1, record.PlanTask{State: record.TaskDone,
					Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Counts: counts})
				inTx(t, pool, func(tx pgx.Tx) {
					ctx, records := context.Background(), record.NewStore()
					if !tc.owner {
						if err := records.PutReturnCounts(ctx, tx, pathsChild, 2, "default", counts); err != nil {
							t.Fatalf("write the returning member's counts: %v", err)
						}
					}
					if tc.legacy {
						if _, err := tx.Exec(ctx, `update plan_tasks set legacy_phase_counts = true where issue = $1 and generation = 2`, pathsChild); err != nil {
							t.Fatalf("seed the converted started generation's provenance: %v", err)
						}
					}
				})

				readmitAndOpen(t, pool, admission)

				assertPlanUnchanged(t, pool, pathsChild, 1, old)
				if got := issue(t, pool, pathsChild); got.Generation != 2 {
					t.Fatalf("the returning member's generation = %d, want 2: only its tree's run starts again", got.Generation)
				}
				current := storedPlanAt(t, pool, pathsChild, 2)
				if current == nil || len(current.Tasks) != 1 {
					t.Fatalf("the returning member's current plan = %+v, want its one task", current)
				}
				want := counts
				if tc.legacy {
					want = record.ReturnCounts{Pass: counts.Pass}
				}
				if got := current.Tasks[0].Counts; !reflect.DeepEqual(got, want) {
					t.Fatalf("the returning member's current counts = %+v, want %+v", got, want)
				}
			})
		}
	})

	t.Run("an issue that ran before the release goes on as today on each path", func(t *testing.T) {
		for _, path := range childPaths {
			t.Run(path.name+" starts planning on the default steps", func(t *testing.T) {
				pool := migratedPool(t)
				admission := liveTreeWithDoneChild(t, pool)

				path.open(t, pool, admission)

				assertTakesDefaultSteps(t, pool, pathsChild, 2)
				assertChildStarted(t, pool, phase.Planning)
				if got := storedPlanAt(t, pool, pathsChild, 1); got != nil {
					t.Fatalf("the run before the release holds the plan %+v, want none", got)
				}
			})
		}
		t.Run("a re-admission of a root starts planning on the default steps", func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			lingeringRoot(t, pool)

			readmitAndOpen(t, pool, admission)

			assertTakesDefaultSteps(t, pool, pathsRoot, 2)
		})
		t.Run("a carried orphan keeps its backfilled default plan and goes on at its phase", func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			handover := orphanOfLingeringTree(t, pool, func(*record.Issue) {})
			old := storedPlanAt(t, pool, pathsChild, 1)

			apply(t, pool, admission, "handover", handover, admission.engine)

			assertCarriedOrphan(t, pool, phase.Reviewing, nil)
			if got, want := storedPlanAt(t, pool, pathsChild, 2), carriedPlan(t, pool, old); !reflect.DeepEqual(got, want) {
				t.Fatalf("the carried orphan's backfilled plan = %+v, want its default task carried unchanged: %+v", got, want)
			}
			if got, want := workerStarts(t, pool, pathsChild), []string{"reviewer/reviewing@2"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the worker starts of the carried orphan = %v, want %v", got, want)
			}
		})
	})
}

// A plan given at generation 0 for an issue the daemon never recorded waits through its giver's
// tree leaving the workflow: the root closes, its linger ends, and a person sets it todo
// again. The rows at generation 0 are still there, because the token of a tree's architect comes
// from the key of its root and a re-admitted root has the same one, and the re-admitted root's
// release of the issue starts it at implementing, the first step of that plan, with no notice of
// a plan not taken. The control: the same release of an issue its owner gave no plan starts
// planning on the default steps.
func TestAPlanGivenBeforeTheIssueIsRecordedWaitsThroughTheRootsReadmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		given bool
	}{
		{name: "the plan at generation 0 starts the released issue at implementing", given: true},
		{name: "control: an issue its owner gave no plan starts planning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
			lingeringRoot(t, pool)
			var waiting *record.StoredPlan
			if tc.given {
				waiting = seedOwnersPlan(t, pool, pathsChild, pathsRoot, 0, record.PlanTask{State: record.TaskWaiting})
			}
			if _, err := applyRankedFact(t, context.Background(), pool, "timer", "linger-ends", intake.LingerExpired{Issue: pathsRoot, Generation: 1},
				admission.engine, admission); err != nil {
				t.Fatalf("apply the end of the linger: %v", err)
			}
			closes := 0
			for _, got := range effects(t, pool) {
				if request, ok := got.payload.(record.SuperviseRequest); ok && got.issue == pathsRoot && request.Op == "tree_close" && request.Linger == 1 {
					closes++
				}
			}
			if closes != len(claim.Roles) {
				t.Fatalf("the end of the linger of %s queued %d tree closes, want one for each role (%d): the fixture must close the tree", pathsRoot, closes, len(claim.Roles))
			}
			readmitAndOpen(t, pool, admission)
			assertPlanUnchanged(t, pool, pathsChild, 0, waiting)
			if maybeIssue(t, pool, pathsChild) != nil {
				t.Fatalf("%s is recorded before its release, want it unrecorded", pathsChild)
			}

			// The architect's release_children writes todo on the issue (api's enterTodoChild).
			ownTodoOnChild(t, pool, admission, "release")

			if !tc.given {
				assertTakesDefaultSteps(t, pool, pathsChild, 2)
				return
			}
			assertTakesOwnersPlan(t, pool, pathsChild, pathsRoot, 2)
			assertPlanUnchanged(t, pool, pathsChild, 0, waiting)
			for _, got := range effects(t, pool) {
				if notice, ok := got.payload.(record.Notice); ok && notice.Kind == "plan-not-taken" {
					t.Fatalf("the release told %+v, want no plan passed over", notice)
				}
			}
		})
	}
}

// A re-admission of a root runs a task held at the generation it leaves again where it stands: the
// root's new generation starts at admitted with no hold, and nothing moves the task of the run it
// leaves (readmit), so the task held there, at its reviewer's step for its owner's escalation, is
// released at that run (workflow's ReleaseHeldTasks), running at its place with no hold reason, as
// the end of any hold leaves its task, while the new generation takes its owner's plan from its
// start.
//
// The fault it catches is a re-admission that ends the root's hold and leaves its task held (its
// control: readmit without ReleaseHeldTasks, which leaves task a of generation 1 held for
// escalated).
func TestAReadmittedRootRunsItsHeldTaskAgainWhereItStands(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lingeringRoot(t, pool)
	seedOwnersPlan(t, pool, pathsRoot, pathsRoot, 1, record.PlanTask{State: record.TaskRunning,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}})
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := recordtest.SeedHeldTask(context.Background(), tx, storedTaskID(t, tx, records, pathsRoot, 1, "a"), record.HoldEscalated); err != nil {
			t.Fatalf("seed task a of %s at generation 1 held: %v", pathsRoot, err)
		}
	})

	readmitAndOpen(t, pool, admission)

	left := storedPlanAt(t, pool, pathsRoot, 1)
	if left == nil || len(left.Tasks) != 1 {
		t.Fatalf("the plan of %s at generation 1 = %+v, want its one task", pathsRoot, left)
	}
	if task := left.Tasks[0]; task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) || task.HoldReason != "" {
		t.Fatalf("task a of the run %s left is %s at %+v for %q, want it running at step 2 with no hold reason", pathsRoot, task.State, task.Place, task.HoldReason)
	}
	assertTakesOwnersPlan(t, pool, pathsRoot, pathsRoot, 2)
}

// seedTwoTasks replaces the plan of key's run at generation, the default plan its seed wrote where
// it wrote one, with the plan of two tasks that the architect of root gave, a and b, each of
// `implementer reviewer`, b needing needs and each standing as given, and answers the plan as the
// store reads it back. The rows are written directly, as an earlier release could write them, so
// two tasks that no task needs, which intake refuses (plan.Supported), stand as given. An issue the
// record holds at generation, not done, has its copy written over the rows (seedIssueAt), where a
// plan of several tasks stands as the test put its tasks.
func seedTwoTasks(t *testing.T, pool *pgxpool.Pool, key, root string, generation uint64, a, b record.PlanTask, needs ...string) *record.StoredPlan {
	t.Helper()
	version, tasks, steps := ownersPlanRows(t, key, root, generation, a)
	b.Issue, b.Generation, b.Task, b.PlanVersion, b.BlockText, b.Needs = key, generation, "b", 1, "Build the gadget.", needs
	tasks = append(tasks, b)
	for _, step := range steps[:2] {
		step.Task = "b"
		steps = append(steps, step)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			t.Fatalf("read %s before replacing its plan: %v", key, err)
		}
		if err := records.DeletePlan(ctx, tx, key, generation); err != nil {
			t.Fatalf("replace the seeded plan of %s: %v", key, err)
		}
		if err := records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			t.Fatalf("seed the plan of tasks a and b of %s at generation %d: %v", key, generation, err)
		}
		if issue != nil && issue.Generation == generation && issue.Phase != phase.Done {
			if err := seedIssueAt(ctx, tx, records, *issue, issue.Phase); err != nil {
				t.Fatalf("place %s on its plan of tasks a and b: %v", key, err)
			}
		}
	})
	return storedPlanAt(t, pool, key, generation)
}

// planNotTaken is the reason of each plan-not-taken notice queued on key, oldest first.
func planNotTaken(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var told []string
	for _, got := range effects(t, pool) {
		if notice, ok := got.payload.(record.Notice); ok && got.issue == key && notice.Kind == "plan-not-taken" && notice.Role == claim.RoleArchitect {
			told = append(told, notice.Reason)
		}
	}
	return told
}

// passedOver is the reason of the plan-not-taken notice of the first step of key that took no plan
// of version 1 of the owner's document, given by the architect of root, and runs the default steps
// (the workflow's tellPassedOver).
func passedOver(t *testing.T, key, root string) string {
	t.Helper()
	return "The first step of " + key + " took no plan of an earlier owner: version 1 of document " + pathsArtifact + ", given by " +
		string(architectClaim(t, root)) + ". It runs the default steps. To run a plan it did not take, give it again with register_plan as your own."
}

// A re-admission copies no plan of an earlier generation whose two tasks no task needs, a and b,
// which intake refuses (plan.Supported) and only rows an earlier release wrote hold: no task of it
// takes the issue's merge (record.MergingTaskOf), so each task would run to its last step and the
// issue would derive done with no merge. The root's re-admission (readmit, not carried) opens
// generation 2, whose first step runs the project's default steps from planning instead and tells
// the architect the plan it did not take, and the rows at generation 1 stay. So does a plan whose
// task a stood at its merge with b done, since the copy starts each task from its start, where no
// task stands at its merge. A carried orphan whose run walks such a plan is re-admitted without its
// run: generation 2 holds no plan and starts no step, and once its design gate opens its first step
// runs the default steps. Its task a ran a step at generation 1, which is work, yet the first step
// keeps no plan for it: the architect gets the one plan-not-taken notice of a plan not taken, the
// group's where the orphan is drawn into the group that runs the default steps, and no notice that
// Legion kept the plan, no owner-plan mark of the group is written, and the rows at generation 1
// stay. Each control is the same path where b needs a, whose plan is copied: the root's from its
// start, a running at its first step and b waiting, and the orphan's with each task where it stood.
//
// Before, the root's first step copied each such plan from its start and started a and b, and the
// orphan carried it with its run. After the carry was refused, the first step still chose the
// orphan's plan to keep for task a's work: it ran the default steps and also told the architect it
// kept that plan, and in the group it marked the owner's plan as chosen.
func TestAReadmissionCopiesNoEarlierPlanOfTwoTasksThatNoTaskNeeds(t *testing.T) {
	t.Parallel()
	done := record.PlanTask{State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	for _, tc := range []struct {
		name string
		a    record.PlanTask
	}{
		{name: "a re-admitted root runs the default steps, not an earlier plan of a and b that no task needs", a: done},
		{name: "a re-admitted root runs the default steps, not an earlier plan whose task a stood at its merge",
			a: record.PlanTask{State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceMerge}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			lingeringRoot(t, pool)
			old := seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, tc.a, done)

			readmitAndOpen(t, pool, admission)

			assertTakesDefaultSteps(t, pool, pathsRoot, 2)
			assertPlanUnchanged(t, pool, pathsRoot, 1, old)
			if got, want := planNotTaken(t, pool, pathsRoot), []string{passedOver(t, pathsRoot, pathsRoot)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the plan-not-taken notices of %s = %q, want %q", pathsRoot, got, want)
			}
		})
	}
	t.Run("a re-admitted root, control: an earlier plan where b needs a is copied from its start", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		old := seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done, "a")

		readmitAndOpen(t, pool, admission)

		if got := issue(t, pool, pathsRoot); got.Generation != 2 || got.Phase != phase.Implementing || got.Hold != nil {
			t.Fatalf("%s = generation %d in %s (hold %+v), want generation 2 implementing, the first step of task a", pathsRoot, got.Generation, got.Phase, got.Hold)
		}
		stored := storedPlanAt(t, pool, pathsRoot, 2)
		if stored == nil || stored.Version.Source != record.PlanSourceOwner || stored.Version.Version != 1 || stored.Version.GivenBy != architectClaim(t, pathsRoot) {
			t.Fatalf("the plan of %s at generation 2 = %+v, want version 1 of its owner's plan, copied", pathsRoot, stored)
		}
		a, okA := stored.TaskOf("a")
		b, okB := stored.TaskOf("b")
		if len(stored.Tasks) != 2 || !okA || !okB || a.State != record.TaskRunning || a.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) ||
			b.State != record.TaskWaiting || b.Place != (record.TaskPlace{}) || !reflect.DeepEqual(b.Needs, []string{"a"}) {
			t.Fatalf("the tasks of %s at generation 2 = %+v, want a running at step 1 and b, which needs a, waiting", pathsRoot, stored.Tasks)
		}
		if got, want := workerStarts(t, pool, pathsRoot), []string{"implementer/implementing@2"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the worker starts of %s = %v, want %v: the first step of task a", pathsRoot, got, want)
		}
		assertPlanUnchanged(t, pool, pathsRoot, 1, old)
		if got := planNotTaken(t, pool, pathsRoot); len(got) != 0 {
			t.Fatalf("the plan-not-taken notices of %s = %q, want none", pathsRoot, got)
		}
	})
	for _, drawn := range []bool{false, true} {
		name := "a carried orphan whose run walks a plan of a and b that no task needs is re-admitted without its run"
		if drawn {
			name += ", drawn into the group that runs the default steps"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			handover := orphanOfLingeringTree(t, pool, func(*record.Issue) {})
			seedTwoTasks(t, pool, pathsChild, pathsRoot, 1, record.PlanTask{State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				record.PlanTask{State: record.TaskWaiting})
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			reviewer, err := claim.NewToken(project, pathsChild, claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{passedOver(t, pathsChild, pathsRoot)}
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				// Task a ran its reviewer's step at generation 1: work of its own (the workflow's issueWork).
				startStepRun(t, tx, records, pathsChild, 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, reviewer,
					record.RunEntry{Entry: 1, Task: "Review a."}, fixedNow.Add(-time.Hour))
				if !drawn {
					return
				}
				group := record.Assignment{Experiment: "planning", Unit: "issue", Variant: "b", Mode: "random", DrawnAt: new(fixedNow.Add(-2 * time.Hour)),
					Plan: "default"}
				if _, err := records.PutAssignments(context.Background(), tx, pathsChild, []record.Assignment{group}); err != nil {
					t.Fatalf("draw %s into the group that runs the default steps: %v", pathsChild, err)
				}
				want = []string{"The first step of " + pathsChild + " took no plan: version 1 of document " + pathsArtifact + ", given by " +
					string(architectClaim(t, pathsRoot)) + ". " + intake.GroupClause(pathsChild, group)}
			})

			apply(t, pool, admission, "handover", handover, admission.engine)

			if got := storedPlanAt(t, pool, pathsChild, 2); got != nil {
				t.Fatalf("the plan of %s at generation 2 = %+v, want none: no task of the plan its run walks takes its merge", pathsChild, got)
			}
			if got := issue(t, pool, pathsChild); got.Tree != pathsChild || got.Generation != 2 || got.Phase != phase.Admitted || got.Hold != nil {
				t.Fatalf("handed-over %s = tree %s, generation %d, %s (hold %+v), want its own tree at generation 2, admitted with no hold",
					pathsChild, got.Tree, got.Generation, got.Phase, got.Hold)
			}
			if got := workerStarts(t, pool, pathsChild); len(got) != 0 {
				t.Fatalf("the worker starts of %s = %v, want none before its design gate opens", pathsChild, got)
			}

			applyFact(t, pool, admission, "child-gate", intake.GateRegistered{Issue: pathsChild, ArtifactID: "artifact-child", Version: 1, ApprovedVersion: 1,
				ApprovedMark: record.EventMark{Seq: 9, At: reviewedAt}})

			assertTakesDefaultSteps(t, pool, pathsChild, 2)
			if got := planNotTaken(t, pool, pathsChild); !reflect.DeepEqual(got, want) {
				t.Fatalf("the plan-not-taken notices of %s = %q, want %q alone", pathsChild, got, want)
			}
			var marked int
			if err := pool.QueryRow(context.Background(), `select count(*) from experiment_owner_plan_selections where issue_key = $1`, pathsChild).
				Scan(&marked); err != nil || marked != 0 {
				t.Fatalf("the owner-plan marks of %s = %d (%v), want none: the first step ran no plan of its owner", pathsChild, marked, err)
			}
			if left := storedPlanAt(t, pool, pathsChild, 1); left == nil || len(left.Tasks) != 2 {
				t.Fatalf("the plan of %s at generation 1 = %+v, want its rows of a and b kept", pathsChild, left)
			}
		})
	}
	t.Run("a carried orphan, control: one whose b needs a carries its run with its plan", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		handover := orphanOfLingeringTree(t, pool, func(*record.Issue) {})
		old := seedTwoTasks(t, pool, pathsChild, pathsRoot, 1, record.PlanTask{State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
			record.PlanTask{State: record.TaskWaiting}, "a")

		apply(t, pool, admission, "handover", handover, admission.engine)

		if got, want := storedPlanAt(t, pool, pathsChild, 2), carriedPlan(t, pool, old); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan of the carried orphan at generation 2 = %+v, want its tasks where they stood: %+v", got, want)
		}
		assertCarriedOrphan(t, pool, phase.Reviewing, nil)
	})
}

// A stop before the first step of a re-admitted root reads the tasks of the plan that step would
// walk (the workflow's taskStopped and selectFirstPlan). Where the root's earlier plan is a and b
// with no needs, which that step does not copy (record.CanCarryPlan), the plan is the project's
// default steps: the owner's stop of a is refused TASK_NOT_FOUND naming the one task default and
// changes nothing, and a stop of default stops it, the root held from admitted for the stop. The
// control is the same plan where b needs a, which the first step copies: a stop of a stops a.
//
// Before, the stop of a was taken on the earlier plan's tasks, the first step then wrote the
// default steps, and the read of task a on them failed the fact; and the stop of default was
// refused naming a and b.
func TestAStopBeforeTheFirstStepReadsTheTasksOfThePlanThatStepWalks(t *testing.T) {
	t.Parallel()
	done := record.PlanTask{State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	stop := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, task string) (intake.Result, error) {
		t.Helper()
		return applyRankedFact(t, context.Background(), pool, "api", "stop-"+task,
			intake.TaskStopped{Issue: pathsRoot, Task: task, By: architectClaim(t, pathsRoot), Generation: 2}, admission.engine, admission)
	}
	t.Run("a stop of a, a task of an earlier plan the first step does not copy, is refused naming default", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done)
		readmitPathsRoot(t, pool, admission)

		result, err := stop(t, pool, admission, "a")

		if want := intake.TaskNotFound(pathsRoot, "a", []string{"default"}); err != nil || !reflect.DeepEqual(result.Refusal, want) {
			t.Fatalf("the stop of a = %+v, %v; want %+v and no error", result.Refusal, err, want)
		}
		if got := storedPlanAt(t, pool, pathsRoot, 2); got != nil {
			t.Fatalf("the plan of %s at generation 2 after the refused stop = %+v, want none: the stop changed nothing", pathsRoot, got)
		}
		if got := issue(t, pool, pathsRoot); got.Phase != phase.Admitted || got.Hold != nil {
			t.Fatalf("%s after the refused stop stands in %s (hold %+v), want admitted with no hold", pathsRoot, got.Phase, got.Hold)
		}
	})
	t.Run("a stop of default, the task of the default steps the first step walks, stops it", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done)
		readmitPathsRoot(t, pool, admission)

		result, err := stop(t, pool, admission, "default")

		if err != nil || result.Refusal != nil {
			t.Fatalf("the stop of default = %+v, %v; want it taken", result.Refusal, err)
		}
		stored := storedPlanAt(t, pool, pathsRoot, 2)
		if stored == nil || stored.Version.Source != record.PlanSourceDefault || len(stored.Tasks) != 1 {
			t.Fatalf("the plan of %s at generation 2 = %+v, want the default steps alone", pathsRoot, stored)
		}
		if task, ok := stored.TaskOf("default"); !ok || task.State != record.TaskStopped {
			t.Fatalf("task default of %s at generation 2 = %+v, want it stopped", pathsRoot, task)
		}
		if got := issue(t, pool, pathsRoot); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Admitted || got.Hold.Reason != record.HoldTaskStopped {
			t.Fatalf("%s after the stop stands in %s (hold %+v), want held from admitted for its stopped task", pathsRoot, got.Phase, got.Hold)
		}
	})
	t.Run("control: a stop of a, where b needs a, stops a", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		lingeringRoot(t, pool)
		seedTwoTasks(t, pool, pathsRoot, pathsRoot, 1, done, done, "a")
		readmitPathsRoot(t, pool, admission)

		result, err := stop(t, pool, admission, "a")

		if err != nil || result.Refusal != nil {
			t.Fatalf("the stop of a = %+v, %v; want it taken", result.Refusal, err)
		}
		stored := storedPlanAt(t, pool, pathsRoot, 2)
		if stored == nil || stored.Version.Source != record.PlanSourceOwner {
			t.Fatalf("the plan of %s at generation 2 = %+v, want its owner's plan, copied", pathsRoot, stored)
		}
		a, okA := stored.TaskOf("a")
		b, okB := stored.TaskOf("b")
		if !okA || !okB || a.State != record.TaskStopped || b.State != record.TaskWaiting {
			t.Fatalf("the tasks of %s at generation 2 = %+v, want a stopped and b waiting", pathsRoot, stored.Tasks)
		}
	})
}
