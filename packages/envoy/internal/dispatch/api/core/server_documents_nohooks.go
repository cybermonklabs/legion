//go:build !testhooks

package core

import (
	"context"
	"github.com/jackc/pgx/v5"
)

type documentsTestHooks struct{}

func (*documentsTestHooks) BeforeTreeStoreForAPI() (hold func()) { return func() {} }

func (*documentsTestHooks) BeforeAdviceQuery(context.Context, pgx.Tx, string) error { return nil }
