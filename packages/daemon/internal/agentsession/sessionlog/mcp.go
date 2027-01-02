package sessionlog

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpspec"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// MCPServers is separate from Load: a gateway or history reader may load a session but cannot read its credentials.
func (l *PG) MCPServers(ctx context.Context, sid uuid.UUID) ([]mcpspec.ServerSpec, error) {
	var servers []mcpspec.ServerSpec
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		err := tx.QueryRow(ctx, pg.Read(`select servers from session_mcp_servers where session = $1`, sid)).Scan(&servers)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read MCP servers for %s: %w", sid, err)
	}
	return servers, nil
}

// Pool is the typed connection pool shared by private stores in the harness database.
func (l *PG) Pool() *pg.Pool { return l.pool }
