package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func closeNewIssueSettingsToRequests(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "let row security withhold the settings from requests", `alter table new_issue_settings enable row level security`)
}

func TestNewIssueSettingsNameASessionOnlyToWhoeverSeesIt(t *testing.T) {
	t.Parallel()
	const administrator = "administrator@example.com"
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{admins: []string{administrator}}), func(f *sightFixture) {
		saved := dispatchRequest(t, f.rig.handler, http.MethodPut, "/api/v2/settings/new-issue",
			map[string]any{"label": "intake", "session": sightHiddenSession}, "alice")
		requireTaken(t, "name HIDDEN's session", saved, http.StatusOK)
	})
	seedMember(t, f.rig.database, f.rig.deps, administrator, "full", "")
	closeNewIssueSettingsToRequests(t, f.rig.database)
	named := newIssueSettings{Label: "intake", Session: sightHiddenSession}
	withheld := newIssueSettings{Label: "intake"}
	asPerson := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
		}
	}
	asAgentOf := func(login string) func(string) *httptest.ResponseRecorder {
		token := personalTokenOwnedBy(t, f.rig.database, login, model.ScopePerson)
		return func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, f.rig.handler, http.MethodGet, path, nil, token)
		}
	}
	readers := []struct {
		name            string
		read            func(path string) *httptest.ResponseRecorder
		private, public newIssueSettings
	}{
		{"a person on the project", asPerson(sightControl), named, named},
		{"a person off the project", asPerson(sightOutsider), withheld, named},
		{"an administrator off the project", asPerson(administrator), withheld, named},
		{"a limited member of another project", asPerson(sightRestricted), withheld, withheld},
		{"an agent whose token does not list the project", asAgentOf(sightControl), withheld, named},
	}
	paths := []string{"/api/v1/settings/new-issue", "/api/v2/settings/new-issue"}
	for _, reader := range readers {
		for _, path := range paths {
			answer := reader.read(path)
			requireTaken(t, reader.name+" reads "+path, answer, http.StatusOK)
			if got := decodeBody[newIssueSettings](t, answer); got != reader.private {
				t.Errorf("beside a private project %s reads %+v at %s, want %+v", reader.name, got, path, reader.private)
			}
		}
	}
	f.rig.served.newIssueOverride.Store(&named)
	if got := decodeBody[newIssueSettings](t, asPerson(sightOutsider)(paths[0])); got != withheld {
		t.Errorf("a person off the project reads %+v from one process's own setting, want %+v", got, withheld)
	}
	f.rig.served.newIssueOverride.Store(nil)
	f.hiddenNoLonger(t)
	for _, reader := range readers {
		want, err := json.Marshal(reader.public)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			answer := reader.read(path)
			if answer.Code != http.StatusOK || answer.Body.String() != string(want)+"\n" {
				t.Errorf("with every project public %s reads %d %q at %s, want %q", reader.name, answer.Code, answer.Body, path, want)
			}
		}
	}
}

func TestASaveKeepsTheNewIssueSessionItsWriterCannotSee(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{newIssueLabel: "environment", newIssueSession: sightHiddenSession}), nil)
	closeNewIssueSettingsToRequests(t, f.rig.database)
	const seenSession = "session-of-SEEN-0001"
	seedExec(t, f.rig.database, "place another session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, seenSession, sightSeen)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/settings/new-issue"
		save := func(login, label, session string) string {
			t.Helper()
			answer := dispatchRequest(t, f.rig.handler, http.MethodPut, path, map[string]any{"label": label, "session": session}, login)
			requireTaken(t, version+": save "+label+" as "+login, answer, http.StatusOK)
			return answer.Body.String()
		}
		require := func(when, login string, want newIssueSettings) {
			t.Helper()
			answer := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, version+": read as "+login, answer, http.StatusOK)
			if got := decodeBody[newIssueSettings](t, answer); got != want {
				t.Errorf("%s, %s: %s reads %+v, want %+v", version, when, login, got, want)
			}
		}
		require("with nothing stored", sightOutsider, newIssueSettings{Label: "environment"})
		save(sightOutsider, "first", "")
		require("after a first save with no session", sightControl, newIssueSettings{Label: "first", Session: sightHiddenSession})
		besideHidden := save(sightOutsider, "second", "")
		require("after a second save with no session", sightControl, newIssueSettings{Label: "second", Session: sightHiddenSession})
		require("after a second save with no session", sightOutsider, newIssueSettings{Label: "second"})
		save(sightControl, "third", "")
		require("after a save with no session by one who sees it", sightControl, newIssueSettings{Label: "third"})
		if besideNone := save(sightOutsider, "second", ""); besideNone != besideHidden {
			t.Errorf("%s: a save beside a hidden session answers %s, and one beside no session %s; want one answer", version, besideHidden, besideNone)
		}
		save(sightControl, "fourth", sightHiddenSession)
		save(sightOutsider, "fifth", seenSession)
		require("after another session replaced the hidden one", sightControl, newIssueSettings{Label: "fifth", Session: seenSession})
		save(sightOutsider, "sixth", "")
		require("after a save with no session by one who sees the other session", sightControl, newIssueSettings{Label: "sixth"})
		requireTaken(t, version+": remove the stored settings", dispatchRequest(t, f.rig.handler, http.MethodDelete, path, nil, sightOutsider), http.StatusNoContent)
		require("after one who does not see the environment's session removed the stored settings", sightControl,
			newIssueSettings{Label: "environment", Session: sightHiddenSession})
	}
	f.hiddenNoLonger(t)
	const path = "/api/v2/settings/new-issue"
	read := func(login string) newIssueSettings {
		t.Helper()
		return decodeBody[newIssueSettings](t, dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login))
	}
	environment := newIssueSettings{Label: "environment", Session: sightHiddenSession}
	wantAccess(t, "a limited member's save with every project public", dispatchRequest(t, f.rig.handler, http.MethodPut, path,
		map[string]any{"label": "limited", "session": ""}, sightRestricted), http.StatusForbidden, apicode.RestrictedMember)
	if whole, limited := read(sightControl), read(sightRestricted); whole != environment || limited != (newIssueSettings{Label: "environment"}) {
		t.Errorf("after a limited member's refused save a full member reads %+v and the limited one %+v, want %+v and no session", whole, limited, environment)
	}
	requireTaken(t, "clear the session with every project public", dispatchRequest(t, f.rig.handler, http.MethodPut, path,
		map[string]any{"label": "public", "session": ""}, sightOutsider), http.StatusOK)
	if got := decodeBody[newIssueSettings](t, dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, sightControl)); got != (newIssueSettings{Label: "public"}) {
		t.Errorf("a save with no session stored %+v with every project public, want the session cleared", got)
	}
}

func TestNewIssueSettingsReachTheirRowOnlyUnderTheirOwnerRules(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	closeNewIssueSettingsToRequests(t, database)
	served := directServer(Deps{Store: storetest.Request(t, database), issuesDeps: issuesDeps{NewIssueLabel: "environment", NewIssueSession: "environment-session"}})
	request := func(method string, set newIssueSettings, rules ...store.OwnerRule) *http.Request {
		t.Helper()
		ctx := withHeldViewer(t.Context(), model.Viewer{Person: "alice", Open: true})
		ctx = store.WithViewer(ctx, store.Viewer{Person: "alice", Open: true})
		ctx = store.WithOwnerRules(ctx, "a route of this test", rules)
		ctx = store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var role string
			var rows int
			if err := tx.QueryRow(ctx, `select current_user::text, (select count(*) from new_issue_settings)`).Scan(&role, &rows); err != nil {
				return err
			}
			if role != store.RequestRole || rows != 0 {
				t.Errorf("the %s commits as %s and reads %d settings, want %s and none", method, role, rows, store.RequestRole)
			}
			return nil
		})
		ctx = context.WithValue(ctx, admittedCallerKey{}, resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice"}, human: true})
		sent := httptest.NewRequest(method, "/api/v2/settings/new-issue", nil).WithContext(ctx)
		label, err := json.Marshal(set.Label)
		if err != nil {
			t.Fatal(err)
		}
		session, err := json.Marshal(set.Session)
		if err != nil {
			t.Fatal(err)
		}
		decoded := &v2Request{bodyRead: true, body: actorInput{}}
		if method == http.MethodPut {
			decoded.body = putNewIssueSettingsInput{Label: set.Label, Session: set.Session}
			decoded.members = map[string]json.RawMessage{"label": label, "session": session}
		}
		return withDecodedV2(sent, decoded)
	}
	answers := func(what string, handler http.HandlerFunc, sent *http.Request, status int) {
		t.Helper()
		answer := httptest.NewRecorder()
		handler(answer, sent)
		requireTaken(t, what, answer, status)
	}
	stored := func() string {
		t.Helper()
		var set string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce((select label || '/' || session || '/' || (updated_by->>'id')
			from new_issue_settings), 'none')`).Scan(&set); err != nil {
			t.Fatal(err)
		}
		return set
	}
	set := newIssueSettings{Label: "intake", Session: "stored-session"}
	answers("save the settings", served.putNewIssueSettings, request(http.MethodPut, set, store.OwnerWritesNewIssueSettings), http.StatusOK)
	if got := stored(); got != "intake/stored-session/alice" {
		t.Fatalf("the save stored %s", got)
	}
	if got, err := served.configuredNewIssue(request(http.MethodGet, newIssueSettings{}, store.OwnerReadsNewIssueSettings)); err != nil || got != set {
		t.Fatalf("a request reads %+v, %v, want the stored %+v and not the environment's", got, err, set)
	}
	if got, err := served.configuredNewIssue(request(http.MethodGet, newIssueSettings{}, store.OwnerWritesNewIssueSettings)); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a read under the rule of the writes answers %+v, %v, want its refusal", got, err)
	}
	answers("save under the rule of the reads", served.putNewIssueSettings,
		request(http.MethodPut, newIssueSettings{Label: "refused"}, store.OwnerReadsNewIssueSettings), http.StatusInternalServerError)
	answers("remove under the rule of the reads", served.deleteNewIssueSettings,
		request(http.MethodDelete, newIssueSettings{}, store.OwnerReadsNewIssueSettings), http.StatusInternalServerError)
	if got := stored(); got != "intake/stored-session/alice" {
		t.Fatalf("the refused writes left %s", got)
	}
	answers("remove the settings", served.deleteNewIssueSettings, request(http.MethodDelete, newIssueSettings{}, store.OwnerWritesNewIssueSettings), http.StatusNoContent)
	if got := stored(); got != "none" {
		t.Fatalf("the removal left %s", got)
	}
}
