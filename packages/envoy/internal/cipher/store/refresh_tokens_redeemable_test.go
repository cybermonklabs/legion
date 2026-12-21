package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// An independent reference keeps a selected subtest from supplying its own expected index.
func TestMigration0063LeavesItsOwnValidIndexWhateverAnEarlierBuildLeft(t *testing.T) {
	st := storetest.Open(t)
	want := migrate0063Over(t, st, "redeemable_reference", "", false, false)
	for i, c := range []struct {
		name, earlier string
		earlierFails  bool
		earlierValid  bool
	}{
		{
			name:         "an INVALID index a failed concurrent build left",
			earlier:      `create unique index concurrently oauth_refresh_tokens_redeemable on oauth_refresh_tokens (request_id)`,
			earlierFails: true,
		},
		{
			name:         "a valid index of the name built with 0063's keys",
			earlier:      strings.Replace(want, "CREATE INDEX ", "CREATE INDEX CONCURRENTLY ", 1),
			earlierValid: true,
		},
		{
			name:         "a valid index of the name built with other keys",
			earlier:      `create index concurrently oauth_refresh_tokens_redeemable on oauth_refresh_tokens (request_id)`,
			earlierValid: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := migrate0063Over(t, st, fmt.Sprintf("redeemable_%d", i), c.earlier, c.earlierFails, c.earlierValid); got != want {
				t.Errorf("after 0063, oauth_refresh_tokens_redeemable is %q; want 0063's own build, %q", got, want)
			}
		})
	}
}

func migrate0063Over(t testing.TB, st *store.Store, schema, earlier string, earlierFails, earlierValid bool) string {
	t.Helper()
	ctx := t.Context()
	migrations, err := pgmigrate.Load(os.DirFS("."), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	// A connection of its own, so its search_path never reaches the pool, as the fixture's
	// administrator: the serving LOGIN may create no schema, and the migrations are an owner's.
	admin := storetest.AdminPool(t, st.Pool)
	conn, err := pgx.Connect(ctx, storetest.AdminURL(t, st.Pool.Config().ConnString()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "create schema "+schema+"; set search_path = "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop schema "+schema+" cascade"); err != nil {
			t.Error(err)
		}
	})
	applyThrough := func(version int) {
		t.Helper()
		for len(migrations) > 0 && migrations[0].Version <= version {
			migration := migrations[0]
			var err error
			if migration.NonTransactional {
				// A concurrent build cannot run in a transaction block; the runner runs it alone.
				_, err = conn.Exec(ctx, migration.SQL)
			} else {
				err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, migration.SQL)
					return err
				})
			}
			if err != nil {
				t.Fatalf("apply %s: %v", migration.Name, err)
			}
			migrations = migrations[1:]
		}
	}
	index := func() (exists, valid bool, definition string) {
		t.Helper()
		err := conn.QueryRow(ctx, `select i.indisvalid, pg_get_indexdef(i.indexrelid) from pg_index i
			join pg_class c on c.oid = i.indexrelid
			where c.relname = 'oauth_refresh_tokens_redeemable' and c.relnamespace = $1::regnamespace`, schema).Scan(&valid, &definition)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, ""
		}
		if err != nil {
			t.Fatalf("read oauth_refresh_tokens_redeemable: %v", err)
		}
		return true, valid, strings.ReplaceAll(definition, schema+".", "")
	}

	applyThrough(62)
	if _, err := conn.Exec(ctx, `insert into oauth_refresh_tokens (signature, request_id, request, grace_until, expires_at) values
		('family-old', 'family', '{}', now() - interval '1 second', now() + interval '1 day'),
		('family-new', 'family', '{}', null, now() + interval '1 day')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if earlier != "" {
		if _, err := conn.Exec(ctx, earlier); (err != nil) != earlierFails {
			t.Fatalf("%s: error %v, want an error %t", earlier, err, earlierFails)
		}
		if exists, valid, _ := index(); !exists || valid != earlierValid {
			t.Fatalf("after the earlier build, oauth_refresh_tokens_redeemable exists %t, valid %t; want it there, valid %t: the fixture does not hold the state it names",
				exists, valid, earlierValid)
		}
	}
	applyThrough(63)

	exists, valid, definition := index()
	if !exists || !valid {
		t.Fatalf("after 0063, oauth_refresh_tokens_redeemable exists %t, valid %t; want a valid index", exists, valid)
	}
	var old int
	if err := conn.QueryRow(ctx, `select count(*) from pg_class where relname = 'oauth_refresh_tokens_request' and relnamespace = $1::regnamespace`, schema).Scan(&old); err != nil || old != 0 {
		t.Fatalf("after 0063, %d indexes named oauth_refresh_tokens_request (%v), want none", old, err)
	}
	return definition
}
