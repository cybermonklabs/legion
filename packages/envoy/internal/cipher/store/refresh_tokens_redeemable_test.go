package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestMigration0061LeavesItsOwnValidIndexWhateverAnEarlierBuildLeft applies the broker's migrations
// through 0060 to a schema of its own, writes a family of refresh tokens, leaves one state an earlier
// build of oauth_refresh_tokens_redeemable can leave, and applies 0061 in a transaction, as the
// runner does. Whatever that state, 0061 must leave oauth_refresh_tokens_redeemable valid and built
// as 0061 builds it where no index of that name stood, and no oauth_refresh_tokens_request, so a
// valid index that leads with request_id serves the family's readers. A failed CREATE INDEX
// CONCURRENTLY leaves an INVALID index of the name, which `create index if not exists` keeps; the
// drop of oauth_refresh_tokens_request then leaves no valid index that leads with request_id.
func TestMigration0061LeavesItsOwnValidIndexWhateverAnEarlierBuildLeft(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	var built string
	for i, c := range []struct {
		name, earlier string
		earlierFails  bool
		earlierValid  bool
	}{
		{name: "no index of the name"},
		{
			name:         "an INVALID index a failed concurrent build left",
			earlier:      `create unique index concurrently oauth_refresh_tokens_redeemable on oauth_refresh_tokens (request_id)`,
			earlierFails: true,
		},
		{
			name:         "a valid index of the name built with other keys",
			earlier:      `create index concurrently oauth_refresh_tokens_redeemable on oauth_refresh_tokens (request_id)`,
			earlierValid: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			migrations, err := pgmigrate.Load(os.DirFS("."), "migrations")
			if err != nil {
				t.Fatal(err)
			}
			// A connection of its own, so its search_path never reaches the pool.
			conn, err := pgx.ConnectConfig(ctx, st.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			schema := fmt.Sprintf("redeemable_%d", i)
			if _, err := conn.Exec(ctx, "create schema "+schema+"; set search_path = "+schema); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := st.Pool.Exec(context.Background(), "drop schema "+schema+" cascade"); err != nil {
					t.Error(err)
				}
			})
			applyThrough := func(version int) {
				t.Helper()
				if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
					for len(migrations) > 0 && migrations[0].Version <= version {
						if _, err := tx.Exec(ctx, migrations[0].SQL); err != nil {
							return fmt.Errorf("apply %s: %w", migrations[0].Name, err)
						}
						migrations = migrations[1:]
					}
					return nil
				}); err != nil {
					t.Fatal(err)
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

			applyThrough(60)
			if _, err := conn.Exec(ctx, `insert into oauth_refresh_tokens (signature, request_id, request, grace_until, expires_at) values
				('family-old', 'family', '{}', now() - interval '1 second', now() + interval '1 day'),
				('family-new', 'family', '{}', null, now() + interval '1 day')`); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if c.earlier != "" {
				if _, err := conn.Exec(ctx, c.earlier); (err != nil) != c.earlierFails {
					t.Fatalf("%s: error %v, want an error %t", c.earlier, err, c.earlierFails)
				}
				if exists, valid, _ := index(); !exists || valid != c.earlierValid {
					t.Fatalf("after the earlier build, oauth_refresh_tokens_redeemable exists %t, valid %t; want it there, valid %t: the fixture does not hold the state it names",
						exists, valid, c.earlierValid)
				}
			}
			applyThrough(61)

			exists, valid, definition := index()
			if !exists || !valid {
				t.Fatalf("after 0061, oauth_refresh_tokens_redeemable exists %t, valid %t; want a valid index", exists, valid)
			}
			if built == "" {
				built = definition
			} else if definition != built {
				t.Errorf("after 0061, oauth_refresh_tokens_redeemable is %q; want 0061's own build, %q", definition, built)
			}
			var old int
			if err := conn.QueryRow(ctx, `select count(*) from pg_class where relname = 'oauth_refresh_tokens_request' and relnamespace = $1::regnamespace`, schema).Scan(&old); err != nil || old != 0 {
				t.Errorf("after 0061, %d indexes named oauth_refresh_tokens_request (%v), want none", old, err)
			}
		})
	}
}
