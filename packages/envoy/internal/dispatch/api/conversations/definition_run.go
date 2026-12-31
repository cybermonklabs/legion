package conversations

import (
	"context"

	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func (s *Server) resumeStoppedDefinitions(ctx context.Context) {
	if s.Deps.RewriteDefine == nil || core.SweepStopped(ctx) {
		return
	}
	type stopped struct{ ID, Person string }
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select id::text, person from definitions d where `+core.PendingDefinition+` and `+core.StoppedRun("d", s.DefineBound())+`
		order by heartbeat_at limit $1`, s.SweepBatchSize())
	var batch []stopped
	if err == nil {
		batch, err = pgx.CollectRows(rows, pgx.RowToStructByPos[stopped])
	}
	if err != nil {
		if err := core.SweepPassError(ctx, err); err != nil {
			slog.Warn("dispatch: read the stopped Defines to resume", "error", err)
		}
		return
	}
	for _, row := range batch {
		if core.SweepStopped(ctx) {
			return
		}
		if err := s.ResumeDefinition(ctx, row.ID, row.Person); err != nil {
			slog.Warn("dispatch: resume a stopped Define", append([]any{"definition", row.ID}, apirefusal.LogFields(err)...)...)
		}
	}
}
