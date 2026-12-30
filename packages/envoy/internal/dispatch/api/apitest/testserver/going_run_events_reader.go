//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w CommandWitness) Tell(t *testing.T, path string, frames ...goingrun.Frame) {
	t.Helper()
	run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	for _, frame := range frames {
		apitest.SeedExec(t, w.Db, "give the run an event", `insert into going_run_events (run_id, sequence, name, data, created_at)
			select $1::uuid, coalesce(max(sequence), 0) + 1, $2, $3::jsonb, now() from going_run_events where run_id = $1::uuid`,
			run, frame.Name, string(frame.Data))
	}
	api.ServerGoingRunEventsForTest(w.Server).Notify(run)
}

func (w CommandWitness) Stop(t *testing.T, path string) {
	t.Helper()
	apitest.RequireCommandStatus(t, "stop the run", apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/state",
		map[string]string{"state": "stopped"}, ""), http.StatusOK)
}

func (w CommandWitness) OpenEvents(t *testing.T, path, token string) <-chan string {
	t.Helper()
	handler := w.Alice
	if token != "" {
		handler = w.Handler
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+path+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		t.Fatalf("open the run's events: HTTP %d", res.StatusCode)
	}
	told := make(chan string, 64)
	go func() {
		defer close(told)
		apitest.EachToldEvent(res.Body, func(event string) { told <- event })
	}()
	return told
}

func (w CommandWitness) ReadThrough(t *testing.T, path, result string) {
	t.Helper()
	apitest.SeedExec(t, w.Db, "keep a tool result of the run", `insert into going_run_steps (run_id, step, kind, body, note)
		values ($1::uuid, 90, $2, jsonb_build_object('result', $3::text), 'Read an issue')`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), agentwire.StepTool, result)
}
