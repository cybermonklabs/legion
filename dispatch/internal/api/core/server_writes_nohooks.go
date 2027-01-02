//go:build !testhooks

package core

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type writesTestHooks struct{}

func (*writesTestHooks) WaitOfNextAttempt(drawn time.Duration) time.Duration { return drawn }

func (*writesTestHooks) RunAfterWriteConflict(string, *store.Attempt, error) {}
