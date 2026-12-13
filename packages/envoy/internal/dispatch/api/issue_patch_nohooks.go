//go:build !testhooks

package api

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// nameIssueWrite does nothing and answers nil: the production build sends no statement to name an
// issue write's transaction.
func (*server) nameIssueWrite(context.Context, pgx.Tx) error { return nil }
