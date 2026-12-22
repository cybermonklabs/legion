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

// noticeKeep is the deployed window in which Envoy keeps a notice for its recipient.
const noticeKeep = roleholder.KeptRoleWindow

// The core moves a notice on at Envoy's dead letter, and by its own bound, the keep plus this lag,
// only where no dead letter comes.
const noticeLag = roleholder.KeptCopyExpiryLag

// noticeLimits uses Envoy's deployed window unless a proof asks for a shorter one. The expiry
// lag and whole-minute publication grain do not change.
func (r *outbox) noticeLimits() notice.Limits {
	keep := noticeKeep
	if r.noticeKeep > 0 {
		keep = min(keep, r.noticeKeep)
	}
	return notice.Limits{Keep: core.Time(keep.Milliseconds()), Lag: core.Time(noticeLag.Milliseconds()),
		Grain: core.Time(time.Minute.Milliseconds())}
}

// noticeKeepFor is the keep_for a publish asks Envoy for the core's KeepFor, the keep left at the
// target in milliseconds: floored to whole minutes, the one grain keep_for takes
// (bus.ParseKeepFor in packages/envoy), so the copy Envoy keeps never outlives the time left. ok is
// false below one minute, which keep_for cannot name and the core never asks (its keep_in_grains):
// the publish is not made.
func noticeKeepFor(keepFor core.Time) (keep time.Duration, ok bool) {
	keep = (time.Duration(keepFor) * time.Millisecond).Truncate(time.Minute)
	return keep, keep >= time.Minute
}

// noticeKeepAt is the keep a publish of f, carried out now, asks Envoy for: the core's KeepFor,
// less the time since the notice's first publish at its target that has passed since the core
// asked it, so Envoy's copy ends by that first publish plus Envoy's keep however late the row
// carries the effect out (a failed publish's next attempt waits for the row's backoff,
// fault.Backoff), as the core's kept_within_bound takes Envoy's copy to; floored to whole minutes
// (noticeKeepFor). ok is false under one minute left: the publish is not made.
func (r *outbox) noticeKeepAt(run noticeRun, f notice.Effect) (time.Duration, bool) {
	left := f.KeepFor
	if x, held := heldNotice(run.State, f.ID); held {
		left = min(left, max(0, x.Sent+r.noticeLimits().Keep-core.Time(r.now().UnixMilli())))
	}
	return noticeKeepFor(left)
}

// noticeKeepUnder is the failure of a publish that would ask Envoy for a keep under one minute,
// which keep_for cannot name: the core never asks one (keep_in_grains), and the runner meets one
// only where it carries a publish out so late that less than a minute of the keep is left. The
// publish is not made, and the core reads it as failed, so it waits at its target for its bound.
func noticeKeepUnder(job noticeJob, f notice.Effect) error {
	return fmt.Errorf("%s: under one minute of Envoy's keep is left for its publish, which the core asked for %d ms; keep_for takes none under a minute, so the publish is not made",
		job.what, f.KeepFor)
}

// noticeNoArchitect is the recipient of a notice whose architect the record cannot name
// (errNoticeUnroutable): a role that names no claim, so its holder is none (roleHolder) and the
// core writes the notice on its issue at once. No agent carries it for the architect.
var noticeNoArchitect = notice.RoleTarget("")

// noticeJob is what one message row's executor hands the notice core: whom the message is for at
// its raise, its kind, and how each effect the core asks for it is carried out. What a publish
// reads of the record (a catch-up's tree, an owner-step's text in force) and what a delivery
// records (a told owner-step, a delivered conflict notice) is the executor's, inside deliver and
// ended; whether and where the message goes is the core's alone.
type noticeJob struct {
	target notice.Target
	kind   notice.Kind
	// origin is the original outbox ID of a copy retained by an older daemon.
	origin int64
	key    string
	// what names the message in log lines.
	what string
	// deliver publishes the message to role's topic, asking Envoy to keep it for keep, and answers
	// the listener's answer. Its error is a failure before any publish, which the row retries with
	// the publish still owed.
	deliver func(ctx context.Context, role, key string, keep time.Duration) (deliveryAnswer, error)
	// taken records an accepted publish, not a take receipt.
	taken          func(ctx context.Context, role string, delivery notify.Delivery) error
	acceptedLaunch func(notify.Delivery) uint64
	// escalation is the content of a direct controller report or issue fallback.
	escalation record.Notice
	// ended records how the message left the core, once (noticeReached and the others); nil
	// records nothing.
	ended func(ctx context.Context, how string, launch uint64) error
	// A newer catch-up made this already-raised notice obsolete. Do not retry or start a role
	// for its old text, but keep the core's original take-or-expiry deadline.
	supersededCatchUp bool
	liveOnly          bool
	// wordsLost is a raise whose words an earlier process lost at its abrupt stop
	// (carryLostRaise): its publish and its report to the controller are held, never made, and its
	// role is started for nothing, so only Envoy's report of a copy published before the stop or the
	// core's bound moves it on.
	wordsLost bool
	checksRed *record.ChecksRedBasis
	// wakeMark is the pause the row was held by, which a start of its role wakes it under
	// (wakeForDelivery).
	wakeMark int64
	// startHold is what holds the core's start of the target at an attempt, a released role's
	// design gate among them: a wait error leaves the start owed for the row's next attempt. nil
	// holds nothing.
	startHold func(ctx context.Context) error
	// wakeKind is the wake the core's start of a role takes: "" for the outbox's own delivery wake
	// (wakeForDelivery), pods.WakeRoleMessage for the workflow's wake of a role message
	// (roleMessageWake).
	wakeKind string
}

