//go:build linux

package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
)

// launchState owns one reporting generation's decision: which process, if any, its launch reported
// as the agent. The receiver feeds it the stream in order. It holds the prepared child's descriptor
// from prepare on, and the receiver holds the slot's. Snapshot reads it without waiting.
//
// The phases are those of the protected reaper: the slot arms with its monotonic clock, within
// armWindow of the generation's start, which fixes the deadline at arm plus reportWindow; the slot
// prepares the exact child it forked, with that child's process descriptor; the child commits under
// its own credentials with no descriptor. A commit before the deadline reports the child. A packet
// whose kernel sender is the prepared child but that is no valid commit refuses the report for good,
// and no other process is selected then. A stream that ends, a slot that does not arm within
// armWindow, or a window that passes, before a commit leaves the report fallen back. Only a refused
// report changes which process is the agent: while the report is pending, once it reports and after
// it falls back, the agent is the held slot's prepared child while that child runs the agent's
// executable, and no process at all where the slot prepared none. A packet processed after the
// decision is drained and noted, and changes nothing.
type launchState struct {
	generation uint64
	clock      func() (int64, error)

	mu        sync.Mutex
	changed   chan struct{}
	slot      *os.File
	slotPID   int
	armed     bool
	deadline  int64
	prepared  *os.File
	childPID  int
	decision  launchDecision
	reason    string
	disposals reportNotes[string]
	timer     *time.Timer
	closed    bool

	// armBy is the clock's value by which the slot must arm, armWindow after the state was made; 0
	// where the clock could not be read then.
	armBy int64
}

func newLaunchState(generation uint64, clock func() (int64, error)) *launchState {
	if clock == nil {
		clock = launchreport.MonotonicNow
	}
	s := &launchState{generation: generation, clock: clock, changed: make(chan struct{})}
	if now, err := clock(); err == nil {
		s.armBy = now + armWindow.Nanoseconds()
		s.timer = time.AfterFunc(armWindow, s.tick)
	}
	return s
}

// setSlot records the slot the receiver accepted. The receiver keeps its descriptor.
func (s *launchState) setSlot(slot *os.File, pid int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slot, s.slotPID = slot, pid
	s.notifyLocked()
}

// observe takes one valid packet after the slot, in stream order, and owns its descriptor.
func (s *launchState) observe(message launchreport.Message) {
	keep := false
	defer func() {
		if !keep && message.Process != nil {
			_ = message.Process.Close()
		}
	}()
	now, clockErr := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if clockErr != nil {
		s.disposeLocked(message, "the monotonic clock could not be read: "+clockErr.Error())
		return
	}
	s.settleLocked(now)
	if s.decision != decisionPending {
		s.disposeLocked(message, "processed after the decision ("+s.decision.String()+")")
		return
	}
	switch message.Kind {
	case launchreport.Arm:
		switch {
		case s.slot == nil || message.Sender.PID != s.slotPID:
			s.disposeLocked(message, fmt.Sprintf("arm from pid %d, and the slot is pid %d", message.Sender.PID, s.slotPID))
		case s.armed:
			s.disposeLocked(message, "a second arm")
		case message.Value > now:
			s.disposeLocked(message, fmt.Sprintf("arm at %d, later than the clock's %d", message.Value, now))
		default:
			s.armed, s.deadline = true, message.Value+reportWindow.Nanoseconds()
			if now >= s.deadline {
				s.decideLocked(decisionFallback, "the arm was read after its report window ended")
				return
			}
			if s.timer != nil {
				s.timer.Stop()
			}
			s.timer = time.AfterFunc(time.Duration(s.deadline-now), s.tick)
			s.notifyLocked()
		}
	case launchreport.Prepare:
		switch {
		case message.Sender.PID != s.slotPID:
			s.disposeLocked(message, fmt.Sprintf("prepare from pid %d, and the slot is pid %d", message.Sender.PID, s.slotPID))
			return
		case !s.armed:
			s.disposeLocked(message, "prepare before arm")
			return
		case s.prepared != nil:
			s.disposeLocked(message, "a second prepare")
			return
		}
		child, err := launchreport.ReportedChild(message)
		if err != nil {
			s.disposeLocked(message, "prepare names no live child of the slot: "+err.Error())
			return
		}
		s.prepared, s.childPID, keep = message.Process, child.PID, true
		s.notifyLocked()
	case launchreport.Commit:
		if s.prepared == nil || message.Sender.PID != s.childPID {
			s.disposeLocked(message, fmt.Sprintf("commit from pid %d, which is not the prepared child %d", message.Sender.PID, s.childPID))
			return
		}
		if err := s.checkChildLocked(); err != nil {
			s.decideLocked(decisionRefused, "the prepared child committed, and "+err.Error())
			return
		}
		s.decideLocked(decisionReported, fmt.Sprintf("pid %d committed before its deadline", s.childPID))
	default:
		s.disposeLocked(message, fmt.Sprintf("kind %d after the slot", message.Kind))
	}
}

