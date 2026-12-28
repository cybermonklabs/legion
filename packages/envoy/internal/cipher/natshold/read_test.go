package natshold_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

func testPool(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	pool, err := testpool.NewPool(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, parsed.Query().Get("search_path")
}

func TestTheHoldReadAnswersTheStoredRow(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	if _, found, err := natshold.Read(ctx, pool, schema); err != nil || found {
		t.Fatalf("Read of an empty table = found %v, %v; want not found and no error", found, err)
	}
	signedAt := time.Date(2026, 11, 20, 1, 2, 3, 4000, time.UTC)
	if _, err := pool.Exec(ctx, `insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 7, 'held', 'h-1', 'r', now(), 'operator', $1, 'c2ln')`, signedAt); err != nil {
		t.Fatal(err)
	}
	got, found, err := natshold.Read(ctx, pool, schema)
	if err != nil || !found {
		t.Fatalf("Read of a stored row = found %v, %v", found, err)
	}
	want := natshold.Reading{Gen: 7, Phase: "held", HoldID: "h-1", SignedAt: signedAt, Sig: "c2ln"}
	if !got.SignedAt.Equal(want.SignedAt) || got.Gen != want.Gen || got.Phase != want.Phase || got.HoldID != want.HoldID || got.Sig != want.Sig {
		t.Fatalf("Read = %+v, want %+v", got, want)
	}
	if _, _, err := natshold.Read(ctx, pool, schema+"_missing"); err == nil {
		t.Fatal("Read of a schema with no hold table answered no error")
	}
}

func TestEveryReadOfTheHoldRowRefusesANegativeGen(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	store := natshold.Store{Pool: pool, Schema: schema}
	if _, err := pool.Exec(ctx, `insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 0, 'released', '', 'r', now(), 'operator', now(), 'c2ln')`); err != nil {
		t.Fatal(err)
	}
	if row, found, err := store.Row(ctx); err != nil || !found || row.Gen != 0 {
		t.Fatalf("Row of a stored row at gen 0 = %+v, found %v, %v; want that row", row, found, err)
	}
	if snapshot, err := store.RowSnapshot(ctx); err != nil || snapshot.Row == nil || snapshot.Row.Gen != 0 {
		t.Fatalf("RowSnapshot of a stored row at gen 0 = %+v, %v; want that row", snapshot, err)
	}
	if _, err := pool.Exec(ctx, `alter table nats_hold rename to nats_hold_stored;
		create view nats_hold as select id, gen - 1 as gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig from nats_hold_stored`); err != nil {
		t.Fatal(err)
	}
	const refusal = "the hold row's gen is -1"
	if reading, found, err := natshold.Read(ctx, pool, schema); err == nil || !strings.Contains(err.Error(), refusal) || found || reading != (natshold.Reading{}) {
		t.Fatalf("Read of a row at gen -1 = %+v, found %v, %v; want nothing and an error naming %q", reading, found, err, refusal)
	}
	if row, found, err := store.Row(ctx); err == nil || !strings.Contains(err.Error(), refusal) || found || row != (natshold.Row{}) {
		t.Fatalf("Row of a row at gen -1 = %+v, found %v, %v; want no row and an error naming %q", row, found, err, refusal)
	}
	if snapshot, err := store.RowSnapshot(ctx); err == nil || !strings.Contains(err.Error(), refusal) || snapshot.Row != nil {
		t.Fatalf("RowSnapshot of a row at gen -1 = %+v, %v; want no row and an error naming %q", snapshot, err, refusal)
	}
}

func TestTheHoldReadEndsAtItsDeadline(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 1, 'released', 'h', 'r', now(), 'operator', now(), 'c2ln')`); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table nats_hold in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	done := make(chan error, 1)
	go func() {
		_, _, err := natshold.Read(ctx, pool, schema)
		done <- err
	}()
	err = testwait.Receive(t, "a read held behind an exclusive lock to return at its deadline of "+natshold.ReadDeadline.String(), done)
	elapsed := time.Since(started)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a read held behind an exclusive lock answered %v after %s, want its deadline's error", err, elapsed)
	}
	if elapsed < natshold.ReadDeadline {
		t.Fatalf("a read held behind an exclusive lock ended after %s, before its deadline of %s", elapsed, natshold.ReadDeadline)
	}
}
