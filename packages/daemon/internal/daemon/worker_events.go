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

type roleNotice struct {
	event     workerevent.Event
	ownerStep *record.NoticeStep
	ownerRole claim.Role
	task      string
	published notify.Published
	role      string
	lease     string
	sent      record.FirstPublish
}

func noticeContent(payload any) (content string, header noticeHeader, err error) {
	sent, err := json.Marshal(payload)
	if err != nil {
		return "", noticeHeader{}, err
	}
	if json.Unmarshal(sent, &content) == nil {
		return content, noticeHeader{}, nil
	}
	_ = json.Unmarshal(sent, &header)
	return string(sent), header, nil
}

type noticeHeader struct {
	Kind      string             `json:"kind"`
	Role      claim.Role         `json:"role"`
	Reason    string             `json:"reason"`
	OwnerStep *record.NoticeStep `json:"ownerStep"`
}

// recordRoleNotice records whom a send reached: the session on the worker lane, and the epoch of the role.
// recorded says that the record is committed and names that session, so a superseded one is not recorded.
func (r *outbox) recordRoleNotice(ctx context.Context, row record.OutboxRow, topic string, first record.FirstPublish, published notify.Published, payload any, roles []claim.Role) (recorded bool) {
	token, roleTopic := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	if !roleTopic {
		return false
	}
	notice := roleNotice{published: published, role: token, lease: row.LeaseToken, sent: first}
	if r.queueWorkerEvent != nil && claim.IsIssueKey(row.Issue) {
		r.describeRoleNotice(row, topic, payload, roles, &notice)
	}
	if notice.event.Kind == "" && published.Epoch == 0 {
		return false
	}
	recorded, err := r.writeRoleNoticeAlone(ctx, row, notice)
	if err != nil {
		r.oweNotice(row.ID, notice)
		r.logger().Warn(roleNoticeOwedLine, "row", row.ID, "issue", row.Issue, "role", token, "error", err)
	}
	return recorded
}

const roleNoticeOwedLine = "outbox role notice not recorded on the worker lane yet: the row's finish, retry or end records it"

func (r *outbox) describeRoleNotice(row record.OutboxRow, topic string, payload any, roles []claim.Role, notice *roleNotice) {
	var role claim.Role
	if len(roles) > 0 {
		role = roles[0]
	}
	if role == "" {
		_, name, _ := claim.Token(notice.role).Cut()
		role = claim.Role(name)
	}
	if role == "" {
		r.log.Error("outbox role notice not recorded on the worker lane: its topic names no role", "row", row.ID, "issue", row.Issue, "topic", topic)
		return
	}
	content, header, err := noticeContent(payload)
	if err != nil {
		r.log.Error("outbox role notice not recorded on the worker lane: its payload does not encode", "row", row.ID, "issue", row.Issue, "error", err)
		return
	}
	kind := cmp.Or(header.Kind, string(row.Kind))
	reason := strings.NewReplacer("-", " ", "_", " ").Replace(kind)
	if kind == string(record.OwnerStepNotice) {
		reason = "owner decision required"
	}
	notice.event = workerevent.Event{Kind: workerevent.Notice, Issue: row.Issue, Role: string(role), Session: notice.published.Holder,
		Notice: kind, Reason: reason, TextSHA256: workerevent.TextDigest(content)}
	if header.OwnerStep != nil {
		notice.ownerStep, notice.ownerRole, notice.task = header.OwnerStep, header.Role, header.Reason
	}
}

