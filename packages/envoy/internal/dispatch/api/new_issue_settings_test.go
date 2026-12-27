package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A deployment that configured neither setting answers both empty, so the bar files an issue
// with no label and starts no conversation on it; one that configured both answers both.
func TestTheNewIssueSettingsReadAnswersWhatTheDeploymentConfigured(t *testing.T) {
	t.Parallel()
	bare := newTestHandler(t)
	if read := decodeBody[newIssueSettings](t, dispatchRequest(t, bare, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice")); read.Label != "" || read.Session != "" {
		t.Fatalf("a deployment that configured neither = %+v, want both empty", read)
	}

	handler, _, _ := newTestServer(t, testServerOptions{newIssueLabel: "from-the-bar", newIssueSession: "sess-1"})
	read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/new-issue", nil, "alice"))
	if read.Label != "from-the-bar" || read.Session != "sess-1" {
		t.Fatalf("configured settings read = %+v, want the label and the session", read)
	}
}

// A session id that is no session id, and a label longer than one an issue may carry, refuse
// startup rather than being carried as configuration no issue can ever take.
// If this test fails because it is brittle, delete it.
func TestNewDepsRefusesNewIssueSettingsNoIssueCouldTake(t *testing.T) {
	t.Parallel()
	if _, err := NewDeps(DepsInput{NewIssueSession: "two words"}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_NEW_ISSUE_SESSION") {
		t.Fatalf("a session that is no session id = %v, want it named", err)
	}
	if _, err := NewDeps(DepsInput{NewIssueLabel: strings.Repeat("x", contracts.IssueLabelMax+1)}); err == nil ||
		!strings.Contains(err.Error(), "DISPATCH_NEW_ISSUE_LABEL") {
		t.Fatalf("a label no issue may carry = %v, want it named", err)
	}
	deps, err := NewDeps(withDocumentService(t, DepsInput{NewIssueLabel: " from-the-bar ", NewIssueSession: " sess-1 "}))
	if err != nil || deps.NewIssueLabel != "from-the-bar" || deps.NewIssueSession != "sess-1" {
		t.Fatalf("settings with blanks around them = %q, %q, %v; want them trimmed", deps.NewIssueLabel, deps.NewIssueSession, err)
	}
}

func TestNewIssueSettingsRefuseUnavailableDatabase(t *testing.T) {
	t.Parallel()
	s := &server{}
	for _, tc := range []struct {
		name, method, body string
		handler            http.HandlerFunc
	}{
		{"read", http.MethodGet, "", s.getNewIssueSettings},
		{"write", http.MethodPut, `{"label":"intake","session":""}`, s.putNewIssueSettings},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, "/api/v1/settings/new-issue", strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice"}, human: true}))
			if tc.method == http.MethodPut {
				request = withDecodedV2(request, &v2Request{
					body: putNewIssueSettingsInput{Label: "intake", Session: ""}, bodyRead: true,
					members: map[string]json.RawMessage{"label": []byte(`"intake"`), "session": []byte(`""`)},
				})
			}
			answer := httptest.NewRecorder()
			tc.handler(answer, request)
			if code, _ := refusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" {
				t.Fatalf("%s: status=%d body=%s, want DATABASE_UNAVAILABLE", tc.name, answer.Code, answer.Body.String())
			}
		})
	}
}

func TestSettingsWriteHandlersUseDecodedBody(t *testing.T) {
	t.Parallel()
	s := &server{}
	for _, tc := range []struct {
		name    string
		body    any
		handler http.HandlerFunc
	}{
		{"new-issue", putNewIssueSettingsInput{Label: "intake", Session: ""}, s.putNewIssueSettings},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, "/api/v2/settings/test", strings.NewReader("not JSON"))
			request.Header.Set("Content-Type", "application/json")
			request.SetPathValue("key", "CORE")
			request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice"}, human: true}))
			request = withDecodedV2(request, &v2Request{
				body: tc.body, bodyRead: true,
				members: map[string]json.RawMessage{"label": []byte(`"intake"`), "session": []byte(`""`)},
			})
			answer := httptest.NewRecorder()
			tc.handler(answer, request)
			if code, _ := refusalOf(t, answer); answer.Code != http.StatusServiceUnavailable || code != "DATABASE_UNAVAILABLE" {
				t.Fatalf("%s: status=%d body=%s, want decoded request to reach DATABASE_UNAVAILABLE", tc.name, answer.Code, answer.Body.String())
			}
		})
	}
}

