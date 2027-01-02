//go:build testhooks

package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type mergeBotTellerTestHooks struct {
	repairRead func(context.Context, pgx.Tx) error
}

func (h mergeBotTellerTestHooks) beforeRepairRead(ctx context.Context, tx pgx.Tx) error {
	if h.repairRead == nil {
		return nil
	}
	return h.repairRead(ctx, tx)
}
