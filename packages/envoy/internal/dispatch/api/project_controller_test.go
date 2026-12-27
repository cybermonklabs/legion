package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const otherControllerProject = "OTH"

type controllerAPIRig struct {
	*brokerTokenRig
	caller *brokerCaller
}

func newControllerAPIRig(t *testing.T, options testServerOptions) *controllerAPIRig {
	t.Helper()
	rig := &controllerAPIRig{brokerTokenRig: newBrokerTokenRigOn(t, options), caller: newBrokerCaller(t)}
	for _, project := range []string{brokerTestProject, otherControllerProject} {
		made := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project})
		requireTaken(t, "create project "+project, made, http.StatusCreated)
		daemon := liveDaemonToken(rig.caller.jkt)
		daemon.Session, daemon.Projects = "legion-daemon:"+project, []string{project}
		rig.broker.Says("daemon-"+project, daemon)
	}
	return rig
}

func (rig *controllerAPIRig) saySession(token, project, session string) {
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = session, []string{project}
	rig.broker.Says(token, answer)
}

func (rig *controllerAPIRig) send(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.caller.presenting(t, method, path, token, body))
}

func controllerAPIPath(project string) string { return "/api/v1/projects/" + project + "/controller" }

func (rig *controllerAPIRig) publish(t *testing.T, project string, session *string, revision int64) *httptest.ResponseRecorder {
	t.Helper()
	return rig.send(t, "daemon-"+project, http.MethodPut, controllerAPIPath(project), map[string]any{
		"session": session, "revision": revision,
	})
}

func (rig *controllerAPIRig) publishRevision(t *testing.T, project string, session *string, revision int64) controllerAPIRecord {
	t.Helper()
	response := rig.publish(t, project, session, revision)
	requireTaken(t, "publish a controller revision", response, http.StatusOK)
	return decodeBody[controllerAPIRecord](t, response)
}

type controllerAPIRecord struct {
<<<<<<< HEAD
	Session       *string    `json:"session"`
	StatusSession *string    `json:"status_session"`
	WrittenAt     *time.Time `json:"written_at"`
	Revision      *int64     `json:"revision"`
}

