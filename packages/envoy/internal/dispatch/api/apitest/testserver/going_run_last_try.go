//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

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
