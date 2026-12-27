package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stop reaches what runs beneath the issue it stops: the members of its own tree beneath it, at
// any depth, and each descendant that runs as a tree of its own. The suspend an issue queues for
// itself reaches neither: a child's names only that child, and a root's names only the root's own
// tree. So delete leaveSteps' call of stopBeneath and stopTreesBeneath and each row fails on its
// first reached issue. The issues each row names as kept are the controls: a stop that reached
// the whole project, or the stopped issue's parent, fails there instead.
func TestAStopReachesTheMembersAndTheTreesBeneathTheIssueItStops(t *testing.T) {
	t.Parallel()
	const root, child, grandchild, ownTree, sibling, outside = "LEGION-208", "LEGION-209", "LEGION-210", "LEGION-300", "LEGION-211", "LEGION-400"
	for _, tc := range []struct {
		name    string
		stopped string
		reached []string
		left    []string
		kept    []string
	}{
		{name: "the root moves to backlog", stopped: root, reached: []string{child, grandchild, sibling, ownTree},
			left: []string{root, ownTree}, kept: []string{outside}},
		{name: "a child moves to backlog", stopped: child, reached: []string{grandchild, ownTree},
			left: []string{child, grandchild, ownTree}, kept: []string{root, sibling, outside}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			liveRootOf(t, pool, root, 0)
			for _, seeded := range []struct{ key, tree, parent, rank string }{
				{child, root, root, "V"},
				{grandchild, root, child, "W"},
				{sibling, root, root, "X"},
				{ownTree, ownTree, grandchild, "Y"},
				{outside, outside, "", "Z"},
			} {
				issue := record.Issue{Key: seeded.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: seeded.tree, Project: "LEGION", Title: seeded.key, Phase: phase.Implementing, Generation: 1,
					Status: "in_progress", Rank: seeded.rank, LastDispatchSeq: 1}
				if seeded.parent != "" {
					parent := seeded.parent
					issue.Parent = &parent
				}
				seedAt(t, pool, issue, phase.Implementing)
				seedWorkingClaim(t, pool, seeded.key, seeded.tree)
			}

			for _, key := range tc.left {
				if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning {
					t.Fatalf("%s starts with task %s in %s, want a running task for the stop to end", key, task.Task, task.State)
				}
			}

			onStored(t, pool, engine, tc.stopped, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return engine.leave(ctx, tx, issue, "backlog", "a person")
			})

			for _, key := range tc.reached {
				if got := issueRecord(t, pool, key); got.StoppedBy != tc.stopped {
					t.Errorf("%s beneath the stopped %s is stopped by %q, want %s", key, tc.stopped, got.StoppedBy, tc.stopped)
				}
				if got := issueRecord(t, pool, key); got.Status != "in_progress" {
					t.Errorf("%s beneath the stopped %s has status %q, want its in_progress status kept", key, tc.stopped, got.Status)
				}
				cut := false
				rows := superviseRowsOf(t, pool, key, "end_session")
				for _, row := range rows {
					cut = cut || row.CutsTurn && row.Release
				}
				if !cut {
					t.Errorf("the stop of %s queued %+v for %s beneath it, want an end_session that cuts its turn and releases its process",
						tc.stopped, rows, key)
				}
			}
			for _, key := range tc.left {
				if got := issueRecord(t, pool, key); got.Phase != phase.Done {
					t.Errorf("%s after the stop of %s stands at %s, want done", key, tc.stopped, got.Phase)
				}
				if task := taskOf(t, pool, engine, key); task.State != record.TaskLeft {
					t.Errorf("%s after the stop of %s has task %s in %s, want left", key, tc.stopped, task.Task, task.State)
				}
			}
			for _, key := range tc.kept {
				if got := issueRecord(t, pool, key); got.StoppedBy != "" {
					t.Errorf("%s, which is not beneath %s, is stopped by %q, want no stop", key, tc.stopped, got.StoppedBy)
				}
				if got := issueRecord(t, pool, key); got.Phase != phase.Implementing || got.Status != "in_progress" {
					t.Errorf("%s, which is not beneath %s, stands at %s with status %q, want implementing with in_progress",
						key, tc.stopped, got.Phase, got.Status)
				}
				if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning {
					t.Errorf("%s, which is not beneath %s, has task %s in %s, want running", key, tc.stopped, task.Task, task.State)
				}
				if got := superviseRowsOf(t, pool, key, "end_session"); len(got) != 0 {
					t.Errorf("the stop of %s queued %d end_session rows for %s, which is not beneath it, want none", tc.stopped, len(got), key)
				}
			}
		})
	}
}

func seedWorkingClaim(t *testing.T, pool *pgxpool.Pool, issue, tree string) {
	t.Helper()
	token, err := claim.NewToken("legion", issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, $4, 1, 'ses', '/sessions/ses.jsonl', 'working', 0, 0, 0, 0)`,
		string(token), tree, issue, string(claim.RoleImplementer)); err != nil {
		t.Fatalf("seed the working implementer of %s: %v", issue, err)
	}
}
