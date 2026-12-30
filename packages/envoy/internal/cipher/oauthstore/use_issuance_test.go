package oauthstore_test

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestPartialStartupConfirmationCannotIssueNewAuthorityButPriorRenewalSurvives(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	old := numberedUse("startup-old", factsIssued)
	oldNumber, err := s.RecordUse(t.Context(), old)
	if err != nil {
		t.Fatal(err)
	}
	confirmUsePage(t, s, true)
	if err := guardUse(t, s, oldNumber, old.Session); err != nil {
		t.Fatal(err)
	}
	fresh := numberedUse("startup-fresh", factsIssued)
	freshNumber, err := s.RecordUse(t.Context(), fresh)
	if err != nil {
		t.Fatal(err)
	}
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
	for _, c := range []struct {
		session string
		number  int64
		refused bool
	}{{fresh.Session, freshNumber, true}, {old.Session, oldNumber, false}} {
		ctx, err := s.BeginTX(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		err = s.GuardUse(ctx, c.session, c.number, false)
		_ = s.Rollback(ctx)
		if errors.Is(err, oauthstore.ErrUseUnconfirmed) != c.refused || err != nil && !c.refused {
			t.Fatalf("startup guard %s=%v", c.session, err)
		}
	}
	var issued int
	if err := pool.QueryRow(t.Context(), `select count(*) from oauth_token_facts where session=$1 and kind in ('issued_with_yes','issued_with_coverage','issued_without_yes')`, fresh.Session).Scan(&issued); err != nil || issued != 0 {
		t.Fatalf("fresh authority issued=%d %v", issued, err)
	}
}

func TestReplayHoldAllowsExactIssuedRenewalWithoutAllocatingAnyNumber(t *testing.T) {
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
	var before int64
	if err := pool.QueryRow(t.Context(), `select max(number) from oauth_token_facts`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update oauth_token_facts_delivery set replay_pending=true,broker_complete=false,own_complete=false`); err != nil {
		t.Fatal(err)
	}
	earlier := factsIssued.AddDate(0, 0, -1)
	use.FirstTokenAt = &earlier
	if got, err := s.RecordUse(t.Context(), use); err != nil || got != number {
		t.Fatalf("exact replay renewal=%d %v", got, err)
	}
	ctx, err := s.BeginTX(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GuardUse(ctx, use.Session, number, false); err != nil {
		_ = s.Rollback(ctx)
		t.Fatal(err)
	}
	if err := s.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	storeToken(t, pool, accessTokens, "replay-remint", `{"requestedAt":"2026-12-02T09:00:00Z","session":{"username":"account:example-worker","extra":{"session":"replay-renewal","person":"ada@example.com","service":"","project_scope":"named","projects":"ACME"}}}`)
	var after int64
	if err := pool.QueryRow(t.Context(), `select max(number) from oauth_token_facts`).Scan(&after); err != nil || after != before {
		t.Fatalf("renewal allocated over replay: %d -> %d %v", before, after, err)
	}
	projects := []string{"BETA"}
	use.Projects = &projects
	next, err := s.RecordUse(t.Context(), use)
	if err != nil || next <= before {
		t.Fatalf("new replay authority=%d %v", next, err)
	}
}

func TestAPeerStillReceivingPagesDoesNotHoldIssuance(t *testing.T) {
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
	answer.BrokerNewest, answer.BrokerComplete = answer.Confirmed, false
	if err := s.ConfirmUses(t.Context(), batch, answer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordUse(t.Context(), numberedUse("during-takeover", factsIssued)); err != nil {
		t.Fatalf("a use during the takeover=%v, want it recorded", err)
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
