//go:build !testhooks

package core

import (
	"time"
)

type writesTestHooks struct{}

func (*writesTestHooks) WaitOfNextAttempt(drawn time.Duration) time.Duration { return drawn }

func (*writesTestHooks) RunAfterWriteConflict(string, error) {}
