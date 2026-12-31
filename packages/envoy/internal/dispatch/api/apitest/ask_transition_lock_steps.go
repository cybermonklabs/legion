//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const SettledRowStatement = "update asks set state = $2,"

func RunOwnerLockStep(issue *string) StoreStep {
	return StoreStep{
		Name: "the owner lock", Order: OwnerStep,
		Hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, run StoreWriterRun) {
			t.Helper()
			OwnerLockStep(store.IssueOwner(*issue)).Hold(t, ctx, holder, run)
		},
		At: store.OwnerLockStatement,
	}
}
