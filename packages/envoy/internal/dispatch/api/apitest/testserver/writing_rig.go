//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type RigWrite func(ctx context.Context, held func()) error

func NewWritingRig(t *testing.T, answer func(run int32, w http.ResponseWriter, r *http.Request, write RigWrite)) *KeyedRig {
	t.Helper()
	return NewWritingRigWith(t, TestServerOptions{}, answer)
}

func NewWritingRigWith(t *testing.T, options TestServerOptions, answer func(run int32, w http.ResponseWriter, r *http.Request, write RigWrite)) *KeyedRig {
	t.Helper()
	var database *store.Store
	rig := NewKeyedRigWith(t, options, apitest.KeyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		answer(run, w, r, func(ctx context.Context, held func()) error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `insert into keyed_rig_writes (run) values ($1)`, run); err != nil {
				return err
			}
			if held != nil {
				held()
			}
			return tx.Commit(ctx)
		})
	})
	database = rig.Database
	if _, err := database.Pool.Exec(context.Background(), `create table keyed_rig_writes (run integer not null)`); err != nil {
		t.Fatalf("create the rig's table: %v", err)
	}
	return rig
}
