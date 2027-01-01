//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func roleHolderAgent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func roleHolderBody(t *testing.T, session string, body map[string]any) string {
	t.Helper()
	named := map[string]any{"actor": map[string]string{"kind": "session", "id": session}}
	for key, value := range body {
		named[key] = value
	}
	return jsonBody(t, named)
}

func publishRoleHolders(t *testing.T, p *dispatchProcess, project, issue string, holders []map[string]string) {
	t.Helper()
	answer := p.send(t, http.MethodPut, "/api/v1/issues/"+issue+"/role-holders",
		roleHolderBody(t, "legion-daemon:"+project, map[string]any{"holders": holders}), roleHolderAgent())
	if answer.status != http.StatusOK {
		t.Fatalf("the daemon of %s publishes %v on %s: %s", project, holders, issue, answer)
	}
}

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

type servedRoleHolder struct {
	Role       string `json:"role"`
	Session    string `json:"session"`
	RecordedAt string `json:"recorded_at"`
}

func sessionsByRole(holders []servedRoleHolder) map[string]string {
	sessions := map[string]string{}
	for _, holder := range holders {
		sessions[holder.Role] = holder.Session
	}
	return sessions
}

type storedRoleHolderState struct {
	rows, event      string
	revision, events int64
}

func readRoleHolderState(t *testing.T, database *store.Store, issue string) storedRoleHolderState {
	t.Helper()
	var state storedRoleHolderState
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select jsonb_agg(to_jsonb(h) order by h.role, h.session)::text from issue_role_session_holders h where h.issue_key = $1), '[]'),
		       coalesce((select e.payload::text from events e where e.issue_key = $1 and e.type = 'issue.role_holders_changed' order by e.id desc limit 1), '{}'),
		       coalesce((select r.revision from issue_role_holder_revisions r where r.issue_key = $1), 0),
		       (select count(*) from events e where e.issue_key = $1 and e.type = 'issue.role_holders_changed')
	`, issue).Scan(&state.rows, &state.event, &state.revision, &state.events); err != nil {
		t.Fatalf("read the stored role holders of %s: %v", issue, err)
	}
	return state
}

func holdOutOfDateOlderRoleHolders(t *testing.T, database *store.Store, issue string, holders map[string]string) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the older rows of %s: %v", issue, err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `select pg_catalog.set_config('legion.role_holders_by_session', 'on', true), pg_catalog.set_config('legion.role_holder_revision', 'on', true)`); err != nil {
		t.Fatalf("keep the older rows of %s from the triggers: %v", issue, err)
	}
	if _, err := tx.Exec(t.Context(), `delete from issue_role_holders where issue_key = $1`, issue); err != nil {
		t.Fatalf("clear the older rows of %s: %v", issue, err)
	}
	for role, session := range holders {
		if _, err := tx.Exec(t.Context(), `insert into issue_role_holders (issue_key, role, session) values ($1, $2, $3)`, issue, role, session); err != nil {
			t.Fatalf("store the older row of %s %s on %s: %v", role, session, issue, err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the older rows of %s: %v", issue, err)
	}
}

// Each build replaces an issue's role holders after the other build did, on each route that publishes
// them. The publications run once with rows in the older table issue_role_holders that match no
// published set, and once with the rows the two builds leave there: the set the previous build
// published last, which it then publishes again after the current build replaced it. A changed set
// raises the revision by one, appends one event that names the set before it, and both builds read it;
// a repeated set changes no row, no revision and no event.
func TestRoleHoldersAcrossBuilds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "RHM")
	current.createProject(t, project, "A project the previous build publishes to")
	root := createLegionIssue(t, current, project, "R")
	publishRoleHolders(t, previous, project, root, []map[string]string{{"role": "architect", "session": "ses-old"}})
	requireArchitect := func(build *dispatchProcess, name, session string) {
		t.Helper()
		var read struct {
			Holders []struct {
				Role    string `json:"role"`
				Session string `json:"session"`
			} `json:"holders"`
		}
		if err := json.Unmarshal(build.call(t, http.MethodGet, "/api/v1/issues/"+root+"/role-holders", "", http.StatusOK), &read); err != nil ||
			len(read.Holders) != 1 || read.Holders[0].Role != "architect" || read.Holders[0].Session != session {
			t.Fatalf("%s reads %s's role holders as %+v (%v), want architect %s", name, root, read.Holders, err, session)
		}
	}
	requireArchitect(current, builds.currentName(), "ses-old")
	publishRoleHolders(t, current, project, root, []map[string]string{{"role": "architect", "session": "ses-new"}})
	requireArchitect(previous, builds.previousName(), "ses-new")

	outOfDate := map[string]string{"architect": "ses-2", "tester": "ses-1", "reviewer": "ses-out-of-date"}
	first := map[string]string{"architect": "ses-1", "tester": "ses-2"}
	second := map[string]string{"architect": "ses-1", "tester": "ses-3"}
	swapped := map[string]string{"architect": "ses-3", "tester": "ses-1"}
	none := map[string]string{}
	for _, route := range []string{"/api/v1/issues/%s/role-holders", "/api/v2/issues/%s/role-holder-set", "/api/v2/issues/%s/role-holder-session-set"} {
		for _, planted := range []bool{true, false} {
			name := route + " with the older rows the builds leave"
			if planted {
				name = route + " with older rows of no published set"
			}
			t.Run(name, func(t *testing.T) {
				issue := createLegionIssue(t, current, project, "R of "+name)
				path := fmt.Sprintf(route, issue)
				stored, before := none, readRoleHolderState(t, builds.database, issue)
				for step, publication := range []struct {
					build *dispatchProcess
					set   map[string]string
				}{
					{previous, first},
					{current, second},
					{previous, second},
					{previous, swapped},
					{current, swapped},
					{current, second},
					{previous, swapped},
					{previous, none},
					{current, none},
					{current, first},
					{previous, first},
				} {
					what := fmt.Sprintf("publication %d, of %v by the %s", step+1, publication.set, builds.buildName(publication.build))
					if planted {
						holdOutOfDateOlderRoleHolders(t, builds.database, issue, outOfDate)
					}
					holders := []map[string]string{}
					for role, session := range publication.set {
						holders = append(holders, map[string]string{"role": role, "session": session})
					}
					answer := publication.build.send(t, http.MethodPut, path,
						roleHolderBody(t, "legion-daemon:"+project, map[string]any{"holders": holders}), roleHolderAgent())
					if answer.status != http.StatusOK {
						t.Fatalf("%s: %s", what, answer)
					}
					for reader, body := range map[string][]byte{
						"its answer": answer.body,
						"a read from the " + builds.previousName(): previous.call(t, http.MethodGet, path, "", http.StatusOK),
						"a read from the " + builds.currentName():  current.call(t, http.MethodGet, path, "", http.StatusOK),
					} {
						var read struct {
							Holders []servedRoleHolder `json:"holders"`
						}
						if err := json.Unmarshal(body, &read); err != nil || !maps.Equal(sessionsByRole(read.Holders), publication.set) {
							t.Errorf("%s: %s names %s (%v), want %v", what, reader, body, err, publication.set)
						}
					}
					after := readRoleHolderState(t, builds.database, issue)
					if maps.Equal(publication.set, stored) {
						if after != before {
							t.Errorf("%s, the stored set, changed %+v to %+v", what, before, after)
						}
					} else {
						if after.revision != before.revision+1 || after.events != before.events+1 {
							t.Errorf("%s moved the revision from %d to %d and the events from %d to %d, want one more of each",
								what, before.revision, after.revision, before.events, after.events)
						}
						var event struct {
							Holders         []servedRoleHolder `json:"holders"`
							PreviousHolders []servedRoleHolder `json:"previous_holders"`
						}
						if err := json.Unmarshal([]byte(after.event), &event); err != nil ||
							!maps.Equal(sessionsByRole(event.Holders), publication.set) || !maps.Equal(sessionsByRole(event.PreviousHolders), stored) {
							t.Errorf("%s appended %s (%v), want %v after %v", what, after.event, err, publication.set, stored)
						}
					}
					stored, before = publication.set, after
				}
			})
		}
	}
}
