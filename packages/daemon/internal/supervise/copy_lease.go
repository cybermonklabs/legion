package supervise

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// CopyLease is the claim's hold on working copies of its issue against another claim's adoption
// of one (ClaimView.HeldIn, Deps.IssueInTurn): the one rule of that hold.
//
// The last adoption check reserves the copy before a phase task can start its send (Deps.ReserveCopy).
// A claim starts or grows its lease when a send starts (startSend) or the daemon sees a turn it did
// not send begin (leaseTurnStarted). The lease covers every copy the agent may be in: the copy each
// phase task's send adopts or starts, and the agent's placement (Machine.placement) at each turn
// and at each send that adopts nothing. The set only grows. Only a fact that the agent
// can start no work there ends it, and every such fact ends it through endLease:
//
//  1. a turn ends, or the agent answers that it is in no prompt, with no send of the lease still
//     running and no prompt sent under it whose turn may still start (leaseOpen);
//  2. the lease's process is confirmed stopped: a stop or a release of it returned, the start of
//     the process that replaces it waited it out, its end is recorded (ProcessGone, ProcessEnded),
//     or the runtime finds gone a process a daemon start read back (leaseProcessStopped). A let-go
//     is no stop;
//  3. a send's outcome proves that the agent runs no frame of it — none was written, or the agent
//     refused it — and nothing else of the lease is open (leaseOpen).
//
// An acknowledgement, the outcome of a send that was written, a refused claim write and the
// rebuild after it, the end of a launch, a let-go and a busy answer each leave the lease as it is.
//
// An architect's turn supervises the phase while its workers run, and holds no copy: its lease
// covers its sends and the prompts sent under them, and ends once the turn of each has started.
//
// The zero value is no lease. The claim's row keeps it (claims.copy_lease), in the JSON below.
type CopyLease struct {
	// Since is when the lease began; the zero time is no lease.
	Since time.Time `json:"since"`
	// Process is the process the lease is held over: the one whose confirmed stop ends it. A daemon
	// start that reads a lease over a process its row no longer records asks the runtime of it at
	// the sweep (askLeaseOver).
	Process runtime.Locator `json:"process"`
	// Unplaced is whether the agent's placement was unknown at some moment of the lease: a process
	// a daemon start found running with no read mark of its own (Machine.placement). The lease then
	// covers every copy of the issue beside Copies.
	Unplaced bool `json:"unplaced,omitempty"`
	// Copies is each working copy the lease covers, by its branch.
	Copies []string `json:"copies,omitempty"`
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

// jobCopies is every working copy a job of the claim's agent may run in, by its branch, and
// unplaced where its machine cannot say. An architect works in its issue's own copy. Another agent
// may have a job in each copy whose phase task it took in the process it runs (workedCopies, which
// holds agentCopy), since a job goes on in the copy its turn started it in after the agent moves
// on, and, for a process this daemon launched whose agent has taken no phase prompt, in its
// issue's own copy, where that process started (fresh). A process a daemon start found running,
// whose row holds no read mark of its own, has none known. The caller holds mu.
func (m *Machine) jobCopies() (copies []string, unplaced bool) {
	own := claim.IssueBranch(m.claim.Issue)
	if m.claim.Role == claim.RoleArchitect {
		return []string{own}, false
	}
	if !m.fresh || slices.Contains(m.workedCopies, own) {
		return m.workedCopies, len(m.workedCopies) == 0
	}
	return append(slices.Clip(m.workedCopies), own), false
}

// placement is every working copy the claim's agent may be in now, by its branch, and unplaced
// where its machine cannot say: the copy of the last phase task whose prompt it took (agentCopy),
// and, where its machine knows that copy no more — a send to another copy, a busy answer or a
// take-back forgot it — each copy a job of its may run in (jobCopies). An architect's is its
// issue's own copy. The caller holds mu.
func (m *Machine) placement() (copies []string, unplaced bool) {
	if m.agentCopy != "" && m.claim.Role != claim.RoleArchitect {
		return []string{m.agentCopy}, false
	}
	return m.jobCopies()
}

// growLease starts the claim's lease, or grows the one it holds, by the agent's placement now: the
// lease of a turn, seen to start or named by the agent's answer, and of a prompt of no phase, which
// runs where the agent works. The caller holds mu.
func (m *Machine) growLease() {
	copies, unplaced := m.placement()
	m.extendLease(copies, unplaced)
}

// leaseOn starts the claim's lease, or grows the one it holds, by the working copy a phase task's
// send adopts, whose branch is at: that prompt runs in that copy alone, since the shim adopts the
// copy before it writes the prompt, and a turn the agent starts on its own anywhere else starts its
// own lease (growLease). The caller holds mu.
func (m *Machine) leaseOn(at string) {
	m.extendLease([]string{at}, false)
}

// extendLease adds copies to the claim's lease, and every copy where unplaced, starting the lease
// over the claim's process where it holds none. The set only grows, until endLease. A claim that
// records no process holds none: no agent of it can work. The caller holds mu.
func (m *Machine) extendLease(copies []string, unplaced bool) {
	loc := m.claim.Locator
	if loc == nil {
		return
	}
	l := m.claim.CopyLease
	if !l.Held() {
		l = CopyLease{Since: m.deps.Clock.Now(), Process: *loc}
	}
	grown := slices.Clone(l.Copies)
	for _, at := range copies {
		if at != "" && !slices.Contains(grown, at) {
			grown = append(grown, at)
		}
	}
	l.Copies, l.Unplaced = grown, l.Unplaced || unplaced
	m.claim.CopyLease = l
}

// leasedPrompt is the prompt of a send under the claim's lease whose turn may still start
// (Machine.leasePrompt): its delivery id, whether its frame may have reached the agent (written),
// and whether the agent acknowledged it (acked). The zero value is none.
type leasedPrompt struct {
	id      string
	written bool
	acked   bool
}

// open is whether the prompt's frame may have reached the agent, so its turn may still start.
func (p leasedPrompt) open() bool { return p.id != "" && p.written }

// turnHolds is whether a turn of the claim's agent holds the copies its agent may be in. An
// architect's turn supervises the phase while its workers run and holds no copy: its lease covers
// its sends and the prompts sent under them alone. The caller holds mu.
func (m *Machine) turnHolds() bool { return m.claim.Role != claim.RoleArchitect }

// leaseOpen is whether something under the claim's lease may still start or do work: a send whose
// goroutine still runs (leaseSends), a prompt sent under the lease whose turn may still start
// (leasePrompt), or a turn that holds copies (StateWorking, turnHolds). The caller holds mu.
func (m *Machine) leaseOpen() bool {
	if m.leaseSends > 0 || m.leasePrompt.open() {
		return true
	}
	return m.claim.State == StateWorking && m.turnHolds()
}

// leaseTurnStarted is the lease's rule at the start of a turn of the claim's agent, however the
// machine learns of it: the turn's start (beginTurn), an acknowledgement after the turn began
// (takeAck), the agent's answer that it is streaming or busy (recordAgentTurn), and the agent's
// answer at a rebuilt machine's question (sendPending). own is whether the turn is a prompt's of
// the lease: an answer always names one, since the pinned Oh My Pi streams from a prompt's
// admission and refuses another while it streams, so no frame of the lease waits to start a later
// turn. That prompt is settled (promptSettled), and the turn holds from here to its end. A turn
// that holds copies (turnHolds) grows the lease by the agent's placement now (growLease); an
// architect's ends the lease where nothing else of it is open. The caller holds mu.
func (m *Machine) leaseTurnStarted(own bool) {
	if own {
		m.promptSettled()
	}
	if !m.turnHolds() {
		m.endLeaseIfDone("an architect's turn holds no copy, and the turn of its prompt has started")
		return
	}
	m.growLease()
}

// sendAnswered takes the send s off the lease's sends whose goroutine may still adopt or prompt
// (leaseSends), once: at its outcome's fence (fenceOutcome), or as its goroutine ends where no
// fence took it (startSend). The caller holds mu.
func (m *Machine) sendAnswered(s *sending) {
	if !s.fenced {
		s.fenced = true
		m.leaseSends--
	}
}

// askLeaseOver checks the ends of a ready or idle claim's lease at the runtime's sweep (observe),
// so a lease nothing ends otherwise — a frame written whose answer never came, a lease a rebuild or
// a daemon start read back — ends once the agent can start no work under it. A lease held over a
// process the claim no longer records ends where the runtime reports that process gone
// (probeLeaseProcess, end 2). For the claim's own process, a frame of the lease the agent never
// acknowledged is settled by the agent's answer that it is in no prompt (inNoPrompt); an agent that
// cannot be asked or does not answer settles nothing. The lease then ends where nothing under it is
// open (endLeaseIfDone, end 1). The caller holds mu.
func (m *Machine) askLeaseOver(ctx context.Context) {
	l := m.claim.CopyLease
	if !l.Held() || m.leaseSends > 0 {
		return
	}
	if m.leaseOverAnotherProcess() {
		m.probeLeaseProcess(ctx)
		return
	}
	if p := m.leasePrompt; p.open() && !p.acked {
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

// leaseOverAnotherProcess is whether the claim's lease is held over a process the claim does not
// record: a let-go whose stop no decision saw return, a release the runtime refused, a lease a
// daemon start read back. The caller holds mu.
func (m *Machine) leaseOverAnotherProcess() bool {
	l, loc := m.claim.CopyLease, m.claim.Locator
	return l.Held() && (loc == nil || loc.Incarnation != l.Process.Incarnation)
}

// armLeaseProbe arms TimerLeaseProbe at the probe interval while the claim's lease is held over a
// process the claim does not record (leaseOverAnotherProcess), and disarms it otherwise: the end of
// every decision (unlock) and the build call it, in every state, since the runtime's sweep reaches
// only a live claim's own process. The caller holds mu.
func (m *Machine) armLeaseProbe() {
	if !m.leaseOverAnotherProcess() {
		m.disarm(TimerLeaseProbe)
		return
	}
	if _, armed := m.timers[TimerLeaseProbe]; !armed {
		m.arm(TimerLeaseProbe, m.deps.Timeouts.Probe, "")
	}
}

// leaseProbeDue is TimerLeaseProbe's firing: the runtime is asked of the process the claim's lease
// is held over, where the claim still records another process or none (probeLeaseProcess). The
// decision's end arms the timer again while such a lease stands (armLeaseProbe).
func leaseProbeDue(m *Machine, ctx context.Context, _ Event) error {
	if m.leaseOverAnotherProcess() {
		m.probeLeaseProcess(ctx)
	}
	return nil
}

// probeLeaseProcess asks the runtime of the process the claim's lease is held over, which the
// claim no longer records. The runtime's report that it is gone is that process's confirmed stop
// (leaseProcessStopped, end 2); any other report, or none, leaves the lease. The caller holds mu.
func (m *Machine) probeLeaseProcess(ctx context.Context) {
	l := m.claim.CopyLease
	reading, cancel := context.WithTimeout(ctx, processReadBound)
	observation, err := m.deps.Runtime.Probe(reading, l.Process)
	cancel()
	if err != nil {
		m.log.Warn("supervise: the runtime could not read the process the claim's copy lease is held over",
			"incarnation", l.Process.Incarnation, "error", err)
		return
	}
	if processReadOf(observation.Kind) == ProcessGone {
		m.leaseProcessStopped(l.Process.Incarnation, "the runtime reported the process the lease is held over gone")
	}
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
	if loc := m.claim.Locator; loc == nil || loc.Incarnation != l.Process.Incarnation {
		return
	}
	m.endLease(cause)
}

// leaseProcessStopped reads the confirmed stop of the process whose incarnation is incarnation,
// for cause: end 2 of CopyLease, where the claim's lease is held over that process. Where the claim
// records another process, the lease may also cover what that process added to it — a prompt it
// took, a turn of it — so the stop passes the lease to that process, which keeps it while anything
// of it is open (endLeaseIfDone). The caller holds mu.
func (m *Machine) leaseProcessStopped(incarnation, cause string) {
	l := m.claim.CopyLease
	if !l.Held() || incarnation == "" || l.Process.Incarnation != incarnation {
		return
	}
	if loc := m.claim.Locator; loc != nil && loc.Incarnation != incarnation {
		l.Process = *loc
		m.claim.CopyLease = l
		m.endLeaseIfDone(cause)
		return
	}
	m.endLease(cause)
}

// promptTaken records the prompt of the pending task whose id is id as one whose frame may have
// reached the agent and whose turn may still start: acked for its acknowledgement, and otherwise a
// frame written whose answer did not come, or a frame a compaction held. The caller holds mu.
func (m *Machine) promptTaken(id string, acked bool) {
	p := m.leasePrompt
	if p.id != id {
		p.acked = false
	}
	m.leasePrompt = leasedPrompt{id: id, written: true, acked: p.acked || acked}
}

// restoreTakenPrompt reads the durable acknowledgement even if the shim is disconnected.
// It reports whether the recorded process took the prompt.
func (m *Machine) restoreTakenPrompt() bool {
	p, loc := m.claim.Pending, m.claim.Locator
	if p == nil || p.DeliveredAt.IsZero() || loc == nil || p.MarkedIn == "" || p.MarkedIn != loc.Incarnation {
		return false
	}
	if p.ConfirmedAt.IsZero() {
		m.promptTaken(p.ID, true)
	}
	return true
}

// inNoPrompt records the agent's word that it is in no prompt (an answered get_state that says it
// is not streaming): a frame of the lease the agent never acknowledged starts no turn now, since the
// pinned Oh My Pi streams from a prompt's admission. A prompt the agent acknowledged stays open: its
// turn's start and end, the agent's refusal of it (clearReadMark) or its process's stop settle it.
// The caller holds mu.
func (m *Machine) inNoPrompt() {
	if !m.leasePrompt.acked {
		m.leasePrompt = leasedPrompt{}
	}
}

// promptSettled clears the prompt of the lease (leasePrompt) whatever the agent took of it: the
// start of its turn, which the turn holds from there (leaseTurnStarted), the end of the lease, a
// let-go and a build. The caller holds mu.
func (m *Machine) promptSettled() {
	m.leasePrompt = leasedPrompt{}
}

// endLease is the one end of the claim's lease, for cause: the claim holds no copy from here. The
// issue's other claims are woken once the decision has published the claim (releasedHold,
// Deps.HoldReleased), where a publish showed them the lease: one the decision started and ended
// unseen held no claim back, and its wake would only send them through their checks again. The
// next claim write carries the end to the row, and where the decision makes none, handle makes one
// as the decision ends (leaseEndUnwritten). The caller holds mu.
func (m *Machine) endLease(cause string) {
	l := m.claim.CopyLease
	if !l.Held() {
		return
	}
	m.log.Info("supervise: the claim's copy lease ended", "cause", cause, "copies", l.Copies, "unplaced", l.Unplaced,
		"incarnation", l.Process.Incarnation, "since", l.Since)
	m.claim.CopyLease = CopyLease{}
	m.promptSettled()
	if v := m.view.Load(); v != nil && v.CopyLease.Held() {
		m.releasedHold = true
	}
	m.leaseEndUnwritten = true
}
