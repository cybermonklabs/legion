package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestSelectedTaskStopRefusesOldDispatchBeforeOrdinaryClose(t *testing.T) {
	t.Parallel()
	const issue, task = "LEGION-208", "work"
	const base = "/api/v2/issues/" + issue
	const stopPath = base + "/tasks/" + task + "/release/stop"
	var stops, closes atomic.Int32
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var value any
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base+"/workflow":
			value = dispatch.WorkflowSnapshot{Issue: issue, Project: testDispatchProject, Revision: 1,
				Plan:  &dispatch.WorkflowPlan{ID: "selected"},
				Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, TeamRun: "original-team", Attempt: "original-attempt"}}}
		case r.Method == http.MethodPost && r.URL.Path == stopPath:
			stops.Add(1)
			w.WriteHeader(http.StatusNotFound)
			value = Failure{Code: "NO_ROUTE", Error: "no route for POST " + stopPath}
		case r.Method == http.MethodPost && r.URL.Path == base+"/tasks/"+task+"/release/close":
			closes.Add(1)
			value = dispatch.TaskRelease{Task: task, ReleaseID: "ordinary-release", ClosedAt: new(time.Now().UTC())}
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			value = Failure{Code: "NO_ROUTE", Error: "no route for " + r.Method + " " + r.URL.Path}
		}
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("write old Dispatch reply: %v", err)
		}
	}))
	defer old.Close()
	h, facts, _ := planHarness(t, func(options *Options) {
		options.Dispatch = dispatch.New(old.URL, DaemonAPIVersion(), old.Client().Transport)
	})
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	response := stopTask(h, architect.grant(t), issue, task)
	refused(t, response, http.StatusBadGateway, "DISPATCH_UNAVAILABLE")
	if stops.Load() != 1 || closes.Load() != 0 || len(facts.recorded()) != 0 {
		t.Fatalf("old Dispatch saw %d direct stops and %d ordinary closes, daemon recorded %d facts, want 1, 0, 0",
			stops.Load(), closes.Load(), len(facts.recorded()))
	}
}
