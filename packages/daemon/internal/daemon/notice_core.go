package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// noticeCoreName is the core column of the project's row of core_obligation_tables that holds the
// notice core's state (internal/core/notice), beside the composed workflow core's row. The notice
// core holds no obligation of the daemon's: the table is where each core keeps its project state.
const noticeCoreName = "notice"

// noticeKeep is the deployed window in which Envoy keeps a notice for its recipient.
const noticeKeep = roleholder.KeptRoleWindow

// noticeLag is Envoy's longest lag from a kept copy's keep end to its drop and dead letter
// (roleholder.KeptCopyExpiryLag, the age at which the listener's sweep warns of a copy no walk
// ended). The core moves a notice on at Envoy's dead letter, and by its own bound, the keep plus
// this lag, only where no dead letter comes.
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

// noticeRun is what the runner keeps of the project's notice core between rows: the core's state;
// the effects the core asked for that no row has carried out yet, in the order it asked for them;
// the ids raised whose rows the outbox still holds, so a row that runs again is not raised twice;
// and how each notice the core no longer holds left it, for its row's ending.
type noticeRun struct {
	State    notice.State             `json:"state"`
	Owed     []notice.Effect          `json:"owed,omitempty"`
	Raised   []string                 `json:"raised,omitempty"`
	Ends     map[string]string        `json:"ends,omitempty"`
	Keys     map[string]string        `json:"keys,omitempty"`
	Launches map[string]uint64        `json:"launches,omitempty"`
	Attempts map[string]noticeAttempt `json:"attempts,omitempty"`
}

// noticeAttempt records the known state of the runner's publish, not the notice's route.
type noticeAttempt struct {
	StoredTo      string `json:"stored_to,omitempty"`
	TakingSession string `json:"taking_session,omitempty"`
	RetryUnsent   bool   `json:"retry_unsent,omitempty"`
	TrackLaunch   bool   `json:"track_launch,omitempty"`
}

func (r *noticeRun) keepAttempt(id string, attempt noticeAttempt) {
	if r.Attempts == nil {
		r.Attempts = make(map[string]noticeAttempt)
	}
	r.Attempts[id] = attempt
}

func (r *noticeRun) creditLaunch(id string, launch uint64) {
	if launch == 0 {
		delete(r.Launches, id)
		return
	}
	if r.Launches == nil {
		r.Launches = make(map[string]uint64)
	}
	r.Launches[id] = launch
}

type noticeProgress struct {
	launch uint64
	holder string
	unsent bool
}

// How a notice left the core, as noticeRun.Ends records it.
const (
	// noticeReached is a session of its recipient, a role, that took it.
	noticeReached = "reached"
	// noticeController is a session of the controller that took a notice addressed to it.
	noticeController = "controller"
	// noticeToIssue is a notice its recipient could not take, written on its issue with one alert.
	noticeToIssue = "issue"
)

// noticeID is the core's id of the notice an outbox row carries.
func noticeID(row int64) string { return "outbox/" + strconv.FormatInt(row, 10) }

