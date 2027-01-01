package conversations

import (
	"context"

	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func (s *Server) resumeStoppedDefinitions(ctx context.Context) {
	if s.Deps.RewriteDefine == nil {
		return
	}
	if err := core.RunSweep(ctx, "stopped Defines", func() error { return s.resumeEachStoppedDefinition(ctx) }); err != nil {
		slog.Warn("dispatch: read the stopped Defines to resume", "error", err)
	}
}

func (s *Server) resumeEachStoppedDefinition(ctx context.Context) error {
	type stopped struct{ ID, Person string }
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select id::text, person from definitions d where `+graphkit.PendingDefinition+` and `+conversationkit.StoppedRun("d", graphkit.Of(s.Server).DefineBound())+`
		order by heartbeat_at limit $1`, conversationkit.Of(s.Server).SweepBatchSize())
	if err != nil {
		return err
	}
	batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[stopped])
	if err != nil {
		return err
	}
	for _, row := range batch {
		if core.SweepStopped(ctx) {
			return core.ErrSweepCutoff
		}
		resumed := graphkit.Of(s.Server).ResumeDefinition(ctx, row.ID, row.Person)
		if err := core.SweepPassError(ctx, resumed); err != nil {
			slog.Warn("dispatch: resume a stopped Define", append([]any{"definition", row.ID}, apirefusal.LogFields(err)...)...)
		} else if resumed != nil {
			return core.ErrSweepCutoff
		}
	}
	return nil
}
