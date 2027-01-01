package store

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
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

// An older image's process leaves nothing that proves its exit. The activation migration refuses
// to run over a silent process, whose row would otherwise block every later activation.
func TestPolicyActivationRefusesADatabaseWithASilentProcess(t *testing.T) {
	ctx := context.Background()
	s := emptySchemaStore(t)
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	const activation = "0087_policy_activation.up.sql"
	older, newer := fstest.MapFS{}, fstest.MapFS{}
	for _, migration := range migrations {
		name := "migrations/" + migration.Name
		file := &fstest.MapFile{Data: []byte(migration.SQL)}
		newer[name] = file
		if migration.Name == activation {
			break
		}
		older[name] = file
	}
	if len(newer) != len(older)+1 {
		t.Fatalf("migration set is missing %s", activation)
	}
	if err := s.migrate(ctx, older); err != nil {
		t.Fatalf("migrate to the schema of the older image: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `insert into policy_addresses (serves, registered_at) values ('https://a', clock_timestamp());
		insert into policy_replicas (process, serves, profile_generation, profile_file_digest, configuration_digest, snapshot_digest, serving, seen_at, live_for)
		values ('beats', 'https://a', 1, 'one', 'c', 's', true, clock_timestamp(), interval '1 hour'),
			('fell-silent', 'https://a', 1, 'one', 'c', 's', true, clock_timestamp() - interval '20 seconds', interval '15 seconds')`); err != nil {
		t.Fatalf("record two processes of the older image: %v", err)
	}

	err = s.migrate(ctx, newer)
	if err == nil || !strings.Contains(err.Error(), "fell-silent at https://a") || strings.Contains(err.Error(), "beats at https://a") {
		t.Fatalf("migrate over a silent process = %v; want it refused, naming fell-silent alone", err)
	}
	upgraded := func() (upgraded bool, processes int) {
		t.Helper()
		if err := s.Pool.QueryRow(ctx, `select exists (select from information_schema.columns
			where table_schema = current_schema() and table_name = 'policy_replicas' and column_name = 'exit_lock'),
			(select count(*) from policy_replicas)`).Scan(&upgraded, &processes); err != nil {
			t.Fatal(err)
		}
		return upgraded, processes
	}
	if after, processes := upgraded(); after || processes != 2 {
		t.Fatalf("after the refusal the table is upgraded: %t, with %d processes; want the older image's table and both", after, processes)
	}

	if _, err := s.Pool.Exec(ctx, `update policy_replicas set seen_at = clock_timestamp() where process = 'fell-silent'`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx, newer); err != nil {
		t.Fatalf("migrate once both processes beat: %v", err)
	}
	if after, processes := upgraded(); !after || processes != 2 {
		t.Fatalf("after the migration the table is upgraded: %t, with %d processes; want it upgraded with both", after, processes)
	}

	// Nobody recorded when these two registered. The older image's next process is recorded with its time.
	if _, err := s.Pool.Exec(ctx, `insert into policy_replicas (process, serves, profile_generation, profile_file_digest, configuration_digest, snapshot_digest, serving, seen_at, live_for)
		values ('later', 'https://a', 1, 'one', 'c', 's', true, clock_timestamp(), interval '1 hour')`); err != nil {
		t.Fatalf("record one more process of the older image: %v", err)
	}
	inventory, err := s.PolicyInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, address := range inventory.Addresses {
		for _, process := range address.Processes {
			registered[process.Process] = !process.RegisteredAt.IsZero() && process.RegisteredAt.After(inventory.CompleteFrom)
		}
	}
	if want := map[string]bool{"beats": false, "fell-silent": false, "later": true}; !maps.Equal(registered, want) {
		t.Errorf("the processes registered at a recorded time after the migration: %v; want %v", registered, want)
	}
	if inventory.CompleteFrom.IsZero() || inventory.CompleteTo.Before(inventory.CompleteFrom) || len(inventory.Ended) != 0 {
		t.Errorf("after the migration the record covers %s to %s with the ends %v; want it to begin at the migration, with none", inventory.CompleteFrom, inventory.CompleteTo, inventory.Ended)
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