// invalid takes a packet the receiver read and the transport rejected. Its kernel sender may still be
// authenticated: an invalid packet from the prepared child refuses the report for good.
func (s *launchState) invalid(message launchreport.Message, cause error) {
	if message.Process != nil {
		_ = message.Process.Close()
	}
	now, clockErr := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if clockErr == nil {
		s.settleLocked(now)
	}
	if s.decision == decisionPending && s.prepared != nil && message.Sender.PID == s.childPID && clockErr == nil {
		s.decideLocked(decisionRefused, fmt.Sprintf("the prepared child %d sent an invalid report: %v", s.childPID, cause))
		return
	}
	s.disposeLocked(message, "invalid: "+cause.Error())
}

// end closes pending decision-making when the stream ends or the generation is retired: a report
// that never committed falls back.
func (s *launchState) end(cause string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.decision == decisionPending {
		s.decideLocked(decisionFallback, "the report ended before a commit: "+cause)
	}
}

// tick settles the decision against the clock and wakes every waiter. The receiver's timer calls it at
// the deadline; tests call it after they move the clock.
func (s *launchState) tick() {
	now, err := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.settleLocked(now)
	}
	s.notifyLocked()
}

// close releases the prepared child's descriptor once the generation is retired.
func (s *launchState) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.decision == decisionPending {
		s.decideLocked(decisionFallback, "the generation ended")
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	if s.prepared != nil {
		_ = s.prepared.Close()
	}
	s.notifyLocked()
}

// launchSnapshot is a generation's report state at one moment.
type launchSnapshot struct {
	decision          launchDecision
	reason            string
	armed             bool
	deadline          int64
	slotPID, agentPID int
	slot, agent       *os.File
	// disposals are the packets set aside, shared with the state, not copied; disposalsDropped counts
	// those past maxReportNotes.
	disposals        []string
	disposalsDropped int
	changed          <-chan struct{}
}

// Snapshot returns the state, settled against the clock, without waiting or reading the socket.
func (s *launchState) Snapshot() launchSnapshot {
	if s == nil {
		return launchSnapshot{decision: decisionFallback, reason: "the generation has no report"}
	}
	now, err := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.settleLocked(now)
	}
	snap := launchSnapshot{decision: s.decision, reason: s.reason, armed: s.armed, deadline: s.deadline,
		slotPID: s.slotPID, slot: s.slot, disposals: s.disposals.shared(), disposalsDropped: s.disposals.dropped, changed: s.changed}
	if s.decision != decisionRefused && s.prepared != nil {
		snap.agentPID, snap.agent = s.childPID, s.prepared
	}
	return snap
}

func (s *launchState) settleLocked(now int64) {
	switch {
	case s.decision != decisionPending:
	case s.armed && now >= s.deadline:
		s.decideLocked(decisionFallback, "the report window ended before a commit")
	case !s.armed && s.armBy != 0 && now >= s.armBy:
		s.decideLocked(decisionFallback, fmt.Sprintf("the slot did not arm within %s of the generation's start", armWindow))
	}
}

func (s *launchState) decideLocked(decision launchDecision, reason string) {
	s.decision, s.reason = decision, reason
	if s.timer != nil {
		s.timer.Stop()
	}
	s.notifyLocked()
}

