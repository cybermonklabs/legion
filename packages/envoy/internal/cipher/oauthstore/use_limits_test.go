package oauthstore_test

import (
	"context"
	"testing"
)

func TestEachWayToTheRecordsLockLimitsItsHolderAndItsWaiters(t *testing.T) {
	t.Parallel()
	const request = `{"requestedAt":"2026-12-01T09:00:00Z","session":{"username":"account:example-worker","extra":{"session":"limits","person":"ada@example.com","service":"","projects":"ACME"}}}`
	ways := []struct{ name, sql string }{
		{"the lock's function", `select lock_oauth_token_facts()`},
		{"append_oauth_use", `select append_oauth_use('{"kind":"sealed","session":"limits"}')`},
		{"record_oauth_use", `select record_oauth_use('limits','account:example-worker','ada@example.com','','','',array['ACME'],now())`},
		{"keep_issued_oauth_use", `select keep_issued_oauth_use('limits','account:example-worker','ada@example.com','','','',array['ACME'],now())`},
		{"an insertion's trigger", `insert into oauth_access_tokens (signature,request_id,request,expires_at) values ('inserted','r','` + request + `',now()); set constraints all immediate`},
		{"a deletion's trigger", `delete from oauth_access_tokens where signature='stored'; set constraints all immediate`},
	}
	for _, c := range []struct{ own, idle, wait string }{
		{"0", "5s", "7s"},
		{"1d", "5s", "7s"},
		{"100ms", "100ms", "100ms"},
	} {
		t.Run("a connection whose own limits are "+c.own, func(t *testing.T) {
			t.Parallel()
			_, pool := newStore(t)
			storeToken(t, pool, accessTokens, "stored", request)
			conn, err := pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			limits := func() (idle, wait string) {
				t.Helper()
				if err := conn.QueryRow(t.Context(), `select current_setting('idle_in_transaction_session_timeout'),current_setting('lock_timeout')`).Scan(&idle, &wait); err != nil {
					t.Fatal(err)
				}
				return idle, wait
			}
			if _, err := conn.Exec(t.Context(), `set idle_in_transaction_session_timeout='`+c.own+`'; set lock_timeout='`+c.own+`'`); err != nil {
				t.Fatal(err)
			}
			for _, way := range ways {
				tx, err := conn.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(t.Context(), way.sql); err != nil {
					t.Fatalf("%s: %v", way.name, err)
				}
				if idle, wait := limits(); idle != c.idle || wait != c.wait {
					t.Errorf("after %s a stopped holder ends after %s and a waiter gives up after %s, want %s and %s", way.name, idle, wait, c.idle, c.wait)
				}
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				if idle, wait := limits(); idle != c.own || wait != c.own {
					t.Errorf("after the transaction of %s the connection has the limits %s and %s, want its own %s", way.name, idle, wait, c.own)
				}
			}
		})
	}
}
