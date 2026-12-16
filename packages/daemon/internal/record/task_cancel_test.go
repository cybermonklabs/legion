package record

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// cancelWorkID is an opaque work id as the cancel_task carrier mints one: a random version 4 uuid,
// which names no issue key.
const cancelWorkID = "6f1c2a4e-8b3d-4c7e-9a2f-1d5e6b7c8a90"

// cancelHead is the head the fixture cancellation keeps under its archival tag.
const cancelHead = "0123456789abcdef0123456789abcdef01234567"

// cancellationOf is the disposition of the fixture cancellation of task of planIssue at generation
// 1: its work id, repository, head, tag and the defect's text.
func cancellationOf(task string) TaskDisposition {
	return TaskDisposition{Issue: planIssue, Generation: 1, Task: task, WorkID: cancelWorkID, Repository: "acme/widgets",
		Head: cancelHead, Tag: ArchivalTag(cancelWorkID, cancelHead),
		Reason:      "task " + task + " of " + planIssue + " failed at its head, and every task it reads is on main.",
		CancelledAt: planGivenAt.Add(time.Hour)}
}

// standPassed writes task of planIssue at generation 1 passed at its first step, waiting for its
// attestation, with a passed head, a joined head and a joined input: what the record holds of an
// integration task when its head fails.
func standPassed(t *testing.T, tx pgx.Tx, task string) {
	t.Helper()
	_, err := tx.Exec(context.Background(), `update plan_tasks set state = 'passed', running_kind = 'step', position = 1,
		passed_head = $3, joined_head = $3, joined_inputs = '{"a": "1111111111111111111111111111111111111111"}',
		step_wait = 'attestation', step_wait_since = $4 where issue = $1 and generation = 1 and task = $2`,
		planIssue, task, cancelHead, planGivenAt)
	must(t, err)
}

// transactErr runs fn in a transaction of st and answers its error, for a test that expects a
// refusal, which inTx would fail the test for.
func transactErr(st *store.Store, fn func(pgx.Tx) error) error {
	return store.Transact(context.Background(), st.Pool(), func(_ context.Context, tx pgx.Tx) error { return fn(tx) })
}

