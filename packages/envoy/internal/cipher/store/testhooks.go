package store

import "github.com/sjawhar/envoy/clock"

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }
