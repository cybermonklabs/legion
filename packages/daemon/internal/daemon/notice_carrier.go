package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// carryNoticeFallback returns a hold when the carrier did not take its effect and
// an error when that outcome could not be recorded.
func (r *outbox) carryNoticeFallback(ctx context.Context, row record.OutboxRow, job noticeJob, f notice.Effect) (run noticeRun, held, err error) {
	var carrier notice.Carrier
	var cause error
	var refusal string
	var permanent *dispatch.Error
	switch f.Kind {
	case notice.Issue:
		carrier = notice.IssueCarrier
		cause = r.noticeOnIssue(ctx, row, job)
		permanent, _ = dispatch.PermanentRefusal(cause)
		refusal = "Dispatch did not take its issue message"
	case notice.Alert:
		carrier = notice.AlertCarrier
		cause = r.noticeAlert(ctx, row, job)
		refusal = "the alert route did not take its alert"
	default:
		return run, nil, fmt.Errorf("notice effect %s has no fallback carrier", f.Kind)
	}
	if cause != nil && permanent == nil {
		run, err = r.noticeCarrierFailed(ctx, row, f.ID, carrier, cause)
		if err != nil {
			return run, nil, err
		}
		return run, fmt.Errorf("%s: %s: %v", job.what, refusal, cause), nil
	}
	run, err = r.noticeCarrierDone(ctx, row, f, carrier, permanent)
	return run, nil, err
}

func (r *outbox) noticeCarrierFailed(ctx context.Context, row record.OutboxRow, id string, carrier notice.Carrier, cause error) (noticeRun, error) {
	var run noticeRun
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = lockNoticeRun(ctx, tx, r.dispatchProject)
		if err != nil {
			return err
		}
		at := core.Time(r.now().UnixMilli())
		result := notice.CarrierStep(r.noticeLimits(), run.State, notice.CarrierFailedEvent(id, carrier, at))
		if contributed := result.Outage; contributed.Carrier != "" {
			origin, _ := record.NoticeOutboxRow(contributed.ID)
			if err := r.carryNoticeOutage(ctx, tx, row.Issue, origin, string(contributed.Carrier), storetext.FarSideError(cause.Error()), true); err != nil {
				return err
			}
		}
		recordNoticeTransition(&run, result, "", "")
		return r.saveNoticeRun(ctx, tx, &run, slices.Clone(result.Effects))
	})
	return run, err
}

