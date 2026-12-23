//go:build multiprocess

// A personal token's expiry on one real envoy-dispatch built from this tree: from its expiry on a
// token is refused 401 TOKEN_EXPIRED and the live socket it opened closes, a mint naming no expiry
// gets one 90 days ahead, a mint naming one more than 366 days ahead or in the past is refused 400
// AGENT_TOKEN_INPUT, and a change of a token's scopes keeps its expiry. That a token minted before
// the expiry migration ends 90 days after the migration ran is held by the two-build test
// TestATokenTheBaseMintedExpiresNinetyDaysAfterTheHeadsMigration (twobuild_token_expiry_test.go).

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// expiringToken is the members of a token answer the expiry rows read.
type expiringToken struct {
	ID        string    `json:"id"`
	Token     string    `json:"token"`
	Scopes    []string  `json:"scopes"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// personalTokenTestLifetime leaves time to mint the token and open a socket before the real expiry.
const personalTokenTestLifetime = 12 * time.Second

// On one envoy-dispatch process, row by row:
//
//   - a token minted with a near-future expiry answers GET /api/v1/whoami 200 before that
//     time and 401 TOKEN_EXPIRED, naming the expiry, once the database's clock has passed it, and
//     the live socket it opened before then closes within 10 seconds of the moment the row sees
//     the database's clock pass the expiry;
//   - a token minted naming no expires_at is listed by GET /api/v1/me/agent-tokens and GET
//     /api/v2/me/agent-tokens with an expires_at 90 days after its created_at, by the database's
//     own arithmetic;
//   - a mint naming an expires_at 367 days ahead, and one naming a minute ago, are each 400
//     AGENT_TOKEN_INPUT;
//   - a token whose scopes change keeps its expires_at, in the patch's answer and in both lists.
//
// The wait for the expiry reads the database's clock, the one the server judges by, and is bounded
// by the test binary's deadline alone; the socket then has 10 seconds to close (revokeBound), as
// the socket of a revoked credential does.
func TestAPersonalTokensExpiryOnTheRunningServer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcess(t, databaseURLOf(t, database))
	process.waitHealthy(t)
	person := asUser(dispatchTestLogin)
	mint := func(t *testing.T, body map[string]any) httpAnswer {
		t.Helper()
		return process.send(t, http.MethodPost, "/api/v1/me/agent-tokens", encodedBody(t, body), person)
	}
	minted := func(t *testing.T, answer httpAnswer) expiringToken {
		t.Helper()
		var token expiringToken
		if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &token) != nil || token.ID == "" {
			t.Fatalf("mint a token: %s, want 201 with the token", answer)
		}
		return token
	}

	// Open the socket first so the other scenarios run while this token's lifetime passes.
	expiry := expiryDatabaseNow(t, database).Add(personalTokenTestLifetime)
	soon := minted(t, mint(t, map[string]any{"name": "expires during the test", "scopes": []string{model.ScopePerson}, "expires_at": expiry.Format(time.RFC3339Nano)}))
	if !soon.ExpiresAt.Equal(expiry) {
		t.Errorf("the mint answered expires_at %s, want the %s it named", soon.ExpiresAt.Format(time.RFC3339Nano), expiry.Format(time.RFC3339Nano))
	}
	bearer := http.Header{"Authorization": {"Bearer " + soon.Token}}
	if before := process.send(t, http.MethodGet, "/api/v1/whoami", "", bearer); before.status != http.StatusOK {
		t.Fatalf("whoami before the token's expiry: %s, want 200", before)
	}
	conn, response, err := gws.DefaultDialer.Dial("ws://127.0.0.1:"+strconv.Itoa(process.port)+"/ws/live", bearer)
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open the live socket with the token: %v (%s)", err, status)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ended := socketEnd(conn)

	t.Run("a mint naming no expires_at is listed 90 days after its created_at", func(t *testing.T) {
		token := minted(t, mint(t, map[string]any{"name": "the default expiry", "scopes": []string{model.ScopePerson}}))
		want := expiryDatabaseLater(t, database, token.CreatedAt, "90 days")
		for _, list := range []string{"/api/v1", "/api/v2"} {
			if listed := listedExpiringToken(t, process, list, token.ID); !listed.ExpiresAt.Equal(want) {
				t.Errorf("GET %s/me/agent-tokens lists expires_at %s for created_at %s, want %s", list,
					listed.ExpiresAt.Format(time.RFC3339Nano), token.CreatedAt.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
			}
		}
	})

	t.Run("a mint 367 days ahead and one in the past are 400 AGENT_TOKEN_INPUT", func(t *testing.T) {
		now := expiryDatabaseNow(t, database)
		for name, expiresAt := range map[string]time.Time{
			"367 days ahead": expiryDatabaseLater(t, database, now, "367 days"),
			"a minute ago":   now.Add(-time.Minute),
		} {
			answer := mint(t, map[string]any{"name": name, "scopes": []string{model.ScopePerson}, "expires_at": expiresAt.Format(time.RFC3339Nano)})
			if answer.status != http.StatusBadRequest || answer.code() != "AGENT_TOKEN_INPUT" {
				t.Errorf("a mint naming an expiry %s: %s, want 400 AGENT_TOKEN_INPUT", name, answer)
			}
		}
	})

	t.Run("a change of scopes keeps the expiry", func(t *testing.T) {
		named := expiryDatabaseNow(t, database).Add(20 * 24 * time.Hour)
		token := minted(t, mint(t, map[string]any{"name": "its scopes change", "scopes": []string{model.ScopePerson}, "expires_at": named.Format(time.RFC3339Nano)}))
		patched := process.send(t, http.MethodPatch, "/api/v1/me/agent-tokens/"+token.ID,
			encodedBody(t, map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}), person)
		var answered expiringToken
		if patched.status != http.StatusOK || json.Unmarshal(patched.body, &answered) != nil {
			t.Fatalf("change the token's scopes: %s, want 200 with the token", patched)
		}
		slices.Sort(answered.Scopes)
		if !slices.Equal(answered.Scopes, []string{model.ScopeApprove, model.ScopePerson}) || !answered.ExpiresAt.Equal(named) {
			t.Errorf("the patch answered scopes %q and expires_at %s, want person and approve and the %s the mint named",
				answered.Scopes, answered.ExpiresAt.Format(time.RFC3339Nano), named.Format(time.RFC3339Nano))
		}
		for _, list := range []string{"/api/v1", "/api/v2"} {
			if listed := listedExpiringToken(t, process, list, token.ID); !listed.ExpiresAt.Equal(named) {
				t.Errorf("GET %s/me/agent-tokens lists expires_at %s after the patch, want %s", list,
					listed.ExpiresAt.Format(time.RFC3339Nano), named.Format(time.RFC3339Nano))
			}
		}
	})

	// The token's own row: wait for the database's clock to pass its expiry, then read and watch
	// the socket.
	select {
	case end := <-ended:
		t.Fatalf("the token's live socket ended before its expiry, at %s: %v\n%s", end.at.Format(time.RFC3339Nano), end.err, process.Output.String())
	default:
	}
	testwait.Until(t, "the database's clock to pass the token's expiry "+expiry.Format(time.RFC3339Nano), func() (string, bool) {
		now := expiryDatabaseNow(t, database)
		return "the database's clock reads " + now.Format(time.RFC3339Nano), now.After(expiry)
	})
	passed := time.Now()
	after := process.send(t, http.MethodGet, "/api/v1/whoami", "", bearer)
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(after.body, &refusal)
	if after.status != http.StatusUnauthorized || after.code() != "TOKEN_EXPIRED" || !strings.Contains(refusal.Error, expiry.UTC().Format(time.RFC3339Nano)) {
		t.Errorf("whoami after the token's expiry: %s, want 401 TOKEN_EXPIRED naming %s", after, expiry.UTC().Format(time.RFC3339Nano))
	}
	select {
	case end := <-ended:
		t.Logf("the token's live socket ended %s after the database's clock was seen past its expiry: %v", end.at.Sub(passed), end.err)
		if end.at.Sub(passed) > revokeBound {
			t.Errorf("the token's live socket ended %s after its expiry, want within %s", end.at.Sub(passed), revokeBound)
		}
	case <-time.After(revokeBound):
		t.Errorf("the token's live socket was still open %s after the database's clock was seen past its expiry", revokeBound)
	}
}

// expiryDatabaseNow is one transaction's now() on database: the clock the server judges a
// token's expiry by.
func expiryDatabaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's now(): %v", err)
	}
	return now
}

// expiryDatabaseLater is at plus interval by the database's own arithmetic, the one the column's
// default and the mint's bound add with.
func expiryDatabaseLater(t *testing.T, database *store.Store, at time.Time, interval string) time.Time {
	t.Helper()
	var later time.Time
	if err := database.Pool.QueryRow(context.Background(), `select $1::timestamptz + $2::interval`, at, interval).Scan(&later); err != nil {
		t.Fatalf("add %s to %s on the database's clock: %v", interval, at.Format(time.RFC3339Nano), err)
	}
	return later
}

// listedExpiringToken is the token id names as the list of the version at prefix answers it to
// the test's login: GET /api/v1/me/agent-tokens whole, or GET /api/v2/me/agent-tokens's largest
// page. It fails t when the list holds no such token.
func listedExpiringToken(t *testing.T, process *dispatchProcess, prefix, id string) expiringToken {
	t.Helper()
	var tokens []expiringToken
	if prefix == "/api/v2" {
		var page struct {
			Items []expiringToken `json:"items"`
		}
		listed := process.call(t, http.MethodGet, "/api/v2/me/agent-tokens?limit=200", "", http.StatusOK)
		if err := json.Unmarshal(listed, &page); err != nil {
			t.Fatalf("decode GET /api/v2/me/agent-tokens: %v: %s", err, listed)
		}
		tokens = page.Items
	} else {
		listed := process.call(t, http.MethodGet, "/api/v1/me/agent-tokens", "", http.StatusOK)
		if err := json.Unmarshal(listed, &tokens); err != nil {
			t.Fatalf("decode GET /api/v1/me/agent-tokens: %v: %s", err, listed)
		}
	}
	for _, token := range tokens {
		if token.ID == id {
			return token
		}
	}
	t.Fatalf("GET %s/me/agent-tokens lists no token %s", prefix, id)
	return expiringToken{}
}
