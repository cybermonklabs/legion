package store

import (
	"context"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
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

func TestGitHubRoleAppMigrationKeepsEarlierStepsUnpinned(t *testing.T) {
	ctx := t.Context()
	s := emptySchemaStore(t)
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	before := fstest.MapFS{}
	for _, migration := range migrations {
		if migration.Version <= 79 {
			before["migrations/"+migration.Name] = &fstest.MapFile{Data: []byte(migration.SQL)}
		}
	}
	if err := s.migrate(ctx, before); err != nil {
		t.Fatalf("migrate through 0079: %v", err)
	}
	var id string
	if err := s.Pool.QueryRow(ctx, `with launcher as (
		insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
		values (gen_random_uuid(), 'ada@example.com', 'example-service', 'devbox', 'test-role-app-key', '{}', now() + interval '1 hour')
		returning id
	) insert into enrollments (id, kind, runtime_id, thumbprint, launcher_credential_id, lease_expires_at)
	select gen_random_uuid(), 'session', 'test-role-app', 'test-role-app-session-key', id, now() + interval '1 hour' from launcher
	returning id`).Scan(&id); err != nil {
		t.Fatalf("seed an enrollment: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `insert into github_role_steps (enrollment_id, step, role, active) values ($1,'first','reviewer',true)`, id); err != nil {
		t.Fatalf("write a step before the App migration: %v", err)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the database: %v", err)
	}
	check := func(wantStep string) {
		t.Helper()
		var step, role string
		var active bool
		var appID int64
		var appStep string
		if err := s.Pool.QueryRow(ctx, `select step, role, active, app_id, app_id_step from github_role_steps where enrollment_id=$1`, id).
			Scan(&step, &role, &active, &appID, &appStep); err != nil {
			t.Fatalf("read the step after upgrade: %v", err)
		}
		if step != wantStep || role != "reviewer" || !active || (appStep == step && appID != 0) {
			t.Fatalf("upgraded step = %q %q, active %t, App %d for step %q; want %q reviewer, active and without an App", step, role, active, appID, appStep, wantStep)
		}
	}
	check("first")
	if _, err := s.Pool.Exec(ctx, `update github_role_steps set app_id=123456, app_id_step=step where enrollment_id=$1`, id); err != nil {
		t.Fatalf("pin the first step's App as the new broker does: %v", err)
	}
	if _, err := s.Pool.Exec(ctx, `insert into github_role_steps (enrollment_id, step, role, active) values ($1,'second','reviewer',true)
		on conflict (enrollment_id) do update set step=excluded.step, role=excluded.role, active=true`, id); err != nil {
		t.Fatalf("write a step with the earlier schema's statement: %v", err)
	}
	check("second")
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
