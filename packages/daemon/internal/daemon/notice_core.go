package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const noticeKeep = roleholder.KeptRoleWindow

const noticeLag = roleholder.KeptCopyExpiryLag

func (r *outbox) noticeLimits() notice.Limits {
	keep := noticeKeep
	if r.noticeKeep > 0 {
		keep = min(keep, r.noticeKeep)
	}
	return notice.Limits{Keep: core.Time(keep.Milliseconds()), Lag: core.Time(noticeLag.Milliseconds()),
		Grain: core.Time(time.Minute.Milliseconds())}
}

func noticeKeepFor(keepFor core.Time) (keep time.Duration, ok bool) {
	keep = (time.Duration(keepFor) * time.Millisecond).Truncate(time.Minute)
	return keep, keep >= time.Minute
}

func (r *outbox) noticeKeepAt(run noticeRun, f notice.Effect) (time.Duration, bool) {
	left := f.KeepFor
	if x, held := heldNotice(run.State, f.ID); held {
		left = min(left, max(0, x.Sent+r.noticeLimits().Keep-core.Time(r.now().UnixMilli())))
	}
	return noticeKeepFor(left)
}

func noticeKeepUnder(job noticeJob, f notice.Effect) error {
	return fmt.Errorf("%s: under one minute of Envoy's keep is left for its publish, which the core asked for %d ms; keep_for takes none under a minute, so the publish is not made",
		job.what, f.KeepFor)
}

var noticeNoArchitect = notice.RoleTarget("")

type noticeJob struct {
	target            notice.Target
	kind              notice.Kind
	cannotTake        bool
	origin            int64
	key               string
	what              string
	deliver           func(ctx context.Context, role, key string, keep time.Duration) (deliveryAnswer, error)
	stored            func(ctx context.Context, role string, delivery notify.Delivery) error
	received          func(ctx context.Context, session string) error
	acceptedLaunch    func(notify.Delivery) (uint64, string)
	escalation        record.Notice
	ended             func(ctx context.Context, how string, launch uint64) error
	supersededCatchUp bool
	liveOnly          bool
	deadline          time.Time
	checksRed         *record.ChecksRedBasis
	wakeMark          int64
	startHold         func(ctx context.Context) error
	wakeKind          string
}

type deliveryAnswer struct {
	delivery  notify.Delivery
	published error
}

func (r *outbox) runNotice(ctx context.Context, row record.OutboxRow, job noticeJob) error {
	if r.notices == nil {
		return fmt.Errorf("%s: the notice core has no Envoy publisher", job.what)
	}
	if to := job.target.Role(); !job.cannotTake && !job.target.Controller() && to != "" {
		raised, err := r.noticeRaised(ctx, row.ID)
		if err != nil {
			return err
		}
		if !raised {
			if err := r.bootStartHold(ctx, to, job.what); err != nil {
				return err
			}
		}
	}
	id := record.NoticeID(row.ID)
	unpublishedController := job.target.Controller() && job.escalation.Kind == record.ArchitectEscalationNotice && row.FirstPublish == nil
	var obsoleteChecks, retired bool
	run, err := r.stepNotice(ctx, func(ctx context.Context, tx pgx.Tx, run *noticeRun, at core.Time) ([]notice.Event, error) {
		paused, err := r.projectPaused(ctx, tx)
		if err != nil {
			return nil, err
		}
		controller, err := r.controllerHolder(ctx, tx, paused)
		if err != nil {
			return nil, err
		}
		raise := !slices.Contains(run.Raised, id)
		retryUnsentController := unpublishedController && !raise && coreHolds(run.State, id)
		if unpublishedController && (raise || retryUnsentController) && (paused || controller.State != notice.Running) {
			return nil, wait.Routine(wait.Errorf("%s waits for the project's controller to become eligible", job.what))
		}
		if raise && coreHolds(run.State, id) {
			return nil, fmt.Errorf("%s: the notice core holds %s, which this runner never raised: a raise of a held id is refused", job.what, id)
		}
		if raise {
			var queued bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, row.ID).Scan(&queued); err != nil {
				return nil, fmt.Errorf("read whether row %d is still queued: %w", row.ID, err)
			}
			if !queued {
				return nil, errNoticeRowGone
			}
		}
		if job.checksRed != nil && (raise || coreHolds(run.State, id)) {
			var err error
			obsoleteChecks, retired, err = r.checksRedFence(ctx, tx, run, row, id, *job.checksRed, raise)
			if err != nil {
				return nil, err
			}
			if retired {
				if !raise {
					return []notice.Event{notice.WithdrawUnsentEvent(id, at)}, nil
				}
				return nil, nil
			}
		}
		target := job.target
		if raise && job.cannotTake {
			target = noticeNoArchitect
		}
		if x, held := heldNotice(run.State, id); held {
			target = x.To
		}
		var events []notice.Event
		if retryUnsentController {
			var held int64
			err := tx.QueryRow(ctx, `select id from outbox where id = $1 and lease_token = $2 and first_publish is null for update`,
				row.ID, row.LeaseToken).Scan(&held)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, record.ErrOutboxLeaseLost
			}
			if err != nil {
				return nil, fmt.Errorf("fence the unsent controller notice %d: %w", row.ID, err)
			}
			run.Owed = slices.DeleteFunc(run.Owed, func(f notice.Effect) bool { return f.ID == id && f.Kind == notice.Escalate })
			events = append(events, notice.WithdrawUnsentEvent(id, at))
		}
		if controller != holderOf(run.State, notice.ControllerTarget) {
			events = append(events, notice.HolderEvent(notice.ControllerTarget, controller, at))
		}
		if !target.Controller() && (raise || coreHolds(run.State, id)) {
			h, err := r.roleHolder(ctx, tx, claim.Token(target.Role()), paused)
			if err != nil {
				return nil, err
			}
			if h != holderOf(run.State, target) {
				events = append(events, notice.HolderEvent(target, h, at))
			}
		}
		if retryUnsentController {
			return append(events, notice.RaiseEvent(id, target, job.kind, at)), nil
		}
		if raise {
			run.Raised = append(run.Raised, id)
			if job.checksRed != nil || job.acceptedLaunch != nil || job.received != nil {
				run.keepAttempt(id, noticeAttempt{RetryUnsent: job.checksRed != nil, TrackLaunch: job.acceptedLaunch != nil, TrackSession: job.received != nil})
			}
			key := job.key
			if row.FirstPublish != nil {
				key = row.FirstPublish.DedupeKey
			} else if key == "" {
				key = record.OutboxPublishKey(row.ID, row.CreatedAt)
			}
			if run.Keys == nil {
				run.Keys = make(map[string]string)
			}
			run.Keys[id] = key
			e := notice.RaiseEvent(id, target, job.kind, at)
			e.LiveOnly = job.liveOnly
			if !job.deadline.IsZero() {
				e.Deadline = core.Time(job.deadline.UnixMilli())
			}
			return append(events, e), nil
		}
		return append(events, notice.TickEvent(at)), nil
	})
	if errors.Is(err, errNoticeRowGone) {
		r.log.Info("outbox notice finished without being raised: its row was dropped before the raise", "row", row.ID, "issue", row.Issue, "what", job.what)
		return nil
	}
	if err != nil {
		return err
	}
	job.key = run.Keys[id]
	if job.key == "" {
		job.key = record.OutboxKey(row.ID)
	}
	if retired {
		r.log.Info("outbox checks-red notice finished without publishing: its head no longer owes the merge",
			"row", row.ID, "issue", row.Issue, "head", job.checksRed.Head)
		return nil
	}
	if job.supersededCatchUp || obsoleteChecks {
		if x, held := heldNotice(run.State, id); held {
			end := r.noticeDeadline(x)
			if r.now().Before(end) {
				reason := "a newer catch-up supersedes this notice"
				if obsoleteChecks {
					reason = "this head no longer owes the merge"
				}
				return wait.Routine(wait.Until(end, reason+"; wait for the original bound or Envoy's report"))
			}
		}
	}
	failed := false
	var held error
	var operationFailure error
	skipped := map[notice.Effect]bool{}
	hold := func(f notice.Effect, err error) {
		if held == nil {
			held = err
		}
		skipped[f] = true
	}
	for {
		f, ok := firstOwed(run, id, failed, skipped)
		if !ok {
			break
		}
		var outcome *notice.Outcome
		var progress noticeProgress
		switch f.Kind {
		case notice.Deliver:
			if job.supersededCatchUp || obsoleteChecks {
				outcome = &notice.Outcome{Kind: notice.Failed}
				break
			}
			if x, held := heldNotice(run.State, id); held && x.Deadline != 0 && run.State.Now >= x.Deadline {
				outcome = &notice.Outcome{Kind: notice.Failed}
				break
			}
			if job.deliver == nil {
				return fmt.Errorf("%s: the notice core asked a publish to %s, and the row has no recipient's publish", job.what, f.Role)
			}
			keep, ok := r.noticeKeepAt(run, f)
			var answer deliveryAnswer
			if ok {
				err = r.bootStartHold(ctx, f.Role, job.what)
			}
			if ok && err == nil {
				var knownUnsent bool
				if job.checksRed != nil && run.Attempts[id].RetryUnsent {
					var current bool
					knownUnsent, current, err = r.beginChecksRedPublish(ctx, row, f)
					if err != nil {
						return err
					}
					if !current {
						return wait.Routine(wait.Until(r.now(), "the checks-red publish moved while it was being prepared"))
					}
				}
				answer, err = job.deliver(ctx, f.Role, job.key, keep)
				if knownUnsent {
					var notDelivered notify.ErrNotDelivered
					progress.unsent = err != nil || errors.As(answer.published, &notDelivered) && notDelivered.Reason == notify.ReasonDeliveryFailed
				}
			} else if !ok {
				err = noticeKeepUnder(job, f)
			}
			if err != nil {
				hold(f, err)
				o := notice.Outcome{Kind: notice.Failed}
				if ok {
					progress.operation = noticePublishResult(row.Issue, o, err)
					if progress.operation.cause != nil && operationFailure == nil {
						operationFailure = fmt.Errorf("%s: publish: %w", job.what, progress.operation.cause)
					}
				}
				failed = true
				if run, err = r.settleOwedWith(ctx, id, f, &o, progress, nil); err != nil {
					return err
				}
				continue
			}
			o := noticeOutcome(answer.delivery, answer.published)
			if answer.published == nil && job.stored != nil {
				if err := job.stored(ctx, f.Role, answer.delivery); err != nil {
					return err
				}
			}
			if o.Kind == notice.Stored && job.acceptedLaunch != nil {
				progress.launch, progress.holder = job.acceptedLaunch(answer.delivery)
			}
			progress.operation = noticePublishResult(row.Issue, o, answer.published)
			outcome = &o
		case notice.Escalate:
			var o notice.Outcome
			var cause error
			if keep, ok := r.noticeKeepAt(run, f); ok {
				o, cause = r.escalate(ctx, row, job.escalation, job.key, keep)
			} else {
				r.log.Info(noticeKeepUnder(job, f).Error(), "row", row.ID, "issue", row.Issue)
				o = notice.Outcome{Kind: notice.Failed}
			}
			if unpublishedController && errors.Is(cause, wait.ErrWaiting) {
				return cause
			}
			progress.operation = noticePublishResult(row.Issue, o, cause)
			outcome = &o
		case notice.Start:
			if job.supersededCatchUp || job.liveOnly || obsoleteChecks {
				break
			}
			if job.startHold != nil {
				if err := job.startHold(ctx); err != nil {
					hold(f, err)
					continue
				}
			}
			if cause := r.startTarget(ctx, f.Target, job); cause != nil {
				if failedNoticeOperation(cause) {
					if run, err = r.noticeStartFailed(ctx, row, f, cause); err != nil {
						return err
					}
					if operationFailure == nil {
						operationFailure = fmt.Errorf("%s: start: %w", job.what, cause)
					}
				}
				hold(f, cause)
				continue
			}
			progress.operation = noticeOperation{carrier: noticeStartCarrier, issue: row.Issue}
		case notice.Issue:
			var carrierHold error
			run, carrierHold, err = r.carryNoticeFallback(ctx, row, job, f)
			if err != nil {
				return err
			}
			if carrierHold != nil {
				hold(f, carrierHold)
			}
			continue
		}
		if outcome != nil && (outcome.Kind == notice.Stored || outcome.Kind == notice.Held) {
			if owed, ok := r.owedNotice(row); ok {
				rowID, lease, key := row.ID, row.LeaseToken, owed.sent.DedupeKey
				pending := record.PendingRoleNotice{Role: claim.Role(owed.event.Role), Holder: owed.holder}
				progress.keepAcceptance = func(ctx context.Context, tx pgx.Tx) error {
					if err := record.KeepPendingRoleNotice(ctx, tx, rowID, lease, key, pending); err != nil {
						return fmt.Errorf("keep the listener's acceptance for outbox row %d: %w", rowID, err)
					}
					return nil
				}
			}
		}
		if outcome != nil && outcome.Kind == notice.Failed {
			failed = true
		}
		if progress.operation.cause != nil && operationFailure == nil {
			operationFailure = fmt.Errorf("%s: publish: %w", job.what, progress.operation.cause)
		}
		if run, err = r.settleOwedWith(ctx, id, f, outcome, progress, nil); err != nil {
			return err
		}
	}
	if x, coreHeld := heldNotice(run.State, id); coreHeld {
		due := r.now().UTC().Add(fault.Backoff(row.Attempts))
		if next, ok := wait.UntilAt(held); ok {
			due = next
		}
		if end := r.noticeDeadline(x); end.Before(due) {
			due = end
		}
		if operationFailure != nil {
			return noticeOperationFailure{error: operationFailure, at: due}
		}
		if wait.OnlyRoutine(held) {
			return wait.Routine(wait.Until(due, held.Error()))
		}
		if errors.Is(held, wait.ErrWaiting) {
			return wait.Until(due, held.Error())
		}
		if held != nil {
			return held
		}
		return wait.Routine(wait.Until(due, fmt.Sprintf("%s waits for a session of %s to take it, for Envoy's dead letter or receipt of it, or for the end of the core's bound there",
			job.what, targetName(x.To))))
	}
	if held != nil {
		return held
	}
	if run.Ends[id] == noticeReached && job.received != nil {
		if err := job.received(ctx, run.Attempts[id].TakingSession); err != nil {
			return err
		}
	}
	if job.ended != nil {
		if err := job.ended(ctx, run.Ends[id], run.Launches[id]); err != nil {
			return err
		}
	}
	return nil
}

func (r *outbox) bootStartHold(ctx context.Context, role, what string) error {
	held, err := r.heldClaim(ctx, nil, claim.Token(role))
	if err != nil {
		return err
	}
	return r.awaitsBootStart(ctx, held, what)
}

func (r *outbox) noticeDeadline(n notice.Notice) time.Time {
	return time.UnixMilli(int64(r.noticeLimits().EndsAt(n))).UTC()
}

func targetName(t notice.Target) string {
	if t.Controller() {
		return "the controller"
	}
	return t.Role()
}

func heldNotice(s notice.State, id string) (notice.Notice, bool) {
	for _, x := range s.Notices {
		if x.ID == id {
			return x, true
		}
	}
	return notice.Notice{}, false
}

func coreHolds(s notice.State, id string) bool {
	_, held := heldNotice(s, id)
	return held
}

func holderOf(s notice.State, t notice.Target) notice.Holder {
	if t.Controller() {
		return s.Controller
	}
	for _, p := range s.Holders {
		if p.Role == t.Role() {
			return p.Holder
		}
	}
	return notice.Holder{}
}

func current(s notice.State, f notice.Effect) bool {
	x, held := heldNotice(s, f.ID)
	return held && x.Attempts == f.Attempt
}

func firstOwed(run noticeRun, id string, failed bool, skipped map[notice.Effect]bool) (notice.Effect, bool) {
	var start notice.Effect
	for _, f := range run.Owed {
		if f.ID != id || skipped[f] {
			continue
		}
		switch f.Kind {
		case notice.Deliver, notice.Escalate:
			if failed || !current(run.State, f) {
				continue
			}
		case notice.Start:
			if start.Kind != notice.Start {
				start = f
			}
			continue
		}
		return f, true
	}
	return start, start.Kind == notice.Start
}

func noticeOutcome(delivery notify.Delivery, err error) notice.Outcome {
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	var message notify.ErrMessageRefused
	switch {
	case err == nil && delivery.Kept:
		return notice.Outcome{Kind: notice.Held}
	case err == nil:
		return notice.Outcome{Kind: notice.Stored}
	case errors.Is(err, notify.ErrAnswerLost):
		return notice.Outcome{Kind: notice.Held}
	case errors.As(err, &refused):
		return notice.Outcome{Kind: notice.Refused, Why: notice.RefusedMode}
	case errors.As(err, &denied):
		return notice.Outcome{Kind: notice.Refused, Why: notice.RefusedDenied}
	case errors.As(err, &message):
		return notice.Outcome{Kind: notice.Refused, Why: notice.RefusedMessage}
	}
	return notice.Outcome{Kind: notice.Failed}
}
