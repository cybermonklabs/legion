//go:build !legion_stagefault

package launcherconn

import (
	"context"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func stagedBacklogShutdown(context.Context, *slog.Logger, *Session, shimwire.Frame) (func(shimwire.Frame), error) {
	return nil, nil
}
