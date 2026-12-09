//go:build twobuild

// The force-start half of the two-build suite: the explicit force-start grants this tree keeps in
// explicit_scope_grants (migration 20261208084208_explicit_scope_grants), apart from the scopes
// column of agent_tokens that every build reads and writes whole, through an earlier build's read
// and rewrite of the personal tokens that hold them, on the database both builds share
// (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// forceStartRewriteOwner is the one person this tree's process seeds a force-start grant for
// (DISPATCH_FORCE_START_OWNER), and forceStartRewriteBystander is a person who holds no grant. The
// row names each by header identity (asUser): the setting takes only the lowercase email Dispatch
// keys a person by, and the suite's own login, dispatchTestLogin, is no email.
const (
	forceStartRewriteOwner     = "owner@example.com"
	forceStartRewriteBystander = "bystander@example.com"
)

// forceStartSeedGiver is the giver explicit_scope_grants records for the configured owner's seed
// (store.SeedForceStartOwner).
const forceStartSeedGiver = "deployment-configuration"

// An explicit force-start grant survives an earlier build's rewrite of the personal tokens that
// hold it. This tree boots seeding the owner's grant (DISPATCH_FORCE_START_OWNER) and mints three
// of the owner's tokens: one holding person, approve and force-start, one holding force-start
// alone, and one holding person and approve. The earlier build mints one with its own default
// scopes. The earlier build then reads the owner's token list and writes each token's scopes back
// whole, as it read them (PATCH /api/v1/me/agent-tokens/{id}). A build that does not read the
// grant sends the ordinary scopes alone. A build that reads it sends force-start back with them,
// since a rewrite that leaves force-start out revokes the grant. The row logs which of the two the
// earlier build is, and the earlier build's own answers for the token that holds force-start
// alone, which it holds to no expectation.
//
// After the rewrite, this tree still resolves both force-start tokens and the owner as holding
// force-start (GET /api/v1/whoami). It resolves neither ordinary token, no other person and not
// the shared agent token as holding it. explicit_scope_grants holds the same rows, by holder,
// giver and time, as before the rewrite, no scopes column of agent_tokens names force-start, and
// GET /api/v2/force-start-grants lists exactly the stored rows.
//
// The row runs beside two earlier builds, each in a subtest that skips where its build's variable
// is unset (openBuild). The first-rollout build (DISPATCH_FIRST_ROLLOUT_BUILD, firstRolloutRelease)
// knows only the scopes person and approve. The previous build (DISPATCH_PREVIOUS_BUILD) is the
// release a roll replaces, and CI's same-build job sets it to this tree, so the branch of a build
// that reads the grant runs there.
func TestAnExplicitForceStartGrantSurvivesTheEarlierBuildsTokenRewrite(t *testing.T) {
	for _, earlier := range []struct {
		name string
		open func(*testing.T) *twoBuilds
	}{
		{"beside the first-rollout build", newFirstRolloutBuilds},
		{"beside the previous build", newTwoBuilds},
	} {
		t.Run(earlier.name, func(t *testing.T) {
			requireTheForceStartGrantsSurviveTheRewrite(t, earlier.open(t))
		})
	}
}

