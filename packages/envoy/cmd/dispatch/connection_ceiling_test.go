package main

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

var dispatchProcessesRunning atomic.Int64

func requireConnectionCeiling(t *testing.T, databaseURL, binary string) (release func(), budget int) {
	t.Helper()
	processes := int(dispatchProcessesRunning.Add(1))
	var once sync.Once
	release = func() { once.Do(func() { dispatchProcessesRunning.Add(-1) }) }
	t.Cleanup(release)
	if binary != "" {
		ceiling := serverCeilingOf(t, databaseURL)
		share, err := testlimits.PoolBudget(ceiling.maxConnections, ceiling.reserved)
		if share > 0 || err != nil {
			if reads, _ := listsSetting(t, binary, "DISPATCH_TEST_POOL_BUDGET"); !reads {
				requireRoomAtProductionSizes(t, databaseURL, binary, processes)
				if err != nil {
					return release, 0
				}
				return release, share
			}
		}
	}
	return release, serverPoolBudget(t, databaseURL)
}

func serverPoolBudget(t *testing.T, databaseURL string) int {
	t.Helper()
	ceiling := serverCeilingOf(t, databaseURL)
	budget, err := testlimits.PoolBudget(ceiling.maxConnections, ceiling.reserved)
	if err != nil {
		t.Fatalf("this test would run Dispatch processes against a Postgres too small for the suite's smallest "+
			"pools: %v.", err)
	}
	return budget
}

func requireRoomAtProductionSizes(t *testing.T, databaseURL, binary string, processes int) {
	t.Helper()
	ceiling := serverCeilingOf(t, databaseURL)
	opened := processes * store.ConnectionsPerProcess
	need := opened + ceiling.reserved
	if ceiling.maxConnections >= need {
		return
	}
	suite := testlimits.ServerConnections + ceiling.reserved
	t.Fatalf("this start runs %s, a build that does not read DISPATCH_TEST_POOL_BUDGET, so it opens its pools at "+
		"its own production sizes whatever budget it is given. It would run %d Dispatch process(es) at once in "+
		"this test binary, which this check counts as %d connections, store.ConnectionsPerProcess=%d for each, "+
		"without the test hooks' listener each one holds (store.ConnectionsPerTestProcess=%d with it), against "+
		"a Postgres that allows %d with %d of them reserved for superusers. The server must allow at least %d "+
		"for this start; testlimits.ServerConnections plus the reserve, %d, counts all "+
		"testlimits.MaxProcessesAtOnce=%d processes the same way, beside testlimits.SuiteHeadroom=%d. "+
		"Restart the server with -c max_connections=%d or more.",
		binary, processes, opened, store.ConnectionsPerProcess, store.ConnectionsPerTestProcess,
		ceiling.maxConnections, ceiling.reserved, need, suite, testlimits.MaxProcessesAtOnce,
		testlimits.SuiteHeadroom, suite)
}

type serverCeiling struct {
	maxConnections, reserved int
}

var serverCeilings sync.Map

func serverCeilingOf(t *testing.T, databaseURL string) serverCeiling {
	t.Helper()
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		t.Fatalf("read the test database's URL: %v", err)
	}
	server := net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port)))
	read, ok := serverCeilings.Load(server)
	if !ok {
		read = readServerCeiling(t, config)
		serverCeilings.Store(server, read)
	}
	return read.(serverCeiling)
}

func readServerCeiling(t *testing.T, config *pgx.ConnConfig) serverCeiling {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the test database to read its connection ceiling: %v", err)
	}
	defer conn.Close(ctx)
	var ceiling serverCeiling
	if err := conn.QueryRow(ctx, "select current_setting('max_connections')::int, current_setting('superuser_reserved_connections')::int").
		Scan(&ceiling.maxConnections, &ceiling.reserved); err != nil {
		t.Fatalf("read the server's max_connections and superuser_reserved_connections: %v", err)
	}
	return ceiling
}

