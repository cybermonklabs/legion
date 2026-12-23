package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type workerEventQueue func(context.Context, pgx.Tx, workerevent.Event) error

// roleNotice is what the listener's acceptance of a message on a role topic of an issue records
// on the worker lane (writeRoleNotice): the notice event and, for an owner-step, the run it tells
// (record.Notice.OwnerStep), the step's role and the task it sent, which take the move back into
// the owner's acceptance bound to that run (record.TakeOwnerSendBack). holder and kept are what
// the listener answered, and lease and sent name the attempt it answered: the lease of that run
// and the first publish it sent (record.FirstPublish), by which a notice whose record did not
// commit is owed (owedNotice).
type roleNotice struct {
	event     workerevent.Event
	ownerStep *record.NoticeStep
	ownerRole claim.Role
	task      string
	holder    string
	kept      bool
	lease     string
	sent      record.FirstPublish
}

// noticeContent is what a role notice gives its recipient, read from payload as the listener is
// sent it (sent: notify.HTTPPublisher encodes the payload as JSON): a payload that is a string is
// the message's text; any other is a structured notice whose fields carry the instructions (an
// architect's or a controller's notice, its reason and the rest), and its content is that JSON
// document whole. header is the structured notice's kind, role, reason and run, zero for a text.
func noticeContent(payload any) (sent []byte, content string, header noticeHeader, err error) {
	sent, err = json.Marshal(payload)
	if err != nil {
		return nil, "", noticeHeader{}, err
	}
	if json.Unmarshal(sent, &content) == nil {
		return sent, content, noticeHeader{}, nil
	}
	_ = json.Unmarshal(sent, &header)
	return sent, string(sent), header, nil
}

// noticeHeader is the part of a structured notice the worker lane reads (noticeContent).
type noticeHeader struct {
	Kind      string             `json:"kind"`
	Role      claim.Role         `json:"role"`
	Reason    string             `json:"reason"`
	OwnerStep *record.NoticeStep `json:"ownerStep"`
}

// recordRoleNotice records, once per outbox row, a notice event for a message the listener took
// on a role topic of an issue: called only after the listener answered the publish stored or
// kept, so a message it refused records nothing. The row's first publish keeps the mark
// (record.AcceptRoleNotice), so a retried publish of the row, which sends the same bytes, records
// no second notice. The role is the first of roles, else the agent the topic's claim token names;
// the text hashed is what the notice gives its recipient (noticeContent), its instructions or its
// text, never the summary alone, and the reason names the notice's kind, never its text (a
// notice's own reason can quote a private task or handoff). An owner-step's acceptance also takes
// the move back into the owner's acceptance bound to its run, hashed over the task it sent.
//
// The lane's record never changes the publish's outcome. A write that fails leaves the notice
// owed (oweNotice): the row is not finished, retried or ended without it (recordOwedNotice, in
// each of those writes), so a row whose finish would commit with the notice unwritten does not
// commit. Within this outbox, a later run of the row that sends the same first publish records the
// owed notice and sends nothing (publishTo), since a kept message sent again could reach its
// holder twice. The owed notice lives in the process: after a restart the row's next run sends its
// first publish again, the bytes and key the listener took, as the outbox does for any row whose
// finish failed, and records the notice from that answer, once.
func (r *outbox) recordRoleNotice(ctx context.Context, row record.OutboxRow, topic, message, holder string, kept bool, payload any, dedupeKey string, roles []claim.Role) {
	token, roleTopic := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	if r.queueWorkerEvent == nil || !roleTopic || !claim.IsIssueKey(row.Issue) {
		return
	}
	var role claim.Role
	if len(roles) > 0 {
		role = roles[0]
	}
	if role == "" {
		_, name, _ := claim.Token(token).Cut()
		role = claim.Role(name)
	}
	if role == "" {
		r.log.Error("outbox role notice not recorded on the worker lane: its topic names no role", "row", row.ID, "issue", row.Issue, "topic", topic)
		return
	}
	sent, content, header, err := noticeContent(payload)
	if err != nil {
		r.log.Error("outbox role notice not recorded on the worker lane: its payload does not encode", "row", row.ID, "issue", row.Issue, "error", err)
		return
	}
	kind := cmp.Or(header.Kind, string(row.Kind))
	reason := strings.NewReplacer("-", " ", "_", " ").Replace(kind)
	if kind == string(record.OwnerStepNotice) {
		reason = "owner decision required"
	}
	notice := roleNotice{
		event: workerevent.Event{Kind: workerevent.Notice, Issue: row.Issue, Role: string(role), Session: holder,
			Notice: kind, Reason: reason, TextSHA256: workerevent.TextDigest(content)},
		holder: holder, kept: kept, lease: row.LeaseToken,
		sent: record.FirstPublish{Message: message, Payload: string(sent), DedupeKey: dedupeKey},
	}
	if header.OwnerStep != nil {
		notice.ownerStep, notice.ownerRole, notice.task = header.OwnerStep, header.Role, header.Reason
	}
	if err := r.writeRoleNoticeAlone(ctx, row, notice); err != nil {
		r.oweNotice(row.ID, notice)
		r.log.Warn("outbox role notice not recorded on the worker lane yet: the row's finish, retry or end records it", "row", row.ID,
			"issue", row.Issue, "role", role, "error", err)
	}
}

