package store

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate/pgmigratetest"
)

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
				_, exists := tables[name]
				if existed && !exists {
					t.Fatalf("migration removed replay table %s", name)
				}
				if exists {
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

// Version 78 is 0078_numbered_oauth_uses, which the eleven releases legion-envoy-v65.8.0 through
// v67.4.1 shipped, each with the same file, and cybermonklabs/legion#18103 withdrew. A database those
// releases migrated records it and refuses any other file of version 78, so the version stays taken
// (pgmigrate's cmd/edited-migrations names it too) and the set goes on past it. legion-envoy-v64.9.0
// and v65.7.0 end at 77.
const withdrawnVersion = 78

// Version 79 is the group members' migration of cybermonklabs/legion#19173, which the owner of these
// numbers gave it and which merges after #18540's 0080_access_losses: the set goes on at 80 without
// it until it merges.
const pendingVersion = 79

var migrationGaps = pgmigratetest.Gaps{Withdrawn: []int{withdrawnVersion}, Pending: []int{pendingVersion}}

func TestMigrationVersionsRunOneToNWithVersion78TakenAnd79Pending(t *testing.T) {
	t.Parallel()
	if err := pgmigratetest.CheckNumberedOneToN(migrationFiles, "migrations", migrationGaps); err != nil {
		t.Fatalf("the shipped set: %v", err)
	}
	set := shippedSet(t, func(int) bool { return true })
	if err := pgmigratetest.CheckNumberedOneToN(set, "migrations", pgmigratetest.Gaps{}); err == nil || !strings.Contains(err.Error(), "is numbered 80 where 78 comes next") {
		t.Errorf("control, the shipped set with no gap: %v; want the gap at 78 refused", err)
	}
	if err := pgmigratetest.CheckNumberedOneToN(set, "migrations", pgmigratetest.Gaps{Withdrawn: []int{withdrawnVersion}}); err == nil || !strings.Contains(err.Error(), "is numbered 80 where 79 comes next") {
		t.Errorf("control, the shipped set with no version pending: %v; want the gap at 79 refused", err)
	}
	withPending := shippedSet(t, func(int) bool { return true })
	withPending["migrations/0079_group_members.up.sql"] = &fstest.MapFile{Data: []byte("select 79")}
	if err := pgmigratetest.CheckNumberedOneToN(withPending, "migrations", migrationGaps); err != nil {
		t.Errorf("the shipped set with the pending version's file: %v; want it taken", err)
	}
	set["migrations/0078_another.up.sql"] = &fstest.MapFile{Data: []byte("select 78")}
	if err := pgmigratetest.CheckNumberedOneToN(set, "migrations", migrationGaps); err == nil || !strings.Contains(err.Error(), "0078_another.up.sql is numbered 78, which stays taken") {
		t.Errorf("control, a file of version 78: %v; want it refused", err)
	}
}

// shippedSet copies the forward migrations of the shipped set whose version keep admits.
func shippedSet(t *testing.T, keep func(version int) bool) fstest.MapFS {
	t.Helper()
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the shipped set: %v", err)
	}
	set := fstest.MapFS{}
	for _, migration := range migrations {
		if !keep(migration.Version) {
			continue
		}
		text, err := fs.ReadFile(migrationFiles, "migrations/"+migration.Name)
		if err != nil {
			t.Fatalf("read %s: %v", migration.Name, err)
		}
		set["migrations/"+migration.Name] = &fstest.MapFile{Data: text}
	}
	return set
}
