package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheInboxAndItsCountsNameNoHiddenRequester: both reads ask in their own statement whether a project is private, which
// the policy on projects hides from the caller. The control asks with that caller's rights: the statement then names the
// requester of a readable approval, and the route still leaves the name out of its answer.
func TestTheInboxAndItsCountsNameNoHiddenRequester(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const (
		outsider  = "inbox-outsider@example.com"
		requester = "private-requester-session"
		token     = "private-requester-token"
		question  = "Which hidden vendor signs"
	)
	readable := rig.issue(t, brokerTestProject, "Readable approval", map[string]any{"spec": "# Spec\n\nReadable words."})
	hidden := rig.issue(t, privateTestProject, "Hidden work", nil)
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	rig.makePrivate(t)

	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = requester, []string{privateTestProject}
	rig.broker.Says(token, answer)
	specification := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+readable, nil)).PrimaryArtifactID
	requireTaken(t, "request approval as a session of the private project",
		rig.send(t, token, http.MethodPost, "/api/v1/artifacts/"+specification+"/approval-requests", map[string]any{}), http.StatusCreated)
	requireTaken(t, "ask on the private issue",
		rig.send(t, token, http.MethodPost, "/api/v1/issues/"+hidden+"/asks", map[string]any{"question": question}), http.StatusCreated)

	require := func(when, person string, counted []string, questionShown bool) {
		t.Helper()
		read := func(path string) *httptest.ResponseRecorder {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, person)
			requireTaken(t, when+": read "+path+" as "+person, response, http.StatusOK)
			for _, held := range []struct {
				text  string
				shown bool
			}{{requester, len(counted) != 0}, {hidden, questionShown}} {
				if shown := strings.Contains(response.Body.String(), held.text); shown != held.shown {
					t.Errorf("%s: %s as %s holds %q %t, want %t: %s", when, path, person, held.text, shown, held.shown, response.Body)
				}
			}
			return response
		}
		for _, path := range []string{"/api/v1/me/asks/by-session", "/api/v2/me/asks/by-session"} {
			var got []string
			for _, session := range decodeBody[sessionAskCountsRead](t, read(path)).Sessions {
				if session.SessionID == requester {
					got = session.IssueKeys
				}
			}
			if !slices.Equal(got, counted) {
				t.Errorf("%s: %s as %s counts the requester's questions on %v, want %v", when, path, person, got, counted)
			}
		}
		if body := read("/api/v1/inbox").Body.String(); !strings.Contains(body, specification) || strings.Contains(body, question) != questionShown {
			t.Errorf("%s: the Inbox of %s misses the readable approval, or its showing the hidden question is not %t: %s", when, person, questionShown, body)
		}
	}
	named := func() bool {
		t.Helper()
		request := withPerson(brokerRequest(t, http.MethodGet, "/api/v1/me/asks/by-session", nil, "", ""), outsider)
		rows, err := rig.served.readInboxCountRows(withAdmittedCaller(t, rig.served, request.WithContext(rig.asCaller(t, model.BrowserActor(outsider)))), inboxCountRowsOfSessions, "", outsider)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(rows, func(row inboxCountRow) bool { return row.Author.ID == requester })
	}
	both := []string{hidden, readable}
	slices.Sort(both)
	require("asked as the owner", outsider, nil, false)
	require("asked as the owner", brokerTestPerson, both, true)
	if named() {
		t.Error("asked as the owner, the counts' statement names the hidden requester")
	}

	// A policy holds the function by its OID and goes on asking as the owner. A statement finds it by its name.
	for _, step := range []string{
		`alter function public.dispatch_privacy_active() rename to dispatch_privacy_active_of_policies`,
		`create function public.dispatch_privacy_active() returns boolean language sql stable security invoker
			as $$ select exists (select from public.projects where visibility is distinct from 'public') $$`,
		`grant execute on function public.dispatch_privacy_active() to dispatch_app`,
	} {
		seedExec(t, rig.database, "ask what is private with the caller's rights", step)
	}
	if !named() {
		t.Error("asked with the caller's rights, the counts' statement names no requester, so nothing here shows what the owner's rights are for")
	}
	require("asked with the caller's rights", outsider, nil, false)
}