// writeRoleNotice writes notice in tx, once per row: the listener's acceptance marked on the
// row's first publish (record.AcceptRoleNotice) under the lease row holds, the notice event, and
// for an owner-step the move back bound to its run (record.TakeOwnerSendBack) as a send_back
// hashed over the task the owner-step sent. A row whose acceptance is marked already writes
// nothing.
func (r *outbox) writeRoleNotice(ctx context.Context, tx pgx.Tx, row record.OutboxRow, notice roleNotice) error {
	fresh, err := record.AcceptRoleNotice(ctx, tx, row)
	if err != nil || !fresh {
		return err
	}
	if err := r.queueWorkerEvent(ctx, tx, notice.event); err != nil {
		return err
	}
	if notice.ownerStep == nil {
		return nil
	}
	back, err := record.TakeOwnerSendBack(ctx, tx, row.Issue, notice.ownerRole, *notice.ownerStep)
	if err != nil || back.Kind == "" {
		return err
	}
	back.TextSHA256 = workerevent.TextDigest(notice.task)
	return r.queueWorkerEvent(ctx, tx, back)
}

// writeRoleNoticeAlone is writeRoleNotice in a transaction of its own, bounded as the keep of a
// first publish is (firstPublishAcquire, firstPublishWrite), and forgets the notice once it
// commits where it was owed.
func (r *outbox) writeRoleNoticeAlone(ctx context.Context, row record.OutboxRow, notice roleNotice) error {
	bounded, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	return store.Transact(bounded, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.writeRoleNotice(ctx, tx, row, notice); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() { r.forgetNotice(row.ID, notice) })
		return nil
	})
}

// oweNotice keeps notice, which the listener took for row and whose write did not commit, until a
// write of row commits it (recordOwedNotice, publishTo).
func (r *outbox) oweNotice(id int64, notice roleNotice) {
	r.owedMu.Lock()
	defer r.owedMu.Unlock()
	if r.owed == nil {
		r.owed = map[int64]roleNotice{}
	}
	r.owed[id] = notice
}

// owedNotice is the notice row owes (oweNotice): one the listener took in this run of row, under
// its lease, or in an earlier run that sent the first publish row keeps, whose bytes a later run
// sends again.
func (r *outbox) owedNotice(row record.OutboxRow) (roleNotice, bool) {
	r.owedMu.Lock()
	defer r.owedMu.Unlock()
	notice, ok := r.owed[row.ID]
	if !ok || (notice.lease != row.LeaseToken && (row.FirstPublish == nil || *row.FirstPublish != notice.sent)) {
		return roleNotice{}, false
	}
	return notice, true
}

// forgetNotice drops the notice owed for row id once a write committed it, unless a later
// acceptance owes another since.
func (r *outbox) forgetNotice(id int64, notice roleNotice) {
	r.owedMu.Lock()
	defer r.owedMu.Unlock()
	if owed, ok := r.owed[id]; ok && owed.lease == notice.lease && owed.sent == notice.sent {
		delete(r.owed, id)
	}
}

// recordOwedNotice writes, in tx, the notice row owes (owedNotice), and forgets it once tx
// commits. Each write that finishes, retries or ends a row that may have published calls it before
// its own write of the row and after the locks that write takes before the row (lockOwedNotice,
// or endNotice's EndNotice), so the row, the durable source of the message, outlives no notice the
// listener took for it: where the notice's write fails, the row's write fails with it and the row
// runs again when its lease lapses.
func (r *outbox) recordOwedNotice(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	notice, ok := r.owedNotice(row)
	if !ok {
		return nil
	}
	if err := r.writeRoleNotice(ctx, tx, row, notice); err != nil {
		return fmt.Errorf("record the role notice the listener took for outbox row %d: %w", row.ID, err)
	}
	pg.OnCommit(ctx, func() { r.forgetNotice(row.ID, notice) })
	return nil
}

