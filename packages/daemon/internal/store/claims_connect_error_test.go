package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/testpool"
)

func TestTheOwedWriteErrorsOfAnUnreachableDatabaseCarryNoSQLSTATE(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := testpool.NewPool(ctx, "postgres://legion:secret@127.0.0.1:1/legion")
	if err != nil {
		t.Fatalf("build a pool at an address nothing listens on: %v", err)
	}
	defer pool.Close()
	s := &Store{pool: NewPool(pool)}

	_, err = s.PutClaim(ctx, tmuxClaim("legion-LEGION-209-implementer"))

	if err == nil {
		t.Fatal("the claim write succeeded; nothing listens on 127.0.0.1:1, so it had no server to write to")
	}
	if !strings.HasPrefix(err.Error(), "put claim ") {
		t.Errorf("the write failed with %q, want the %q prefix the incident's log line carried", err, "put claim ")
	}
	var connErr *pgconn.ConnectError
	if !errors.As(err, &connErr) {
		t.Errorf("the write failed with %T, want a *pgconn.ConnectError to unwrap from it", err)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		t.Errorf("a server error unwraps from the write as %v (SQLSTATE %s); no server answered it", pgErr, pgErr.Code)
	}
	if pgconn.SafeToRetry(err) {
		t.Error("pgconn.SafeToRetry is true for a dial that was refused; the rule that owes this write cannot be built on it")
	}
}
