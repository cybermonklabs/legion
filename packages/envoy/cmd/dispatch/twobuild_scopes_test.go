//go:build twobuild

// Both live builds serve each token shape while the scope expansion rolls. Migration
// 20261211114441 appends each missing word of a table's expansion set to a row holding person,
// keeping every stored word in its order: in agent_tokens the writing expansion set, the ten
// resource scopes and issue-create; in agent_read_tokens the ten resource scopes alone. Each
// table's trigger adds person, which the previous build reads, only to a row holding that whole
// set: in agent_tokens, a row such as this build's default mint (the ten resource scopes, approve
// and issue-create). A p0-only row gains nothing. This build's whoami filters person out and
// keeps the stored order of the rest.
// The pre-expansion fixture uses the lane's migration seed; later inserts use the earlier
// writer's literal SQL shape, so the mint cannot expand that shape before the trigger sees it.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// storedScopeToken has deterministic plaintext and id for its fixture name. A seed runs only
// when its template is built, not on each clone or go test -count iteration: a newly generated
// plaintext there would no longer match the hash in a reused template.
func storedScopeToken(name string) twobuildToken {
	sum := sha256.Sum256([]byte("two-build scope fixture: " + name))
	return twobuildToken{
		name:  name,
		id:    fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16]),
		token: "dsp_" + base64.RawURLEncoding.EncodeToString(sum[:]),
	}
}

// insertScopeToken writes the same hash, prefix and owner a personal mint writes, with scopes
// left exactly as the fixture supplies them. It migrates nothing and closes its connection
// before returning, including when called between migration boots on a template.
func insertScopeToken(t *testing.T, url string, token twobuildToken, scopes []string, readOnly bool) {
	t.Helper()
	ctx := context.Background()
	config, err := store.ConnConfig(url)
	if err != nil {
		t.Fatalf("read the scope fixture's database URL: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the scope fixture's database: %v", err)
	}
	defer conn.Close(ctx)
	statement := `insert into agent_tokens (id, owner, name, token_hash, prefix, scopes)
		values ($1::uuid, $2, $3, $4, $5, $6)`
	if readOnly {
		statement = `insert into agent_read_tokens (id, owner, name, token_hash, prefix, scopes)
			values ($1::uuid, $2, $3, $4, $5, $6)`
	}
	hash := sha256.Sum256([]byte(token.token))
	if _, err := conn.Exec(ctx, statement, token.id, dispatchTestLogin, token.name, hash[:], token.token[4:12], scopes); err != nil {
		t.Fatalf("insert %s holding %q: %v", token.name, scopes, err)
	}
}

// requireStoredScopeWords checks the whole stored set and the actual credential's identity,
// using the plaintext's hash rather than a name-only lookup.
func requireStoredScopeWords(t *testing.T, database *store.Store, token twobuildToken, readOnly bool, want []string) {
	t.Helper()
	statement := `select id::text, owner, name, prefix, scopes from agent_tokens where token_hash = $1`
	if readOnly {
		statement = `select id::text, owner, name, prefix, scopes from agent_read_tokens where token_hash = $1`
	}
	var id, owner, name, prefix string
	var scopes []string
	hash := sha256.Sum256([]byte(token.token))
	if err := database.Pool.QueryRow(context.Background(), statement, hash[:]).Scan(&id, &owner, &name, &prefix, &scopes); err != nil {
		t.Fatalf("read the stored token %s by its hash: %v", token.name, err)
	}
	if id != token.id || owner != dispatchTestLogin || name != token.name || prefix != token.token[4:12] {
		t.Fatalf("the stored token's identity is %q, %q, %q, %q; want %q, %q, %q, %q",
			id, owner, name, prefix, token.id, dispatchTestLogin, token.name, token.token[4:12])
	}
	requireScopeWords(t, "the stored token "+token.name, scopes, want)
}

func requireScopeWords(t *testing.T, what string, got, want []string) {
	t.Helper()
	got, want = slices.Clone(got), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s holds scopes %q, want exactly %q", what, got, want)
	}
}

