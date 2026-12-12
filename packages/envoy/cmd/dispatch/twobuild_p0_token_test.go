//go:build twobuild

// The p0 half of the two-build suite: a personal token this tree makes holding the resource
// scopes, approve, p0 and issue-create, and a token the previous build mints with its own
// supported words, each presented to both builds on the database both builds share
// (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
)

// twobuildToken is a personal token one build minted: what a row calls it, its id and its
// plaintext.
type twobuildToken struct {
	name, id, token string
}

// twobuildListedToken is the one member of a token list's row the p0 row reads.
type twobuildListedToken struct {
	ID string `json:"id"`
}

// A personal token keeps its routes on both builds while a release rolls, whichever build wrote
// it. This tree makes a token of alice's as Settings does: a mint naming no scopes, then a PATCH
// whose whole set is the ten resource scopes, approve and p0. The PATCH keeps the issue-create
// the default gave, so the row holds the writing expansion set and the expansion trigger adds
// person, which the previous build reads. The PATCH answer and this tree's whoami name the ten
// resource scopes, approve, p0 and issue-create, and the stored row holds person too. The
// previous process's Inbox declaration selects its supported legacy or granular mint shape.
// The row makes a project and four issues, one for each process and token, each with its spec. On
// each process, with each token: GET /api/v1/inbox answers 200; a review of the spec of the issue
// of that process and token (POST /api/v1/artifacts/{id}/reviews) answers 201; GET /api/v1/whoami
// answers 200; and GET /api/v1/me/agent-tokens answers 200 and lists the token. Nothing in it
// depends on which build is the earlier one, so it passes in the same-build job too.
func TestAPersonalTokenHoldingP0KeepsItsRoutesOnBothBuilds(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	// The migration versions the database both builds share holds, logged before the first
	// request, as TestAReadOnlyPersonalTokenWritesThroughNeitherBuild logs them: a failure of the
	// row is read first against a migration one build carries and the other lacks.
	var versions []string
	if err := builds.database.Pool.QueryRow(context.Background(),
		"select coalesce(array_agg(version::text order by version), '{}') from schema_migrations").Scan(&versions); err != nil {
		t.Fatalf("read the migration versions the shared database holds: %v", err)
	}
	t.Logf("the database both builds share holds %d migration versions (schema_migrations): %v", len(versions), versions)
	project := uniqueProjectKey(t, "P0")
	current.createProject(t, project, "Tokens holding p0")

	processes := []struct {
		name    string
		process *dispatchProcess
	}{
		{builds.currentName(), current},
		{builds.previousName(), previous},
	}
	// This build cannot name issue-create, and an explicit set without it gets no person, which
	// the previous build reads. So the default mint gives the token issue-create, and the whole-set
	// PATCH keeps it on the row that held it (updateAgentTokenScopesFrom).
	currentName := "a token the " + builds.currentName() + " mints by default and edits to the resources, approve and p0"
	var minted struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	answer := current.call(t, http.MethodPost, "/api/v1/me/agent-tokens",
		jsonBody(t, map[string]any{"name": currentName}), http.StatusCreated)
	if err := json.Unmarshal(answer, &minted); err != nil || minted.ID == "" || minted.Token == "" {
		t.Fatalf("decode %s: %v: %s", currentName, err, answer)
	}
	currentToken := twobuildToken{name: currentName, id: minted.ID, token: minted.Token}
	var edited struct {
		ID     string   `json:"id"`
		Scopes []string `json:"scopes"`
	}
	answer = current.call(t, http.MethodPatch, "/api/v1/me/agent-tokens/"+minted.ID, jsonBody(t, map[string]any{"scopes": []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "approve", "p0",
	}}), http.StatusOK)
	if err := json.Unmarshal(answer, &edited); err != nil || edited.ID != minted.ID {
		t.Fatalf("decode the edit of %s: %v: %s", currentName, err, answer)
	}
	currentScopes := []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "approve", "p0", "issue-create",
	}
	if !slices.Equal(edited.Scopes, currentScopes) {
		t.Fatalf("the edit of %s answers %q, want %q", currentName, edited.Scopes, currentScopes)
	}
	requireStoredScopeWords(t, builds.database, currentToken, false, []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "approve", "p0", "issue-create", "person",
	})
	requireScopeWords(t, "this build's whoami", scopeWhoami(t, builds, current, currentToken), currentScopes)

	previousName := "a token the " + builds.previousName() + " mints with its supported resource and approve words"
	previousScopes, previousAnswer := previousMintScopes(t, previous)
	var previousMinted struct {
		ID     string   `json:"id"`
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	answer = previous.call(t, http.MethodPost, "/api/v1/me/agent-tokens",
		jsonBody(t, map[string]any{"name": previousName, "scopes": previousScopes}), http.StatusCreated)
	if err := json.Unmarshal(answer, &previousMinted); err != nil || previousMinted.ID == "" || previousMinted.Token == "" {
		t.Fatalf("decode %s: %v: %s", previousName, err, answer)
	}
	if !slices.Equal(previousMinted.Scopes, previousAnswer) {
		t.Fatalf("%s holds %q, want %q", previousName, previousMinted.Scopes, previousAnswer)
	}
	tokens := []twobuildToken{currentToken, {name: previousName, id: previousMinted.ID, token: previousMinted.Token}}
	// The spec each process and token reviews, one of its own, so no review is another's repeat.
	documents := map[string]string{}
	for _, process := range processes {
		for _, token := range tokens {
			_, documents[process.name+"\x00"+token.id] = current.createIssueIn(t, project,
				fmt.Sprintf("Reviewed with %s on the %s", token.name, process.name), "A spec of its own to review.")
		}
	}

	for _, process := range processes {
		for _, token := range tokens {
			t.Run(fmt.Sprintf("%s, on the %s", token.name, process.name), func(t *testing.T) {
				bearer := http.Header{"Authorization": {"Bearer " + token.token}}
				for _, request := range []struct {
					method, path, body string
					status             int
				}{
					{http.MethodGet, "/api/v1/inbox", "", http.StatusOK},
					{http.MethodPost, "/api/v1/artifacts/" + documents[process.name+"\x00"+token.id] + "/reviews", `{"state":"approved"}`, http.StatusCreated},
					{http.MethodGet, "/api/v1/whoami", "", http.StatusOK},
				} {
					if answer := process.process.send(t, request.method, request.path, request.body, bearer); answer.status != request.status {
						t.Errorf("%s %s: %s, want %d", request.method, request.path, answer, request.status)
					}
				}
				listed := process.process.send(t, http.MethodGet, "/api/v1/me/agent-tokens", "", bearer)
				if listed.status != http.StatusOK {
					t.Fatalf("GET /api/v1/me/agent-tokens: %s, want 200", listed)
				}
				var rows []twobuildListedToken
				if err := json.Unmarshal(listed.body, &rows); err != nil {
					t.Fatalf("decode the token list: %v: %s", err, listed.body)
				}
				if !slices.Contains(rows, twobuildListedToken{ID: token.id}) {
					t.Errorf("GET /api/v1/me/agent-tokens answered %s, which does not list the token %s", listed.body, token.id)
				}
			})
		}
	}
}
