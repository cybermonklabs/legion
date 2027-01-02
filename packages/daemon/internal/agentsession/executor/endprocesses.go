//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// endProcesses ends every process of a session's incarnation(s) for one stop request, and
// appends the authenticated evidence that each owed incarnation's processes are gone. status is
// the session's stop as pendingStop read it for r.
//
// Three rules shape it, and each is a refusal rather than a weaker answer:
//
//   - The request must name an exact pending stop. A request the log does not hold as pending is
//     refused, by pendingStop, before anything is written: evidence written against the wrong
//     request settles a stop nobody asked for.
//   - Emptiness is read only under the drain challenge the log issues, through the pinned
//     descriptor, and the report echoes that challenge. A reading taken before the challenge, or
//     for another instance, generation or request, can never be relabelled as this one.
//   - An incarnation whose evidence this executor cannot collect is reported as owing it, never
//     as settled. The outcomes are a progress report; only the durable evidence settles a stop.
//     A launch right the log still holds open keeps its incarnation owing too, whatever the
//     evidence says, because the log will not settle the incarnation while it is open.
func (e *Executor) endProcesses(ctx context.Context, r command.EndProcesses, status sessionlog.StopStatus) ([]command.IncarnationOutcome, error) {
	reporter, err := e.credential()
	if err != nil {
		return nil, err
	}
	// The closes this incarnation still owes are tried next, once the request is known to be a
	// pending stop. Each one that the log takes also settles the evidence it was holding back, so
	// the stop is read again after them, and a request that stopped being pending is refused.
	if e.closes.owes(r.Session) {
		e.retryCloses(ctx, r.Session)
		if status, err = e.pendingStop(ctx, r); err != nil {
			return nil, err
		}
	}
	owed := owedHere(status, e.cfg.ID)
	if len(owed) == 0 {
		// No incarnation of this executor owes evidence for this stop. That is an answer, not an
		// empty one: the caller asked about incarnations and there are none to report on.
		return nil, nil
	}

	// The evidence written below may discharge a right whose close is still kept; that close is
	// dropped once the log no longer holds the right open, whatever the outcome.
	defer e.pruneCloses(ctx, r.Session)
	gen := e.openGenerationOf(r.Session)
	outcomes := make([]command.IncarnationOutcome, 0, len(owed))
	for _, wait := range owed {
		outcome, err := e.endOne(ctx, reporter, r, gen, wait)
		if err != nil {
			return nil, err
		}
		if outcome.Status == command.OutcomeEnded &&
			e.ticketsOpen(ctx, r.Session, wait.Incarnation.ExecutorID, wait.Incarnation.Incarnation) {
			// The processes are gone and the evidence is written, but a right of the incarnation
			// is still open, so the log has not settled it: it still owes.
			outcome.Status = command.OutcomeUnknown
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, nil
}

// pendingStop reads the session's stop and refuses a request that is not one of its pending
// stops.
func (e *Executor) pendingStop(ctx context.Context, r command.EndProcesses) (sessionlog.StopStatus, error) {
	status, err := e.cfg.Log.StopStatus(ctx, r.Session)
	if err != nil {
		return sessionlog.StopStatus{}, fmt.Errorf("executor: read the session's stop: %w", err)
	}
	if !pendingAt(status, r.RequestSeq) {
		return sessionlog.StopStatus{}, fmt.Errorf("%w: request %d is not a pending stop of session %s", ErrStaleStop, r.RequestSeq, r.Session)
	}
	return status, nil
}

// endOne ends and reports one incarnation's processes.
func (e *Executor) endOne(ctx context.Context, reporter sessionlog.ExecutorCredential, r command.EndProcesses, gen *generation, wait sessionlog.EvidenceWait) (command.IncarnationOutcome, error) {
	out := command.IncarnationOutcome{Incarnation: wait.Incarnation.Incarnation, Status: command.OutcomeUnknown}

	// An incarnation this process does not hold is not automatically lost. Its reaper outlives
	// the executor that started it and keeps its own socket, so this executor tries to adopt it
	// through that authenticated socket first. Only an incarnation whose reaper cannot be
	// reached is reported lost, and lost is a fallback case, not the normal path.
	if gen == nil || wait.Incarnation.Incarnation.String() != e.incarnation {
		adopted, err := e.adopt(ctx, r.Session, wait)
		switch {
		case errors.Is(err, ErrNoReaperToAdopt):
			// Its reaper cannot be reached, so the evidence it would have given is unavailable.
			// This executor may still cover the session's own instance, under the rules in
			// sessioncgroup.go, or leave the incarnation owing.
			e.cfg.Logf("executor: could not adopt incarnation %s for request %d: %v", wait.Incarnation.Incarnation, r.RequestSeq, err)
			return e.coverLost(ctx, r, wait)
		case err != nil:
			// A reaper that answers but cannot be shown to be that incarnation's own is not a lost
			// one: nothing of it is retired or killed, and the incarnation stays owing.
			return out, fmt.Errorf("%w: %w", command.ErrNoEvidence, err)
		}
		defer adopted.close()
		gen = adopted
	}
	if gen.scope != scopeDelegated {
		// Without a delegated subtree there is no group to kill or to read empty, and the cgroup
		// this executor sits in is not this session's. The incarnation still owes evidence.
		return out, fmt.Errorf("%w: %w", command.ErrNoEvidence, ErrSharedCgroup)
	}
	if gen.adopted && wait.Incarnation.Incarnation != reporter.Incarnation {
		// The earlier incarnation's consumed rights are closed through its own reaper before
		// anything is sealed or ended: a started attempt is handed off against the child the
		// reaper recorded, and one that never cloned is aborted with the reaper's proof. A right
		// the reaper cannot account for stays open, and the incarnation keeps owing.
		if err := e.adoptTickets(ctx, reporter, r.Session, wait, gen); err != nil {
			e.cfg.Logf("executor: incarnation %s keeps a launch right open: %v", wait.Incarnation.Incarnation, err)
		}
	}

	// The challenge binds this reading to this instance, generation and request. It is taken
	// before anything is read, and it is refused while an outside right can still fork.
	drain, err := e.cfg.Log.ConfirmDrained(ctx, r.Session, reporter,
		reaperDrain(r.RequestSeq, wait.Incarnation.Incarnation, gen.number))
	if err != nil {
		return out, fmt.Errorf("executor: the drain for request %d: %w", r.RequestSeq, err)
	}

	// Admission is sealed before anything is ended, so the set of calls the reading covers is
	// fixed: an emptiness established while a new call could still be launched would prove
	// nothing about the moment after it.
	if err := gen.launcher.Seal(); err != nil {
		return out, fmt.Errorf("%w: seal this generation's admission: %w", command.ErrNoEvidence, err)
	}
	// The kill goes through the reaper, which holds the pinned descriptors of the call leaves.
	// It ends only those leaves, never the session instance itself. The reaper is started by
	// this executor with no placement, so it is not inside the instance; what keeps it from
	// cloning after its reading is the seal above, which it keeps on disk and checks again
	// under the lock that marks each clone, and a reading that waits for every launch past that
	// mark.
	if err := gen.launcher.Kill(); err != nil {
		return out, fmt.Errorf("%w: ask the reaper to end its calls: %w", command.ErrNoEvidence, err)
	}
	// The emptiness is read by the reaper under the challenge, and the reaper keeps its first
	// answer for that drain. After a crash the same answer is replayed rather than a fresh
	// reading of a cgroup that may have changed in between. The log's generation scope names no
	// instance, but the reaper binds every reading to the one it holds, so the challenge it is
	// handed names that instance, and the evidence below names it too.
	seen, err := gen.launcher.Report(reaper.Challenge{
		DrainID:    drain.DrainID.String(),
		Cutoff:     drain.Cutoff,
		Generation: drain.Generation,
		RequestSeq: drain.RequestSeq,
		InstanceID: gen.cgroupID,
	}, gen.number, r.RequestSeq)
	if err != nil {
		return out, fmt.Errorf("%w: the reaper's challenged observation: %w", command.ErrNoEvidence, err)
	}
	if !seen.Empty {
		// The kernel still reports the cgroup populated. That is not evidence that the processes
		// are gone, so none is written and the incarnation still owes it.
		return out, nil
	}
	ended, err := event.New(event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: wait.Incarnation,
		Generation:  gen.number,
		Cutoff:      drain.Cutoff,
		Scope:       string(gen.scope),
		CgroupID:    gen.cgroupID,
		RequestSeq:  r.RequestSeq,
		DrainID:     &drain.DrainID,
	})
	if err != nil {
		return out, fmt.Errorf("executor: %w", err)
	}
	if _, err := e.cfg.Log.AppendEvidence(ctx, r.Session, reporter, ended); err != nil {
		return out, fmt.Errorf("executor: append the evidence that %s's processes ended: %w", wait.Incarnation.Incarnation, err)
	}
	out.Status = command.OutcomeEnded
	return out, nil
}

// report asks this generation's reaper for the challenged observation, so the reading comes from
// the process that owns the instance and is answered the same way on every retry.
func (g *generation) report(c reaper.Challenge, generation, requestSeq int64) (reaper.Observation, error) {
	if g.instance == nil {
		return reaper.Observation{}, command.ErrNoEvidence
	}
	return g.instance.Observe(c, generation, requestSeq)
}

// openGenerationOf is the generation this executor currently holds for a session, or nil.
func (e *Executor) openGenerationOf(session uuid.UUID) *generation {
	e.generationsMu.Lock()
	state, held := e.generations[session]
	e.generationsMu.Unlock()
	if !held {
		return nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.gen
}

func pendingAt(status sessionlog.StopStatus, seq int64) bool {
	for _, stop := range status.Pending {
		if stop.Seq == seq {
			return true
		}
	}
	return false
}

// owedHere is the incarnations of this executor that still owe evidence for the stop.
func owedHere(status sessionlog.StopStatus, executorID string) []sessionlog.EvidenceWait {
	var owed []sessionlog.EvidenceWait
	for _, wait := range status.AwaitingEvidence {
		if wait.Incarnation.ExecutorID == executorID {
			owed = append(owed, wait)
		}
	}
	return owed
}

// ErrStaleStop is a request that does not name a pending stop of the session.
var ErrStaleStop = errors.New("executor: that request is not a pending stop of this session")

// reaperDrain is the challenge request for a generation's own reaper, and groupDrain the one for
// a whole retired instance. They differ in one field, and that field chooses the scope: the log
// reads a zero cgroup as the reaper's scope, whose cutoff is that generation's last committed
// start, and a non-zero one as the session_cgroup scope, whose cutoff is the head persisted by
// the instance's retirement. Passing a live generation's instance here asks for a scope it has no
// retirement for, and the log refuses with "the instance is not retired for this stop" — at run
// time, on a real log, which is why these are two named functions with a test rather than two
// struct literals a reader must compare.
func reaperDrain(requestSeq int64, incarnation uuid.UUID, generation int64) sessionlog.DrainRequest {
	return sessionlog.DrainRequest{
		RequestSeq: requestSeq, Incarnation: incarnation, Generation: generation, CgroupID: 0,
	}
}

func groupDrain(requestSeq int64, incarnation uuid.UUID, generation int64, instance uint64) sessionlog.DrainRequest {
	return sessionlog.DrainRequest{
		RequestSeq: requestSeq, Incarnation: incarnation, Generation: generation, CgroupID: instance,
	}
}
