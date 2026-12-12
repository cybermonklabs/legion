package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// AdoptionBackgroundHold identifies a live launch holding adoption. Since is the stored
// activity report's time, or the last turn's end when AwaitingReport is true. RetryAt is when an
// AwaitingReport hold lapses: that turn's end plus the grace the daemon gives the turn's report.
// Nothing need tell the waiting claim of that moment, so its machine decides the adoption again
// then (TimerAdoptionRetry). A report of running work has no such moment, and its RetryAt is zero.
type AdoptionBackgroundHold struct {
	Holder           claim.Token
	HolderGeneration uint64
	Kinds            []string
	Since            time.Time
	AwaitingReport   bool
	RetryAt          time.Time
}

type AdoptionBackgroundStall struct {
	AdoptionBackgroundHold
	DeliveryID string
	Phase      phase.Phase
	Age        time.Duration
	// Turn distinguishes a live turn or send from reported background work. Since is then the
	// delivery's first turn hold in this daemon, not a stored activity report's time.
	Turn bool
}

// BackgroundHoldNotice names the recorded episode the holder's worker is told of. Self says
// that the held task belongs to that same claim.
type BackgroundHoldNotice struct {
	DeliveryID       string
	Phase            phase.Phase
	Holder           claim.Token
	HolderGeneration uint64
	Kinds            []string
	Since            time.Time
	Episode          string
	Self             bool
}

// ErrHoldNoticeRefused says the notice names another project's issue. Retrying cannot queue it.
var ErrHoldNoticeRefused = errors.New("the background hold notice names another project's issue")

type backgroundLaunch struct {
	generation uint64
	counted    bool
}

func backgroundLaunchOf(c *Claim) backgroundLaunch {
	return backgroundLaunch{generation: c.Generation, counted: c.CountsForBackground()}
}

// adoptionBackgroundHold deduplicates logs, notices and grace timers while the same holder and
// cause stand. A restored machine reads the same background age from the store.
// retryAt is the grace deadline TimerAdoptionRetry was last armed for (armAdoptionRetry).
type adoptionBackgroundHold struct {
	delivery         string
	holder           claim.Token
	holderGeneration uint64
	awaitingReport   bool
	warnedSince      time.Time
	retryAt          time.Time
	noticeEpisode    string
	noticeErrors     map[string]bool
	noticeRefused    bool
}

// adoptionTurnHold counts from a delivery's first turn hold, across turns and holders. No stored
// fact dates that first hold, so a daemon restart starts its clock again. An in-process rebuild
// keeps it. A new delivery starts a new wait, and a notice never releases the hold.
type adoptionTurnHold struct {
	delivery string
	since    time.Time
	warned   bool
}

const adoptionOutstandingTurnLog = "supervise: the agent is in a turn the daemon has not seen start, for an earlier prompt of this phase task; nothing is adopted or sent, and that prompt's result settles the task"

// backgroundHoldNoticeQueuedLog is the Info line of a holder's notice queued now, once for each
// episode of a hold (refreshBackgroundHold).
const backgroundHoldNoticeQueuedLog = "supervise: queued a notice to the claim whose background work holds this phase task"

// adoptionHeld protects the shared working copy from other claims' sends and turns, from
// background jobs, and from the receiving agent's turn. Check other claims before the slower
// reads and again after them, so they do not widen the gap between the check and the send.
func (m *Machine) adoptionHeld(ctx context.Context, conn runtime.Conn, delivery Delivery, asked bool) (bool, error) {
	if held, err := m.adoptionHeldByTurn(ctx, delivery); held || err != nil {
		return held, err
	}
	hold, err := m.noteAdoptionBackgroundHold(ctx, delivery)
	if err != nil {
		return false, err
	}
	if hold.Holder != "" {
		return true, nil
	}
	m.adoptionBackgroundHold = adoptionBackgroundHold{}
	m.disarm(TimerAdoptionRetry)
	if !asked {
		if streaming, _ := m.streaming(ctx, conn); streaming {
			line := "supervise: the agent is in a turn the daemon has not seen start; its phase task waits for that turn's end rather than adopt the working copy under it"
			if m.awaitsResult() {
				line = adoptionOutstandingTurnLog
			}
			return true, m.recordAgentTurn(ctx, line)
		}
	}
	return m.adoptionHeldByTurn(ctx, delivery)
}

