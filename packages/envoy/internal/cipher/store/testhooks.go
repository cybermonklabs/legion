package store

import "github.com/cybermonklabs/legion/packages/envoy/clock"

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }
