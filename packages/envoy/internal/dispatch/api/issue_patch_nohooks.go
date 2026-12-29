//go:build !testhooks

package api

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (*server) nameIssueWrite(context.Context, pgx.Tx) error { return nil }
