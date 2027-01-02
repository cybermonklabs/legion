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

func factsOf(t *testing.T, pool *pgxpool.Pool, session string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select jsonb_build_array(person, service, held_for, project_scope, projects, first_token_at at time zone 'UTC')::text
		from oauth_token_facts where session = $1 order by 1`, session)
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
			if facts := factsOf(t, pool, session); len(facts) != 0 {
				t.Fatalf("issuing the token wrote the facts %q, want none", facts)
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
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts`).Scan(&kept); err != nil || kept != len(tokenDeletions()) {
		t.Errorf("%d facts are left after a later sweep (%v), want %d: nothing removes one", kept, err, len(tokenDeletions()))
	}
}

func TestADeletionThatCannotKeepATokensFactsFails(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	plantFactsFailure(t, pool)
	for i, c := range tokenDeletions() {
		t.Run(c.name, func(t *testing.T) {
			session, credential := fmt.Sprintf("session-%d", i), newCredential(t, pool)
			issueToken(t, ctx, s, pool, c.table, session, factsIssued, deletionClaims(session, credential))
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
		})
	}
}

// holdFactsLock takes the lock under which a token's facts are written, as a sweep of many tokens holds it, until the
// test ends.
func holdFactsLock(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	holder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended('oauth token facts', 0))`); err != nil {
		t.Fatalf("hold the lock of the facts: %v", err)
	}
}

func TestAPathIsWrittenWhileTheFactsAreLocked(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, testwait.Context(t))
	requests := map[string]*oauth2.Request{}
	for _, table := range []string{accessTokens, narrowedTokens} {
		scope := oauthwire.Scope
		if table == narrowedTokens {
			scope = oauthwire.ScopeRead
		}
		requests[table] = claimsRequest(t, s, table, scope, oauthwire.Claims{Person: "ada@example.com", Projects: []string{"ACME"}})
		if err := s.CreateAccessTokenSession(ctx, table, requests[table]); err != nil {
			t.Fatalf("issue the token in %s: %v", table, err)
		}
	}
	holdFactsLock(t, pool)
	for _, table := range []string{accessTokens, narrowedTokens} {
		t.Run(table, func(t *testing.T) {
			session := requests[table].Session.(*oauthstore.ExchangeSession)
			claims, err := session.Claims()
			if err != nil {
				t.Fatal(err)
			}
			claims.Path, claims.PathProblem, claims.Programs = "native", "try_again", []string{"legacy", "native"}
			session.SetClaims(claims)
			written := make(chan error, 1)
			go func() { written <- s.SetAccessTokenClaims(ctx, table, requests[table]) }()
			if err := testwait.Receive(t, "the write of the path", written); err != nil {
				t.Fatalf("write the path: %v", err)
			}
			if _, stored := tokenRow(t, ctx, pool, table, table); stored["envoy_path"] != "native" {
				t.Errorf("the token's claims are %v, want the path native in them", stored)
			}
			err = inTransaction(t, pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local lock_timeout = '50ms'`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `update `+table+` set request = jsonb_set(request, '{session,extra,projects}', '"GAMMA"') where signature = $1`, table)
				return err
			})
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != "55P03" {
				t.Errorf("a change of the projects answered %v, want it to wait for the lock of the facts", err)
			}
		})
	}
}

