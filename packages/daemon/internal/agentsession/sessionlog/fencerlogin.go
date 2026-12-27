package sessionlog

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// TestingTB is the part of testing.TB this package's helpers need, so a production build carries
// no test framework.
type TestingTB interface {
	Helper()
	Cleanup(func())
	Fatalf(format string, args ...any)
}

// OpenFencerForTest opens a second log on a fresh login that holds agentsession_fencer and
// nothing else, so a test exercises the fence grants rather than the owner's rights.
func OpenFencerForTest(tb TestingTB, ctx context.Context, admin *PG, dsn string) *PG {
	tb.Helper()
	return OpenLoginForTest(tb, ctx, admin, dsn, "agentsession_fencer")
}

// OpenLoginForTest opens a second log on a fresh login that holds one role and nothing else, so
// a test sees the grants that role carries rather than the owner's. admin must be a log opened
// on a role that may create a login.
func OpenLoginForTest(tb TestingTB, ctx context.Context, admin *PG, dsn, role string) *PG {
	tb.Helper()
	name := "agentsession_test_" + hex.EncodeToString(uuid.New().NodeID())
	password := hex.EncodeToString(uuid.New().NodeID())
	if err := admin.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(fmt.Sprintf(
			`create role %s login password '%s' in role %s`, name, password, role)))
		return err
	}); err != nil {
		tb.Fatalf("create the %s login: %v", role, err)
	}
	tb.Cleanup(func() {
		drop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = admin.pool.Write(drop, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write("drop role "+name))
			return err
		})
	})
	u, err := url.Parse(dsn)
	if err != nil {
		tb.Fatalf("parse the database address: %v", err)
	}
	u.User = url.UserPassword(name, password)
	login, err := Open(ctx, u.String(), Config{Lease: time.Minute, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		tb.Fatalf("open the %s login: %v", role, err)
	}
	tb.Cleanup(login.Close)
	return login
}