func (r *outbox) noticeCarrierDone(ctx context.Context, row record.OutboxRow, f notice.Effect, carrier notice.Carrier, permanent *dispatch.Error) (noticeRun, error) {
	var progress noticeProgress
	if carrier == notice.IssueCarrier && (permanent != nil || !claim.IsIssueKey(row.Issue)) {
		progress.end = noticeToAlert
	}
	return r.settleOwedWith(ctx, f.ID, f, nil, progress, func(ctx context.Context, tx pgx.Tx) error {
		switch {
		case permanent != nil:
			pg.OnCommit(ctx, func() {
				r.log.Warn("outbox notice issue post refused for good; no further post", "row", row.ID, "issue", row.Issue,
					"status", permanent.Status, "code", permanent.Code, "error", permanent)
			})
		case carrier == notice.IssueCarrier && progress.end == "":
			pg.OnCommit(ctx, func() {
				r.log.Info("outbox notice written on its issue: its recipient cannot take it, and no agent carries it", "row", row.ID, "issue", row.Issue)
			})
		}
		return r.carryNoticeOutage(ctx, tx, row.Issue, row.ID, string(carrier), "", false)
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

// escalate publishes notice n of row to the project's controller, on its role topic, under row's
// key, with the daemon's mark (markedNotice), once the session that holds the project's controller
// registration holds that role live: a publish to any other session reaches no controller, so it is
// answered as failed and goes again at the row's next attempt. It asks Envoy to keep the notice for
// keep, the part of Envoy's keep left at the controller (the core's KeepFor). The notice is
// recorded for the controller's read before the publish (store.RetainControllerNotice).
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
	delivery, err := r.publishKeptNotice(ctx, notify.RoleTopicPrefix+string(role), noticeSummary(n.Kind, row.Issue), marked, key, keep)
	outcome := noticeOutcome(delivery, err)
	switch outcome.Kind {
	case notice.Stored, notice.Held:
		r.log.Info("outbox notice published to the controller", "row", row.ID, "kind", n.Kind, "issue", row.Issue, "kept", outcome.Kind == notice.Held)
	default:
		r.log.Info("outbox notice to the controller not taken", "row", row.ID, "kind", n.Kind, "issue", row.Issue, "outcome", outcome.Kind, "why", outcome.Why, "error", err)
	}
	return outcome, err
}

// startTarget carries out the core's start of t, which the core asks for before the publish once
// roleHolder read the role's claim as one Legion can start. A claim whose session ended (queued,
// its session kept) is started by one start row of its role (startSessionEnded); a start already
// queued for the role, or a launch under way, takes the start instead, so many notices make one
// start. A role message besides tells the role of the message as Envoy's report of a message held
// for it does (roleMessageWake), which moves a launch waiting in the pacing ahead of the launches
// that carry no message. A start of any other message first waits for a launch the wake pacing
// parked over no process (parkedLaunch), as the delivery waited for it. A start that cannot be
// taken now fails the attempt, and the start is carried out at the row's next one.
func (r *outbox) startTarget(ctx context.Context, t notice.Target, job noticeJob) error {
	if t.Controller() {
		return errors.New("the notice core cannot start a controller")
	}
	token := claim.Token(t.Role())
	if job.wakeKind != pods.WakeRoleMessage {
		if launch := r.claimLaunchOf(token); launch.parked {
			return r.parkedWait(launch.turn, fmt.Sprintf("%s waits for %s's reserved launch", job.what, token))
		}
	}
	if err := r.startSessionEnded(ctx, token, job.what); err != nil {
		return err
	}
	if job.wakeKind == pods.WakeRoleMessage {
		return r.roleMessageWake(ctx, token, job.what)
	}
	return nil
}

// startQueuedBound is how long the core's start of a role waits for a start of it already queued
// before it reads the role again (startSessionEnded).
const startQueuedBound = 30 * time.Second

// startSessionEnded queues one start of token's claim where its session ended (queued, its session
// kept) and its issue can run it: the issue and its tree's root are in the workflow, backlog not
// among it, and the tree does not linger. The start resumes the session the claim kept
// (workflow.SessionEndedStartRow). While a start that brings the role work is already queued
// (record.RoleRun.StartQueued) it queues none and answers a routine wait, so the core's start stays
// owed and is read again: a queued start that is dropped before it runs is replaced at the row's
// next attempt. A claim whose kept session another claim's process holds (the publish gate's
// holdsTopicSession refuses it) is not started in that session: the start answers a routine wait
// and is read again, so it goes once the session is free. A claim that is not queued (launching,
// running, failed) or keeps no session starts nothing here.
func (r *outbox) startSessionEnded(ctx context.Context, token claim.Token, what string) error {
	if r.pool == nil || r.records == nil {
		return nil
	}
	held, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return err
	}
	if held.State != supervise.StateQueued || held.Session == "" {
		return nil
	}
	if _, err := r.holdsTopicSession(ctx, token); err != nil {
		var refusal claim.Refusal
		if !errors.As(err, &refusal) {
			return fmt.Errorf("%s: ask whether %s holds its session before starting it: %w", what, token, err)
		}
		return routineWaiting{err: wait.Until(r.now().UTC().Add(startQueuedBound),
			fmt.Sprintf("%s waits to start %s, whose kept session another claim holds: %v", what, token, err))}
	}
	var waitsFor string
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, held.Issue)
		if err != nil || issue == nil {
			return err
		}
		root := issue
		if issue.Tree != "" && issue.Tree != issue.Key {
			if root, err = r.records.Issue(ctx, tx, issue.Tree); err != nil {
				return err
			}
		}
		if root == nil || !record.InWorkflow(*issue) || !record.InWorkflow(*root) || root.Lingers() {
			return nil
		}
		run, err := r.records.RoleRun(ctx, tx, token, *issue, held.Role)
		if err != nil {
			return err
		}
		if run.StartQueued() {
			waitsFor = fmt.Sprintf("%s waits for the start queued for %s's %s to run", what, issue.Key, held.Role)
			return nil
		}
		named, err := record.SuperviseClaimNamed(r.project, issue.Key, held.Role, token)
		if err != nil {
			return err
		}
		start, err := record.NewOutboxRow(issue.Key, workflow.SessionEndedStartRow(*issue, held.Role, named, pods.WakeRoleMessage, string(token)), r.now())
		if err != nil {
			return err
		}
		if err := r.records.Enqueue(ctx, tx, start); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("outbox notice starts the role whose session ended", "issue", issue.Key, "claim", string(token), "what", what)
		})
		return nil
	}); err != nil {
		return err
	}
	if waitsFor != "" {
		return routineWaiting{err: wait.Until(r.now().UTC().Add(startQueuedBound), waitsFor)}
	}
	return nil
}

