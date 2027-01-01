//go:build testhooks

package apitest

import (
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// TitleOfIssue is the statement that reads an issue's title by its key.
const TitleOfIssue = "select title from issues where key = $1"