// scopeWhoami requires a real, authenticated 200 and the fixture's owner, then returns that
// process's scopes. The read-only compatibility case reads the earlier answer separately.
func scopeWhoami(t *testing.T, builds *twoBuilds, process *dispatchProcess, token twobuildToken) []string {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/api/v1/whoami", "", http.Header{"Authorization": {"Bearer " + token.token}})
	var caller struct {
		Owner  string   `json:"owner"`
		Scopes []string `json:"scopes"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &caller) != nil || caller.Owner != dispatchTestLogin {
		t.Fatalf("the %s's whoami of %s: %s, want 200 naming owner %s", builds.buildName(process), token.name, answer, dispatchTestLogin)
	}
	return caller.Scopes
}

func TestBothBuildsServeAPersonAndApproveTokenSeededBeforeTheExpansion(t *testing.T) {
	token := storedScopeToken(t.Name())
	builds := newTwoBuildsOf(t, openPreviousBuild(t), func(t *testing.T, url string) {
		insertScopeToken(t, url, token, []string{"person", "approve"}, false)
	})
	// The backfill appends the ten resource scopes and issue-create after person and approve.
	requireStoredScopeWords(t, builds.database, token, false, []string{
		"person", "approve", "inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "issue-create",
	})
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	requireScopeWords(t, "this build's whoami", scopeWhoami(t, builds, current, token), []string{
		"approve", "inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "issue-create",
	})
	project := uniqueProjectKey(t, "SEED")
	current.createProject(t, project, "A token stored before expansion")
	bearer := http.Header{"Authorization": {"Bearer " + token.token}}
	for _, process := range []*dispatchProcess{previous, current} {
		t.Run(builds.buildName(process), func(t *testing.T) {
			_, document := current.createIssueIn(t, project, "A separate review on the "+builds.buildName(process), "A document for this process to approve.")
			if answer := process.send(t, http.MethodGet, "/api/v1/inbox", "", bearer); answer.status != http.StatusOK {
				t.Errorf("GET /api/v1/inbox: %s, want 200", answer)
			}
			if answer := process.send(t, http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", `{"state":"approved"}`, bearer); answer.status != http.StatusCreated {
				t.Errorf("POST document review: %s, want 201", answer)
			}
		})
	}
}

func TestBothBuildsServeAPersonOnlyRowThePreviousBuildWritesAfterTheExpansion(t *testing.T) {
	builds := newTwoBuilds(t)
	token := storedScopeToken(t.Name())
	// No API normalization: only the database trigger can add the writing expansion set here.
	insertScopeToken(t, builds.databaseURL(t), token, []string{"person"}, false)
	requireStoredScopeWords(t, builds.database, token, false, []string{
		"person", "inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "issue-create",
	})
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	requireScopeWords(t, "this build's whoami", scopeWhoami(t, builds, current, token), []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "issue-create",
	})
	bearer := http.Header{"Authorization": {"Bearer " + token.token}}
	for _, process := range []*dispatchProcess{previous, current} {
		t.Run(builds.buildName(process), func(t *testing.T) {
			if answer := process.send(t, http.MethodGet, "/api/v1/inbox", "", bearer); answer.status != http.StatusOK {
				t.Errorf("GET /api/v1/inbox: %s, want 200", answer)
			}
		})
	}
}

func TestBothBuildsServeATokenThisBuildMintsWithItsBroadDefault(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	var minted struct {
		ID     string   `json:"id"`
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	// No scopes field: the token holds what its maker holds of the default, the ten resource
	// scopes, approve and issue-create, and the test's login holds every one.
	answer := current.call(t, http.MethodPost, "/api/v1/me/agent-tokens", jsonBody(t, map[string]any{
		"name": t.Name(),
	}), http.StatusCreated)
	if err := json.Unmarshal(answer, &minted); err != nil || minted.ID == "" || !strings.HasPrefix(minted.Token, "dsp_") || len(minted.Token) != 47 {
		t.Fatalf("decode this process's default mint: %v: %s", err, answer)
	}
	requireScopeWords(t, "this build's mint", minted.Scopes, []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "approve", "issue-create",
	})
	token := twobuildToken{name: t.Name(), id: minted.ID, token: minted.Token}
	// The row holds the whole writing expansion set, so the trigger adds person, which the
	// previous build reads. This also requires that reverse trigger in the same-build pairing,
	// where neither reader would otherwise need the stored person word.
	requireStoredScopeWords(t, builds.database, token, false, []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "approve", "issue-create", "person",
	})
	requireScopeWords(t, "this build's whoami", scopeWhoami(t, builds, current, token), []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "approve", "issue-create",
	})
	project := uniqueProjectKey(t, "MINT")
	current.createProject(t, project, "A granular token both builds serve")
	bearer := http.Header{"Authorization": {"Bearer " + token.token}}
	for _, process := range []*dispatchProcess{previous, current} {
		t.Run(builds.buildName(process), func(t *testing.T) {
			_, document := current.createIssueIn(t, project, "A granular token's review on the "+builds.buildName(process), "A document for this process to approve.")
			if answer := process.send(t, http.MethodGet, "/api/v1/inbox", "", bearer); answer.status != http.StatusOK {
				t.Errorf("GET /api/v1/inbox: %s, want 200", answer)
			}
			if answer := process.send(t, http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", `{"state":"approved"}`, bearer); answer.status != http.StatusCreated {
				t.Errorf("POST document review: %s, want 201", answer)
			}
		})
	}
}

func TestBothBuildsServeAPersonApproveAndP0RowAndThisBuildKeepsP0(t *testing.T) {
	builds := newTwoBuilds(t)
	token := storedScopeToken(t.Name())
	insertScopeToken(t, builds.databaseURL(t), token, []string{"person", "approve", "p0"}, false)
	requireStoredScopeWords(t, builds.database, token, false, []string{
		"person", "approve", "p0", "inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "issue-create",
	})
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	requireScopeWords(t, "this build's whoami keeps p0", scopeWhoami(t, builds, current, token), []string{
		"approve", "p0", "inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "issue-create",
	})
	bearer := http.Header{"Authorization": {"Bearer " + token.token}}
	for _, process := range []*dispatchProcess{previous, current} {
		t.Run(builds.buildName(process), func(t *testing.T) {
			if answer := process.send(t, http.MethodGet, "/api/v1/inbox", "", bearer); answer.status != http.StatusOK {
				t.Errorf("GET /api/v1/inbox: %s, want 200", answer)
			}
		})
	}
}

func TestBothBuildsServeAP0OnlyTokenThatSetsPriorityZero(t *testing.T) {
	builds := newTwoBuilds(t)
	token := storedScopeToken(t.Name())
	insertScopeToken(t, builds.databaseURL(t), token, []string{"p0"}, false)
	requireStoredScopeWords(t, builds.database, token, false, []string{"p0"})
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	requireScopeWords(t, "this build's p0-only whoami", scopeWhoami(t, builds, current, token), []string{"p0"})
	project := uniqueProjectKey(t, "ZERO")
	current.createProject(t, project, "Separate issues for each p0 write")
	bearer := http.Header{"Authorization": {"Bearer " + token.token}}
	for _, process := range []*dispatchProcess{previous, current} {
		t.Run(builds.buildName(process), func(t *testing.T) {
			issue, _ := current.createIssueIn(t, project, "Make priority zero on the "+builds.buildName(process), "A separate issue for this priority change.")
			current.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"priority":3}`, http.StatusOK)
			var before int
			if err := builds.database.Pool.QueryRow(context.Background(), `select priority from issues where key = $1`, issue).Scan(&before); err != nil || before != 3 {
				t.Fatalf("read %s before the p0 write: priority %d, error %v, want 3", issue, before, err)
			}
			answer := process.send(t, http.MethodPatch, "/api/v1/issues/"+issue,
				`{"priority":0,"actor":{"kind":"session","id":"twobuild-p0"}}`, bearer)
			if answer.status != http.StatusOK {
				t.Fatalf("PATCH %s to priority 0: %s, want 200", issue, answer)
			}
			var after int
			if err := builds.database.Pool.QueryRow(context.Background(), `select priority from issues where key = $1`, issue).Scan(&after); err != nil || after != 0 {
				t.Errorf("read %s after the p0 write: priority %d, error %v, want 0", issue, after, err)
			}
		})
	}
}

