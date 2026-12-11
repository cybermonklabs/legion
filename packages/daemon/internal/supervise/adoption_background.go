package supervise

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// AdoptionBackgroundHold identifies a live launch holding adoption or a start at the branch.
// Since is the stored activity report's time, or the last turn's end when AwaitingReport is true.
// RetryAt is when an AwaitingReport hold lapses: that turn's end plus the grace for its report.
// Nothing need tell the waiting claim of that moment, so its machine decides the hold again then
// (TimerAdoptionRetry). A report of running work has no such moment, and its RetryAt is zero.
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
}

// adoptionTurnHold counts from a delivery's first turn hold, across turns and holders. No stored
// fact dates that first hold, so a daemon restart starts its clock again. An in-process rebuild
// keeps it. A new delivery starts a new wait, and a notice never releases the hold.
type adoptionTurnHold struct {
	delivery string
	since    time.Time
	warned   bool
}

const adoptionOutstandingTurnLog = "supervise: the agent is in a turn the daemon has not seen start, for an earlier prompt of this phase task; nothing is adopted, started at the branch or sent, and that prompt's result settles the task"

// adoptionHeld protects the shared working copy from other claims' sends and turns, from
// background jobs, and from the receiving agent's turn, before a phase task adopts it or starts it
// at the issue's branch (sendPending asks it of a task that adopts or still owes its start). Check
// other claims before the slower reads and again after them, so they do not widen the gap between
// the check and the send. A hold behind another claim's turn or send, or behind a claim's
// background work, is timed, and told to the issue's architect past issueHoldTold
// (heldBehindIssue), and both also use AdoptionBackgroundLimit. The receiving agent's own turn is
// no hold of the task behind anyone, since it records the claim working (recordAgentTurn).
func (m *Machine) adoptionHeld(ctx context.Context, conn runtime.Conn, delivery Delivery, asked bool) (bool, error) {
	if held, err := m.adoptionHeldByTurn(ctx, delivery); held || err != nil {
		return held, err
	}
	hold, err := m.issueBackgroundWork(ctx)
	if err != nil {
		return false, err
	}
	if hold.Holder != "" {
		m.heldBehindIssue(delivery, hold.Holder, IssueHoldBackground)
		return true, m.noteAdoptionBackgroundHold(ctx, delivery, hold)
	}
	m.adoptionBackgroundHold = adoptionBackgroundHold{}
	m.disarm(TimerAdoptionRetry)
	if !asked {
		if streaming, _ := m.streaming(ctx, conn); streaming {
			line := "supervise: the agent is in a turn the daemon has not seen start; its phase task waits for that turn's end rather than adopt or start the working copy under it"
			if m.awaitsResult() {
				line = adoptionOutstandingTurnLog
			}
			return true, m.recordAgentTurn(ctx, line)
		}
	}
	return m.adoptionHeldByTurn(ctx, delivery)
}

// adoptionHeldByTurn names the other claim whose turn or send keeps the task from adopting the
// working copy or starting it at the branch, and reports holds at both notice limits.
func (m *Machine) adoptionHeldByTurn(ctx context.Context, delivery Delivery) (bool, error) {
	other, inTurn := m.issueInTurn()
	if !inTurn {
		return false, nil
	}
	m.log.Info("supervise: a claim of this issue is in a turn; the phase task waits rather than adopt or start the working copy they share",
		"delivery", delivery.ID, "issue", m.claim.Issue, "inTurn", other)
	m.heldBehindIssue(delivery, other, IssueHoldTurn)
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
	m.log.Warn("supervise: a claim's turn or send still holds the phase task past worker_background_hours; it still waits rather than adopt or start the working copy",
		"delivery", delivery.ID, "issue", m.claim.Issue, "inTurn", other, "age", age, "notice", outcome)
	return true, nil
}

// issueBackgroundWork bounds the whole report scan. A read error prevents adoption and a start at the branch.
func (m *Machine) issueBackgroundWork(ctx context.Context) (AdoptionBackgroundHold, error) {
	if m.deps.IssueBackgroundWork == nil || m.claim.Issue == "" {
		return AdoptionBackgroundHold{}, nil
	}
	reading, cancel := context.WithTimeout(ctx, m.deps.claimWrite())
	defer cancel()
	hold, err := m.deps.IssueBackgroundWork(reading, m.claim.Issue)
	if err != nil {
		return AdoptionBackgroundHold{}, fmt.Errorf("read background activity of %s before %s adopts or starts the working copy: %w", m.claim.Issue, m.claim.Token, err)
	}
	return hold, nil
}

func (m *Machine) noteAdoptionBackgroundHold(ctx context.Context, p Delivery, activity AdoptionBackgroundHold) error {
	reason := "background work reported running"
	if activity.AwaitingReport {
		reason = "waiting for activity after a turn"
	}
	hold := &m.adoptionBackgroundHold
	if hold.delivery != p.ID || hold.holder != activity.Holder ||
		hold.holderGeneration != activity.HolderGeneration || hold.awaitingReport != activity.AwaitingReport {
		*hold = adoptionBackgroundHold{delivery: p.ID, holder: activity.Holder,
			holderGeneration: activity.HolderGeneration, awaitingReport: activity.AwaitingReport}
		m.log.Info("supervise: a claim of this issue holds on background activity; the phase task waits rather than adopt or start the working copy they share",
			"delivery", p.ID, "issue", m.claim.Issue, "background", activity.Holder, "kinds", activity.Kinds, "reason", reason)
	}
	m.armAdoptionRetry(p.ID, activity)
	limit, age := m.deps.AdoptionBackgroundLimit, m.deps.Clock.Now().Sub(activity.Since)
	if activity.AwaitingReport || hold.warnedSince.Equal(activity.Since) || activity.Since.IsZero() || limit <= 0 || age < limit {
		return nil
	}
	outcome, err := m.reportAdoptionStall(ctx, AdoptionBackgroundStall{
		AdoptionBackgroundHold: activity, DeliveryID: p.ID, Phase: p.Phase, Age: age,
	})
	if err != nil {
		return err
	}
	hold.warnedSince = activity.Since
	m.log.Warn("supervise: background activity still holds the phase task past worker_background_hours; it still waits rather than adopt or start the working copy",
		"delivery", p.ID, "issue", m.claim.Issue, "background", activity.Holder, "reason", reason, "age", age, "notice", outcome)
	return nil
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
			return "", fmt.Errorf("report the adoption or branch-start hold for %s: %w", stall.DeliveryID, err)
		}
		if written {
			outcome = "queued for architect"
		}
	}
	return outcome, nil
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
// (armAdoptionRetry): the hold of the phase task, which adopts the working copy or still owes its
// start at the issue's branch, is decided again, as a turn's end elsewhere on the issue decides it
// (issueTurnEnded). Nothing tells the waiting claim of the report itself, so a report that came
// within the grace and says nothing runs lets the task go here too, and one that says work runs
// holds it with no deadline. Before it adopts or starts, the task still asks the agent whether it
// is in a turn of its own, which records the claim working instead (adoptionHeld,
// recordAgentTurn).
func adoptionRetryDue(m *Machine, ctx context.Context, _ Event) error { return m.sendPending(ctx) }
