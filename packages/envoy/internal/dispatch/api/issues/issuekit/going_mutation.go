package issuekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *Server) GoingIssueCommit(ctx context.Context, kind string, before model.Issue, key string, status int) func(context.Context, pgx.Tx) error {
	m := core.GoingMutation(ctx)
	if m == nil {
		return nil
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		after, err := s.LoadIssue(ctx, tx, key)
		if err != nil {
			return err
		}
		return m.KeepIssue(ctx, tx, kind, before, after, status)
	}
}
