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
// tokens as its name says, and as many kept facts of ended ones. Run it with -benchtime 1x: each
// iteration makes a database.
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
// 0078, where Dispatch has never said that its row rules are on. "unrecorded" issues with the record's
// insert trigger off, "new-use" gives each token a session of its own, and "renewal" issues again for
// one session. Run it with -benchtime 200x.
func BenchmarkIssuingATokenOverTheRecord(b *testing.B) {
	for _, stored := range storedUses {
		s, pool := newStore(b)
		seedStoredUses(b, pool, stored)
		if err := applyNumberedUses(b, pool); err != nil {
			b.Fatal(err)
		}
		ctx := pinIssuer(b, s, b.Context())
		issued := 0
		issue := func(b *testing.B, session string, recorded bool) {
			b.Helper()
			issued++
			if session == "" {
				session = fmt.Sprintf("issued-%d", issued)
			}
			issueOverTheRecord(b, ctx, s, session, fmt.Sprintf("token-%d", issued), recorded)
		}
		b.Run(fmt.Sprintf("stored=%d/unrecorded", stored), func(b *testing.B) {
			setInsertFacts(b, pool, "disable")
			for b.Loop() {
				issue(b, "", false)
			}
		})
		b.Run(fmt.Sprintf("stored=%d/new-use", stored), func(b *testing.B) {
			setInsertFacts(b, pool, "enable")
			for b.Loop() {
				issue(b, "", true)
			}
		})
		b.Run(fmt.Sprintf("stored=%d/renewal", stored), func(b *testing.B) {
			setInsertFacts(b, pool, "enable")
			issue(b, "renewed", true)
			for b.Loop() {
				issue(b, "renewed", true)
			}
		})
	}
}

func setInsertFacts(b *testing.B, pool *pgxpool.Pool, state string) {
	b.Helper()
	if _, err := pool.Exec(b.Context(), `alter table oauth_access_tokens `+state+` trigger oauth_access_tokens_insert_facts`); err != nil {
		b.Fatal(err)
	}
}

func issueOverTheRecord(b *testing.B, ctx context.Context, s *oauthstore.Store, session, signature string, recorded bool) {
	b.Helper()
	must := func(err error) {
		b.Helper()
		if err != nil {
			b.Fatal(err)
		}
	}
	claims := oauthwire.Claims{Session: session, Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{"ACME"}}
	request := exchangeRequest(b, s, signature)
	held := request.Session.(*oauthstore.ExchangeSession)
	held.Extra = map[string]any{}
	held.SetClaims(claims)
	var number int64
	if recorded {
		use := oauthstore.CredentialUse(held.Username, claims)
		at := request.RequestedAt.UTC()
		use.FirstTokenAt = &at
		var err error
		number, err = s.RecordUse(ctx, use)
		must(err)
		_, err = s.ReadUseAdmission(ctx, session, number)
		must(err)
	}
	tx, err := s.BeginTX(ctx)
	must(err)
	defer s.Rollback(tx)
	must(s.CreateAccessTokenSession(tx, signature, request))
	if recorded {
		admission, err := s.ReadUseAdmission(tx, session, number)
		must(err)
		_, err = s.GuardUse(tx, session, number, true)
		must(err)
		if !admission.Known {
			must(s.RecordUseCost(tx, admission, request.RequestedAt))
			must(s.IssueUseCost(tx, number, request.RequestedAt))
		}
	}
	must(s.Commit(tx))
}