func TestBothBuildsServeAReadOnlyTokenHoldingReadAndPerson(t *testing.T) {
	builds := newTwoBuilds(t)
	token := storedScopeToken(t.Name())
	insertScopeToken(t, builds.databaseURL(t), token, []string{"read", "person"}, true)
	requireStoredScopeWords(t, builds.database, token, true, []string{
		"read", "person", "inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results",
	})
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	requireScopeWords(t, "this build's read-only whoami control", scopeWhoami(t, builds, current, token), []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results", "read",
	})
	bearer := http.Header{"Authorization": {"Bearer " + token.token}}
	if answer := current.send(t, http.MethodGet, "/api/v1/inbox", "", bearer); answer.status != http.StatusOK {
		t.Errorf("this build's GET /api/v1/inbox: %s, want 200", answer)
	}
	asked := previous.send(t, http.MethodGet, "/api/v1/whoami", "", bearer)
	read := previous.send(t, http.MethodGet, "/api/v1/inbox", "", bearer)
	switch asked.status {
	case http.StatusUnauthorized:
		t.Logf("the %s answers the stored read-only token's whoami 401: it predates read-only tokens, so its Inbox request must also answer 401", builds.previousName())
		if read.status != http.StatusUnauthorized {
			t.Errorf("the %s's GET /api/v1/inbox: %s, want 401 as it answered whoami", builds.previousName(), read)
		}
	case http.StatusOK:
		var caller struct {
			Owner  string   `json:"owner"`
			Scopes []string `json:"scopes"`
		}
		if json.Unmarshal(asked.body, &caller) != nil || caller.Owner != dispatchTestLogin || !slices.Contains(caller.Scopes, "read") {
			t.Fatalf("the %s's whoami: %s, want owner %s and read", builds.previousName(), asked, dispatchTestLogin)
		}
		if read.status != http.StatusOK {
			t.Errorf("the %s's GET /api/v1/inbox: %s, want 200", builds.previousName(), read)
		}
	default:
		t.Fatalf("the %s's whoami: %s, want 401 before read-only tokens or 200 naming read", builds.previousName(), asked)
	}
}
