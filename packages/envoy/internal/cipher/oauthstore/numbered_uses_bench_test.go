package oauthstore_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var storedUses = []int{1_000, 10_000, 100_000}

func seedStoredUses(b *testing.B, pool *pgxpool.Pool, stored int) {
	b.Helper()
	beforeTokenFacts(b, pool)
	applyTokenFacts(b, pool)
	for _, statement := range []string{
		`insert into oauth_access_tokens (signature, request_id, request, expires_at)
			select 'live-' || i, 'live-' || i, jsonb_build_object('requestedAt', '2026-12-01T09:00:00Z', 'session', jsonb_build_object(
				'username', 'account:example-worker', 'extra', jsonb_build_object('session', 'live-' || i, 'person', 'ada@example.com',
				'service', '', 'project_scope', 'named', 'projects', 'ACME BETA'))), now() + interval '1 hour'
			from generate_series(1, $1::int) i`,
		`insert into oauth_token_facts (facts_sha256, session, person, service, project_scope, projects, first_token_at)
			select sha256(convert_to('ended-' || i, 'UTF8')), 'ended-' || i, 'ada@example.com', '', 'named', array['ACME', 'BETA'], '2026-12-01T09:00:00Z'::timestamptz
			from generate_series(1, $1::int) i`,
	} {
		if _, err := pool.Exec(b.Context(), statement, stored); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkNumberedUsesMigration times migration 0078 on a broker database that holds as many live
// tokens as its name says, and as many kept facts of ended ones. It leaves their uses for NumberUses. Run
// it with -benchtime 1x: each iteration makes a database.
func BenchmarkNumberedUsesMigration(b *testing.B) {
	for _, stored := range storedUses {
		b.Run(fmt.Sprintf("stored=%d", stored), func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				_, pool := newStore(b)
				seedStoredUses(b, pool, stored)
				b.StartTimer()
				if err := applyNumberedUses(b, pool); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkIssuingATokenOverTheRecord times what issuing one token costs the database after migration
// 0078, where Dispatch has never said that its row rules are on. "unrecorded" issues without the row that
// the insert leaves for NumberUses, and "recorded" with it. Run it with -benchtime 200x.
func BenchmarkIssuingATokenOverTheRecord(b *testing.B) {
	for _, stored := range storedUses {
		s, pool := newStore(b)
		seedStoredUses(b, pool, stored)
		if err := applyNumberedUses(b, pool); err != nil {
			b.Fatal(err)
		}
		ctx := pinIssuer(b, s, b.Context())
		issued := 0
		for _, c := range []struct{ name, trigger string }{{"unrecorded", "disable"}, {"recorded", "enable"}} {
			b.Run(fmt.Sprintf("stored=%d/%s", stored, c.name), func(b *testing.B) {
				if _, err := pool.Exec(b.Context(), `alter table oauth_access_tokens `+c.trigger+` trigger oauth_access_tokens_unnumbered_use`); err != nil {
					b.Fatal(err)
				}
				for b.Loop() {
					issued++
					issueOverTheRecord(b, ctx, s, fmt.Sprintf("issued-%d", issued))
				}
			})
		}
	}
}

func issueOverTheRecord(b *testing.B, ctx context.Context, s *oauthstore.Store, name string) {
	b.Helper()
	must := func(err error) {
		b.Helper()
		if err != nil {
			b.Fatal(err)
		}
	}
	request := exchangeRequest(b, s, name)
	held := request.Session.(*oauthstore.ExchangeSession)
	held.Extra = map[string]any{}
	held.SetClaims(oauthwire.Claims{Session: name, Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"ACME"}})
	_, err := s.SessionUsesEffectiveOn(ctx)
	must(err)
	tx, err := s.BeginTX(ctx)
	must(err)
	defer s.Rollback(tx)
	must(s.CreateAccessTokenSession(tx, name, request))
	off, err := s.HoldRulesOff(tx)
	must(err)
	if !off {
		b.Fatal("the row rules are on, so the token needs its number first")
	}
	must(s.Commit(tx))
}
