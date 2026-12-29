package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestControllerP0RecheckedInTheWritePhase holds the PATCH's second controller check, the one at
// the start of its write phase (writeIssue). The binding changes after the read phase granted the
// write and before the write phase: the change commits from the write's advice queries, which run
// between the two. Each case has a twin that lands: the same PATCH with the binding left alone.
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
				seedExec(t, rig.database, "clear the controller during the write", `update project_controllers set session = null where project_key = $1`, project)
				return nil
			},
		},
		{
			name: "replaced", body: map[string]any{"parent": parent.Key},
			change: func(t *testing.T) *string {
				revision++
				seedExec(t, rig.database, "replace the controller during the write", `update project_controllers set session = $2, published_session = $2, publication_revision = $3 where project_key = $1`, project, second, revision)
				return new(second)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := func(key string) string { return "/api/v1/issues/" + key }
			twin := rig.issue(t, project, "twin of "+c.name, c.fields)
			landed := rig.send(t, "controller", http.MethodPatch, path(twin.Key), c.body)
			requireTaken(t, "the same write with the binding left alone", landed, http.StatusOK)
			requireControllerP0Event(t, rig, decodeBody[model.Issue](t, landed), "issue.updated", brokerTestSession, controllerRoleName)

			issue := rig.issue(t, project, "target of "+c.name, c.fields)
			before := readP0Issue(t, rig.database, issue.Key)
			var changed bool
			var bound *string
			rig.served.adviceQueryHook = func(context.Context, pgx.Tx, string) error {
				if !changed {
					changed = true
					bound = c.change(t)
				}
				return nil
			}
			refused := rig.send(t, "controller", http.MethodPatch, path(issue.Key), c.body)
			rig.served.adviceQueryHook = nil
			if !changed {
				t.Fatal("the PATCH ran no advice query, so the binding never changed between its read and write phases")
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
