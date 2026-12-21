package daemon

import (
	"cmp"
	"context"
	"encoding/json"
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

// recordRoleNotice queues, once per outbox row, a notice event for a message the listener took
// on a role topic of an issue: called only after the listener answered the publish stored or
// kept, so a message it refused records nothing. The row's first publish keeps the mark
// (record.AcceptRoleNotice), so a retried publish of the row, which sends the same bytes, records
// no second notice. The role is the first of roles, else the agent the topic's claim token names;
// the text hashed is the message as sent, and the reason names the notice's kind, never its text
// (a notice's own reason can quote a private task or handoff).
//
// The lane's record never changes the publish's outcome: a write that fails, or a topic whose
// role cannot be read, is logged and the row goes on as the publish left it, so the record of a
// message never costs its delivery a retry, which for a kept publish could reach the holder twice.
func (r *outbox) recordRoleNotice(ctx context.Context, row record.OutboxRow, topic, message, holder string, payload any, roles []claim.Role) {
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
	kind := string(row.Kind)
	switch p := payload.(type) {
	case record.Notice:
		kind = string(p.Kind)
	case markedNotice:
		kind = string(p.Kind)
	case json.RawMessage:
		var header struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(p, &header) == nil && header.Kind != "" {
			kind = header.Kind
		}
	}
	reason := strings.NewReplacer("-", " ", "_", " ").Replace(kind)
	if kind == "owner-step" {
		reason = "owner decision required"
	}
	bounded, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	err := store.Transact(bounded, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := record.AcceptRoleNotice(ctx, tx, row)
		if err != nil || !fresh {
			return err
		}
		return r.queueWorkerEvent(ctx, tx, workerevent.Event{
			Kind: workerevent.Notice, Issue: row.Issue, Role: string(role), Session: holder,
			Notice: kind, Reason: reason, TextSHA256: workerevent.TextDigest(message),
		})
	})
	if err != nil {
		r.log.Error("outbox role notice not recorded on the worker lane", "row", row.ID, "issue", row.Issue, "role", role, "error", err)
	}
}

// queueWorkerEvent queues event on the daemon project's worker lane, whose rows publish in their
// order (record's outboxInOrder). The message names the project of the event's issue: the
// daemon's own, or, for a claim the daemon runs of another project's issue (an operator's spawn),
// that issue's project, so a reader that keys on the message's project (the event store's
// public view among them) counts the work under the issue's project, never the daemon's.
func (w *workflowRuntime) queueWorkerEvent(ctx context.Context, tx pgx.Tx, event workerevent.Event) error {
	at := time.Now().UTC()
	project := w.dispatchProject
	if !claim.KeyOfProject(project, event.Issue) {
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
