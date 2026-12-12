package pgplan

import (
	"context"
	"os"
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
	d := &ioDiagnostic{t: t, observer: observer, label: "smoke"}
	if err := d.control(ctx, target, "fixture"); err != nil {
		t.Fatal(err)
	}
}

func TestIODiagnosticProbeMatchesTheMeasuredWrite(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_WAKE_IO_DIAG") != "1" {
		t.Fatal("the I/O diagnostic hook is not enabled")
	}
	ctx := context.Background()
	template := liveTemplate(t,
		"alter table claims add column failure text not null default ''",
		"insert into claims(token, project, tree, issue, state) values ('fixture', 'p', 'T', 'I', 'working')")
	meter := New(t, "claims", WritesOn(writesOn(template)))
	pool := onePool(t, Copy(t, template), nil)
	inTx(t, pool, meter, func(tx pgx.Tx) {
		exec(t, tx, "update claims set failure = $2 where token = $1", "fixture", "changed")
	})
	statement := onlyStatement(t, meter)
	if _, err := meter.MeasureWriteTwice(ctx, statement, Generic); err != nil {
		t.Fatal(err)
	}
}
