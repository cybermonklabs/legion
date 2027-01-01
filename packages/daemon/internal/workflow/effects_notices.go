package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) status(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase, reason string) error {
	switch at {
	case phase.Done:
		if issue.DispatchStatus != record.DoneStatus {
			return e.queueVerifiedClose(ctx, tx, issue, record.CloseRequest(issue.DispatchStatus, reason, issue.Generation))
		}
	case phase.AwaitingChildren, phase.Planning, phase.Implementing, phase.Step:
		if issue.DispatchStatus == "todo" {
			if err := e.store.DropStatusWritesOfKinds(ctx, tx, issue.Key, record.OrdinaryStatusRow, record.CloseStatusRow); err != nil {
				return err
			}
			return e.queueOrdinaryStatus(ctx, tx, issue.Key, "in_progress", issue.DispatchStatus, reason)
		}
	}
	if reason != "" {
		return e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: reason})
	}
	return nil
}

func (e *Engine) queueVerifiedClose(ctx context.Context, tx pgx.Tx, issue record.Issue, request record.StatusWrite) error {
	if request.Reason == "" {
		newest, err := e.store.NewestCloseRequest(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if newest != nil {
			if err := e.store.DropStatusWritesOfKinds(ctx, tx, issue.Key, record.OrdinaryStatusRow); err != nil || !newest.Held {
				return err
			}
			if newest.Reason != "" {
				request.Reason = newest.Reason
				request.CloseRevision = 0
			}
			return e.enqueue(ctx, tx, issue.Key, request)
		}
	}
	if err := e.store.DropStatusWritesOfKinds(ctx, tx, issue.Key, record.OrdinaryStatusRow, record.CloseStatusRow); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, request)
}

func (e *Engine) queueOrdinaryStatus(ctx context.Context, tx pgx.Tx, issue, status, observed, reason string) error {
	if err := e.enqueue(ctx, tx, issue, record.OrdinaryStatusWrite(status, observed, "")); err != nil {
		return err
	}
	if reason != "" {
		return e.enqueue(ctx, tx, issue, record.MessagePost{Body: reason})
	}
	return nil
}

func repairStatus(status string) string {
	if record.ArchitectDisplayStatus(status) {
		return "in_progress"
	}
	return status
}

func moveReason(trigger TriggerKind, from, to phase.Phase, by claim.Role, reason string) string {
	if trigger != TriggerBackward {
		return ""
	}
	return backwardMoveReason(from, to, by, reason)
}

func backwardMoveReason(from, to phase.Phase, by claim.Role, reason string) string {
	asked := fmt.Sprintf("Legion moved this issue from %s back to %s at the %s's request", from, to, by)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return asked + ", which gave no reason."
	}
	if strings.HasSuffix(reason, ".") || strings.HasSuffix(reason, "!") || strings.HasSuffix(reason, "?") {
		return asked + ": " + reason
	}
	return asked + ": " + reason + "."
}

func (e *Engine) notice(ctx context.Context, tx pgx.Tx, issue string, notice record.Notice) error {
	if notice.Kind == "" {
		return nil
	}
	return e.enqueue(ctx, tx, issue, notice)
}

func (e *Engine) noticeWithController(ctx context.Context, tx pgx.Tx, issue string, notice record.Notice) error {
	if err := e.notice(ctx, tx, issue, notice); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue, record.ControllerNotice(notice))
}

func HeldNotice(ctx context.Context, s record.Store, tx pgx.Tx, issue record.Issue) (record.Notice, error) {
	stored, err := s.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.Notice{}, err
	}
	held, err := standingScopeOn(issue, stored)
	if err != nil {
		return record.Notice{}, err
	}
	return heldNoticeOf(ctx, s, tx, held)
}

func heldNoticeOf(ctx context.Context, store record.Store, tx pgx.Tx, s TaskScope) (record.Notice, error) {
	role, err := heldStepRole(ctx, store, tx, s)
	var reason record.HoldReason
	if hold := s.hold(); hold != nil {
		reason = hold.Reason
	}
	return record.Notice{Kind: "held", Role: role, Phase: s.standsAt(), Reason: string(reason)}, err
}
