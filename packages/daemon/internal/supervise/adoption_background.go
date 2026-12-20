package supervise

import (
	"context"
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

const adoptionOutstandingTurnLog = "supervise: the agent is in a turn the daemon has not seen start, for an earlier prompt of this phase task; nothing is adopted or sent, and that prompt's result settles the task"

// AdoptionCopy is the adoption a phase task's send would make: the working copy it adopts, by its
// issue and its branch (Delivery.BranchOf), and the claim that adopts it. The roles of an issue
// share a working copy where their tasks name one branch, and each task of a plan of several
// works one of its own, so what holds an adoption is a turn, a send or background work that may
// be in that copy (Deps.IssueInTurn, Deps.IssueBackgroundWork).
type AdoptionCopy struct {
	Issue  string
	Branch string
	Claim  claim.Token
}

// phaseCopy is the working copy a prompt of d puts the agent to work in, by its branch
// (BranchOf), and whether d names one: a phase task does, and its send adopts that copy first
// (adopts); the agent takes any other prompt where it already works.
func (d Delivery) phaseCopy(issue string) (string, bool) {
	if d.Phase == "" {
		return "", false
	}
	return d.BranchOf(issue), true
}

// MayWorkIn is whether the claim's agent may work in the working copy whose branch is branch:
// the copy it works in (AgentCopy), or any copy of its issue where its machine does not know
// which.
func (v ClaimView) MayWorkIn(branch string) bool {
	return v.AgentCopy == "" || v.AgentCopy == branch
}

// JobsMayRunIn is whether a job of the claim's agent may run in the working copy whose branch is
// branch: any copy the agent may work in now (MayWorkIn), or one whose phase task it took earlier
// in the launch it runs (WorkedCopies). A job goes on in the copy its turn started it in after the
// agent moves to another copy, so that copy stays one its jobs may run in until the launch ends.
func (v ClaimView) JobsMayRunIn(branch string) bool {
	return v.MayWorkIn(branch) || slices.Contains(v.WorkedCopies, branch)
}

// TurnIn is whether the claim holds the working copy whose branch is branch against another
// claim's adoption of it (Deps.IssueInTurn): its lease covers that copy (heldCopies).
func (v ClaimView) TurnIn(branch string) bool {
	all, copies := v.heldCopies()
	return all || slices.Contains(copies, branch)
}

// heldCopies is every working copy the claim holds against another claim's adoption: all of its
// issue's copies, or the ones named. It is the claim's lease (CopyLease): each copy its agent may
// be in from the moment the daemon decided to send into one, or saw a turn it did not send begin,
// until a fact ends the lease; and all of them where the agent's placement was unknown during it.
func (v ClaimView) heldCopies() (all bool, copies []string) {
	l := v.CopyLease
	if !l.Held() {
		return false, nil
	}
	return l.Unplaced, l.Copies
}

// releases is whether v, the claim as a decision leaves it, holds less than prev, the claim as the
// decision before published it (heldCopies): a copy prev held and v does not is let go, and a task
// another claim of the issue held for it may go now (Deps.HoldReleased).
func (v ClaimView) releases(prev ClaimView) bool {
	all, copies := v.heldCopies()
	if all {
		return false
	}
	prevAll, prevCopies := prev.heldCopies()
	if prevAll {
		return true
	}
	for _, at := range prevCopies {
		if !slices.Contains(copies, at) {
			return true
		}
	}
	return false
}

// AdoptionTurn reads this machine's published turn/send hold without copying its claim or
// waiting for its decision. Only another claim of the issue may hold the adoption this way.
func (m *Machine) AdoptionTurn(adoption AdoptionCopy) (claim.Token, bool) {
	v := m.view.Load().ClaimView
	if v.Issue != adoption.Issue || v.Token == adoption.Claim || !v.TurnIn(adoption.Branch) {
		return "", false
	}
	return v.Token, true
}

// AdoptionClaim reads the published claim whose background work may hold adoption, sharing its
// slices and maps as Published does. It takes the claim and its copies from one snapshot, copies
// neither, and never waits for a decision. Another claim of the issue holds where a job of its may
// run in the adopted copy (JobsMayRunIn).
//
// The adopting claim's own work never holds its own task, whatever copy the task adopts: its jobs
// are its own agent's, and that agent is the one the task goes to. Held behind them, the task would
// wait with no end while the agent keeps a job of its own running, such as a watcher that starts
// its next turn each time it reports. A task that moves the agent to another copy leaves the copy
// it worked in among its WorkedCopies, so a job of its still running there holds other claims'
// adoption of that copy, which is what counting the claim's own work would protect.
func (m *Machine) AdoptionClaim(adoption AdoptionCopy) (Claim, bool) {
	v := m.view.Load().ClaimView
	return v.Claim, v.Issue == adoption.Issue && v.Token != adoption.Claim && v.JobsMayRunIn(adoption.Branch)
}

// adoptionHeld protects the working copy delivery adopts from other claims' sends and turns in
// it, from background jobs that may run in it, and from the receiving agent's turn. Check other
// claims before the slower reads and again after them, so they do not widen the gap between the
// check and the send. The last check is the start of the claim's lease on the copy (CopyLease):
// where nothing holds the copy, the daemon reserves it for this claim in the same step
// (Deps.ReserveCopy), and the claim's lease covers it from here, so no other claim's last check
// reads it free before this claim's decision has published the lease (unlock, Deps.ReleaseCopy).
//
// An agent that answers it is in no prompt has started no prompt of the lease's that it may still
// run (inNoPrompt); one that says it is streaming is in a turn this daemon has not seen begin.
func (m *Machine) adoptionHeld(ctx context.Context, conn runtime.Conn, delivery Delivery, asked bool) (bool, error) {
	adoption := AdoptionCopy{Issue: m.claim.Issue, Branch: delivery.BranchOf(m.claim.Issue), Claim: m.claim.Token}
	if held, err := m.adoptionHeldByTurn(ctx, delivery, adoption, false); held || err != nil {
		return held, err
	}
	hold, err := m.issueBackgroundWork(ctx, adoption)
	if err != nil {
		return false, err
	}
	if hold.Holder != "" {
		return true, m.noteAdoptionBackgroundHold(ctx, delivery, hold)
	}
	m.adoptionBackgroundHold = adoptionBackgroundHold{}
	m.disarm(TimerAdoptionRetry)
	if !asked {
		streaming, answered := m.streaming(ctx, conn)
		if streaming {
			line := "supervise: the agent is in a turn the daemon has not seen start; its phase task waits for that turn's end rather than adopt the working copy under it"
			if m.awaitsResult() {
				line = adoptionOutstandingTurnLog
			}
			return true, m.recordAgentTurn(ctx, line)
		}
		if answered {
			m.inNoPrompt()
		}
	}
	held, err := m.adoptionHeldByTurn(ctx, delivery, adoption, true)
	if err == nil && !held {
		m.growLease(adoption.Branch)
	}
	return held, err
}

// adoptionHeldByTurn names the other claim whose turn or send in the adopted working copy
// prevents adoption, if any; last is the check right before the send, which reserves the copy
// where nothing holds it (Deps.ReserveCopy). A hold that outlasts worker_background_hours, counted
// from the delivery's first turn hold (adoptionTurnHold), is reported once (reportAdoptionStall),
// and the task still waits.
func (m *Machine) adoptionHeldByTurn(ctx context.Context, delivery Delivery, adoption AdoptionCopy, last bool) (bool, error) {
	other, inTurn := m.issueInTurn(adoption, last)
	if !inTurn {
		return false, nil
	}
	m.log.Info("supervise: a claim of this issue is in a turn; the phase task waits rather than adopt the working copy they share",
		"delivery", delivery.ID, "issue", adoption.Issue, "branch", adoption.Branch, "inTurn", other)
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
		"delivery", delivery.ID, "issue", adoption.Issue, "branch", adoption.Branch, "inTurn", other, "age", age, "notice", outcome)
	return true, nil
}