// outboxRowOfNotice is the outbox row of a notice id, and whether id names one.
func outboxRowOfNotice(id string) (int64, bool) {
	text, ok := strings.CutPrefix(id, "outbox/")
	if !ok {
		return 0, false
	}
	row, err := strconv.ParseInt(text, 10, 64)
	return row, err == nil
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
	deliver func(ctx context.Context, role string, keep time.Duration) (deliveryAnswer, error)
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
	liveDecline       bool
	checksRed         *record.ChecksRedBasis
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
	id := noticeID(row.ID)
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
			// Under the core's lock no drop runs (record.LockNoticeRaises): a row a drop took
			// before this raise is not raised, so the core holds no notice its row cannot carry.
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
			if err != nil || retired {
				return nil, err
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
			if job.liveDecline {
				// The left-pod check may tell its already-running reader without making a
				// parked issue eligible to start a role.
				h.Eligible = !paused && h.State == notice.Running
				if raise && !h.Eligible {
					target, h = noticeNoArchitect, notice.Holder{}
				}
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
			if job.key != "" {
				if run.Keys == nil {
					run.Keys = make(map[string]string)
				}
				run.Keys[id] = job.key
			}
			return append(events, notice.RaiseEvent(id, target, job.kind, at)), nil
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
				answer, err = job.deliver(ctx, f.Role, keep)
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
			outcome = &o
		case notice.Escalate:
			var o notice.Outcome
			if keep, ok := r.noticeKeepAt(run, f); ok {
				o = r.escalate(ctx, row, job.escalation, keep)
			} else {
				r.log.Info(noticeKeepUnder(job, f).Error(), "row", row.ID, "issue", row.Issue)
				o = notice.Outcome{Kind: notice.Failed}
			}
			outcome = &o
		case notice.Start:
			if job.supersededCatchUp || job.liveDecline || obsoleteChecks {
				break
			}
			if job.startHold != nil {
				if err := job.startHold(ctx); err != nil {
					hold(f, err)
					continue
				}
			}
			if err := r.startTarget(ctx, f.Target, job); err != nil {
				hold(f, err)
				continue
			}
		case notice.Issue:
			if cause := r.noticeOnIssue(ctx, row, job); cause != nil {
				run, err = r.noticeCarrierFailed(ctx, row, id, notice.IssueCarrier, cause)
				if err != nil {
					return err
				}
				hold(f, fmt.Errorf("%s: Dispatch did not take its issue message: %v", job.what, cause))
				continue
			}
			if run, err = r.noticeCarrierDone(ctx, row, f, notice.IssueCarrier); err != nil {
				return err
			}
			continue
		case notice.Alert:
			if cause := r.noticeAlert(ctx, row, job); cause != nil {
				run, err = r.noticeCarrierFailed(ctx, row, id, notice.AlertCarrier, cause)
				if err != nil {
					return err
				}
				hold(f, fmt.Errorf("%s: the alert route did not take its alert: %v", job.what, cause))
				continue
			}
			if run, err = r.noticeCarrierDone(ctx, row, f, notice.AlertCarrier); err != nil {
				return err
			}
			continue
		}
		if outcome != nil && outcome.Kind == notice.Failed {
			failed = true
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

// firstOwed is the first effect the core asked for id that is still to carry out and not skipped,
// held at this attempt. A publish that is no longer the notice's current one is passed over
// (saveNoticeRun drops it), and so is every publish once one this attempt made was not taken: the
// core asked it again at once, and it goes at the row's next attempt, on its backoff.
func firstOwed(run noticeRun, id string, failed bool, skipped map[notice.Effect]bool) (notice.Effect, bool) {
	for _, f := range run.Owed {
		if f.ID != id || skipped[f] {
			continue
		}
		if f.Kind == notice.Deliver || f.Kind == notice.Escalate {
			if failed || !current(run.State, f) {
				continue
			}
		}
		return f, true
	}
	return notice.Effect{}, false
}

// noticeOutcome is what the core reads from a publish's answer: the stream stored it on the
// holder's agent subject (200 holder), which is no take, so the core holds the notice until
// Envoy's receipt that the holder's session took it (EventTaken) or a dead letter; the listener kept
// it for the role's next session (Envoy's keep), or its answer to a kept publish was lost, so it may
// have kept it (notify.ErrAnswerLost); the holder's delivery mode, the listener's grant or the
// listener itself refused it; or it failed, which is every other answer, a role with no live holder
// and nothing kept, a holder the listener calls unresponsive and a forward the holder did not
// confirm among them.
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
		// The listener may have kept the message, so the core waits for Envoy's keep rather than
		// publish it again (rule 3 of the notice-delivery model, cybermonklabs/legion#10368).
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

// stepNotice locks the project's notice core, gives it the events events builds from the state it
// holds, at the runner's time (never before the core's clock), and saves what the core answers, in
// a transaction of its own (stepNoticeIn).
func (r *outbox) stepNotice(ctx context.Context, events func(context.Context, pgx.Tx, *noticeRun, core.Time) ([]notice.Event, error)) (noticeRun, error) {
	var run noticeRun
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = r.stepNoticeIn(ctx, tx, events)
		return err
	})
	return run, err
}

// stepNoticeIn is stepNotice in tx, the caller's transaction: an intake fact's, for Envoy's report
// of a notice (noticeReports). Each row whose notice the core asked an effect of is made due at
// once, so its own attempt carries the effect out.
func (r *outbox) stepNoticeIn(ctx context.Context, tx pgx.Tx, events func(context.Context, pgx.Tx, *noticeRun, core.Time) ([]notice.Event, error)) (noticeRun, error) {
	run, err := lockNoticeRun(ctx, tx, r.dispatchProject)
	if err != nil {
		return run, err
	}
	at := max(core.Time(r.now().UnixMilli()), run.State.Now)
	evs, err := events(ctx, tx, &run, at)
	if err != nil {
		return run, err
	}
	owed := len(run.Owed)
	limits := r.noticeLimits()
	for _, e := range evs {
		applyNotice(limits, &run, e)
	}
	err = r.saveNoticeRun(ctx, tx, &run, slices.Clone(run.Owed[owed:]))
	return run, err
}

// applyNotice runs a step under the outbox's limits and records its effects and ended notices.
func applyNotice(limits notice.Limits, run *noticeRun, e notice.Event) {
	var raised string
	if e.Kind == notice.EventRaise {
		raised = e.ID
	}
	recordNoticeTransition(run, notice.CarrierStep(limits, run.State, notice.CarrierNoticeEvent(e)), raised)
}

func recordNoticeTransition(run *noticeRun, step notice.CarrierResult, raised string) {
	before := run.State
	next, effects := step.State, step.Effects
	run.State = next
	run.Owed = append(run.Owed, effects...)
	left := func(id string, toController bool) {
		how := noticeReached
		if toController {
			how = noticeController
		}
		for _, f := range effects {
			if f.ID == id && f.Kind == notice.Issue {
				how = noticeToIssue
			}
		}
		if run.Ends == nil {
			run.Ends = map[string]string{}
		}
		run.Ends[id] = how
	}
	for _, x := range before.Notices {
		if !coreHolds(next, x.ID) {
			left(x.ID, x.To.Controller())
		}
	}
	if raised != "" && !coreHolds(before, raised) && !coreHolds(next, raised) {
		left(raised, false)
	}
}

// settleOwedWith records a completed effect and any transport observation in the same transaction.
// The optional also carries out a related store write before the effect is removed.
func (r *outbox) settleOwedWith(ctx context.Context, id string, f notice.Effect, outcome *notice.Outcome, progress noticeProgress, also func(context.Context, pgx.Tx) error) (noticeRun, error) {
	return r.stepNotice(ctx, func(ctx context.Context, tx pgx.Tx, run *noticeRun, at core.Time) ([]notice.Event, error) {
		i := slices.Index(run.Owed, f)
		attempt := run.Attempts[id]
		if progress.launch != 0 && attempt.TakingSession == "" && (i >= 0 || run.Ends[id] == noticeReached) {
			run.creditLaunch(id, progress.launch)
			attempt.StoredTo = progress.holder
		}
		if i >= 0 && progress.unsent {
			attempt.RetryUnsent = true
		}
		if attempt != run.Attempts[id] {
			run.keepAttempt(id, attempt)
		}
		if i < 0 {
			// Another attempt carried f out and settled it already: nothing more is written.
			return nil, nil
		}
		if also != nil {
			if err := also(ctx, tx); err != nil {
				return nil, err
			}
		}
		run.Owed = slices.Delete(run.Owed, i, i+1)
		if outcome == nil {
			return nil, nil
		}
		return []notice.Event{notice.ResultEvent(id, f.Attempt, *outcome, at)}, nil
	})
}

// lockNoticeRun reads project's notice core under its row lock, making the row where the project
// has none yet. A drop of outbox rows takes the same lock first (record.LockNoticeRaises), so a row
// the core raised is never deleted under it.
func lockNoticeRun(ctx context.Context, tx pgx.Tx, project string) (noticeRun, error) {
	if _, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state)
		values ($1, $2, '{}'::jsonb) on conflict (core, project) do nothing`, noticeCoreName, project); err != nil {
		return noticeRun{}, fmt.Errorf("create the project's notice core: %w", err)
	}
	var body []byte
	if err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2 for update`,
		noticeCoreName, project).Scan(&body); err != nil {
		return noticeRun{}, fmt.Errorf("lock the project's notice core: %w", err)
	}
	var run noticeRun
	if err := json.Unmarshal(body, &run); err != nil {
		return noticeRun{}, fmt.Errorf("decode the project's notice core: %w", err)
	}
	if err := noticeStateUnique(run.State); err != nil {
		return noticeRun{}, err
	}
	return run, nil
}

