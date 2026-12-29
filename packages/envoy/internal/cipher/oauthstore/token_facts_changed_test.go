package oauthstore_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestATokenWrittenAgainWithItsFactsKeepsNoneAndWaitsForNoDeletion(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	config := pool.Config()
	config.ConnConfig.RuntimeParams["lock_timeout"] = "5s"
	impatient, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(impatient.Close)
	deleting, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = deleting.Rollback(context.Background()) })
	for _, table := range []string{accessTokens, narrowedTokens} {
		issueToken(t, ctx, s, pool, table, "again-in-"+table, factsIssued, deletionClaims("again-in-"+table, ""))
	}
	if _, err := deleting.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('oauth token facts', 0))`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{accessTokens, narrowedTokens} {
		session := "again-in-" + table
		claims := deletionClaims(session, "")
		claims.Path, claims.Programs = "native", []string{"legacy", "native"}
		request := exchangeRequest(t, s, session)
		if table == narrowedTokens {
			request.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
		}
		held := request.Session.(*oauthstore.ExchangeSession)
		held.Extra = map[string]any{}
		held.SetClaims(claims)
		if err := oauthstore.New(impatient).SetAccessTokenClaims(ctx, session, request); err != nil {
			t.Errorf("writing a token of %s again with its mail path, while a deletion holds the facts' lock, answered %v, want no wait for that lock", table, err)
		}
		if facts := factsOf(t, pool, session); len(facts) != 0 {
			t.Errorf("writing a token of %s again with its mail path kept %q, want no fact: its row still holds them", table, facts)
		}
	}
}

func TestAChangeOfEachFactOfAStoredTokenKeepsTheOldOnes(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	const full = `{"requestedAt":"2026-12-01T09:00:00Z","session":{"extra":{"session":%q,"person":"ada@example.com","service":"example-service","held_for":"grace@example.com","project_scope":"named","projects":"ACME BETA"}}}`
	tokens := 0
	extra := func(claim string) []string { return []string{"session", "extra", claim} }
	for _, path := range [][]string{{"requestedAt"}, extra("session"), extra("person"), extra("service"), extra("held_for"), extra("project_scope"), extra("projects")} {
		for _, change := range []struct{ name, stored, change string }{
			{"another value of", `$1::jsonb`, `jsonb_set(request, $2::text[], '"2026-12-02T09:00:00Z"')`},
			{"the loss of", `$1::jsonb`, `request #- $2::text[]`},
			{"a first value of", `$1::jsonb #- $2::text[]`, `jsonb_set(request, $2::text[], '"2026-12-02T09:00:00Z"')`},
		} {
			if slices.Equal(path, extra("session")) && change.name == "a first value of" {
				continue
			}
			for _, table := range []string{accessTokens, narrowedTokens} {
				tokens++
				session := fmt.Sprintf("changed-%d", tokens)
				var stored string
				if err := pool.QueryRow(t.Context(), `select (`+change.stored+`)::text where $2::text[] is not null`, fmt.Sprintf(full, session), path).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				storeToken(t, pool, table, session, stored)
				var want string
				if err := pool.QueryRow(t.Context(), `with extra as (select $1::jsonb #> '{session,extra}' as held)
					select jsonb_build_array(held -> 'person', held -> 'service', held -> 'held_for', held -> 'project_scope',
						case when held ? 'projects' then '["ACME", "BETA"]'::jsonb end,
						coalesce(($1::jsonb ->> 'requestedAt')::timestamptz, '-infinity') at time zone 'UTC')::text from extra`, stored).Scan(&want); err != nil {
					t.Fatal(err)
				}
				if tag, err := pool.Exec(t.Context(), `update `+table+` set request = `+change.change+` where signature = $1 and $2::text[] is not null`, session, path); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("change the token: %v, %d rows", err, tag.RowsAffected())
				}
				if facts := factsOf(t, pool, session); !slices.Equal(facts, []string{want}) {
					t.Errorf("%s %s of a token in %s kept %q, want %s", change.name, path, table, facts, want)
				}
			}
		}
	}
	storeToken(t, pool, accessTokens, "unreadable", `{"requestedAt":"no time","session":{"extra":{"session":"unreadable"}}}`)
	if _, err := pool.Exec(t.Context(), `update oauth_access_tokens set request = jsonb_set(request, '{session,extra,person}', '"ada@example.com"') where signature = 'unreadable'`); err != nil {
		t.Fatal(err)
	}
	if facts := factsOf(t, pool, "unreadable"); !slices.Equal(facts, []string{`[null, null, null, null, null, "-infinity"]`}) {
		t.Errorf("a change of a token whose facts do not read kept %q, want one that knows nothing", facts)
	}
}