func (m *Machine) adoptionHeldByTurn(ctx context.Context, delivery Delivery) (bool, error) {
	other, inTurn := m.issueInTurn()
	if !inTurn {
		return false, nil
	}
	m.log.Info("supervise: a claim of this issue is in a turn; the phase task waits rather than adopt the working copy they share",
		"delivery", delivery.ID, "issue", m.claim.Issue, "inTurn", other)
	now := m.deps.Clock.Now()
	hold := &m.adoptionTurnHold
	if hold.delivery != delivery.ID || hold.since.IsZero() {
		*hold = adoptionTurnHold{delivery: delivery.ID, since: now}
	}
	limit, age := m.deps.AdoptionBackgroundLimit, now.Sub(hold.since)
	if hold.warned || limit <= 0 || age < limit {
		return true, nil
	}
	outcome, err := m.reportAdoptionStall(ctx, AdoptionBackgroundStall{
		AdoptionBackgroundHold: AdoptionBackgroundHold{Holder: other, Since: hold.since},
		DeliveryID:             delivery.ID, Phase: delivery.Phase, Age: age, Turn: true,
	})
	if err != nil {
		return true, err
	}
	hold.warned = true
	m.log.Warn("supervise: a claim's turn or send still holds the phase task past worker_background_hours; it still waits rather than adopt the working copy",
		"delivery", delivery.ID, "issue", m.claim.Issue, "inTurn", other, "age", age, "notice", outcome)
	return true, nil
}

// issueBackgroundWork bounds the whole report scan. A read error prevents adoption.
func (m *Machine) issueBackgroundWork(ctx context.Context) (AdoptionBackgroundHold, error) {
	if m.deps.IssueBackgroundWork == nil || m.claim.Issue == "" {
		return AdoptionBackgroundHold{}, nil
	}
	reading, cancel := context.WithTimeout(ctx, m.deps.claimWrite())
	defer cancel()
	var recorded claim.Token
	if p := m.claim.Pending; p != nil && p.BackgroundHold != nil {
		recorded = p.BackgroundHold.Holder
	}
	hold, err := m.deps.IssueBackgroundWork(reading, m.claim.Issue, recorded)
	if err != nil {
		return AdoptionBackgroundHold{}, fmt.Errorf("read background activity of %s before %s adopts the working copy: %w", m.claim.Issue, m.claim.Token, err)
	}
	return hold, nil
}

func (m *Machine) noteAdoptionBackgroundHold(ctx context.Context, p Delivery) (AdoptionBackgroundHold, error) {
	activity, err := m.refreshBackgroundHold(ctx)
	if err != nil || activity.Holder == "" {
		return activity, err
	}
	reason := "background work reported running"
	if activity.AwaitingReport {
		reason = "waiting for activity after a turn"
	}
	hold := &m.adoptionBackgroundHold
	if hold.delivery != p.ID || hold.holder != activity.Holder ||
		hold.holderGeneration != activity.HolderGeneration || hold.awaitingReport != activity.AwaitingReport {
		*hold = adoptionBackgroundHold{delivery: p.ID, holder: activity.Holder,
			holderGeneration: activity.HolderGeneration, awaitingReport: activity.AwaitingReport,
			noticeEpisode: hold.noticeEpisode, noticeErrors: hold.noticeErrors, noticeRefused: hold.noticeRefused}
		m.log.Info("supervise: a claim of this issue holds on background activity; the phase task waits rather than adopt the working copy they share",
			"delivery", p.ID, "issue", m.claim.Issue, "background", activity.Holder, "kinds", activity.Kinds, "reason", reason)
	}
	m.armAdoptionRetry(p.ID, activity)
	limit, age := m.deps.AdoptionBackgroundLimit, m.deps.Clock.Now().Sub(activity.Since)
	if activity.AwaitingReport || hold.warnedSince.Equal(activity.Since) || activity.Since.IsZero() || limit <= 0 || age < limit {
		return activity, nil
	}
	outcome, err := m.reportAdoptionStall(ctx, AdoptionBackgroundStall{
		AdoptionBackgroundHold: activity, DeliveryID: p.ID, Phase: p.Phase, Age: age,
	})
	if err != nil {
		return activity, err
	}
	hold.warnedSince = activity.Since
	m.log.Warn("supervise: background activity still holds the phase task past worker_background_hours; it still waits rather than adopt the working copy",
		"delivery", p.ID, "issue", m.claim.Issue, "background", activity.Holder, "reason", reason, "age", age, "notice", outcome)
	return activity, nil
}

// reportAdoptionStall uses the same bounded notice path for turn and background holds. Its caller
// marks a successful decision, including an already queued notice, but keeps a failed write retryable.
func (m *Machine) reportAdoptionStall(ctx context.Context, stall AdoptionBackgroundStall) (string, error) {
	outcome := "not written"
	if tell := m.deps.AdoptionBackgroundStalled; tell != nil {
		writing, cancel := m.bounded(ctx)
		defer cancel()
		written, err := tell(writing, m.claim, stall)
		if err != nil {
			return "", fmt.Errorf("report the adoption hold for %s: %w", stall.DeliveryID, err)
		}
		if written {
			outcome = "queued for architect"
		}
	}
	return outcome, nil
}

