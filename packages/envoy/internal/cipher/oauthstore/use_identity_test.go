package oauthstore_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func usesAndIssuances(t *testing.T, pool *pgxpool.Pool) (uses, issuances int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select count(*) filter(where kind='use'),count(*) filter(where kind like 'issued%') from oauth_token_facts`).Scan(&uses, &issuances); err != nil {
		t.Fatal(err)
	}
	return uses, issuances
}

func TestOneIssuanceHoldsForEachUseOfItsIdentity(t *testing.T) {
	t.Parallel()
	for _, confirmed := range []bool{false, true} {
		t.Run("confirmed "+strconv.FormatBool(confirmed), func(t *testing.T) {
			t.Parallel()
			s, pool := newStore(t)
			use := numberedUse("one-identity", factsIssued)
			first, err := s.RecordUse(t.Context(), use)
			if err != nil {
				t.Fatal(err)
			}
			if confirmed {
				confirmUsePage(t, s, false)
			}
			if err := guardUse(t, s, first, use.Session); err != nil {
				t.Fatal(err)
			}
			hourBefore, dayBefore := factsIssued.Add(-time.Hour), factsIssued.AddDate(0, 0, -1)
			use.FirstTokenAt = &hourBefore
			second, err := s.RecordUse(t.Context(), use)
			if err != nil || second <= first {
				t.Fatalf("the use with an earlier time has the number %d after %d, %v", second, first, err)
			}
			if err := guardUse(t, s, second, use.Session); err != nil {
				t.Fatal(err)
			}
			if uses, issuances := usesAndIssuances(t, pool); uses != 2 || issuances != 1 {
				t.Errorf("after a credential of the use with an earlier time there are %d uses and %d issuances, want 2 and 1", uses, issuances)
			}
			storeToken(t, pool, accessTokens, "oldest", `{"requestedAt":"`+dayBefore.Format(time.RFC3339)+`","session":{"username":"account:example-worker","extra":{"session":"one-identity","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME"}}}`)
			if uses, issuances := usesAndIssuances(t, pool); uses != 2 || issuances != 1 {
				t.Errorf("after the insertion of an older token there are %d uses and %d issuances, want 2 and 1", uses, issuances)
			}
			if _, err := pool.Exec(t.Context(), `delete from oauth_access_tokens where signature='oldest'`); err != nil {
				t.Fatal(err)
			}
			if uses, issuances := usesAndIssuances(t, pool); uses != 3 || issuances != 1 {
				t.Errorf("after the deletion of an older token there are %d uses and %d issuances, want 3 and 1", uses, issuances)
			}
		})
	}
}
