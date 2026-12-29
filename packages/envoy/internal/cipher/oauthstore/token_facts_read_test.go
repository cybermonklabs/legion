package oauthstore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readFacts(t *testing.T, s *oauthstore.Store, sessions ...string) []string {
	t.Helper()
	facts, err := s.TokenFacts(t.Context(), sessions)
	if err != nil {
		t.Fatalf("read the facts of %q: %v", sessions, err)
	}
	return factLines(t, facts)
}

func factLines(t *testing.T, facts []oauthwire.SessionTokenFacts) []string {
	t.Helper()
	lines := make([]string, len(facts))
	for i, of := range facts {
		line, err := json.Marshal(of)
		if err != nil {
			t.Fatal(err)
		}
		lines[i] = string(line)
	}
	return lines
}

func markOld(t *testing.T, pool *pgxpool.Pool, session string, principals ...string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into sessions_before_token_facts (session, principal)
		select $1, principal from unnest($2::text[]) principal union all select $1, null where coalesce(cardinality($2::text[]), 0) = 0`, session, principals); err != nil {
		t.Fatalf("mark %s: %v", session, err)
	}
}

func TestTokenFactsAnswersEverySetOfEachSession(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	issue := func(table, session string, day int, claims oauthwire.Claims) string {
		t.Helper()
		claims.Session = session
		signature := fmt.Sprintf("%s-%d", session, day)
		issueToken(t, ctx, s, pool, table, signature, time.Date(2026, time.December, day, 9, 0, 0, 0, time.UTC), claims)
		return signature
	}
	remove := func(signature string) {
		t.Helper()
		if err := s.DeleteAccessTokenSession(ctx, signature); err != nil {
			t.Fatalf("delete %s: %v", signature, err)
		}
	}
	ada := func(projects ...string) oauthwire.Claims {
		return oauthwire.Claims{Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects}
	}
	raw := func(table, signature, session, rest string) {
		t.Helper()
		storeToken(t, pool, table, signature, fmt.Sprintf(`{%s"session":{"extra":{"session":%q}}}`, rest, session))
	}

	issue(accessTokens, "live", 1, ada("ACME", "BETA"))
	remove(issue(accessTokens, "gone", 1, ada("ACME")))
	remove(issue(narrowedTokens, "both", 2, ada("ACME")))
	issue(accessTokens, "both", 3, ada("BETA"))
	remove(issue(accessTokens, "one-set", 1, ada("ACME", "BETA")))
	issue(accessTokens, "one-set", 2, ada("ACME", "BETA"))
	issue(narrowedTokens, "one-set", 3, ada("ACME", "BETA"))
	issue(accessTokens, "held", 1, oauthwire.Claims{Service: "example-service", HeldFor: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNone, Projects: []string{}})
	ended := issue(accessTokens, "ended", 1, ada("ACME"))
	if _, err := pool.Exec(ctx, `update oauth_access_tokens set active = false, expires_at = now() - interval '1 hour' where signature = $1`, ended); err != nil {
		t.Fatal(err)
	}
	markOld(t, pool, "old", "account:system:serviceaccount:example-ns:second", "account:system:serviceaccount:example-ns:first")
	issue(accessTokens, "old", 1, ada("ACME"))
	markOld(t, pool, "old-and-silent")
	raw(accessTokens, "bare", "bare", `"requestedAt":"2026-12-01T10:00:00+01:00",`)
	for i, rest := range []string{``, `"requestedAt":"no time",`, `"requestedAt":"infinity",`, `"requestedAt":"12026-12-01T09:00:00Z",`} {
		session := fmt.Sprintf("no-time-%d", i)
		raw(accessTokens, session, session, rest)
		if i < 2 {
			raw(narrowedTokens, session, session, `"requestedAt":"2026-12-01T09:00:00Z",`)
		}
	}

	const adasSet = `{"person":"ada@example.com","service":"","held_for":null,"project_scope":"named","projects":[%s],"first_token_at":"2026-12-0%dT09:00:00Z"}`
	answer := func(session, history, uses string, principals ...string) string {
		named, err := json.Marshal(append([]string{}, principals...))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf(`{"session":%q,"history":%q,"uses":[%s],"principals":%s}`, session, history, uses, named)
	}
	const nothing = `{"person":null,"service":null,"held_for":null,"project_scope":null,"projects":null,"first_token_at":%s}`
	want := map[string]string{
		"live":    answer("live", "recorded", fmt.Sprintf(adasSet, `"ACME","BETA"`, 1)),
		"gone":    answer("gone", "recorded", fmt.Sprintf(adasSet, `"ACME"`, 1)),
		"both":    answer("both", "recorded", fmt.Sprintf(adasSet, `"ACME"`, 2)+","+fmt.Sprintf(adasSet, `"BETA"`, 3)),
		"one-set": answer("one-set", "recorded", fmt.Sprintf(adasSet, `"ACME","BETA"`, 1)),
		"held": answer("held", "recorded",
			`{"person":"","service":"example-service","held_for":"ada@example.com","project_scope":"none","projects":[],"first_token_at":"2026-12-01T09:00:00Z"}`),
		"ended": answer("ended", "recorded", fmt.Sprintf(adasSet, `"ACME"`, 1)),
		"old": answer("old", "before_records", fmt.Sprintf(adasSet, `"ACME"`, 1),
			"account:system:serviceaccount:example-ns:first", "account:system:serviceaccount:example-ns:second"),
		"old-and-silent": answer("old-and-silent", "before_records", ""),
		"bare":           answer("bare", "recorded", fmt.Sprintf(nothing, `"2026-12-01T09:00:00Z"`)),
		"nobody":         answer("nobody", "unknown", ""),
	}
	for i := range 4 {
		session := fmt.Sprintf("no-time-%d", i)
		want[session] = answer(session, "recorded", fmt.Sprintf(nothing, "null"))
	}
	for session, line := range want {
		if got := readFacts(t, s, session); !slices.Equal(got, []string{line}) {
			t.Errorf("%s is answered\n%s\nwant\n%s", session, got, line)
		}
	}
	asked := []string{"nobody", "gone", "live", "gone"}
	if got := readFacts(t, s, asked...); !slices.Equal(got, []string{want["nobody"], want["gone"], want["live"], want["gone"]}) {
		t.Errorf("%q are answered\n%s\nwant one item for each, in that order", asked, strings.Join(got, "\n"))
	}

	if err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		remove(fmt.Sprintf("no-time-%d", i))
	}
	for session, line := range want {
		if got := readFacts(t, s, session); !slices.Equal(got, []string{line}) {
			t.Errorf("once the ended and the unreadable tokens are deleted, %s is answered\n%s\nwant the answer from before\n%s", session, got, line)
		}
	}
}

func TestLiveRowsAndSeparateReadsMissDeletedTokens(t *testing.T) {
	t.Parallel()
	for _, table := range []string{accessTokens, narrowedTokens} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			s, pool := newStore(t)
			ctx := pinIssuer(t, s, t.Context())
			issueToken(t, ctx, s, pool, table, "between", factsIssued, deletionClaims("between", ""))
			var keptBefore, liveAfter int
			if err := pool.QueryRow(ctx, `select count(*) from oauth_token_facts where session = 'between'`).Scan(&keptBefore); err != nil {
				t.Fatal(err)
			}
			if err := s.DeleteAccessTokenSession(ctx, "between"); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `select count(*) from `+table+` where request #>> '{session,extra,session}' = 'between'`).Scan(&liveAfter); err != nil {
				t.Fatal(err)
			}
			facts, err := s.TokenFacts(ctx, []string{"between"})
			if err != nil {
				t.Fatal(err)
			}
			if keptBefore != 0 || liveAfter != 0 || len(facts[0].Uses) != 1 {
				t.Fatalf("separate reads held %d + %d tokens, the combined read %+v; want only the combined read to hold the token", keptBefore, liveAfter, facts)
			}
			t.Log("live-only control: 0 tokens; facts-then-live control: 0 + 0 tokens; combined statement: 1 token use")
		})
	}
}

