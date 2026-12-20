package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func rolloutTask(t *testing.T, st *Store, generation uint64) record.PlanTask {
	t.Helper()
	var task record.PlanTask
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plan, err := record.NewStore().Plan(ctx, tx, "LEGION-208", generation)
		if err != nil {
			return err
		}
		if plan == nil || len(plan.Tasks) != 1 {
			return fmt.Errorf("generation %d has no single task", generation)
		}
		task = plan.Tasks[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return task
}

func rolloutStop(t *testing.T, st *Store, cause record.StopCause, reason string) {
	t.Helper()
	task := rolloutTask(t, st, 1)
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().StopTask(ctx, tx, task.ID, reason, cause)
	}); err != nil {
		t.Fatal(err)
	}
}

func rolloutEpisode(t *testing.T, st *Store, generation uint64) int64 {
	t.Helper()
	var episode int64
	if err := st.Pool().QueryRow(t.Context(), `select stop_episode from plan_tasks where issue = 'LEGION-208' and generation = $1 and task = 'a'`, generation).Scan(&episode); err != nil {
		t.Fatal(err)
	}
	return episode
}

// An old writer names neither the cause nor the stamp. A move and a stop must therefore invalidate
// an earlier cause even when the new stop repeats its reason exactly, in both cause directions.
func TestStopCauseLegacyRewriteIsUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cause  record.StopCause
		reason string
		move   bool
	}{
		{"owner then old lost stop, same reason", record.StopOwner, lostRoleReason, true},
		{"lost then old owner stop, same reason", record.StopLostRole, ownerReason, true},
		{"owner then old stop, different reason", record.StopOwner, ownerReason, true},
		{"old keepLostStop rewrites the same stopped row", record.StopOwner, lostRoleReason, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := stopCauseFixture(t, "running", "", "")
			rolloutStop(t, st, tc.cause, tc.reason)
			before := rolloutEpisode(t, st, 1)
			if task := rolloutTask(t, st, 1); task.StopCause != tc.cause || before <= 0 {
				t.Fatalf("the explicit stop reads cause %q, episode %d; want %q and a positive episode", task.StopCause, before, tc.cause)
			}
			if tc.move {
				if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set running_kind = 'step', position = 1, state = 'running', stopped_reason = '', hold_reason = '' where issue = 'LEGION-208' and generation = 1 and task = 'a'`); err != nil {
					t.Fatal(err)
				}
			}
			reason := tc.reason
			if tc.name == "owner then old stop, different reason" {
				reason = lostRoleReason
			}
			if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set state = 'stopped', stopped_reason = $1, hold_reason = '' where issue = 'LEGION-208' and generation = 1 and task = 'a'`, reason); err != nil {
				t.Fatal(err)
			}
			after := rolloutEpisode(t, st, 1)
			if task := rolloutTask(t, st, 1); string(task.StopCause) != "unknown" || after <= 0 || after == before {
				t.Fatalf("the old stop reads cause %q, episode %d after %d; want unknown and a fresh episode", task.StopCause, after, before)
			}
		})
	}
}

