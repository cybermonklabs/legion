//go:build twobuild

// Compare role-holder publication across two builds that share a database.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

const twoBuildRoleHolderOrigin = "http://127.0.0.1:6901"

// roleHolderBody adds the daemon session to the publication body.
func roleHolderBody(t *testing.T, session string, body map[string]any) string {
	t.Helper()
	named := map[string]any{"actor": map[string]string{"kind": "session", "id": session}}
	for key, value := range body {
		named[key] = value
	}
	return jsonBody(t, named)
}

// Both builds receive proof from the same test broker. The stored proof fields can still differ.
func publishRoleHolders(t *testing.T, p *dispatchProcess, broker *ciphertokentest.StubBroker, project, issue string, holders []map[string]string) {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/role-holders"
	daemon := "legion-daemon:" + project
	caller := ciphertokentest.NewCaller(t)
	token := "two-build-role-holders-" + caller.JKT()
	broker.Says(token, ciphertoken.Introspection{
		Active: true, ClientID: ciphertoken.ExchangeClientID, ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Person: dispatchTestLogin, Session: daemon, Scope: "legion-status",
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project}, Thumbprint: caller.JKT(),
	})
	answer := p.send(t, http.MethodPut, path, roleHolderBody(t, daemon, map[string]any{"holders": holders}),
		caller.Signed(t, http.MethodPut, twoBuildRoleHolderOrigin+path, token).Header)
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
	broker := ciphertokentest.NewStubBroker(t)
	env := map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "role-holder-account", "fixture-account"),
		"DISPATCH_SERVER_URL":                       twoBuildRoleHolderOrigin,
	}
	previous := builds.startPrevious(t, env)
	current := builds.startCurrent(t, env)
	project := uniqueProjectKey(t, "RHM")
	current.createProject(t, project, "A project the previous build publishes to")
	root := createLegionIssue(t, current, project, "R")
	publishRoleHolders(t, previous, broker, project, root, []map[string]string{{"role": "architect", "session": "ses-old"}})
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
	publishRoleHolders(t, current, broker, project, root, []map[string]string{{"role": "architect", "session": "ses-new"}})
	requireArchitect(previous, builds.previousName(), "ses-new")
}
