package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAReadmittedOrphanCarriesEachTasksPullRequest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child, repo, artifact = "LEGION-208", "LEGION-209", "acme/widgets", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
	until := fixedNow.Add(-time.Minute)
	parent := root
	version := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "artifact-plan-209", Source: record.PlanSourceOwner,
		GivenBy: "legion-legion-legion-208-architect", GivenAt: fixedNow.Add(-time.Hour)}
	tasks := []record.PlanTask{
		{Issue: child, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting},
		{Issue: child, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"}, Merges: true, State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: child, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: child, Generation: 1, Task: "b", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
	}
	pulls := []record.PullRequest{
		{Issue: child, Repo: repo, Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head-a", Generation: 30, Snapshot: "a-settled", State: record.PullRequestOpen},
		{Issue: child, Repo: repo, Number: 43, Branch: "legion/LEGION-209.b", HeadSHA: "head-b", Generation: 40, Snapshot: "b-settled", State: record.PullRequestOpen},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, err := range []error{
			seedPut(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "B", LastDispatchSeq: 1}),

			records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 2, ApprovedVersion: new(2)}),
			records.PutPlan(ctx, tx, version, tasks, steps),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		for i, pr := range pulls {
			id := tasks[i].Task
			if branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, child, 1, id)); err != nil || branch != pr.Branch {
				t.Fatalf("give task %s branch %q: %v; want %q", id, branch, err, pr.Branch)
			}
			state := record.TaskRunning
			if i == 0 {
				state = record.TaskDone
			}
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, id), first, state); err != nil {
				t.Fatal(err)
			}
			pr.Run = &record.HeadRun{Anchor: record.Judgement{HeadSHA: pr.HeadSHA}}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				t.Fatal(err)
			}
		}
		if err := records.SetStepWait(ctx, tx, child, 1, "b", record.StepWaitNone, nil); err != nil {
			t.Fatal(err)
		}
		stored, err := records.Issue(ctx, tx, child)
		if err != nil || stored == nil {
			t.Fatalf("read the child's seeded record: %+v, %v", stored, err)
		}
		if err := seedIssueAt(ctx, tx, records, *stored, phase.Testing); err != nil {
			t.Fatal(err)
		}
	})
	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
		Status: "todo", StatusChanged: true, Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 {
		t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 2", got.Tree, got.Generation)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		got, err := records.TaskPullRequests(ctx, tx, child)
		if err != nil || len(got) != 2 {
			t.Fatalf("carried pull requests = %+v, %v; want both", got, err)
		}
		for i, pr := range got {
			want := pulls[i]
			if pr.Task != tasks[i].Task || pr.Number != want.Number || pr.State != record.PullRequestOpen || pr.Run != nil ||
				pr.Generation != want.Generation || pr.Snapshot != want.Snapshot {
				t.Errorf("carried row %+v; want task %s's #%d, open without a run and with fence %d/%s",
					pr, tasks[i].Task, want.Number, want.Generation, want.Snapshot)
			}
		}
	})
}