// requireTheForceStartGrantsSurviveTheRewrite is the row on one pair of builds. It is no
// t.Helper, so each failure names the line of the assertion that failed.
func requireTheForceStartGrantsSurviveTheRewrite(t *testing.T, builds *twoBuilds) {
	previous := builds.startPrevious(t, nil)
	// Only this tree's process is given the owner, so the one seed write is this tree's.
	current := builds.startCurrent(t, map[string]string{"DISPATCH_FORCE_START_OWNER": forceStartRewriteOwner})
	// The migration versions the database both builds share holds, logged before the first
	// request, as TestAReadOnlyPersonalTokenWritesThroughNeitherBuild logs them: a failure of the
	// row is read first against a migration one build carries and the other lacks.
	var versions []string
	if err := builds.database.Pool.QueryRow(context.Background(),
		"select coalesce(array_agg(version::text order by version), '{}') from schema_migrations").Scan(&versions); err != nil {
		t.Fatalf("read the migration versions the shared database holds: %v", err)
	}
	t.Logf("the database both builds share holds %d migration versions (schema_migrations): %v", len(versions), versions)

	owner := asUser(forceStartRewriteOwner)
	both := mintRewrittenToken(t, current, "the token the "+builds.currentName()+" mints holding person, approve and force-start",
		[]string{model.ScopePerson, model.ScopeApprove, model.ScopeForceStart})
	alone := mintRewrittenToken(t, current, "the token the "+builds.currentName()+" mints holding force-start alone",
		[]string{model.ScopeForceStart})
	ordinary := mintRewrittenToken(t, current, "the token the "+builds.currentName()+" mints holding person and approve",
		[]string{model.ScopePerson, model.ScopeApprove})
	earlierDefault := mintRewrittenToken(t, previous, "the token the "+builds.previousName()+" mints with its default scopes", nil)
	if slices.Contains(earlierDefault.scopes, model.ScopeForceStart) {
		t.Fatalf("%s holds %q: a default set gave it %s", earlierDefault.name, earlierDefault.scopes, model.ScopeForceStart)
	}
	tokens := []rewrittenToken{both, alone, ordinary, earlierDefault}

	before := storedForceStartGrants(t, builds)
	wantGivers := map[string]string{
		"person " + forceStartRewriteOwner: forceStartSeedGiver,
		"token " + both.id:                 forceStartRewriteOwner,
		"token " + alone.id:                forceStartRewriteOwner,
	}
	if givers := grantGivers(before); !maps.Equal(givers, wantGivers) {
		t.Fatalf("before the rewrite, explicit_scope_grants holds %v; want the owner's seed, given by %s, and one grant for each force-start token, given by the owner (giver by holder: %v)",
			before, forceStartSeedGiver, wantGivers)
	}
	requireNoScopesColumnNamesForceStart(t, builds, "before the rewrite")

	// What the earlier build reads: its own whoami of the owner, which names the scopes its
	// sign-in gives a person, its list of the owner's tokens, and its whoami of each token that
	// holds force-start.
	if answer, scopes := whoamiOn(t, previous, owner); answer.status == http.StatusOK {
		t.Logf("the %s answers the owner's own whoami holding %q", builds.previousName(), scopes)
	} else {
		t.Fatalf("the %s answered the owner's own whoami %s, want 200", builds.previousName(), answer)
	}
	read := listedTokenScopes(t, previous, builds.previousName())
	for _, token := range tokens {
		scopes, listed := read[token.id]
		if !listed {
			t.Fatalf("the %s's list of the owner's tokens (GET /api/v1/me/agent-tokens) does not name %s", builds.previousName(), token.name)
		}
		t.Logf("the %s lists %s holding %q", builds.previousName(), token.name, scopes)
	}
	for _, token := range []rewrittenToken{both, alone} {
		answer, scopes := whoamiOn(t, previous, token.bearer())
		t.Logf("the %s answers whoami of %s with %d, holding %q", builds.previousName(), token.name, answer.status, scopes)
	}
	if slices.Contains(read[both.id], model.ScopeForceStart) {
		t.Logf("the %s reads the explicit grant, so it writes each token's scopes back whole with %s among them: a rewrite that leaves %s out revokes the grant",
			builds.previousName(), model.ScopeForceStart, model.ScopeForceStart)
	} else {
		t.Logf("the %s does not read the explicit grant, so it writes each token's ordinary scopes back alone, as it read them", builds.previousName())
	}

	// The earlier build's rewrite: each token's set as that build read it, sent back whole.
	for _, token := range tokens {
		// A token that holds no scope the earlier build reads is sent back as an empty set: a
		// PATCH that names no set at all is refused, and rewrites nothing.
		sent := read[token.id]
		if sent == nil {
			sent = []string{}
		}
		answer := previous.send(t, http.MethodPatch, "/api/v1/me/agent-tokens/"+token.id, jsonBody(t, map[string]any{"scopes": sent}), owner)
		var rewritten struct {
			Scopes []string `json:"scopes"`
		}
		decoded := answer.status == http.StatusOK && json.Unmarshal(answer.body, &rewritten) == nil
		if token.id == alone.id {
			// The earlier build's answer for a token that holds force-start alone is logged and
			// not judged: what this tree resolves for that token afterwards is.
			t.Logf("the %s answers its rewrite of %s to %q with %s, holding %q", builds.previousName(), token.name, sent, tokenAnswerShown(answer), rewritten.Scopes)
			continue
		}
		if !decoded || !sameScopes(rewritten.Scopes, sent) {
			t.Errorf("the %s answered its rewrite of %s to %q with %s, holding %q; want 200 holding what it was sent",
				builds.previousName(), token.name, sent, tokenAnswerShown(answer), rewritten.Scopes)
		}
	}

	// This tree's resolution after the rewrite: each force-start token holds what this tree
	// minted it with, the seeded owner holds force-start, and no other credential holds it.
	for _, token := range []rewrittenToken{both, alone} {
		if answer, scopes := whoamiOn(t, current, token.bearer()); answer.status != http.StatusOK || !sameScopes(scopes, token.scopes) {
			t.Errorf("after the %s's rewrite, the %s answers whoami of %s with %s; want 200 holding %q",
				builds.previousName(), builds.currentName(), token.name, answer, token.scopes)
		}
	}
	if answer, scopes := whoamiOn(t, current, owner); answer.status != http.StatusOK || !slices.Contains(scopes, model.ScopeForceStart) {
		t.Errorf("after the %s's rewrite, the %s answers whoami of %s, who holds the seeded grant, with %s; want 200 holding %s",
			builds.previousName(), builds.currentName(), forceStartRewriteOwner, answer, model.ScopeForceStart)
	}
	for _, control := range []struct {
		name   string
		header http.Header
	}{
		{ordinary.name, ordinary.bearer()},
		{earlierDefault.name, earlierDefault.bearer()},
		{"the sign-in of " + forceStartRewriteBystander + ", who holds no grant", asUser(forceStartRewriteBystander)},
		{"the shared agent token (DISPATCH_AGENT_TOKEN)", agentBearer()},
	} {
		if answer, scopes := whoamiOn(t, current, control.header); answer.status != http.StatusOK || slices.Contains(scopes, model.ScopeForceStart) {
			t.Errorf("after the %s's rewrite, the %s answers whoami of %s with %s; want 200 holding no %s",
				builds.previousName(), builds.currentName(), control.name, answer, model.ScopeForceStart)
		}
	}

	after := storedForceStartGrants(t, builds)
	if !slices.EqualFunc(before, after, sameGrant) {
		t.Errorf("explicit_scope_grants held %v before the %s's rewrite and holds %v after it; want the same holders, givers and times",
			before, builds.previousName(), after)
	}
	requireNoScopesColumnNamesForceStart(t, builds, "after the "+builds.previousName()+"'s rewrite")
	requireTheGrantsRead(t, current, after)
}

