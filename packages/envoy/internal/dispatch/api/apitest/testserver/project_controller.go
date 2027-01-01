//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ControllerAPIRig struct {
	*BrokerTokenRig
	Caller *BrokerCaller
}

func NewControllerAPIRig(t *testing.T, options TestServerOptions, tokens ...func(*ciphertoken.Options)) *ControllerAPIRig {
	t.Helper()
	rig := &ControllerAPIRig{BrokerTokenRig: NewBrokerTokenRigOn(t, options, tokens...), Caller: NewBrokerCaller(t)}
	for _, project := range []string{apitest.BrokerTestProject, apitest.OtherControllerProject} {
		made := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project})
		apitest.RequireTaken(t, "create project "+project, made, http.StatusCreated)
		daemon := LiveDaemonToken(rig.Caller.Jkt)
		daemon.Session, daemon.Projects = "legion-daemon:"+project, []string{project}
		rig.Broker.Says("daemon-"+project, daemon)
	}
	return rig
}

func (rig *ControllerAPIRig) SaySession(token, project, session string) {
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Session, answer.Projects = session, []string{project}
	rig.Broker.Says(token, answer)
}

func (rig *ControllerAPIRig) Send(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(rig.Caller.Presenting(t, method, path, token, body))
}

func (rig *ControllerAPIRig) Publish(t *testing.T, project string, session *string, revision int64) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Send(t, "daemon-"+project, http.MethodPut, apitest.ControllerAPIPath(project), map[string]any{
		"session": session, "revision": revision,
	})
}

func (rig *ControllerAPIRig) PublishRevision(t *testing.T, project string, session *string, revision int64) apitest.ControllerAPIRecord {
	t.Helper()
	response := rig.Publish(t, project, session, revision)
	apitest.RequireTaken(t, "publish a controller revision", response, http.StatusOK)
	return apitest.DecodeBody[apitest.ControllerAPIRecord](t, response)
}

func (rig *ControllerAPIRig) ReadController(t *testing.T, project string) apitest.ControllerAPIRecord {
	t.Helper()
	read := rig.AsPerson(t, http.MethodGet, apitest.ControllerReadPath(project), nil)
	apitest.RequireTaken(t, "read controller of "+project, read, http.StatusOK)
	return apitest.DecodeBody[apitest.ControllerAPIRecord](t, read)
}

func (rig *ControllerAPIRig) ControllerChanges(t *testing.T, project string) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.Database, `select count(*) from events where project_key = $1 and type = 'project.controller_changed'`, project)
}

func (rig *ControllerAPIRig) StoredControllerWrittenAt(t *testing.T, project string) *time.Time {
	t.Helper()
	var writtenAt *time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(), `select written_at from project_controllers where project_key = $1`, project).Scan(&writtenAt); err != nil {
		t.Fatalf("read the stored written_at of %s's controller: %v", project, err)
	}
	return writtenAt
}

func (rig *ControllerAPIRig) Issue(t *testing.T, project, title string, fields map[string]any) model.Issue {
	t.Helper()
	return apitest.CreatedIssue(t, "file "+title, rig.AsPerson(t, http.MethodPost, "/api/v2/issues", apitest.ControllerIssueBody(project, title, fields)))
}

func (rig *ControllerAPIRig) P0Cases(t *testing.T, parent, createTitleSuffix string) []apitest.ControllerP0Case {
	t.Helper()
	const project = apitest.BrokerTestProject
	parented := rig.Issue(t, project, "Preexisting child with priority two", map[string]any{"priority": 2, "parent": parent})
	explicit := rig.Issue(t, project, "Independent priority two issue", map[string]any{"priority": 2})
	movable := rig.Issue(t, project, "Independent unprioritized issue", nil)
	return []apitest.ControllerP0Case{
		{Name: "explicit-create", Body: apitest.ControllerIssueBody(project, "Issue filed explicitly at zero"+createTitleSuffix, map[string]any{"priority": 0}), Own: new(0)},
		{Name: "explicit-patch", Key: explicit.Key, Body: map[string]any{"priority": 0}, Own: new(0)},
		{Name: "clear", Key: parented.Key, Body: map[string]any{"priority": nil}, Parent: &parent},
		{Name: "move", Key: movable.Key, Body: map[string]any{"parent": parent}, Parent: &parent},
		{Name: "implicit-child", Body: apitest.ControllerIssueBody(project, "New child with no own priority"+createTitleSuffix, map[string]any{"parent": parent}), Parent: &parent},
	}
}

