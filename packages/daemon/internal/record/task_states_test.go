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
	var previousID int64
	check := func(query func(context.Context, string, ...any) pgx.Row, want string, count int, replaced bool) {
		t.Helper()
		var raw []byte
		var id int64
		var pending int
		must(t, query(ctx, `select id, payload, count(*) over () from outbox
			where issue = $1 and kind = 'task_states' order by id desc limit 1`, planIssue).Scan(&id, &raw, &pending))
		var payload struct {
			Generation int `json:"plan_generation"`
			Tasks      []struct {
				ID    string `json:"task_id"`
				State string `json:"state"`
			} `json:"tasks"`
		}
		must(t, json.Unmarshal(raw, &payload))
		got := strconv.Itoa(payload.Generation) + "/"
		for _, task := range payload.Tasks {
			got += task.ID + ":" + task.State + " "
		}
		if got != want || payload.Tasks == nil || pending != count || (replaced && id <= previousID) || (!replaced && id != previousID) {
			t.Fatalf("snapshot #%d = %q, pending=%d (previous #%d); want %q, pending=%d, replaces=%t",
				id, got, pending, previousID, want, count, replaced)
		}
		previousID = id
	}
	inTx(t, st, func(tx pgx.Tx) {
		put(tx, 1, "a", "b")
		check(tx.QueryRow, "1/a:waiting b:waiting ", 1, true)
		leasedID := previousID
		_, err := tx.Exec(ctx, `update outbox set lease_token = 'test delivery', lease_until = $2 where id = $1`, leasedID, time.Now().Add(time.Hour))
		must(t, err)
		a := taskOf(t, tx, planIssue, 1, "a").ID
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{}, TaskRunning))
		check(tx.QueryRow, "1/a:running b:waiting ", 2, true)
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{Kind: PlaceMerge}, TaskRunning))
		check(tx.QueryRow, "1/a:running b:waiting ", 2, false)
		must(t, records.HoldTask(ctx, tx, a, ""))
		check(tx.QueryRow, "1/a:held b:waiting ", 2, true)
		must(t, records.HoldTask(ctx, tx, a, HoldEscalated))
		check(tx.QueryRow, "1/a:held b:waiting ", 2, false)
		must(t, records.ReleaseTask(ctx, tx, a))
		check(tx.QueryRow, "1/a:running b:waiting ", 2, true)
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{}, TaskPassed))
		check(tx.QueryRow, "1/a:passed b:waiting ", 2, true)
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{}, TaskDone))
		check(tx.QueryRow, "1/a:done b:waiting ", 2, true)
		put(tx, 2, "a", "b", "c")
		check(tx.QueryRow, "1/a:done b:waiting c:waiting ", 2, true)
		must(t, records.DeleteTasks(ctx, tx, planIssue, 1, []string{"c"}))
		check(tx.QueryRow, "1/a:done b:waiting ", 2, true)
		b := taskOf(t, tx, planIssue, 1, "b").ID
		must(t, records.StopTask(ctx, tx, b, "blocked"))
		check(tx.QueryRow, "1/a:done b:stopped ", 2, true)
		must(t, records.StopTask(ctx, tx, b, "still blocked"))
		check(tx.QueryRow, "1/a:done b:stopped ", 2, false)
		must(t, records.DeleteTasks(ctx, tx, planIssue, 1, []string{"b"}))
		check(tx.QueryRow, "1/a:done ", 2, true)
		put(tx, 3, "a")
		check(tx.QueryRow, "1/a:done ", 2, false)
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, false))
		check(tx.QueryRow, "2/a:waiting ", 2, true)
		must(t, records.DeletePlan(ctx, tx, planIssue, 2))
		check(tx.QueryRow, "2/", 2, true)
		must(t, records.DeletePlan(ctx, tx, planIssue, 2))
		check(tx.QueryRow, "2/", 2, false)
		// A late update of the old plan cannot replace the next generation's snapshot.
		must(t, records.MoveTask(ctx, tx, a, TaskPlace{}, TaskPassed))
		check(tx.QueryRow, "2/", 2, false)
		var lease string
		must(t, tx.QueryRow(ctx, `select lease_token from outbox where id = $1`, leasedID).Scan(&lease))
		if lease != "test delivery" {
			t.Fatalf("leased row %d lost its lease: %q", leasedID, lease)
		}
	})
	abort := errors.New("abort the transaction")
	committed := previousID
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.CarryPlan(ctx, tx, planIssue, 1, 3, false); err != nil {
			return err
		}
		check(tx.QueryRow, "3/a:waiting ", 2, true)
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatalf("roll back the task change: %v", err)
	}
	previousID = committed
	check(st.Pool().QueryRow, "2/", 2, false)
}

