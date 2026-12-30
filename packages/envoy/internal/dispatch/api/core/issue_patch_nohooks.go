//go:build !testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (*Server) nameIssueWrite(context.Context, pgx.Tx) error { return nil }
