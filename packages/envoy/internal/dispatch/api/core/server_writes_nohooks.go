//go:build !testhooks

package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type writesTestHooks struct{}

func (*writesTestHooks) WaitOfNextAttempt(drawn time.Duration) time.Duration { return drawn }

func (*writesTestHooks) RunAfterWriteConflict(string, *store.Attempt, error) {}

func (*writesTestHooks) RunAfterGoingObserve(context.Context, string) {}
