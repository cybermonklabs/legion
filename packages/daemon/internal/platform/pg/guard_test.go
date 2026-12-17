package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"golang.org/x/tools/go/packages"
)

func TestEnvoysPoolAndTheDaemonsPoolRefuseANestedAcquireThroughOneGuard(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	raw, err := pgxpool.New(ctx, testdb.Database(t, "legion_pg_guard"))
	if err != nil {
		t.Fatal(err)
	}
	pool := Wrap(raw)
	t.Cleanup(pool.Close)
	tx, err := pool.BeginRaw(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if second, err := pool.BeginRaw(ctx, pgx.TxOptions{}); !errors.Is(err, poolguard.ErrNestedAcquire) {
		if second != nil {
			_ = second.Rollback(context.Background())
		}
		t.Fatalf("second acquire = %v, want ErrNestedAcquire", err)
	}
	var n int
	if err := pool.QueryRowText(ctx, "select 1").Scan(&n); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("query row while holding a connection = %v, want ErrNestedAcquire", err)
	}
	if _, err := pool.ExecText(ctx, "select 1"); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("exec while holding a connection = %v, want ErrNestedAcquire", err)
	}

	pkgs, err := packages.Load(&packages.Config{
		Dir:  testcheckout.In(t, "../../.."),
		Mode: packages.NeedName | packages.NeedImports | packages.NeedTypes,
	}, "github.com/sjawhar/envoy/internal/dispatch/store")
	if err != nil || len(pkgs) != 1 || len(pkgs[0].Errors) != 0 {
		t.Fatalf("load Envoy store: packages=%v error=%v", pkgs, err)
	}
	if pkgs[0].Imports["github.com/sjawhar/envoy/poolguard"] == nil {
		t.Fatal("Envoy store does not import the shared pool guard")
	}
	if pkgs[0].Types.Scope().Lookup("ErrNestedAcquire") != nil {
		t.Fatal("Envoy store declares a second nested-acquire error")
	}
}
