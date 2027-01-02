//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestATokenThePreviousBuildMintedExpiresNinetyDaysAfterItsMint(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	previous := builds.startPrevious(t, nil)
	mintPrevious := func(name string) twobuildToken {
		t.Helper()
		var minted struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		answer := previous.call(t, http.MethodPost, "/api/v2/me/agent-tokens",
			jsonBody(t, map[string]any{"name": name, "scopes": []string{model.ScopePerson}}), http.StatusCreated)
		if err := json.Unmarshal(answer, &minted); err != nil || minted.ID == "" {
			t.Fatalf("decode the token the %s minted: %v: %s", builds.buildName(previous), err, answer)
		}
		return twobuildToken{name: name, id: minted.ID, token: minted.Token}
	}
	stored := func(t *testing.T, token twobuildToken) (createdAt, expiresAt time.Time, ninetyDays bool) {
		t.Helper()
		if err := builds.database.Pool.QueryRow(ctx, `
			select created_at, expires_at, expires_at = created_at + interval '90 days' from agent_tokens where id = $1
		`, token.id).Scan(&createdAt, &expiresAt, &ninetyDays); err != nil {
			t.Fatalf("read the expiry of the token %q: %v", token.name, err)
		}
		return createdAt, expiresAt, ninetyDays
	}
	listedExpiry := func(t *testing.T, current *dispatchProcess, token twobuildToken) time.Time {
		t.Helper()
		var listed struct {
			Items []struct {
				ID        string    `json:"id"`
				ExpiresAt time.Time `json:"expires_at"`
			} `json:"items"`
		}
		getJSON(t, current, "/api/v2/me/agent-tokens?limit=200", &listed)
		for _, item := range listed.Items {
			if item.ID == token.id {
				return item.ExpiresAt
			}
		}
		t.Fatalf("the %s lists no token %q", builds.currentName(), token.name)
		return time.Time{}
	}

	before := mintPrevious("minted by the previous build before the migration")
	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, nil)

	t.Run("the row from before the migration", func(t *testing.T) {
		created, expiresAt, ninetyDays := stored(t, before)
		if !ninetyDays {
			t.Errorf("the token the previous build minted before the migration expires at %s, want 90 days after its mint at %s",
				expiresAt.Format(time.RFC3339Nano), created.Format(time.RFC3339Nano))
		}
		if listed := listedExpiry(t, current, before); !listed.Equal(expiresAt) {
			t.Errorf("the %s lists expires_at %s, want the %s the row holds", builds.currentName(), listed.Format(time.RFC3339Nano), expiresAt.Format(time.RFC3339Nano))
		}
	})

	during := mintPrevious("minted by the previous build during the rollout")
	t.Run("the rollout's row", func(t *testing.T) {
		created, expiresAt, ninetyDays := stored(t, during)
		if !ninetyDays {
			t.Errorf("the token the previous build minted during the rollout, at %s, expires at %s, want 90 days after its mint",
				created.Format(time.RFC3339Nano), expiresAt.Format(time.RFC3339Nano))
		}
		if listed := listedExpiry(t, current, during); !listed.Equal(expiresAt) {
			t.Errorf("the %s lists expires_at %s, want the %s the row holds", builds.currentName(), listed.Format(time.RFC3339Nano), expiresAt.Format(time.RFC3339Nano))
		}
	})

	t.Run("the negative control", func(t *testing.T) {
		if _, err := builds.database.Pool.Exec(ctx, `update agent_tokens set expires_at = now() - interval '1 minute' where id = $1`, during.id); err != nil {
			t.Fatalf("move the token's expiry into the past: %v", err)
		}
		bearer := http.Header{"Authorization": {"Bearer " + during.token}}
		if answer := current.send(t, http.MethodGet, "/api/v1/whoami", "", bearer); answer.status != http.StatusUnauthorized || answer.code() != "TOKEN_EXPIRED" {
			t.Errorf("the %s answers a token past its expiry %s, want 401 TOKEN_EXPIRED", builds.currentName(), answer)
		}
		if answer := previous.send(t, http.MethodGet, "/api/v1/whoami", "", bearer); answer.status != http.StatusUnauthorized || answer.code() != "TOKEN_EXPIRED" {
			t.Errorf("the %s answers a token past its expiry %s, want 401 TOKEN_EXPIRED", builds.previousName(), answer)
		}
	})
}
