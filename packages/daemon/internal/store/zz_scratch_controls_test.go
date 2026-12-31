package store

// Scratch controls for INFRA-10310 (not for merge). Each test must FAIL at the fix: it shows that the meter still refuses.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

type controlRecording struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (r *controlRecording) Errorf(format string, args ...any) {
	r.mu.Lock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
	r.mu.Unlock()
	r.TB.Errorf(format, args...)
}

type controlTracer struct {
	*pgplan.Meter
	after func(ctx context.Context, conn *pgx.Conn, sql string)
}

type controlKey struct{}

func (c controlTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(c.Meter.TraceQueryStart(ctx, conn, data), controlKey{}, data.SQL)
}

func (c controlTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	c.Meter.TraceQueryEnd(ctx, conn, data)
	if sql, ok := ctx.Value(controlKey{}).(string); ok && data.Err == nil {
		c.after(ctx, conn, sql)
	}
}

func controlFixture(t *testing.T, seeds ...string) string {
	t.Helper()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_plan")
	seedDatabase(t, dsn, seeds...)
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pgplan.Seal(t, pool, "claims")
	pool.Close()
	return dsn
}

// Every measured run of LeftPods' custom form is planned again: the meter must refuse after its last run.
func TestScratchControlEveryRunPlannedAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := controlFixture(t, pgplan.ClaimsFixture, planSeed)
	recorded := &controlRecording{TB: t}
	meter := pgplan.New(recorded, "claims")
	discarded, runs := 0, 0
	st := meteredStore(t, dsn, controlTracer{Meter: meter, after: func(ctx context.Context, conn *pgx.Conn, sql string) {
		if !strings.HasPrefix(sql, "explain ") || !strings.HasSuffix(sql, "_custom") {
			return
		}
		if strings.HasPrefix(sql, "explain (analyze") {
			runs++
		}
		discarded++
		if _, err := conn.Exec(ctx, "discard plans", pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Errorf("discard plans: %v", err)
		}
	}})
	if _, err := st.LeftPods(ctx, "legion", "legion", []string{"done"}); err != nil {
		t.Fatal(err)
	}
	refused := 0
	for _, e := range recorded.errs {
		if strings.Contains(e, "PostgreSQL planned it again with a search of the indexes of claims in each of 3 runs") {
			refused++
		}
	}
	t.Logf("CONTROL every run planned again: discard plans after %d custom explains, %d measured runs, refusals %d of %d meter errors", discarded, runs, refused, len(recorded.errs))
	if refused != 1 || runs != 3 {
		t.Errorf("CONTROL BROKEN: want one refusal after 3 measured runs")
	}
}

// A statement whose function searches claims outside the plan's nodes: no planning, so the meter must refuse at once.
func TestScratchControlASearchOutsideThePlanIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := controlFixture(t, pgplan.ClaimsFixture, planSeed, `create function pgplan_hidden_read() returns bigint language plpgsql stable as $$
		begin
			return (select count(*) from claims where token = 'legion-legion-legion-7-implementer');
		end $$`)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	recorded := &controlRecording{TB: t}
	meter := pgplan.New(recorded, "claims")
	statement := &pgplan.Statement{SQL: "select token from claims where token = $1 and pgplan_hidden_read() >= 0", Args: []any{"legion-legion-legion-5-implementer"}}
	for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
		_, err := meter.MeasureWith(ctx, pool, statement, form, nil)
		t.Logf("CONTROL search outside the plan, %s form: %v", form, err)
		if err == nil || !strings.Contains(err.Error(), "did not plan it again") {
			t.Errorf("CONTROL BROKEN: the %s form was not refused as a search outside its plan: %v", form, err)
		} else {
			t.Errorf("CONTROL REFUSED (want this): %v", err)
		}
	}
}

// Planted index faults on the fixture's own rows: each must fail its bound.
func TestScratchControlPlantedIndexFaults(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]string{
		"a hash index on token beside claims_pkey": "create index claims_token_hash on claims using hash (token)",
		"claims_issue dropped":                     "drop index claims_issue",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runPlanRows(t, newPlanFixture(t, pgplan.ClaimsFixture, planSeed, fault), fixtureRows())
		})
	}
}