// rewrittenToken is a personal token of the owner's that the row mints and the earlier build
// rewrites: what a failure calls it, its id, its plaintext, which the row never prints, and the
// scopes the minting build answered.
type rewrittenToken struct {
	name      string
	id, token string
	scopes    []string
}

func (r rewrittenToken) bearer() http.Header {
	return http.Header{"Authorization": {"Bearer " + r.token}}
}

// mintRewrittenToken mints a personal token of the owner's on process (POST
// /api/v1/me/agent-tokens), holding scopes, or the build's own default set where scopes is nil. It
// fails the test unless the build answers 201 with an id and a token, and, where scopes is set,
// holding exactly scopes. A failure shows the answer as tokenAnswerShown does: a mint's body holds
// the token's plaintext.
func mintRewrittenToken(t *testing.T, process *dispatchProcess, name string, scopes []string) rewrittenToken {
	t.Helper()
	body := map[string]any{"name": name}
	if scopes != nil {
		body["scopes"] = scopes
	}
	answer := process.send(t, http.MethodPost, "/api/v1/me/agent-tokens", jsonBody(t, body), asUser(forceStartRewriteOwner))
	var minted struct {
		ID     string   `json:"id"`
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &minted) != nil || minted.ID == "" || minted.Token == "" {
		t.Fatalf("mint %s: %s, want 201 with an id and a token", name, tokenAnswerShown(answer))
	}
	if scopes != nil && !sameScopes(minted.Scopes, scopes) {
		t.Fatalf("%s holds %q, want %q", name, minted.Scopes, scopes)
	}
	return rewrittenToken{name: name, id: minted.ID, token: minted.Token, scopes: minted.Scopes}
}

