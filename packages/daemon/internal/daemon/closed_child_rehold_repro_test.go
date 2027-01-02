package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// The rig of the closed-child check notice is the smallest real path: the closed child LEGION-2 of the
// root LEGION-1, whose architect works; a Dispatch board that serves the child's verified close and
// its failed result; and the outbox's own publish and finish of the notice row.
const (
	closedReholdRoot       = "LEGION-1"
	closedReholdChild      = "LEGION-2"
	closedReholdParentTask = "build-child"
	closedReholdResult     = "3b241101-e2bb-4255-8caf-4136c566a962"
	closedReholdCommit     = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	closedReholdCheck      = "c-close"
)

var closedReholdClosedAt = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

// closedReholdProof is the proof task_reconcile.go builds for the child's failed result: the
// verified close is event 21 at sequence 2, and the result is event 22 at sequence 3.
var closedReholdProof = record.ClosedChildNoticeProof{
	Parent: closedReholdRoot, ParentTask: closedReholdParentTask, Tree: closedReholdRoot, Generation: 1,
	CloseEvent: 21, CloseSeq: 2, ResultEvent: 22, ResultSeq: 3, ResultID: closedReholdResult,
}

// closedReholdReason is the text the composition gives the notice: the stored defect's own text
// (workflow/closed_check_failed.go and task_reconcile.go).
var closedReholdReason = fmt.Sprintf("Dispatch recorded failure %s at commit %s.", closedReholdResult, closedReholdCommit)

// closedReholdBoard serves the Dispatch reads readClosedChildNoticeProof makes, and the child's
// event log as EventsPage pages it. A method it does not implement panics on its nil client.
type closedReholdBoard struct {
	dispatch.Client
	snapshots map[string]dispatch.WorkflowSnapshot
	events    []closedReholdEvent
}

// closedReholdEvent is one event of the child, as Dispatch stores it.
type closedReholdEvent struct {
	id, seq int64
	raw     json.RawMessage
}

func (b *closedReholdBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	snapshot, found := b.snapshots[issue]
	if !found {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("the board holds no workflow of %s", issue)
	}
	return snapshot, nil
}

func (b *closedReholdBoard) PutTaskPlan(context.Context, string, string, dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, errors.New("the board takes no task plan")
}

func (b *closedReholdBoard) IssueEvent(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	for _, event := range b.events {
		if issue == closedReholdChild && event.id == id {
			return event.raw, true, nil
		}
	}
	return nil, false, nil
}

func (b *closedReholdBoard) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	page := dispatch.EventPage{Last: after}
	for _, event := range b.events {
		if issue == closedReholdChild && event.seq > after {
			page.Events, page.Last = append(page.Events, event.raw), event.seq
		}
	}
	return page, nil
}

// newClosedReholdBoard holds the child closed by a person's verified close, its own check's failed
// result after the close, and the parent's open task that binds the closed child.
func newClosedReholdBoard(t *testing.T) *closedReholdBoard {
	t.Helper()
	person := dispatch.Actor{Kind: "user", ID: "person"}
	event := func(id, seq int64, kind string, actor dispatch.Actor, at time.Time, payload map[string]any) closedReholdEvent {
		raw, err := json.Marshal(map[string]any{"id": id, "issue_key": closedReholdChild, "seq": seq, "type": kind,
			"actor": map[string]string{"kind": actor.Kind, "id": actor.ID}, "created_at": at, "payload": payload})
		if err != nil {
			t.Fatalf("encode event %d of %s: %v", id, closedReholdChild, err)
		}
		return closedReholdEvent{id: id, seq: seq, raw: raw}
	}
	proof := closedReholdProof
	board := &closedReholdBoard{events: []closedReholdEvent{
		event(20, 1, "issue.created", person, closedReholdClosedAt.Add(-time.Hour),
			map[string]any{"key": closedReholdChild, "status": "todo", "parent": closedReholdRoot}),
		event(proof.CloseEvent, proof.CloseSeq, "issue.closed", person, closedReholdClosedAt, map[string]any{
			"key": closedReholdChild, "status": record.DoneStatus, "parent": closedReholdRoot, "closed_at": closedReholdClosedAt,
			"close": map[string]any{"disposition": "verified", "request_id": "a45df778-7cbd-44bf-88a8-904d3f019d26"}}),
		event(proof.ResultEvent, proof.ResultSeq, "result.recorded", dispatch.Actor{Kind: "session", ID: "ses_tester"},
			closedReholdClosedAt.Add(time.Minute), map[string]any{"result_id": closedReholdResult, "issue": closedReholdChild,
				"check_issue": closedReholdChild, "check_block_id": closedReholdCheck, "verdict": "fail", "commit_sha": closedReholdCommit}),
	}}
	closed := &dispatch.WorkflowPeopleSource{EventID: proof.CloseEvent, Sequence: proof.CloseSeq, At: closedReholdClosedAt, Actor: person}
	board.snapshots = map[string]dispatch.WorkflowSnapshot{
		closedReholdChild: {Issue: closedReholdChild, Project: "LEGION", Revision: proof.ResultSeq, Status: record.DoneStatus,
			Parent: &dispatch.WorkflowTaskReference{Issue: closedReholdRoot, TaskKey: closedReholdParentTask},
			People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: record.DoneStatus, IssueRevision: proof.ResultSeq, Changed: closed}}},
		closedReholdRoot: {Issue: closedReholdRoot, Project: "LEGION", Revision: 9, Open: true, Status: "in_progress",
			Plan: &dispatch.WorkflowPlan{ID: "plan-1", Generation: 1, Source: "owner",
				Tasks: []dispatch.WorkflowTask{{ID: "task-child", Role: "implementer", ChildIssue: closedReholdChild}}},
			Tasks: []dispatch.WorkflowTaskSlot{{ID: "task-child", Key: closedReholdParentTask, Role: "implementer",
				Child: &dispatch.WorkflowIssueState{Issue: closedReholdChild, Status: record.DoneStatus}}}},
	}
	return board
}

