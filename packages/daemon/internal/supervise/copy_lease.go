package supervise

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// CopyLease is the claim's hold on working copies of its issue against another claim's adoption
// of one (ClaimView.TurnIn, Deps.IssueInTurn): the one rule of that hold.
//
// From the moment the daemon decides to send into a copy (the last adoption check of a phase
// task, Deps.ReserveCopy, or the start of any send, startSend), or sees a turn it did not send
// begin (turnStarted, recordAgentTurn), the claim holds a lease. The lease covers every copy the
// agent may be in, the union of its placement over the lease (Machine.placement) and the copy each
// send adopts, and the set only grows. Only a fact that the agent can start no work there ends it,
// and every such fact ends it through endLease:
//
//  1. a turn ends, or the agent answers that it is in no prompt, with no send of the lease still
//     running and no prompt sent under it whose turn may still start (leaseOpen);
//  2. the lease's process is confirmed stopped: a stop or a release of it returned, the start of
//     the process that replaces it waited it out, or its end is recorded (ProcessGone,
//     ProcessEnded) (leaseProcessStopped). A let-go is no stop;
//  3. a send's outcome proves that it wrote no frame, and that send was all the lease covered
//     (leaseOpen).
//
// An acknowledgement, the outcome of a send that was written, a refused claim write and the
// rebuild after it, the end of a launch, a let-go and a busy answer each leave the lease as it is.
//
// An architect's turn supervises the phase while its workers run, and holds no copy: its lease
// covers its sends and the prompts sent under them, and ends once the turn of each has started.
//
// The zero value is no lease.
type CopyLease struct {
	// Since is when the lease began; the zero time is no lease.
	Since time.Time
	// Incarnation is the process the lease is held over (runtime.Locator.Incarnation): the one
	// whose confirmed stop ends it.
	Incarnation string
	// Unplaced is whether the agent's placement was unknown at some moment of the lease: a process
	// a daemon start found running with no read mark of its own (Machine.placement). The lease then
	// covers every copy of the issue beside Copies.
	Unplaced bool
	// Copies is each working copy the lease covers, by its branch.
	Copies []string
}

// leaseSendAnsweredCause is the cause of a lease that ends at a send's outcome (fenceOutcome,
// refused): its goroutine has answered, and nothing else under the lease is open.
const leaseSendAnsweredCause = "the lease's last send answered, and no prompt or turn under the lease is open"

// Held is whether l is a lease, the zero value being none.
func (l CopyLease) Held() bool { return !l.Since.IsZero() }

// clone is l on a slice of its own, since a published view shares the slice of the claim it
// was published from.
func (l CopyLease) clone() CopyLease {
	l.Copies = slices.Clone(l.Copies)
	return l
}

// placement is every working copy the claim's agent may be in now, by its branch, and unplaced
// where its machine cannot say. An architect works in its issue's own copy. Another agent works in
// the copy of the last phase task whose prompt it took (agentCopy). Where its machine knows that
// copy no more — a send to another copy, a busy answer or a take-back forgot it — the agent is in
// one of the copies whose phase task it took in the process it runs (workedCopies), or, for a
// process this daemon launched, in its issue's own copy, where that process started (fresh). A
// process a daemon start found running, whose row holds no read mark of its own, has no known
// placement. The caller holds mu.
func (m *Machine) placement() (copies []string, unplaced bool) {
	own := claim.IssueBranch(m.claim.Issue)
	switch {
	case m.claim.Role == claim.RoleArchitect:
		return []string{own}, false
	case m.agentCopy != "":
		return []string{m.agentCopy}, false
	}
	copies = slices.Clone(m.workedCopies)
	if m.fresh && !slices.Contains(copies, own) {
		copies = append(copies, own)
	}
	return copies, len(copies) == 0
}

// growLease starts the claim's lease, or grows the one it holds, by the agent's placement now and
// each copy in sends (a phase task's copy the send adopts; "" adds nothing). A claim that records no
// process holds none: no agent of it can work. The caller holds mu.
func (m *Machine) growLease(sends ...string) {
	loc := m.claim.Locator
	if loc == nil {
		return
	}
	l := m.claim.CopyLease
	if !l.Held() {
		l = CopyLease{Since: m.deps.Clock.Now(), Incarnation: loc.Incarnation}
	}
	copies, unplaced := m.placement()
	grown := slices.Clone(l.Copies)
	for _, at := range append(copies, sends...) {
		if at != "" && !slices.Contains(grown, at) {
			grown = append(grown, at)
		}
	}
	l.Copies, l.Unplaced = grown, l.Unplaced || unplaced
	m.claim.CopyLease = l
}

// leaseOpen is whether something under the claim's lease may still start or do work: a send whose
// goroutine still runs (leaseSends), a prompt sent under the lease whose turn may still start
// (leasePrompt, leasePromptWritten), or a turn of an agent other than an architect (StateWorking).
// The caller holds mu.
func (m *Machine) leaseOpen() bool {
	if m.leaseSends > 0 || (m.leasePrompt != "" && m.leasePromptWritten) {
		return true
	}
	return m.claim.State == StateWorking && m.claim.Role != claim.RoleArchitect
}

