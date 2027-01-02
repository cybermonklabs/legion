//go:build !testhooks

package statekit

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type DocumentsTestHooks struct{}

func (*DocumentsTestHooks) BeforeTreeStoreForAPI() (hold func()) { return func() {} }

func (*DocumentsTestHooks) BeforeAdviceQuery(context.Context, pgx.Tx, string) error { return nil }