// listedTokenScopes is the owner's token list on process (GET /api/v1/me/agent-tokens): each
// token's scopes by its id, as that build reads them. A failure shows the answer as
// tokenAnswerShown does, since the list names each token's prefix.
func listedTokenScopes(t *testing.T, process *dispatchProcess, build string) map[string][]string {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/api/v1/me/agent-tokens", "", asUser(forceStartRewriteOwner))
	var rows []struct {
		ID     string   `json:"id"`
		Scopes []string `json:"scopes"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &rows) != nil {
		t.Fatalf("the %s's list of the owner's tokens (GET /api/v1/me/agent-tokens): %s, want 200 and a list", build, tokenAnswerShown(answer))
	}
	scopes := make(map[string][]string, len(rows))
	for _, row := range rows {
		scopes[row.ID] = row.Scopes
	}
	return scopes
}

// tokenAnswerShown is what the row prints of an answer about a personal token: the whole body of
// a refusal, which holds an error and no token, and only the status of any other answer, whose
// body holds the token's plaintext at a mint and its prefix elsewhere.
func tokenAnswerShown(a httpAnswer) string {
	if a.status >= http.StatusBadRequest {
		return a.String()
	}
	return strconv.Itoa(a.status)
}

// whoamiOn is GET /api/v1/whoami on process under header: the answer and the scopes it names. A
// whoami answer names its caller and holds no secret, so a failure may print it whole.
func whoamiOn(t *testing.T, process *dispatchProcess, header http.Header) (httpAnswer, []string) {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/api/v1/whoami", "", header)
	var read struct {
		Scopes []string `json:"scopes"`
	}
	if answer.status == http.StatusOK && json.Unmarshal(answer.body, &read) != nil {
		t.Fatalf("decode GET /api/v1/whoami: %s", answer)
	}
	return answer, read.Scopes
}

// sameScopes reports whether a and b hold the same scopes, in any order.
func sameScopes(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// storedForceStartGrant is one row of explicit_scope_grants: its holder, a person or a token's id,
// the giver it records and the time of the grant.
type storedForceStartGrant struct {
	person, tokenID, grantedBy string
	grantedAt                  time.Time
}

// holder names the grant's holder as a failure prints it, and as grantGivers keys it.
func (g storedForceStartGrant) holder() string {
	if g.person != "" {
		return "person " + g.person
	}
	return "token " + g.tokenID
}

func (g storedForceStartGrant) String() string {
	return fmt.Sprintf("%s, granted by %s at %s", g.holder(), g.grantedBy, g.grantedAt.UTC().Format(time.RFC3339Nano))
}

// sameGrant reports whether a and b are one grant: the same holder, giver and time.
func sameGrant(a, b storedForceStartGrant) bool {
	return a.person == b.person && a.tokenID == b.tokenID && a.grantedBy == b.grantedBy && a.grantedAt.Equal(b.grantedAt)
}

// grantGivers is each grant's giver by its holder.
func grantGivers(grants []storedForceStartGrant) map[string]string {
	givers := make(map[string]string, len(grants))
	for _, grant := range grants {
		givers[grant.holder()] = grant.grantedBy
	}
	return givers
}

// storedForceStartGrants reads every row of explicit_scope_grants, the person's first and then the
// tokens' by id. It fails the test on a row whose scope is not force-start, the one scope the table
// keeps.
func storedForceStartGrants(t *testing.T, builds *twoBuilds) []storedForceStartGrant {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(), `
		select coalesce(person, ''), coalesce(token_id::text, ''), scope, granted_by, granted_at
		from explicit_scope_grants
		order by person nulls last, token_id`)
	if err != nil {
		t.Fatalf("read explicit_scope_grants: %v", err)
	}
	defer rows.Close()
	var grants []storedForceStartGrant
	for rows.Next() {
		var grant storedForceStartGrant
		var scope string
		if err := rows.Scan(&grant.person, &grant.tokenID, &scope, &grant.grantedBy, &grant.grantedAt); err != nil {
			t.Fatalf("read a row of explicit_scope_grants: %v", err)
		}
		if scope != model.ScopeForceStart {
			t.Fatalf("explicit_scope_grants holds %s for %s, want only %s", scope, grant.holder(), model.ScopeForceStart)
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read explicit_scope_grants: %v", err)
	}
	return grants
}

// requireNoScopesColumnNamesForceStart fails the test when a row of agent_tokens names force-start
// in its scopes column, which this tree never writes: a grant is a row of explicit_scope_grants.
func requireNoScopesColumnNamesForceStart(t *testing.T, builds *twoBuilds, when string) {
	t.Helper()
	var naming int
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select count(*) from agent_tokens where $1 = any(scopes)`, model.ScopeForceStart).Scan(&naming); err != nil {
		t.Fatalf("count the tokens whose scopes column names %s: %v", model.ScopeForceStart, err)
	}
	if naming != 0 {
		t.Errorf("%s, %d rows of agent_tokens name %s in their scopes column; want none, since a grant is a row of explicit_scope_grants",
			when, naming, model.ScopeForceStart)
	}
}

