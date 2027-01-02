//go:build !testhooks

package storetest

import (
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func setLockingDeadline(*store.Store, clock.Deadline) {}
