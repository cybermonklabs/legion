//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/model/payloadcases"
	legionwire "github.com/cybermonklabs/legion/packages/envoy/dispatchwire/legion"
)

func TestAControllerPublicationWithoutItsSessionIsRefused(t *testing.T) {
	t.Parallel()
	const project, session = apitest.BrokerTestProject, apitest.BrokerTestSession
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
	daemon, path := "daemon-"+project, apitest.ControllerAPIPath(project)
	apitest.RequireTaken(t, "publish the controller", rig.Send(t, daemon, http.MethodPut, path, map[string]any{"session": session, "revision": 1}), http.StatusOK)
	for sender, response := range map[string]*httptest.ResponseRecorder{
		"the daemon":                       rig.Send(t, daemon, http.MethodPut, path, map[string]any{"status_session": session, "revision": 2}),
		"the daemon with an empty session": rig.Send(t, daemon, http.MethodPut, path, map[string]any{"session": "", "revision": 2}),
		"a person":                         rig.AsPerson(t, http.MethodPut, path, map[string]any{}),
	} {
		apitest.RequireRefused(t, response, http.StatusBadRequest, apicode.InvalidProject.V1Name())
		if _, text := testserver.RefusalOf(t, response); text != "session must be a non-empty session ID or null" {
			t.Errorf("%s was refused with %q, want the words that name session", sender, text)
		}
	}
	if got := rig.ReadController(t, project); core.DerefForTest(got.Session) != session || core.DerefForTest(got.StatusSession) != session {
		t.Errorf("after the refusals the controller reads back as %+v, want %s still published", got, session)
	}
}

