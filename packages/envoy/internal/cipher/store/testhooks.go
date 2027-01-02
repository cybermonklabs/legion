package store

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func (db *DB) SetLockingForTest(locking pgmigrate.Locking) { db.locking = locking }

func (db *DB) SetLockingDeadlineForTest(d clock.Deadline) { db.locking.Deadline = d }