// deliveryAnswer is what the listener answered one publish of a notice core's deliver: what it
// took, and the publish's error, which the core reads as its outcome (noticeOutcome).
type deliveryAnswer struct {
	delivery  notify.Delivery
	published error
}

// runNotice runs one attempt of a message row through the notice core. The first attempt raises
// the message to job.target. Every attempt first tells the core the controller's holder, then the
// holder of the role the message waits at, as the runner reads them now (controllerHolder,
// roleHolder; the controller first, so one project pause never publishes to the paused controller),
// then the clock, and carries out the effects the core asked for this message, in order: a publish
// to the recipient, or to the controller for a notice addressed to it, whose answer goes back to the
// core; a start of the target; a message on the issue; an alert. A publish the listener
// did not take, and one the job held, which did not happen and so answers the core as failed, is
// published again at the row's next attempt, on its backoff. A publish answered is ended by Envoy's
// receipt and moved on by its dead letter (noticeReports), and the row runs again no later than
// the end of the core's bound there (keep plus lag), when the core moves it on where neither came.
// The row ends once the core holds the message no more and every effect it asked for it is carried
// out.
func (r *outbox) runNotice(ctx context.Context, row record.OutboxRow, job noticeJob) error {
	if r.notices == nil {
		return fmt.Errorf("%s: the notice core has no Envoy publisher", job.what)
	}
	if fallingBackAtStop(ctx) {
		return r.fallBackAtStop(ctx, row, job)
	}
	id := record.NoticeID(row.ID)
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
		if raise && coreHolds(run.State, id) {
			// The core's step answers a raise of a held id with nothing, so the runner refuses it:
			// a core that holds an id this runner never raised has state it cannot account for.
			return nil, fmt.Errorf("%s: the notice core holds %s, which this runner never raised: a raise of a held id is refused", job.what, id)
		}
		if raise {
			// Under the core's lock no drop runs (record's lockNoticeDrops): a raise a drop took
			// before this raise is not raised, so the core holds no notice its raise cannot carry.
			var queued bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from message_raises where id = $1)`, row.ID).Scan(&queued); err != nil {
				return nil, fmt.Errorf("read whether raise %d still stands: %w", row.ID, err)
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
		if x, held := heldNotice(run.State, id); held {
			target = x.To
		}
		var events []notice.Event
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
		if raise {
			run.Raised = append(run.Raised, id)
			if job.checksRed != nil || job.acceptedLaunch != nil {
				run.keepAttempt(id, noticeAttempt{RetryUnsent: job.checksRed != nil, TrackLaunch: job.acceptedLaunch != nil})
			}
			key := job.key
			if key == "" {
				key = record.OutboxPublishKey(row.ID, row.CreatedAt)
			}
			if run.Keys == nil {
				run.Keys = make(map[string]string)
			}
			run.Keys[id] = key
			e := notice.RaiseEvent(id, target, job.kind, at)
			e.LiveOnly = job.liveOnly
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
	// A row that was raised before an upgrade keeps the key its publisher used.
	// Older controller rows used the implicit undated key.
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
				return routineWaiting{err: wait.Until(end, reason+"; wait for the original bound or Envoy's report")}
			}
		}
	}
	// failed says a publish of this attempt was not taken: every later publish waits for the row's
	// next attempt, on its backoff. held is the first hold of this attempt, a publish or a start the
	// job held, or a failure of an effect: the row is retried after the other owed effects ran, with
	// what it held still owed, and skipped is each effect so held.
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
				// The old publish was not made. Its failure at the bound lets the core end it
				// and carry its fallback without manufacturing a receipt or a dead letter.
				outcome = &notice.Outcome{Kind: notice.Failed}
				break
			}
			if job.deliver == nil {
				return fmt.Errorf("%s: the notice core asked a publish to %s, and the row has no recipient's publish", job.what, f.Role)
			}
			keep, ok := r.noticeKeepAt(run, f)
			var answer deliveryAnswer
			if ok {
				var knownUnsent bool
				if job.checksRed != nil && run.Attempts[id].RetryUnsent {
					var current bool
					knownUnsent, current, err = r.beginChecksRedPublish(ctx, row, f)
					if err != nil {
						return err
					}
					if !current {
						return routineWaiting{err: wait.Until(r.now(), "the checks-red publish moved while it was being prepared")}
					}
				}
				answer, err = job.deliver(ctx, f.Role, job.key, keep)
				if knownUnsent {
					var notDelivered notify.ErrNotDelivered
					progress.unsent = err != nil || errors.As(answer.published, &notDelivered) && notDelivered.Reason == notify.ReasonDeliveryFailed
				}
			} else {
				err = noticeKeepUnder(job, f)
			}
			if err != nil {
				// A publish the job held did not happen: the core reads it as failed, which it
				// asks again on the row's backoff and moves on from at its bound, so a notice that
				// awaits a publish's answer is never left with none (the core's awaiting rule).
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
			if answer.published == nil && job.taken != nil {
				if err := job.taken(ctx, f.Role, answer.delivery); err != nil {
					return err
				}
			}
			if o.Kind == notice.Stored && job.acceptedLaunch != nil {
				progress.launch = job.acceptedLaunch(answer.delivery)
				progress.holder = answer.delivery.Holder
			}
			progress.operation = noticePublishResult(row.Issue, o, answer.published)
			outcome = &o
		case notice.Escalate:
			var o notice.Outcome
			var cause error
			if job.wordsLost {
				hold(f, wait.Errorf("%s", errWordsLost))
				o = notice.Outcome{Kind: notice.Failed}
			} else if keep, ok := r.noticeKeepAt(run, f); ok {
				o, cause = r.escalate(ctx, row, job.escalation, job.key, keep)
			} else {
				r.log.Info(noticeKeepUnder(job, f).Error(), "row", row.ID, "issue", row.Issue)
				o = notice.Outcome{Kind: notice.Failed}
			}
			progress.operation = noticePublishResult(row.Issue, o, cause)
			outcome = &o
		case notice.Start:
			if job.supersededCatchUp || job.liveOnly || obsoleteChecks || job.wordsLost {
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
		case notice.Issue, notice.Alert:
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
		// Both an unanswered attempt and an accepted publish are due by the original bound.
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
		if routineWait(held) {
			return routineWaiting{err: wait.Until(due, held.Error())}
		}
		if errors.Is(held, wait.ErrWaiting) {
			return wait.Until(due, held.Error())
		}
		if held != nil {
			return held
		}
		return routineWaiting{err: wait.Until(due, fmt.Sprintf("%s waits for a session of %s to take it, for Envoy's dead letter or receipt of it, or for the end of the core's bound there",
			job.what, targetName(x.To)))}
	}
	if held != nil {
		return held
	}
	if job.ended != nil {
		if err := job.ended(ctx, run.Ends[id], run.Launches[id]); err != nil {
			return err
		}
	}
	return nil
}

func (r *outbox) noticeDeadline(n notice.Notice) time.Time {
	return time.UnixMilli(int64(n.Sent + r.noticeLimits().Bound(n.To))).UTC()
}

// targetName names t in a log line.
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

// holderOf is what the core was last told of t's holder (the core's holderOf).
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

// current is whether f, a publish, is the current publish of its notice: the core holds the notice
// and has published it no more times since.
func current(s notice.State, f notice.Effect) bool {
	x, held := heldNotice(s, f.ID)
	return held && x.Attempts == f.Attempt
}

// firstOwed selects the next effect for id. A failed publish can leave a start
// queued ahead of its replacement publish. Give that publish its turn first, so
// Envoy can keep the copy before the wake leaves the role waiting to register.
// Once a publish fails in this run, leave its retry to the next run's backoff.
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

// noticeOutcome is what the core reads from a publish's answer. A stored publish is no take: the
// core holds the notice until Envoy's receipt that a session took it, or a dead letter.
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
		// The listener may have kept the message, so publishing it again could deliver it twice.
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
