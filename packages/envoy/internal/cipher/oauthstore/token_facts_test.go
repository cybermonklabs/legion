package oauthstore_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

var factsIssued = time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)

const (
	accessTokens   = "oauth_access_tokens"
	narrowedTokens = "oauth_narrowed_access_tokens"
)

func issueToken(t *testing.T, ctx context.Context, s *oauthstore.Store, pool *pgxpool.Pool, table, signature string, issued time.Time, claims oauthwire.Claims) {
	t.Helper()
	request := exchangeRequest(t, s, signature)
	request.RequestedAt = issued
	session := request.Session.(*oauthstore.ExchangeSession)
	session.Extra = map[string]any{}
	session.SetClaims(claims)
	if table == narrowedTokens {
		request.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
		request.GrantScope(oauthwire.ScopeRead)
	}
	if err := s.CreateAccessTokenSession(ctx, signature, request); err != nil {
		t.Fatalf("issue %s: %v", signature, err)
	}
	var stored int
	if err := pool.QueryRow(ctx, `select count(*) from `+table+` where signature = $1`, signature).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("%s holds %d rows of %s (%v), want 1", table, stored, signature, err)
	}
}

func storeToken(t *testing.T, pool *pgxpool.Pool, table, signature, request string) {
	t.Helper()
	columns, values := "", ""
	if table == narrowedTokens {
		columns, values = ", jwk_thumbprint", ", 'key'"
	}
	if _, err := pool.Exec(t.Context(), `insert into `+table+` (signature, request_id, request, expires_at`+columns+`)
		values ($1, $1, $2, now() - interval '1 second'`+values+`)`, signature, request); err != nil {
		t.Fatalf("store %s: %v", signature, err)
	}
}

func numberUses(t *testing.T, s *oauthstore.Store) {
	t.Helper()
	if _, err := s.NumberUses(t.Context()); err != nil {
		t.Fatalf("number the uses: %v", err)
	}
}

func factsOf(t *testing.T, pool *pgxpool.Pool, session string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select jsonb_build_array(person, service, held_for, project_scope, projects, first_token_at at time zone 'UTC')::text
		from oauth_token_facts where session = $1 and kind = 'use' order by 1`, session)
	if err != nil {
		t.Fatalf("read the facts of %s: %v", session, err)
	}
	facts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the facts of %s: %v", session, err)
	}
	return facts
}

func inTransaction(t *testing.T, pool *pgxpool.Pool, work func(tx pgx.Tx) error) error {
	t.Helper()
	return pgx.BeginFunc(t.Context(), pool, work)
}

func plantFactsFailure(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `alter table oauth_token_facts add constraint planted check (false) not valid`); err != nil {
		t.Fatalf("plant the failure: %v", err)
	}
}

func isPlantedFailure(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.ConstraintName == "planted"
}

type tokenDeletion struct {
	name, table string
	remove      func(t *testing.T, s *oauthstore.Store, pool *pgxpool.Pool, signature, credential string) error
}

func tokenDeletions() []tokenDeletion {
	sweep := func(table string) func(*testing.T, *oauthstore.Store, *pgxpool.Pool, string, string) error {
		return func(t *testing.T, s *oauthstore.Store, pool *pgxpool.Pool, signature, _ string) error {
			if _, err := pool.Exec(t.Context(), `update `+table+` set expires_at = now() - interval '1 second' where signature = $1`, signature); err != nil {
				t.Fatalf("expire %s: %v", signature, err)
			}
			return s.Sweep(t.Context())
		}
	}
	bySignature := func(t *testing.T, s *oauthstore.Store, _ *pgxpool.Pool, signature, _ string) error {
		return s.DeleteAccessTokenSession(t.Context(), signature)
	}
	return []tokenDeletion{
		{"the sweep of an access token", accessTokens, sweep(accessTokens)},
		{"the sweep of a narrowed token", narrowedTokens, sweep(narrowedTokens)},
		{"an access token by its signature", accessTokens, bySignature},
		{"a narrowed token by its signature", narrowedTokens, bySignature},
		{"the tokens of a retired login", accessTokens, func(t *testing.T, _ *oauthstore.Store, pool *pgxpool.Pool, _, credential string) error {
			return inTransaction(t, pool, func(tx pgx.Tx) error { return oauthstore.DeleteCredentialTokens(t.Context(), tx, credential) })
		}},
		{"the cascade of a deleted login", narrowedTokens, func(t *testing.T, _ *oauthstore.Store, pool *pgxpool.Pool, _, credential string) error {
			_, err := pool.Exec(t.Context(), `delete from launcher_credentials where id = $1`, credential)
			return err
		}},
	}
}

func deletionClaims(session, credential string) oauthwire.Claims {
	return oauthwire.Claims{Session: session, Service: "example-service", HeldFor: "ada@example.com",
		ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"ACME", "BETA"}, CredentialID: credential}
}

const deletionFacts = `["", "example-service", "ada@example.com", "named", ["ACME", "BETA"], "2026-12-01T09:00:00"]`

func TestEveryDeletionOfATokenKeepsItsFacts(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	for i, c := range tokenDeletions() {
		t.Run(c.name, func(t *testing.T) {
			session, credential := fmt.Sprintf("session-%d", i), newCredential(t, pool)
			issueToken(t, ctx, s, pool, c.table, session, factsIssued, deletionClaims(session, credential))
			numberUses(t, s)
			if facts := factsOf(t, pool, session); !slices.Equal(facts, []string{deletionFacts}) {
				t.Fatalf("issuance did not commit the complete facts: %q", facts)
			}
			if err := c.remove(t, s, pool, session, credential); err != nil {
				t.Fatalf("delete the token: %v", err)
			}
			var left int
			if err := pool.QueryRow(t.Context(), `select count(*) from `+c.table+` where signature = $1`, session).Scan(&left); err != nil || left != 0 {
				t.Fatalf("%d rows of the token are left (%v), want 0", left, err)
			}
			if facts := factsOf(t, pool, session); !slices.Equal(facts, []string{deletionFacts}) {
				t.Errorf("the facts kept are %q, want %q", facts, deletionFacts)
			}
		})
	}
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatalf("a later sweep: %v", err)
	}
	var kept int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where kind = 'use'`).Scan(&kept); err != nil || kept != len(tokenDeletions()) {
		t.Errorf("%d facts are left after a later sweep (%v), want %d: nothing removes one", kept, err, len(tokenDeletions()))
	}
}

