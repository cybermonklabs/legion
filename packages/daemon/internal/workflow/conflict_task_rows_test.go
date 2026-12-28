package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const taskRowsHead = "head-of-c"

var taskRowsFirstRead = time.Date(2026, 10, 16, 11, 59, 0, 0, time.UTC)

func taskRowsIssue(t *testing.T, pool *pgxpool.Pool, a, b taskRow) {
	t.Helper()
	ctx := t.Context()
	openTree(t, pool)
	parent := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "V", LastDispatchSeq: 1})
	records := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, ArtifactID: "artifact-LEGION-209", Source: record.PlanSourceOwner,
			GivenBy: claim.Token("legion-legion-legion-208-architect"), GivenAt: taskRowsFirstRead.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: "LEGION-209", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Ship the widget.", Needs: []string{"b"}, State: record.TaskWaiting},
			{Issue: "LEGION-209", Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"c"}, State: record.TaskWaiting},
			{Issue: "LEGION-209", Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
			return err
		}
		for _, task := range []string{"c", "b", "a"} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, "LEGION-209", 1, task)); err != nil {
				return err
			}
		}
		for task, at := range map[string]struct {
			place record.TaskPlace
			state record.TaskState
		}{"c": {state: record.TaskDone}, "b": {state: record.TaskDone}, "a": {place: record.TaskPlace{Kind: record.PlaceMerge}, state: record.TaskRunning}} {
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "LEGION-209", 1, task), at.place, at.state); err != nil {
				return err
			}
		}
		return nil
	})
	standAsRows(t, pool, "LEGION-209")
	for _, row := range []struct {
		number int
		branch string
		taskRow
	}{{41, "legion/LEGION-209.a", a}, {42, "legion/LEGION-209.b", b}} {
		seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "acme/widgets", Number: row.number, Branch: row.branch, Base: "main",
			HeadSHA: row.head, Failing: []string{}, State: record.PullRequestOpen, ConflictRead: row.conflict})
	}
}

type taskRow struct {
	head     string
	conflict *record.ConflictRead
}

func taskPullRequestOf(t *testing.T, pool *pgxpool.Pool, task string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-209", 1, task))
		return err
	})
	if pr == nil {
		t.Fatalf("task %s of LEGION-209 has no pull request recorded", task)
	}
	return *pr
}

func TestAConflictConfirmationClearsOnlyItsTasksRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	read := &record.ConflictRead{Head: taskRowsHead, Base: "main", At: taskRowsFirstRead}
	same := taskRow{head: taskRowsHead, conflict: read}
	taskRowsIssue(t, pool, same, same)
	engine := testEngine(config.DesignGateRootIssues, nil)

	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		_, err := engine.conflictConfirmDone(ctx, tx, intake.ConflictConfirmDone{Issue: "LEGION-209", Repo: "acme/widgets", Number: 42, Head: taskRowsHead, FirstReadAt: taskRowsFirstRead})
		return err
	})
	if got := taskPullRequestOf(t, pool, "b").ConflictRead; got != nil {
		t.Fatalf("b's first conflicting read after the second read of #42 ended = %+v, want it released", got)
	}
	if got := taskPullRequestOf(t, pool, "a").ConflictRead; got == nil || got.Head != taskRowsHead || !got.At.Equal(taskRowsFirstRead) {
		t.Fatalf("a's first conflicting read after the second read of #42 ended = %+v, want it as it was", got)
	}
}