// forceStartGrantsPage is GET /api/v2/force-start-grants' answer as the row reads it: the list
// envelope, and each grant's holder, giver and time.
type forceStartGrantsPage struct {
	Items  []forceStartListedGrant `json:"items"`
	Total  int                     `json:"total"`
	Limit  int                     `json:"limit"`
	Offset int                     `json:"offset"`
}

// forceStartListedGrant is one grant the read lists. Its holder is a person, or a token named by its
// owner and id.
type forceStartListedGrant struct {
	Holder struct {
		Person string                 `json:"person"`
		Token  *forceStartListedToken `json:"token"`
	} `json:"holder"`
	GrantedBy string    `json:"granted_by"`
	GrantedAt time.Time `json:"granted_at"`
}

type forceStartListedToken struct {
	Owner string `json:"owner"`
	ID    string `json:"id"`
}

// requireTheGrantsRead holds GET /api/v2/force-start-grants on process to the list envelope over
// exactly stored. A person who holds no grant reads it, since every signed-in caller may. The row
// decodes the answer and refuses every member forceStartGrantsPage does not name, so a member the
// answer gains, such as a token's secret or hash, fails the read. A failure prints the decoder's
// error and never the body.
func requireTheGrantsRead(t *testing.T, process *dispatchProcess, stored []storedForceStartGrant) {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/api/v2/force-start-grants", "", asUser(forceStartRewriteBystander))
	if answer.status != http.StatusOK {
		t.Fatalf("GET /api/v2/force-start-grants: %s, want 200", tokenAnswerShown(answer))
	}
	var page forceStartGrantsPage
	decoder := json.NewDecoder(bytes.NewReader(answer.body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&page); err != nil {
		t.Fatalf("decode GET /api/v2/force-start-grants as items of holder, granted_by and granted_at, with total, limit and offset: %v", err)
	}
	if page.Total != len(stored) || page.Offset != 0 || page.Limit < len(stored) {
		t.Errorf("GET /api/v2/force-start-grants answers total %d, limit %d and offset %d; want total %d, on a first page that holds every grant",
			page.Total, page.Limit, page.Offset, len(stored))
	}
	listed := make([]storedForceStartGrant, 0, len(page.Items))
	for _, item := range page.Items {
		grant := storedForceStartGrant{person: item.Holder.Person, grantedBy: item.GrantedBy, grantedAt: item.GrantedAt}
		if token := item.Holder.Token; token != nil {
			grant.tokenID = token.ID
			if token.Owner != forceStartRewriteOwner {
				t.Errorf("GET /api/v2/force-start-grants names token %s as owned by %q; want %s, who owns every token this row grants",
					token.ID, token.Owner, forceStartRewriteOwner)
			}
		}
		listed = append(listed, grant)
	}
	byHolder := func(a, b storedForceStartGrant) int { return strings.Compare(a.holder(), b.holder()) }
	want := slices.SortedFunc(slices.Values(stored), byHolder)
	slices.SortFunc(listed, byHolder)
	if !slices.EqualFunc(listed, want, sameGrant) {
		t.Errorf("GET /api/v2/force-start-grants lists %v; want the stored grants %v", listed, want)
	}
}
