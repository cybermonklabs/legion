package oauthstore_test

import (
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
	for _, c := range []struct {
		name              string
		confirmed, replay bool
	}{{"unconfirmed", false, false}, {"confirmed", true, false}, {"confirmed, during a replay", true, true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, pool := newStore(t)
			use := numberedUse("one-identity", factsIssued)
			first, err := s.RecordUse(t.Context(), use)
			if err != nil {
				t.Fatal(err)
			}
			if c.confirmed {
				confirmUsePage(t, s, true)
			}
			if err := guardUse(t, s, first, use.Session); err != nil {
				t.Fatal(err)
			}
			if c.replay {
				if _, err := pool.Exec(t.Context(), `update oauth_token_facts_delivery set replay_pending=true,broker_complete=false,own_complete=false`); err != nil {
					t.Fatal(err)
				}
			}
			records := func(at time.Time) int64 {
				t.Helper()
				use.FirstTokenAt = &at
				number, err := s.RecordUse(t.Context(), use)
				if err != nil {
					t.Fatal(err)
				}
				if err := guardUse(t, s, number, use.Session); err != nil {
					t.Fatal(err)
				}
				return number
			}
			stores := func(signature string, at time.Time) {
				t.Helper()
				storeToken(t, pool, accessTokens, signature, `{"requestedAt":"`+at.Format(time.RFC3339)+`","session":{"username":"account:example-worker","extra":{"session":"one-identity","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME"}}}`)
			}
			dayAfter, hourBefore, dayBefore := factsIssued.AddDate(0, 0, 1), factsIssued.Add(-time.Hour), factsIssued.AddDate(0, 0, -1)
			if renewed := records(dayAfter); renewed != first {
				t.Errorf("a renewal has the number %d, want the %d of its use", renewed, first)
			}
			if second := records(hourBefore); second <= first {
				t.Errorf("the use with an earlier time has the number %d after %d", second, first)
			}
			if uses, issuances := usesAndIssuances(t, pool); uses != 2 || issuances != 1 {
				t.Errorf("after a credential of the use with an earlier time there are %d uses and %d issuances, want 2 and 1", uses, issuances)
			}
			stores("newest", dayAfter)
			stores("oldest", dayBefore)
			numberUses(t, s)
			if uses, issuances := usesAndIssuances(t, pool); uses != 2 || issuances != 1 {
				t.Errorf("after the insertion of a newer and an older token there are %d uses and %d issuances, want 2 and 1", uses, issuances)
			}
			if _, err := pool.Exec(t.Context(), `delete from oauth_access_tokens`); err != nil {
				t.Fatal(err)
			}
			if uses, issuances := usesAndIssuances(t, pool); uses != 3 || issuances != 1 {
				t.Errorf("after the deletion of both tokens there are %d uses and %d issuances, want 3 and 1", uses, issuances)
			}
			var begins time.Time
			if err := pool.QueryRow(t.Context(), `select min(first_token_at) from oauth_token_facts where kind='use'`).Scan(&begins); err != nil || !begins.Equal(dayBefore) {
				t.Errorf("after the deletion of a token from %s the record begins at %s, %v", dayBefore, begins, err)
			}
		})
	}
}