func requireProductionPools(t *testing.T, budget int, why string) {
	t.Helper()
	if budget == 0 {
		return
	}
	t.Fatalf("%s, so it needs production's pool sizes. The Postgres this test binary meets allows fewer than "+
		"testlimits.FullSizeServerConnections=%d beyond its superuser reserve, where testlimits.PoolBudget "+
		"answers a budget of %d connections. Run it against a server that allows "+
		"%d beyond its reserve, as every CI lane's does (.github/scripts/pg-connection-ceiling.sh).",
		why, testlimits.FullSizeServerConnections, budget, testlimits.FullSizeServerConnections)
}

// listsSetting answers whether binary's `settings` lists name, and whether that list could be read
// at all: a build from before the settings table, and so from before the testhooks tag, prints
// none. It reads each binary's list once.
func listsSetting(t *testing.T, binary, name string) (listed, read bool) {
	t.Helper()
	cached, ok := settingsListings.Load(binary)
	if !ok {
		command := exec.Command(binary, "settings")
		command.Dir = t.TempDir()
		command.Env = []string{"HOME=" + command.Dir}
		out, err := command.Output()
		cached, _ = settingsListings.LoadOrStore(binary, settingsListing{text: string(out), read: err == nil})
	}
	listing := cached.(settingsListing)
	return listing.read && strings.Contains(listing.text, `"`+name+`"`), listing.read
}

type settingsListing struct {
	text string
	read bool
}

var settingsListings sync.Map

func connectionRefusalCause(refused, databaseURL string, budget int) string {
	reason := "Postgres refused it a connection for too many clients (SQLSTATE " + pgerrcode.TooManyConnections + "):\n" + refused + "\n"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var allowed, open int
	config, err := store.ConnConfig(databaseURL)
	var conn *pgx.Conn
	if err == nil {
		conn, err = pgx.ConnectConfig(ctx, config)
	}
	if err == nil {
		defer conn.Close(ctx)
		err = conn.QueryRow(ctx, `
			select current_setting('max_connections')::int, count(*)
			from pg_stat_activity
			where backend_type = 'client backend' and pid <> pg_backend_pid()`).Scan(&allowed, &open)
	}
	if err != nil {
		return reason + fmt.Sprintf("Reading the server's max_connections and its open client backends failed too: %v", err)
	}
	opens := fmt.Sprintf("%d (store.ConnectionsPerTestProcess, production's pool sizes and the test hooks' listener)",
		store.ConnectionsPerTestProcess)
	if budget > 0 {
		opens = fmt.Sprintf("%d, the budget requireConnectionCeiling answered for its start on this server, or %d "+
			"(store.ConnectionsPerTestProcess, production's pool sizes and the test hooks' listener) where it "+
			"runs a build that does not read DISPATCH_TEST_POOL_BUDGET",
			budget, store.ConnectionsPerTestProcess)
	}
	return reason + fmt.Sprintf("The server allows max_connections=%d and has %d client backends open now "+
		"(pg_stat_activity), while %d other Dispatch process(es) of this test binary run, each of which may "+
		"open %s. The start's guard counts only those processes, at most testlimits.MaxProcessesAtOnce of them "+
		"(dispatchSlots), and reads only the server's max_connections and superuser reserve, not the slots in "+
		"use; the rest of the backends are this binary's own pools and the server's other clients. Free the "+
		"server's connections, or raise max_connections.",
		allowed, open, dispatchProcessesRunning.Load(), opens)
}

func serverInt(t *testing.T, conn *pgx.Conn, name string) int {
	t.Helper()
	var text string
	if err := conn.QueryRow(context.Background(), "select current_setting($1)", name).Scan(&text); err != nil {
		t.Fatalf("read the server's %s: %v", name, err)
	}
	value, err := strconv.Atoi(text)
	if err != nil {
		t.Fatalf("read the server's %s as a number: %q: %v", name, text, err)
	}
	return value
}
