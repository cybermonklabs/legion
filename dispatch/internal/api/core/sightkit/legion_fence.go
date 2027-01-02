package sightkit

import (
	"context"
	"sync/atomic"

	"github.com/cybermonklabs/legion/dispatch/internal/legion"
)

type FencedWriteKey struct{}

type FencedWrite struct {
	Project     string                                 `json:"-" dispatch:"private"`
	Epoch       int64                                  `json:"-" dispatch:"private"`
	Refused     atomic.Pointer[legion.StaleEpochError] `json:"-" dispatch:"private"`
	CallerEnded atomic.Bool                            `json:"-" dispatch:"private"`
}

func forgetFenceRefusal(ctx context.Context) {
	if write, ok := ctx.Value(FencedWriteKey{}).(*FencedWrite); ok {
		write.CallerEnded.Store(true)
	}
}
