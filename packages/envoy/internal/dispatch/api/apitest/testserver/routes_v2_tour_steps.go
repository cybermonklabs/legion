//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (tour *RouteTour) WriteTwoTasks(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	tour.WritePlan(t, issue, uuid.NewString(), apitest.TourTwoTaskPlan(issue.Document))
	run := uuid.NewString()
	tour.WriteStep(t, issue, run, apitest.TourTaskStart("a", 1))
	return run
}

func (tour *RouteTour) AnsweredWhileTheRowIsHeld(t *testing.T, kind, id string, sending *http.Request, name string) *httptest.ResponseRecorder {
	t.Helper()
	handler, pid := OneConnectionHandler(t, (*api.ServerDepsForTest(tour.Served)))
	holding, err := tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the %s row %s: %v", kind, id, err)
	}
	defer func() {
		if err := holding.Rollback(t.Context()); err != nil {
			t.Errorf("release the %s row %s: %v", kind, id, err)
		}
	}()
	if _, err := holding.Exec(t.Context(), `select id from workflow_nodes where kind = $1 and id = $2 for update`, kind, id); err != nil {
		t.Fatalf("lock the %s row %s: %v", kind, id, err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sending)
		answered <- response
	}()
	response, early := storetest.WaitForQueuedBehind(t, holding, pid, answered)
	if !early {
		t.Fatalf("%s waited on the lock of the record's row: it wrote, where an equal write writes nothing", name)
	}
	return response
}
