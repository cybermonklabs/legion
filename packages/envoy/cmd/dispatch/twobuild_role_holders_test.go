//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

// twoBuildDaemonOrigin is the Dispatch origin (DISPATCH_SERVER_URL) a daemon's proofs name: the
// verifier takes a proof only for that origin, so a fixed one serves whatever port each build holds.
const twoBuildDaemonOrigin = "http://127.0.0.1:6901"

// twoBuildDaemonBroker starts a broker of daemons' tokens and gives the settings that point a build at it.
func twoBuildDaemonBroker(t *testing.T) (*ciphertokentest.StubBroker, map[string]string) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	return broker, map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "daemon-account", "fixture-account"),
		"DISPATCH_SERVER_URL":                       twoBuildDaemonOrigin,
	}
}

// sendAsDaemon sends one write as project's daemon, which proves its session with a broker token
// bound to a new key, so no proof is spent twice.
func sendAsDaemon(t *testing.T, p *dispatchProcess, broker *ciphertokentest.StubBroker, project, method, path, body string) httpAnswer {
	t.Helper()
	caller := ciphertokentest.NewCaller(t)
	token := "two-build-daemon-" + caller.JKT()
	broker.Says(token, ciphertoken.Introspection{
		Active: true, ClientID: ciphertoken.ExchangeClientID, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
		Person: dispatchTestLogin, Session: ciphertoken.LegionDaemonSessionPrefix + project, Scope: ciphertoken.ScopeLegionStatus,
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project}, Thumbprint: caller.JKT(),
	})
	return p.send(t, method, path, body, caller.Signed(t, method, twoBuildDaemonOrigin+path, token).Header)
}

func roleHolderBody(t *testing.T, session string, body map[string]any) string {
	t.Helper()
	named := map[string]any{"actor": map[string]string{"kind": "session", "id": session}}
	for key, value := range body {
		named[key] = value
	}
	return jsonBody(t, named)
}

func publishRoleHolders(t *testing.T, p *dispatchProcess, broker *ciphertokentest.StubBroker, project, issue string, holders []map[string]string) {
	t.Helper()
	path := "/api/v2/issues/" + issue + "/role-holder-set"
	daemon := ciphertoken.LegionDaemonSessionPrefix + project
	answer := sendAsDaemon(t, p, broker, project, http.MethodPut, path, roleHolderBody(t, daemon, map[string]any{"holders": holders}))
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

func TestRoleHoldersAcrossBuilds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	broker, env := twoBuildDaemonBroker(t)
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
