package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestLimitedAskHistoryOmitsAnUnnamedFormerDefault(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t)})
	f := accessFixture{handler: handler, database: database, deps: deps}
	const previous = "former-default@example.com"
	for _, login := range []string{accessOwner, previous} {
		seedMember(t, database, deps, login, "full", "")
	}
	seedMember(t, database, deps, accessRestricted, "restricted", "")
	f.project(t, "FALLBACK")
	namedPersonStatus(t, "add limited reader", f.send(t, http.MethodPut,
		"/api/v2/projects/FALLBACK/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	f.makePrivate(t, "FALLBACK")
	setDefault := func(login string) {
		t.Helper()
		namedPersonStatus(t, "set project default", f.send(t, http.MethodPut, "/api/v1/projects/FALLBACK/default-assignee",
			map[string]string{"assignee": login}, accessOwner), http.StatusOK)
	}
	setDefault(previous)
	issue := createdIssue(t, "create unassigned issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "FALLBACK", "title": "Unassigned work", "spec": "# Unassigned work", "unassigned": true}, accessOwner))
	opened := f.send(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]string{"question": "Who can review?"}, accessRestricted)
	namedPersonStatus(t, "create ask with the fallback", opened, http.StatusCreated)
	ask := decodeBody[model.Ask](t, opened)
	path := "/api/v1/asks/" + ask.ID
	const key = "former-default-ask-edit"
	edit := map[string]string{"question": "Who can review these notes?"}
	write := func() (model.Ask, bool) {
		t.Helper()
		response := keyedRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, edit, accessRestricted, key)
		namedPersonStatus(t, "edit or replay the ask", response, http.StatusOK)
		return decodeBody[model.Ask](t, response), response.Header().Get("Idempotency-Replayed") == "?1"
	}
	if got, replay := write(); got.WaitingOnPerson != previous || replay {
		t.Fatalf("the original write answered waiting_on_person=%q replay=%t; want the current default and a fresh write", got.WaitingOnPerson, replay)
	}
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	awaitTextVersionsPast(t, database, cut)
	setDefault(accessOwner)
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	read := func(login string, want string) {
		t.Helper()
		v1 := f.send(t, http.MethodGet, withAsOf(t, path, cut), nil, login)
		namedPersonStatus(t, "read the ask at the cut in v1", v1, http.StatusOK)
		if got := decodeBody[askRead](t, v1).Ask.WaitingOnPerson; got != want {
			t.Errorf("v1 historical waiting_on_person as %s = %q; want %q", login, got, want)
		}
		v2 := f.send(t, http.MethodGet, withAsOf(t, "/api/v2/asks/"+ask.ID, cut), nil, login)
		namedPersonStatus(t, "read the ask at the cut in v2", v2, http.StatusOK)
		if got := decodeBody[model.Ask](t, v2).WaitingOnPerson; got != want {
			t.Errorf("v2 historical waiting_on_person as %s = %q; want %q", login, got, want)
		}
	}
	replay := func(want string) {
		t.Helper()
		got, replayed := write()
		if !replayed || got.WaitingOnPerson != want {
			t.Errorf("waiting_on_person=%q replay=%t; want %q in a replay", got.WaitingOnPerson, replayed, want)
		}
	}
	read(accessOwner, previous)
	read(accessRestricted, "")
	replay(previous)
	namedPersonStatus(t, "name the former default on a readable item", f.send(t, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": "For [@Reader](dispatch://person/"+previous+")."}, accessOwner), http.StatusCreated)
	read(accessRestricted, previous)
	replay(previous)
}
