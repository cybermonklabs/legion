//go:build testhooks

package issuekit

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const IssuePatchApplicationName = "dispatch-issue-patch"

func (s *Server) nameIssueWrite(ctx context.Context, tx pgx.Tx) error {
	settings := s.issueWriteSettings()
	if settings == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, settings); err != nil {
		return fmt.Errorf("name the transaction: %w", err)
	}
	return nil
}

func (s *Server) issueWriteSettings() string {
	if !s.Deps.TestHooks.Enabled {
		return ""
	}
	return "select set_config('application_name', " + store.QuoteLiteral(s.Deps.Store.Pool.SessionName(IssuePatchApplicationName)) + ", true)"
}