func TestNewIssueSettingsWritesAreSharedAndValidateInput(t *testing.T) {
	t.Parallel()
	first, database, _ := newTestServer(t, testServerOptions{newIssueLabel: "environment", newIssueSession: "env-session"})
	second, _, _ := newTestServer(t, testServerOptions{store: database, newIssueLabel: "environment", newIssueSession: "env-session"})
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/settings/new-issue"
		if got := decodeBody[newIssueSettings](t, dispatchRequest(t, second, http.MethodGet, path, nil, "alice")); got.Label != "environment" || got.Session != "env-session" {
			t.Fatalf("%s fallback: %+v", version, got)
		}
		response := dispatchRequest(t, first, http.MethodPut, path,
			map[string]any{"label": "written-" + version, "session": "session-2"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s write: %d %s", version, response.Code, response.Body.String())
		}
		got := decodeBody[newIssueSettings](t, dispatchRequest(t, second, http.MethodGet, path, nil, "alice"))
		if got.Label != "written-"+version || got.Session != "session-2" {
			t.Fatalf("%s second server read: %+v", version, got)
		}
		restarted, _, _ := newTestServer(t, testServerOptions{store: database, newIssueLabel: "different-environment", newIssueSession: "other-session"})
		if read := decodeBody[newIssueSettings](t, dispatchRequest(t, restarted, http.MethodGet, path, nil, "alice")); read != got {
			t.Fatalf("%s restarted server did not use stored values: %+v", version, read)
		}
		for _, bad := range []map[string]any{
			{"label": "x", "session": "not a session"},
			{"label": strings.Repeat("x", contracts.IssueLabelMax+1), "session": ""},
			{"label": "missing-session"},
			{"session": "session-2"},
			{"label": nil, "session": ""},
			{"label": "", "session": nil},
			{"Label": "x", "session": ""},
			{"label": "x", "Session": ""},
		} {
			refused := dispatchRequest(t, first, http.MethodPut, path, bad, "alice")
			if refused.Code != http.StatusBadRequest {
				t.Fatalf("%s invalid write: %d %s", version, refused.Code, refused.Body.String())
			}
			if read := decodeBody[newIssueSettings](t, dispatchRequest(t, second, http.MethodGet, path, nil, "alice")); read != got {
				t.Fatalf("%s refused write changed value: %+v", version, read)
			}
		}
		cleared := dispatchRequest(t, first, http.MethodPut, path, map[string]any{"label": "", "session": ""}, "alice")
		if cleared.Code != http.StatusOK {
			t.Fatalf("%s clear: %d %s", version, cleared.Code, cleared.Body.String())
		}
		if read := decodeBody[newIssueSettings](t, dispatchRequest(t, second, http.MethodGet, path, nil, "alice")); read.Label != "" || read.Session != "" {
			t.Fatalf("%s clear restored environment: %+v", version, read)
		}
		reset := dispatchRequest(t, first, http.MethodDelete, path, nil, "alice")
		if reset.Code != http.StatusNoContent {
			t.Fatalf("%s reset: %d %s", version, reset.Code, reset.Body.String())
		}
		if read := decodeBody[newIssueSettings](t, dispatchRequest(t, second, http.MethodGet, path, nil, "alice")); read.Label != "environment" || read.Session != "env-session" {
			t.Fatalf("%s reset did not restore environment: %+v", version, read)
		}
		if again := dispatchRequest(t, first, http.MethodDelete, path, nil, "alice"); again.Code != http.StatusNoContent {
			t.Fatalf("%s reset absent row: %d %s", version, again.Code, again.Body.String())
		}

		writer := personalTokenHolding(t, database, model.ScopeSettings)
		withoutActor := agentRequest(t, first, http.MethodDelete, path, nil, writer)
		if code, _ := refusalOf(t, withoutActor); withoutActor.Code != http.StatusBadRequest || code != "ACTOR_KIND" {
			t.Fatalf("%s reset without actor: %d %s", version, withoutActor.Code, withoutActor.Body.String())
		}
		withActor := agentRequest(t, first, http.MethodDelete, path, map[string]any{"actor": map[string]string{"kind": "session", "id": "session-2"}}, writer)
		if withActor.Code != http.StatusNoContent {
			t.Fatalf("%s reset with actor: %d %s", version, withActor.Code, withActor.Body.String())
		}
	}
}

// A credential named for one project holds no settings scope, so the gate refuses it the
// deployment's new-issue defaults before the project check would: 403 OAUTH_SCOPE_REQUIRED naming
// settings, and nothing is written.
func TestNewIssueSettingsRefuseProjectScopedCredentials(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/settings/new-issue"
		before := decodeBody[newIssueSettings](t, rig.asPerson(t, http.MethodGet, path, nil))
		response := rig.send(t, scopedToken, http.MethodPut, path, map[string]any{"label": "x", "session": ""})
		if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() ||
			response.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopeSettings) {
			t.Fatalf("%s scoped write: %d %s", version, response.Code, response.Body.String())
		}
		deleted := rig.send(t, scopedToken, http.MethodDelete, path, nil)
		if code, _ := refusalOf(t, deleted); deleted.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() {
			t.Fatalf("%s scoped delete: %d %s", version, deleted.Code, deleted.Body.String())
		}
		if after := decodeBody[newIssueSettings](t, rig.asPerson(t, http.MethodGet, path, nil)); after != before {
			t.Fatalf("%s scoped writes changed the defaults from %+v to %+v", version, before, after)
		}
	}
}

func TestNewIssueSettingsKeyedWritesSurviveLostAnswers(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const path = "/api/v2/settings/new-issue"
	firstValue := map[string]any{"label": "first", "session": ""}
	laterValue := map[string]any{"label": "later", "session": ""}
	for _, tc := range []struct {
		method string
		body   any
		status int
	}{
		{http.MethodPut, firstValue, http.StatusOK},
		{http.MethodDelete, nil, http.StatusNoContent},
	} {
		t.Run(tc.method, func(t *testing.T) {
			if seeded := dispatchRequest(t, handler, http.MethodPut, path, firstValue, "alice"); seeded.Code != http.StatusOK {
				t.Fatalf("seed: %d %s", seeded.Code, seeded.Body.String())
			}
			key := "new-issue-" + tc.method
			first := keyedRequest(t, handler, tc.method, path, tc.body, "alice", key)
			if first.Code != tc.status {
				t.Fatalf("first: %d %s", first.Code, first.Body.String())
			}
			if !committedAt(t, database, key) {
				t.Fatal("the setting write committed without marking its key")
			}
			loseAnswer(t, database, key)
			if later := dispatchRequest(t, handler, http.MethodPut, path, laterValue, "alice"); later.Code != http.StatusOK {
				t.Fatalf("later write: %d %s", later.Code, later.Body.String())
			}
			again := keyedRequest(t, handler, tc.method, path, tc.body, "alice", key)
			if code, _ := refusalOf(t, again); again.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
				t.Fatalf("retry: %d %s, want KEY_COMMITTED", again.Code, again.Body.String())
			}
			read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
			if read.Label != "later" || read.Session != "" {
				t.Fatalf("retry changed later setting: %+v", read)
			}
		})
	}
}

func TestNewIssueSettingsWritesLogTheActor(t *testing.T) {
	// Not parallel: captureLog replaces the process-wide logger.
	handler, database := newTestHandlerWithStore(t)
	writer := personalTokenHolding(t, database, model.ScopeSettings)
	logged := captureLog(t)
	for _, tc := range []struct {
		version, method, actorKind, actorID string
		bearer                              bool
	}{
		{"v1", http.MethodPut, "user", "alice", false},
		{"v1", http.MethodDelete, "user", "alice", false},
		{"v2", http.MethodPut, "session", "session-2", true},
		{"v2", http.MethodDelete, "session", "session-2", true},
	} {
		t.Run(tc.version+"/"+tc.method, func(t *testing.T) {
			body := map[string]any{"actor": map[string]string{"kind": "session", "id": "session-2"}}
			if tc.method == http.MethodPut {
				body["label"], body["session"] = "private-label", ""
			}
			before := len(logged.String())
			path := "/api/" + tc.version + "/settings/new-issue"
			var response *httptest.ResponseRecorder
			if tc.bearer {
				response = agentRequest(t, handler, tc.method, path, body, writer)
			} else {
				response = dispatchRequest(t, handler, tc.method, path, body, "alice")
			}
			if response.Code != http.StatusOK && response.Code != http.StatusNoContent {
				t.Fatalf("write: %d %s", response.Code, response.Body.String())
			}
			log := logged.String()[before:]
			for _, want := range []string{"dispatch: request", "method=" + tc.method, "route=" + path, "caller_kind=" + tc.actorKind, "caller=" + tc.actorID} {
				if !strings.Contains(log, want) {
					t.Fatalf("audit log %q does not contain %q", log, want)
				}
			}
			if strings.Contains(log, "private-label") {
				t.Fatalf("audit log exposes the setting value: %q", log)
			}
		})
	}
}

func TestNewIssueSettingsIgnoreCaseVariantMembers(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, version := range []string{"v1", "v2"} {
		for _, body := range []string{
			`{"label":"canonical","session":"","Label":"overridden","Session":"session-other"}`,
			`{"label":"canonical","session":"","Label":123,"Session":false}`,
		} {
			t.Run(version+"/"+body, func(t *testing.T) {
				path := "/api/" + version + "/settings/new-issue"
				request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "alice")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != http.StatusOK {
					t.Fatalf("write: %d %s", response.Code, response.Body.String())
				}
				got := decodeBody[newIssueSettings](t, response)
				if got.Label != "canonical" || got.Session != "" {
					t.Fatalf("case-variant members changed canonical values: %+v", got)
				}
				read := decodeBody[newIssueSettings](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
				if read != got {
					t.Fatalf("stored value = %+v, want %+v", read, got)
				}
			})
		}
	}
}