// lockOwedNotice takes, where row owes a notice (owedNotice), the locks its caller's own write of
// the row takes before the row, the decisions it claims where that write takes them
// (record.LockNoticeBeforeRow), since the notice's write updates the row (record.AcceptRoleNotice).
// A write that held the row while it waited for the row's logical key would close a cycle with a
// drop that holds the key and then deletes the leased row (record.Store.DropCatchUps,
// DropOutboxRows), which PostgreSQL ends by failing one of the two.
func (r *outbox) lockOwedNotice(ctx context.Context, tx pgx.Tx, row record.OutboxRow, decisions bool) error {
	if _, owed := r.owedNotice(row); !owed {
		return nil
	}
	return record.LockNoticeBeforeRow(ctx, tx, row.ID, decisions)
}

// sentBefore answers the listener's answer to an earlier run of row, in this outbox, that sent the
// first publish row keeps and whose notice is owed (owedNotice), after it tries the notice's write
// again: that run's publish was taken, so the row sends nothing again. A fresh outbox owes nothing,
// so its run sends the first publish again.
func (r *outbox) sentBefore(ctx context.Context, row record.OutboxRow) (roleNotice, bool) {
	notice, ok := r.owedNotice(row)
	if !ok || notice.lease == row.LeaseToken {
		return roleNotice{}, false
	}
	if err := r.writeRoleNoticeAlone(ctx, row, notice); err != nil {
		r.log.Warn("outbox role notice not recorded on the worker lane yet: the row's finish, retry or end records it", "row", row.ID,
			"issue", row.Issue, "error", err)
	}
	return notice, true
}

// queueWorkerEvent queues event on the daemon project's worker lane, whose rows publish in their
// order (record's outboxInOrder). The message names the project of the event's issue: the
// daemon's own, or, for a claim the daemon runs of another project's issue (an operator's spawn),
// that issue's project, so a reader that keys on the message's project (the event store's
// public view among them) counts the work under the issue's project, never the daemon's. An event
// of no issue, the daemon's tick, names the daemon's own project.
func (w *workflowRuntime) queueWorkerEvent(ctx context.Context, tx pgx.Tx, event workerevent.Event) error {
	at := time.Now().UTC()
	project := w.dispatchProject
	if event.Issue != "" && !claim.KeyOfProject(project, event.Issue) {
		project = claim.ProjectOfKey(event.Issue)
	}
	payload := record.WorkerEvent{Project: project, Run: w.stateRun, At: at, Events: []workerevent.Event{event}}
	row, err := record.NewOutboxRow(w.dispatchProject, payload, at)
	if err != nil {
		return err
	}
	return w.records.Enqueue(ctx, tx, row)
}

func (w *workflowRuntime) enqueueWorkerEvent(ctx context.Context, event workerevent.Event) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerEvent(ctx, tx, event)
	})
}

// enqueueWorkerPrompt is queueWorkerPrompt in a transaction of its own.
func (w *workflowRuntime) enqueueWorkerPrompt(ctx context.Context, prompt workerevent.Event, delivery supervise.Delivery, text string) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerPrompt(ctx, tx, prompt, delivery, text)
	})
}

// queueWorkerPrompt queues a phase assignment's prompt event and, in tx, the send_back its move
// back left for that delivery (record.TakeSendBack), hashed over text, the prompt the worker
// receives. The move was bound to the role of the step the start raised; a delivery names that
// role only where it is not the claim's own (supervise.Delivery.Role), and the prompt names the
// claim's. The move is taken once, so a later send of the delivery records only its own prompt.
func (w *workflowRuntime) queueWorkerPrompt(ctx context.Context, tx pgx.Tx, prompt workerevent.Event, delivery supervise.Delivery, text string) error {
	if err := w.queueWorkerEvent(ctx, tx, prompt); err != nil {
		return err
	}
	role := cmp.Or(delivery.Role, claim.Role(prompt.Role))
	back, err := record.TakeSendBack(ctx, tx, prompt.Issue, delivery.Generation, delivery.PlanTask, role, delivery.PhaseAssignmentEntry)
	if err != nil || back.Kind == "" {
		return err
	}
	back.TextSHA256 = workerevent.TextDigest(text)
	return w.queueWorkerEvent(ctx, tx, back)
}