func gatedReader(t *testing.T, pool *pgxpool.Pool) (*oauthstore.Store, pgx.Tx) {
	t.Helper()
	statements := []string{`create schema gate`, `create function gate.passed() returns boolean language plpgsql stable as
		$$ begin perform pg_advisory_lock_shared(75); perform pg_advisory_unlock_shared(75); return true; end $$`}
	for _, table := range []string{accessTokens, narrowedTokens, "oauth_token_facts", "sessions_before_token_facts"} {
		statements = append(statements, `create view gate.`+table+` as select * from `+table+` where gate.passed()`)
	}
	for _, statement := range statements {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	gate, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Exec(t.Context(), `select pg_advisory_xact_lock(75)`); err != nil {
		t.Fatal(err)
	}
	config := pool.Config()
	config.ConnConfig.RuntimeParams["search_path"] = "gate," + config.ConnConfig.RuntimeParams["search_path"]
	gated, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	return oauthstore.New(gated), gate
}

func TestAReadBesideADeletionMissesNoTokenAndIsSharedWithNoOther(t *testing.T) {
	t.Parallel()
	for _, table := range []string{accessTokens, narrowedTokens} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			s, pool := newStore(t)
			ctx := pinIssuer(t, s, t.Context())
			claims := func(project string) oauthwire.Claims {
				return oauthwire.Claims{Session: "beside", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}
			}
			issueToken(t, ctx, s, pool, table, "first", factsIssued, claims("ACME"))
			reader, gate := gatedReader(t, pool)
			type answer struct {
				facts []oauthwire.SessionTokenFacts
				err   error
			}
			read := func() <-chan answer {
				answered := make(chan answer, 1)
				go func() {
					facts, err := reader.TokenFacts(t.Context(), []string{"beside"})
					answered <- answer{facts, err}
				}()
				return answered
			}
			projects := func(what string, answered <-chan answer) []string {
				t.Helper()
				got := testwait.Receive(t, what, answered)
				if got.err != nil {
					t.Fatalf("%s: %v", what, got.err)
				}
				var named []string
				for _, use := range got.facts[0].Uses {
					named = append(named, *use.Projects...)
				}
				return named
			}

			underWay := read()
			storetest.AwaitLockWaiters(t, pool, gate, 1)
			if err := s.DeleteAccessTokenSession(ctx, "first"); err != nil {
				t.Fatalf("delete the token beside the read: %v", err)
			}
			if kept := factsOf(t, pool, "beside"); len(kept) != 1 {
				t.Fatalf("the deletion beside the read left the facts %q, want its one, or the test proves nothing", kept)
			}
			issueToken(t, ctx, s, pool, table, "second", factsIssued.Add(time.Hour), claims("BETA"))
			later := read()
			storetest.AwaitLockWaiters(t, pool, gate, 2)
			if err := gate.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}

			if got := projects("the read under way", underWay); !slices.Equal(got, []string{"ACME"}) {
				t.Errorf("the read that the token was deleted beside answers the projects %q, want ACME: the token had a row when it began", got)
			}
			if got := projects("the later read", later); !slices.Equal(got, []string{"ACME", "BETA"}) {
				t.Errorf("a read that began after a second token was issued answers the projects %q, want ACME and BETA: it takes no earlier read's answer", got)
			}
		})
	}
}