// closedReholdRig is the outbox of the closed child's tree, with its records, its Envoy publisher
// and its log, which a failure prints.
type closedReholdRig struct {
	pool      *store.Pool
	records   record.Store
	runner    *outbox
	publisher *holderPublisher
	logs      *testlog.Buffer
}

func newClosedReholdRig(t *testing.T) closedReholdRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := closedReholdRoot
	putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	putOutboxIssue(t, pool, records, record.Issue{Key: closedReholdChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Child", Phase: phase.Done, Generation: closedReholdProof.Generation, Status: record.DoneStatus})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, root, supervise.StateWorking, "ses_live")
	logs := &testlog.Buffer{}
	publisher := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", project: "legion",
		records: records, dispatch: newClosedReholdBoard(t), notices: publisher, supervisor: sup,
		now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return closedReholdRig{pool: pool, records: records, runner: runner, publisher: publisher, logs: logs}
}

// keepCheckFailure writes the defect the composition's fact transaction keeps for the failed result
// before it offers the notice (workflow/closed_check_failed.go), so the durable state is what
// production holds then.
func (r closedReholdRig) keepCheckFailure(t *testing.T) {
	t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutDefect(ctx, tx, record.Defect{Issue: closedReholdChild, Generation: closedReholdProof.Generation,
			Kind: record.DefectKindCheck, Text: closedReholdReason, Check: closedReholdCheck, Result: closedReholdResult,
			Head: closedReholdCommit, ReportedAt: closedReholdClosedAt.Add(time.Minute)})
		return err
	}); err != nil {
		t.Fatalf("keep the failed check of %s: %v", closedReholdChild, err)
	}
}

// publishOnce runs the outbox once and returns its publish number want, which it requires to reach
// the root's architect, with every row finished: a published notice row is deleted.
func (r closedReholdRig) publishOnce(t *testing.T, want int) outboxPublish {
	t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	_, delivered := r.publisher.snapshot()
	if len(delivered) != want || delivered[want-1].topic != architectTopic(t, closedReholdRoot) || outboxRows(t, r.pool) != 0 {
		t.Fatalf("published %+v with %d rows left; want publish %d at the architect of %s and no row left. The outbox log:\n%s",
			delivered, outboxRows(t, r.pool), want, closedReholdRoot, r.logs.String())
	}
	return delivered[want-1]
}

// queued decodes each notice row of the outbox as the outbox decodes it to run it.
func (r closedReholdRig) queued(t *testing.T) []record.OutboxPayload {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), "select id, issue, payload::text from outbox where kind = 'notice' order by id")
	if err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	defer rows.Close()
	got := []record.OutboxPayload{}
	for rows.Next() {
		row := record.OutboxRow{Kind: record.OutboxKindNotice}
		var payload string
		if err := rows.Scan(&row.ID, &row.Issue, &payload); err != nil {
			t.Fatalf("scan a notice row: %v", err)
		}
		row.Payload = []byte(payload)
		decoded, err := record.DecodeOutboxPayload(row)
		if err != nil || row.Issue != closedReholdChild {
			t.Fatalf("notice row %d of %s = %s decodes to %+v, %v; want a notice of %s", row.ID, row.Issue, payload, decoded, err, closedReholdChild)
		}
		got = append(got, decoded)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	return got
}

// TestACopyOfAClosedChildCheckNoticeGoesOutUnderItsRowsKey: a copy that an earlier release left in
// the outbox is published to the architect as the original was, as the plain notice without its proof
// and under the original row's key.
func TestACopyOfAClosedChildCheckNoticeGoesOutUnderItsRowsKey(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	notice := rig.offer(t)
	plain := func(sent outboxPublish) bool {
		published, ok := sent.payload.(record.Notice)
		return ok && published.Kind == notice.Kind && published.Reason == notice.Reason && published.ResendOf == 0
	}
	sent := rig.publishOnce(t, 1)
	if !plain(sent) {
		t.Fatalf("published %+v; want the plain closed-check-failed notice without its proof", sent.payload)
	}
	rig.queueCopy(t, sent, 1)
	if resent := rig.publishOnce(t, 2); !plain(resent) || resent.key != sent.key {
		t.Fatalf("the copy went out as %+v under %q; want the plain closed-check-failed notice under %s, the key of the row it copies",
			resent.payload, resent.key, sent.key)
	}
}

func TestAClosedChildNoticeDropsItsSavedFormerAncestorBeforeExecution(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newClosedReholdRig(t)
	rig.keepCheckFailure(t)
	notice := record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: closedReholdReason}
	row := leasedOutboxRow(t, rig.pool, rig.records, mustOutboxRow(t, closedReholdChild,
		record.ClosedChildCheckNotice{Notice: notice, Proof: closedReholdProof}, time.Now()))
	body, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		first, err := rig.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, record.FirstPublish{
			Topic: architectTopic(t, "LEGION-9"), DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt),
			Message: noticeSummary(notice.Kind, row.Issue), Payload: string(body),
		}, nil)
		row.FirstPublish = &first
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rig.runner.beforeExecute = func(row record.OutboxRow) {
		t.Errorf("notice %d reached execution with a saved destination outside its ancestry", row.ID)
	}
	if err := rig.runner.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	rig.runner.settle(ctx, row, nil)
	if attempted, _ := rig.publisher.snapshot(); attempted != 0 || outboxRows(t, rig.pool) != 0 {
		t.Fatalf("former-ancestor notice made %d publish attempts and left %d rows; want neither", attempted, outboxRows(t, rig.pool))
	}
}
