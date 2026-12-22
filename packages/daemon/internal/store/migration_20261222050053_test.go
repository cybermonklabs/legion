package store

import "testing"

const outboxLaneMigrationVersion = 20261222050053

func TestMigration20261222050053AddsANullableLaneWithNoDefault(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, outboxLaneMigrationVersion-1)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'LEGION-8410', '{}', 0, now(), '')`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := st.Pool().QueryRow(ctx, `select lane from outbox limit 1`).Scan(&before); err == nil {
		t.Fatal("lane existed before the migration")
	}
	migrateThrough(t, st, outboxLaneMigrationVersion)
	var lane *string
	if err := st.Pool().QueryRow(ctx, `select lane from outbox where issue = 'LEGION-8410'`).Scan(&lane); err != nil || lane != nil {
		t.Fatalf("old row lane = %v, %v; want null", lane, err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'LEGION-8411', '{}', 0, now(), '')`); err != nil {
		t.Fatalf("insert with the old column list: %v", err)
	}
	if err := st.Pool().QueryRow(ctx, `select lane from outbox where issue = 'LEGION-8411'`).Scan(&lane); err != nil || lane != nil {
		t.Fatalf("old writer's lane = %v, %v; want null", lane, err)
	}
	var nullable string
	var def *string
	if err := st.Pool().QueryRow(ctx, `select is_nullable, column_default from information_schema.columns
		where table_schema = current_schema() and table_name = 'outbox' and column_name = 'lane'`).Scan(&nullable, &def); err != nil {
		t.Fatal(err)
	}
	if nullable != "YES" || def != nil {
		t.Fatalf("lane nullable = %s, default = %v; want YES and null", nullable, def)
	}
}
