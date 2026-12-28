package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARefusalOfAnotherIssuesRecordNamesNoHiddenIssue: a daemon writes a step and a plan under the ids of records that an
// issue of another project holds. The refusal names that issue while its project is public, which is the control, and calls
// it an issue of another project once it is private. The kept refusal of a keyed write does not bring the name back.
func TestARefusalOfAnotherIssuesRecordNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	const project, other = brokerTestProject, otherControllerProject
	rig := newControllerAPIRig(t, testServerOptions{})
	issue := rig.issue(t, project, "An issue of the daemon's project", nil).Key
	holder := rig.issue(t, other, "An issue of another project", nil).Key
	records := []struct {
		kind, path string
		code       apicode.Code
		body       func(project string) map[string]any
	}{
		{"step", "/steps/" + uuid.NewString(), apicode.StepOtherIssue, func(project string) map[string]any {
			return retroIdentity(daemonSessionOf(project), 1)
		}},
		{"plan", "/plans/" + uuid.NewString(), apicode.PlanOtherIssue, func(project string) map[string]any {
			return map[string]any{"actor": daemonSessionOf(project), "generation": 1, "source": "default",
				"tasks": []map[string]any{{"id": "default", "needs": []string{}, "steps": []string{"planner", "implementer"}}}}
		}},
	}
	refusal := func(when, kind, path, key string, code apicode.Code, body map[string]any) string {
		t.Helper()
		request := rig.caller.presenting(t, http.MethodPut, "/api/v2/issues/"+issue+path, "daemon-"+project, body)
		if key != "" {
			request.Header.Set("Idempotency-Key", key)
		}
		response := rig.serve(request)
		name, status, _ := codePair(apiV2, code)
		if response.Code != status || !strings.Contains(response.Body.String(), name) {
			t.Fatalf("%s the write of the other issue's %s answers %d %s, want %d %s", when, kind, response.Code, response.Body, status, name)
		}
		return response.Body.String()
	}
	for _, record := range records {
		requireTaken(t, "write the "+record.kind+" of "+holder, rig.send(t, "daemon-"+other, http.MethodPut,
			"/api/v2/issues/"+holder+record.path, record.body(other)), http.StatusOK)
		for _, key := range []string{"", "kept-" + record.kind} {
			if words := refusal("while every project is public", record.kind, record.path, key, record.code, record.body(project)); !strings.Contains(words, holder) {
				t.Errorf("while every project is public the refusal does not name %s: %s", holder, words)
			}
		}
	}

	seedExec(t, rig.database, "make "+other+" private", `update projects set visibility = 'private' where key = $1`, other)
	refusedHidden := func(kind, path string, code apicode.Code, body map[string]any) {
		t.Helper()
		if words := refusal("once it is private", kind, path, "", code, body); strings.Contains(words, holder) || !strings.Contains(words, hiddenIssueHolder) {
			t.Errorf("once %s is private the refusal of the %s reads %s, want it to call the issue %q", other, kind, words, hiddenIssueHolder)
		}
	}
	for _, record := range records {
		refusedHidden(record.kind, record.path, record.code, record.body(project))
		request := rig.caller.presenting(t, http.MethodPut, "/api/v2/issues/"+issue+record.path, "daemon-"+project, record.body(project))
		request.Header.Set("Idempotency-Key", "kept-"+record.kind)
		if repeat := rig.serve(request); strings.Contains(repeat.Body.String(), holder) {
			t.Errorf("once %s is private the repeat of the kept refusal of the %s names %s: %d %s", other, record.kind, holder, repeat.Code, repeat.Body)
		}
	}
	refusedHidden("step, by a write that does not name its identity,", records[0].path+"/experiment", records[0].code, map[string]any{
		"actor": daemonSessionOf(project), "experiment": "draw", "variant": "first",
	})
}

// TestAWriteBesideAHiddenIssuesRecordIsRefused: a daemon writes a step while the write that makes the step of that id on
// an issue hidden from it is open. The daemon's write waits for that one, and then answers the refusal of another issue's
// step without its name.
func TestAWriteBesideAHiddenIssuesRecordIsRefused(t *testing.T) {
	t.Parallel()
	const project, other = brokerTestProject, otherControllerProject
	rig := newControllerAPIRig(t, testServerOptions{})
	issue := rig.issue(t, project, "An issue of the daemon's project", nil).Key
	holder := rig.issue(t, other, "An issue of another project", nil).Key
	seedExec(t, rig.database, "make "+other+" private", `update projects set visibility = 'private' where key = $1`, other)

	held, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the write of %s: %v", holder, err)
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	step := uuid.NewString()
	if _, _, err := workflowstore.PutStep(t.Context(), held, workflowstore.StepWrite{
		ID: step, Issue: holder, Project: new(other), Task: new("default"), Place: new(0),
		Kind: new(workflowstore.StepKindRetro), Role: new("implementer"), Generation: new(int64(1)),
	}, model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + other}, time.Now()); err != nil {
		t.Fatalf("write the step of %s: %v", holder, err)
	}
	request := rig.caller.presenting(t, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+step, "daemon-"+project,
		retroIdentity(daemonSessionOf(project), 1))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(request) }()
	storetest.WaitForLockWaiters(t, held, 1)
	if err := held.Commit(t.Context()); err != nil {
		t.Fatalf("commit the write of %s: %v", holder, err)
	}

	response := testwait.Receive(t, "the answer to the write that waited", answered)
	name, status, _ := codePair(apiV2, apicode.StepOtherIssue)
	if words := response.Body.String(); response.Code != status || !strings.Contains(words, name) ||
		strings.Contains(words, holder) || !strings.Contains(words, hiddenIssueHolder) {
		t.Errorf("the write that waited answers %d %s, want %d %s that calls the issue %q", response.Code, words, status, name, hiddenIssueHolder)
	}
}
