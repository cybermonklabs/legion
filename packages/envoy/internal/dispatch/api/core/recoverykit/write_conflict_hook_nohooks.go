//go:build !testhooks

package recoverykit

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type WriteAttemptTraces struct{}

func (*WriteAttemptTraces) Start(int, *store.Attempt) {}

func (*WriteAttemptTraces) End(int, *store.Attempt) {}

func (*WriteAttemptTraces) Recovered(*store.Attempt) {}
