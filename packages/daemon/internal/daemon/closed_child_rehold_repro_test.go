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

// The rig of the closed-child re-hold (INFRA-3570) is the smallest real path: the closed child
// LEGION-2 of the root LEGION-1, whose architect works; a Dispatch board that serves the child's
// verified close and its failed result; the outbox's own publish and finish of the notice row;
// and the exception Envoy sends for that publish, handed to the outbox as its NATS subscription
// hands it.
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
// before it offers the notice (workflow/closed_check_failed.go), so the durable state at the
// exception is what production holds then.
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

// except hands the outbox the exception Envoy sends when its listener cannot forward the publish
// to the architect's live session: the publish's topic, summary, payload and dedupe key.
func (r closedReholdRig) except(t *testing.T, sent outboxPublish) {
	t.Helper()
	report := laneReport{"evt-exception", "delivery_failed", sent.topic, sent.message, sent.payload, sent.key, "ses_live"}
	if err := r.runner.rehold(context.Background(), report.envelope(t)); err != nil {
		t.Fatalf("handle the exception of the publish under %s: %v", sent.key, err)
	}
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

// TestAClosedChildCheckNoticeIsQueuedAgainAfterAnExceptionThatFollowsItsPublish is the reproduction
// of INFRA-3570's re-hold gap. The closed-child check notice publishes and its row is deleted; then
// Envoy reports that its listener could not forward the publish. The requirement: the notice is
// queued again for the architect, with its proof, as an ordinary notice is. On the base the decode refuses kind closed-check-failed
// (validNoticeKind), so nothing is queued; behind it, no published key is kept and a copy's resend_of is refused (validateOutboxPayload).
func TestAClosedChildCheckNoticeIsQueuedAgainAfterAnExceptionThatFollowsItsPublish(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.keepCheckFailure(t)
	notice := record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: closedReholdReason}
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, closedReholdChild,
		record.ClosedChildCheckNotice{Notice: notice, Proof: closedReholdProof}, time.Now()))

	sent := rig.publishOnce(t, 1)
	if published, ok := sent.payload.(record.Notice); !ok || published.Kind != notice.Kind || published.Reason != notice.Reason {
		t.Fatalf("published %+v; want the plain closed-check-failed notice without its proof", sent.payload)
	}
	rig.except(t, sent)

	original, _, _, _ := record.ParseOutboxKey(sent.key)
	queued := rig.queued(t)
	copied, closedChild := record.ClosedChildCheckNotice{}, len(queued) == 1
	if closedChild {
		copied, closedChild = queued[0].(record.ClosedChildCheckNotice)
	}
	if !closedChild || copied.Proof != closedReholdProof || copied.Kind != notice.Kind || copied.Reason != notice.Reason ||
		copied.Resends != 1 || copied.ResendOf != original {
		t.Fatalf("after the exception of the publish under %s the outbox queues %+v; want one closed-child check notice of %s "+
			"with its proof %+v, counted as one re-send of row %d", sent.key, queued, closedReholdChild, closedReholdProof, original)
	}
	resent := rig.publishOnce(t, 2)
	if published, ok := resent.payload.(record.Notice); !ok || published.Kind != notice.Kind || resent.key != sent.key {
		t.Fatalf("the copy went out as %+v under %q; want the closed-check-failed notice under %s, the key of row %d",
			resent.payload, resent.key, sent.key, original)
	}
}

// TestAnOrdinaryNoticeOfTheClosedChildIsQueuedAgainAfterTheSameException is the control of the
// reproduction: in the same rig an ordinary notice of the same child, which deliverNotice publishes,
// is queued again by the same exception path and published again to the architect. It shows the
// reproduction can see a re-hold.
func TestAnOrdinaryNoticeOfTheClosedChildIsQueuedAgainAfterTheSameException(t *testing.T) {
	t.Parallel()
	rig := newClosedReholdRig(t)
	rig.keepCheckFailure(t)
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, closedReholdChild, notice, time.Now()))

	sent := rig.publishOnce(t, 1)
	rig.except(t, sent)

	original, _, _, _ := record.ParseOutboxKey(sent.key)
	queued := rig.queued(t)
	copied, ordinary := record.Notice{}, len(queued) == 1
	if ordinary {
		copied, ordinary = queued[0].(record.Notice)
	}
	if !ordinary || copied.Kind != notice.Kind || copied.Reason != notice.Reason || copied.Resends != 1 || copied.ResendOf != original {
		t.Fatalf("after the exception of the publish under %s the outbox queues %+v; want one %s notice of %s, counted as one re-send of row %d",
			sent.key, queued, notice.Kind, closedReholdChild, original)
	}
	resent := rig.publishOnce(t, 2)
	if published, ok := resent.payload.(record.Notice); !ok || published.Kind != notice.Kind || resent.key != sent.key {
		t.Fatalf("the copy went out as %+v under %q; want the %s notice under %s, the key of row %d",
			resent.payload, resent.key, notice.Kind, sent.key, original)
	}
}