func TestTokenFactsAreReadByIndexesAtTenTimesTheSessions(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	for _, statement := range []string{
		`insert into sessions_before_token_facts select 'session-' || i, 'account:system:serviceaccount:example-ns:worker-' || i % 7 from generate_series(1, 1150) i`,
		`insert into oauth_token_facts select sha256(convert_to(i || '/' || j, 'UTF8')), 'session-' || i, 'person-' || i % 40 || '@example.com', '', null, 'named', array['ACME' || j], now() - interval '3 days'
			from generate_series(1, 11500) i, generate_series(1, 3) j where j <= 1 + i % 3`,
		`insert into oauth_access_tokens (signature, request_id, request, expires_at)
			select 'live-' || i, 'r', jsonb_build_object('requestedAt', '2026-12-01T09:00:00Z', 'form', jsonb_build_object('subject_token', array[repeat(md5(i::text), 30)]),
				'session', jsonb_build_object('extra', jsonb_build_object('session', 'session-' || i, 'person', 'person-' || i % 40 || '@example.com', 'service', '', 'project_scope', 'named', 'projects', 'ACME1'))), now() + interval '10 minutes'
			from generate_series(1, 11500) i`,
		`insert into oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint)
			select signature || '-narrowed', 'r', jsonb_set(request, '{session,extra,project_scope}', '"read-named"'), expires_at, 'key' from oauth_access_tokens`,
		`analyze sessions_before_token_facts, oauth_token_facts, oauth_access_tokens, oauth_narrowed_access_tokens`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	asked := make([]string, 200)
	for i := range asked {
		asked[i] = fmt.Sprintf("session-%d", 1+i*57)
	}
	rows, err := pool.Query(t.Context(), `explain (analyze, buffers) `+oauthstore.TokenFactsQuery, asked)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	t.Logf("%d of 11,500 sessions are read by\n%s", len(asked), plan)
	for _, index := range []string{"sessions_before_token_facts_session", "oauth_token_facts_session", "oauth_access_tokens_session", "oauth_narrowed_access_tokens_session"} {
		if !strings.Contains(plan, index) {
			t.Errorf("the plan does not read %s:\n%s", index, plan)
		}
	}
	if strings.Contains(plan, "Seq Scan") {
		t.Errorf("the plan reads a whole table:\n%s", plan)
	}
	started := time.Now()
	facts, err := s.TokenFacts(t.Context(), asked)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the read took %s", time.Since(started))
	for i, of := range facts {
		if of.Session != asked[i] || len(of.Uses) != 2+(1+i*57)%3 {
			t.Fatalf("item %d is %+v, want the %d sets of %s", i, of, 2+(1+i*57)%3, asked[i])
		}
	}
}