func (r *outbox) noticeOnIssue(ctx context.Context, row record.OutboxRow, job noticeJob) error {
	if !claim.IsIssueKey(row.Issue) {
		r.log.Warn("outbox notice of the project has no issue page; its alert is its one record", "row", row.ID, "project", row.Issue, "what", job.what)
		return nil
	}
	row.ID = cmp.Or(job.origin, row.ID)
	return r.message(ctx, row, record.MessagePost{Body: noticeOnIssueText(row.Issue, job.target, job.escalation)})
}

// The issue writer caps every Dispatch block at 32,000 UTF-16 code units. Count the kind
// and the truncation note along with the body so a large notice can still be recorded.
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

// noticeOnIssueText names the recipient and preserves the notice's words up to the issue's
// message limit. The heading and outbox marker are separate blocks.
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
	return fmt.Sprintf("Legion could not give this notice to the %s of %s, so it is written here.\n\n%s: %s",
		recipient, issue, n.Kind, words)
}

// noticeAlert gives the deployment's alert route one alert of row's message, keyed by its row; a
// route with no topic writes the alert line. If no route was built, use the outbox's own
// logger when it has one; otherwise the nil alertline route uses the process's default.
func (r *outbox) noticeAlert(ctx context.Context, row record.OutboxRow, job noticeJob) error {
	route := r.alerts
	if route == nil && r.log != nil {
		var err error
		if route, err = alertline.NewRoute(ctx, r.log, r.dispatchProject, ""); err != nil {
			return fmt.Errorf("%s: make the alert route with no topic: %w", job.what, err)
		}
	}
	origin := cmp.Or(job.origin, row.ID)
	createdAt := row.CreatedAt
	if origin != row.ID {
		_, createdAt, _ = record.ParseOutboxKey(job.key)
	}
	err := route.Deliver(ctx, alertline.Alert{Project: r.dispatchProject, Kind: string(job.escalation.Kind), Issue: row.Issue,
		Role: string(job.escalation.Role), Key: noticeAlertKey(origin, createdAt), Text: alertText(job.escalation), OncePerNotice: true})
	if errors.Is(err, alertline.ErrNoTopic) {
		return nil // The configured fallback was the alert line, which Deliver already wrote.
	}
	return err
}

// noticeAlertKey separates same-numbered rows of different stores. An undated
// legacy copy keeps the original row's undated identity.
func noticeAlertKey(id int64, createdAt time.Time) string {
	key := record.NoticeID(id)
	if createdAt.IsZero() {
		return key
	}
	return key + "/" + strconv.FormatInt(createdAt.UnixMicro(), 10)
}
