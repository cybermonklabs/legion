package record

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestParentWaitsProjectEligibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	// The controller uses the JSON time, not the database's microsecond-precision timestamps.
	since := planGivenAt.Add(time.Nanosecond)
	repairedSince := since.Add(time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		for _, tc := range []struct {
			key, project, dispatchStatus string
			phase                        phase.Phase
			reopened                     bool
			since                        *time.Time
		}{
			{"LEGION-2", "LEGION", "in_progress", phase.Done, true, &repairedSince},
			{"LEGION-1", "LEGION", "testing", phase.Verifying, false, &since},
			{"LEGION-3", "LEGION", "in_progress", phase.Done, false, &since},
			{"LEGION-4", "LEGION", "backlog", phase.Done, true, &since},
			{"LEGION-5", "LEGION", "in_progress", phase.Implementing, false, &since},
			{"LEGION-6", "LEGION", "testing", phase.Verifying, false, nil},
			{"OTHER-1", "OTHER", "in_progress", phase.Done, true, &since},
		} {
			issue := issueFixture(tc.key)
			issue.Project, issue.DispatchStatus = tc.project, tc.dispatchStatus
			wait, err := json.Marshal(StoredWait{ChildWaitSince: tc.since, ReopenedParent: tc.reopened})
			must(t, err)
			issue.CloseWait = wait
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: tc.phase}))
		}
		got, err := records.ParentWaits(ctx, tx, "LEGION")
		must(t, err)
		want := []ParentWait{{Issue: "LEGION-1", Since: since}, {Issue: "LEGION-2", Since: repairedSince}}
		if !slices.EqualFunc(got, want, func(a, b ParentWait) bool { return a.Issue == b.Issue && a.Since.Equal(b.Since) }) {
			t.Fatalf("ParentWaits = %+v, want %+v", got, want)
		}
	})
}

func TestHasOpenTasksIsScopedToIssueAndGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
			('LEGION-1', 1, 0, 'default', '', '', now()), ('LEGION-1', 2, 0, 'default', '', '', now()),
			('LEGION-2', 1, 0, 'default', '', '', now());
			insert into plan_tasks (issue, generation, task, plan_version, block_text, state) values
			('LEGION-1', 1, 'a', 0, 'Do a.', 'done'), ('LEGION-1', 1, 'b', 0, 'Do b.', 'left'),
			('LEGION-1', 2, 'a', 0, 'Do a.', 'waiting'), ('LEGION-2', 1, 'a', 0, 'Do a.', 'waiting')`)
		must(t, err)
		assertOpen := func(t *testing.T, issue string, generation uint64, want bool) {
			t.Helper()
			got, err := records.HasOpenTasks(ctx, tx, issue, generation)
			must(t, err)
			if got != want {
				t.Errorf("HasOpenTasks(%s, %d) = %t, want %t", issue, generation, got, want)
			}
		}
		assertOpen(t, "LEGION-1", 1, false)
		assertOpen(t, "LEGION-1", 2, true)
		assertOpen(t, "LEGION-1", 3, false)
		for _, state := range []TaskState{TaskWaiting, TaskRunning, TaskHeld, TaskPassed, TaskStopped} {
			t.Run(string(state), func(t *testing.T) {
				_, err := tx.Exec(ctx, `update plan_tasks set state = $1 where issue = 'LEGION-1' and generation = 1 and task = 'a'`, string(state))
				must(t, err)
				assertOpen(t, "LEGION-1", 1, true)
			})
		}
	})
}