func TestTaskStateBootReadsOnlyTheStartingProjectsUnacknowledgedTasks(t *testing.T) {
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
		closed := closedIssueFixture("LEGION-210", 3)
		closed.Project = "LEGION"
		must(t, records.PutStanding(ctx, tx, closed, PhaseCopy{Phase: closed.Phase}))
		putTasks(t, tx, closed.Key, 3, 1, "archived")
		must(t, records.QueueCurrentTaskStates(ctx, tx, "LEGION", planGivenAt))
		must(t, records.QueueCurrentTaskStates(ctx, tx, "LEGION", planGivenAt))
		var issues []string
		must(t, tx.QueryRow(ctx, `select array_agg(issue order by issue) from outbox where kind = 'task_states'`).Scan(&issues))
		if !slices.Equal(issues, []string{planIssue, closed.Key}) {
			t.Fatalf("boot of LEGION queued snapshots for %v, want %s and %s", issues, planIssue, closed.Key)
		}
		row := OutboxRow{Issue: planIssue, LeaseToken: "boot delivery"}
		must(t, tx.QueryRow(ctx, `update outbox set lease_token = $2 where issue = $1 and kind = 'task_states'
			returning id, payload`, row.Issue, row.LeaseToken).Scan(&row.ID, &row.Payload))
		must(t, FinishTaskStateDelivery(ctx, tx, row, 3, true))
		must(t, records.QueueCurrentTaskStates(ctx, tx, "LEGION", planGivenAt))
		must(t, records.QueueCurrentTaskStates(ctx, tx, "OTHER", planGivenAt))
		var before int64
		must(t, tx.QueryRow(ctx, `select id from outbox where kind = 'task_states' and issue = $1`, otherIssue).Scan(&before))
		// An older daemon is still moving the other project's tasks. Its
		// current state is not known to the project's first upgraded peer.
		other := taskOf(t, tx, otherIssue, 3, "current")
		must(t, records.MoveTask(ctx, tx, other.ID, TaskPlace{}, TaskDone))
		must(t, records.QueueCurrentTaskStates(ctx, tx, "OTHER", planGivenAt))
		var after int64
		must(t, tx.QueryRow(ctx, `select id from outbox where kind = 'task_states' and issue = $1`, otherIssue).Scan(&after))
		if after <= before {
			t.Fatalf("boot reused task state revision %d instead of replacing it with a newer one", before)
		}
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
	want := []string{"LEGION-210/3/archived/waiting", otherIssue + "/3/current/done"}
	if !slices.Equal(got, want) {
		t.Fatalf("boot snapshots = %q, want %q", got, want)
	}
}

