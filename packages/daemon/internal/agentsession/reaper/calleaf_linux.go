package reaper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// Each call's tool runs in a leaf of its own under the session's pinned instance, and the reaper
// is never in any of them.
//
// Two rules make that necessary rather than tidy. A reaper inside the tree it ends would be
// killed by its own kill, and could not then report what it saw, so the evidence would die with
// the witness. And a tool cloned straight into its own leaf has no window in which it could fork
// outside the group: a process written to cgroup.procs after it exists has already had one, and a
// descendant made in that window survives a kill of the group.
//
// The drain reads each call leaf, never the session instance: the instance holds the reaper, so
// its `populated` can never reach 0 while the reaper is alive to report it.
const callLeafPrefix = "call-"

// callLeaf makes and pins this attempt's own leaf under the session instance.
func (s *Supervisor) callLeaf(id uuid.UUID) (*Instance, error) {
	s.mu.Lock()
	instance := s.instance
	s.mu.Unlock()
	if instance == nil {
		return nil, nil
	}
	path := filepath.Join(instance.Path(), callLeafPrefix+id.String())
	if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("reaper: make the call's cgroup %s: %w", path, err)
	}
	leaf, err := Pin(path)
	if err != nil {
		return nil, err
	}
	return leaf, nil
}

// retireCallLeaf takes away an attempt's leaf once nothing is left in it. A call that returns
// while leaving a process behind keeps its leaf, pinned under the attempt, so the kill still
// ends it and the drain still reads it. Removing it on the child's exit alone would drop the
// group a survivor is in, and the drain would then report ended while that process ran — a
// silent pass, which is worse than a wrong answer because nothing looks wrong.
//
// It answers whether the leaf was retired. A leaf that is not retired stays the attempt's.
func retireCallLeaf(leaf *Instance) (bool, error) {
	if leaf == nil {
		return true, nil
	}
	empty, err := leaf.Empty()
	if err != nil {
		return false, err
	}
	if !empty {
		return false, nil
	}
	path := leaf.Path()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("reaper: remove the call's cgroup %s: %w", path, err)
	}
	return true, leaf.Close()
}

func (s *Supervisor) retireEndedLeaves() {
	s.leaves.Lock()
	defer s.leaves.Unlock()
	s.mu.Lock()
	held := make(map[uuid.UUID]*Instance)
	for id, at := range s.attempts {
		if at.leaf != nil && !at.inFlight {
			held[id] = at.leaf
		}
	}
	s.mu.Unlock()
	for id, leaf := range held {
		retired, err := retireCallLeaf(leaf)
		if err != nil {
			s.logf("reaper: %v", err)
		}
		if !retired {
			continue
		}
		s.mu.Lock()
		if at, ok := s.attempts[id]; ok && at.leaf == leaf {
			at.leaf, at.leafGone = nil, true
		}
		s.mu.Unlock()
	}
}

// KillCalls ends every process in this generation's call leaves, one leaf at a time. It never
// kills the session instance itself, so nothing outside the calls — the reaper above all — can be
// ended by it. A reaper that killed the tree it sits in could not report afterwards, and the
// evidence would die with the witness.
//
// The leaf of a launch in flight is killed too. A clone made after the kill escapes it, which is
// why callsEnded answers not ended while the launch is in flight; the next kill reaches that
// child in the attempt's own leaf.
func (s *Supervisor) KillCalls() error {
	s.leaves.RLock()
	defer s.leaves.RUnlock()
	s.mu.Lock()
	leaves := make([]*Instance, 0, len(s.attempts))
	for _, at := range s.attempts {
		for _, leaf := range []*Instance{at.leaf, at.flightLeaf} {
			if leaf != nil {
				leaves = append(leaves, leaf)
			}
		}
	}
	self := s.instance
	s.mu.Unlock()
	if self == nil {
		return fmt.Errorf("%w: this generation pinned no cgroup", ErrNoInstance)
	}
	var errs []error
	for _, leaf := range leaves {
		if err := leaf.Kill(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
