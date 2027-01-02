//go:build !legion_stagefault

package daemon

import (
	"context"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func stagedSupervision(conns runtime.Conns, specs supervise.Specs, _ *supervisor, _ *slog.Logger) (runtime.Conns, supervise.Specs) {
	return conns, specs
}

func stagedNoInstall(supervise.Claim) bool { return false }

func stagedBacklogRead(dispatch.WorkflowSnapshot, string) bool { return false }

func stagedBacklogStopContext(ctx context.Context, _ dispatch.WorkflowSnapshot, _, _ int64) context.Context {
	return ctx
}

func stagedBacklogStart(string, record.OutboxRow) (string, claim.Token) { return "", "" }
