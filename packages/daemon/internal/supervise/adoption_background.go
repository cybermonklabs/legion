package supervise

import (
	"context"
	"fmt"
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
// issue and its branch (Delivery.BranchOf, or the fix's own branch for a fix's copy,
// Machine.adoptedCopy), and the claim that adopts it. The roles of an issue share a working copy
// where their tasks name one branch, and each task of a plan of several works one of its own, as
// does a fix beside its task's, so what holds an adoption is a turn, a send or background work
// that may be in that copy (Deps.IssueInTurn, Deps.IssueBackgroundWork).
type AdoptionCopy struct {
	Issue  string
	Branch string
	Claim  claim.Token
}

// phaseCopy is the working copy a prompt of d puts the agent to work in, by its branch
// (BranchOf), and whether d names one: a phase task does, and its send adopts that copy first
// (adopts); the agent takes any other prompt where it already works. A fix's task puts the agent
// in the fix's own copy (fixCopy), which its adoption makes or moves beside the task's and adopts
// in the task's place.
func (d Delivery) phaseCopy(issue string) (string, bool) {
	if d.Phase == "" {
		return "", false
	}
	if fix := d.fixCopy(); fix != "" {
		return fix, true
	}
	return d.BranchOf(issue), true
}

// fixCopy is the working copy of the fix d's task is of, by the fix's own branch
// (Delivery.FixBranch, claim.BesideBranch), where d names the head that copy is made at
// (Delivery.FixFrom). "" where d names no such head, or no branch to name the copy by, which
// leaves d to its task's copy.
func (d Delivery) fixCopy() string {
	if d.FixFrom == "" {
		return ""
	}
	return d.FixBranch
}

// adoptedCopy is the working copy, by its branch, that the adoption before d rewrites, sent to the
// shim conn names: the fix's own copy (fixCopy) where d's task is a fix's and conn's shim said in
// its hello that it makes that copy (runtime.Conn.MakesFixCopy, shimwire.Hello2.FixCopy), and d's
// task's copy (BranchOf) otherwise. A shim built before the members said nothing of them, ignores
// them and adopts the task's copy as it always did, so that adoption waits for the turns there,
// as any adoption of that copy does, and its answer, with no echo, holds the task for the pod's
// update round (adopt, awaitsNewerShim). A task that moves the task's copy first
// (Delivery.MoveTo) rewrites that copy, fix or not, so it is held to the turns there.
func (m *Machine) adoptedCopy(conn runtime.Conn, d Delivery) string {
	if fix := d.fixCopy(); fix != "" && d.MoveTo == "" && conn != nil && conn.MakesFixCopy() {
		return fix
	}
	return d.BranchOf(m.claim.Issue)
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
// waiting for its decision. Only another claim of the issue may hold the adoption this way.
func (m *Machine) AdoptionTurn(adoption AdoptionCopy) (claim.Token, bool) {
	v := m.view.Load().ClaimView
	if v.Issue != adoption.Issue || v.Token == adoption.Claim || !v.TurnIn(adoption.Branch) {
		return "", false
	}
	return v.Token, true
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
// check and the send.
func (m *Machine) adoptionHeld(ctx context.Context, conn runtime.Conn, delivery Delivery, asked bool) (bool, error) {
	adoption := AdoptionCopy{Issue: m.claim.Issue, Branch: m.adoptedCopy(conn, delivery), Claim: m.claim.Token}
	if held, err := m.adoptionHeldByTurn(ctx, delivery, adoption); held || err != nil {
		return held, err
	}
	hold, err := m.issueBackgroundWork(ctx, adoption)
	if err != nil {
		return false, err
	}
	if hold.Holder != "" {
		return true, m.noteAdoptionBackgroundHold(ctx, delivery, adoption.Branch, hold)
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
	return m.adoptionHeldByTurn(ctx, delivery, adoption)
}

// adoptionHeldByTurn names the other claim whose turn or send in the adopted working copy
// prevents adoption, if any. A hold that outlasts worker_background_hours, counted from the
// delivery's first turn hold (adoptionTurnHold), is reported once (reportAdoptionStall), and the
// task still waits.
func (m *Machine) adoptionHeldByTurn(ctx context.Context, delivery Delivery, adoption AdoptionCopy) (bool, error) {
	other, inTurn := m.issueInTurn(adoption)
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

func (m *Machine) noteAdoptionBackgroundHold(ctx context.Context, p Delivery, branch string, activity AdoptionBackgroundHold) error {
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
			"delivery", p.ID, "issue", m.claim.Issue, "branch", branch, "background", activity.Holder, "kinds", activity.Kinds, "reason", reason)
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