func TestADeletionThatCannotKeepATokensFactsFails(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	for i, c := range tokenDeletions() {
		t.Run(c.name, func(t *testing.T) {
			session, credential := fmt.Sprintf("session-%d", i), newCredential(t, pool)
			if _, err := pool.Exec(t.Context(), `alter table `+c.table+` disable trigger user`); err != nil {
				t.Fatal(err)
			}
			issueToken(t, ctx, s, pool, c.table, session, factsIssued, deletionClaims(session, credential))
			if _, err := pool.Exec(t.Context(), `alter table `+c.table+` enable trigger user`); err != nil {
				t.Fatal(err)
			}
			if facts := factsOf(t, pool, session); len(facts) != 0 {
				t.Fatalf("pre-recording token already has facts: %q", facts)
			}
			plantFactsFailure(t, pool)
			if err := c.remove(t, s, pool, session, credential); !isPlantedFailure(err) {
				t.Errorf("the deletion answered %v, want the planted failure", err)
			}
			var left int
			if err := pool.QueryRow(t.Context(), `select count(*) from `+c.table+` where signature = $1`, session).Scan(&left); err != nil || left != 1 {
				t.Errorf("%d rows of the token are left (%v), want 1: no fact is lost", left, err)
			}
			if _, err := pool.Exec(t.Context(), `update `+c.table+` set expires_at = now() + interval '1 hour' where signature = $1`, session); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `alter table oauth_token_facts drop constraint planted`); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAChangeOfAStoredRequestKeepsTheFactsItReplaces(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	for _, table := range []string{accessTokens, narrowedTokens} {
		session := "changed-in-" + table
		issueToken(t, ctx, s, pool, table, session, factsIssued, deletionClaims(session, ""))
		numberUses(t, s)
		if _, err := pool.Exec(t.Context(), `update `+table+` set active = false where signature = $1`, session); err != nil {
			t.Fatal(err)
		}
		if facts := factsOf(t, pool, session); !slices.Equal(facts, []string{deletionFacts}) {
			t.Errorf("ending the token changed its immutable facts: %q", facts)
		}
		if _, err := pool.Exec(t.Context(), `update `+table+` set request = jsonb_set(request, '{session,extra,projects}', '"GAMMA"') where signature = $1`, session); err != nil {
			t.Fatal(err)
		}
		changed := `["", "example-service", "ada@example.com", "named", ["GAMMA"], "2026-12-01T09:00:00"]`
		want := []string{deletionFacts, changed}
		slices.Sort(want)
		if facts := factsOf(t, pool, session); !slices.Equal(facts, want) {
			t.Errorf("a change in %s kept %q, want both original and replacement %q", table, facts, want)
		}
	}
}

func TestATokenWrittenAgainWithItsFactsKeepsNoneAndWaitsForNoDeletion(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	config := pool.Config()
	config.ConnConfig.RuntimeParams["lock_timeout"] = "2s"
	impatient, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(impatient.Close)
	for _, table := range []string{accessTokens, narrowedTokens} {
		issueToken(t, ctx, s, pool, table, "again-in-"+table, factsIssued, deletionClaims("again-in-"+table, ""))
	}
	numberUses(t, s)
	deleting, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = deleting.Rollback(context.Background()) })
	if _, err := deleting.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('oauth token facts',0::bigint))`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{accessTokens, narrowedTokens} {
		session := "again-in-" + table
		claims := deletionClaims(session, "")
		claims.Path, claims.Programs = "native", []string{"legacy", "native"}
		request := exchangeRequest(t, s, session)
		request.RequestedAt = factsIssued
		if table == narrowedTokens {
			request.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
		}
		held := request.Session.(*oauthstore.ExchangeSession)
		held.Extra = map[string]any{}
		held.SetClaims(claims)
		if err := oauthstore.New(impatient).SetAccessTokenClaims(ctx, session, request); err != nil {
			t.Fatalf("unrelated metadata waited on facts lock: %v", err)
		}
		if facts := factsOf(t, pool, session); !slices.Equal(facts, []string{deletionFacts}) {
			t.Fatalf("metadata changed immutable evidence: %q", facts)
		}
	}
}

func TestAChangeOfEachFactOfAStoredTokenKeepsTheOldOnes(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	extra := func(claim string) []string { return []string{"session", "extra", claim} }
	paths := [][]string{{"requestedAt"}, {"session", "username"}, extra("session"), extra("person"), extra("service"), extra("held_for"), extra("project_scope"), extra("projects")}
	for i, path := range paths {
		for j, table := range []string{accessTokens, narrowedTokens} {
			session := fmt.Sprintf("changed-%d-%d", i, j)
			stored := fmt.Sprintf(`{"requestedAt":"2026-12-01T09:00:00Z","session":{"username":"account:worker","extra":{"session":%q,"person":"ada@example.com","service":"example-service","held_for":"grace@example.com","project_scope":"named","projects":"ACME BETA"}}}`, session)
			storeToken(t, pool, table, session, stored)
			numberUses(t, s)
			before := factsOf(t, pool, session)
			if len(before) != 1 {
				t.Fatal(before)
			}
			if _, err := pool.Exec(t.Context(), `update `+table+` set request=jsonb_set(request,$2::text[],'"2026-12-02T09:00:00Z"') where signature=$1`, session, path); err != nil {
				t.Fatal(err)
			}
			after := factsOf(t, pool, session)
			if !slices.Contains(after, before[0]) {
				t.Fatalf("change %v lost original fact %s in %q", path, before[0], after)
			}
			var oldNumber int64
			if err := pool.QueryRow(t.Context(), `select min(number) from oauth_token_facts where session=$1`, session).Scan(&oldNumber); err != nil || oldNumber <= 0 {
				t.Fatalf("original number missing: %d %v", oldNumber, err)
			}
		}
	}
}

func TestChangedTokenRollbackLeavesNoNewUseAndFailedCaptureRollsBack(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	storeToken(t, pool, accessTokens, "rollback", `{"session":{"extra":{"session":"rollback","person":"ada@example.com"}}}`)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `update oauth_access_tokens set request=jsonb_set(request,'{session,extra,person}','"grace@example.com"') where signature='rollback'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	plantFactsFailure(t, pool)
	if _, err := pool.Exec(t.Context(), `update oauth_access_tokens set request=jsonb_set(request,'{session,extra,person}','"grace@example.com"') where signature='rollback'`); !isPlantedFailure(err) {
		t.Fatalf("changed capture failure=%v", err)
	}
	var person string
	if err := pool.QueryRow(t.Context(), `select request#>>'{session,extra,person}' from oauth_access_tokens where signature='rollback'`).Scan(&person); err != nil || person != "ada@example.com" {
		t.Fatalf("failed capture committed person=%q %v", person, err)
	}
}