// restoredLease starts the lease of a claim built from a row that holds none, over the prompt the
// row's own process acknowledged and no turn confirmed (build): that process may still start the
// prompt's turn, while a live agent of the claim runs over it, with no end of it recorded. The
// caller holds mu.
func (m *Machine) restoredLease() {
	c := &m.claim
	if c.CopyLease.Held() || c.Locator == nil || !c.ProcessEndedAt().IsZero() {
		return
	}
	switch c.State {
	case StateReady, StateIdle, StateWorking:
		m.growLease()
	}
}

// askLeaseOver checks end 1 of a ready or idle claim's lease at the runtime's sweep (observe), so a
// lease nothing ends otherwise — a frame written whose answer never came, a lease a rebuild or a
// daemon start read back — ends once the agent can start no work under it. A frame of the lease the
// agent never acknowledged is settled by the agent's answer that it is in no prompt (inNoPrompt);
// an agent that cannot be asked or does not answer settles nothing. The lease then ends where
// nothing under it is open (endLeaseIfDone). The caller holds mu.
func (m *Machine) askLeaseOver(ctx context.Context) {
	if !m.claim.CopyLease.Held() || m.leaseSends > 0 {
		return
	}
	if m.leasePrompt != "" && m.leasePromptWritten && !m.leasePromptAcked {
		conn, ok := m.deps.Conns.Conn(m.claim.Token)
		if !ok {
			return
		}
		if streaming, answered := m.streaming(ctx, conn); !answered || streaming {
			return
		}
		m.inNoPrompt()
	}
	m.endLeaseIfDone("the sweep found nothing under the lease open")
}

// endLeaseIfDone ends the claim's lease (endLease) for cause, end 1 or end 3 of CopyLease, where
// nothing under it is open (leaseOpen) and its process is the one the claim records: the lease of
// a process the claim let go ends only at that process's confirmed stop (leaseProcessStopped). The
// caller holds mu.
func (m *Machine) endLeaseIfDone(cause string) {
	l := m.claim.CopyLease
	if !l.Held() || m.leaseOpen() {
		return
	}
	if loc := m.claim.Locator; loc == nil || loc.Incarnation != l.Incarnation {
		return
	}
	m.endLease(cause)
}

// leaseProcessStopped ends the claim's lease for cause where it is held over the process whose
// incarnation is incarnation, which is confirmed stopped: end 2 of CopyLease. The caller holds mu.
func (m *Machine) leaseProcessStopped(incarnation, cause string) {
	if l := m.claim.CopyLease; l.Held() && incarnation != "" && l.Incarnation == incarnation {
		m.endLease(cause)
	}
}

// promptTaken records the prompt of the pending task whose id is id as one whose frame may have
// reached the agent and whose turn may still start: acked for its acknowledgement, and otherwise a
// frame written whose answer did not come, or a frame a compaction held. The caller holds mu.
func (m *Machine) promptTaken(id string, acked bool) {
	if m.leasePrompt != id {
		m.leasePromptAcked = false
	}
	m.leasePrompt, m.leasePromptWritten = id, true
	m.leasePromptAcked = m.leasePromptAcked || acked
}

// inNoPrompt records the agent's word that it is in no prompt (an answered get_state that says it
// is not streaming): a frame of the lease the agent never acknowledged starts no turn now, since the
// pinned Oh My Pi streams from a prompt's admission. A prompt the agent acknowledged stays open: its
// turn's start and end, the agent's refusal of it (clearReadMark) or its process's stop settle it.
// The caller holds mu.
func (m *Machine) inNoPrompt() {
	if !m.leasePromptAcked {
		m.leasePrompt, m.leasePromptWritten = "", false
	}
}

// promptSettled clears the prompt of the lease (leasePrompt) whatever the agent took of it: the
// start of its turn, which the turn holds from there (StateWorking), the end of the lease, a let-go
// and a build. The caller holds mu.
func (m *Machine) promptSettled() {
	m.leasePrompt, m.leasePromptWritten, m.leasePromptAcked = "", false, false
}

// endLease is the one end of the claim's lease, for cause: the claim holds no copy from here, and
// the issue's other claims are woken once the decision has published the claim (releasedHold,
// Deps.HoldReleased). The claim write the decision makes next carries the end to the row. The
// caller holds mu.
func (m *Machine) endLease(cause string) {
	l := m.claim.CopyLease
	if !l.Held() {
		return
	}
	m.log.Info("supervise: the claim's copy lease ended", "cause", cause, "copies", l.Copies, "unplaced", l.Unplaced,
		"incarnation", l.Incarnation, "since", l.Since)
	m.claim.CopyLease = CopyLease{}
	m.promptSettled()
	m.releasedHold = true
}
