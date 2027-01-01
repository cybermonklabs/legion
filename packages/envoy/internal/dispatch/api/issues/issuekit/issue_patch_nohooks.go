//go:build !testhooks

package issuekit

import (
	"context"
	"github.com/jackc/pgx/v5"
)

func (*Server) nameIssueWrite(context.Context, pgx.Tx) error { return nil }