func TestAReadmittedOrphanCarriesItsOpenRequestAndDefectButNotItsCheck(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child, repo = "LEGION-210", "LEGION-211", "acme/widgets"
	until := fixedNow.Add(-time.Minute)
	parent := root
	reasons := []record.Defect{
		{Issue: child, Generation: 1, Kind: record.DefectKindRequest, Text: "Keep this request.", Role: record.RequesterPerson, Person: "smoke", ReportedAt: fixedNow},
		{Issue: child, Generation: 1, Kind: record.DefectKindDefect, Text: "The widget leaks.", Role: claim.RoleTester,
			Head: "1111111111111111111111111111111111111111", ReportedAt: fixedNow},
		{Issue: child, Generation: 1, Kind: record.DefectKindCheck, Text: "Dispatch recorded failure result-1.", Check: "c-after", Result: "result-1", ReportedAt: fixedNow},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, err := range []error{
			seedPut(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seedPut(ctx, tx, records, record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
				Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "B", LastDispatchSeq: 1}),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		ids := make([]int64, 0, len(reasons))
		for _, reason := range reasons {
			id, err := records.PutDefect(ctx, tx, reason)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := records.CarryDefects(ctx, tx, child, 1, "", ids); err != nil {
			t.Fatal(err)
		}
	})
	request := reasonRow{generation: 1, kind: record.DefectKindRequest, role: record.RequesterPerson, carriedBy: 1, open: true}
	defect := reasonRow{generation: 1, kind: record.DefectKindDefect, role: claim.RoleTester, carriedBy: 1, open: true}
	check := reasonRow{generation: 1, kind: record.DefectKindCheck, result: "result-1", carriedBy: 1, open: true}
	if rows := reasonRows(t, pool, child); !reflect.DeepEqual(rows, []reasonRow{request, defect, check}) {
		t.Fatalf("premise: the reasons of %s = %+v, want the request, the defect and the check, each carried by generation 1", child, rows)
	}
	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
		Status: "todo", StatusChanged: true, Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 {
		t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 2", got.Tree, got.Generation)
	}
	request.carriedBy, defect.carriedBy = 2, 2
	if rows := reasonRows(t, pool, child); !reflect.DeepEqual(rows, []reasonRow{request, defect, check}) {
		t.Fatalf("the reasons of %s after its readmission as an orphan = %+v, want the open request and defect carried by generation 2 "+
			"and the check still carried by generation 1", child, rows)
	}
}

type taskCarry struct {
	carriedBy uint64
	task      string
	open      bool
}

func taskCarries(t *testing.T, pool *pgxpool.Pool, key string) map[int64]taskCarry {
	t.Helper()
	rows := map[int64]taskCarry{}
	inTx(t, pool, func(tx pgx.Tx) {
		defects, err := record.NewStore().Defects(t.Context(), tx, key)
		if err != nil {
			t.Fatalf("read the reasons of %s: %v", key, err)
		}
		for _, defect := range defects {
			rows[defect.ID] = taskCarry{carriedBy: defect.CarriedBy, task: defect.CarriedTask, open: defect.Open()}
		}
	})
	return rows
}

func inEngineFact(t *testing.T, pool *pgxpool.Pool, engine *workflow.Engine, what, key string, apply func(ctx context.Context, tx pgx.Tx, issue record.Issue) error) {
	t.Helper()
	if err := store.TransactScoped(engine.OpenFact(context.Background()), testpg.ForProject(pool), what, treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			stored, err := record.NewStore().Issue(ctx, tx, key)
			if err != nil || stored == nil {
				return fmt.Errorf("read %s: %+v, %w", key, stored, err)
			}
			return apply(ctx, tx, *stored)
		}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func TestAReadmittedOrphanKeepsTheDefectAssignedToItsCarriedTask(t *testing.T) {
	t.Parallel()
	const root, child, repo, head = "LEGION-212", "LEGION-213", "acme/widgets", "2222222222222222222222222222222222222222"
	newEngine := func() *workflow.Engine {
		return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	}
	type orphan struct {
		pool                                     *pgxpool.Pool
		engine                                   *workflow.Engine
		defect, withdrawn, request, check, older record.Defect
	}
	readmitted := func(t *testing.T) orphan {
		t.Helper()
		ctx := t.Context()
		o := orphan{pool: migratedPool(t), engine: newEngine()}
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		records := record.NewStore()
		until := fixedNow.Add(-time.Minute)
		parent := root
		version := record.PlanVersion{Issue: child, Generation: 2, Version: 1, ArtifactID: "artifact-plan-213", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-212-architect", GivenAt: fixedNow.Add(-time.Hour)}
		tasks := []record.PlanTask{{Issue: child, Generation: 2, Task: "t", PlanVersion: 1, BlockText: "Build and test the widget.", Merges: true, State: record.TaskWaiting}}
		steps := []record.PlanStep{
			{Issue: child, Generation: 2, Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: child, Generation: 2, Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
		}
		o.defect = record.Defect{Issue: child, Generation: 2, Kind: record.DefectKindDefect, Role: claim.RoleTester,
			Text: "The widget leaks a handle on close.", Head: head, ReportedAt: fixedNow}
		o.withdrawn = record.Defect{Issue: child, Generation: 2, Kind: record.DefectKindDefect, Role: claim.RoleTester,
			Text: "The widget logs at the wrong level.", Head: head, ReportedAt: fixedNow}
		o.request = record.Defect{Issue: child, Generation: 2, Kind: record.DefectKindRequest, Role: record.RequesterPerson, Person: "smoke",
			Text: "Name the widget's owner.", ReportedAt: fixedNow}
		o.check = record.Defect{Issue: child, Generation: 2, Kind: record.DefectKindCheck, Check: "c-after", Result: "result-2",
			Text: "Dispatch recorded failure result-2.", ReportedAt: fixedNow}
		o.older = record.Defect{Issue: child, Generation: 1, Kind: record.DefectKindDefect, Role: claim.RoleTester,
			Text: "An earlier change's widget fault.", Head: head, ReportedAt: fixedNow}
		inTx(t, o.pool, func(tx pgx.Tx) {
			for _, err := range []error{
				seedPut(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
					Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}),
				recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
					Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Testing, Generation: 2, Status: "testing", Rank: "B", LastDispatchSeq: 1}),
				records.PutPlan(ctx, tx, version, tasks, steps),
				records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 2}),
			} {
				if err != nil {
					t.Fatal(err)
				}
			}
			taskID := storedTaskID(t, tx, records, child, 2, "t")
			branch, err := records.AssignTaskBranch(ctx, tx, taskID)
			if err != nil {
				t.Fatal(err)
			}
			if err := records.MoveTask(ctx, tx, taskID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
				t.Fatal(err)
			}
			pr := record.PullRequest{Issue: child, Repo: repo, Number: 44, Branch: branch, HeadSHA: "head-t", Generation: 30, Snapshot: "t-settled",
				State: record.PullRequestOpen, Run: &record.HeadRun{Anchor: record.Judgement{HeadSHA: "head-t"}}}
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				t.Fatal(err)
			}
			if err := records.SetStepWait(ctx, tx, child, 2, "t", record.StepWaitNone, nil); err != nil {
				t.Fatal(err)
			}
			stored, err := records.Issue(ctx, tx, child)
			if err != nil || stored == nil {
				t.Fatalf("read the child's seeded record: %+v, %v", stored, err)
			}
			if err := seedIssueAt(ctx, tx, records, *stored, phase.Testing); err != nil {
				t.Fatal(err)
			}
			for _, reason := range []*record.Defect{&o.defect, &o.withdrawn, &o.request, &o.check, &o.older} {
				if reason.ID, err = records.PutDefect(ctx, tx, *reason); err != nil {
					t.Fatal(err)
				}
			}
			if err := records.CarryDefects(ctx, tx, child, 1, "t", []int64{o.older.ID}); err != nil {
				t.Fatal(err)
			}
		})
		inEngineFact(t, o.pool, o.engine, "the tester's return of t at generation 2", child, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return o.engine.CarryReturn(ctx, tx, issue, "t")
		})
		inTx(t, o.pool, func(tx pgx.Tx) {
			if withdrawn, err := records.WithdrawDefect(ctx, tx, child, o.withdrawn.ID, "The tester took it back.", fixedNow); err != nil || !withdrawn {
				t.Fatalf("withdraw defect %d: %t, %v; want it withdrawn", o.withdrawn.ID, withdrawn, err)
			}
		})
		want := map[int64]taskCarry{o.defect.ID: {2, "t", true}, o.withdrawn.ID: {2, "t", false}, o.request.ID: {0, "", true},
			o.check.ID: {0, "", true}, o.older.ID: {1, "t", true}}
		if rows := taskCarries(t, o.pool, child); !reflect.DeepEqual(rows, want) {
			t.Fatalf("premise: the reasons of %s after t's return = %+v, want %+v", child, rows, want)
		}
		apply(t, o.pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
			Status: "todo", StatusChanged: true, Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, o.engine)
		if got := issue(t, o.pool, child); got.Tree != child || got.Generation != 3 {
			t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 3", got.Tree, got.Generation)
		}
		inTx(t, o.pool, func(tx pgx.Tx) {
			plan, err := records.Plan(ctx, tx, child, 3)
			if err != nil || plan == nil {
				t.Fatalf("the plan of %s at generation 3 = %+v, %v; want the plan carried", child, plan, err)
			}
			if _, ok := plan.TaskOf("t"); !ok {
				t.Fatalf("the plan of %s at generation 3 holds no task t; want the carried plan to keep it", child)
			}
		})
		return o
	}

	t.Run("a later return to t names it", func(t *testing.T) {
		t.Parallel()
		o := readmitted(t)
		want := map[int64]taskCarry{o.defect.ID: {3, "t", true}, o.withdrawn.ID: {2, "t", false}, o.request.ID: {3, "", true},
			o.check.ID: {0, "", true}, o.older.ID: {3, "", true}}
		if rows := taskCarries(t, o.pool, child); !reflect.DeepEqual(rows, want) {
			t.Errorf("the reasons of %s after its readmission as an orphan = %+v, want %+v: defect %d still t's, the request and the older "+
				"generation's defect with no task, the withdrawn defect and the check untouched", child, rows, want, o.defect.ID)
		}
		inEngineFact(t, o.pool, o.engine, "the tester's return of t at generation 3", child, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			if err := o.engine.CarryReturn(ctx, tx, issue, "t"); err != nil {
				return err
			}
			started, err := o.engine.EnterStep(ctx, tx, issue, "t", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, phase.Implementing,
				record.PhaseRow{Role: claim.RoleTester}, true, "The tester sent t back.", record.ObligationRef{}, 0, time.Time{})
			if err != nil {
				return err
			}
			if !started {
				return fmt.Errorf("the return of t at generation 3 started no implementer step")
			}
			return o.engine.SettleFact(ctx, tx)
		})
		var named []string
		for _, start := range startsOf(t, o.pool, child) {
			if start.role == claim.RoleImplementer {
				named = append(named, start.task)
			}
		}
		inTx(t, o.pool, func(tx pgx.Tx) {
			plan, err := record.NewStore().Plan(t.Context(), tx, child, 3)
			if err != nil || plan == nil {
				t.Fatalf("the plan of %s at generation 3 = %+v, %v", child, plan, err)
			}
			task, _ := plan.TaskOf("t")
			named = append(named, task.StartReason)
		})
		text := strings.Join(named, "\n")
		line := strconv.FormatInt(o.defect.ID, 10) + " (" + string(record.DefectKindDefect) + ") " + o.defect.Text
		if !strings.Contains(text, "This return carries these defects of the change") || !strings.Contains(text, line) {
			t.Errorf("t's return at generation 3 = %q, want it to name %q", text, line)
		}
		for _, control := range []record.Defect{o.withdrawn, o.request, o.check, o.older} {
			if strings.Contains(text, control.Text) {
				t.Errorf("t's return at generation 3 = %q, want no %s %d %q", text, control.Kind, control.ID, control.Text)
			}
		}
	})

	t.Run("deleting t gives it back once", func(t *testing.T) {
		t.Parallel()
		o := readmitted(t)
		before := taskCarries(t, o.pool, child)
		inTx(t, o.pool, func(tx pgx.Tx) {
			records := record.NewStore()
			if err := records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, child, 3, "t"), record.TaskPlace{}, record.TaskWaiting); err != nil {
				t.Fatal(err)
			}
			if err := records.DeleteTasks(t.Context(), tx, child, 3, []string{"t"}); err != nil {
				t.Fatal(err)
			}
		})
		want := maps.Clone(before)
		want[o.defect.ID] = taskCarry{0, "", true}
		if rows := taskCarries(t, o.pool, child); !reflect.DeepEqual(rows, want) {
			t.Fatalf("the reasons of %s after t is deleted at generation 3 = %+v, before %+v; want only defect %d given back, "+
				"open and carried by no change, and every other reason as it stood", child, rows, before, o.defect.ID)
		}
	})

	t.Run("a readmitted root keeps no plan and gives its defect no task", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-214"
		pool := migratedPool(t)
		admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		engine := newEngine()
		until := fixedNow.Add(time.Hour)
		putIssue(t, pool, record.Issue{Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Project: testProject, Title: key, Tree: key,
			Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1})
		confirmNeverMerged(t, pool, key)
		defect := record.Defect{Issue: key, Generation: 1, Kind: record.DefectKindDefect, Role: claim.RoleTester,
			Text: "The root's widget leaks.", Head: head, ReportedAt: fixedNow}
		inTx(t, pool, func(tx pgx.Tx) {
			var err error
			if defect.ID, err = record.NewStore().PutDefect(t.Context(), tx, defect); err != nil {
				t.Fatal(err)
			}
		})
		inEngineFact(t, pool, engine, "the tester's return of a at generation 1", key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.CarryReturn(ctx, tx, issue, "a")
		})
		if rows := taskCarries(t, pool, key); !reflect.DeepEqual(rows, map[int64]taskCarry{defect.ID: {1, "a", true}}) {
			t.Fatalf("premise: the reasons of %s after a's return = %+v, want defect %d carried by generation 1 for a", key, rows, defect.ID)
		}
		apply(t, pool, admission, "readmit", intake.DispatchIssue{Key: key, ResolvedRepo: repo, Seq: 2, Type: "issue.updated", Status: "todo",
			StatusChanged: true, Title: key, Rank: "A", HandedOver: handed}, engine)
		if got := issue(t, pool, key); got.Tree != key || got.Generation != 2 {
			t.Fatalf("readmitted root = %s generation %d, want its own tree at generation 2", got.Tree, got.Generation)
		}
		if rows := taskCarries(t, pool, key); !reflect.DeepEqual(rows, map[int64]taskCarry{defect.ID: {2, "", true}}) {
			t.Fatalf("the reasons of %s after its readmission = %+v, want defect %d carried by generation 2 for no task: "+
				"the readmission keeps no plan, so a's name belongs to no task of it", key, rows, defect.ID)
		}
	})
}