// Each observed old stopped write gets an episode even where it repeats the same values. Reading
// an episode twice changes neither its identity nor its once marker.
func TestStopCauseUnknownEpisodesAreDistinctAndRetryStable(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "running", "", "")
	var episodes [2]int64
	for i := range episodes {
		if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set state = 'stopped', stopped_reason = $1 where issue = 'LEGION-208' and generation = 1 and task = 'a'`, lostRoleReason); err != nil {
			t.Fatal(err)
		}
		episodes[i] = rolloutEpisode(t, st, 1)
		task := rolloutTask(t, st, 1)
		if string(task.StopCause) != "unknown" || episodes[i] <= 0 {
			t.Fatalf("old stop %d reads cause %q episode %d, want unknown with positive episode", i, task.StopCause, episodes[i])
		}
		if again := rolloutEpisode(t, st, 1); again != episodes[i] {
			t.Fatalf("a read changed episode %d to %d", episodes[i], again)
		}
	}
	if episodes[0] == episodes[1] {
		t.Fatalf("two old stopped writes share episode %d", episodes[0])
	}
}

// A new stop's explicit cause is not inferred from its text; moving it out clears cause and episode.
func TestStopCauseExplicitOwnerAndNewMove(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "running", "", "")
	rolloutStop(t, st, record.StopOwner, lostRoleReason)
	task := rolloutTask(t, st, 1)
	if episode := rolloutEpisode(t, st, 1); task.StopCause != record.StopOwner || episode <= 0 {
		t.Fatalf("explicit owner stop reads cause %q episode %d", task.StopCause, episode)
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().MoveTask(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceRetro}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	if task := rolloutTask(t, st, 1); task.StopCause != "" || rolloutEpisode(t, st, 1) != 0 {
		t.Fatalf("the moved task reads cause %q, want no cause and no episode", task.StopCause)
	}
}

// Legacy INSERT has no source identity or cause. Its missing cause stays unknown, even where its
// reason resembles the words of a lost role.
func TestStopCauseLegacyInsertWithNoSourceIsUnknown(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "running", "", "")
	if _, err := st.Pool().Exec(t.Context(), `delete from plan_tasks where issue = 'LEGION-208' and generation = 1 and task = 'a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(t.Context(), `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position)
		values ('LEGION-208', 1, 'a', 1, 'Build the widget.', 'stopped', $1, 'step', 1)`, lostRoleReason); err != nil {
		t.Fatal(err)
	}
	if task := rolloutTask(t, st, 1); string(task.StopCause) != "unknown" || rolloutEpisode(t, st, 1) <= 0 {
		t.Fatalf("legacy insertion reads cause %q, want unknown with a positive episode", task.StopCause)
	}
}

// A carried stop keeps its episode. A notice already told is marked in the new generation in the
// same transaction; a stop not yet told is left for the destination to tell once.
func TestStopCauseCarryCopiesEpisodeAndOnlyAnExistingMark(t *testing.T) {
	t.Parallel()
	for _, told := range []bool{false, true} {
		t.Run(fmt.Sprintf("source-told-%t", told), func(t *testing.T) {
			t.Parallel()
			st := stopCauseFixture(t, "running", "", "")
			if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set state = 'stopped', stopped_reason = $1 where issue = 'LEGION-208' and generation = 1 and task = 'a'`, lostRoleReason); err != nil {
				t.Fatal(err)
			}
			episode := rolloutEpisode(t, st, 1)
			if episode <= 0 {
				t.Fatalf("source episode = %d, want a positive episode", episode)
			}
			sourceKey := fmt.Sprintf("LEGION-208:1:a:%d", episode)
			destKey := fmt.Sprintf("LEGION-208:2:a:%d", episode)
			records := record.NewStore()
			if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if told {
					fresh, err := records.MarkProcessed(ctx, tx, "unknown-stop-cause", sourceKey)
					if err != nil || !fresh {
						return fmt.Errorf("mark source: fresh=%t: %w", fresh, err)
					}
				}
				return records.CarryPlan(ctx, tx, "LEGION-208", 1, 2, true)
			}); err != nil {
				t.Fatal(err)
			}
			if task := rolloutTask(t, st, 2); string(task.StopCause) != "unknown" || rolloutEpisode(t, st, 2) != episode {
				t.Fatalf("carried task reads cause %q episode %d, want unknown episode %d", task.StopCause, rolloutEpisode(t, st, 2), episode)
			}
			if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := records.DeletePlan(ctx, tx, "LEGION-208", 1); err != nil {
					return err
				}
				fresh, err := records.MarkProcessed(ctx, tx, "unknown-stop-cause", destKey)
				if err != nil {
					return err
				}
				if fresh == told {
					return fmt.Errorf("destination mark fresh=%t, want %t", fresh, !told)
				}
				again, err := records.MarkProcessed(ctx, tx, "unknown-stop-cause", destKey)
				if err != nil || again {
					return fmt.Errorf("destination retry fresh=%t: %w", again, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Neither the copied plan nor its copied mark may survive a rolled-back carry.
func TestStopCauseCarryRollsBackItsCopiedMark(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "running", "", "")
	if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set state = 'stopped', stopped_reason = $1 where issue = 'LEGION-208' and generation = 1 and task = 'a'`, ownerReason); err != nil {
		t.Fatal(err)
	}
	episode := rolloutEpisode(t, st, 1)
	records := record.NewStore()
	sourceKey := fmt.Sprintf("LEGION-208:1:a:%d", episode)
	destKey := fmt.Sprintf("LEGION-208:2:a:%d", episode)
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.MarkProcessed(ctx, tx, "unknown-stop-cause", sourceKey)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := records.CarryPlan(t.Context(), tx, "LEGION-208", 1, 2, true); err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plan, err := records.Plan(ctx, tx, "LEGION-208", 2)
		if err != nil {
			return err
		}
		if plan != nil {
			return fmt.Errorf("the rolled-back plan survived: %+v", plan)
		}
		marked, err := records.Processed(ctx, tx, "unknown-stop-cause", destKey)
		if err != nil || marked {
			return fmt.Errorf("the rolled-back destination mark is %t: %w", marked, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Unknown stops are inventoried by project across every generation, including issues that are no
// longer in the workflow. Known stops, running tasks and another project's tasks are controls.
func TestUnknownStoppedTasksIncludesClosedIssuesAndEarlierGenerations(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "running", "", "")
	ctx := t.Context()
	for _, sql := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'closed', 'done', 2, 'backlog', 'A', 0),
		        ('OTHER-1', 'OTHER-1', 'OTHER', 'other', 'implementing', 1, 'in_progress', 'A', 0)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-208', 2, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now()),
		        ('OTHER-1', 1, 1, 'owner', 'artifact', 'legion-other-other-1-architect', now())`,
		`update plan_tasks set state = 'stopped', stopped_reason = 'the legacy stop' where issue = 'LEGION-208' and generation = 1 and task = 'a'`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position)
		 values ('LEGION-208', 2, 'a', 1, 'Build it.', 'stopped', 'a second legacy stop', 'step', 1),
		        ('OTHER-1', 1, 'a', 1, 'Build it.', 'stopped', 'another project', 'step', 1),
		        ('LEGION-208', 2, 'b', 1, 'Build it.', 'running', '', 'step', 1),
		        ('LEGION-208', 2, 'c', 1, 'Build it.', 'running', '', 'step', 1)`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, stopped_reason, running_kind, position, stop_cause)
		 values ('LEGION-208', 2, 'd', 1, 'Build it.', 'stopped', 'empty cause', 'step', 1, '')`,
	} {
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatalf("seed unknown stops: %v", err)
		}
	}
	records := record.NewStore()
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plan, err := records.Plan(ctx, tx, "LEGION-208", 2)
		if err != nil {
			return err
		}
		for _, task := range plan.Tasks {
			if task.Task == "c" {
				return records.StopTask(ctx, tx, task.ID, lostRoleReason, record.StopOwner)
			}
		}
		return fmt.Errorf("known control task c not found")
	}); err != nil {
		t.Fatal(err)
	}
	type inventory interface {
		UnknownStoppedTasks(context.Context, pgx.Tx, string) ([]record.PlanTask, error)
	}
	reader, ok := any(records).(inventory)
	if !ok {
		t.Fatal("the record store has no unknown-stop inventory")
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		tasks, err := reader.UnknownStoppedTasks(ctx, tx, "LEGION")
		if err != nil {
			return err
		}
		want := []struct {
			generation uint64
			task       string
		}{{1, "a"}, {2, "a"}, {2, "d"}}
		if len(tasks) != len(want) {
			return fmt.Errorf("inventory = %+v, want exactly the three unknown stops", tasks)
		}
		for i, task := range tasks {
			episode := reflect.ValueOf(task).FieldByName("StopCauseEpisode")
			if task.Issue != "LEGION-208" || task.Generation != want[i].generation || task.Task != want[i].task || string(task.StopCause) != "unknown" ||
				!episode.IsValid() || episode.Kind() != reflect.Int64 || episode.Int() <= 0 {
				return fmt.Errorf("inventory task %d = %+v, want LEGION-208/%s generation %d, unknown and a positive episode", i, task, want[i].task, want[i].generation)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Concurrent carry retries must leave one destination plan and one copied mark, never a partial
// carry or duplicate mark.
func TestStopCauseCarryConcurrentRetriesCopyOneMark(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "running", "", "")
	if _, err := st.Pool().Exec(t.Context(), `update plan_tasks set state = 'stopped', stopped_reason = $1 where issue = 'LEGION-208' and generation = 1 and task = 'a'`, ownerReason); err != nil {
		t.Fatal(err)
	}
	episode := rolloutEpisode(t, st, 1)
	records := record.NewStore()
	sourceKey := fmt.Sprintf("LEGION-208:1:a:%d", episode)
	destKey := fmt.Sprintf("LEGION-208:2:a:%d", episode)
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.MarkProcessed(ctx, tx, "unknown-stop-cause", sourceKey)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return records.CarryPlan(ctx, tx, "LEGION-208", 1, 2, true)
			})
		}()
	}
	close(start)
	successes := 0
	for range 2 {
		if err := <-results; err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent carry successes = %d, want exactly one", successes)
	}
	if got := rolloutEpisode(t, st, 2); got != episode {
		t.Fatalf("destination episode = %d, want source episode %d", got, episode)
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := records.MarkProcessed(ctx, tx, "unknown-stop-cause", destKey)
		if err != nil {
			return err
		}
		if fresh {
			return fmt.Errorf("the copied destination mark was absent")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A missing or mismatched stamp cannot make a known cause look trustworthy. These shapes cannot
// survive a write even though the inventory predicate also treats them as unknown.
func TestStopCauseRejectsNullAndMismatchedStamps(t *testing.T) {
	t.Parallel()
	st := stopCauseFixture(t, "running", "", "")
	rolloutStop(t, st, record.StopOwner, ownerReason)
	for _, tc := range []struct{ name, sql, code string }{
		{"null stamp", `update plan_tasks set stop_cause_stamp = null where task = 'a'`, "23502"},
		{"null episode", `update plan_tasks set stop_episode = null where task = 'a'`, "23502"},
		{"mismatched stamp", `update plan_tasks set stop_cause_stamp = stop_episode + 1 where task = 'a'`, "23514"},
		{"zero episode", `update plan_tasks set stop_episode = 0 where task = 'a'`, "23514"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := st.Pool().Exec(t.Context(), tc.sql)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tc.code {
				t.Fatalf("the write returned %v, want SQLSTATE %s", err, tc.code)
			}
		})
	}
}
