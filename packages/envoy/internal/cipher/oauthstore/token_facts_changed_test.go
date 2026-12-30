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
	config.ConnConfig.RuntimeParams["lock_timeout"] = "2s"
	impatient, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(impatient.Close)
	for _, table := range []string{accessTokens, narrowedTokens} {
		issueToken(t, ctx, s, pool, table, "again-in-"+table, factsIssued, deletionClaims("again-in-"+table, ""))
	}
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
