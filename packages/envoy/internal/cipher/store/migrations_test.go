package store

import (
	"context"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Apply each growing prefix through the real runner. Checking only the final schema would miss
// a migration that made replay nondurable and a later migration that restored logging.
func TestProofTablesAreLoggedAndNoTableIsUnlogged(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	prefix := fstest.MapFS{}
	seen := map[string]bool{"proof_jtis": false, "oauth_dpop_proofs": false}
	for _, migration := range migrations {
		t.Run(migration.Name, func(t *testing.T) {
			prefix["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
			if err := s.migrate(ctx, prefix); err != nil {
				t.Fatalf("apply migration prefix: %v", err)
			}
			tables, err := loggedTables(ctx, s)
			if err != nil {
				t.Fatal(err)
			}
			for name, existed := range seen {
				persistence, exists := tables[name]
				if existed && !exists {
					t.Fatalf("migration removed replay table %s", name)
				}
				if exists {
					if persistence != "p" {
						t.Fatalf("replay table %s has relpersistence %q, want logged", name, persistence)
					}
					seen[name] = true
				}
			}
		})
		if t.Failed() {
			return
		}
	}
	for name, exists := range seen {
		if !exists {
			t.Errorf("no migration created replay table %s", name)
		}
	}
}

// loggedTables reads actual persistence for every user table in this test's own database.
func loggedTables(ctx context.Context, s *Store) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `
		select case when n.nspname = current_schema() then c.relname::text
		            else n.nspname || '.' || c.relname end,
		       c.relpersistence::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname not in ('pg_catalog', 'information_schema')
		  and n.nspname !~ '^pg_toast' and n.nspname !~ '^pg_temp_'
		  and c.relkind in ('r', 'p')
		order by n.nspname, c.relname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var name, persistence string
		if err := rows.Scan(&name, &persistence); err != nil {
			return nil, err
		}
		tables[name] = persistence
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for name, persistence := range tables {
		if persistence != "p" {
			return tables, fmt.Errorf("table %s has relpersistence %q, want logged", name, persistence)
		}
	}
	return tables, nil
}
