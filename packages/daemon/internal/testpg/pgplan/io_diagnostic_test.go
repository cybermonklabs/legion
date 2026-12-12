package pgplan

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// ioDiagnosticOn is a database holding one claim, and an observer and a target backend on it.
func ioDiagnosticOn(t *testing.T) *ioDiagnostic {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.Database(t, "io_diag")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "create table claims(token text primary key, state text not null); insert into claims values ('fixture', 'working')", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	observer, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(observer.Release)
	target, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(target.Release)
	d := &ioDiagnostic{t: t, observer: observer, target: target, label: "smoke"}
	if err := d.start(ctx); err != nil {
		t.Fatal(err)
	}
	return d
}

// The positive control sees the target read the claim's heap row, claims_pkey and pg_class, each
// above the blank step.
func TestIODiagnosticControlsSeeCatalogAndClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := ioDiagnosticOn(t)
	blank, err := d.blank(ctx, "blank-control", "claims")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"table:public.claims", "index:public.claims_pkey"} {
		if value := blank[key]; value.total() != 0 {
			t.Fatalf("the blank step read %s: %+v", key, value)
		}
	}
	if err := d.positive(ctx, blank, "fixture", false); err != nil {
		t.Fatal(err)
	}
}

// The same positive control fails where the target keeps its transaction open across the second
// reading: PostgreSQL holds its counts until it is idle outside a transaction. This is what left
// the earlier probe, which read inside the write pair's transaction, unable to see any relation.
func TestIODiagnosticPositiveControlFailsWhileTheTargetHoldsItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := ioDiagnosticOn(t)
	blank, err := d.blank(ctx, "blank-control", "claims")
	if err != nil {
		t.Fatal(err)
	}
	err = d.positive(ctx, blank, "fixture", true)
	if err == nil || !strings.Contains(err.Error(), "positive control did not exceed blank for table:public.claims") {
		t.Fatalf("the positive control read with the transaction open returned %v, want it to see no read of claims", err)
	}
	t.Logf("held transaction, as intended: %v", err)
}

// The probe repeats a measured write pair on a new backend of a new copy, replay included, and
// attributes its cold reading to claims.
func TestIODiagnosticProbeMatchesTheMeasuredWrite(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_WAKE_IO_DIAG") != "1" {
		t.Fatal("the I/O diagnostic hook is not enabled")
	}
	ctx := context.Background()
	template := liveTemplate(t,
		"alter table claims add column failure text not null default ''",
		"insert into claims(token, project, tree, issue, state) values ('fixture', 'p', 'T', 'I', 'working')",
		"insert into declines(issue) values ('I')")
	meter := New(t, "claims", WritesOn(writesOn(template)))
	pool := onePool(t, Copy(t, template), meter)
	inTx(t, pool, meter, func(tx pgx.Tx) {
		query(t, tx, "select issue from declines where issue = $1", "I")
		exec(t, tx, "update claims set failure = $2 where token = $1", "fixture", "changed")
	})
	var statement *Statement
	for _, sent := range meter.Statements() {
		t.Logf("measured (writes %t): %s", sent.Writes, sent.SQL)
		if sent.Writes {
			statement = sent
		}
	}
	if statement == nil {
		t.Fatal("the meter measured no write")
	}
	replaysDeclines := false
	for _, sent := range statement.replay {
		t.Logf("replayed: %s", sent.sql)
		replaysDeclines = replaysDeclines || strings.Contains(sent.sql, "from declines")
	}
	if !replaysDeclines {
		t.Fatal("the write does not replay the read of declines")
	}
	if _, err := meter.MeasureWriteTwice(ctx, statement, Generic); err != nil {
		t.Fatal(err)
	}
	if len(meter.ioResults) != 1 {
		t.Fatalf("the probe ran %d times, want once", len(meter.ioResults))
	}
	result := meter.ioResults[0]
	if result.coldNet["table:public.claims"].total() == 0 {
		t.Fatalf("the probe attributed no cold read to claims: %+v", result.coldNet)
	}
	t.Logf("probe readings %d and %d blocks, each equal to the write pair's", result.plans[0].total(), result.plans[1].total())
}
