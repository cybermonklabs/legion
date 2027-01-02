//go:build !testhooks

package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type mergeBotTellerTestHooks struct{}

func (mergeBotTellerTestHooks) beforeRepairRead(context.Context, pgx.Tx) error { return nil }