// issueBackgroundWork bounds the whole report scan. A read error prevents adoption.
func (m *Machine) issueBackgroundWork(ctx context.Context, adoption AdoptionCopy) (AdoptionBackgroundHold, error) {
	if m.deps.IssueBackgroundWork == nil || adoption.Issue == "" {
		return AdoptionBackgroundHold{}, nil
	}
	reading, cancel := context.WithTimeout(ctx, m.deps.claimWrite())
	defer cancel()
	hold, err := m.deps.IssueBackgroundWork(reading, adoption)
	if err != nil {
		return AdoptionBackgroundHold{}, fmt.Errorf("read background activity of %s before %s adopts the working copy: %w", adoption.Issue, adoption.Claim, err)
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
		m.log.Info("supervise: a claim of this issue holds on background activity; the phase task waits rather than adopt the working copy they share",
			"delivery", p.ID, "issue", m.claim.Issue, "branch", p.BranchOf(m.claim.Issue), "background", activity.Holder, "kinds", activity.Kinds, "reason", reason)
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
	m.log.Warn("supervise: background activity still holds the phase task past worker_background_hours; it still waits rather than adopt the working copy",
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
			return "", fmt.Errorf("report the adoption hold for %s: %w", stall.DeliveryID, err)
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
// (armAdoptionRetry): the held phase task's adoption is decided again, as a turn's end elsewhere
// on the issue decides it (issueTurnEnded). Nothing tells the waiting claim of the report itself,
// so a report that came within the grace and says nothing runs lets the task go here too, and
// one that says work runs holds it with no deadline. Before it adopts, the task still asks the
// agent whether it is in a turn of its own, which records the claim working instead
// (adoptionHeld, recordAgentTurn).
func adoptionRetryDue(m *Machine, ctx context.Context, _ Event) error { return m.sendPending(ctx) }
