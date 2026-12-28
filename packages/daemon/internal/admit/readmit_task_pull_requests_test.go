package admit

import (
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
		Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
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
		Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 {
		t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 2", got.Tree, got.Generation)
	}
	request.carriedBy, defect.carriedBy = 2, 2
	if rows := reasonRows(t, pool, child); !reflect.DeepEqual(rows, []reasonRow{request, defect, check}) {
		t.Fatalf("the reasons of %s after its readmission as an orphan = %+v, want the open request and defect carried by generation 2 "+
			"and the check still carried by generation 1", child, rows)
	}
}
