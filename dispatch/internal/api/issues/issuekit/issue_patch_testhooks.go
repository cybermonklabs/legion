//go:build testhooks

package issuekit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const IssuePatchApplicationName = "dispatch-issue-patch"

func (s *Server) nameIssueWrite(ctx context.Context, tx pgx.Tx) error {
	if !s.Deps.TestHooks.Enabled {
		return nil
	}
	if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, s.Deps.Store.Pool.SessionName(IssuePatchApplicationName)); err != nil {
		return fmt.Errorf("name the transaction: %w", err)
	}
	return nil
}