func RequireControllerP0Event(t *testing.T, rig *ControllerAPIRig, issue model.Issue, eventType, session, role string) {
	t.Helper()
	var actor model.Actor
	var payload apitest.ControllerAPIPayload
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select actor, payload from events where issue_key = $1 and type = $2 order by seq desc limit 1
	`, issue.Key, eventType).Scan(&actor, &payload); err != nil {
		t.Fatalf("read %s event for %s: %v", eventType, issue.Key, err)
	}
	if actor.Kind != "session" || actor.ID != session || !actor.Proven {
		t.Errorf("%s actor = %+v, want proven session %s", eventType, actor, session)
	}
	if payload.P0Role != role || payload.Key != issue.Key || payload.Project != issue.Project ||
		!issuekit.IntPointersEqualForTest(payload.Priority, issue.Priority) || !issuekit.IntPointersEqualForTest(payload.ResolvedPriority, issue.ResolvedPriority) ||
		!core.StringPointersEqualForTest(payload.Parent, issue.Parent) {
		t.Errorf("%s payload for %s = %+v, want the written issue with p0_role %q", eventType, issue.Key, payload, role)
	}
}

func (rig *ControllerAPIRig) RequireAllowedP0Cases(t *testing.T, cases []apitest.ControllerP0Case, token, session string) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			method, path := c.Request()
			wantStatus, eventType := http.StatusOK, "issue.updated"
			if method == http.MethodPost {
				wantStatus, eventType = http.StatusCreated, "issue.created"
			}
			written := rig.Send(t, token, method, path, c.Body)
			apitest.RequireTaken(t, c.Name+" by the proven controller", written, wantStatus)
			issue := apitest.DecodeBody[model.Issue](t, written)
			if issue.Project != apitest.BrokerTestProject || !issuekit.IntPointersEqualForTest(issue.Priority, c.Own) ||
				!core.StringPointersEqualForTest(issue.Parent, c.Parent) || !apitest.IsP0(issue.ResolvedPriority) {
				t.Fatalf("issue after %s = %+v, want effective P0 in %s", c.Name, issue, apitest.BrokerTestProject)
			}
			RequireControllerP0Event(t, rig, issue, eventType, session, "controller")
		})
	}
}

func (rig *ControllerAPIRig) RequireRefusedP0Cases(t *testing.T, cases []apitest.ControllerP0Case, send func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			method, path := c.Request()
			if method == http.MethodPost {
				apitest.RequireP0Refusal(t, send(t, method, path, c.Body))
				RequireNoIssueTitled(t, rig.BrokerTokenRig, c.Body["title"].(string))
				return
			}
			before := apitest.ReadP0Issue(t, rig.Database, c.Key)
			readParent := func() *string {
				t.Helper()
				var parent *string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`, c.Key).Scan(&parent); err != nil {
					t.Fatalf("read %s's parent: %v", c.Key, err)
				}
				return parent
			}
			priorParent := readParent()
			apitest.RequireP0Refusal(t, send(t, method, path, c.Body))
			apitest.RequireP0IssueKept(t, rig.Database, c.Key, before)
			if after := readParent(); !core.StringPointersEqualForTest(after, priorParent) {
				t.Errorf("refusal changed %s's parent from %v to %v", c.Key, priorParent, after)
			}
		})
	}
}
