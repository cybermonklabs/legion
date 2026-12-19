package supervise

import (
	"context"
	"fmt"
	"strings"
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

// AdoptionRefusal is a send of a phase task that the adoption gate refused because its hold had
// lasted Bound (Deps.AdoptionBackgroundLimit) or longer (refuseHeldSend). DeliveryID and Phase
// are the task's; Holder is the claim that holds the working copy and Hold what holds it, in
// words; FirstHeld is when this hold of the task began (adoptionFirstHold), and Age how long ago
// that was. Period is how many whole bounds Age spans, one at the first refusal.
type AdoptionRefusal struct {
	DeliveryID string
	Phase      phase.Phase
	Holder     claim.Token
	Hold       string
	FirstHeld  time.Time
	Age        time.Duration
	Bound      time.Duration
	Period     uint64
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

// adoptionFirstHold is the bound of a delivery's hold by the adoption gate (refuseHeldSend): since
// is when the gate began to hold the delivery this time, across holders, turns and launches of the
// waiting claim, and a decision that finds nothing holding it ends the hold (adoptionHeld), so the
// next hold of the same delivery starts the bound again, at its first decision. The first decision
// this daemon makes on a delivery dates a hold by what the store keeps of it, so a restart keeps
// the bound of a hold that spans it: the holder's activity report of running work (its time) or
// the holder's open turn (its start), no earlier than the delivery was queued. A hold by a send in
// flight with no open turn, or by a turn report that has not come, has no stored start, and starts
// at that decision. The bound counts only time the gate can vouch for: while the waiting claim is
// in a turn of its own, or between its launches (a suspension and resume_agent, a death and its
// relaunch), no decision looks at the copy, so the first decision after such a gap
// (adoptionUnwatched) keeps the hold only where the store dates it from before the last decision
// that saw it (seen), and otherwise starts it anew from the store's date, or at that decision where
// the store keeps none. Holds that follow one another while the claim stays idle in one launch are
// one hold, since a decision runs at every sweep and none saw the copy free. An in-process rebuild
// keeps all of it. written is the refusal last written on the delivery, and told the bound period
// and the waiting claim's launch the controller was last told of; each is zero before.
type adoptionFirstHold struct {
	delivery       string
	since          time.Time
	seen           time.Time
	seenGeneration uint64
	written        adoptionRefusalWritten
	told           adoptionRefusalTold
}

// adoptionUnwatched is whether no decision could look at the working copy since the last one that
// found the claim's pending task held (adoptionFirstHold.seen): the claim has started a turn of its
// own since, or runs another launch. The gate does not run while the claim is in a turn, suspended
// or launching (sendPending), so a hold that ended then is one no decision saw end.
func (m *Machine) adoptionUnwatched(first adoptionFirstHold) bool {
	ownTurn := !m.claim.LastTurnStart.IsZero() && !m.claim.LastTurnStart.Before(first.seen)
	return first.seenGeneration != m.claim.Generation || ownTurn
}

// storedHoldStart is when a hold began as the bound counts it, from dated, its start as the store
// keeps it: dated, no earlier than queued (the delivery's queueing), and now where the store keeps
// no start or dates it at or after now.
func storedHoldStart(now, dated, queued time.Time) time.Time {
	if dated.IsZero() || !dated.Before(now) {
		return now
	}
	if dated.Before(queued) {
		return queued
	}
	return dated
}

// adoptionRefusalWritten is what a refusal wrote on the delivery and in the log: a later refusal
// that changes none of it writes nothing (refuseHeldSend).
type adoptionRefusalWritten struct {
	period     uint64
	generation uint64
	holder     claim.Token
	hold       string
}

// adoptionRefusalTold is the bound period and the waiting claim's launch the controller was told
// of (Deps.AdoptionRefused).
type adoptionRefusalTold struct {
	period     uint64
	generation uint64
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

// TurnIn is whether the claim is in a turn, or a prompt of its is on its way to one, that may be
// in the working copy whose branch is branch: what holds another claim's adoption of that copy
// (Deps.IssueInTurn). A send in flight of a phase task adopts its task's copy and asks for its
// turn there (SendCopy), while the agent, which the send found in no turn, is in none where it
// worked before. A send of any other prompt asks for a turn where the agent works, and a turn is
// where the agent works (MayWorkIn). A turn that starts while a phase task's send is still in
// flight may be that task's or one of the agent's own, so it is taken as in either. An architect's
// live turn holds no adoption: it can supervise the phase while its worker runs. Its send in flight
// still holds one, as every role's does.
func (v ClaimView) TurnIn(branch string) bool {
	working := v.State == StateWorking && v.Role != claim.RoleArchitect
	if v.SendInFlight && v.SendCopy != "" {
		return v.SendCopy == branch || working && v.MayWorkIn(branch)
	}
	return (working || v.SendInFlight) && v.MayWorkIn(branch)
}

// AdoptionTurn reads this machine's published turn/send hold without copying its claim or
// waiting for its decision. Only another claim of the issue may hold the adoption this way. The
// time is the start of the turn the claim's times show open (Claim.OpenTurn), which the store
// keeps, and zero for a send in flight with no open turn: refuseHeldSend dates a hold the daemon
// has not yet decided by it.
func (m *Machine) AdoptionTurn(adoption AdoptionCopy) (claim.Token, time.Time, bool) {
	v := m.view.Load().ClaimView
	if v.Issue != adoption.Issue || v.Token == adoption.Claim || !v.TurnIn(adoption.Branch) {
		return "", time.Time{}, false
	}
	start, open := v.OpenTurn()
	if !open {
		start = time.Time{}
	}
	return v.Token, start, true
}

// AdoptionClaim reads the published claim whose background work may hold adoption, sharing its
// slices and maps as Published does. It takes the claim and its copy from one snapshot, copies
// neither, and never waits for a decision. The adopting claim's own work always counts: it must
// not move copies while its jobs or an owed report still hold the copy it last worked in.
func (m *Machine) AdoptionClaim(adoption AdoptionCopy) (Claim, bool) {
	v := m.view.Load().ClaimView
	return v.Claim, v.Issue == adoption.Issue && (v.Token == adoption.Claim || v.MayWorkIn(adoption.Branch))
}

// adoptionHeld protects the working copy delivery adopts from other claims' sends and turns in
// it, from background jobs that may run in it, and from the receiving agent's turn. Check other
// claims before the slower reads and again after them, so they do not widen the gap between the
// check and the send. A hold by another claim's turn or send, or by background work, is bounded
// (refuseHeldSend); the agent's own turn is not, since it puts the claim in a turn whose end sends
// the task again.
func (m *Machine) adoptionHeld(ctx context.Context, conn runtime.Conn, delivery Delivery, asked bool) (bool, error) {
	adoption := AdoptionCopy{Issue: m.claim.Issue, Branch: delivery.BranchOf(m.claim.Issue), Claim: m.claim.Token}
	if other, started, held, err := m.adoptionHeldByTurn(ctx, delivery, adoption); err != nil || held {
		m.refuseHeldSend(ctx, delivery, other, turnHoldWords(other), started)
		return true, err
	}
	hold, err := m.issueBackgroundWork(ctx, adoption)
	if err != nil {
		return false, err
	}
	if hold.Holder != "" {
		err := m.noteAdoptionBackgroundHold(ctx, delivery, hold)
		dated := hold.Since
		if hold.AwaitingReport {
			dated = time.Time{}
		}
		m.refuseHeldSend(ctx, delivery, hold.Holder, backgroundHoldWords(hold), dated)
		return true, err
	}
	// Nothing of another claim holds the task now, so its hold has ended: a later hold of the same
	// delivery starts the bound again, at its first decision (adoptionFirstHold), and the agent's
	// own turn below is no hold of the gate's.
	m.adoptionBackgroundHold = adoptionBackgroundHold{}
	m.adoptionFirstHold = adoptionFirstHold{delivery: delivery.ID}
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
	other, started, held, err := m.adoptionHeldByTurn(ctx, delivery, adoption)
	if err != nil || held {
		m.refuseHeldSend(ctx, delivery, other, turnHoldWords(other), started)
		return true, err
	}
	return false, nil
}

// adoptionHeldByTurn names the other claim whose turn or send in the adopted working copy
// prevents adoption, if any, the start of its open turn (zero for a send with no open turn), and
// whether there is one. A hold that outlasts worker_background_hours, counted from the
// delivery's first turn hold (adoptionTurnHold), is reported to the architect once
// (reportAdoptionStall), and the task still waits. An error is the report's, and the task is held
// all the same.
func (m *Machine) adoptionHeldByTurn(ctx context.Context, delivery Delivery, adoption AdoptionCopy) (claim.Token, time.Time, bool, error) {
	other, started, inTurn := m.issueInTurn(adoption)
	if !inTurn {
		return "", time.Time{}, false, nil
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
		return other, started, true, nil
	}
	outcome, err := m.reportAdoptionStall(ctx, AdoptionBackgroundStall{
		AdoptionBackgroundHold: AdoptionBackgroundHold{Holder: other, Since: hold.since},
		DeliveryID:             delivery.ID, Phase: delivery.Phase, Age: age, Turn: true,
	})
	if err != nil {
		return other, started, true, err
	}
	hold.warned = true
	m.log.Warn("supervise: a claim's turn or send still holds the phase task past worker_background_hours; it still waits rather than adopt the working copy",
		"delivery", delivery.ID, "issue", adoption.Issue, "branch", adoption.Branch, "inTurn", other, "age", age, "notice", outcome)
	return other, started, true, nil
}

// turnHoldWords is what holds a phase task's adoption when holder's turn or send does
// (adoptionHeldByTurn), as a refused send names it (refuseHeldSend).
func turnHoldWords(holder claim.Token) string {
	return fmt.Sprintf("%s holds the working copy with a turn or a send in flight", holder)
}

// backgroundHoldWords is what holds a phase task's adoption when hold does (issueBackgroundWork),
// as a refused send names it (refuseHeldSend): the work its holder reported running, with the
// kinds the holder named and when the report was read, or the report of a turn that has just ended
// that has not come yet.
func backgroundHoldWords(hold AdoptionBackgroundHold) string {
	if hold.AwaitingReport {
		return fmt.Sprintf("%s has sent no activity report of its turn that ended at %s", hold.Holder, hold.Since.UTC().Format(time.RFC3339))
	}
	work := "background work"
	if len(hold.Kinds) > 0 {
		work += " (" + strings.Join(hold.Kinds, ", ") + ")"
	}
	return fmt.Sprintf("%s reported %s running at %s", hold.Holder, work, hold.Since.UTC().Format(time.RFC3339))
}

// refuseHeldSend bounds the adoption gate's hold of the claim's pending task, delivery, which the
// gate holds now for holder, what hold says; dated is the hold's start as the store keeps it (the
// holder's report of running work, or its open turn's start), zero where it keeps none. The bound
// is worker_background_hours (Deps.AdoptionBackgroundLimit), counted from when this hold of the
// task began (adoptionFirstHold), whoever held it then, and dated by the store at this daemon's
// first decision on the task, so a restart keeps it; a decision that finds nothing holding the task
// ends the hold (adoptionHeld). Below the bound, the task waits, as it always has. At or past it, every
// decision that holds the task refuses its send, and the task stays pending and is asked again at
// the next decision. The first refusal, and each later one that changes the holder, what holds, the
// bound period or the waiting claim's launch, is written on the task's record of failed sends
// (Delivery.SendFailures, LastSendFailureAt, LastSendError), which the state's claim views serve,
// naming the holder and what holds, and in the log; a refusal that changes none of them writes
// nothing more, so a held task does not write the store and the log at every sweep. Nothing else
// would show why an owed task does not go: the architect's notice of the hold is told once per
// holder (reportAdoptionStall), and a controller that suspends and resumes the waiting claim sees
// its ready's send held again with no word. The controller is told too (Deps.AdoptionRefused), at
// the first refusal of each whole bound the hold has run and of each launch of the waiting claim,
// so a hold that lasts, or comes back after a resume, is told again whoever holds. A notice the
// store did not take is logged and told again at the next refusal; it fails no decision, since the
// refusal is written whatever became of it. The refusal charges no budget: it is no fault of the
// claim's.
func (m *Machine) refuseHeldSend(ctx context.Context, delivery Delivery, holder claim.Token, hold string, dated time.Time) {
	now := m.deps.Clock.Now()
	first := &m.adoptionFirstHold
	switch {
	case first.delivery != delivery.ID:
		*first = adoptionFirstHold{delivery: delivery.ID, since: storedHoldStart(now, dated, delivery.QueuedAt)}
	case first.since.IsZero():
		*first = adoptionFirstHold{delivery: delivery.ID, since: now}
	case m.adoptionUnwatched(*first) && (dated.IsZero() || dated.After(first.seen)):
		*first = adoptionFirstHold{delivery: delivery.ID, since: storedHoldStart(now, dated, delivery.QueuedAt)}
	}
	first.seen, first.seenGeneration = now, m.claim.Generation
	bound, age := m.deps.AdoptionBackgroundLimit, now.Sub(first.since)
	p := m.claim.Pending
	if bound <= 0 || age < bound || p == nil || p.ID != delivery.ID {
		return
	}
	period, generation := uint64(age/bound), m.claim.Generation
	written := adoptionRefusalWritten{period: period, generation: generation, holder: holder, hold: hold}
	told := adoptionRefusalTold{period: period, generation: generation}
	controller := "told before"
	if first.told != told {
		var err error
		controller, err = m.tellAdoptionRefused(ctx, AdoptionRefusal{DeliveryID: p.ID, Phase: p.Phase, Holder: holder, Hold: hold,
			FirstHeld: first.since, Age: age, Bound: bound, Period: period})
		if err != nil {
			controller = "failed"
			m.log.Warn("supervise: the controller's notice of a send the adoption gate refused was not written; the next refusal tells it again",
				"delivery", p.ID, "holder", holder, "error", err)
		} else {
			first.told = told
		}
	}
	if first.written == written {
		return
	}
	first.written = written
	p.SendFailures++
	p.LastSendFailureAt = now
	p.LastSendError = fmt.Sprintf("the adoption gate has held this phase task since %s, past worker_background_hours (%s): %s",
		first.since.UTC().Format(time.RFC3339), bound, hold)
	if err := m.putPending(ctx); err != nil {
		m.log.Warn("supervise: the refused send was not recorded on the delivery; settle writes it again", "delivery", p.ID, "error", err)
	}
	m.log.Warn("supervise: the adoption gate has held this phase task past worker_background_hours; its send is refused, and the task stays pending until nothing holds the working copy",
		"delivery", p.ID, "issue", m.claim.Issue, "holder", holder, "hold", hold, "firstHeld", first.since, "age", age, "controller", controller)
}

// tellAdoptionRefused tells the controller of refusal (Deps.AdoptionRefused) and answers what
// became of the notice, for the refusal's log line: queued, or not written where the route wrote
// no row (a claim of another project's issue, a deployment with no workflow, an event already
// recorded as told, or no route at all).
func (m *Machine) tellAdoptionRefused(ctx context.Context, refusal AdoptionRefusal) (string, error) {
	tell := m.deps.AdoptionRefused
	if tell == nil {
		return "not written", nil
	}
	writing, cancel := m.bounded(ctx)
	defer cancel()
	written, err := tell(writing, m.claim, refusal)
	if err != nil {
		return "", fmt.Errorf("tell the controller that the adoption gate refused the send of %s: %w", refusal.DeliveryID, err)
	}
	if !written {
		return "not written", nil
	}
	return "queued", nil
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
