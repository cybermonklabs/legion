package pgplan

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestIODiagnosticControlsSeeCatalogAndClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testdb.Database(t, "io_diag")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "create table claims(token text primary key, failure text not null); insert into claims values ('fixture', 'fixture failure')", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	observer, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Release()
	if _, err := observer.Exec(ctx, "set track_io_timing = off; set stats_fetch_consistency = none", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	target, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Release()
	if _, err := target.Exec(ctx, "set track_io_timing = off", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	tx, err := target.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	d := &ioDiagnostic{t: t, observer: observer, label: "smoke"}
	if err := d.control(ctx, tx, "fixture"); err != nil {
		t.Fatal(err)
	}
}