func noticeStateUnique(s notice.State) error {
	ids := make(map[string]struct{}, len(s.Notices))
	for _, n := range s.Notices {
		if _, exists := ids[n.ID]; exists {
			return fmt.Errorf("loaded notice core state contains duplicate notice ID %q", n.ID)
		}
		ids[n.ID] = struct{}{}
	}
	return nil
}

// noticeRaised says whether the notice core has raised row's notice: its rows' staleness checks run
// before the raise alone, since the core withdraws no notice it holds.
func (r *outbox) noticeRaised(ctx context.Context, row int64) (bool, error) {
	var raised bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select coalesce(state->'raised' @> jsonb_build_array($3::text), false)
			from core_obligation_tables where core = $1 and project = $2`, noticeCoreName, r.dispatchProject, noticeID(row)).Scan(&raised)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return false, fmt.Errorf("read whether the notice core raised the notice of row %d: %w", row, err)
	}
	return raised, nil
}

// saveNoticeRun writes run back, keeping of Raised and Ends only the ids whose rows the outbox still
// holds and of the owed effects only what a row can still carry out, and makes due at once each row
// of a notice fresh names an effect of.
func (r *outbox) saveNoticeRun(ctx context.Context, tx pgx.Tx, run *noticeRun, fresh []notice.Effect) error {
	var rows []int64
	for _, id := range run.Raised {
		if row, ok := outboxRowOfNotice(id); ok {
			rows = append(rows, row)
		}
	}
	held := map[int64]record.OutboxRow{}
	if len(rows) > 0 {
		found, err := tx.Query(ctx, `select id, kind, issue, next_at from outbox where id = any($1)`, rows)
		if err != nil {
			return fmt.Errorf("read the rows of the notices the core holds: %w", err)
		}
		listed, err := pgx.CollectRows(found, func(scanned pgx.CollectableRow) (record.OutboxRow, error) {
			var row record.OutboxRow
			err := scanned.Scan(&row.ID, &row.Kind, &row.Issue, &row.NextAt)
			return row, err
		})
		if err != nil {
			return fmt.Errorf("read the rows of the notices the core holds: %w", err)
		}
		for _, row := range listed {
			held[row.ID] = row
		}
	}
	gone := func(id string) bool {
		row, ok := outboxRowOfNotice(id)
		_, kept := held[row]
		return !ok || !kept
	}
	run.Raised = slices.DeleteFunc(run.Raised, gone)
	for id := range run.Ends {
		if gone(id) {
			delete(run.Ends, id)
		}
	}
	for id := range run.Keys {
		if gone(id) {
			delete(run.Keys, id)
		}
	}
	for id := range run.Launches {
		if gone(id) {
			delete(run.Launches, id)
		}
	}
	for id := range run.Attempts {
		if gone(id) {
			delete(run.Attempts, id)
		}
	}
	run.Owed = slices.DeleteFunc(run.Owed, func(f notice.Effect) bool {
		switch f.Kind {
		case notice.Start:
			return gone(f.ID) || !coreHolds(run.State, f.ID)
		case notice.Deliver, notice.Escalate:
			return gone(f.ID) || !current(run.State, f)
		default:
			return gone(f.ID)
		}
	})
	body, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("encode the project's notice core: %w", err)
	}
	if _, err := tx.Exec(ctx, `update core_obligation_tables set state = $3, now = $4 where core = $1 and project = $2`,
		noticeCoreName, r.dispatchProject, body, int64(run.State.Now)); err != nil {
		return fmt.Errorf("save the project's notice core: %w", err)
	}
	now := r.now().UTC()
	for _, f := range fresh {
		row, ok := outboxRowOfNotice(f.ID)
		if !ok {
			continue
		}
		if leased, kept := held[row]; kept && leased.NextAt.After(now) {
			if _, err := r.records.ExpediteOutbox(ctx, tx, leased, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// projectPaused says whether an open pause names the daemon's project (store's project_pauses, the
// pause the outbox's own rules read): no holder of the project is eligible while it stands, the
// controller included.
func (r *outbox) projectPaused(ctx context.Context, tx pgx.Tx) (bool, error) {
	var paused bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from project_pauses where project = $1 and ended_at is null)`,
		r.dispatchProject).Scan(&paused); err != nil {
		return false, fmt.Errorf("read the project's pause for the notice core: %w", err)
	}
	return paused, nil
}