func TestTheFactsHoldOneRowForEachDistinctSet(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	const session, otherSession = "one-session", "other-session"
	request := func(day int, extra string) string {
		return fmt.Sprintf(`{"requestedAt":"2026-12-%02dT09:00:00Z","session":{"extra":{"session":%q%s}}}`, day, session, extra)
	}
	for i, extra := range []string{
		request(7, `,"person":"ada@example.com","service":"","project_scope":"named","projects":"ACME BETA"`),
		request(3, `,"person":"ada@example.com","service":"","project_scope":"named","projects":"BETA ACME"`),
		request(5, `,"person":"ada@example.com","service":"","project_scope":"named","projects":"BETA ACME BETA"`),
		request(7, `,"person":"ada@example.com","service":"","project_scope":"person","projects":""`),
		request(7, `,"person":"ada@example.com","service":"","project_scope":"none","projects":""`),
		request(7, ``),
		request(6, ``),
		request(7, `,"held_for":"ada@example.com"`),
		request(7, `,"person":"ada@example.com","service":"","project_scope":"named","projects":"ACME"`),
		request(7, `,"person":"grace@example.com","service":"","project_scope":"named","projects":"ACME BETA"`),
		request(7, `,"person":"ada@example.com","service":"example-service","project_scope":"named","projects":"ACME BETA"`),
		request(7, `,"person":"ada@example.com","project_scope":"named","projects":"ACME BETA"`),
		request(7, `,"person":"ada@example.com","service":"","held_for":"ada@example.com","project_scope":"named","projects":"ACME BETA"`),
		request(7, `,"person":"ada@example.com","service":"","project_scope":"read-named","projects":"ACME BETA"`),
		request(7, `,"person":"ada@example.com","service":"","project_scope":"none"`),
		strings.Replace(request(7, `,"person":"ada@example.com","service":"","project_scope":"named","projects":"ACME BETA"`), session, otherSession, 1),
	} {
		table := []string{accessTokens, narrowedTokens}[i%2]
		signature := fmt.Sprintf("token-%d", i)
		storeToken(t, pool, table, signature, extra)
		if _, err := pool.Exec(t.Context(), `delete from `+table+` where signature = $1`, signature); err != nil {
			t.Fatalf("delete %s: %v", signature, err)
		}
	}
	want := []string{
		`["ada@example.com", "", null, "named", ["ACME", "BETA"], "2026-12-03T09:00:00"]`,
		`["ada@example.com", "", null, "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", "", null, "person", [], "2026-12-07T09:00:00"]`,
		`[null, null, "ada@example.com", null, null, "2026-12-07T09:00:00"]`,
		`[null, null, null, null, null, "2026-12-06T09:00:00"]`,
		`[null, null, null, null, null, "2026-12-07T09:00:00"]`,
		`["ada@example.com", "", null, "named", ["ACME"], "2026-12-07T09:00:00"]`,
		`["grace@example.com", "", null, "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", "example-service", null, "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", null, null, "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", "", "ada@example.com", "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", "", null, "none", null, "2026-12-07T09:00:00"]`,
	}
	got := factsOf(t, pool, session)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the facts are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if facts := factsOf(t, pool, otherSession); !slices.Equal(facts, []string{`["ada@example.com", "", null, "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`}) {
		t.Errorf("the facts of the other session are %q, want its one token's", facts)
	}
}

