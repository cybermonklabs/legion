//go:build !testhooks

package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type writeAttemptsTestHooks struct{}

func (*writeAttemptsTestHooks) attemptWait(wait time.Duration) time.Duration { return wait }

func (*writeAttemptsTestHooks) AfterWriteConflict(string, *store.Attempt, error) {}