func (s *launchState) notifyLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *launchState) disposeLocked(message launchreport.Message, why string) {
	s.disposals.add(fmt.Sprintf("kind %d from pid %d: %s", message.Kind, message.Sender.PID, why))
}

// checkChildLocked requires the prepared child to be live and still the slot's child.
func (s *launchState) checkChildLocked() error {
	child, err := launchreport.IdentifyProcess(s.prepared)
	if err != nil {
		return fmt.Errorf("the prepared child is no longer live: %w", err)
	}
	slot, err := launchreport.IdentifyProcess(s.slot)
	if err != nil {
		return fmt.Errorf("the slot is no longer live: %w", err)
	}
	if _, parent, _, _, ok, err := readStat("/proc", child.PID); err != nil || !ok || parent != slot.PID {
		return fmt.Errorf("pid %d is no longer the slot %d's child", child.PID, slot.PID)
	}
	return nil
}

// checkReported checks a generation's agent on each admission: the peer must be the held slot's
// prepared child, whose descriptor and the slot's are both still live, whose parent is still the
// slot, and which runs the agent's executable now. A snapshot whose slot prepared no child, and a
// refused one, name no agent.
func (snap launchSnapshot) checkReported(proc string, peer int, agent string) error {
	if snap.agent == nil || snap.slot == nil {
		return fmt.Errorf("the launch report is %s and its slot prepared no child, so no process is the agent", snap.decision)
	}
	child, err := launchreport.IdentifyProcess(snap.agent)
	if err != nil {
		return fmt.Errorf("the reported agent %d is gone: %w", snap.agentPID, err)
	}
	if child.PID != peer {
		return fmt.Errorf("pid %d is not the reported agent, pid %d", peer, child.PID)
	}
	slot, err := launchreport.IdentifyProcess(snap.slot)
	if err != nil {
		return fmt.Errorf("the slot %d of the reported agent is gone: %w", snap.slotPID, err)
	}
	if _, parent, _, _, ok, err := readStat(proc, child.PID); err != nil || !ok || parent != slot.PID {
		return fmt.Errorf("the reported agent %d is no longer the slot %d's child", child.PID, slot.PID)
	}
	exe, err := os.Readlink(filepath.Join(proc, strconv.Itoa(child.PID), "exe"))
	if err != nil {
		return fmt.Errorf("read the executable of the reported agent %d: %w", child.PID, err)
	}
	if exe != agent {
		return fmt.Errorf("the reported agent %d runs %s, not the agent's %s", child.PID, exe, agent)
	}
	if _, err := launchreport.IdentifyProcess(snap.agent); err != nil {
		return fmt.Errorf("the reported agent %d ended during its check: %w", child.PID, err)
	}
	return nil
}

// liveIdentity is the held slot's prepared child and the slot while both descriptors name live
// processes, the child is still the slot's child and it runs the agent's executable: the check of an
// admission, made fresh for each scan of a guard.
func (snap launchSnapshot) liveIdentity(proc, agent string) (agentPID, slotPID int, ok bool) {
	if snap.agent == nil || snap.slot == nil {
		return 0, 0, false
	}
	child, err := launchreport.IdentifyProcess(snap.agent)
	if err != nil {
		return 0, 0, false
	}
	if snap.checkReported(proc, child.PID, agent) != nil {
		return 0, 0, false
	}
	slot, err := launchreport.IdentifyProcess(snap.slot)
	if err != nil {
		return 0, 0, false
	}
	return child.PID, slot.PID, true
}

// inUserNamespaceOf says whether pid runs in the user namespace that held names.
func inUserNamespaceOf(proc string, pid int, held *os.File) (bool, error) {
	var want, got unix.Stat_t
	if err := unix.Fstat(int(held.Fd()), &want); err != nil {
		return false, err
	}
	if err := unix.Stat(filepath.Join(proc, strconv.Itoa(pid), "ns", "user"), &got); err != nil {
		return false, err
	}
	return want.Dev == got.Dev && want.Ino == got.Ino, nil
}
