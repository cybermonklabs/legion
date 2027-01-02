//go:build !testhooks

package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

type WriteAttemptTraces struct{}

func (*WriteAttemptTraces) Start(int, *store.Attempt) {}

func (*WriteAttemptTraces) End(int, *store.Attempt) {}

func (*WriteAttemptTraces) Recovered(*store.Attempt) {}