// roleHolder is what the core is told of token's holder: its state as this daemon supervises the
// claim, and whether its issue is eligible. A claim that runs a session is running; a released
// claim, a tree root's architect its own exit suspended (supervise.Claim.ExitSuspended, which a
// delivery resumes by rule, claimWakeOf), a claim whose launch is under way, and an ended or absent
// claim whose start that brings it work is queued are startable; any other suspended claim, or one
// a decision in flight is stopping, is suspended; a failed or retired claim with no such start
// queued cannot be started; and a token with no claim and no start queued has no holder. An issue
// is eligible while it is recorded and in the workflow, its tree does not linger, and its project
// is not paused.
func (r *outbox) roleHolder(ctx context.Context, tx pgx.Tx, token claim.Token, paused bool) (notice.Holder, error) {
	key, ok := token.IssueKey()
	if !ok {
		return notice.Holder{}, nil
	}
	issue, err := r.records.Issue(ctx, tx, strings.ToUpper(key))
	if err != nil {
		return notice.Holder{}, fmt.Errorf("read the issue of %s: %w", token, err)
	}
	if issue == nil {
		return notice.Holder{}, nil
	}
	eligible := !paused && record.InWorkflow(*issue)
	if eligible {
		root := issue
		if issue.Tree != "" && issue.Tree != issue.Key {
			if root, err = r.records.Issue(ctx, tx, issue.Tree); err != nil {
				return notice.Holder{}, fmt.Errorf("read the tree of %s: %w", token, err)
			}
		}
		eligible = root != nil && !root.Lingers()
	}
	var state notice.HolderState
	held := r.supervisedClaim(token)
	var coming bool
	if held.State == "" || supervise.FailedOrRetired(held.State) {
		var recorded *record.RoleClaim
		coming, recorded, err = r.startQueued(ctx, tx, token, *issue)
		if err != nil {
			return notice.Holder{}, err
		}
		// The start commits a claim before deleting its row. A first claim read, followed by a
		// start-row read, can otherwise miss both facts exactly when the role starts.
		held = r.supervisedClaim(token)
		if recorded != nil && (held.State == "" || recorded.Launch > held.Generation) {
			switch recorded.State {
			case supervise.StateQueued, supervise.StateLaunching, supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
				coming = true
			}
		}
	}
	if !eligible && !paused && held.State != "" && !supervise.FailedOrRetired(held.State) {
		check, err := workflow.CheckWakeOf(ctx, r.records, tx, *issue, token, time.Time{})
		if err != nil {
			return notice.Holder{}, err
		}
		eligible = check != nil
		if !eligible {
			run, architect, err := workflow.RetroWakeOf(ctx, r.records, tx, *issue, token, r.now())
			if err != nil {
				return notice.Holder{}, err
			}
			eligible = run != 0 || architect
		}
	}
	switch {
	case held.State == "" || supervise.FailedOrRetired(held.State):
		switch {
		case coming:
			state = notice.Startable
		case held.State == "":
			state = notice.HolderNone
		default:
			state = notice.NotStartable
		}
	case held.Released(), held.ExitSuspended() && claim.IsTreeArchitect(held.Role, held.Issue, held.Tree):
		state = notice.Startable
	case held.Stopping, held.State == supervise.StateSuspended:
		state = notice.Suspended
	case runsNoticeSession(held):
		state = notice.Running
	default:
		state = notice.Startable
	}
	return notice.Holder{State: state, Eligible: eligible}, nil
}