func TestNoStoredRequestStopsTheSweep(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	for _, c := range []struct{ session, request, facts string }{
		{"", `{}`, ""},
		{"", `{"session":{"extra":{"session":"","person":"ada@example.com"}}}`, ""},
		{"", `{"session":{"extra":{"session":null}}}`, ""},
		{"before-the-list", `{"requestedAt":"2026-12-01T09:00:00Z","session":{"extra":{"session":"before-the-list","person":"ada@example.com","service":"","project":"ACME"}}}`,
			`["ada@example.com", "", null, null, null, "2026-12-01T09:00:00"]`},
		{"no-time", `{"session":{"extra":{"session":"no-time"}}}`, `[null, null, null, null, null, "-infinity"]`},
		{"no-such-time", `{"requestedAt":"2026-02-31T09:00:00Z","session":{"extra":{"session":"no-such-time"}}}`, `[null, null, null, null, null, "-infinity"]`},
		{"other-types", `{"requestedAt":7,"session":{"extra":{"session":"other-types","person":7,"service":{"a":1},"project_scope":true,"projects":null}}}`,
			`["7", "{\"a\": 1}", null, "true", null, "-infinity"]`},
	} {
		for _, table := range []string{accessTokens, narrowedTokens} {
			storeToken(t, pool, table, "odd", c.request)
			if err := s.Sweep(t.Context()); err != nil {
				t.Fatalf("sweep %s from %s: %v", c.request, table, err)
			}
			var left, kept int
			if err := pool.QueryRow(t.Context(), `select (select count(*) from `+table+`), (select count(*) from oauth_token_facts where session = '')`).Scan(&left, &kept); err != nil || left != 0 || kept != 0 {
				t.Fatalf("after the sweep of %s from %s, %d tokens and %d facts of no session are left (%v), want 0 and 0", c.request, table, left, kept, err)
			}
		}
		if c.session == "" {
			continue
		}
		if facts := factsOf(t, pool, c.session); !slices.Equal(facts, []string{c.facts}) {
			t.Errorf("%s left the facts %q, want %q", c.request, facts, c.facts)
		}
	}
	var sessions int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where kind = 'use'`).Scan(&sessions); err != nil || sessions != 4 {
		t.Errorf("%d facts are kept (%v), want 4: a token of no session leaves none", sessions, err)
	}
}

func incompressible(t *testing.T, length int) string {
	t.Helper()
	random := make([]byte, length)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(random)[:length]
}

func TestATokenOfAnySizeIsIssuedAndLeavesItsFacts(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	projects := make([]string, oauthwire.MaxProjects)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%09d", i)
	}
	for _, table := range []string{accessTokens, narrowedTokens} {
		claims := oauthwire.Claims{Session: incompressible(t, 4000), Person: incompressible(t, 1500), Service: incompressible(t, 4000),
			HeldFor: incompressible(t, 4000), ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects}
		other := claims
		other.HeldFor = claims.HeldFor[:len(claims.HeldFor)-1]
		for signature, issued := range map[string]oauthwire.Claims{"wide": claims, "wide-too": other} {
			issueToken(t, ctx, s, pool, table, signature, factsIssued, issued)
			if err := s.DeleteAccessTokenSession(t.Context(), signature); err != nil {
				t.Fatalf("delete %s from %s: %v", signature, table, err)
			}
		}
		var kept int
		if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where kind = 'use' and session = $1 and person = $2 and service = $3
			and held_for in ($4, $5) and projects = $6`, claims.Session, claims.Person, claims.Service, claims.HeldFor, other.HeldFor, projects).Scan(&kept); err != nil || kept != 2 {
			t.Errorf("%d facts of the two tokens of %s are kept whole (%v), want 2", kept, table, err)
		}
	}
}

