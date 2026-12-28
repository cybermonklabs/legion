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

func stagedOwnerFaults(r *outbox, environ []string) {
	if path, ok := envValue(environ, "OWNER_FAULTS_FILE"); ok {
		r.log.Warn("OWNER_FAULTS_FILE is set, but this daemon was built without the legion_stagefault tag, so it injects no owner faults",
			"owner_faults_file", path)
	}
}

func (r *outbox) stagedSweepBlock(context.Context) error { return nil }

func (r *outbox) stagedAgeReadFault(context.Context, pgx.Tx) error { return nil }

func (r *outbox) stagedExecute(ctx context.Context, row record.OutboxRow) error {
	return r.execute(ctx, row)
}
