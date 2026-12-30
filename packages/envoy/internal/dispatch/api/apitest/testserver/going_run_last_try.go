//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (w CommandWitness) LastTryOf(t *testing.T, path string) {
	t.Helper()
	apitest.SeedExec(t, w.Db, "make this the run's last try", `update going_runs set kills = 2 where id = $1::uuid`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
}

func (w CommandWitness) ApproveAll(t *testing.T, words string, keys ...string) string {
	t.Helper()
	changes, ticks := make([]agentwire.PlanChange, len(keys)), make([]apitest.CommandTick, len(keys))
	for i, key := range keys {
		changes[i], ticks[i] = apitest.GoingClose(t, key), apitest.CommandTick{Row: i, Tick: true}
	}
	path, _ := w.Propose(t, words, changes...)
	apitest.RequireCommandStatus(t, "approve "+words, w.Review(t, path, w.ReadPlan(t, path), ticks...), http.StatusOK)
	return path
}
