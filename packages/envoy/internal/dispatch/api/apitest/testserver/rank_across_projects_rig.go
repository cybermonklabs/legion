//go:build testhooks

package testserver

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func NewCrossRankRig(t *testing.T, trace *apitest.CrossRankTrace) *apitest.CrossRankRig {
	t.Helper()
	if trace == nil {
		trace = apitest.NewCrossRankTrace(nil)
	}
	h, db, _ := NewTestServer(t, TestServerOptions{Settle: time.Hour, Tracer: trace})
	return &apitest.CrossRankRig{T: t, H: h, Db: db, Projects: map[string]bool{}, Trace: trace}
}