func TestProjectControllerStatusBindingFollowsThePublicationRevision(t *testing.T) {
	t.Parallel()
	const project, session, other = apitest.BrokerTestProject, apitest.BrokerTestSession, "other-controller-session"
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{project}})
	rig.SaySession("controller", project, session)
	rig.SaySession("other", project, other)
	parent := rig.Issue(t, project, "Maintain the compiler", nil)
	child := rig.Issue(t, project, "Update the parser", map[string]any{"parent": parent.Key})
	childPath := "/api/v1/issues/" + child.Key
	closeChild := func(t *testing.T) {
		t.Helper()
		apitest.RequireTaken(t, "close child", rig.AsPerson(t, http.MethodPatch, childPath, map[string]any{"status": "done"}), http.StatusOK)
	}
	closeChild(t)
	publish := func(t *testing.T, token string, body map[string]any, status int, code string) {
		t.Helper()
		reply := rig.Send(t, token, http.MethodPut, apitest.ControllerAPIPath(project), body)
		if status == http.StatusOK {
			apitest.RequireTaken(t, "publish controller", reply, status)
		} else {
			apitest.RequireRefused(t, reply, status, code)
		}
	}
	reopen := func(t *testing.T, token string, allowed bool) {
		t.Helper()
		reply := rig.Send(t, token, http.MethodPatch, childPath, map[string]any{"status": "todo"})
		if allowed {
			apitest.RequireTaken(t, "reopen child", reply, http.StatusOK)
			closeChild(t)
		} else {
			apitest.RequireRefused(t, reply, http.StatusForbidden, apicode.StatusWriteNotPermitted.V1Name())
		}
	}
	p0 := func(t *testing.T, allowed bool) {
		t.Helper()
		path := "/api/v1/issues/" + parent.Key
		reply := rig.Send(t, "controller", http.MethodPatch, path, map[string]any{"priority": 0})
		if allowed {
			apitest.RequireTaken(t, "set P0", reply, http.StatusOK)
			apitest.RequireTaken(t, "clear P0 for the next check", rig.AsPerson(t, http.MethodPatch, path, map[string]any{"priority": nil}), http.StatusOK)
		} else {
			apitest.RequireRefused(t, reply, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
	}
	daemon := "daemon-" + project
	statusOnly := map[string]any{"session": nil, "status_session": session, "revision": 1}
	publish(t, "controller", statusOnly, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
	publish(t, "daemon-"+apitest.OtherControllerProject, statusOnly, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
	publish(t, daemon, map[string]any{"session": nil, "status_session": session, "revision": 0}, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	publish(t, daemon, map[string]any{"session": session, "status_session": other, "revision": 1}, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	publish(t, daemon, map[string]any{"session": nil, "status_session": " " + session, "revision": 1}, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	reopen(t, "controller", false)

	publish(t, daemon, statusOnly, http.StatusOK, "")
	if got := rig.ReadController(t, project); got.Session != nil || core.DerefForTest(got.StatusSession) != session || got.Revision == nil || *got.Revision != 1 {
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
	apitest.RequireTaken(t, "clear both bindings", rig.AsPerson(t, http.MethodPut, apitest.ControllerAPIPath(project), map[string]any{"session": nil}), http.StatusOK)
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
	apitest.RequireTaken(t, "clear the status-only binding", rig.AsPerson(t, http.MethodPut, apitest.ControllerAPIPath(project), map[string]any{"session": nil}), http.StatusOK)
	reopen(t, "controller", false)
	publish(t, daemon, statusOnly, http.StatusOK, "")
	reopen(t, "controller", true)
	p0(t, false)

	publish(t, daemon, map[string]any{"session": nil, "status_session": nil, "revision": 4}, http.StatusOK, "")
	publish(t, daemon, statusOnly, http.StatusOK, "")
	reopen(t, "controller", false)
	p0(t, false)
}

func requireControllerRecord(t *testing.T, got apitest.ControllerAPIRecord, session *string, writtenAt *time.Time, revision *int64) {
	t.Helper()
	if !core.StringPointersEqualForTest(got.Session, session) || (got.WrittenAt == nil) != (writtenAt == nil) ||
		(writtenAt != nil && !got.WrittenAt.Equal(*writtenAt)) {
		t.Fatalf("controller record = %s at %v, want %s at %v", core.DerefForTest(got.Session), got.WrittenAt, core.DerefForTest(session), writtenAt)
	}
	if (got.Revision == nil) != (revision == nil) || (revision != nil && *got.Revision != *revision) {
		actual, _ := json.Marshal(got.Revision)
		expected, _ := json.Marshal(revision)
		t.Fatalf("controller revision = %s, want %s", actual, expected)
	}
}

func TestProjectControllerGrantsP0ToProvenSession(t *testing.T) {
	t.Parallel()
	for _, setting := range []struct {
		name string
		on   bool
	}{{"proven-sessions-off", false}, {"proven-sessions-on", true}} {
		t.Run(setting.name, func(t *testing.T) {
			rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
			const token = "controller"
			rig.SaySession(token, apitest.BrokerTestProject, apitest.BrokerTestSession)
			if setting.on {
				turnedOn := rig.AsPerson(t, http.MethodPatch, "/api/v2/projects/"+apitest.BrokerTestProject, map[string]any{"proven_sessions": true})
				apitest.RequireTaken(t, "turn on proven sessions", turnedOn, http.StatusOK)
			}
			parent := rig.Issue(t, apitest.OtherControllerProject, "P0 source in another project", map[string]any{"priority": 0})
			t.Run("publish", func(t *testing.T) {
				published := rig.Publish(t, apitest.BrokerTestProject, new(apitest.BrokerTestSession), 1)
				apitest.RequireTaken(t, "publish from own proven daemon", published, http.StatusOK)
				stored := apitest.DecodeBody[apitest.ControllerAPIRecord](t, published)
				if stored.WrittenAt == nil || stored.WrittenAt.IsZero() {
					t.Fatal("publication did not return its write time")
				}
				requireControllerRecord(t, stored, new(apitest.BrokerTestSession), stored.WrittenAt, new(int64(1)))
				requireControllerRecord(t, rig.ReadController(t, apitest.BrokerTestProject), new(apitest.BrokerTestSession), stored.WrittenAt, new(int64(1)))
			})
			rig.RequireAllowedP0Cases(t, rig.P0Cases(t, parent.Key, ""), token, apitest.BrokerTestSession)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestProjectControllerRefusesUnauthorizedP0(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	preflight := &apitest.StatementHook{Request: "the close", SQL: core.ControllerP0SessionSelect}
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL, Settle: time.Hour, Tracer: preflight})
	const project = apitest.BrokerTestProject
	const replacement = "replacement-controller-session"
	const replacementRevision int64 = 2
	path := apitest.ControllerAPIPath(project)
	rig.SaySession("controller", project, apitest.BrokerTestSession)
	rig.SaySession("replacement", project, replacement)
	rig.SaySession("other-controller", apitest.OtherControllerProject, "other-controller-session")
	rig.SaySession("no-role", project, "roleless-session")
	rig.SaySession("phase", project, "phase-worker-session")
	rig.SaySession("architect", project, "architect-session")
	rig.SaySession("envoy-claim", project, "envoy-role-session")
	listener.Claim("legion-brk-controller", "envoy-role-session", true)
	rig.SaySession("wrong-project", apitest.OtherControllerProject, apitest.BrokerTestSession)
	rig.SaySession("without-legion-status", project, "legion-daemon:"+project)

	requireControllerRecord(t, rig.ReadController(t, project), nil, nil, nil)
	missingRevision := rig.Send(t, "daemon-"+project, http.MethodPut, path, map[string]any{"session": apitest.BrokerTestSession})
	apitest.RequireRefused(t, missingRevision, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	requireControllerRecord(t, rig.ReadController(t, project), nil, nil, nil)
	requireControllerRecord(t, rig.PublishRevision(t, project, nil, 0), nil, nil, new(int64(0)))
	requireControllerRecord(t, rig.ReadController(t, project), nil, nil, new(int64(0)))
	stored := rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 1)
	if stored.WrittenAt == nil || stored.WrittenAt.IsZero() {
		t.Fatal("publication did not record a write time")
	}
	requireControllerRecord(t, stored, new(apitest.BrokerTestSession), stored.WrittenAt, new(int64(1)))
	other := rig.PublishRevision(t, apitest.OtherControllerProject, new("other-controller-session"), 1)
	requireControllerRecord(t, other, new("other-controller-session"), other.WrittenAt, new(int64(1)))

	projectEvents := func() int64 { return rig.ControllerChanges(t, project) }
	republished := rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 1)
	requireControllerRecord(t, republished, new(apitest.BrokerTestSession), stored.WrittenAt, new(int64(1)))
	if n := projectEvents(); n != 1 {
		t.Fatalf("after a repeated publication, have %d controller change events, want 1", n)
	}
	var audit struct {
		PreviousSession *string   `json:"previous_session"`
		Session         *string   `json:"session"`
		WrittenAt       time.Time `json:"written_at"`
	}
	var event model.Event
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select type, issue_key, artifact_id, actor, payload, notify from events
		where project_key = $1 and type = 'project.controller_changed'
	`, project).Scan(&event.Type, &event.IssueKey, &event.ArtifactID, &event.Actor, &audit, &event.Notify); err != nil {
		t.Fatalf("read the controller publication event: %v", err)
	}
	event.Payload = audit
	quiet := events.Quiet(event)
	if !quiet || event.Notify || event.IssueKey != nil || event.ArtifactID != nil ||
		audit.PreviousSession != nil || core.DerefForTest(audit.Session) != apitest.BrokerTestSession || !audit.WrittenAt.Equal(*stored.WrittenAt) {
		t.Fatalf("publication event = %+v, quiet=%t, want a quiet project change to %s", event, quiet, apitest.BrokerTestSession)
	}

	for _, refused := range []struct {
		name, token string
	}{
		{name: "shared-credential"},
		{name: "wrong-daemon", token: "daemon-" + apitest.OtherControllerProject},
		{name: "missing-legion-status", token: "without-legion-status"},
		{name: "not-the-daemon", token: "no-role"},
	} {
		t.Run("publication/"+refused.name, func(t *testing.T) {
			body := map[string]any{"session": replacement, "revision": replacementRevision}
			var request *http.Request
			if refused.token == "" {
				body["actor"] = apitest.DaemonSessionOf(project)
				request = apitest.BrokerRequest(t, http.MethodPut, path, body, "Bearer agent-token", "")
			} else {
				request = rig.Caller.Presenting(t, http.MethodPut, path, refused.token, body)
			}
			answer := rig.Serve(request)
			apitest.RequireRefused(t, answer, http.StatusForbidden, apicode.RoleHolderForbidden.V1Name())
			requireControllerRecord(t, rig.ReadController(t, project), new(apitest.BrokerTestSession), stored.WrittenAt, new(int64(1)))
			if n := projectEvents(); n != 1 {
				t.Errorf("after a refused publication, have %d controller change events, want 1", n)
			}
		})
	}
	missing := rig.Send(t, "daemon-"+project, http.MethodPut, path, map[string]any{})
	apitest.RequireRefused(t, missing, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	requireControllerRecord(t, rig.ReadController(t, project), new(apitest.BrokerTestSession), stored.WrittenAt, new(int64(1)))
	for _, revision := range []any{nil, "", "1", -1, json.Number("1.0"), json.Number("9223372036854775808"), []int{1, 2}} {
		bad := rig.Send(t, "daemon-"+project, http.MethodPut, path, map[string]any{"session": nil, "revision": revision})
		apitest.RequireRefused(t, bad, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	}
	bad := rig.Publish(t, project, new(replacement), 0)
	apitest.RequireRefused(t, bad, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	requireControllerRecord(t, rig.ReadController(t, project), new(apitest.BrokerTestSession), stored.WrittenAt, new(int64(1)))

	parent := rig.Issue(t, project, "Parent already at zero", map[string]any{"priority": 0})
	publishRoles := func(key string) {
		answer := rig.Send(t, "daemon-"+project, http.MethodPut, "/api/v2/issues/"+key+"/role-holder-set", map[string]any{
			"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: "phase-worker-session"}, {Role: "architect", Session: "architect-session"}},
		})
		apitest.RequireTaken(t, "publish fixture issue roles", answer, http.StatusOK)
	}
	publishRoles(parent.Key)
	makeCases := func(createTitleSuffix string) []apitest.ControllerP0Case {
		cases := rig.P0Cases(t, parent.Key, createTitleSuffix)
		for _, c := range cases {
			if c.Key != "" {
				publishRoles(c.Key)
			}
		}
		return cases
	}
	cases := makeCases("")

	sendAs := func(token string) func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.Send(t, token, method, path, body)
		}
	}
	t.Run("shared-credential-with-the-controller-actor", func(t *testing.T) {
		rig.RequireRefusedP0Cases(t, cases, func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			claimed := make(map[string]any, len(body)+1)
			for name, value := range body {
				claimed[name] = value
			}
			claimed["actor"] = map[string]any{"kind": "session", "id": apitest.BrokerTestSession, "proven": true}
			return apitest.BearerRequest(t, rig.Handler, method, path, claimed)
		})
	})
	for _, token := range []string{"no-role", "phase", "other-controller", "wrong-project", "envoy-claim"} {
		t.Run(token, func(t *testing.T) { rig.RequireRefusedP0Cases(t, cases, sendAs(token)) })
	}
	t.Run("architect", func(t *testing.T) {
		rig.RequireRefusedP0Cases(t, cases[:4], sendAs("architect"))
		body := apitest.ControllerIssueBody(project, "Child filed by the parent's architect", map[string]any{"parent": parent.Key})
		child := apitest.CreatedIssue(t, "the parent's architect can still file an implicit child", sendAs("architect")(t, http.MethodPost, "/api/v1/issues", body))
		testserver.RequireControllerP0Event(t, rig, child, "issue.created", "architect-session", "")
	})

	t.Run("parent-project-does-not-authorize-the-child", func(t *testing.T) {
		body := apitest.ControllerIssueBody(apitest.OtherControllerProject, "Child in the wrong project", map[string]any{"parent": parent.Key})
		rig.RequireRefusedP0Cases(t, []apitest.ControllerP0Case{{Name: "implicit-child", Body: body}}, sendAs("controller"))
	})

	t.Run("registered-controller", func(t *testing.T) {
		rig.RequireAllowedP0Cases(t, cases, "controller", apitest.BrokerTestSession)
	})

	retryCases := makeCases(" (retry)")
	afterReplace := rig.PublishRevision(t, project, new(replacement), replacementRevision)
	requireControllerRecord(t, afterReplace, new(replacement), afterReplace.WrittenAt, new(replacementRevision))
	requireControllerRecord(t, rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 1), new(replacement), afterReplace.WrittenAt, new(replacementRevision))
	requireControllerRecord(t, rig.PublishRevision(t, project, nil, 0), new(replacement), afterReplace.WrittenAt, new(replacementRevision))
	requireControllerRecord(t, rig.PublishRevision(t, project, new(replacement), 4), new(replacement), afterReplace.WrittenAt, new(int64(4)))
	requireControllerRecord(t, rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 3), new(replacement), afterReplace.WrittenAt, new(int64(4)))
	missingRevision = rig.Send(t, "daemon-"+project, http.MethodPut, path, map[string]any{"session": apitest.BrokerTestSession})
	apitest.RequireRefused(t, missingRevision, http.StatusBadRequest, apicode.InvalidProject.V1Name())
	requireControllerRecord(t, rig.ReadController(t, project), new(replacement), afterReplace.WrittenAt, new(int64(4)))
	if n := projectEvents(); n != 2 {
		t.Fatalf("have %d controller change events, want publish and replace only", n)
	}
	t.Run("retired-controller", func(t *testing.T) { rig.RequireRefusedP0Cases(t, retryCases, sendAs("controller")) })

	t.Run("private-project", func(t *testing.T) {
		private := &testserver.PrivateProjectRig{BrokerTokenRig: rig.BrokerTokenRig, Caller: rig.Caller}
		made := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": apitest.PrivateTestProject, "name": "Private project"})
		apitest.RequireTaken(t, "create private test project", made, http.StatusCreated)
		daemon := testserver.LiveDaemonToken(rig.Caller.Jkt)
		daemon.Session, daemon.Projects = "legion-daemon:"+apitest.PrivateTestProject, []string{apitest.PrivateTestProject}
		rig.Broker.Says("daemon-"+apitest.PrivateTestProject, daemon)
		private.MakePrivate(t)
		published := rig.Publish(t, apitest.PrivateTestProject, new("private-controller-session"), 1)
		apitest.RequireTaken(t, "publish own private controller", published, http.StatusOK)
		privatePath := apitest.ControllerAPIPath(apitest.PrivateTestProject)
		read := rig.Send(t, "controller", http.MethodGet, apitest.ControllerReadPath(apitest.PrivateTestProject), nil)
		apitest.RequireRefused(t, read, http.StatusNotFound, apicode.ProjectNotFound.Name())
		clear := rig.Send(t, "controller", http.MethodPut, privatePath, map[string]any{"session": nil})
		apitest.RequireRefused(t, clear, http.StatusForbidden, apicode.ProjectScope.V1Name())
		want := apitest.DecodeBody[apitest.ControllerAPIRecord](t, published)
		requireControllerRecord(t, want, new("private-controller-session"), want.WrittenAt, new(int64(1)))
		requireControllerRecord(t, rig.ReadController(t, apitest.PrivateTestProject), want.Session, want.WrittenAt, new(int64(1)))
	})

	t.Run("refusal-before-settlement", func(t *testing.T) {
		issue := rig.Issue(t, project, "Unsettled issue at priority two", map[string]any{"priority": 2, "spec": "Context\n"})
		if _, err := apitest.ReplaceDocumentText(rig.Database, api.ServerDepsForTest(rig.Served).Docs, issue.PrimaryArtifactID,
			"Context\n\n:::ask{#controller-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
			t.Fatalf("edit the unsettled spec: %v", err)
		}
		versions := apitest.UploadedVersionCount(t, rig.Database, issue.PrimaryArtifactID)
		before := apitest.ReadP0Issue(t, rig.Database, issue.Key)
		refused := rig.Send(t, "controller", http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done", "priority": 0})
		apitest.RequireP0Refusal(t, refused)
		apitest.RequireP0IssueKept(t, rig.Database, issue.Key, before)
		if after := apitest.UploadedVersionCount(t, rig.Database, issue.PrimaryArtifactID); after != versions {
			t.Errorf("refused close settled the document: %d versions, want %d", after, versions)
		}
	})

	t.Run("clear-between-preflight-and-commit", func(t *testing.T) {
		issue := rig.Issue(t, project, "Open issue for preflight revocation", map[string]any{"priority": 2})
		before := apitest.ReadP0Issue(t, rig.Database, issue.Key)
		opened := false
		(*api.ServerAfterIssueLoadForTest(rig.Served)) = func(_ context.Context, key string) { opened = opened || key == issue.Key }
		preflight.After = sync.OnceFunc(func() {
			cleared := rig.AsPerson(t, http.MethodPut, path, map[string]any{"session": nil})
			apitest.RequireTaken(t, "clear by a person", cleared, http.StatusOK)
			record := apitest.DecodeBody[apitest.ControllerAPIRecord](t, cleared)
			if record.Session != nil || record.WrittenAt == nil {
				t.Fatalf("clear returned %+v, want no session and a write time", record)
			}
			requireControllerRecord(t, record, nil, record.WrittenAt, new(int64(4)))
			requireControllerRecord(t, rig.ReadController(t, project), nil, record.WrittenAt, new(int64(4)))
		})
		defer func() { (*api.ServerAfterIssueLoadForTest(rig.Served)) = nil }()
		closing := rig.Caller.Presenting(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, "replacement", map[string]any{"status": "done", "priority": 0})
		refused := rig.Serve(closing.WithContext(apitest.CrossRankMark(closing.Context(), preflight.Request)))
		if !opened {
			t.Fatalf("the close did not pass preflight: status=%d body=%s", refused.Code, refused.Body.String())
		}
		apitest.RequireP0Refusal(t, refused)
		apitest.RequireP0IssueKept(t, rig.Database, issue.Key, before)
	})
	if n := projectEvents(); n != 3 {
		t.Errorf("have %d controller change events, want publish, replace and clear only", n)
	}
	t.Run("cleared-controller", func(t *testing.T) { rig.RequireRefusedP0Cases(t, retryCases, sendAs("replacement")) })

	t.Run("revision-survives-manual-clear-and-revocation", func(t *testing.T) {
		clearedAt := rig.ReadController(t, project).WrittenAt
		requireControllerRecord(t, rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 3), nil, clearedAt, new(int64(4)))
		requireControllerRecord(t, rig.PublishRevision(t, project, new(apitest.BrokerTestSession), 4), nil, clearedAt, new(int64(4)))
		requireControllerRecord(t, rig.PublishRevision(t, project, nil, 4), nil, clearedAt, new(int64(4)))
		restored := rig.PublishRevision(t, project, new(replacement), 4)
		if core.DerefForTest(restored.Session) != replacement || restored.WrittenAt == nil {
			t.Fatalf("equal-revision restore returned %+v, want %s and a write time", restored, replacement)
		}
		requireControllerRecord(t, restored, new(replacement), restored.WrittenAt, new(int64(4)))
		revoked := rig.PublishRevision(t, project, nil, 5)
		if revoked.Session != nil || revoked.WrittenAt == nil {
			t.Fatalf("daemon revocation returned %+v, want no session and a write time", revoked)
		}
		requireControllerRecord(t, revoked, nil, revoked.WrittenAt, new(int64(5)))
		requireControllerRecord(t, rig.PublishRevision(t, project, new(replacement), 4), nil, revoked.WrittenAt, new(int64(5)))
		requireControllerRecord(t, rig.PublishRevision(t, project, new(replacement), 5), nil, revoked.WrittenAt, new(int64(5)))
		requireControllerRecord(t, rig.PublishRevision(t, project, nil, 5), nil, revoked.WrittenAt, new(int64(5)))
		requireControllerRecord(t, rig.ReadController(t, project), nil, revoked.WrittenAt, new(int64(5)))
		if n := projectEvents(); n != 5 {
			t.Fatalf("have %d controller change events, want one more each for the restore and daemon revocation", n)
		}
		t.Run("revoked-controller", func(t *testing.T) { rig.RequireRefusedP0Cases(t, retryCases, sendAs("replacement")) })
	})

	t.Run("manual-clear-ignores-a-supplied-revision", func(t *testing.T) {
		for _, revision := range []any{int64(math.MaxInt64), "1"} {
			cleared := rig.AsPerson(t, http.MethodPut, apitest.ControllerAPIPath(apitest.OtherControllerProject), map[string]any{
				"session": nil, "revision": revision,
			})
			apitest.RequireTaken(t, "manual clear with a supplied revision", cleared, http.StatusOK)
			record := apitest.DecodeBody[apitest.ControllerAPIRecord](t, cleared)
			if record.WrittenAt == nil {
				t.Fatal("manual clear did not return its write time")
			}
			requireControllerRecord(t, record, nil, record.WrittenAt, new(int64(1)))
			requireControllerRecord(t, rig.ReadController(t, apitest.OtherControllerProject), nil, record.WrittenAt, new(int64(1)))
			restored := rig.PublishRevision(t, apitest.OtherControllerProject, new("other-controller-session"), 1)
			requireControllerRecord(t, restored, new("other-controller-session"), restored.WrittenAt, new(int64(1)))
		}
	})
}

func TestProjectControllerClearIsTheDaemonsOrAPersons(t *testing.T) {
	t.Parallel()
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{})
	const project = apitest.BrokerTestProject
	path := apitest.ControllerAPIPath(project)
	rig.SaySession("controller", project, apitest.BrokerTestSession)
	rig.SaySession("phase", project, "phase-worker-session")
	rig.SaySession("without-legion-status", project, "legion-daemon:"+project)
	rig.Broker.Says("person-scoped", apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
	personal := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
	scopeless := testserver.PersonalTokenHolding(t, rig.Database)
	type clearRequest func(*testing.T, map[string]any) *httptest.ResponseRecorder
	brokerTokenOn := func(token, target string) clearRequest {
		return func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.Send(t, token, http.MethodPut, target, body)
		}
	}
	brokerToken := func(token string) clearRequest { return brokerTokenOn(token, path) }
	bearer := func(token string, actor map[string]any) clearRequest {
		return func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			body["actor"] = actor
			return apitest.BearerTokenRequest(t, rig.Handler, http.MethodPut, path, token, body)
		}
	}
	var revision int64
	bind := func(t *testing.T) apitest.ControllerAPIRecord {
		t.Helper()
		revision++
		return rig.PublishRevision(t, project, new(apitest.BrokerTestSession), revision)
	}
	readController := func(t *testing.T) apitest.ControllerAPIRecord {
		t.Helper()
		read := rig.AsPerson(t, http.MethodGet, apitest.ControllerReadPath(project), nil)
		apitest.RequireTaken(t, "read controller of "+project, read, http.StatusOK)
		return apitest.ControllerAPIRecord(apitest.DecodeBody[legionwire.ProjectControllerRecord](t, read))
	}

	bound := bind(t)
	payloadcases.RequireNewest(t, rig.Database.Pool, apitest.RecordedPayloads+"project.controller_changed-writer-first-controller.json", map[string]any{
		"session": apitest.BrokerTestSession, "written_at": bound.WrittenAt,
	})
	for _, refused := range []struct {
		name string
		send clearRequest
	}{
		{"a worker of the project", brokerToken("phase")},
		{"a worker of the project on /api/v2", func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			answer := brokerTokenOn("phase", "/api/v2/projects/"+project+"/controller")(t, body)
			testserver.NewTourContract(t).HoldStatusOrDefault(t, testserver.TableRoute(t, "PUT /api/v2/projects/{key}/controller"), answer)
			return answer
		}},
		{"the project's controller", brokerToken("controller")},
		{"another project's daemon", brokerToken("daemon-" + apitest.OtherControllerProject)},
		{"the daemon's session without legion-status", brokerToken("without-legion-status")},
		{"the shared agent token naming the daemon's session", bearer("agent-token", apitest.DaemonSessionOf(project))},
		{"a person's token without the person scope", bearer(scopeless, apitest.SessionActor())},
	} {
		t.Run("refused/"+refused.name, func(t *testing.T) {
			before := rig.ControllerChanges(t, project)
			answer := refused.send(t, map[string]any{"session": nil, "revision": revision + 1})
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer)
			if answer.Code != http.StatusForbidden || refusal.Code != apicode.RoleHolderForbidden.V1Name() {
				t.Errorf("status=%d body=%s, want 403 %s", answer.Code, answer.Body.String(), apicode.RoleHolderForbidden.V1Name())
			}
			requireControllerRecord(t, readController(t), new(apitest.BrokerTestSession), bound.WrittenAt, new(revision))
			if after := rig.ControllerChanges(t, project); after != before {
				t.Errorf("a refused clear appended %d controller change events", after-before)
			}
		})
	}

	for _, cleared := range []struct {
		name    string
		send    clearRequest
		revised bool
	}{
		{name: "the project's daemon", revised: true, send: func(t *testing.T, _ map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.Publish(t, project, nil, revision+1)
		}},
		{name: "a person at a browser", send: func(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.AsPerson(t, http.MethodPut, path, body)
		}},
		{name: "a person's token holding the person scope", send: bearer(personal, apitest.SessionActor())},
		{name: "a person's broker token", send: brokerToken("person-scoped")},
	} {
		t.Run("cleared/"+cleared.name, func(t *testing.T) {
			restored := bind(t)
			before := rig.ControllerChanges(t, project)
			answer := cleared.send(t, map[string]any{"session": nil})
			apitest.RequireTaken(t, "clear by "+cleared.name, answer, http.StatusOK)
			if cleared.revised {
				revision++
			}
			record := apitest.DecodeBody[legionwire.ProjectControllerRecord](t, answer)
			if record.Session != nil || record.WrittenAt == nil || !record.WrittenAt.After(*restored.WrittenAt) {
				t.Fatalf("clear by %s returned %+v, want no session and a write time after %v", cleared.name, record, restored.WrittenAt)
			}
			payloadcases.RequireNewest(t, rig.Database.Pool, apitest.RecordedPayloads+"project.controller_changed-writer-cleared.json", map[string]any{
				"previous_session": apitest.BrokerTestSession, "written_at": record.WrittenAt,
			})
			stored := rig.StoredControllerWrittenAt(t, project)
			requireControllerRecord(t, apitest.ControllerAPIRecord(record), nil, stored, new(revision))
			requireControllerRecord(t, readController(t), nil, stored, new(revision))
			if after := rig.ControllerChanges(t, project); after != before+1 {
				t.Errorf("the clear by %s appended %d controller change events, want 1", cleared.name, after-before)
			}
		})
	}
}
