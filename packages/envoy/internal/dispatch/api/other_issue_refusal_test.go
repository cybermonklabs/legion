package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	for _, record := range records {
		if words := refusal("once it is private", record.kind, record.path, "", record.code, record.body(project)); strings.Contains(words, holder) || !strings.Contains(words, hiddenIssueHolder) {
			t.Errorf("once %s is private the refusal of the %s reads %s, want it to call the issue %q", other, record.kind, words, hiddenIssueHolder)
		}
		request := rig.caller.presenting(t, http.MethodPut, "/api/v2/issues/"+issue+record.path, "daemon-"+project, record.body(project))
		request.Header.Set("Idempotency-Key", "kept-"+record.kind)
		if repeat := rig.serve(request); strings.Contains(repeat.Body.String(), holder) {
			t.Errorf("once %s is private the repeat of the kept refusal of the %s names %s: %d %s", other, record.kind, holder, repeat.Code, repeat.Body)
		}
	}
}
