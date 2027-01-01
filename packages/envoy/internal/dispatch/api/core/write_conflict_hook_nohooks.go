//go:build !testhooks

package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type WriteAttemptTraces struct{}

func (*WriteAttemptTraces) Start(int, *store.Attempt) {}

func (*WriteAttemptTraces) End(int, *store.Attempt) (struck bool) { return false }

func (*WriteAttemptTraces) Recovered(*store.Attempt) {}
