package oauthstore_test

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestAtStartOnlyAUseThatDispatchHasNotConfirmedIsRefused(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	record := func(session string) int64 {
		t.Helper()
		number, err := s.RecordUse(t.Context(), numberedUse(session, factsIssued))
		if err != nil {
			t.Fatal(err)
		}
		return number
	}
	old := record("startup-old")
	confirmUsePage(t, s, true)
	if err := guardUse(t, s, old, "startup-old"); err != nil {
		t.Fatal(err)
	}
	confirmed := record("startup-confirmed")
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	on := true
	answer := useAnswer(batch, &on)
	answer.OwnNewest, answer.OwnComplete, answer.SealsComplete = 50, false, false
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	unconfirmed := record("startup-unconfirmed")
	for _, c := range []struct {
		session string
		number  int64
		issued  string
	}{{"startup-old", old, oauthwire.IssuedWithYes}, {"startup-confirmed", confirmed, oauthwire.IssuedWithYes}, {"startup-unconfirmed", unconfirmed, ""}} {
		ctx, err := s.BeginTX(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.GuardUse(ctx, c.session, c.number, false)
		if err == nil {
			err = s.Commit(ctx)
		}
		_ = s.Rollback(ctx)
		if c.issued == "" && !errors.Is(err, oauthstore.ErrUseUnconfirmed) || c.issued != "" && err != nil {
			t.Fatalf("the use of %s while the broker starts: %v, want it issued as %q", c.session, err, c.issued)
		}
		var issued string
		if err := pool.QueryRow(t.Context(), `select coalesce(max(kind),'') from oauth_token_facts where session=$1 and kind like 'issued%'`, c.session).Scan(&issued); err != nil || issued != c.issued {
			t.Fatalf("%s was issued as %q, %v; want %q", c.session, issued, err, c.issued)
		}
	}
}

func TestDuringAReplayARenewalAddsNoRowAndAnEarlierTimeAddsOne(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	use := numberedUse("replay-renewal", factsIssued)
	number, err := s.RecordUse(t.Context(), use)
	if err != nil {
		t.Fatal(err)
	}
	confirmUsePage(t, s, true)
	if err := guardUse(t, s, number, use.Session); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update oauth_token_facts_delivery set replay_pending=true,broker_complete=false,own_complete=false`); err != nil {
		t.Fatal(err)
	}
	newest := func() (number int64) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select max(number) from oauth_token_facts`).Scan(&number); err != nil {
			t.Fatal(err)
		}
		return number
	}
	before := newest()
	request := func(at time.Time) string {
		return `{"requestedAt":"` + at.Format(time.RFC3339) + `","session":{"username":"account:example-worker","extra":{"session":"replay-renewal","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME"}}}`
	}
	later, earlier := factsIssued.AddDate(0, 0, 1), factsIssued.AddDate(0, 0, -1)
	use.FirstTokenAt = &later
	if got, err := s.RecordUse(t.Context(), use); err != nil || got != number {
		t.Fatalf("a renewal during the replay has the number %d, want %d, %v", got, number, err)
	}
	if err := guardUse(t, s, number, use.Session); err != nil {
		t.Fatal(err)
	}
	storeToken(t, pool, accessTokens, "renewed", request(later))
	storeToken(t, pool, accessTokens, "older", request(earlier))
	if after := newest(); after != before {
		t.Fatalf("two tokens of an issued use added the row %d after %d", after, before)
	}
	if _, err := pool.Exec(t.Context(), `delete from oauth_access_tokens`); err != nil {
		t.Fatal(err)
	}
	var first time.Time
	if err := pool.QueryRow(t.Context(), `select min(first_token_at) from oauth_token_facts where session='replay-renewal' and kind='use'`).Scan(&first); err != nil || !first.Equal(earlier) || newest() == before {
		t.Fatalf("after the deletion of a token from %s the record begins at %s, %v", earlier, first, err)
	}
	if err := guardUse(t, s, newest(), use.Session); err != nil {
		t.Fatalf("a credential of the use with the earlier time: %v", err)
	}
}

func TestWithTheRulesOffAUseIsIssuedWhileDispatchStillReceivesTheRecord(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	for i := range 501 {
		if _, err := s.RecordUse(t.Context(), numberedUse("takeover-"+strconv.Itoa(i), factsIssued)); err != nil {
			t.Fatal(err)
		}
	}
	batch, err := s.UseBatch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	off := false
	answer := useAnswer(batch, &off)
	answer.SessionsToSeal = []string{"during-takeover"}
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	number, err := s.RecordUse(t.Context(), numberedUse("during-takeover", factsIssued))
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := s.BeginTX(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Rollback(ctx)
	if admission, err := s.GuardUse(ctx, "during-takeover", number, false); err != nil || !admission.Sealed || admission.Known {
		t.Fatalf("a new use of a sealed session during the first takeover: %+v, %v; want it issued", admission, err)
	}
}

func TestOldBuildIssuanceIsFallbackEvidenceAndCanCoverOnlyAfterConfirmation(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	storeToken(t, pool, accessTokens, "old-build-issued", `{"requestedAt":"2026-12-01T09:00:00Z","session":{"username":"account:old","extra":{"session":"old-build","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME"}}}`)
	var kinds []string
	rows, err := pool.Query(t.Context(), `select kind from oauth_token_facts order by number`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	rows.Close()
	if err := rows.Err(); err != nil || !slices.Equal(kinds, []string{oauthwire.UseRecord, oauthwire.IssuedWithoutYes}) {
		t.Fatalf("old-build provenance=%v %v", kinds, err)
	}
	narrow := numberedUse("old-build", factsIssued)
	number, err := s.RecordUse(t.Context(), narrow)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.ReadUseAdmission(t.Context(), narrow.Session, number)
	if err != nil || a.Known {
		t.Fatalf("unconfirmed fallback covered=%+v %v", a, err)
	}
	confirmUsePage(t, s, true)
	principal := "account:paired"
	narrow.Principal = &principal
	number, err = s.RecordUse(t.Context(), narrow)
	if err != nil {
		t.Fatal(err)
	}
	if err := guardUse(t, s, number, narrow.Session); err != nil {
		t.Fatal(err)
	}
	var refs []int64
	if err := pool.QueryRow(t.Context(), `select array(select jsonb_array_elements_text(payload->'covered_by')::bigint) from oauth_token_facts where kind='issued_with_coverage'`).Scan(&refs); err != nil || len(refs) == 0 {
		t.Fatalf("fallback coverage=%v %v", refs, err)
	}
}
