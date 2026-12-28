//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestTheEarlierBuildAnswersOnThisReleasesSchema: from the first build that serves requests as dispatch_app, the earlier
// build goes on during a release only because the database has its step work as the tables' owner.
func TestTheEarlierBuildAnswersOnThisReleasesSchema(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	if _, commit := twoBuildCurrentSource(t); builds.build.commit == commit {
		t.Skipf("%s holds this source's own build, which sends this release's own step", previousBuildVariable)
	}
	dispatchSlots.reserve(t, 1)
	previous := builds.startPrevious(t, nil)
	const words = "Said while the release rolls out."
	project := uniqueProjectKey(t, "STEP")
	previous.createProject(t, project, "Two builds and one role")
	issue, document := previous.createIssueIn(t, project, "An issue of the earlier build", "The spec.")
	nameRole := func(answer string) {
		t.Helper()
		if _, err := builds.database.Pool.Exec(t.Context(), `
			create or replace function public.dispatch_role_for_build(build_step integer) returns text
			language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
			as $$ begin `+answer+`; end $$`); err != nil {
			t.Fatal(err)
		}
	}
	write := func(key, method, path, body string) httpAnswer {
		t.Helper()
		return previous.send(t, method, path, body, asKeyed(dispatchTestLogin, project+"-"+key))
	}
	comments := "/api/v1/issues/" + issue + "/comments"
	const said = `{"body":"` + words + `"}`

	first := write("comment", http.MethodPost, comments, said)
	if first.status != http.StatusCreated {
		t.Fatalf("the %s answers a keyed comment %s, want 201", builds.previousName(), first)
	}
	if again := write("comment", http.MethodPost, comments, said); again.status != first.status || string(again.body) != string(first.body) ||
		again.header.Get("Idempotency-Replayed") != "?1" {
		t.Errorf("the %s answers the repeated comment %s, replayed %q, want its first answer again", builds.previousName(), again, again.header.Get("Idempotency-Replayed"))
	}
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(first.body, &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the comment's id: %v: %s", err, first.body)
	}
	if edited := write("edit", http.MethodPatch, "/api/v1/comments/"+comment.ID, `{"body":"`+words+` Corrected."}`); edited.status != http.StatusOK {
		t.Errorf("the %s answers a keyed correction %s, want 200", builds.previousName(), edited)
	}
	if asked := write("ask", http.MethodPost, "/api/v1/issues/"+issue+"/asks", `{"question":"Does it still answer?"}`); asked.status != http.StatusCreated {
		t.Errorf("the %s answers a keyed question %s, want 201", builds.previousName(), asked)
	}
	if text := previous.documentText(t, document); !strings.Contains(text, "The spec.") {
		t.Errorf("the %s reads the document as %q", builds.previousName(), text)
	}
	for path, want := range map[string]string{
		"/api/v1/issues/" + issue:             "An issue of the earlier build",
		comments:                              words + " Corrected.",
		"/api/v1/issues/" + issue + "/asks":   "Does it still answer?",
		"/api/v1/issues/" + issue + "/events": "comment.created",
	} {
		if answer := previous.call(t, http.MethodGet, path, "", http.StatusOK); !strings.Contains(string(answer), want) {
			t.Errorf("the %s answers GET %s without %q: %s", builds.previousName(), path, want, answer)
		}
	}

	nameRole(`raise exception 'nobody names the role'`)
	if answer := previous.send(t, http.MethodGet, comments, "", asUser(dispatchTestLogin)); answer.status == http.StatusOK {
		t.Skipf("the %s works as the tables' owner and never asks the database for its role, so it cannot show what a fixed role would do", builds.previousName())
	}
	nameRole(`return 'dispatch_app'`)
	if refused := write("under-the-fixed-name", http.MethodPost, comments, said); refused.status != http.StatusInternalServerError {
		t.Errorf("the %s answers a keyed comment %s where its step names dispatch_app, want 500: this test no longer meets a table that the release closes", builds.previousName(), refused)
	}
}
