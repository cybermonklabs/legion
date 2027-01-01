package oauthstore_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	brokerstore "github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

const laterRequest = `{"client_id":"agent-secrets-helper"}`

func laterFill(t *testing.T, seed *pgxpool.Pool, prefix string, rows int) {
	t.Helper()
	execute(t, seed, `insert into oauth_access_tokens (signature, request_id, request, expires_at)
		select $1::text||i, $1::text||i, $3::jsonb, now() + interval '1 day' from generate_series(1, $2::int) i`, prefix, rows, laterRequest)
}

func TestLaterManyTokensWithAnOldPlan(t *testing.T) {
	for _, size := range []int{2, 3, 10, 50} {
		t.Run(fmt.Sprintf("early calls of %d", size), func(t *testing.T) { laterManyTokens(t, size) })
	}
}

func laterManyTokens(t *testing.T, size int) {
	url := storetest.URL(t)
	seed, old, now := poolWith(t, url, oneConnection), poolWith(t, url, oneConnection), poolWith(t, url, oneConnection)
	for _, table := range []string{"oauth_access_tokens", "oauth_narrowed_access_tokens"} {
		execute(t, seed, `alter table `+table+` set (autovacuum_enabled = false)`)
		execute(t, seed, `analyze `+table)
	}
	sql := `select t.position, state.request, state.active from unnest($1::text[]) with ordinality as t(signature, position)
		cross join lateral (` + oauthstore.AccessTokenRowFor("t.signature") + ` limit 1) state`
	before := func(signatures []string) int {
		rows, err := old.Query(t.Context(), sql, signatures)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for rows.Next() {
			n++
		}
		if rows.Err() != nil {
			t.Fatal(rows.Err())
		}
		return n
	}
	s := oauthstore.New(now)
	after := func(signatures []string) int {
		read, err := s.GetAccessTokenSessions(t.Context(), signatures, func() oauth2.Session { return oauthstore.NewExchangeSession() })
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range read {
			if r.Err == nil {
				n++
			} else if !errors.Is(r.Err, oauth2.ErrNotFound) {
				t.Fatal(r.Err)
			}
		}
		return n
	}
	early := make([]string, size)
	for i := range early {
		early[i] = fmt.Sprintf("early-%d", i)
	}
	for range 8 {
		before(early)
		after(early)
	}
	laterFill(t, seed, "many-", 20000)
	stored, missing := make([]string, 1000), make([]string, 1000)
	for i := range stored {
		stored[i], missing[i] = fmt.Sprintf("many-%d", i*20+1), fmt.Sprintf("none-%d", i)
	}
	for _, c := range []struct {
		what       string
		signatures []string
		want       int
	}{{"stored", stored, 1000}, {"missing", missing, 0}} {
		for range 4 {
			began := time.Now()
			a := before(c.signatures)
			took := time.Since(began)
			began = time.Now()
			b := after(c.signatures)
			t.Logf("LATER early calls of %d, 1000 %s of 20000: before %s, after %s", size, c.what, took, time.Since(began))
			if a != c.want || b != c.want {
				t.Fatalf("%s: before %d, after %d, want %d", c.what, a, b, c.want)
			}
		}
	}
}

func TestLaterMissingRowsKeepTheirPreparedStatements(t *testing.T) {
	pool := poolWith(t, storetest.URL(t), oneConnection)
	tokens, persons := oauthstore.New(pool), &brokerstore.Store{Pool: pool}
	read := func() (prepared []string) {
		t.Helper()
		if _, err := tokens.GetAccessTokenSession(t.Context(), "nobody", oauthstore.NewExchangeSession()); !errors.Is(err, oauth2.ErrNotFound) {
			t.Fatalf("an unknown access token: %v", err)
		}
		if _, err := tokens.GetRefreshTokenSession(t.Context(), "nobody", oauthstore.NewExchangeSession()); !errors.Is(err, oauth2.ErrNotFound) {
			t.Fatalf("an unknown refresh token: %v", err)
		}
		if _, found, err := persons.PersonStanding(t.Context(), "nobody"); found || err != nil {
			t.Fatalf("an unknown person's hold: %t, %v", found, err)
		}
		if _, found, err := persons.KeptMemberKind(t.Context(), "nobody"); found || err != nil {
			t.Fatalf("an unknown person's kind: %t, %v", found, err)
		}
		rows, err := pool.Query(t.Context(), `select name || ' of ' || prepare_time from pg_prepared_statements order by 1`, pgx.QueryExecModeExec)
		if err != nil {
			t.Fatal(err)
		}
		if prepared, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		return prepared
	}
	first := read()
	again := read()
	t.Logf("LATER prepared %d, then %d", len(first), len(again))
	if len(first) != 5 || !slices.Equal(first, again) {
		t.Errorf("prepared after the first reads %v, after the next %v", first, again)
	}
}

func TestLaterWrongInput(t *testing.T) {
	pool := poolWith(t, storetest.URL(t), oneConnection)
	s := oauthstore.New(pool)
	laterFill(t, pool, "good-", 2)
	execute(t, pool, `insert into oauth_access_tokens (signature, request_id, request, expires_at) values ('bad', 'bad', '{"client_id":"nobody"}', now() + interval '1 day')`)
	session := func() oauth2.Session { return oauthstore.NewExchangeSession() }
	if _, err := s.GetAccessTokenSession(t.Context(), "bad", session()); !errors.Is(err, oauthstore.ErrStoredRequestMalformed) {
		t.Errorf("a malformed row: %v", err)
	}
	read, err := s.GetAccessTokenSessions(t.Context(), []string{"good-1", "bad", "nobody", "good-2"}, session)
	if err != nil || read[0].Err != nil || !errors.Is(read[1].Err, oauthstore.ErrStoredRequestMalformed) || !errors.Is(read[2].Err, oauth2.ErrNotFound) || read[3].Err != nil {
		t.Errorf("a mixed call: %v, %+v", err, read)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.GetAccessTokenSession(ended, "good-1", session()); !errors.Is(err, context.Canceled) {
		t.Errorf("an ended context: %v", err)
	} else {
		t.Logf("LATER one token, ended context: %v", err)
	}
	if _, err := s.GetAccessTokenSessions(ended, []string{"good-1"}, session); !errors.Is(err, context.Canceled) {
		t.Errorf("an ended context, many: %v", err)
	} else {
		t.Logf("LATER many tokens, ended context: %v", err)
	}
	if _, err := s.GetAccessTokenSession(t.Context(), "\x00", session()); err == nil || errors.Is(err, oauth2.ErrNotFound) {
		t.Errorf("a signature that PostgreSQL refuses: %v", err)
	} else {
		t.Logf("LATER a refused signature: %v", err)
	}
	if _, err := s.GetAccessTokenSession(t.Context(), "good-1", session()); err != nil {
		t.Errorf("after the refusals: %v", err)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetAccessTokenSession(oauthstore.WithTx(t.Context(), tx), "good-1", session()); err != nil {
		t.Errorf("in a transaction: %v", err)
	}
	var in, out string
	if err := tx.QueryRow(t.Context(), `show enable_seqscan`).Scan(&in); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `show enable_seqscan`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	t.Logf("LATER enable_seqscan in the transaction after the read %s, after its end %s", in, out)
	if in != "off" || out != "on" {
		t.Errorf("enable_seqscan in the transaction %s, after it %s", in, out)
	}
}
