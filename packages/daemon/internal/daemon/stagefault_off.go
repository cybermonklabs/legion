//go:build !legion_stagefault

package daemon

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func stagedSupervision(conns runtime.Conns, specs supervise.Specs, _ *supervisor, _ *slog.Logger) (runtime.Conns, supervise.Specs) {
	return conns, specs
}

func stagedNoInstall(supervise.Claim) bool { return false }

func stagedOwnerFaults(*outbox, []string) {}

func (r *outbox) stagedSweepBlock(context.Context) error { return nil }

func (r *outbox) stagedAgeReadFault(context.Context, pgx.Tx) error { return nil }

func (r *outbox) stagedExecute(ctx context.Context, row record.OutboxRow) error {
	return r.execute(ctx, row)
}
