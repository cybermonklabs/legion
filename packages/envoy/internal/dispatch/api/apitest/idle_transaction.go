//go:build testhooks

package apitest

import (
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const IdleBoundSetting = "idle_in_transaction_session_timeout"

const ShortIdleBound = 500 * time.Millisecond

func WithShortIdleBound(t *testing.T, database *store.Store, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		if tracer != nil {
			config.ConnConfig.Tracer = tracer
		}
		if _, bounded := config.ConnConfig.RuntimeParams[IdleBoundSetting]; bounded {
			config.ConnConfig.RuntimeParams[IdleBoundSetting] = strconv.FormatInt(ShortIdleBound.Milliseconds(), 10)
		}
	})
}
