package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Change the controller binding after PATCH's read-only grant and before it locks the project.
// The write phase must refuse a clear or replacement. Each case also runs without the change.
func TestControllerP0RecheckedInTheWritePhase(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project = brokerTestProject
	const second = "second-controller-session"
	rig.saySession("controller", project, brokerTestSession)
	rig.publishRevision(t, project, new(brokerTestSession), 1)
	revision := int64(1)
	parent := rig.issue(t, otherControllerProject, "P0 parent in another project", map[string]any{"priority": 0})

	for _, c := range []struct {
		name   string
		fields map[string]any
		body   map[string]any
		change func(t *testing.T) *string
	}{
		{
			name: "cleared", fields: map[string]any{"priority": 2}, body: map[string]any{"priority": 0},
			change: func(t *testing.T) *string {
				cleared := rig.asPerson(t, http.MethodPut, controllerAPIPath(project), map[string]any{"session": nil})
				requireTaken(t, "clear by a person during the write", cleared, http.StatusOK)
				return nil
			},
		},
		{
			name: "replaced", body: map[string]any{"parent": parent.Key},
			change: func(t *testing.T) *string {
				revision++
				rig.publishRevision(t, project, new(second), revision)
				return new(second)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := func(key string) string { return "/api/v1/issues/" + key }
			twin := rig.issue(t, project, "twin of "+c.name, c.fields)
			landed := rig.send(t, "controller", http.MethodPatch, path(twin.Key), c.body)
			requireTaken(t, "the same write with the binding left alone", landed, http.StatusOK)
			requireControllerP0Event(t, rig, decodeBody[model.Issue](t, landed), "issue.updated", brokerTestSession, controllerP0RoleName)

			issue := rig.issue(t, project, "target of "+c.name, c.fields)
			before := readP0Issue(t, rig.database, issue.Key)
			var changed bool
			var bound *string
			rig.served.afterPatchP0Grant = func(_ context.Context, key string) {
				if key == issue.Key && !changed {
					changed = true
					bound = c.change(t)
				}
			}
			defer func() { rig.served.afterPatchP0Grant = nil }()
			refused := rig.send(t, "controller", http.MethodPatch, path(issue.Key), c.body)
			rig.served.afterPatchP0Grant = nil
			if !changed {
				t.Fatal("the controller binding was not changed after the PATCH's read-only grant")
			}
			if got := rig.readController(t, project).Session; !stringPointersEqual(got, bound) {
				t.Fatalf("the change did not commit during the write: GET names %q", deref(got))
			}
			requireP0Refusal(t, refused)
			requireP0IssueKept(t, rig.database, issue.Key, before)

			revision++
			rig.publishRevision(t, project, new(brokerTestSession), revision)
		})
	}
}

func TestControllerP0ReadRefusalKeepsItsPlaceBeforeTheSequenceCheck(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project = brokerTestProject
	rig.saySession("controller", project, brokerTestSession)
	rig.publishRevision(t, project, nil, 1)
	issue := rig.issue(t, project, "Priority with a stale sequence", map[string]any{"priority": 2})
	path := "/api/v1/issues/" + issue.Key
	before := readP0Issue(t, rig.database, issue.Key)
	body := map[string]any{"priority": 0, "expected_sequence": before.lastSeq + 1}
	var loaded bool
	rig.served.afterIssueLoad = func(_ context.Context, key string) { loaded = key == issue.Key }
	denied := rig.send(t, "controller", http.MethodPatch, path, body)
	rig.served.afterIssueLoad = nil
	if !loaded {
		t.Fatal("PATCH returned the read-only refusal before it loaded the locked issue")
	}
	requireP0Refusal(t, denied)
	if got := decodeBody[refusalAnswer](t, denied).Error; got != p0ScopeRefusal {
		t.Fatalf("the early refusal changed the error: %q", got)
	}
	requireP0IssueKept(t, rig.database, issue.Key, before)

	rig.publishRevision(t, project, new(brokerTestSession), 2)
	stale := rig.send(t, "controller", http.MethodPatch, path, body)
	requireRefused(t, stale, http.StatusConflict, apicode.IssueChanged.V1Name())
	requireP0IssueKept(t, rig.database, issue.Key, before)
}