func TestTransactionsThatKeepTheSameFactsInOppositeOrderBothCommit(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	const sessions = 300
	for _, owner := range []string{"rising", "falling"} {
		if _, err := pool.Exec(t.Context(), `insert into oauth_access_tokens (signature, request_id, request, expires_at)
			select $1 || '-' || i, 'r', jsonb_build_object('requestedAt', '2026-12-01T09:00:00Z', 'session', jsonb_build_object('extra', jsonb_build_object('session', 'shared-' || i))), now()
			from generate_series(1, $2::int) i`, owner, sessions); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	start := make(chan struct{})
	deletes := func(owner string, order string) <-chan error {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), fmt.Sprintf(`do $$ declare i int; begin
			for i in select n from generate_series(1, %d) n order by n %s loop
				delete from oauth_access_tokens where signature = '%s-' || i;
			end loop; end $$`, sessions, order, owner)); err != nil {
			t.Fatalf("delete the tokens of %s: %v", owner, err)
		}
		done := make(chan error, 1)
		go func() {
			<-start
			done <- tx.Commit(t.Context())
		}()
		return done
	}
	rising, falling := deletes("rising", "asc"), deletes("falling", "desc")
	close(start)
	for name, done := range map[string]<-chan error{"rising": rising, "falling": falling} {
		if err := testwait.Receive(t, "the commit of "+name, done); err != nil {
			t.Errorf("the commit of %s answered %v, want both to commit", name, err)
		}
	}
	var kept int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where kind = 'use'`).Scan(&kept); err != nil || kept != sessions {
		t.Errorf("%d facts are kept (%v), want %d", kept, err, sessions)
	}
}

func TestNoFunctionOfTheBrokersSchemaRunsWhileFactsAreKept(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	storeToken(t, pool, accessTokens, "beside-a-planted-function", `{"requestedAt":"2026-12-01T09:00:00Z","session":{"extra":{"session":"planted","person":"ada@example.com"}}}`)
	for _, signature := range []string{"hashtextextended(text, integer) returns bigint", "jsonb_build_array(text, text, text, text, text, text[]) returns jsonb"} {
		if _, err := pool.Exec(t.Context(), `create function `+signature+` language plpgsql as $$ begin raise exception 'a planted function ran'; end $$`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(t.Context(), `delete from oauth_access_tokens where signature = 'beside-a-planted-function'`); err != nil {
		t.Fatalf("the deletion beside planted functions: %v", err)
	}
	if facts := factsOf(t, pool, "planted"); len(facts) != 1 {
		t.Errorf("the deletion kept %q, want one fact", facts)
	}
}

func TestARoleThatMayOnlyDeleteTokensKeepsTheirFacts(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	storeToken(t, pool, accessTokens, "by-another-role", `{"requestedAt":"2026-12-01T09:00:00Z","session":{"extra":{"session":"by-another-role"}}}`)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range []string{
		`do $$ begin execute format('create role token_deleter_%s', pg_backend_pid());
			execute format('grant usage on schema %I to token_deleter_%s', current_schema(), pg_backend_pid());
			execute format('grant select, delete on oauth_access_tokens to token_deleter_%s', pg_backend_pid());
			execute format('grant token_deleter_%s to current_user', pg_backend_pid());
			execute format('set local role token_deleter_%s', pg_backend_pid()); end $$`,
		`delete from oauth_access_tokens where signature = 'by-another-role'`,
		`set constraints all immediate`,
	} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var mayRead bool
	if err := tx.QueryRow(t.Context(), `select has_table_privilege('oauth_token_facts', 'insert') or has_table_privilege('oauth_token_facts', 'select')`).Scan(&mayRead); err != nil || mayRead {
		t.Fatalf("the role reaches oauth_token_facts itself = %t (%v), want false, or the test proves nothing", mayRead, err)
	}
	if _, err := tx.Exec(t.Context(), `reset role`); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := tx.QueryRow(t.Context(), `select count(*) from oauth_token_facts where session = 'by-another-role' and kind = 'use'`).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("%d facts are kept (%v), want 1", kept, err)
	}
}

func TestTokensAreNeverTruncated(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	for _, statement := range []string{
		`truncate oauth_access_tokens cascade`,
		`truncate oauth_narrowed_access_tokens`,
		`truncate launcher_credentials cascade`,
	} {
		var refused *pgconn.PgError
		if _, err := pool.Exec(t.Context(), statement); !errors.As(err, &refused) || refused.Code != "23514" {
			t.Errorf("%s answered %v, want it refused with SQLSTATE 23514", statement, err)
		}
	}
}

func TestASessionsLiveTokensAreFoundByAnIndex(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	for _, table := range []string{accessTokens, narrowedTokens} {
		if err := inTransaction(t, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local enable_seqscan = off`); err != nil {
				return err
			}
			rows, err := tx.Query(t.Context(), `explain select t.request from unnest(array['one-session', 'another']) s(name)
				join `+table+` t on t.request #>> '{session,extra,session}' = s.name`)
			if err != nil {
				return err
			}
			plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err == nil && !strings.Contains(strings.Join(plan, "\n"), table+"_session") {
				t.Errorf("the tokens of a session in %s are read by\n%s\nwant the index %s_session", table, strings.Join(plan, "\n"), table)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}
