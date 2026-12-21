package record

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTaskStateOutboxFollowsCommittedTaskChanges(t *testing.T) {
	st := migratedStore(t)
	ctx := t.Context()
	records := NewStore()
	records.PublishTaskStates(records.Enqueue, time.Now)
	put := func(tx pgx.Tx, version int, ids ...string) {
		t.Helper()
		v := PlanVersion{Issue: planIssue, Generation: 1, Version: version, ArtifactID: planAuthor,
			Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		tasks := make([]PlanTask, 0, len(ids))
		for _, id := range ids {
			tasks = append(tasks, PlanTask{Issue: planIssue, Generation: 1, Task: id, PlanVersion: version, State: TaskWaiting})
		}
		must(t, records.PutPlan(ctx, tx, v, tasks, nil))
	}
	read := func() []string {
		t.Helper()
		rows, err := st.Pool().Query(ctx, `select payload from outbox where issue = $1 and kind = 'task_states' order by id`, planIssue)
		must(t, err)
		defer rows.Close()
		var got []string
		for rows.Next() {
			var payload struct {
				Generation int `json:"plan_generation"`
				Tasks      []struct {
					ID    string `json:"task_id"`
					State string `json:"state"`
				} `json:"tasks"`
			}
			var raw []byte
			must(t, rows.Scan(&raw))
			must(t, json.Unmarshal(raw, &payload))
			if payload.Generation != 1 && payload.Generation != 2 || payload.Tasks == nil {
				t.Fatalf("invalid snapshot: %s", raw)
			}
			snapshot := strconv.Itoa(payload.Generation) + "/"
			for _, task := range payload.Tasks {
				snapshot += task.ID + ":" + task.State + " "
			}
			got = append(got, snapshot)
		}
		must(t, rows.Err())
		return got
	}
	inTx(t, st, func(tx pgx.Tx) {
		put(tx, 1, "a", "b")
		a := taskOf(t, tx, planIssue, 1, "a").ID
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{}, TaskRunning))
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{Kind: PlaceMerge}, TaskRunning))
		must(t, records.HoldTask(ctx, tx, a, ""))
		must(t, records.HoldTask(ctx, tx, a, HoldEscalated))
		must(t, records.ReleaseTask(ctx, tx, a))
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{}, TaskPassed))
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{}, TaskDone))
		b := taskOf(t, tx, planIssue, 1, "b").ID
		must(t, records.StopTask(ctx, tx, b, "blocked"))
		must(t, records.StopTask(ctx, tx, b, "still blocked"))
		must(t, records.DeleteTasks(ctx, tx, planIssue, 1, []string{"b"}))
		put(tx, 2, "a")
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, false))
		must(t, records.DeletePlan(ctx, tx, planIssue, 2))
		must(t, records.DeletePlan(ctx, tx, planIssue, 2))
	})
	abort := errors.New("abort the transaction")
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.DeletePlan(ctx, tx, planIssue, 1); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("roll back the task change: %v", err)
	}
	want := []string{"1/a:waiting b:waiting ", "1/a:running b:waiting ", "1/a:held b:waiting ", "1/a:running b:waiting ",
		"1/a:passed b:waiting ", "1/a:done b:waiting ", "1/a:done b:stopped ", "1/a:done ", "2/a:waiting ", "2/"}
	if got := read(); !slices.Equal(got, want) {
		t.Fatalf("committed snapshots = %q, want %q", got, want)
	}
}

func TestTaskStateBootReadsOnlyTheStartingProjectsCurrentTasks(t *testing.T) {
	st := migratedStore(t)
	ctx := t.Context()
	records := NewStore()
	const otherIssue = "OTHER-1"
	inTx(t, st, func(tx pgx.Tx) {
		for project, key := range map[string]string{"LEGION": planIssue, "OTHER": otherIssue} {
			issue := issueFixture(key)
			issue.Project = project
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase}))
			putTasks(t, tx, key, 2, 1, "old-generation")
			putTasks(t, tx, key, 3, 1, "current")
		}
		must(t, records.QueueCurrentTaskStates(ctx, tx, "LEGION"))
		must(t, records.QueueCurrentTaskStates(ctx, tx, "LEGION"))
		// An older daemon is still moving the other project's tasks. Its
		// current state is not known to the project's first upgraded peer.
		other := taskOf(t, tx, otherIssue, 3, "current")
		must(t, records.MoveTask(ctx, tx, other.ID, TaskPlace{}, TaskDone))
		must(t, records.QueueCurrentTaskStates(ctx, tx, "OTHER"))
	})
	rows, err := st.Pool().Query(ctx, `select issue, payload->>'plan_generation', payload->'tasks'->0->>'task_id',
		payload->'tasks'->0->>'state' from outbox where kind = 'task_states' order by issue, id`)
	must(t, err)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var issue, generation, id, state string
		must(t, rows.Scan(&issue, &generation, &id, &state))
		got = append(got, issue+"/"+generation+"/"+id+"/"+state)
	}
	must(t, rows.Err())
	want := []string{planIssue + "/3/current/waiting", otherIssue + "/3/current/done"}
	if !slices.Equal(got, want) {
		t.Fatalf("boot snapshots = %q, want %q", got, want)
	}
}
