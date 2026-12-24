package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

const noticeIssueCarrier = "issue"

func (r *outbox) carryNoticeFallback(ctx context.Context, row record.OutboxRow, job noticeJob, f notice.Effect) (run noticeRun, held, err error) {
	cause := r.noticeOnIssue(ctx, row, job)
	permanent, _ := dispatch.PermanentRefusal(cause)
	if cause != nil && permanent == nil {
		run, err = r.noticeCarrierFailed(ctx, row, cause)
		if err != nil {
			return run, nil, err
		}
		return run, fmt.Errorf("%s: Dispatch did not take its issue message: %w", job.what, cause), nil
	}
	run, err = r.noticeCarrierDone(ctx, row, f, permanent)
	return run, nil, err
}

func (r *outbox) noticeCarrierFailed(ctx context.Context, row record.OutboxRow, cause error) (noticeRun, error) {
	return r.stepNotice(ctx, func(ctx context.Context, tx pgx.Tx, _ *noticeRun, at core.Time) ([]notice.Event, error) {
		if err := r.carryNoticeOutage(ctx, tx, row.Issue, row.ID, noticeIssueCarrier, storetext.FarSideError(cause.Error()), true); err != nil {
			return nil, err
		}
		return []notice.Event{notice.TickEvent(at)}, nil
	})
}

func (r *outbox) noticeCarrierDone(ctx context.Context, row record.OutboxRow, f notice.Effect, permanent *dispatch.Error) (noticeRun, error) {
	var progress noticeProgress
	if permanent != nil || !claim.IsIssueKey(row.Issue) {
		progress.end = noticeIssueUnavailable
	}
	return r.settleOwedWith(ctx, f.ID, f, nil, progress, func(ctx context.Context, tx pgx.Tx) error {
		switch {
		case permanent != nil:
			pg.OnCommit(ctx, func() {
				r.log.Warn("outbox notice issue post refused for good; no further post", "row", row.ID, "issue", row.Issue,
					"status", permanent.Status, "code", permanent.Code, "error", permanent)
			})
		case progress.end == "":
			pg.OnCommit(ctx, func() {
				r.log.Info("outbox notice written on its issue for the architect", "row", row.ID, "issue", row.Issue)
			})
		}
		return r.carryNoticeOutage(ctx, tx, row.Issue, row.ID, noticeIssueCarrier, "", false)
	})
}

func (r *outbox) carryNoticeOutage(ctx context.Context, tx pgx.Tx, issue string, origin int64, carrier, reason string, failed bool) error {
	return corerun.CarryNoticeOutage(ctx, tx, r.dispatchProject, issue, origin, carrier, reason, failed,
		func(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
			row, err := record.NewOutboxRow(issue, payload, r.now().UTC())
			if err != nil {
				return err
			}
			return r.records.Enqueue(ctx, tx, row)
		})
}

func (r *outbox) escalate(ctx context.Context, row record.OutboxRow, n record.Notice, key string, keep time.Duration) (notice.Outcome, error) {
	role := claim.ControllerToken(r.project)
	if err := r.controllerHolds(ctx, row, role); err != nil {
		r.log.Info("outbox controller report has no live registered holder", "row", row.ID, "issue", row.Issue, "error", err)
		return notice.Outcome{Kind: notice.Failed}, err
	}
	class, ok := record.ControllerNoticeClass(n.Kind)
	if !ok {
		class = record.ClassEscalation
	}
	marked := markedNotice{Notice: n, Origin: noticeOrigin, Class: class, Key: key}
	encoded, err := json.Marshal(marked)
	if err != nil {
		r.log.Error("outbox notice to the controller not published: it does not encode", "row", row.ID, "issue", row.Issue, "error", err)
		return notice.Outcome{Kind: notice.Failed}, err
	}
	if err := store.RetainControllerNotice(ctx, r.pool, r.dispatchProject, row.ID, row.Issue, encoded, r.now()); err != nil {
		r.log.Warn("outbox notice to the controller not published: its record for the controller's read failed", "row", row.ID, "issue", row.Issue, "error", err)
		return notice.Outcome{Kind: notice.Failed}, err
	}
	delivery, err := r.publishKeptNotice(ctx, row, notify.RoleTopicPrefix+string(role), noticeSummary(n.Kind, row.Issue), marked, key, keep, claim.RoleController)
	outcome := noticeOutcome(delivery, err)
	switch outcome.Kind {
	case notice.Stored, notice.Held:
		r.log.Info("outbox notice published to the controller", "row", row.ID, "kind", n.Kind, "issue", row.Issue, "kept", outcome.Kind == notice.Held)
	default:
		r.log.Info("outbox notice to the controller not taken", "row", row.ID, "kind", n.Kind, "issue", row.Issue, "outcome", outcome.Kind, "why", outcome.Why, "error", err)
	}
	return outcome, err
}

func (r *outbox) startTarget(ctx context.Context, t notice.Target, job noticeJob) error {
	if t.Controller() {
		return errors.New("the notice core cannot start a controller")
	}
	token := claim.Token(t.Role())
	if job.wakeKind == pods.WakeRoleMessage {
		if err := r.bootStartHold(ctx, string(token), job.what); err != nil {
			return err
		}
		return r.roleMessageWake(ctx, token, job.what)
	}
	return r.wakeForDelivery(ctx, token, job.what, job.wakeMark)
}

func (r *outbox) noticeOnIssue(ctx context.Context, row record.OutboxRow, job noticeJob) error {
	if !claim.IsIssueKey(row.Issue) {
		r.log.Warn("outbox notice has no issue page", "row", row.ID, "project", row.Issue, "what", job.what)
		return nil
	}
	row.ID = cmp.Or(job.origin, row.ID)
	return r.message(ctx, row, record.MessagePost{Body: noticeOnIssueText(row.Issue, job.target, job.escalation)})
}

const noticeBlockUnits = 32_000

func noticeTextUnits(text string) (units int) {
	for _, r := range text {
		units++
		if r > 0xffff {
			units++
		}
	}
	return units
}

func noticeOnIssueText(issue string, to notice.Target, n record.Notice) string {
	recipient := cmp.Or(string(n.Role), "agent")
	if to.Controller() {
		recipient = "controller"
	} else if _, agent, ok := claim.Token(to.Role()).Cut(); ok {
		recipient = string(agent)
	}
	words := alertText(n)
	prefix := string(n.Kind) + ": "
	if len(prefix)+len(words) > noticeBlockUnits {
		units := noticeTextUnits(words)
		room := noticeBlockUnits - noticeTextUnits(prefix)
		if units > room {
			suffix := fmt.Sprintf("… (cut: the notice is %d UTF-16 units, over what one block of a Dispatch message holds)", units)
			room -= noticeTextUnits(suffix)
			for offset, r := range words {
				room--
				if r > 0xffff {
					room--
				}
				if room < 0 {
					words = words[:offset] + suffix
					break
				}
			}
		}
	}
	return fmt.Sprintf("Architect of %s: read the notice below. The notice stays on this issue; Legion does not send it again.\n\nLegion could not give it to the %s of %s.\n\n%s: %s",
		issue, recipient, issue, n.Kind, words)
}

func noticeAlertKey(id int64, createdAt time.Time) string {
	key := record.NoticeID(id)
	if createdAt.IsZero() {
		return key
	}
	return key + "/" + strconv.FormatInt(createdAt.UnixMicro(), 10)
}
