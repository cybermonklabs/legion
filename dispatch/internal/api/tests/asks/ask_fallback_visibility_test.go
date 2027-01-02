//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/documents"

	askroutes "github.com/cybermonklabs/legion/dispatch/internal/asks/routes"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func TestLimitedAskHistoryOmitsAnUnnamedFormerDefault(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: apitest.NewAsOfListener(t)})
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	const previous = "former-default@example.com"
	for _, login := range []string{apitest.AccessOwner, previous} {
		testserver.SeedMember(t, database, deps, login, "full", "")
	}
	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "")
	f.Project(t, "FALLBACK")
	apitest.NamedPersonStatus(t, "add limited reader", f.Send(t, http.MethodPut,
		"/api/v2/projects/FALLBACK/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK)
	f.MakePrivate(t, "FALLBACK")
	setDefault := func(login string) {
		t.Helper()
		apitest.NamedPersonStatus(t, "set project default", f.Send(t, http.MethodPatch, "/api/v2/projects/FALLBACK",
			map[string]string{"default_assignee": login}, apitest.AccessOwner), http.StatusOK)
	}
	listed := "/api/v2/projects/FALLBACK/access/persons/" + previous
	apitest.NamedPersonStatus(t, "list the former default", f.Send(t, http.MethodPut, listed, nil, apitest.AccessOwner), http.StatusOK)
	setDefault(previous)
	issue := apitest.CreatedIssue(t, "create unassigned issue", f.Send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "FALLBACK", "title": "Unassigned work", "spec": "# Unassigned work", "unassigned": true}, apitest.AccessOwner))
	opened := f.Send(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]string{"question": "Who can review?"}, apitest.AccessRestricted)
	apitest.NamedPersonStatus(t, "create ask with the fallback", opened, http.StatusCreated)
	ask := apitest.DecodeBody[model.Ask](t, opened)
	path := "/api/v1/asks/" + ask.ID
	document := f.Send(t, http.MethodPost, "/api/v1/projects/FALLBACK/artifacts",
		map[string]string{"name": "notes.md", "content": "# Review notes"}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "create a standalone document", document, http.StatusCreated)
	documentAsks := "/api/v1/artifacts/" + apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, document).Artifact.ID + "/asks"
	documentAskResponse := f.Send(t, http.MethodPost, documentAsks, map[string]string{"question": "Who can review this document?"}, apitest.AccessRestricted)
	apitest.NamedPersonStatus(t, "create a document ask with the fallback", documentAskResponse, http.StatusCreated)
	documentAsk := apitest.DecodeBody[model.Ask](t, documentAskResponse)
	const key = "former-default-ask-edit"
	edit := map[string]string{"question": "Who can review these notes?"}
	write := func() (model.Ask, bool) {
		t.Helper()
		response := apitest.KeyedRequest(t, handler, http.MethodPatch, "/api/v2/asks/"+ask.ID, edit, apitest.AccessRestricted, key)
		apitest.NamedPersonStatus(t, "edit or replay the ask", response, http.StatusOK)
		return apitest.DecodeBody[model.Ask](t, response), response.Header().Get("Idempotency-Replayed") == "?1"
	}
	if got, replay := write(); got.WaitingOnPerson != previous || replay {
		t.Fatalf("the original write answered waiting_on_person=%q replay=%t; want the current default and a fresh write", got.WaitingOnPerson, replay)
	}
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitTextVersionsPast(t, database, cut)
	setDefault(apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "take the former default off the list", f.Send(t, http.MethodDelete, listed, nil, apitest.AccessOwner), http.StatusOK)
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	read := func(login string, want string) {
		t.Helper()
		v1 := f.Send(t, http.MethodGet, testserver.WithAsOf(t, path, cut), nil, login)
		apitest.NamedPersonStatus(t, "read the ask at the cut in v1", v1, http.StatusOK)
		if got := apitest.DecodeBody[askroutes.AskRead](t, v1).Ask.WaitingOnPerson; got != want {
			t.Errorf("v1 historical waiting_on_person as %s = %q; want %q", login, got, want)
		}
		list := f.Send(t, http.MethodGet, testserver.WithAsOf(t, "/api/v1/issues/"+issue.Key+"/asks", cut), nil, login)
		apitest.NamedPersonStatus(t, "read the issue's ask list at the cut", list, http.StatusOK)
		detail := f.Send(t, http.MethodGet, testserver.WithAsOf(t, "/api/v1/issues/"+issue.Key, cut), nil, login)
		apitest.NamedPersonStatus(t, "read the issue's embedded asks at the cut", detail, http.StatusOK)
		artifactList := f.Send(t, http.MethodGet, testserver.WithAsOf(t, documentAsks, cut), nil, login)
		apitest.NamedPersonStatus(t, "read the standalone document's asks at the cut", artifactList, http.StatusOK)
		for _, source := range []struct {
			name string
			id   string
			asks []model.Ask
		}{
			{"issue ask list", ask.ID, apitest.DecodeBody[[]model.Ask](t, list)},
			{"issue detail", ask.ID, apitest.DecodeBody[struct {
				OpenAsks []model.Ask `json:"open_asks"`
			}](t, detail).OpenAsks},
			{"document ask list", documentAsk.ID, apitest.DecodeBody[[]model.Ask](t, artifactList)},
		} {
			at := slices.IndexFunc(source.asks, func(candidate model.Ask) bool { return candidate.ID == source.id })
			if at < 0 {
				t.Errorf("%s as %s did not contain ask %s", source.name, login, source.id)
			} else if got := source.asks[at].WaitingOnPerson; got != want {
				t.Errorf("%s as %s: historical waiting_on_person=%q, want %q", source.name, login, got, want)
			}
		}
	}
	replay := func(want string) {
		t.Helper()
		got, replayed := write()
		if !replayed || got.WaitingOnPerson != want {
			t.Errorf("waiting_on_person=%q replay=%t; want %q in a replay", got.WaitingOnPerson, replayed, want)
		}
	}
	read(apitest.AccessOwner, previous)
	read(apitest.AccessRestricted, "")
	replay(previous)
	apitest.NamedPersonStatus(t, "name the former default on a readable item", f.Send(t, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": "For [@Reader](dispatch://person/" + previous + ")."}, apitest.AccessOwner), http.StatusCreated)
	read(apitest.AccessRestricted, previous)
	replay(previous)
}
