package natshold_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestALoginGivesUpItsSharedReadOfTheHoldAfterHalfASecond(t *testing.T) {
	t.Parallel()
	config, err := pgxpool.ParseConfig("postgres://nobody@" + testport.Refused(t) + "/none?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.BeforeConnect = func(ctx context.Context, _ *pgx.ConnConfig) error {
		<-ctx.Done()
		return ctx.Err()
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	read := natshold.ReadTogether(pool, "public", 1)
	failed := make(chan time.Duration, 1)
	go func() {
		began := time.Now()
		if _, _, err := read(t.Context()); err == nil {
			t.Error("a read on a pool that never gets a connection answered no error")
		}
		failed <- time.Since(began)
	}()
	if took := testwait.Receive(t, "a read without a connection to end", failed); took < natshold.ReadDeadline || took > 20*natshold.ReadDeadline {
		t.Errorf("a login gave its read up after %s, want %s", took, natshold.ReadDeadline)
	}
}
