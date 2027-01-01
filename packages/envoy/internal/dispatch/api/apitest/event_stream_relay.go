//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type refusedAcquires struct {
	Store    *store.Store
	Refusing atomic.Bool
}

var ErrAcquireRefused = errors.New("the test refuses every connection of this pool")

func NewRefusedAcquires(t *testing.T, database *store.Store) *refusedAcquires {
	t.Helper()
	refused := &refusedAcquires{}
	refused.Store = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) {
			if refused.Refusing.Load() {
				return true, ErrAcquireRefused
			}
			return true, nil
		}
	})
	return refused
}