func runsNoticeSession(claim supervise.ClaimView) bool {
	return !claim.Stopping && (claim.State == supervise.StateReady || claim.State == supervise.StateWorking || claim.State == supervise.StateIdle)
}

// startQueued reads the start rows and then the durable claim from the same RoleRun read.
func (r *outbox) startQueued(ctx context.Context, tx pgx.Tx, token claim.Token, issue record.Issue) (bool, *record.RoleClaim, error) {
	_, agent, ok := token.Cut()
	if !ok {
		return false, nil, nil
	}
	// A start whose payload names the exact claim may carry a different role than the
	// claim's slot (for example, role implementer and slot implementer-2). Do not infer
	// another claim's start by stripping the slot suffix. Like RoleRun, read rows before
	// the durable claim: the start commits that claim before removing its row.
	var namedStart bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'claim' = $2 and coalesce(payload->>'news', '') <> 'true'
			and payload->>'generation' = case when payload->>'role' = 'architect' then $4 else $3 end
	)`, issue.Key, string(token), strconv.FormatUint(issue.Generation, 10),
		strconv.FormatUint(issue.GenerationOf("start", claim.RoleArchitect), 10)).Scan(&namedStart); err != nil {
		return false, nil, fmt.Errorf("read the starts that name %s: %w", token, err)
	}
	run, err := r.records.RoleRun(ctx, tx, token, issue, claim.Role(agent))
	if err != nil {
		return false, nil, fmt.Errorf("read the starts of %s: %w", token, err)
	}
	recorded := run.Claim
	run.Claim = nil
	_, coming := workflow.ArchitectStartPending(issue, 0, run)
	return coming || namedStart, recorded, nil
}

// controllerHolder is what the core is told of the project's controller: no holder while no
// controller is registered, and running while one is. No executor starts the controller, so the
// core is never told it is startable: a registered controller whose session does not hold its role
// live is published to again on the row's backoff (escalate answers failed), and the core's bound
// there bounds how long a notice waits for it before it is written on its issue. The controller is
// eligible while its project is not paused: a person stops the controller by pausing its project.
func (r *outbox) controllerHolder(ctx context.Context, tx pgx.Tx, paused bool) (notice.Holder, error) {
	session, err := r.records.ControllerSession(ctx, tx, r.dispatchProject)
	if err != nil {
		return notice.Holder{}, fmt.Errorf("read the project's controller session: %w", err)
	}
	if session == "" {
		return notice.Holder{Eligible: !paused}, nil
	}
	return notice.Holder{State: notice.Running, Eligible: !paused}, nil
}

// escalate publishes notice n of row to the project's controller, on its role topic, under row's
// key, with the daemon's mark (markedNotice), once the session that holds the project's controller
// registration holds that role live: a publish to any other session reaches no controller, so it is
// answered as failed and goes again at the row's next attempt. It asks Envoy to keep the notice for
// keep, the part of Envoy's keep left at the controller (the core's KeepFor). The notice is
// recorded for the controller's read before the publish (store.RetainControllerNotice).
func (r *outbox) escalate(ctx context.Context, row record.OutboxRow, n record.Notice, keep time.Duration) notice.Outcome {
	role := claim.ControllerToken(r.project)
	if err := r.controllerHolds(ctx, row, role); err != nil {
		r.log.Info("outbox controller report has no live registered holder", "row", row.ID, "issue", row.Issue, "error", err)
		return notice.Outcome{Kind: notice.Failed}
	}
	class, ok := record.ControllerNoticeClass(n.Kind)
	if !ok {
		class = record.ClassEscalation
	}
	key := record.OutboxKey(row.ID)
	marked := markedNotice{Notice: n, Origin: noticeOrigin, Class: class, Key: key}
	encoded, err := json.Marshal(marked)
	if err != nil {
		r.log.Error("outbox notice to the controller not published: it does not encode", "row", row.ID, "issue", row.Issue, "error", err)
		return notice.Outcome{Kind: notice.Failed}
	}
	if err := store.RetainControllerNotice(ctx, r.pool, r.dispatchProject, row.ID, row.Issue, encoded, r.now()); err != nil {
		r.log.Warn("outbox notice to the controller not published: its record for the controller's read failed", "row", row.ID, "issue", row.Issue, "error", err)
		return notice.Outcome{Kind: notice.Failed}
	}
	delivery, err := r.publishKeptNotice(ctx, notify.RoleTopicPrefix+string(role), noticeSummary(n.Kind, row.Issue), marked, key, keep)
	outcome := noticeOutcome(delivery, err)
	switch outcome.Kind {
	case notice.Stored, notice.Held:
		r.log.Info("outbox notice published to the controller", "row", row.ID, "kind", n.Kind, "issue", row.Issue, "kept", outcome.Kind == notice.Held)
	default:
		r.log.Info("outbox notice to the controller not taken", "row", row.ID, "kind", n.Kind, "issue", row.Issue, "outcome", outcome.Kind, "why", outcome.Why, "error", err)
	}
	return outcome
}

// startTarget carries out the core's start of t: a released claim of a role, or of a controller
// this daemon launches, is woken. A role message's start takes the workflow's wake of a role
// message (roleMessageWake), the wake Envoy's report of a kept message takes, whose start row gives
// the role its task; every other start takes the outbox's own delivery wake (wakeForDelivery). A
// start that cannot be taken now, a release of the issue still standing among them, fails the
// attempt, and the start is carried out at the row's next one.
func (r *outbox) startTarget(ctx context.Context, t notice.Target, job noticeJob) error {
	if t.Controller() {
		return errors.New("the notice core cannot start a controller")
	}
	token := claim.Token(t.Role())
	if job.wakeKind == pods.WakeRoleMessage {
		return r.roleMessageWake(ctx, token, job.what)
	}
	_, turn, err := r.wakeForDelivery(ctx, token, job.what, job.wakeMark)
	if err == nil && !turn.IsZero() {
		return r.parkedWait(turn, fmt.Sprintf("%s waits for %s's reserved launch", job.what, token))
	}
	return err
}

func (r *outbox) noticeOnIssue(ctx context.Context, row record.OutboxRow, job noticeJob) error {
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
	err := route.Deliver(ctx, alertline.Alert{Project: r.dispatchProject, Kind: string(job.escalation.Kind), Issue: row.Issue,
		Role: string(job.escalation.Role), Key: noticeID(cmp.Or(job.origin, row.ID)), Text: alertText(job.escalation), OncePerNotice: true})
	if errors.Is(err, alertline.ErrNoTopic) {
		return nil // The configured fallback was the alert line, which Deliver already wrote.
	}
	return err
}
