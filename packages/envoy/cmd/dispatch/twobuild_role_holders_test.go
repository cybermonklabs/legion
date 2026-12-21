//go:build twobuild

// Compare role-holder publication across two builds that share a database.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

// roleHolderAgent is the header of a session's request on the shared agent token.
func roleHolderAgent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

// roleHolderBody is body with actor naming session, as an agent on the shared token names it.
func roleHolderBody(t *testing.T, session string, body map[string]any) string {
	t.Helper()
	named := map[string]any{"actor": map[string]string{"kind": "session", "id": session}}
	for key, value := range body {
		named[key] = value
	}
	return jsonBody(t, named)
}

// publishRoleHolders publishes issue's role holders through p as the daemon of project, on the
// shared token (PUT /api/v1/issues/{key}/role-holders), and requires 200.
func publishRoleHolders(t *testing.T, p *dispatchProcess, project, issue string, holders []map[string]string) {
	t.Helper()
	answer := p.send(t, http.MethodPut, "/api/v1/issues/"+issue+"/role-holders",
		roleHolderBody(t, "legion-daemon:"+project, map[string]any{"holders": holders}), roleHolderAgent())
	if answer.status != http.StatusOK {
		t.Fatalf("the daemon of %s publishes %v on %s: %s", project, holders, issue, answer)
	}
}

// createLegionIssue creates a Legion-labelled issue as the test's person and returns its key.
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

// Each build reads the other's role-holder publication from the shared database.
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
}
