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

// AdoptionBackgroundHold identifies a live launch holding adoption. Since is when the holder's
// session first reported its background work running, in the stretch of reports that have each
// said it runs since (ActivityReport.BackgroundSince), so a session that reports at the end of
// every turn does not move it; it is the last turn's end when AwaitingReport is true. RetryAt is
// when an AwaitingReport hold lapses: that turn's end plus the grace the daemon gives the turn's
// report. Nothing need tell the waiting claim of that moment, so its machine decides the adoption
// again then (TimerAdoptionRetry). A report of running work has no such moment, and its RetryAt
// is zero.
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
	run      uint64
	since    time.Time
	warned   bool
	waiting  bool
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
	// Repository is the repository the adopting claim's process works, as its launch recorded it
	// (Claim.WorkingRepository), "" where it recorded none. A send reads it once, under the
	// machine's lock, and hands the same value to its take and its release (Deps.TakeAdoption,
	// Deps.ReleaseAdoption), so a let-go during the adoption, which clears the record, cannot
	// make the release name another clone than the take did.
	Repository string
}

// waitingAdoption is published only while the delivery and the launch that waited still hold.
func (m *Machine) waitingAdoption() (AdoptionCopy, time.Time) {
	c, hold := &m.claim, m.adoptionTurnHold
	copy := AdoptionCopy{Issue: c.Issue, Claim: c.Token}
	p := c.Pending
	if !hold.waiting || p == nil || p.ID != hold.delivery || p.Generation != hold.run ||
		!p.ConfirmedAt.IsZero() || m.send != nil || m.held != nil || m.processGone ||
		c.Locator == nil || c.DeathCharged || !c.ProcessEndedAt().IsZero() ||
		(c.State != StateIdle && c.State != StateReady) {
		return copy, time.Time{}
	}
	copy.Branch = p.BranchOf(c.Issue)
	return copy, hold.since
}

// NoticeCopy reads the working copy a role notice may reach without taking the claim's lock.
func (m *Machine) NoticeCopy() AdoptionCopy {
	v := m.view.Load()
	// A notice does not make a tracked prompt. An architect's resulting turn does not
	// hold adoption, and the architect needs the stall notice while the hold stands.
	if v.Role == claim.RoleArchitect {
		return AdoptionCopy{}
	}
	return AdoptionCopy{Issue: v.Issue, Claim: v.Token, Branch: v.AgentCopy}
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

// InCopy is whether something of a claim, its lease or its jobs, may be in a working copy an
// adoption is of, on what its machine knows. NotInCopy: it is not there. InKnownCopy: its machine
// knows it may be there. InUnknownCopy: its machine does not know where the agent is (a process a
// daemon start found running with no read mark of its own, Machine.placement), so it may be there.
// Only the daemon, which reads the record, can tell an InUnknownCopy claim from one that is there:
// it holds an adoption only of the copies the record says the claim's agent may have been sent to
// (internal/daemon's claimCopies).
type InCopy uint8

const (
	NotInCopy InCopy = iota
	InKnownCopy
	InUnknownCopy
)

// JobsIn is whether a job of the claim's agent may run in the working copy whose branch is branch
// (Machine.jobCopies): InKnownCopy where JobCopies names it, InUnknownCopy where the machine cannot
// say where the agent's jobs run (JobsUnplaced), and NotInCopy otherwise.
func (v ClaimView) JobsIn(branch string) InCopy {
	switch {
	case slices.Contains(v.JobCopies, branch):
		return InKnownCopy
	case v.JobsUnplaced:
		return InUnknownCopy
	}
	return NotInCopy
}

// HeldIn is whether the claim's lease (CopyLease) holds the working copy whose branch is branch
// against another claim's adoption of it: InKnownCopy where the lease names it, InUnknownCopy where
// the agent's placement was unknown during the lease, which holds every copy the record says its
// agent may have been sent to (internal/daemon's claimCopies), and NotInCopy otherwise.
func (v ClaimView) HeldIn(branch string) InCopy {
	l := v.CopyLease
	switch {
	case !l.Held():
		return NotInCopy
	case slices.Contains(l.Copies, branch):
		return InKnownCopy
	case l.Unplaced:
		return InUnknownCopy
	}
	return NotInCopy
}

// AdoptionHold reads this machine's published lease without copying its claim or waiting for its
// decision, as the daemon weighs it (HeldIn): the claim's token, and NotInCopy for the adopting
// claim itself and for a claim of another issue.
func (m *Machine) AdoptionHold(adoption AdoptionCopy) (claim.Token, InCopy) {
	v := m.view.Load().ClaimView
	if v.Issue != adoption.Issue || v.Token == adoption.Claim {
		return v.Token, NotInCopy
	}
	return v.Token, v.HeldIn(adoption.Branch)
}

// AdoptionClaim reads the published claim whose background work may hold adoption, sharing its
// slices and maps as Published does. It takes the claim and its copies from one snapshot, copies
// neither, and never waits for a decision. Another claim of the issue holds where a job of its may
// run in the adopted copy (JobsIn); it answers NotInCopy for a claim of another issue.
//
// The adopting claim's own work never holds its own task, whatever copy the task adopts: its jobs
// are its own agent's, and that agent is the one the task goes to. Held behind them, the task would
// wait with no end while the agent keeps a job of its own running, such as a watcher that starts
// its next turn each time it reports. A task that moves the agent to another copy leaves the copy
// it worked in among its WorkedCopies, so a job of its still running there holds other claims'
// adoption of that copy, which is what counting the claim's own work would protect.
func (m *Machine) AdoptionClaim(adoption AdoptionCopy) (Claim, InCopy) {
	v := m.view.Load().ClaimView
	if v.Issue != adoption.Issue || v.Token == adoption.Claim {
		return v.Claim, NotInCopy
	}
	return v.Claim, v.JobsIn(adoption.Branch)
}

// adoptionHeld protects the working copy delivery adopts from other claims' sends and turns in
// it, from background jobs that may run in it, and from the receiving agent's turn. Check other
// claims before the slower reads and again after them, so they do not widen the gap between the
// check and the send. The last check reserves the copy (Deps.ReserveCopy) so it remains
// protected until the decision publishes the lease taken at send time or leaves the task waiting
// (unlock, Deps.ReleaseCopy).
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
	return m.adoptionHeldByTurn(ctx, delivery, adoption, true)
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
	if hold.delivery != delivery.ID || hold.run != delivery.Generation || hold.since.IsZero() {
		*hold = adoptionTurnHold{delivery: delivery.ID, run: delivery.Generation, since: now}
	}
	hold.waiting = true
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