func TestProjectControllerStatusBindingFollowsThePublicationRevision(t *testing.T) {
	t.Parallel()
	const project, session, other = brokerTestProject, brokerTestSession, "other-controller-session"
	rig := newControllerAPIRig(t, testServerOptions{parentStatusRuleProjects: []string{project}})
	rig.saySession("controller", project, session)
	rig.saySession("other", project, other)
	parent := rig.issue(t, project, "Maintain the compiler", nil)
	child := rig.issue(t, project, "Update the parser", map[string]any{"parent": parent.Key})
	childPath := "/api/v1/issues/" + child.Key
	closeChild := func(t *testing.T) {
		t.Helper()
		requireTaken(t, "close child", rig.asPerson(t, http.MethodPatch, childPath, map[string]any{"status": "done"}), http.StatusOK)
	}
	closeChild(t)
	publish := func(t *testing.T, token string, body map[string]any, status int, code string) {
		t.Helper()
		reply := rig.send(t, token, http.MethodPut, controllerAPIPath(project), body)
		if status == http.StatusOK {
			requireTaken(t, "publish controller", reply, status)
		} else {
			requireRefused(t, reply, status, code)
		}
	}
	reopen := func(t *testing.T, token string, allowed bool) {
		t.Helper()
		reply := rig.send(t, token, http.MethodPatch, childPath, map[string]any{"status": "todo"})
		if allowed {
			requireTaken(t, "reopen child", reply, http.StatusOK)
			closeChild(t)
		} else {
			requireRefused(t, reply, http.StatusConflict, apicode.IssueClosed.V1Name())
		}
	}
	p0 := func(t *testing.T, allowed bool) {
		t.Helper()
		path := "/api/v1/issues/" + parent.Key
		reply := rig.send(t, "controller", http.MethodPatch, path, map[string]any{"priority": 0})
		if allowed {
			requireTaken(t, "set P0", reply, http.StatusOK)
			requireTaken(t, "clear P0 for the next check", rig.asPerson(t, http.MethodPatch, path, map[string]any{"priority": nil}), http.StatusOK)
		} else {
			requireRefused(t, reply, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
	}
	daemon := "daemon-" + project
	statusOnly := map[string]any{"session": nil, "status_session": session, "revision": 1}
	publish(t, "controller", statusOnly, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
	publish(t, "daemon-"+otherControllerProject, statusOnly, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
	publish(t, daemon, map[string]any{"session": nil, "status_session": session, "revision": 0}, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	publish(t, daemon, map[string]any{"session": session, "status_session": other, "revision": 1}, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	reopen(t, "controller", false)

	publish(t, daemon, statusOnly, http.StatusOK, "")
	if got := rig.readController(t, project); got.Session != nil || deref(got.StatusSession) != session || got.Revision == nil || *got.Revision != 1 {
		t.Fatalf("status-only publication read back as %+v, want %s without P0 at revision 1", got, session)
	}
	reopen(t, "controller", true)
	reopen(t, "other", false)
	p0(t, false)
	publish(t, daemon, map[string]any{"session": nil, "status_session": other, "revision": 1}, http.StatusOK, "")
	reopen(t, "controller", true)
	reopen(t, "other", false)

	legacy := map[string]any{"session": session, "revision": 2}
	publish(t, daemon, legacy, http.StatusOK, "")
	reopen(t, "controller", true)
	p0(t, true)
	requireTaken(t, "clear both bindings", rig.asPerson(t, http.MethodPut, controllerAPIPath(project), map[string]any{"session": nil}), http.StatusOK)
	reopen(t, "controller", false)
	p0(t, false)

	publish(t, daemon, map[string]any{"session": nil, "status_session": session, "revision": 2}, http.StatusOK, "")
	reopen(t, "controller", false)
	p0(t, false)
	publish(t, daemon, legacy, http.StatusOK, "")
	reopen(t, "controller", true)
	p0(t, true)

	statusOnly["revision"] = 3
	publish(t, daemon, statusOnly, http.StatusOK, "")
	requireTaken(t, "clear the status-only binding", rig.asPerson(t, http.MethodPut, controllerAPIPath(project), map[string]any{"session": nil}), http.StatusOK)
	reopen(t, "controller", false)
	publish(t, daemon, statusOnly, http.StatusOK, "")
	reopen(t, "controller", true)
	p0(t, false)

	publish(t, daemon, map[string]any{"session": nil, "status_session": nil, "revision": 4}, http.StatusOK, "")
	publish(t, daemon, statusOnly, http.StatusOK, "")
	reopen(t, "controller", false)
	p0(t, false)
||||||| 51a11bc9573c
	Session   *string    `json:"session"`
	WrittenAt *time.Time `json:"written_at"`
	Revision  *int64     `json:"revision"`
=======
	Session       *string    `json:"session"`
	StatusSession *string    `json:"status_session"`
	WrittenAt     *time.Time `json:"written_at"`
	Revision      *int64     `json:"revision"`
}

func TestProjectControllerStatusBindingFollowsThePublicationRevision(t *testing.T) {
	t.Parallel()
	const project, session, other = brokerTestProject, brokerTestSession, "other-controller-session"
	rig := newControllerAPIRig(t, testServerOptions{parentStatusRuleProjects: []string{project}})
	rig.saySession("controller", project, session)
	rig.saySession("other", project, other)
	parent := rig.issue(t, project, "Maintain the compiler", nil)
	child := rig.issue(t, project, "Update the parser", map[string]any{"parent": parent.Key})
	childPath := "/api/v1/issues/" + child.Key
	closeChild := func(t *testing.T) {
		t.Helper()
		requireTaken(t, "close child", rig.asPerson(t, http.MethodPatch, childPath, map[string]any{"status": "done"}), http.StatusOK)
	}
	closeChild(t)
	publish := func(t *testing.T, token string, body map[string]any, status int, code string) {
		t.Helper()
		reply := rig.send(t, token, http.MethodPut, controllerAPIPath(project), body)
		if status == http.StatusOK {
			requireTaken(t, "publish controller", reply, status)
		} else {
			requireRefused(t, reply, status, code)
		}
	}
	reopen := func(t *testing.T, token string, allowed bool) {
		t.Helper()
		reply := rig.send(t, token, http.MethodPatch, childPath, map[string]any{"status": "todo"})
		if allowed {
			requireTaken(t, "reopen child", reply, http.StatusOK)
			closeChild(t)
		} else {
			requireRefused(t, reply, http.StatusForbidden, apicode.StatusWriteNotPermitted.V1Name())
		}
	}
	p0 := func(t *testing.T, allowed bool) {
		t.Helper()
		path := "/api/v1/issues/" + parent.Key
		reply := rig.send(t, "controller", http.MethodPatch, path, map[string]any{"priority": 0})
		if allowed {
			requireTaken(t, "set P0", reply, http.StatusOK)
			requireTaken(t, "clear P0 for the next check", rig.asPerson(t, http.MethodPatch, path, map[string]any{"priority": nil}), http.StatusOK)
		} else {
			requireRefused(t, reply, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
	}
	daemon := "daemon-" + project
	statusOnly := map[string]any{"session": nil, "status_session": session, "revision": 1}
	publish(t, "controller", statusOnly, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
	publish(t, "daemon-"+otherControllerProject, statusOnly, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
	publish(t, daemon, map[string]any{"session": nil, "status_session": session, "revision": 0}, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	publish(t, daemon, map[string]any{"session": session, "status_session": other, "revision": 1}, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	reopen(t, "controller", false)

	publish(t, daemon, statusOnly, http.StatusOK, "")
	if got := rig.readController(t, project); got.Session != nil || deref(got.StatusSession) != session || got.Revision == nil || *got.Revision != 1 {
		t.Fatalf("status-only publication read back as %+v, want %s without P0 at revision 1", got, session)
	}
	reopen(t, "controller", true)
	reopen(t, "other", false)
	p0(t, false)
	publish(t, daemon, map[string]any{"session": nil, "status_session": other, "revision": 1}, http.StatusOK, "")
	reopen(t, "controller", true)
	reopen(t, "other", false)

	legacy := map[string]any{"session": session, "revision": 2}
	publish(t, daemon, legacy, http.StatusOK, "")
	reopen(t, "controller", true)
	p0(t, true)
	requireTaken(t, "clear both bindings", rig.asPerson(t, http.MethodPut, controllerAPIPath(project), map[string]any{"session": nil}), http.StatusOK)
	reopen(t, "controller", false)
	p0(t, false)

	publish(t, daemon, map[string]any{"session": nil, "status_session": session, "revision": 2}, http.StatusOK, "")
	reopen(t, "controller", false)
	p0(t, false)
	publish(t, daemon, legacy, http.StatusOK, "")
	reopen(t, "controller", true)
	p0(t, true)

	statusOnly["revision"] = 3
	publish(t, daemon, statusOnly, http.StatusOK, "")
	requireTaken(t, "clear the status-only binding", rig.asPerson(t, http.MethodPut, controllerAPIPath(project), map[string]any{"session": nil}), http.StatusOK)
	reopen(t, "controller", false)
	publish(t, daemon, statusOnly, http.StatusOK, "")
	reopen(t, "controller", true)
	p0(t, false)

	publish(t, daemon, map[string]any{"session": nil, "status_session": nil, "revision": 4}, http.StatusOK, "")
	publish(t, daemon, statusOnly, http.StatusOK, "")
	reopen(t, "controller", false)
	p0(t, false)
>>>>>>> 3cb3e25b5c220036f22fe68ba282f8caece6c965
}

type controllerAPIPayload struct {
	model.Issue
	P0Role string `json:"p0_role"`
}

func (rig *controllerAPIRig) readController(t *testing.T, project string) controllerAPIRecord {
	t.Helper()
	read := rig.asPerson(t, http.MethodGet, controllerAPIPath(project), nil)
	requireTaken(t, "read controller of "+project, read, http.StatusOK)
	return decodeBody[controllerAPIRecord](t, read)
}

// controllerChanges counts the project.controller_changed events of project.
func (rig *controllerAPIRig) controllerChanges(t *testing.T, project string) int64 {
	t.Helper()
	return countRows(t, rig.database, `select count(*) from events where project_key = $1 and type = 'project.controller_changed'`, project)
}

// storedControllerWrittenAt is the written_at of project's binding as project_controllers holds it.
func (rig *controllerAPIRig) storedControllerWrittenAt(t *testing.T, project string) *time.Time {
	t.Helper()
	var writtenAt *time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `select written_at from project_controllers where project_key = $1`, project).Scan(&writtenAt); err != nil {
		t.Fatalf("read the stored written_at of %s's controller: %v", project, err)
	}
	return writtenAt
}

func requireControllerRecord(t *testing.T, got controllerAPIRecord, session *string, writtenAt *time.Time, revision *int64) {
	t.Helper()
	if !stringPointersEqual(got.Session, session) || (got.WrittenAt == nil) != (writtenAt == nil) ||
		(writtenAt != nil && !got.WrittenAt.Equal(*writtenAt)) {
		t.Fatalf("controller record = %s at %v, want %s at %v", deref(got.Session), got.WrittenAt, deref(session), writtenAt)
	}
	if (got.Revision == nil) != (revision == nil) || (revision != nil && *got.Revision != *revision) {
		actual, _ := json.Marshal(got.Revision)
		expected, _ := json.Marshal(revision)
		t.Fatalf("controller revision = %s, want %s", actual, expected)
	}
}

func controllerIssueBody(project, title string, fields map[string]any) map[string]any {
	body := map[string]any{"project": project, "title": title, "force": true}
	for key, value := range fields {
		body[key] = value
	}
	return body
}

func (rig *controllerAPIRig) issue(t *testing.T, project, title string, fields map[string]any) model.Issue {
	t.Helper()
	return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", controllerIssueBody(project, title, fields)))
}

type controllerP0Case struct {
	name, key string
	body      map[string]any
	own       *int
	parent    *string
}

func (rig *controllerAPIRig) p0Cases(t *testing.T, parent, createTitleSuffix string) []controllerP0Case {
	t.Helper()
	const project = brokerTestProject
	parented := rig.issue(t, project, "Preexisting child with priority two", map[string]any{"priority": 2, "parent": parent})
	explicit := rig.issue(t, project, "Independent priority two issue", map[string]any{"priority": 2})
	movable := rig.issue(t, project, "Independent unprioritized issue", nil)
	return []controllerP0Case{
		{name: "explicit-create", body: controllerIssueBody(project, "Issue filed explicitly at zero"+createTitleSuffix, map[string]any{"priority": 0}), own: new(0)},
		{name: "explicit-patch", key: explicit.Key, body: map[string]any{"priority": 0}, own: new(0)},
		{name: "clear", key: parented.Key, body: map[string]any{"priority": nil}, parent: &parent},
		{name: "move", key: movable.Key, body: map[string]any{"parent": parent}, parent: &parent},
		{name: "implicit-child", body: controllerIssueBody(project, "New child with no own priority"+createTitleSuffix, map[string]any{"parent": parent}), parent: &parent},
	}
}

func (c controllerP0Case) request() (method, path string) {
	if c.key == "" {
		return http.MethodPost, "/api/v1/issues"
	}
	return http.MethodPatch, "/api/v1/issues/" + c.key
}

func requireControllerP0Event(t *testing.T, rig *controllerAPIRig, issue model.Issue, eventType, session, role string) {
	t.Helper()
	var actor model.Actor
	var payload controllerAPIPayload
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select actor, payload from events where issue_key = $1 and type = $2 order by seq desc limit 1
	`, issue.Key, eventType).Scan(&actor, &payload); err != nil {
		t.Fatalf("read %s event for %s: %v", eventType, issue.Key, err)
	}
	if actor.Kind != "session" || actor.ID != session || !actor.Proven {
		t.Errorf("%s actor = %+v, want proven session %s", eventType, actor, session)
	}
	if payload.P0Role != role || payload.Key != issue.Key || payload.Project != issue.Project ||
		!intPointersEqual(payload.Priority, issue.Priority) || !intPointersEqual(payload.ResolvedPriority, issue.ResolvedPriority) ||
		!stringPointersEqual(payload.Parent, issue.Parent) {
		t.Errorf("%s payload for %s = %+v, want the written issue with p0_role %q", eventType, issue.Key, payload, role)
	}
}

func TestProjectControllerGrantsP0ToProvenSession(t *testing.T) {
	t.Parallel()
	for _, setting := range []struct {
		name string
		on   bool
	}{{"proven-sessions-off", false}, {"proven-sessions-on", true}} {
		t.Run(setting.name, func(t *testing.T) {
			rig := newControllerAPIRig(t, testServerOptions{})
			const token = "controller"
			rig.saySession(token, brokerTestProject, brokerTestSession)
			if setting.on {
				turnedOn := rig.asPerson(t, http.MethodPut, "/api/v1/projects/"+brokerTestProject+"/proven-sessions", nil)
				requireTaken(t, "turn on proven sessions", turnedOn, http.StatusOK)
			}
			// The parent deliberately belongs to another public project. Authorization is for
			// the issue written, not the issue it inherits from.
			parent := rig.issue(t, otherControllerProject, "P0 source in another project", map[string]any{"priority": 0})
			t.Run("publish", func(t *testing.T) {
				published := rig.publish(t, brokerTestProject, new(brokerTestSession), 1)
				requireTaken(t, "publish from own proven daemon", published, http.StatusOK)
				stored := decodeBody[controllerAPIRecord](t, published)
				if stored.WrittenAt == nil || stored.WrittenAt.IsZero() {
					t.Fatal("publication did not return its write time")
				}
				requireControllerRecord(t, stored, new(brokerTestSession), stored.WrittenAt, new(int64(1)))
				requireControllerRecord(t, rig.readController(t, brokerTestProject), new(brokerTestSession), stored.WrittenAt, new(int64(1)))
			})
			rig.requireAllowedP0Cases(t, rig.p0Cases(t, parent.Key, ""), token, brokerTestSession)
		})
	}
}

func (rig *controllerAPIRig) requireAllowedP0Cases(t *testing.T, cases []controllerP0Case, token, session string) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			method, path := c.request()
			wantStatus, eventType := http.StatusOK, "issue.updated"
			if method == http.MethodPost {
				wantStatus, eventType = http.StatusCreated, "issue.created"
			}
			written := rig.send(t, token, method, path, c.body)
			requireTaken(t, c.name+" by the proven controller", written, wantStatus)
			issue := decodeBody[model.Issue](t, written)
			if issue.Project != brokerTestProject || !intPointersEqual(issue.Priority, c.own) ||
				!stringPointersEqual(issue.Parent, c.parent) || !isP0(issue.ResolvedPriority) {
				t.Fatalf("issue after %s = %+v, want effective P0 in %s", c.name, issue, brokerTestProject)
			}
			requireControllerP0Event(t, rig, issue, eventType, session, "controller")
		})
	}
}

func (rig *controllerAPIRig) requireRefusedP0Cases(t *testing.T, cases []controllerP0Case, send func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			method, path := c.request()
			if method == http.MethodPost {
				requireP0Refusal(t, send(t, method, path, c.body))
				requireNoIssueTitled(t, rig.brokerTokenRig, c.body["title"].(string))
				return
			}
			before := readP0Issue(t, rig.database, c.key)
			readParent := func() *string {
				t.Helper()
				var parent *string
				if err := rig.database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`, c.key).Scan(&parent); err != nil {
					t.Fatalf("read %s's parent: %v", c.key, err)
				}
				return parent
			}
			priorParent := readParent()
			requireP0Refusal(t, send(t, method, path, c.body))
			requireP0IssueKept(t, rig.database, c.key, before)
			if after := readParent(); !stringPointersEqual(after, priorParent) {
				t.Errorf("refusal changed %s's parent from %v to %v", c.key, priorParent, after)
			}
		})
	}
}

func TestProjectControllerRefusesUnauthorizedP0(t *testing.T) {
	t.Parallel()
	listener := newRoleRouteListener(t)
	rig := newControllerAPIRig(t, testServerOptions{envoyURL: listener.server.URL, settle: time.Hour})
	const project = brokerTestProject
	const replacement = "replacement-controller-session"
	const replacementRevision int64 = 2
	path := controllerAPIPath(project)
	rig.saySession("controller", project, brokerTestSession)
	rig.saySession("replacement", project, replacement)
	rig.saySession("other-controller", otherControllerProject, "other-controller-session")
	rig.saySession("no-role", project, "roleless-session")
	rig.saySession("phase", project, "phase-worker-session")
	rig.saySession("architect", project, "architect-session")
	rig.saySession("envoy-claim", project, "envoy-role-session")
	listener.claim("legion-brk-controller", "envoy-role-session", true)
	// Same session ID as the controller, but a credential scoped to the other project.
	rig.saySession("wrong-project", otherControllerProject, brokerTestSession)
	rig.saySession("without-legion-status", project, "legion-daemon:"+project)

	requireControllerRecord(t, rig.readController(t, project), nil, nil, nil)
	missingRevision := rig.send(t, "daemon-"+project, http.MethodPut, path, map[string]any{"session": brokerTestSession})
	requireRefused(t, missingRevision, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	requireControllerRecord(t, rig.readController(t, project), nil, nil, nil)
	requireControllerRecord(t, rig.publishRevision(t, project, nil, 0), nil, nil, new(int64(0)))
	requireControllerRecord(t, rig.readController(t, project), nil, nil, new(int64(0)))
	stored := rig.publishRevision(t, project, new(brokerTestSession), 1)
	if stored.WrittenAt == nil || stored.WrittenAt.IsZero() {
		t.Fatal("publication did not record a write time")
	}
	requireControllerRecord(t, stored, new(brokerTestSession), stored.WrittenAt, new(int64(1)))
	other := rig.publishRevision(t, otherControllerProject, new("other-controller-session"), 1)
	requireControllerRecord(t, other, new("other-controller-session"), other.WrittenAt, new(int64(1)))

	projectEvents := func() int64 { return rig.controllerChanges(t, project) }
	republished := rig.publishRevision(t, project, new(brokerTestSession), 1)
	requireControllerRecord(t, republished, new(brokerTestSession), stored.WrittenAt, new(int64(1)))
	if n := projectEvents(); n != 1 {
		t.Fatalf("after a repeated publication, have %d controller change events, want 1", n)
	}
	var audit struct {
		PreviousSession *string   `json:"previous_session"`
		Session         *string   `json:"session"`
		WrittenAt       time.Time `json:"written_at"`
	}
	var event model.Event
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select type, issue_key, artifact_id, actor, payload, notify from events
		where project_key = $1 and type = 'project.controller_changed'
	`, project).Scan(&event.Type, &event.IssueKey, &event.ArtifactID, &event.Actor, &audit, &event.Notify); err != nil {
		t.Fatalf("read the controller publication event: %v", err)
	}
	event.Payload = audit
	quiet := events.Quiet(event)
	if !quiet || event.Notify || event.IssueKey != nil || event.ArtifactID != nil ||
		audit.PreviousSession != nil || deref(audit.Session) != brokerTestSession || !audit.WrittenAt.Equal(*stored.WrittenAt) {
		t.Fatalf("publication event = %+v, quiet=%t, want a quiet project change to %s", event, quiet, brokerTestSession)
	}

	// P's daemon later makes this same revisioned publication to replace the controller.
	for _, refused := range []struct {
		name, token string
	}{
		{name: "shared-credential"},
		{name: "wrong-daemon", token: "daemon-" + otherControllerProject},
		{name: "missing-legion-status", token: "without-legion-status"},
		{name: "not-the-daemon", token: "no-role"},
	} {
		t.Run("publication/"+refused.name, func(t *testing.T) {
			body := map[string]any{"session": replacement, "revision": replacementRevision}
			var request *http.Request
			if refused.token == "" {
				body["actor"] = daemonSessionOf(project)
				request = brokerRequest(t, http.MethodPut, path, body, "Bearer agent-token", "")
			} else {
				request = rig.caller.presenting(t, http.MethodPut, path, refused.token, body)
			}
			answer := rig.serve(request)
			requireRefused(t, answer, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
			requireControllerRecord(t, rig.readController(t, project), new(brokerTestSession), stored.WrittenAt, new(int64(1)))
			if n := projectEvents(); n != 1 {
				t.Errorf("after a refused publication, have %d controller change events, want 1", n)
			}
		})
	}
	missing := rig.send(t, "daemon-"+project, http.MethodPut, path, map[string]any{})
	requireRefused(t, missing, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	requireControllerRecord(t, rig.readController(t, project), new(brokerTestSession), stored.WrittenAt, new(int64(1)))
	for _, revision := range []any{nil, "", "1", -1, json.Number("1.0"), json.Number("9223372036854775808"), []int{1, 2}} {
		bad := rig.send(t, "daemon-"+project, http.MethodPut, path, map[string]any{"session": nil, "revision": revision})
		requireRefused(t, bad, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	}
	bad := rig.publish(t, project, new(replacement), 0)
	requireRefused(t, bad, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	requireControllerRecord(t, rig.readController(t, project), new(brokerTestSession), stored.WrittenAt, new(int64(1)))

	parent := rig.issue(t, project, "Parent already at zero", map[string]any{"priority": 0})
	publishRoles := func(key string) {
		answer := rig.send(t, "daemon-"+project, http.MethodPut, "/api/v1/issues/"+key+"/role-holders", map[string]any{
			"holders": []issueRoleHolder{{Role: "tester", Session: "phase-worker-session"}, {Role: "architect", Session: "architect-session"}},
		})
		requireTaken(t, "publish fixture issue roles", answer, http.StatusOK)
	}
	publishRoles(parent.Key)
	makeCases := func(createTitleSuffix string) []controllerP0Case {
		cases := rig.p0Cases(t, parent.Key, createTitleSuffix)
		for _, c := range cases {
			if c.key != "" {
				publishRoles(c.key)
			}
		}
		return cases
	}
	cases := makeCases("")

	sendAs := func(token string) func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.send(t, token, method, path, body)
		}
	}
	t.Run("shared-credential-with-the-controller-actor", func(t *testing.T) {
		rig.requireRefusedP0Cases(t, cases, func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			claimed := make(map[string]any, len(body)+1)
			for name, value := range body {
				claimed[name] = value
			}
			claimed["actor"] = map[string]any{"kind": "session", "id": brokerTestSession, "proven": true}
			return bearerRequest(t, rig.handler, method, path, claimed)
		})
	})
	for _, token := range []string{"no-role", "phase", "other-controller", "wrong-project", "envoy-claim"} {
		t.Run(token, func(t *testing.T) { rig.requireRefusedP0Cases(t, cases, sendAs(token)) })
	}
	t.Run("architect", func(t *testing.T) {
		rig.requireRefusedP0Cases(t, cases[:4], sendAs("architect"))
		body := controllerIssueBody(project, "Child filed by the parent's architect", map[string]any{"parent": parent.Key})
		child := createdIssue(t, "the parent's architect can still file an implicit child", sendAs("architect")(t, http.MethodPost, "/api/v1/issues", body))
		requireControllerP0Event(t, rig, child, "issue.created", "architect-session", "")
	})

	// A controller from the parent's project cannot use that role to file in another.
	t.Run("parent-project-does-not-authorize-the-child", func(t *testing.T) {
		body := controllerIssueBody(otherControllerProject, "Child in the wrong project", map[string]any{"parent": parent.Key})
		rig.requireRefusedP0Cases(t, []controllerP0Case{{name: "implicit-child", body: body}}, sendAs("controller"))
	})

	// The refusals left these exact targets clean. Accept the same writes while S is registered.
	t.Run("registered-controller", func(t *testing.T) {
		rig.requireAllowedP0Cases(t, cases, "controller", brokerTestSession)
	})

	// Retry on equivalent untouched issues. New create titles keep the absence checks independent.
	retryCases := makeCases(" (retry)")
	afterReplace := rig.publishRevision(t, project, new(replacement), replacementRevision)
	requireControllerRecord(t, afterReplace, new(replacement), afterReplace.WrittenAt, new(replacementRevision))
	requireControllerRecord(t, rig.publishRevision(t, project, new(brokerTestSession), 1), new(replacement), afterReplace.WrittenAt, new(replacementRevision))
	requireControllerRecord(t, rig.publishRevision(t, project, nil, 0), new(replacement), afterReplace.WrittenAt, new(replacementRevision))
	// Revision 3 carried an intermediate binding. The same-session publication at 4 must
	// advance the watermark even though the session, write time, and event log stay unchanged.
	requireControllerRecord(t, rig.publishRevision(t, project, new(replacement), 4), new(replacement), afterReplace.WrittenAt, new(int64(4)))
	requireControllerRecord(t, rig.publishRevision(t, project, new(brokerTestSession), 3), new(replacement), afterReplace.WrittenAt, new(int64(4)))
	missingRevision = rig.send(t, "daemon-"+project, http.MethodPut, path, map[string]any{"session": brokerTestSession})
	requireRefused(t, missingRevision, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	requireControllerRecord(t, rig.readController(t, project), new(replacement), afterReplace.WrittenAt, new(int64(4)))
	if n := projectEvents(); n != 2 {
		t.Fatalf("have %d controller change events, want publish and replace only", n)
	}
	t.Run("retired-controller", func(t *testing.T) { rig.requireRefusedP0Cases(t, retryCases, sendAs("controller")) })

	t.Run("private-project", func(t *testing.T) {
		private := &privateProjectRig{brokerTokenRig: rig.brokerTokenRig, caller: rig.caller}
		// Install the private fixture on its standard project and keep a controller there.
		made := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": privateTestProject, "name": "Private project"})
		requireTaken(t, "create private test project", made, http.StatusCreated)
		daemon := liveDaemonToken(rig.caller.jkt)
		daemon.Session, daemon.Projects = "legion-daemon:"+privateTestProject, []string{privateTestProject}
		rig.broker.Says("daemon-"+privateTestProject, daemon)
		private.makePrivate(t)
		published := rig.publish(t, privateTestProject, new("private-controller-session"), 1)
		requireTaken(t, "publish own private controller", published, http.StatusOK)
		privatePath := controllerAPIPath(privateTestProject)
		read := rig.send(t, "controller", http.MethodGet, privatePath, nil)
		requireRefused(t, read, http.StatusNotFound, apicode.ProjectNotFound.V1Name())
		clear := rig.send(t, "controller", http.MethodPut, privatePath, map[string]any{"session": nil})
		requireRefused(t, clear, http.StatusForbidden, apicode.ProjectScope.V1Name())
		want := decodeBody[controllerAPIRecord](t, published)
		requireControllerRecord(t, want, new("private-controller-session"), want.WrittenAt, new(int64(1)))
		requireControllerRecord(t, rig.readController(t, privateTestProject), want.Session, want.WrittenAt, new(int64(1)))
	})

	t.Run("refusal-before-settlement", func(t *testing.T) {
		issue := rig.issue(t, project, "Unsettled issue at priority two", map[string]any{"priority": 2, "spec": "Context\n"})
		if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, issue.PrimaryArtifactID,
			"Context\n\n:::ask{#controller-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
			t.Fatalf("edit the unsettled spec: %v", err)
		}
		versions := uploadedVersionCount(t, rig.database, issue.PrimaryArtifactID)
		before := readP0Issue(t, rig.database, issue.Key)
		refused := rig.send(t, "controller", http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done", "priority": 0})
		requireP0Refusal(t, refused)
		requireP0IssueKept(t, rig.database, issue.Key, before)
		if after := uploadedVersionCount(t, rig.database, issue.PrimaryArtifactID); after != versions {
			t.Errorf("refused close settled the document: %d versions, want %d", after, versions)
		}
	})

	t.Run("clear-between-preflight-and-commit", func(t *testing.T) {
		issue := rig.issue(t, project, "Open issue for preflight revocation", map[string]any{"priority": 2})
		before := readP0Issue(t, rig.database, issue.Key)
		ran := false
		rig.served.afterIssueLoad = func(_ context.Context, key string) {
			if key != issue.Key || ran {
				return
			}
			ran = true
			cleared := rig.asPerson(t, http.MethodPut, path, map[string]any{"session": nil})
			requireTaken(t, "clear by a person", cleared, http.StatusOK)
			record := decodeBody[controllerAPIRecord](t, cleared)
			if record.Session != nil || record.WrittenAt == nil {
				t.Fatalf("clear returned %+v, want no session and a write time", record)
			}
			requireControllerRecord(t, record, nil, record.WrittenAt, new(int64(4)))
			requireControllerRecord(t, rig.readController(t, project), nil, record.WrittenAt, new(int64(4)))
		}
		defer func() { rig.served.afterIssueLoad = nil }()
		refused := rig.send(t, "replacement", http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done", "priority": 0})
		if !ran {
			t.Fatalf("the close did not pass preflight: status=%d body=%s", refused.Code, refused.Body.String())
		}
		requireP0Refusal(t, refused)
		requireP0IssueKept(t, rig.database, issue.Key, before)
	})
	if n := projectEvents(); n != 3 {
		t.Errorf("have %d controller change events, want publish, replace and clear only", n)
	}
	t.Run("cleared-controller", func(t *testing.T) { rig.requireRefusedP0Cases(t, retryCases, sendAs("replacement")) })

	t.Run("revision-survives-manual-clear-and-revocation", func(t *testing.T) {
		clearedAt := rig.readController(t, project).WrittenAt
		requireControllerRecord(t, rig.publishRevision(t, project, new(brokerTestSession), 3), nil, clearedAt, new(int64(4)))
		// A boot resends the daemon's unchanged snapshot. An equal revision can restore it,
		// but it cannot write a different session.
		requireControllerRecord(t, rig.publishRevision(t, project, new(brokerTestSession), 4), nil, clearedAt, new(int64(4)))
		requireControllerRecord(t, rig.publishRevision(t, project, nil, 4), nil, clearedAt, new(int64(4)))
		restored := rig.publishRevision(t, project, new(replacement), 4)
		if deref(restored.Session) != replacement || restored.WrittenAt == nil {
			t.Fatalf("equal-revision restore returned %+v, want %s and a write time", restored, replacement)
		}
		requireControllerRecord(t, restored, new(replacement), restored.WrittenAt, new(int64(4)))
		revoked := rig.publishRevision(t, project, nil, 5)
		if revoked.Session != nil || revoked.WrittenAt == nil {
			t.Fatalf("daemon revocation returned %+v, want no session and a write time", revoked)
		}
		requireControllerRecord(t, revoked, nil, revoked.WrittenAt, new(int64(5)))
		requireControllerRecord(t, rig.publishRevision(t, project, new(replacement), 4), nil, revoked.WrittenAt, new(int64(5)))
		requireControllerRecord(t, rig.publishRevision(t, project, new(replacement), 5), nil, revoked.WrittenAt, new(int64(5)))
		requireControllerRecord(t, rig.publishRevision(t, project, nil, 5), nil, revoked.WrittenAt, new(int64(5)))
		requireControllerRecord(t, rig.readController(t, project), nil, revoked.WrittenAt, new(int64(5)))
		if n := projectEvents(); n != 5 {
			t.Fatalf("have %d controller change events, want one more each for the restore and daemon revocation", n)
		}
		t.Run("revoked-controller", func(t *testing.T) { rig.requireRefusedP0Cases(t, retryCases, sendAs("replacement")) })
	})

	t.Run("manual-clear-ignores-a-supplied-revision", func(t *testing.T) {
		for _, revision := range []any{int64(math.MaxInt64), "1"} {
			cleared := rig.asPerson(t, http.MethodPut, controllerAPIPath(otherControllerProject), map[string]any{
				"session": nil, "revision": revision,
			})
			requireTaken(t, "manual clear with a supplied revision", cleared, http.StatusOK)
			record := decodeBody[controllerAPIRecord](t, cleared)
			if record.WrittenAt == nil {
				t.Fatal("manual clear did not return its write time")
			}
			requireControllerRecord(t, record, nil, record.WrittenAt, new(int64(1)))
			requireControllerRecord(t, rig.readController(t, otherControllerProject), nil, record.WrittenAt, new(int64(1)))
			restored := rig.publishRevision(t, otherControllerProject, new("other-controller-session"), 1)
			requireControllerRecord(t, restored, new("other-controller-session"), restored.WrittenAt, new(int64(1)))
		}
	})
}

// TestProjectControllerClearIsTheDaemonsOrAPersons holds a clear of the binding, a null session,
// to the two callers that have a reason to make one: the project's daemon, which revokes its own
// publication at a revision, and a person, whose credential holds the person scope. Each other
// credential that may write the project is refused with the publication's refusal, 403
// ROLE_HOLDER_FORBIDDEN, and the binding the daemon set keeps its session, write time and
// revision, with no event appended.
func TestProjectControllerClearIsTheDaemonsOrAPersons(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	const project = brokerTestProject
	path := controllerAPIPath(project)
	rig.saySession("controller", project, brokerTestSession)
	rig.saySession("phase", project, "phase-worker-session")
	rig.saySession("without-legion-status", project, "legion-daemon:"+project)
	rig.broker.Says("person-scoped", personScopedTokenAnswer(rig.caller.jkt))
	personal := personalTokenHolding(t, rig.database, model.ScopePerson)
	scopeless := personalTokenHolding(t, rig.database)
	type clearRequest func(*testing.T, map[string]any) *httptest.ResponseRecorder
	brokerTokenOn := func(token, target string) clearRequest {
		return func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.send(t, token, http.MethodPut, target, body)
		}
	}
	brokerToken := func(token string) clearRequest { return brokerTokenOn(token, path) }
	// bearer sends a credential that proves no session, so the body names the session it acts for.
	bearer := func(token string, actor map[string]any) clearRequest {
		return func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			body["actor"] = actor
			return bearerTokenRequest(t, rig.handler, http.MethodPut, path, token, body)
		}
	}
	var revision int64
	bind := func(t *testing.T) controllerAPIRecord {
		t.Helper()
		revision++
		return rig.publishRevision(t, project, new(brokerTestSession), revision)
	}

	bound := bind(t)
	for _, refused := range []struct {
		name string
		send clearRequest
	}{
		{"a worker of the project", brokerToken("phase")},
		{"a worker of the project on /api/v2", brokerTokenOn("phase", "/api/v2/projects/"+project+"/controller")},
		{"the project's controller", brokerToken("controller")},
		{"another project's daemon", brokerToken("daemon-" + otherControllerProject)},
		{"the daemon's session without legion-status", brokerToken("without-legion-status")},
		{"the shared agent token naming the daemon's session", bearer("agent-token", daemonSessionOf(project))},
		{"a person's token without the person scope", bearer(scopeless, sessionActor())},
	} {
		t.Run("refused/"+refused.name, func(t *testing.T) {
			before := rig.controllerChanges(t, project)
			answer := refused.send(t, map[string]any{"session": nil, "revision": revision + 1})
			requireRefused(t, answer, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
			requireControllerRecord(t, rig.readController(t, project), new(brokerTestSession), bound.WrittenAt, new(revision))
			if after := rig.controllerChanges(t, project); after != before {
				t.Errorf("a refused clear appended %d controller change events", after-before)
			}
		})
	}

	for _, cleared := range []struct {
		name string
		send clearRequest
		// revised is whether the clear is the daemon's own, which advances the revision.
		revised bool
	}{
		{name: "the project's daemon", revised: true, send: func(t *testing.T, _ map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.publish(t, project, nil, revision+1)
		}},
		{name: "a person at a browser", send: func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.asPerson(t, http.MethodPut, path, body)
		}},
		{name: "a person's token holding the person scope", send: bearer(personal, sessionActor())},
		{name: "a person's broker token", send: brokerToken("person-scoped")},
	} {
		t.Run("cleared/"+cleared.name, func(t *testing.T) {
			restored := bind(t)
			before := rig.controllerChanges(t, project)
			answer := cleared.send(t, map[string]any{"session": nil})
			requireTaken(t, "clear by "+cleared.name, answer, http.StatusOK)
			if cleared.revised {
				revision++
			}
			record := decodeBody[controllerAPIRecord](t, answer)
			if record.Session != nil || record.WrittenAt == nil || !record.WrittenAt.After(*restored.WrittenAt) {
				t.Fatalf("clear by %s returned %+v, want no session and a write time after %v", cleared.name, record, restored.WrittenAt)
			}
			stored := rig.storedControllerWrittenAt(t, project)
			requireControllerRecord(t, record, nil, stored, new(revision))
			requireControllerRecord(t, rig.readController(t, project), nil, stored, new(revision))
			if after := rig.controllerChanges(t, project); after != before+1 {
				t.Errorf("the clear by %s appended %d controller change events, want 1", cleared.name, after-before)
			}
		})
	}
}
