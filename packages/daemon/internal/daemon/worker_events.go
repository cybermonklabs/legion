package daemon

import (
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

func (r *outbox) recordRoleNotice(ctx context.Context, row record.OutboxRow, topic, message, holder string, payload any, roles []claim.Role) error {
	token, roleTopic := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	if r.queueWorkerEvent == nil || !roleTopic || !claim.IsIssueKey(row.Issue) {
		return nil
	}
	var role claim.Role
	if len(roles) > 0 {
		role = roles[0]
	}
	if role == "" {
		_, name, _ := claim.Token(token).Cut()
		role = claim.Role(name)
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
	// Notice.Reason can contain the complete private task or handoff.
	reason := strings.NewReplacer("-", " ", "_", " ").Replace(kind)
	if kind == "owner-step" {
		reason = "owner decision required"
	}
	bounded, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	return store.Transact(bounded, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := record.AcceptRoleNotice(ctx, tx, row)
		if err != nil || !fresh {
			return err
		}
		return r.queueWorkerEvent(ctx, tx, workerevent.Event{
			Kind: workerevent.Notice, Issue: row.Issue, Role: string(role), Session: holder,
			Notice: kind, Reason: reason, TextSHA256: workerevent.TextDigest(message),
		})
	})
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

func (w *workflowRuntime) enqueueWorkerPrompt(ctx context.Context, prompt workerevent.Event, delivery supervise.Delivery, text string) error {
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := w.queueWorkerEvent(ctx, tx, prompt); err != nil {
			return err
		}
		back, err := record.TakeSendBack(ctx, tx, prompt.Issue, delivery.Generation, delivery.PlanTask, delivery.Role, delivery.PhaseAssignmentEntry)
		if err != nil || back.Kind == "" {
			return err
		}
		back.TextSHA256 = workerevent.TextDigest(text)
		if back.Issue != "" {
			return nil
		}
		return w.queueWorkerEvent(ctx, tx, back)
	})
}
