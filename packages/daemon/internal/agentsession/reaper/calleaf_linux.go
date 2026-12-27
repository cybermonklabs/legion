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
// Emptiness is still read at the session instance, because `populated` is hierarchical: it is 1
// while any leaf below holds a process. So one reading covers every call.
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

// removeCallLeaf takes away an attempt's leaf once its child has gone. An empty leaf left behind
// would accumulate; one that still holds a process is left alone and says so.
func removeCallLeaf(leaf *Instance) error {
	if leaf == nil {
		return nil
	}
	path := leaf.Path()
	err := leaf.Close()
	if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return errors.Join(err, fmt.Errorf("reaper: remove the call's cgroup %s: %w", path, rmErr))
	}
	return err
}

// KillCalls ends every process in this generation's call leaves, one leaf at a time. It never
// kills the session instance itself, so nothing outside the calls — the reaper above all — can be
// ended by it. A reaper that killed the tree it sits in could not report afterwards, and the
// evidence would die with the witness.
func (s *Supervisor) KillCalls() error {
	s.mu.Lock()
	leaves := make([]*Instance, 0, len(s.attempts))
	for _, at := range s.attempts {
		if at.leaf != nil {
			leaves = append(leaves, at.leaf)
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
