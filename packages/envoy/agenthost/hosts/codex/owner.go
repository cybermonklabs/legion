package codex

import (
	"context"
	"time"
)

// OwnerConfig is what the owner of one Codex incarnation needs.
type OwnerConfig struct {
	Base        string
	Incarnation Incarnation
	Poll        time.Duration
	Retry       time.Duration
	Run         func(ctx context.Context, thread Thread) error
	Warn        func(string)
}

// RunOwner runs the owner.
func RunOwner(ctx context.Context, c OwnerConfig) error {
	<-ctx.Done()
	return nil
}