func TestTaskStateDeliveryRecordsOnlyAnExactAcknowledgementFromItsLease(t *testing.T) {
	st := migratedStore(t)
	ctx := t.Context()
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		queue := func(state string) OutboxRow {
			t.Helper()
			row := OutboxRow{Issue: planIssue, Kind: OutboxKindTaskStates, NextAt: planGivenAt, LeaseToken: "the current lease",
				Payload: json.RawMessage(`{"plan_generation":1,"tasks":[{"task_id":"a","state":"` + state + `"}]}`)}
			id, err := records.EnqueueID(ctx, tx, row)
			must(t, err)
			row.ID = id
			_, err = tx.Exec(ctx, `update outbox set lease_token = $2 where id = $1`, id, row.LeaseToken)
			must(t, err)
			return row
		}
		check := func(row OutboxRow, wantPending bool, wantSeq int64, wantState string) {
			t.Helper()
			var pending bool
			var seq int64
			var state string
			must(t, tx.QueryRow(ctx, `select exists(select 1 from outbox where id = $1),
				coalesce(ack.seq, 0), coalesce(ack.snapshot->'tasks'->0->>'state', '')
				from (select $2::text as issue) expected
				left join task_state_acknowledgements ack using (issue)`, row.ID, row.Issue).Scan(&pending, &seq, &state))
			if pending != wantPending || seq != wantSeq || state != wantState {
				t.Fatalf("row %d: pending=%t seq=%d state=%q, want pending=%t seq=%d state=%q",
					row.ID, pending, seq, state, wantPending, wantSeq, wantState)
			}
		}

		superseded := queue("waiting")
		lost := superseded
		lost.LeaseToken = "an earlier lease"
		must(t, FinishTaskStateDelivery(ctx, tx, lost, 1, true))
		check(superseded, true, 0, "")
		must(t, FinishTaskStateDelivery(ctx, tx, superseded, 1, false))
		check(superseded, false, 0, "")

		older, newer := queue("passed"), queue("done")
		must(t, FinishTaskStateDelivery(ctx, tx, newer, 1, true))
		check(newer, false, newer.ID, "done")
		must(t, FinishTaskStateDelivery(ctx, tx, older, 1, true))
		check(older, false, newer.ID, "done")
	})
}

func TestTaskStateBootRepairsAPendingChangeAfterAnOlderDaemon(t *testing.T) {
	st := migratedStore(t)
	ctx := t.Context()
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(planIssue)
		issue.Project = "LEGION"
		must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase}))
		putTasks(t, tx, issue.Key, issue.Generation, 1, "work")
		must(t, records.QueueCurrentTaskStates(ctx, tx, issue.Project, planGivenAt))
		confirmed := OutboxRow{Issue: issue.Key, LeaseToken: "boot delivery"}
		must(t, tx.QueryRow(ctx, `update outbox set lease_token = $2 where issue = $1 and kind = 'task_states'
			returning id, payload`, confirmed.Issue, confirmed.LeaseToken).Scan(&confirmed.ID, &confirmed.Payload))
		must(t, FinishTaskStateDelivery(ctx, tx, confirmed, issue.Generation, true))

		producer := NewStore()
		producer.PublishTaskStates(producer.Enqueue, time.Now)
		task := taskOf(t, tx, issue.Key, issue.Generation, "work")
		must(t, producer.MoveTask(ctx, tx, task.ID, TaskPlace{}, TaskRunning))
		var pending int64
		var state string
		must(t, tx.QueryRow(ctx, `select id, payload->'tasks'->0->>'state' from outbox
			where issue = $1 and kind = 'task_states'`, issue.Key).Scan(&pending, &state))
		if state != "running" {
			t.Fatalf("pending snapshot has state %q, want running", state)
		}
		// The old daemon changes the task but does not publish task states.
		must(t, records.MoveTask(ctx, tx, task.ID, TaskPlace{}, TaskWaiting))
		must(t, records.QueueCurrentTaskStates(ctx, tx, issue.Project, planGivenAt))
		var replacement int64
		var count int
		must(t, tx.QueryRow(ctx, `select id, payload->'tasks'->0->>'state', count(*) over ()
			from outbox where issue = $1 and kind = 'task_states' order by id desc limit 1`,
			issue.Key).Scan(&replacement, &state, &count))
		if count != 1 || replacement <= pending || state != "waiting" {
			t.Fatalf("boot queued %d snapshots, newest #%d is %q; want one waiting snapshot newer than #%d",
				count, replacement, state, pending)
		}
	})
}