func TestAChangeOfEachFactKeepsTheFactsItReplaces(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	const (
		before = `{"requestedAt":"2026-12-01T09:00:00Z","session":{"extra":{"session":%q,"person":"","service":"example-service","held_for":"ada@example.com","project_scope":"named","projects":"ACME BETA"}}}`
		bare   = `{"session":{"extra":{"session":%q}}}`
	)
	bareFacts := `[null, null, null, null, null, "-infinity"]`
	for i, c := range []struct{ name, stored, change, want string }{
		{"the time of the request", before, `jsonb_set(request, '{requestedAt}', '"2026-12-02T09:00:00Z"')`, deletionFacts},
		{"no time of the request", before, `request - 'requestedAt'`, deletionFacts},
		{"a first time of the request", bare, `jsonb_set(request, '{requestedAt}', '"2026-12-02T09:00:00Z"')`, bareFacts},
		{"the session", before, `jsonb_set(request, '{session,extra,session}', '"another-session"')`, deletionFacts},
		{"no session", before, `request #- '{session,extra,session}'`, deletionFacts},
		{"the person", before, `jsonb_set(request, '{session,extra,person}', '"grace@example.com"')`, deletionFacts},
		{"no person", before, `request #- '{session,extra,person}'`, deletionFacts},
		{"a first person", bare, `jsonb_set(request, '{session,extra,person}', '""')`, bareFacts},
		{"the service", before, `jsonb_set(request, '{session,extra,service}', '"another-service"')`, deletionFacts},
		{"no service", before, `request #- '{session,extra,service}'`, deletionFacts},
		{"a first service", bare, `jsonb_set(request, '{session,extra,service}', '""')`, bareFacts},
		{"the holder", before, `jsonb_set(request, '{session,extra,held_for}', '"grace@example.com"')`, deletionFacts},
		{"no holder", before, `request #- '{session,extra,held_for}'`, deletionFacts},
		{"a first holder", bare, `jsonb_set(request, '{session,extra,held_for}', '""')`, bareFacts},
		{"what the projects mean", before, `jsonb_set(request, '{session,extra,project_scope}', '"none"')`, deletionFacts},
		{"no word for what the projects mean", before, `request #- '{session,extra,project_scope}'`, deletionFacts},
		{"a first word for what the projects mean", bare, `jsonb_set(request, '{session,extra,project_scope}', '"none"')`, bareFacts},
		{"the projects", before, `jsonb_set(request, '{session,extra,projects}', '"GAMMA"')`, deletionFacts},
		{"no projects", before, `request #- '{session,extra,projects}'`, deletionFacts},
		{"a first list of projects", bare, `jsonb_set(request, '{session,extra,projects}', '""')`, bareFacts},
		{"the path, its problem and the programs", before, `jsonb_set(request, '{session,extra}', (request #> '{session,extra}')
			|| '{"envoy_path":"native","envoy_path_problem":"try_again","envoy_paths":"legacy native"}')`, ""},
		{"the same request", before, `request`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, table := range []string{accessTokens, narrowedTokens} {
				session := fmt.Sprintf("changed-%d-in-%s", i, table)
				storeToken(t, pool, table, session, fmt.Sprintf(c.stored, session))
				if _, err := pool.Exec(t.Context(), `update `+table+` set active = false where signature = $1`, session); err != nil {
					t.Fatal(err)
				}
				if facts := factsOf(t, pool, session); len(facts) != 0 {
					t.Errorf("ending the token in %s wrote the facts %q, want none while its row holds them", table, facts)
				}
				if _, err := pool.Exec(t.Context(), `update `+table+` set request = `+c.change+` where signature = $1`, session); err != nil {
					t.Fatal(err)
				}
				var want []string
				if c.want != "" {
					want = []string{c.want}
				}
				if facts := factsOf(t, pool, session); !slices.Equal(facts, want) {
					t.Errorf("the change in %s kept %q, want %q", table, facts, want)
				}
			}
		})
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
		`["ada@example.com", "", null, "none", [], "2026-12-07T09:00:00"]`,
		`["ada@example.com", "", null, "person", [], "2026-12-07T09:00:00"]`,
		`[null, null, "ada@example.com", null, null, "2026-12-07T09:00:00"]`,
		`[null, null, null, null, null, "2026-12-06T09:00:00"]`,
		`["ada@example.com", "", null, "named", ["ACME"], "2026-12-07T09:00:00"]`,
		`["grace@example.com", "", null, "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", "example-service", null, "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", null, null, "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", "", "ada@example.com", "named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
		`["ada@example.com", "", null, "read-named", ["ACME", "BETA"], "2026-12-07T09:00:00"]`,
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
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts`).Scan(&sessions); err != nil || sessions != 4 {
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
		if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where session = $1 and person = $2 and service = $3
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
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts`).Scan(&kept); err != nil || kept != sessions {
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
	if err := tx.QueryRow(t.Context(), `select count(*) from oauth_token_facts where session = 'by-another-role'`).Scan(&kept); err != nil || kept != 1 {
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