func TestNewIssueSettingsTypeErrorsNameTheMember(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, version := range []string{"v1", "v2"} {
		for _, tc := range []struct {
			member string
			body   map[string]any
		}{
			{"label", map[string]any{"label": 123, "session": ""}},
			{"session", map[string]any{"label": "x", "session": 123}},
			{"actor", map[string]any{"label": "x", "session": "", "actor": 123}},
		} {
			t.Run(version+"/"+tc.member, func(t *testing.T) {
				path := "/api/" + version + "/settings/new-issue"
				response := dispatchRequest(t, handler, http.MethodPut, path, tc.body, "alice")
				code, message := refusalOf(t, response)
				if response.Code != http.StatusBadRequest || code != "INVALID_JSON" || !strings.Contains(message, tc.member+":") {
					t.Fatalf("response %d %s, want INVALID_JSON naming %s", response.Code, response.Body.String(), tc.member)
				}
			})
		}
	}
}

// TestASaveKeepsTheNewIssueSessionThatItsWriterCannotSee: a full member outside the project of the configured session
// saves a label. The read showed them no session, so an empty one leaves the session where it is, and their answer is
// the one of a save beside no session. Another session replaces it, and whoever sees the session can clear it.
func TestASaveKeepsTheNewIssueSessionThatItsWriterCannotSee(t *testing.T) {
	t.Parallel()
	outsider := followerReaders[0].login
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig, _ := newHiddenReadsRig(t)
			path := "/api/" + version + "/settings/new-issue"
			save := func(login, label, session string) *httptest.ResponseRecorder {
				t.Helper()
				response := dispatchRequest(t, rig.handler, http.MethodPut, path, map[string]any{"label": label, "session": session}, login)
				requireTaken(t, "save "+label+" and the session "+session+" as "+login, response, http.StatusOK)
				return response
			}
			require := func(when, login string, want newIssueSettings) {
				t.Helper()
				response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
				requireTaken(t, "read the settings as "+login, response, http.StatusOK)
				if got := decodeBody[newIssueSettings](t, response); got != want {
					t.Errorf("%s, %s reads %+v, want %+v", when, login, got, want)
				}
			}
			save(brokerTestPerson, "first", readHidden)
			rig.makePrivate(t)
			require("before the save", outsider, newIssueSettings{Label: "first"})

			kept := save(outsider, "second", "")
			require("after a save with no session", brokerTestPerson, newIssueSettings{Label: "second", Session: readHidden})
			require("after a save with no session", outsider, newIssueSettings{Label: "second"})

			save(outsider, "third", readShown)
			require("after a save with another session", brokerTestPerson, newIssueSettings{Label: "third", Session: readShown})
			save(outsider, "fourth", "")
			require("after a save by one who sees the session", brokerTestPerson, newIssueSettings{Label: "fourth"})

			if beside := save(outsider, "second", ""); beside.Body.String() != kept.Body.String() {
				t.Errorf("a save beside a hidden session answers %s, and one beside no session %s; want one answer", kept.Body, beside.Body)
			}
			save(brokerTestPerson, "fifth", readHidden)
			save(brokerTestPerson, "sixth", "")
			require("after the owner cleared the hidden session", brokerTestPerson, newIssueSettings{Label: "sixth"})
		})
	}
}

// TestTheFirstSaveKeepsTheEnvironmentsSessionThatItsWriterCannotSee: nothing is stored yet, so a save that stored an
// empty session would take the environment's own out of use.
func TestTheFirstSaveKeepsTheEnvironmentsSessionThatItsWriterCannotSee(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{newIssueLabel: "environment", newIssueSession: readHidden})
	outsider := followerReaders[0]
	rig.seedReader(t, outsider)
	seedExec(t, rig.database, "the session of the hidden project", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $3)`, readHidden, privateTestProject, brokerTestPerson)
	endSessionFill(t, rig.database)
	rig.makePrivate(t)
	const path = "/api/v2/settings/new-issue"
	saved := dispatchRequest(t, rig.handler, http.MethodPut, path, map[string]any{"label": "stored", "session": ""}, outsider.login)
	requireTaken(t, "save the first label as "+outsider.login, saved, http.StatusOK)
	for login, want := range map[string]newIssueSettings{
		outsider.login:   {Label: "stored"},
		brokerTestPerson: {Label: "stored", Session: readHidden},
	} {
		read := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		requireTaken(t, "read the settings as "+login, read, http.StatusOK)
		if got := decodeBody[newIssueSettings](t, read); got != want {
			t.Errorf("%s reads %+v, want %+v", login, got, want)
		}
	}
}
