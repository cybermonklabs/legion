package oauthstore_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	brokerstore "github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestAReadByKeyFindsItsRowAfterTheTableFilled(t *testing.T) {
	t.Parallel()
	tables := []sweptTable{
		sweptTableOf("access tokens"),
		sweptTableOf("narrowed access tokens"),
		sweptTableOf(refreshTokens),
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
				what, early, late string
				find              func(key string) (found bool, err error)
			}{
				{"an access token", "early", "late", func(key string) (bool, error) {
					_, err := tokens.GetAccessTokenSession(t.Context(), key, newSession())
					if errors.Is(err, oauth2.ErrNotFound) {
						return false, nil
					}
					return true, err
				}},
				{"access tokens in one call", "early", "late", func(key string) (bool, error) {
					read, err := tokens.GetAccessTokenSessions(t.Context(), []string{"nobody", key, "nobody else"}, newSession)
					if err != nil || errors.Is(read[1].Err, oauth2.ErrNotFound) {
						return false, err
					}
					return true, read[1].Err
				}},
				{"a refresh token", "early", "late", func(key string) (bool, error) {
					_, err := tokens.GetRefreshTokenSession(t.Context(), key, newSession())
					if errors.Is(err, oauth2.ErrNotFound) {
						return false, nil
					}
					return true, err
				}},
				{"a person's hold", "few-1", "many-10000", func(key string) (bool, error) {
					_, found, err := persons.PersonStanding(t.Context(), key)
					return found, err
				}},
				{"a person's kind", "few-1", "many-10000", func(key string) (bool, error) {
					_, found, err := persons.KeptMemberKind(t.Context(), key)
					return found, err
				}},
			}
			for _, x := range tables {
				execute(t, seed, `alter table `+x.name+` set (autovacuum_enabled = false)`)
				x.add(t, seed, "few-", stillLive, few)
			}
			issuer := oauthstore.New(seed)
			issue := func(signature string) {
				t.Helper()
				issuing, request := pinIssuer(t, issuer, t.Context()), exchangeRequest(t, issuer, signature)
				if err := issuer.CreateAccessTokenSession(issuing, signature, request); err != nil {
					t.Fatal(err)
				}
				if err := issuer.CreateRefreshTokenSession(issuing, signature, signature, request); err != nil {
					t.Fatal(err)
				}
			}
			if few > 0 {
				issue("early")
			}
			for _, x := range tables {
				execute(t, seed, `analyze `+x.name)
			}
			for range 8 {
				for _, r := range reads {
					key, stored := r.early, few > 0
					if !stored {
						key = "nobody"
					}
					if found, err := r.find(key); found != stored || err != nil {
						t.Fatalf("%s before the tables filled: found %t, %v; want found %t", r.what, found, err, stored)
					}
				}
			}
			for _, x := range tables {
				x.add(t, seed, "many-", stillLive, 20000)
			}
			issue("late")
			rowsRead := func() (rows int) {
				t.Helper()
				for _, counted := range []*pgxpool.Pool{pool, seed} {
					execute(t, counted, `select pg_stat_force_next_flush()`)
				}
				if err := seed.QueryRow(t.Context(), rowsOfReads, names).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			for _, r := range reads {
				const times = 8
				before := rowsRead()
				for range times {
					if found, err := r.find(r.late); !found || err != nil {
						t.Fatalf("%s: found %t, %v; want it", r.what, found, err)
					}
				}
				if rows := rowsRead() - before; rows != times {
					t.Errorf("%d reads of %s read %d rows of the 20000 in each table; want its own alone each time", times, r.what, rows)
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

func TestAReadOfAMissingRowKeepsItsPreparedStatements(t *testing.T) {
	t.Parallel()
	pool := poolWith(t, storetest.URL(t), oneConnection)
	tokens, persons := oauthstore.New(pool), &brokerstore.Store{Pool: pool}
	read := func() (prepared []string) {
		t.Helper()
		if _, err := tokens.GetAccessTokenSession(t.Context(), "nobody", oauthstore.NewExchangeSession()); !errors.Is(err, oauth2.ErrNotFound) {
			t.Fatalf("an access token that is not stored: %v; want ErrNotFound", err)
		}
		if _, found, err := persons.PersonStanding(t.Context(), "nobody"); found || err != nil {
			t.Fatalf("the hold of a person who is not stored: found %t, %v; want neither", found, err)
		}
		rows, err := pool.Query(t.Context(), `select name || ' of ' || prepare_time from pg_prepared_statements
			where statement like '%enable_seqscan%' or statement like '%from oauth_access_tokens%' or statement like '%from person_standing%' order by 1`, pgx.QueryExecModeExec)
		if err != nil {
			t.Fatal(err)
		}
		if prepared, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		return prepared
	}
	first := read()
	if again := read(); len(first) != 3 || !slices.Equal(first, again) {
		t.Errorf("prepared after the first reads: %v; after the next: %v; want the same three", first, again)
	}
}

// rowsOfReads leaves out the looks that PostgreSQL takes at the ends of an index on the expiry while it plans: each is a scan of one row.
const rowsOfReads = `select (select sum(seq_tup_read + coalesce(idx_tup_fetch, 0)) from pg_stat_user_tables where relname = any($1))
	- (select sum(idx_scan) from pg_stat_user_indexes where relname = any($1) and indexrelname like '%\_expires')`
