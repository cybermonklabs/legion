package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// architectOutOfTries tells nobody yet.
func (w *workflowRuntime) architectOutOfTries(*store.Store) func(context.Context, supervise.Claim, supervise.NewTriesSpent) error {
	return func(context.Context, supervise.Claim, supervise.NewTriesSpent) error { return nil }
}
