//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func createLegionIssue(t *testing.T, p *dispatchProcess, project, title string) string {
	t.Helper()
	body := map[string]any{
		"project": project, "title": title, "spec": "The spec of " + title + ".\n",
		"force": true, "labels": []string{"legion"},
	}
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, body), http.StatusCreated), &created); err != nil || created.Key == "" {
		t.Fatalf("create %q: %v", title, err)
	}
	return created.Key
}

func TestRoleHoldersAcrossBuilds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "RMV")
	current.createProject(t, project, "A private project that a person is taken off")
	issue := createLegionIssue(t, current, project, "What only its members see")
	const person = "listed@example.com"
	migrateSQL(t, builds.database, `insert into people (email, member_kind) values ($1, 'restricted')`, person)
	migrateSQL(t, builds.database, `update projects set owner = $2, visibility = 'private' where key = $1`, project, dispatchTestLogin)
	reads := func(build *dispatchProcess) int {
		answer, err := build.trySend(http.MethodGet, "/api/v2/issues/"+issue, "", asUser(person))
		if err != nil {
			t.Fatal(err)
		}
		return answer.status
	}
	for round := range 3 {
		for name, remover := range map[string]*dispatchProcess{"the release before": previous, "this build": current} {
			t.Run(fmt.Sprintf("taken off by %s, round %d", name, round), func(t *testing.T) {
				path := "/api/v2/projects/" + project + "/access/persons/" + person
				current.call(t, http.MethodPut, path, "", http.StatusOK)
				if before, now := reads(previous), reads(current); before != http.StatusOK || now != http.StatusOK {
					t.Fatalf("the listed person reads %d at the release before and %d at this build, want 200 from both", before, now)
				}
				remover.call(t, http.MethodDelete, path, "", http.StatusOK)
				if before, now := reads(previous), reads(current); before != http.StatusNotFound || now != http.StatusNotFound {
					t.Errorf("the removed person reads %d at the release before and %d at this build, want 404 from both", before, now)
				}
				var owed int
				if err := builds.database.Pool.QueryRow(t.Context(), `select count(*) from machine_login_revocations`).Scan(&owed); err != nil {
					t.Fatal(err)
				}
				t.Logf("taken off by %s: machine_login_revocations holds %d rows", name, owed)
			})
		}
	}
}
