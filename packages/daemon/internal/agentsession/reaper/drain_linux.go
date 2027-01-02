package reaper

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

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

// The seal is kept beside the socket, so a reaper that restarts on this socket is as sealed as
// the one that sealed it. A seal held in memory alone would be forgotten by a restart, and the
// restarted reaper would then claim and launch into a generation whose drain had already fixed
// the calls it covers: the log could close the rights that drain covered while a launch of them
// still cloned.
const sealName = "sealed.json"

func sealPath(socket string) string { return filepath.Join(filepath.Dir(socket), sealName) }

type sealRecord struct {
	Generation int64 `json:"generation"`
}

// Seal closes admission for this generation. A claim or a launch after it is refused, so the set
// of calls that can exist is fixed before anything is ended or counted.
//
// The seal is on disk, file and directory synced, before it takes effect and before it is
// answered. One that cannot be written is returned and changes nothing: callsEnded still answers
// ErrNotSealed, because a seal that a restart would forget cannot hold an emptiness reading.
// Sealing again is idempotent.
func (s *Supervisor) Seal() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return nil
	}
	body, err := json.Marshal(sealRecord{Generation: s.generation})
	if err != nil {
		return fmt.Errorf("reaper: seal: %w", err)
	}
	if err := replaceDurably(s.sealPath, body, "seal"); err != nil {
		return err
	}
	s.sealed = true
	return nil
}

// readSeal says whether an earlier reaper on this socket sealed the generation. Anything at the
// path is a seal: the record is written whole by a rename, so a seal that was never answered left
// nothing there, and a reader that cannot tell refuses more rather than less. A path that cannot
// be read at all is an error, never an unsealed generation.
func readSeal(path string) (bool, error) {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("reaper: read the seal: %w", err)
	}
}

// Sealed says whether admission is closed.
func (s *Supervisor) Sealed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sealed
}

// errCallUnobservable is a drain that cannot read some call this generation cloned: a leaf a
// restarted reaper could not read again, or a clone whose child was never named and whose leaf
// is not held. Neither is an answer that the calls ended, and neither is a reading that they did
// not: callsEnded says it could not see, and no observation is kept for it.
var errCallUnobservable = errors.New("reaper: a call of this generation cannot be observed")

// callsEnded is the normal path's evidence: admission is sealed, no launch is in flight, no child
// this reaper started is still alive, no descendant of one remains, and every call leaf this
// reaper holds reads empty. It says nothing about the instance as a whole, which still holds the
// reaper.
//
// It reads every leaf the reaper holds, whatever the attempt's state: a started call's, a failed
// exec's that could not be retired, and one a restarted reaper pinned again from its journal. A
// child is checked by pid only where one is recorded: a failed exec or an attempt whose started
// line was lost names none, and its leaf is what covers it. A clone covered by none of these —
// no child named, no leaf held, no leaf the kernel removed, not a failed exec — and a leaf that
// could not be read are errCallUnobservable, never an empty answer.
func (s *Supervisor) callsEnded() (bool, error) {
	s.leaves.RLock()
	defer s.leaves.RUnlock()
	s.mu.Lock()
	if !s.sealed {
		s.mu.Unlock()
		return false, ErrNotSealed
	}
	if s.journalLost != nil {
		// The attempts this reaper holds are not every call its generation cloned, so no
		// reading of them covers the generation.
		s.mu.Unlock()
		return false, fmt.Errorf("%w: %w", errCallUnobservable, s.journalLost)
	}
	var children []Child
	var leaves []*Instance
	var unobservable []error
	for id, at := range s.attempts {
		// A launch past its durable clone mark whose Start has not returned may clone at any
		// moment, into a leaf a kill already passed over, so nothing read now can cover it. The
		// drain asks again once Start has returned and the child, if any, is in a leaf it kills.
		// TestADrainWaitsForALaunchPastItsCloneMark fails without this check.
		if at.inFlight {
			s.mu.Unlock()
			return false, nil
		}
		if at.leafUnread != nil {
			unobservable = append(unobservable, at.leafUnread)
		}
		// A failed exec's clone was reaped by Start before its exec could run anything, so it
		// made no process that outlives it. Any other clone is covered only by its child, named
		// so it can be checked, or by its leaf, held to be read or removed by the kernel.
		if at.cloned && at.state != StateFailed && at.child.PID <= 0 && at.leaf == nil && at.flightLeaf == nil && !at.leafGone {
			unobservable = append(unobservable, fmt.Errorf("attempt %s (%s) cloned, names no child, and holds no leaf to read", id, at.state))
		}
		if at.child.PID > 0 {
			children = append(children, at.child)
		}
		for _, leaf := range []*Instance{at.leaf, at.flightLeaf} {
			if leaf != nil {
				leaves = append(leaves, leaf)
			}
		}
	}
	s.mu.Unlock()
	if len(unobservable) > 0 {
		return false, fmt.Errorf("%w: %w", errCallUnobservable, errors.Join(unobservable...))
	}

	for _, child := range children {
		// The child itself, by pid and start time, so a reused pid cannot read as this child.
		if procreap.Alive(child.PID, child.Start) {
			return false, nil
		}
		// A descendant of it, which a kill of the leaf must also have ended.
		if descendants, err := procreap.Descendants(child.PID); err != nil {
			return false, fmt.Errorf("reaper: read the descendants of %d: %w", child.PID, err)
		} else if len(descendants) > 0 {
			return false, nil
		}
	}
	for _, leaf := range leaves {
		empty, err := leaf.Empty()
		if err != nil {
			return false, err
		}
		if !empty {
			return false, nil
		}
	}
	return true, nil
}
