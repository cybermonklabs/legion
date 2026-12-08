package testdb

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bounded, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	check := func(t *testing.T, pool *pgxpool.Pool, copied bool) {
		t.Helper()
		config := pool.Config()
		if !copied {
			if config.ShouldPing != nil {
				t.Fatal("without a copy policy ShouldPing is not nil")
			}
			return
		}
		if config.ShouldPing == nil {
			t.Fatal("the copy policy did not reach the pool")
		}
		for _, acquire := range []context.Context{ctx, bounded} {
			if !config.ShouldPing(acquire, pgxpool.ShouldPingParams{IdleDuration: 0}) {
				t.Fatal("the copy policy refuses a fresh or bounded acquire")
			}
		}
	}
	for _, row := range []struct {
		name      string
		configure func(*pgxpool.Config)
	}{
		{"copy policy", PingEveryAcquireForTest},
		{"nil policy", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Run("NewPoolConfiguredForTest", func(t *testing.T) {
				const dsn = "postgres://copy_policy@127.0.0.1:1/postgres?sslmode=disable"
				pool, err := NewPoolConfiguredForTest(ctx, dsn, row.configure)
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				check(t, pool, row.configure != nil)
			})
			t.Run("Template admin pool", func(t *testing.T) {
				if os.Getenv("LEGION_TEST_PG_DSN") == "" {
					t.Skip(SkipMessage)
				}
				var fixture Template
				if err := fixture.SetCopyPolicy(row.configure); err != nil {
					t.Fatal(err)
				}
				code := fixture.Main("legion_testdb_copy_policy", func(context.Context, string) error { return nil }, func() int {
					if !t.Run("clone", func(t *testing.T) {
						fixture.Clone(t, "legion_testdb_copy_policy_clone")
						check(t, fixture.admin, row.configure != nil)
						if err := fixture.admin.Ping(bounded); err != nil {
							t.Fatalf("bounded admin acquire: %v", err)
						}
					}) {
						return 1
					}
					return 0
				})
				if code != 0 {
					t.Fatalf("template lifecycle returned %d, want 0", code)
				}
			})
		})
	}
}

func TestTheCopyPolicyIsSetOnceBeforeTheHarnessStarts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		configure func(*pgxpool.Config)
	}{
		{"nil policy", nil},
		{"copy policy", PingEveryAcquireForTest},
	} {
		t.Run(row.name, func(t *testing.T) {
			var fixture Template
			if err := fixture.SetCopyPolicy(row.configure); err != nil {
				t.Fatalf("first policy: %v", err)
			}
			if err := fixture.SetCopyPolicy(PingEveryAcquireForTest); err == nil {
				t.Fatal("a second policy was accepted")
			}
			if (fixture.CopyPolicy() == nil) != (row.configure == nil) {
				t.Fatal("the refused setter changed the original policy")
			}
		})
	}
	var initialized Template
	code := initialized.Main("legion_testdb_unused", func(context.Context, string) error { return nil }, func() int {
		if err := initialized.SetCopyPolicy(PingEveryAcquireForTest); err == nil {
			t.Error("a policy was accepted after Template.Main started")
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("template lifecycle returned %d, want 0", code)
	}
	if initialized.CopyPolicy() != nil {
		t.Fatal("the late setter changed the initialized template's policy")
	}
}
