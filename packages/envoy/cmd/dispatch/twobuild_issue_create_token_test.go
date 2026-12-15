//go:build twobuild

// The issue-create half of the personal-token rows of the two-build suite: which scopes each
// build's token APIs grant, and what each build reads of a token that already holds issue-create,
// on the database both builds share (twobuild_harness_test.go holds the harness both builds start
// with).

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// No build grants a personal token issue-create, so no token comes to hold a scope that an older
// Settings page cannot draw: that page sends a token's whole set on every change and leaves out
// each word it does not know, so a token holding issue-create would lose it at the next change
// made there. On each build, through /api/v1 and /api/v2, a mint naming issue-create, alone or
// beside person, and a change of a token's scopes to such a set, answer 400 TOKEN_SCOPES_INPUT
// and write no token and no scope. Two controls run beside them: a mint of person and p0 answers
// 201 on each build, so the refusal is of issue-create and not of the route; and a token that holds
// issue-create in the shared table, as a build that granted it wrote it, is answered by each
// build's whoami with issue-create among its scopes, so a reader still keeps a held grant.
//
// This tree's side runs beside every previous build. The previous build's refusals are judged only
// where its token APIs refuse issue-create, which its binary says: the scopes tag of its personal
// token change input names person, approve, p0 and read alone. A release that grants issue-create
// names it there, and its whoami is judged only where it knows the scope at all.
func TestNeitherBuildGrantsAPersonalTokenIssueCreate(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	refuses := builds.judgesPrevious(t, builds.build.holds(t, "envoy-dispatch", `enum:"person,approve,p0,read"`),
		"the token APIs' refusal of issue-create: its envoy-dispatch holds no personal-token scopes tag of person, approve, p0 and read alone")
	knows := builds.judgesPrevious(t, builds.build.holds(t, "envoy-dispatch", model.ScopeIssueCreate),
		"the scope issue-create: its envoy-dispatch holds no such word")
	type tokenProcess struct {
		name    string
		process *dispatchProcess
	}
	processes := []tokenProcess{{builds.currentName(), current}}
	if refuses {
		processes = append(processes, tokenProcess{builds.previousName(), previous})
	}
	readers := []tokenProcess{{builds.currentName(), current}}
	if knows {
		readers = append(readers, tokenProcess{builds.previousName(), previous})
	}

	var held struct {
		ID     string   `json:"id"`
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	heldScopes := []string{model.ScopePerson, model.ScopeApprove}
	answer := current.call(t, http.MethodPost, "/api/v1/me/agent-tokens",
		jsonBody(t, map[string]any{"name": "twobuild-held", "scopes": heldScopes}), http.StatusCreated)
	if err := json.Unmarshal(answer, &held); err != nil || held.ID == "" || held.Token == "" {
		t.Fatalf("decode the token the %s minted: %v", builds.currentName(), err)
	}
	storedScopes := func(t *testing.T) []string {
		t.Helper()
		var scopes []string
		if err := builds.database.Pool.QueryRow(context.Background(),
			`select scopes from agent_tokens where id = $1`, held.ID).Scan(&scopes); err != nil {
			t.Fatalf("read the scopes of token %s: %v", held.ID, err)
		}
		return scopes
	}
	tokenCount := func(t *testing.T) int {
		t.Helper()
		var count int
		if err := builds.database.Pool.QueryRow(context.Background(),
			`select (select count(*) from agent_tokens) + (select count(*) from agent_read_tokens)`).Scan(&count); err != nil {
			t.Fatalf("count the personal tokens: %v", err)
		}
		return count
	}

	for _, process := range processes {
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			t.Run(process.name+", "+prefix, func(t *testing.T) {
				for _, scopes := range [][]string{
					{model.ScopeIssueCreate},
					{model.ScopePerson, model.ScopeIssueCreate},
				} {
					before := tokenCount(t)
					minted := process.process.send(t, http.MethodPost, prefix+"/me/agent-tokens",
						jsonBody(t, map[string]any{"name": "twobuild-issue-create", "scopes": scopes}), asUser(dispatchTestLogin))
					if minted.status != http.StatusBadRequest || minted.code() != "TOKEN_SCOPES_INPUT" {
						t.Errorf("a mint of %q: status %d code %q, want 400 TOKEN_SCOPES_INPUT", scopes, minted.status, minted.code())
					}
					if after := tokenCount(t); after != before {
						t.Errorf("a mint of %q left %d personal tokens, want %d", scopes, after, before)
					}
					stored := storedScopes(t)
					changed := process.process.send(t, http.MethodPatch, prefix+"/me/agent-tokens/"+held.ID,
						jsonBody(t, map[string]any{"scopes": scopes}), asUser(dispatchTestLogin))
					if changed.status != http.StatusBadRequest || changed.code() != "TOKEN_SCOPES_INPUT" {
						t.Errorf("a change to %q: %s, want 400 TOKEN_SCOPES_INPUT", scopes, changed)
					}
					if got := storedScopes(t); !slices.Equal(got, stored) {
						t.Errorf("after a change to %q the token holds %q, want %q", scopes, got, stored)
					}
				}
				control := process.process.send(t, http.MethodPost, prefix+"/me/agent-tokens",
					jsonBody(t, map[string]any{"name": "twobuild-p0", "scopes": []string{model.ScopePerson, model.ScopeP0}}), asUser(dispatchTestLogin))
				if control.status != http.StatusCreated {
					t.Errorf("the control mint of person and p0: status %d code %q, want 201", control.status, control.code())
				}
			})
		}
	}

	t.Run("a token that holds issue-create already", func(t *testing.T) {
		withGrant := append(slices.Clone(heldScopes), model.ScopeIssueCreate)
		if _, err := builds.database.Pool.Exec(context.Background(),
			`update agent_tokens set scopes = $2 where id = $1`, held.ID, withGrant); err != nil {
			t.Fatalf("give token %s issue-create in the shared table: %v", held.ID, err)
		}
		for _, process := range readers {
			asked := process.process.send(t, http.MethodGet, "/api/v1/whoami", "",
				http.Header{"Authorization": {"Bearer " + held.Token}})
			var whoami struct {
				Scopes []string `json:"scopes"`
			}
			if asked.status != http.StatusOK || json.Unmarshal(asked.body, &whoami) != nil ||
				!slices.Contains(whoami.Scopes, model.ScopeIssueCreate) {
				t.Errorf("the %s's whoami of a token holding %q: %s, want 200 naming issue-create", process.name, withGrant, asked)
			}
		}
	})
}
