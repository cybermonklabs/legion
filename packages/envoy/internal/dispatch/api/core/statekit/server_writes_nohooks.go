//go:build !testhooks

package statekit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type WritesTestHooks struct{}

func (*WritesTestHooks) WaitOfNextAttempt(drawn time.Duration) time.Duration { return drawn }

func (*WritesTestHooks) RunAfterWriteConflict(string, *store.Attempt, error) {}
