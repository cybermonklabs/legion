package reaper

import (
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/procreap"
)

// The normal end of a generation, and why it is not a reading of the whole instance.
//
// The reaper lives inside the session's instance, because that is what makes the instance's fork
// rights close when the reaper exits. But then the instance's own `populated` is 1 for as long as
// the reaper is alive, so "the instance reads empty" is a question the reaper can never answer
// about itself. Asking it anyway would produce a report that is permanently false, and waiting
// for it would never finish.
//
// So the normal path proves the thing that is actually in question — that every call and every
// descendant of one is gone — and leaves the whole-instance reading to an observer that is not
// inside it:
//
//  1. Seal admission, so no new call can be launched into this generation.
//  2. End every call leaf, one at a time. The reaper is in none of them.
//  3. Reap: wait for each child the reaper started, which it can do because it is their parent.
//  4. Prove no child of this reaper is alive and no descendant of one remains, and that every
//     call leaf reads empty.
//  5. Report that under the drain challenge, then exit. Only after it has exited can a separate
//     trusted observer read the instance itself as empty.
//
// ErrNotSealed is a report asked for before admission was sealed. A reading taken while a new
// call could still be launched proves nothing about the moment after it.
var ErrNotSealed = errors.New("reaper: admission is not sealed, so an emptiness reading cannot hold")

// Seal closes admission for this generation. A claim or a launch after it is refused, so the set
// of calls that can exist is fixed before anything is ended or counted.
func (s *Supervisor) Seal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sealed = true
}

// Sealed says whether admission is closed.
func (s *Supervisor) Sealed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sealed
}

// callsEnded is the normal path's evidence: admission is sealed, no child this reaper started is
// still alive, no descendant of one remains, and every call leaf reads empty. It says nothing
// about the instance as a whole, which still holds the reaper.
func (s *Supervisor) callsEnded() (bool, error) {
	s.leaves.RLock()
	defer s.leaves.RUnlock()
	s.mu.Lock()
	if !s.sealed {
		s.mu.Unlock()
		return false, ErrNotSealed
	}
	type held struct {
		child Child
		leaf  *Instance
	}
	calls := make([]held, 0, len(s.attempts))
	for _, at := range s.attempts {
		if at.state == StateStarted {
			calls = append(calls, held{child: at.child, leaf: at.leaf})
		}
	}
	s.mu.Unlock()

	for _, call := range calls {
		// The child itself, by pid and start time, so a reused pid cannot read as this child.
		if procreap.Alive(call.child.PID, call.child.Start) {
			return false, nil
		}
		// A descendant of it, which a kill of the leaf must also have ended.
		if descendants, err := procreap.Descendants(call.child.PID); err != nil {
			return false, fmt.Errorf("reaper: read the descendants of %d: %w", call.child.PID, err)
		} else if len(descendants) > 0 {
			return false, nil
		}
		if call.leaf == nil {
			continue
		}
		empty, err := call.leaf.Empty()
		if err != nil {
			return false, err
		}
		if !empty {
			return false, nil
		}
	}
	return true, nil
}
