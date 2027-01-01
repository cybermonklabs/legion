//go:build !testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type documentsTestHooks struct{}

func (*documentsTestHooks) beforeAdviceQuery(context.Context, pgx.Tx, string) error { return nil }