// A cancellation commits two things in the caller's one transaction (R16, INFRA-3570): the
// disposition of the task, its repository, head, archival tag and the defect's text, and the task
// cancelled, with its passed head, joined head, joined inputs and step wait ended, at the place it
// stood. A second cancellation of the cancelled task, at another head, changes nothing: the first
// disposition stands. The control is the read of the same task before the commit, which is passed
// and holds no disposition.
func TestACancellationCommitsItsDispositionAndTheTaskCancelled(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "join", "other")
		standPassed(t, tx, "join")
	})
	inTx(t, st, func(tx pgx.Tx) {
		before := taskOf(t, tx, planIssue, 1, "join")
		if before.State != TaskPassed || before.PassedHead != cancelHead {
			t.Fatalf("the fixture task before the commit = %+v, want it passed at %s", before, cancelHead)
		}
		held, err := NewStore().TaskDisposition(ctx, tx, planIssue, 1, "join")
		must(t, err)
		if held != nil {
			t.Fatalf("the disposition before the commit = %+v, want none", *held)
		}
	})
	want := cancellationOf("join")
	inTx(t, st, func(tx pgx.Tx) {
		cancelled, err := NewStore().CancelTask(ctx, tx, want)
		if err != nil || !cancelled {
			t.Fatalf("CancelTask = %v, %v; want the task cancelled", cancelled, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		got := taskOf(t, tx, planIssue, 1, "join")
		if got.State != TaskCancelled || got.PassedHead != "" || got.JoinedHead != "" || got.JoinedInputs != nil ||
			got.StepWait != StepWaitNone || got.StepWaitSince != nil || got.Place != (TaskPlace{Kind: PlaceStep, Position: 1}) {
			t.Fatalf("the task after the commit = %+v, want it cancelled at step 1 with its heads, join and wait ended", got)
		}
		if other := taskOf(t, tx, planIssue, 1, "other"); other.State != TaskWaiting {
			t.Fatalf("the other task after the commit = %+v, want it waiting as it was", other)
		}
		held, err := NewStore().TaskDisposition(ctx, tx, planIssue, 1, "join")
		must(t, err)
		if held == nil || !reflect.DeepEqual(*held, want) {
			t.Fatalf("the disposition after the commit = %+v, want %+v", held, want)
		}
	})
	again := want
	again.Head = strings.Repeat("b", 40)
	again.Tag = ArchivalTag(again.WorkID, again.Head)
	inTx(t, st, func(tx pgx.Tx) {
		cancelled, err := NewStore().CancelTask(ctx, tx, again)
		if err != nil || cancelled {
			t.Fatalf("CancelTask of the cancelled task at another head = %v, %v; want nothing cancelled and no error", cancelled, err)
		}
		held, err := NewStore().TaskDisposition(ctx, tx, planIssue, 1, "join")
		must(t, err)
		if held == nil || !reflect.DeepEqual(*held, want) {
			t.Fatalf("the disposition after a second cancellation = %+v, want the first, %+v", held, want)
		}
	})
}

// A task that moved on before the cancellation's commit, done or waiting, is left as it stands, and
// no disposition is written for it; a task its plan does not hold is refused, naming it. The control
// is the passed task of TestACancellationCommitsItsDispositionAndTheTaskCancelled, which the same
// call cancels.
func TestACancellationLeavesATaskThatMovedOnAsItStands(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "done", "waiting")
		_, err := tx.Exec(ctx, `update plan_tasks set state = 'done', running_kind = 'merge', position = 0
			where issue = $1 and generation = 1 and task = 'done'`, planIssue)
		must(t, err)
	})
	for _, task := range []string{"done", "waiting"} {
		inTx(t, st, func(tx pgx.Tx) {
			before := taskOf(t, tx, planIssue, 1, task)
			cancelled, err := NewStore().CancelTask(ctx, tx, cancellationOf(task))
			if err != nil || cancelled {
				t.Fatalf("CancelTask of the %s task = %v, %v; want nothing cancelled and no error", task, cancelled, err)
			}
			if after := taskOf(t, tx, planIssue, 1, task); !reflect.DeepEqual(after, before) {
				t.Fatalf("the %s task after the cancellation = %+v, want it as it stood, %+v", task, after, before)
			}
			held, err := NewStore().TaskDisposition(ctx, tx, planIssue, 1, task)
			must(t, err)
			if held != nil {
				t.Fatalf("the disposition of the %s task = %+v, want none", task, *held)
			}
		})
	}
	if err := transactErr(st, func(tx pgx.Tx) error {
		_, err := NewStore().CancelTask(ctx, tx, cancellationOf("gone"))
		return err
	}); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("CancelTask of a task the plan does not hold = %v, want a refusal naming it", err)
	}
}

// A cancellation is refused before it writes anything, naming why, where it names no archival tag of
// its own work id and head, a work id that is no random uuid (an issue key among them: the tag's
// namespace takes no private key), a head that is no full commit id, no repository or no reason.
// The table's checks refuse the same rows (migration 20261215212918), and the refusal named here is
// the store's own, made before any statement. The control is the fixture cancellation itself, which
// commits.
func TestACancellationIsRefusedWithoutItsArchivalTag(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "join")
		standPassed(t, tx, "join")
	})
	for _, tc := range []struct {
		name, why string
		change    func(*TaskDisposition)
	}{
		{"another tag", "not its archival tag", func(d *TaskDisposition) {
			d.Tag = "refs/tags/legion-cancelled/" + d.WorkID + "/" + strings.Repeat("c", 40)
		}},
		{"an issue key as the work id", "a random uuid", func(d *TaskDisposition) { d.WorkID, d.Tag = planIssue, ArchivalTag(planIssue, d.Head) }},
		{"a short head", "full commit id", func(d *TaskDisposition) { d.Head, d.Tag = "0123456", ArchivalTag(d.WorkID, "0123456") }},
		{"no repository", `must be "owner/name"`, func(d *TaskDisposition) { d.Repository = "" }},
		{"no reason", "names its reason", func(d *TaskDisposition) { d.Reason = " " }},
	} {
		d := cancellationOf("join")
		tc.change(&d)
		err := transactErr(st, func(tx pgx.Tx) error {
			_, err := NewStore().CancelTask(ctx, tx, d)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), tc.why) {
			t.Fatalf("CancelTask with %s = %v, want a refusal naming %q", tc.name, err, tc.why)
		}
		inTx(t, st, func(tx pgx.Tx) {
			if got := taskOf(t, tx, planIssue, 1, "join"); got.State != TaskPassed {
				t.Fatalf("the task after the refused cancellation with %s = %+v, want it passed as it stood", tc.name, got)
			}
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		if cancelled, err := NewStore().CancelTask(ctx, tx, cancellationOf("join")); err != nil || !cancelled {
			t.Fatalf("CancelTask of the fixture = %v, %v; want it cancelled", cancelled, err)
		}
	})
}