// refreshBackgroundHold reconciles the pending task with the current background report. Each
// new record is published before reading again, so a concurrent clear and this write cannot
// both miss each other, including when the reread finds a different holder, launch or kinds.
// Replacements share one claim-write deadline; if reports keep changing until it ends, the
// error leaves the last record and an owed retry rather than holding mu indefinitely.
// Every pointer installed here is immutable once published.
func (m *Machine) refreshBackgroundHold(ctx context.Context) (AdoptionBackgroundHold, error) {
	p := m.claim.Pending
	if p == nil {
		m.holdReadOwed = false
		return AdoptionBackgroundHold{}, nil
	}
	activity, err := m.issueBackgroundWork(ctx)
	if err != nil {
		m.holdReadOwed = p.BackgroundHold != nil
		return activity, err
	}
	reconciling := ctx
	var cancel context.CancelFunc
	for {
		if err := reconciling.Err(); err != nil {
			m.holdReadOwed = p.BackgroundHold != nil
			return activity, fmt.Errorf("reconcile the background hold for %s: %w", p.ID, err)
		}
		prior := p.BackgroundHold
		if activity.Holder == "" || activity.AwaitingReport {
			if prior != nil {
				p.BackgroundHold = nil
				if err := m.putPending(reconciling); err != nil {
					// Keep a record for the retry timer to find. The failed clear has not
					// ended the stored hold, and the next read must decide it again.
					p.BackgroundHold = prior
					m.holdReadOwed = true
					return activity, err
				}
			}
			m.holdReadOwed = false
			return activity, nil
		}
		// Only the three known kinds can enter the set. Keep its comparison storage on
		// the stack; an owned slice is needed only for a newly stored episode.
		var known [3]string
		kinds := known[:0]
		for _, kind := range activity.Kinds {
			if claim.KnownBackgroundWorkKind(kind) && !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
		slices.Sort(kinds)
		opened := prior == nil || prior.Holder != activity.Holder ||
			prior.HolderGeneration != activity.HolderGeneration || !slices.Equal(prior.Kinds, kinds)
		if opened {
			p.BackgroundHold = &BackgroundHold{Holder: activity.Holder, HolderGeneration: activity.HolderGeneration,
				Kinds: append([]string(nil), kinds...), Since: activity.Since, Episode: newBackgroundHoldEpisode()}
		}
		if !opened && !m.unsaved {
			break
		}
		if cancel == nil {
			reconciling, cancel = context.WithTimeout(ctx, m.deps.claimWrite())
			defer cancel()
		}
		if err := m.putPending(reconciling); err != nil {
			m.holdReadOwed = true
			return activity, err
		}
		if m.refusal != nil {
			break
		}
		m.publish()
		activity, err = m.issueBackgroundWork(reconciling)
		if err != nil {
			m.holdReadOwed = true
			return activity, err
		}
	}
	m.holdReadOwed = false
	record := p.BackgroundHold
	tell := m.deps.BackgroundHoldNotice
	if record.NoticeQueued || tell == nil {
		return activity, nil
	}
	cache := &m.adoptionBackgroundHold
	if cache.noticeEpisode != record.Episode {
		cache.noticeEpisode, cache.noticeErrors, cache.noticeRefused = record.Episode, nil, false
	}
	if cache.noticeRefused {
		return activity, nil
	}
	writing, cancelNotice := m.bounded(ctx)
	queued, written, err := tell(writing, m.current(), BackgroundHoldNotice{
		DeliveryID: p.ID, Phase: p.Phase, Holder: record.Holder, HolderGeneration: record.HolderGeneration,
		Kinds: record.Kinds, Since: record.Since, Episode: record.Episode, Self: record.Holder == m.claim.Token,
	})
	cancelNotice()
	if err != nil {
		if cache.noticeErrors == nil {
			cache.noticeErrors = map[string]bool{}
		}
		if text := err.Error(); !cache.noticeErrors[text] {
			cache.noticeErrors[text] = true
			m.log.Warn("supervise: could not queue the background hold notice", "delivery", p.ID,
				"issue", m.claim.Issue, "holder", record.Holder, "episode", record.Episode, "error", err)
		}
		cache.noticeRefused = errors.Is(err, ErrHoldNoticeRefused)
		m.holdReadOwed = !cache.noticeRefused
		return activity, nil
	}
	if written {
		m.log.Info(backgroundHoldNoticeQueuedLog,
			"delivery", p.ID, "issue", m.claim.Issue, "holder", record.Holder, "kinds", record.Kinds,
			"since", record.Since, "episode", record.Episode)
	}
	if queued {
		next := *record
		next.NoticeQueued = true
		p.BackgroundHold = &next
		err = m.putPending(ctx)
	}
	m.holdReadOwed = !queued || err != nil
	return activity, err
}

// armHoldReread runs after refusal settlement and any let-go's disarmAll. A timer from an
// earlier generation cannot satisfy this generation's retry, even if its stale entry remains.
func (m *Machine) armHoldReread() {
	if p := m.claim.Pending; p == nil || p.BackgroundHold == nil {
		m.holdReadOwed = false
	}
	if !m.holdReadOwed || m.rereadOwed != "" {
		return
	}
	if a, armed := m.timers[TimerHoldReread]; armed && a.generation == m.claim.Generation {
		return
	}
	at, waits := m.writesWait()
	if !waits {
		at = m.deps.Clock.Now().Add(m.deps.Timeouts.Probe)
	}
	m.armAt(TimerHoldReread, at, "")
}

func holdRereadDue(m *Machine, ctx context.Context, _ Event) error {
	if p := m.claim.Pending; p == nil || p.BackgroundHold == nil {
		m.holdReadOwed = false
		return nil
	}
	if _, err := m.refreshBackgroundHold(ctx); err != nil {
		return err
	}
	if m.claim.State == StateReady || m.claim.State == StateIdle {
		return m.sendPending(ctx)
	}
	return nil
}

// backgroundHoldCleared is BackgroundHoldCleared's row, in every state. Where the pending task's
// record names the event's holder and launch, the hold is read again (readHoldAgain), and a claim
// in a state that sends then sends through sendPending's gates: a project pause, another claim's
// turn, an update round or a send in flight still holds the task, so the read need not send. A
// record of another holder or launch, a task with no record and a claim with no task change
// nothing: the event says nothing of a hold they hold.
func backgroundHoldCleared(m *Machine, ctx context.Context, ev Event) error {
	cleared := ev.(BackgroundHoldCleared)
	p := m.claim.Pending
	if p == nil || p.BackgroundHold == nil || p.BackgroundHold.Holder != cleared.Holder ||
		p.BackgroundHold.HolderGeneration != cleared.HolderGeneration {
		return nil
	}
	if read, err := m.readHoldAgain(ctx); err != nil || !read {
		return err
	}
	if m.claim.State == StateReady || m.claim.State == StateIdle {
		return m.sendPending(ctx)
	}
	return nil
}

// readHoldAgain reads the pending task's recorded hold again (refreshBackgroundHold) and answers
// whether that step finished. A record write the window after a refused claim write held back
// (errWritesWait) is no failure: the step kept the hold read owed, unlock arms TimerHoldReread for
// the window's end (armHoldReread), and the step runs again there, where its write lands; a send
// before then would only meet the record the window kept. A task with no record reads nothing.
func (m *Machine) readHoldAgain(ctx context.Context) (bool, error) {
	if p := m.claim.Pending; p == nil || p.BackgroundHold == nil {
		return false, nil
	}
	if _, err := m.refreshBackgroundHold(ctx); err != nil {
		if errors.Is(err, errWritesWait) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// armAdoptionRetry arms TimerAdoptionRetry, on the held task's delivery, at the grace deadline of
// a hold that awaits a turn's report (AdoptionBackgroundHold.RetryAt). The hold lapses there, and
// nothing else need come then: the activity route wakes no claim, the holding claim's agent may
// send nothing more, and the sweep can be a minute away. A report of running work has no deadline,
// so it arms nothing, and the timer an earlier hold armed is disarmed. One deadline is armed once.
// A decision that reads it again while its timer is armed keeps that timer. One that reads it
// again at or after it arms nothing more, since that timer has fired, and the next trigger
// decides. A deadline still ahead whose timer is gone, as a rebuild disarms every timer, is armed
// again.
func (m *Machine) armAdoptionRetry(delivery string, activity AdoptionBackgroundHold) {
	hold := &m.adoptionBackgroundHold
	if !activity.AwaitingReport || activity.RetryAt.IsZero() {
		hold.retryAt = time.Time{}
		m.disarm(TimerAdoptionRetry)
		return
	}
	if hold.retryAt.Equal(activity.RetryAt) {
		if _, armed := m.timers[TimerAdoptionRetry]; armed || !m.deps.Clock.Now().Before(activity.RetryAt) {
			return
		}
	}
	hold.retryAt = activity.RetryAt
	m.armAt(TimerAdoptionRetry, activity.RetryAt, delivery)
}

// adoptionRetryDue is the grace deadline of a hold that awaited a turn's report
// (armAdoptionRetry): the held phase task's adoption is decided again, as a turn's end elsewhere
// on the issue decides it (issueTurnEnded). Nothing tells the waiting claim of the report itself,
// so a report that came within the grace and says nothing runs lets the task go here too, and
// one that says work runs holds it with no deadline. Before it adopts, the task still asks the
// agent whether it is in a turn of its own, which records the claim working instead
// (adoptionHeld, recordAgentTurn).
func adoptionRetryDue(m *Machine, ctx context.Context, _ Event) error { return m.sendPending(ctx) }
