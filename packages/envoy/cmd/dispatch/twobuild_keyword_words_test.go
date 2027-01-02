//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestBothBuildsFindAtAPastTimeTheWordsThatEitherFilled: the previous release fills search_text_versions from a comment
// and its edit before this build's migrations, goes on through them, and fills it from another one on the new schema.
// Then this build fills it alone. Each build finds each comment by the words it had at each time.
func TestBothBuildsFindAtAPastTimeTheWordsThatEitherFilled(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	type filled struct {
		by, comment, first, second string
		unedited, edited           asof.Cut
	}
	project, issue := uniqueProjectKey(t, "KW"), ""
	fill := func(server *dispatchProcess, by, first, second string) filled {
		t.Helper()
		if issue == "" {
			server.createProject(t, project, "Words filled")
			issue, _ = createDocument(t, server, project, "Edited words", "# Edited\n\nNothing more.\n")
		}
		var made struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(server.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": "The " + first + " stands."}), http.StatusCreated), &made); err != nil || made.ID == "" {
			t.Fatalf("decode the comment made through the %s: %v", by, err)
		}
		unedited := databaseCutNow(t, builds.database)
		server.call(t, http.MethodPatch, "/api/v1/comments/"+made.ID, jsonBody(t, map[string]string{"body": "The " + second + " stands."}), http.StatusOK)
		edited := databaseCutNow(t, builds.database)
		awaitKeywordFillPast(t, builds.database, edited)
		return filled{by: by, comment: made.ID, first: first, second: second, unedited: unedited, edited: edited}
	}
	requireFound := func(server *dispatchProcess, by string, written filled) {
		t.Helper()
		for _, search := range []struct {
			word  string
			cut   asof.Cut
			found bool
		}{{written.first, written.unedited, true}, {written.second, written.unedited, false}, {written.first, written.edited, false}, {written.second, written.edited, true}} {
			target := atTheCut(t, "/api/v1/search?"+url.Values{"q": {search.word}, "keywords_only": {"true"}}.Encode(), search.cut)
			var answer displaymodel.SearchResponse
			if err := json.Unmarshal(server.call(t, http.MethodGet, target, "", http.StatusOK), &answer); err != nil {
				t.Fatalf("decode GET %s: %v", target, err)
			}
			if found := slices.ContainsFunc(answer.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == written.comment }); found != search.found {
				t.Errorf("the %s, GET %s: the comment that the %s filled is found %t, want %t", by, target, written.by, found, search.found)
			}
		}
	}

	previous := builds.startPrevious(t, nil)
	before := fill(previous, builds.previousName(), "ibex", "capybara")
	requireFound(previous, builds.previousName(), before)
	builds.migrateLane(t, builds.executable)
	byPrevious := fill(previous, builds.previousName(), "heron", "marmot")
	requireFound(previous, builds.previousName(), before)
	requireFound(previous, builds.previousName(), byPrevious)
	previous.Terminate(t)
	previous.WaitExit(t, "SIGTERM")
	current := builds.startCurrent(t, nil)
	byCurrent := fill(current, builds.currentName(), "wombat", "narwhal")
	requireFound(current, builds.currentName(), before)
	requireFound(current, builds.currentName(), byPrevious)
	requireFound(current, builds.currentName(), byCurrent)
	current.Terminate(t)
	current.WaitExit(t, "SIGTERM")
	previous = builds.startPrevious(t, nil)
	requireFound(previous, builds.previousName(), byPrevious)
	requireFound(previous, builds.previousName(), byCurrent)
}
