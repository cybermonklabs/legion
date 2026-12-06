package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// twoTasksOnMain seeds LEGION-209, implementing under openTree's root, whose plan at generation 1
// holds tasks a and b, neither needing the other, each running at its implementer's step, the steps
// named as record.NameAgents names them: a's for their roles, b's with no name. a took the issue's
// branch legion/LEGION-209 at its start and b legion/LEGION-209.b; a's pull request #41 is open at
// head-a and b's #42 at head-b, both on main.
func twoTasksOnMain(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	openTree(t, pool)
	parent := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	seedTasks(t, pool, "LEGION-209", 1,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"", ""}, state: record.TaskWaiting})
	// Each task takes its branch as it starts, in id order (record.Store.AssignTaskBranch), so a,
	// the first, takes the issue's branch.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(t.Context(), tx, "LEGION-209", 1, task); err != nil {
				return err
			}
			if err := records.MoveTask(t.Context(), tx, "LEGION-209", 1, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	})
	for _, pr := range []struct {
		number       int
		branch, head string
	}{{41, "legion/LEGION-209", "head-a"}, {42, "legion/LEGION-209.b", "head-b"}} {
		seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "acme/widgets", Number: pr.number, Branch: pr.branch, Base: "main",
			HeadSHA: pr.head, Failing: []string{}, State: record.PullRequestOpen})
	}
}

// A merge-state read names the pull request it is of by its issue and its task, the task its
// branch holds (record.PullRequest.Task), so the daemon reads that pull request and no other
// task's. LEGION-209's tasks a and b each have a pull request open on main (twoTasksOnMain: a's
// #41, b's #42). A synchronize of a's #41 moves its head, which owes a read: the engine asks
// ReadMergeState for LEGION-209 and task a (askMergeState). A push onto main owes a read of both:
// the engine asks one BaseRead of each, a's with task a and b's with task b (basePush).
//
// The faults it catches are a read named by its issue alone, which the daemon answers with a task
// of its own choosing: askMergeState passing the zero TaskID, so the synchronize of #41 asks for
// LEGION-209 and no task; and basePush passing the zero TaskID, so the push asks two reads of
// LEGION-209 and no task, which the daemon's batch holds as one.
func TestAMergeStateReadNamesThePullRequestsOwnTask(t *testing.T) {
	t.Parallel()
	a, _ := record.TaskOf("a")
	b, _ := record.TaskOf("b")
	// The handlers run in a fact's transaction (factTx) rather than through Apply, as the other
	// tests of a plan of several tasks do: Apply walks the issue's plan after the handler, and the
	// walk refuses a plan of several tasks in this release.
	t.Run("a synchronize of a's pull request asks a read of a's", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		twoTasksOnMain(t, pool)
		engine := testEngine(config.DesignGateRootIssues, nil)
		type read struct {
			issue string
			task  record.TaskID
		}
		var asked []read
		engine.cfg.ReadMergeState = func(issue string, task record.TaskID) { asked = append(asked, read{issue: issue, task: task}) }
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return engine.askMergeState(ctx, tx, intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 41,
				Branch: "legion/LEGION-209", HeadSHA: "head-a2"})
		})
		if want := []read{{issue: "LEGION-209", task: a}}; !slices.Equal(asked, want) {
			t.Fatalf("the synchronize of a's #41 asked for reads of %+v, want one of LEGION-209's task a", asked)
		}
	})
	t.Run("a push onto main asks a read of each pull request with its own task", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		twoTasksOnMain(t, pool)
		engine := testEngine(config.DesignGateRootIssues, nil)
		var asked []BaseRead
		engine.cfg.ReadBaseMergeStates = func(_, _ string, reads []BaseRead) { asked = append(asked, reads...) }
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.basePush(ctx, tx, intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "main-moved"})
			return err
		})
		slices.SortFunc(asked, func(x, y BaseRead) int { return strings.Compare(x.Task.String(), y.Task.String()) })
		if want := []BaseRead{{Issue: "LEGION-209", Task: a}, {Issue: "LEGION-209", Task: b}}; !slices.Equal(asked, want) {
			t.Fatalf("the push onto main asked for reads of %+v, want one of LEGION-209's task a and one of its task b", asked)
		}
	})
}
