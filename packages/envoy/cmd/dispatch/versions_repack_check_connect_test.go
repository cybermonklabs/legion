package main

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var gaveUpTries = regexp.MustCompile(`gave up connecting to the source after (\d+) tries`)

type freeOnRefusal struct {
	strings.Builder
	conn *pgx.Conn
	once sync.Once
}

func (w *freeOnRefusal) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "refused try 1 for the login's connection limit") {
		w.once.Do(func() { _ = w.conn.Close(context.Background()) })
	}
	return w.Builder.Write(p)
}

// TestConnectSourceWaitsForAFreeConnectionOfItsLogin: while both connections the source's login
// may hold are taken, connectSource waits between tries, says so on errOut, and takes the first
// connection freed; it gives up once another wait would pass its bound, naming its tries and the
// bound; and a refusal for another cause, a database that does not exist, ends it at the first try.
func TestConnectSourceWaitsForAFreeConnectionOfItsLogin(t *testing.T) {
	t.Parallel()
	source := storetest.Open(t)
	login := repackReaderURL(t, source, nil)
	ctx := context.Background()
	held := make([]*pgx.Conn, 2)
	for i := range held {
		conn, err := pgx.Connect(ctx, login.String())
		if err != nil {
			t.Fatalf("hold connection %d of the login: %v", i+1, err)
		}
		held[i] = conn
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
	}
	const wait = 100 * time.Millisecond

	t.Run("all held past the bound: it gives up, naming its tries and the bound", func(t *testing.T) {
		var errOut strings.Builder
		conn, err := connectSource(ctx, login.String(), time.Second, wait, &errOut)
		if err == nil {
			_ = conn.Close(ctx)
			t.Fatalf("connectSource connected while both of the login's connections were held")
		}
		match := gaveUpTries.FindStringSubmatch(err.Error())
		if match == nil || !strings.Contains(err.Error(), "--connect-for 1s") {
			t.Fatalf("connectSource's error is %q, want it to name its tries and the bound --connect-for 1s", err)
		}
		tries, _ := strconv.Atoi(match[1])
		if tries < 2 {
			t.Errorf("connectSource gave up after %d tries within a bound of 1s and waits of 100ms, want 2 or more", tries)
		}
		if again := strings.Count(errOut.String(), "for the login's connection limit; trying again in 100ms"); again != tries-1 {
			t.Errorf("connectSource said it would try again %d times before its %d tries, want %d:\n%s", again, tries, tries-1, errOut.String())
		}
	})

	t.Run("a connection freed after a refusal is taken on a later try", func(t *testing.T) {
		errOut := &freeOnRefusal{conn: held[0]}
		conn, err := connectSource(ctx, login.String(), 10*time.Second, wait, errOut)
		if err != nil {
			t.Fatalf("connectSource once a connection was freed: %v", err)
		}
		defer func() { _ = conn.Close(ctx) }()
		if !strings.Contains(errOut.String(), "refused try 1 for the login's connection limit") {
			t.Errorf("connectSource connected without being refused first:\n%s", errOut.String())
		}
	})

	t.Run("a database that does not exist ends it at the first try", func(t *testing.T) {
		missing := *login
		missing.Path = "/no_such_database_" + login.User.Username()
		var errOut strings.Builder
		conn, err := connectSource(ctx, missing.String(), 10*time.Second, wait, &errOut)
		if err == nil {
			_ = conn.Close(ctx)
			t.Fatalf("connectSource connected to a database that does not exist")
		}
		if !strings.Contains(err.Error(), "does not exist") {
			t.Errorf("connectSource's error is %q, want the server's refusal of the missing database", err)
		}
		if errOut.Len() != 0 {
			t.Errorf("connectSource waited before answering a refusal of the database: %q", errOut.String())
		}
	})
}

// TestTheRepackCheckScratchSessionRunsWithNoStatementTimeout: on a database whose role starts
// every session at the 30 s default of migration 20261224031500_role_statement_timeout, as the
// repack check's scratch database does once migrated, a session store.Connect opens runs under
// that default, and the scratch session connectScratch opens runs with none, in every statement
// after it, so the copy and the vacuum full of a production-size scratch database are not cut
// at 30 s.
func TestTheRepackCheckScratchSessionRunsWithNoStatementTimeout(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.Open(t).Pool.Config().ConnString()
	ctx := context.Background()
	bare, err := store.Connect(ctx, databaseURL, "a session of the role")
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}
	defer func() { _ = bare.Close(ctx) }()
	if got := storetest.StatementTimeoutIn(t, bare, "on a session store.Connect opens"); got != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on a session store.Connect opens, want the role's default %s, or this test reads nothing", got, store.RoleStatementTimeout)
	}
	scratch, err := connectScratch(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connectScratch: %v", err)
	}
	defer func() { _ = scratch.Close(ctx) }()
	if got := storetest.StatementTimeoutIn(t, scratch, "on the scratch session"); got != 0 {
		t.Errorf("statement_timeout = %s on the scratch session, want 0, so no statement of the repack check's copy or vacuum is cut at the role's default", got)
	}
}