// The work id of a task's cancellation is read before a carrier mints one, so a task gets one work
// id however often the core cancels it: the id of a task_cancel row still queued for the task, else
// the id its recorded disposition holds, else none. queued is true only for a row queued at the same
// head. A row or a disposition of another task, or of another generation, is none of the task's.
func TestTheWorkIDOfACancellationIsReadFromItsQueuedRowThenItsDisposition(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	const otherID = "0b7e9d2c-5a14-4f3b-8c6d-2e9f7a1b3c4d"
	inTx(t, st, func(tx pgx.Tx) {
		putTasks(t, tx, planIssue, 1, 1, "join", "done")
		standPassed(t, tx, "join")
		standPassed(t, tx, "done")
		row, err := NewOutboxRow(planIssue, TaskCancel{Generation: 1, Task: "join", WorkID: cancelWorkID, Repository: "acme/widgets",
			Head: cancelHead, Reason: "the defect"}, planGivenAt)
		must(t, err)
		must(t, NewStore().Enqueue(ctx, tx, row))
		recorded := cancellationOf("done")
		recorded.WorkID, recorded.Tag = otherID, ArchivalTag(otherID, recorded.Head)
		cancelled, err := NewStore().CancelTask(ctx, tx, recorded)
		must(t, err)
		if !cancelled {
			t.Fatal("the fixture cancellation of done committed nothing")
		}
	})
	for _, tc := range []struct {
		generation         uint64
		task, head, workID string
		queued             bool
	}{
		{1, "join", cancelHead, cancelWorkID, true},
		{1, "join", strings.Repeat("e", 40), cancelWorkID, false},
		{1, "done", cancelHead, otherID, false},
		{2, "join", cancelHead, "", false},
		{1, "other", cancelHead, "", false},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			id, queued, err := NewStore().CancelWorkID(ctx, tx, planIssue, tc.generation, tc.task, tc.head)
			must(t, err)
			if id != tc.workID || queued != tc.queued {
				t.Fatalf("CancelWorkID of task %s at generation %d = %q, %v; want %q, %v", tc.task, tc.generation, id, queued, tc.workID, tc.queued)
			}
		})
	}
}

// A task_cancel row runs on the documents lane, decodes back to the payload it was queued with, and
// is refused when it is queued without its task, its work id as a random uuid, its repository, its
// head as a full commit id or its reason.
func TestATaskCancelRowRoundTripsAndRefusesAnIncompleteOne(t *testing.T) {
	valid := TaskCancel{Generation: 1, Task: "join", WorkID: cancelWorkID, Repository: "acme/widgets", Head: cancelHead, Reason: "the defect"}
	if lane := LaneOf(OutboxKindTaskCancel); lane != LaneDocuments {
		t.Fatalf("the lane of task_cancel = %q, want %q", lane, LaneDocuments)
	}
	row, err := NewOutboxRow(planIssue, valid, planGivenAt)
	must(t, err)
	if row.Kind != OutboxKindTaskCancel {
		t.Fatalf("the row's kind = %q, want %q", row.Kind, OutboxKindTaskCancel)
	}
	decoded, err := DecodeOutboxPayload(row)
	must(t, err)
	if !reflect.DeepEqual(decoded, valid) {
		t.Fatalf("the decoded payload = %#v, want %#v", decoded, valid)
	}
	for _, tc := range []struct {
		name   string
		change func(*TaskCancel)
	}{
		{"no task", func(p *TaskCancel) { p.Task = "" }},
		{"an issue key as the work id", func(p *TaskCancel) { p.WorkID = planIssue }},
		{"no repository", func(p *TaskCancel) { p.Repository = "" }},
		{"a short head", func(p *TaskCancel) { p.Head = "0123456" }},
		{"no reason", func(p *TaskCancel) { p.Reason = "" }},
	} {
		p := valid
		tc.change(&p)
		if _, err := NewOutboxRow(planIssue, p, planGivenAt); err == nil {
			t.Fatalf("a task_cancel row with %s was queued, want a refusal", tc.name)
		}
	}
}
