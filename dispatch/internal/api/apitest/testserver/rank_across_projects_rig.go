//go:build testhooks

package testserver

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func NewCrossRankRig(t *testing.T, trace *apitest.CrossRankTrace) *apitest.CrossRankRig {
	t.Helper()
	if trace == nil {
		trace = apitest.NewCrossRankTrace(nil)
	}
	h, db, _ := NewTestServer(t, TestServerOptions{Settle: time.Hour, Tracer: trace})
	return &apitest.CrossRankRig{T: t, H: h, Db: db, Projects: map[string]bool{}, Trace: trace}
}

func CrossRankElsewhere(r *apitest.CrossRankRig) *apitest.CrossRankRig {
	r.T.Helper()
	other := *r
	other.H, _, _ = NewTestServer(r.T, TestServerOptions{Store: storetest.Reopened(r.T, r.Db, func(*pgxpool.Config) {}), Settle: time.Hour})
	return &other
}