func (r *outbox) writeRoleNotice(ctx context.Context, tx pgx.Tx, row record.OutboxRow, notice roleNotice) (recorded bool, err error) {
	fresh, err := record.AcceptRoleNotice(ctx, tx, row)
	if err != nil || !fresh {
		return err == nil, err
	}
	superseded, err := earlierHolder(ctx, tx, notice.role, notice.published)
	if err != nil {
		return false, err
	}
	if superseded != nil {
		r.logSuperseded(ctx, row, superseded)
		return false, nil
	}
	if notice.event.Kind == "" {
		return true, nil
	}
	if err := r.queueWorkerEvent(ctx, tx, notice.event); err != nil {
		return false, err
	}
	if notice.ownerStep == nil || notice.published.Kept {
		return true, nil
	}
	back, err := record.TakeOwnerSendBack(ctx, tx, row.Issue, notice.ownerRole, *notice.ownerStep)
	if err != nil || back.Kind == "" {
		return err == nil, err
	}
	back.TextSHA256 = workerevent.TextDigest(notice.task)
	err = r.queueWorkerEvent(ctx, tx, back)
	return err == nil, err
}

func (r *outbox) writeRoleNoticeAlone(ctx context.Context, row record.OutboxRow, notice roleNotice) (recorded bool, err error) {
	bounded, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	err = store.Transact(bounded, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if recorded, err = r.writeRoleNotice(ctx, tx, row, notice); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() { r.forgetNotice(row.ID, notice) })
		return nil
	})
	return recorded && err == nil, err
}

func (r *outbox) oweNotice(id int64, notice roleNotice) {
	r.owedMu.Lock()
	defer r.owedMu.Unlock()
	if r.owed == nil {
		r.owed = map[int64]roleNotice{}
	}
	r.owed[id] = notice
}

func (r *outbox) owedNotice(row record.OutboxRow) (roleNotice, bool) {
	r.owedMu.Lock()
	defer r.owedMu.Unlock()
	notice, ok := r.owed[row.ID]
	if !ok || (notice.lease != row.LeaseToken && (row.FirstPublish == nil || *row.FirstPublish != notice.sent)) {
		return roleNotice{}, false
	}
	return notice, true
}

func (r *outbox) forgetNotice(id int64, notice roleNotice) {
	r.owedMu.Lock()
	defer r.owedMu.Unlock()
	if owed, ok := r.owed[id]; ok && owed.lease == notice.lease && owed.sent == notice.sent {
		delete(r.owed, id)
	}
}

func (r *outbox) recordOwedNotice(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	notice, ok := r.owedNotice(row)
	if !ok {
		return nil
	}
	if _, err := r.writeRoleNotice(ctx, tx, row, notice); err != nil {
		return fmt.Errorf("record the role notice taken for outbox row %d: %w", row.ID, err)
	}
	pg.OnCommit(ctx, func() { r.forgetNotice(row.ID, notice) })
	return nil
}

func (r *outbox) sentBefore(ctx context.Context, row record.OutboxRow) (notice roleNotice, recorded, sent bool) {
	notice, ok := r.owedNotice(row)
	if !ok || notice.lease == row.LeaseToken {
		return roleNotice{}, false, false
	}
	recorded, err := r.writeRoleNoticeAlone(ctx, row, notice)
	if err != nil {
		r.log.Warn(roleNoticeOwedLine, "row", row.ID, "issue", row.Issue, "error", err)
	}
	return notice, recorded, true
}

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
	if event.ID != "" {
		tag, err := tx.Exec(ctx, `insert into worker_event_ids (id) values ($1) on conflict (id) do nothing`, event.ID)
		if err != nil {
			return fmt.Errorf("record the id of worker event %s: %w", event.ID, err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
	}
	return w.records.Enqueue(ctx, tx, row)
}

func (w *workflowRuntime) enqueueWorkerEvent(ctx context.Context, event workerevent.Event) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerEvent(ctx, tx, event)
	})
}

func (w *workflowRuntime) writeWithWorkerEvents(ctx context.Context, events []workerevent.Event, write func(context.Context) error) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := write(ctx); err != nil {
			return err
		}
		for _, event := range events {
			if err := w.queueWorkerEvent(ctx, tx, event); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *workflowRuntime) enqueueWorkerPrompt(ctx context.Context, prompt workerevent.Event, delivery supervise.Delivery, text string) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.queueWorkerPrompt(ctx, tx, prompt, delivery, text)
	})
}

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
