package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	databaseURL := testDatabaseURL(t)
	always := func(context.Context, pgxpool.ShouldPingParams) bool { return true }
	never := func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	for _, row := range []struct {
		name     string
		opts     []Option
		wantNil  bool
		wantPing bool
	}{
		{name: "copy policy", opts: []Option{WithShouldPing(always)}, wantPing: true},
		{name: "nil policy", opts: []Option{WithShouldPing(nil)}, wantNil: true},
		{name: "ordinary opener", wantNil: true},
		{name: "nil keeps an earlier explicit policy", opts: []Option{WithShouldPing(never), WithShouldPing(nil)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			database, err := Open(ctx, databaseURL, row.opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			config := database.Pool.Config()
			if row.wantNil {
				if config.ShouldPing != nil {
					t.Fatal("without a policy ShouldPing is not nil")
				}
				return
			}
			if config.ShouldPing == nil {
				t.Fatal("the explicit policy did not reach the pool")
			}
			bounded, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			for _, acquire := range []context.Context{ctx, bounded} {
				if got := config.ShouldPing(acquire, pgxpool.ShouldPingParams{IdleDuration: 0}); got != row.wantPing {
					t.Errorf("fresh or bounded acquire pings = %t, want %t", got, row.wantPing)
				}
			}
			if err := database.Pool.Ping(bounded); err != nil {
				t.Fatalf("bounded acquire: %v", err)
			}
		})
	}
}
