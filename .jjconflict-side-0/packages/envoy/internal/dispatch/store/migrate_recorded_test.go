package store

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type countingStatements struct {
	text  string
	count atomic.Int64
}

func (c *countingStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == c.text {
		c.count.Add(1)
	}
	return ctx
}

func (c *countingStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func countingPool(counter *countingStatements) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) { config.ConnConfig.Tracer = counter }
}

func TestABootJudgesOnlyTheMigrationsItsPrepareDidNotReadAsRecorded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	judged := &countingStatements{text: appliedCheck}
	store := openIsolatedStoreWithPool(t, countingPool(judged))
	set := fstest.MapFS{
		"migrations/0001_a.up.sql": {Data: []byte("create table a (id int)")},
		"migrations/0002_b.up.sql": {Data: []byte("create table b (id int)")},
		"migrations/0003_c.up.sql": {Data: []byte("create table c (id int)")},
		"migrations/0004_d.up.sql": {Data: []byte("create table d (id int)")},
		"migrations/0005_e.up.sql": {Data: []byte("create table e (id int)")},
	}

	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("the first migrate: %v", err)
	}
	if got := judged.count.Load(); got != int64(len(set)) {
		t.Fatalf("the first migrate judged %d migrations; want one for each of the %d it applied: appliedCheck is not the statement the runner sends, so the counts below prove nothing", got, len(set))
	}
	if got := recordedVersionCount(t, store); got != len(set) {
		t.Fatalf("schema_migrations holds %d rows after the first migrate; want %d", got, len(set))
	}

	judged.count.Store(0)
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("the second migrate: %v", err)
	}
	if got := judged.count.Load(); got != 0 {
		t.Errorf("a boot of a database that records every migration judged %d of them; want none: the prepare read them all as recorded", got)
	}
	if got := recordedVersionCount(t, store); got != len(set) {
		t.Errorf("schema_migrations holds %d rows after the second migrate; want the same %d", got, len(set))
	}

	grown := fstest.MapFS{"migrations/0006_f.up.sql": {Data: []byte("create table f (id int)")}}
	for name, file := range set {
		grown[name] = file
	}
	judged.count.Store(0)
	if err := store.migrate(ctx, grown); err != nil {
		t.Fatalf("the migrate of the grown set: %v", err)
	}
	if got := judged.count.Load(); got != 1 {
		t.Errorf("the migrate of a set with one migration more judged %d of them; want the one it applies", got)
	}
	if got := recordedVersionCount(t, store); got != len(grown) {
		t.Errorf("schema_migrations holds %d rows after the grown set; want %d: the new migration was not applied", got, len(grown))
	}
	var made bool
	if err := store.Pool.QueryRow(ctx, "select to_regclass('f') is not null").Scan(&made); err != nil {
		t.Fatalf("look for what 0006 makes: %v", err)
	}
	if !made {
		t.Errorf("table f is not there: the boot skipped a migration its prepare did not read as recorded")
	}
}

func recordedVersionCount(t *testing.T, store *Store) int {
	t.Helper()
	var rows int
	if err := store.Pool.QueryRow(context.Background(), "select count(*) from schema_migrations").Scan(&rows); err != nil {
		t.Fatalf("count the recorded versions: %v", err)
	}
	return rows
}
