package oauthstore_test

import (
	"errors"
	"fmt"
	"testing"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	brokerstore "github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestAReadByKeyFindsItsRowAfterTheTableFilled(t *testing.T) {
	t.Parallel()
	tables := []sweptTable{
		sweptTables()[3],
		sweptTables()[4],
		sweptTables()[11],
		{"holds of persons", "person_standing", `insert into person_standing (person, held, answered_at)
			select '%[1]s'||i, false, %[2]s from generate_series(1, %[3]d) i`},
		{"kinds of persons", "person_member_kind", `insert into person_member_kind (person, member_kind, as_of)
			select '%[1]s'||i, 'full', %[2]s from generate_series(1, %[3]d) i`},
	}
	var names []string
	for _, x := range tables {
		names = append(names, x.name)
	}
	newSession := func() oauth2.Session { return oauthstore.NewExchangeSession() }
	for _, few := range []int{0, 1, 300} {
		t.Run(fmt.Sprint(few), func(t *testing.T) {
			t.Parallel()
			url := storetest.URL(t)
			pool, seed := poolWith(t, url, oneConnection), poolWith(t, url, oneConnection)
			tokens, persons := oauthstore.New(pool), &brokerstore.Store{Pool: pool}
			reads := []struct {
				what, key string
				find      func(key string) (found bool, err error)
			}{
				{"an access token", "issued", func(key string) (bool, error) {
					_, err := tokens.GetAccessTokenSession(t.Context(), key, newSession())
					if errors.Is(err, oauth2.ErrNotFound) {
						return false, nil
					}
					return true, err
				}},
				{"access tokens in one call", "issued", func(key string) (bool, error) {
					read, err := tokens.GetAccessTokenSessions(t.Context(), []string{"nobody", key, "nobody else"}, newSession)
					if err != nil || errors.Is(read[1].Err, oauth2.ErrNotFound) {
						return false, err
					}
					return true, read[1].Err
				}},
				{"a refresh token", "issued", func(key string) (bool, error) {
					_, err := tokens.GetRefreshTokenSession(t.Context(), key, newSession())
					if errors.Is(err, oauth2.ErrNotFound) {
						return false, nil
					}
					return true, err
				}},
				{"a person's hold", "many-10000", func(key string) (bool, error) {
					_, found, err := persons.PersonStanding(t.Context(), key)
					return found, err
				}},
				{"a person's kind", "many-10000", func(key string) (bool, error) {
					_, found, err := persons.KeptMemberKind(t.Context(), key)
					return found, err
				}},
			}
			for _, x := range tables {
				execute(t, seed, `alter table `+x.name+` set (autovacuum_enabled = false)`)
				x.add(t, seed, "few-", stillLive, few)
				execute(t, seed, `analyze `+x.name)
			}
			for range 8 {
				for _, r := range reads {
					if found, err := r.find("nobody"); found || err != nil {
						t.Fatalf("%s that is not stored: found %t, %v; want neither", r.what, found, err)
					}
				}
			}
			for _, x := range tables {
				x.add(t, seed, "many-", stillLive, 20000)
			}
			issuer := oauthstore.New(seed)
			issuing, request := pinIssuer(t, issuer, t.Context()), exchangeRequest(t, issuer, "request")
			if err := issuer.CreateAccessTokenSession(issuing, "issued", request); err != nil {
				t.Fatal(err)
			}
			if err := issuer.CreateRefreshTokenSession(issuing, "issued", "issued", request); err != nil {
				t.Fatal(err)
			}
			rowsRead := func() (rows int) {
				t.Helper()
				for _, counted := range []*pgxpool.Pool{pool, seed} {
					execute(t, counted, `select pg_stat_force_next_flush()`)
				}
				if err := seed.QueryRow(t.Context(), `select sum(seq_tup_read + coalesce(idx_tup_fetch, 0)) from pg_stat_user_tables where relname = any($1)`, names).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			for _, r := range reads {
				before := rowsRead()
				if found, err := r.find(r.key); !found || err != nil {
					t.Errorf("%s: found %t, %v; want it", r.what, found, err)
				}
				if rows := rowsRead() - before; rows != 1 {
					t.Errorf("the read of %s read %d rows of the 20000 in each table; want its own alone", r.what, rows)
				}
			}
			var fullReads string
			if err := pool.QueryRow(t.Context(), `show enable_seqscan`).Scan(&fullReads); err != nil || fullReads != "on" {
				t.Errorf("enable_seqscan after the reads is %q (%v); want on, for the other statements of the connection", fullReads, err)
			}
			if opened := pool.Stat().NewConnsCount(); opened != 1 {
				t.Errorf("the pool opened %d connections; want the first one kept", opened)
			}
		})
	}
}
