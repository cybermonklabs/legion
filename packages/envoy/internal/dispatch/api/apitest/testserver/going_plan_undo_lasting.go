//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func (w CommandWitness) CarryOutAll(t *testing.T, words string, changes ...agentwire.PlanChange) string {
	t.Helper()
	path, _ := w.Propose(t, words, changes...)
	ticks := make([]apitest.CommandTick, len(changes))
	for i := range changes {
		ticks[i] = apitest.CommandTick{Row: i, Tick: true}
	}
	apitest.RequireCommandStatus(t, "approve "+words, w.Review(t, path, w.ReadPlan(t, path), ticks...), http.StatusOK)
	w.PlannerCarriesOut(t, time.Hour)
	w.RequireRowsDone(t, w.Reaches(t, path, "done"), len(changes))
	return path
}

func (w CommandWitness) Undo(t *testing.T, path string, status int) goingplan.Undo {
	t.Helper()
	return w.UndoKeyed(t, path, "", status)
}

func (w CommandWitness) UndoKeyed(t *testing.T, path, key string, status int) goingplan.Undo {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path+"/reversal", nil)
	if key != "" {
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	res := httptest.NewRecorder()
	w.Alice.ServeHTTP(res, req)
	apitest.RequireCommandStatus(t, "undo the run", res, status)
	if apitest.Replayed(res) {
		t.Fatalf("the Undo under %q was answered from its key: %s", key, res.Body)
	}
	if status != http.StatusOK {
		return goingplan.Undo{}
	}
	return apitest.DecodeBody[goingplan.Undo](t, res)
}
