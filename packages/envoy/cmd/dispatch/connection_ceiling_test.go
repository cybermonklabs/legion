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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
)

// Every Dispatch process a test starts against one Postgres may open testlimits.ConnectionsPerProcess
// connections at production's pool sizes, and one more for the test hooks' listener, beside the
// slots Postgres reserves for superusers. A server that allows fewer than the processes open does
// not fail where the arithmetic is wrong. It fails later and elsewhere: a room that cannot take a
// connection (503 DOC_SERVICE_UNAVAILABLE), a socket dropped mid-read, a lease that cannot be
// taken, or a process that exits before it is healthy. Each has `FATAL: remaining connection slots
// are reserved for roles with the SUPERUSER attribute` (SQLSTATE 53300) in its own log, and nothing
// in the failure names the cause.
//
// So the count never passes testlimits.MaxProcessesAtOnce, which every CI lane's server is sized
// from: every start first takes one of that many slots (dispatchSlots), where a first start waits
// for a free one. And a server that allows less than testlimits.FullSizeServerConnections beyond
// its superuser reserve, such as a pod's test server (legion-testpg's), cannot serve that many
// processes at production's pool sizes, the test hooks' listener counted, so
// requireConnectionCeiling checks each start against the server it meets.
//
// Each check reads max_connections, not the slots in use: a server whose slots other clients hold
// (this binary's own pools, another test binary, any other program) passes it and refuses the
// process later. A process that exits before it is healthy on such a refusal fails its test
// naming the server's max_connections and the client backends open on it
// (connectionRefusalCause).
//
// dispatchProcessesRunning is the count of this test binary's running Dispatch processes. A process
// counts from its start until it exits, which is what it holds connections for.
var dispatchProcessesRunning atomic.Int64

// requireConnectionCeiling counts one more Dispatch process running in this test binary, checks
// that the server can serve it, and answers the connection budget for the start, where zero is
// none: zero where the server allows production's pool sizes, and otherwise testlimits.PoolBudget's.
// binary is the build the start runs where the test
// names one (dispatchOptions.Binary), this tree's own build among them (twoBuilds.startCurrent),
// and empty where the test names no build, whose start runs this tree's build, which reads
// DISPATCH_TEST_POOL_BUDGET. A start of a build that does not read it (readsPoolBudget), on a
// server that would scale the pools or is too small for even the smallest, is checked only by
// requireRoomAtProductionSizes, against the count this process's addition came to, this process
// among them; on a server too small for the smallest pools its budget is zero. Every other start
// is refused on a server too small for the suite's smallest pools (serverPoolBudget). Every start
// takes a slot of dispatchSlots first (dispatchSlots.take), so the count never passes
// testlimits.MaxProcessesAtOnce. It answers too the release that takes the process off the count,
// which the caller runs once the process has exited; the test's cleanup runs it too, for a start
// that never ran a process, and only the first call counts.
func requireConnectionCeiling(t *testing.T, databaseURL, binary string) (release func(), budget int) {
	t.Helper()
	processes := int(dispatchProcessesRunning.Add(1))
	var once sync.Once
	release = func() { once.Do(func() { dispatchProcessesRunning.Add(-1) }) }
	t.Cleanup(release)
	if binary != "" {
		ceiling := serverCeilingOf(t, databaseURL)
		share, err := testlimits.PoolBudget(ceiling.maxConnections, ceiling.reserved)
		if (share > 0 || err != nil) && !readsPoolBudget(t, binary) {
			requireRoomAtProductionSizes(t, databaseURL, binary, processes)
			if err != nil {
				return release, 0
			}
			return release, share
		}
	}
	return release, serverPoolBudget(t, databaseURL)
}

// serverPoolBudget is the connection budget each Dispatch process gets on the Postgres databaseURL
// is on (testlimits.PoolBudget): zero where the server allows production's pool sizes. It refuses
// the test on a server too small for the suite's smallest pools, naming the max_connections the
// server needs.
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

// requireRoomAtProductionSizes refuses a start of binary, a build that does not read
// DISPATCH_TEST_POOL_BUDGET (readsPoolBudget), when the Postgres databaseURL is on cannot serve
// processes Dispatch processes at production's pool sizes, since such a build opens its pools at
// those sizes whatever budget its start gives it. processes is what requireConnectionCeiling's
// count came to as it counted this start, this one among them. It counts
// testlimits.ConnectionsPerProcess for each process, the test hooks' listener left out. It reads the
// server's settings that requireConnectionCeiling's call of serverCeilingOf kept (serverCeilings),
// so it opens no connection for them.
func requireRoomAtProductionSizes(t *testing.T, databaseURL, binary string, processes int) {
	t.Helper()
	ceiling := serverCeilingOf(t, databaseURL)
	opened := processes * testlimits.ConnectionsPerProcess
	need := opened + ceiling.reserved
	if ceiling.maxConnections >= need {
		return
	}
	suite := testlimits.ServerConnections + ceiling.reserved
	t.Fatalf("this start runs %s, a build that does not read DISPATCH_TEST_POOL_BUDGET, so it opens its pools at "+
		"its own production sizes whatever budget it is given. It would run %d Dispatch process(es) at once in "+
		"this test binary, which this check counts as %d connections, testlimits.ConnectionsPerProcess=%d for each, "+
		"without the test hooks' listener each one holds (testlimits.ConnectionsPerTestProcess=%d with it), against "+
		"a Postgres that allows %d with %d of them reserved for superusers. The server must allow at least %d "+
		"for this start; testlimits.ServerConnections plus the reserve, %d, counts all "+
		"testlimits.MaxProcessesAtOnce=%d processes the same way, beside testlimits.SuiteHeadroom=%d. "+
		"Restart the server with -c max_connections=%d or more.",
		binary, processes, opened, testlimits.ConnectionsPerProcess, testlimits.ConnectionsPerTestProcess,
		ceiling.maxConnections, ceiling.reserved, need, suite, testlimits.MaxProcessesAtOnce,
		testlimits.SuiteHeadroom, suite)
}

// serverCeiling is a Postgres server's max_connections and superuser_reserved_connections.
type serverCeiling struct {
	maxConnections, reserved int
}

// serverCeilings is each server's serverCeiling, by host and port, as serverCeilingOf read it:
// Postgres reads both settings only as it starts, so a later start against that server is fitted to
// it without a connection of its own.
var serverCeilings sync.Map

// serverCeilingOf is the serverCeiling of the Postgres databaseURL is on, read from the server
// unless serverCeilings holds it.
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

// readServerCeiling reads the serverCeiling of the server config connects to, in one query.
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

// requireProductionPools refuses a row given a budget above zero: the budget
// requireConnectionCeiling answered or, for a row that checks before it starts any process,
// serverPoolBudget's. A budget of zero is production's sizes, and passes. why is what the row does
// that needs production's sizes. Such a row runs on a server that allows
// testlimits.FullSizeServerConnections beyond its superuser reserve, as every CI lane's does.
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

// readsPoolBudget reports whether binary, an envoy-dispatch build, reads DISPATCH_TEST_POOL_BUDGET:
// whether `envoy-dispatch settings` lists it. A build from before the setting existed ignores it and
// opens its pools at its own production sizes, whatever budget its start was given. The answer of
// a run of the binary that succeeded is kept for every later start of it (budgetReaders).
func readsPoolBudget(t *testing.T, binary string) bool {
	t.Helper()
	if reads, ok := budgetReaders.Load(binary); ok {
		return reads.(bool)
	}
	command := exec.Command(binary, "settings")
	command.Dir = t.TempDir()
	command.Env = []string{"HOME=" + command.Dir}
	listed, err := command.Output()
	if err != nil {
		return false
	}
	reads := strings.Contains(string(listed), `"DISPATCH_TEST_POOL_BUDGET"`)
	budgetReaders.Store(binary, reads)
	return reads
}

// budgetReaders is readsPoolBudget's answer for each binary whose settings it listed, by path: the
// settings a build lists do not change while its file stands.
var budgetReaders sync.Map

// connectionRefusalCause is the reason a Dispatch process that exited before it was healthy gives
// when refused, a line of its output, says Postgres turned it away for too many clients. It quotes
// the line and reads, through databaseURL, the server's max_connections and the client backends
// open on it now, which say whether the server is too small or other clients hold its slots. The
// process has exited, so the count holds none of its connections once Postgres has ended their
// backends. budget is the connection budget the start's guard answered for the process
// (requireConnectionCeiling).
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
	opens := fmt.Sprintf("%d (testlimits.ConnectionsPerTestProcess, production's pool sizes and the test hooks' listener)",
		testlimits.ConnectionsPerTestProcess)
	if budget > 0 {
		opens = fmt.Sprintf("%d, the budget requireConnectionCeiling answered for its start on this server, or %d "+
			"(testlimits.ConnectionsPerTestProcess, production's pool sizes and the test hooks' listener) where it "+
			"runs a build that does not read DISPATCH_TEST_POOL_BUDGET",
			budget, testlimits.ConnectionsPerTestProcess)
	}
	return reason + fmt.Sprintf("The server allows max_connections=%d and has %d client backends open now "+
		"(pg_stat_activity), while %d other Dispatch process(es) of this test binary run, each of which may "+
		"open %s. The start's guard counts only those processes, at most testlimits.MaxProcessesAtOnce of them "+
		"(dispatchSlots), and reads only the server's max_connections and superuser reserve, not the slots in "+
		"use; the rest of the backends are this binary's own pools and the server's other clients. Free the "+
		"server's connections, or raise max_connections.",
		allowed, open, dispatchProcessesRunning.Load(), opens)
}

// serverInt is one integer setting of the server this test's database is on.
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

// A serving process's connections are the Sizes the Purposes of the pools it opens declare, beside
// the health probe's retirement allowance (store.HealthRetirementAllowance), the registry's pool, the HNSW
// freeze's connection and the connections the listener pool dials and hands off
// (listenerConnections); the listener pool holds none of its own, so its Size is no term.
// This test sums the pools it lists from the declarations of the packages that use them and holds
// that sum, and the server's own (connectionsPerProcess), to the counts testlimits states for the
// test suites and envoy-infra, which no package of the server may import: the connections one
// process opens (testlimits.ConnectionsPerProcess), with the test hooks' listener
// (testlimits.ConnectionsPerTestProcess), and the fewest a connection budget may give it
// (testlimits.MinBudget, minBudget). Each purpose pool it lists is counted once among the pools
// connectionsPerProcess sums (budgetedPools), the health probe's aside, so a listed pool that it
// leaves out or counts twice fails here, also one of the same size as another.
func TestDeclaredPurposePoolsSumToConnectionsPerProcess(t *testing.T) {
	t.Parallel()
	counted := map[string]int{}
	for _, pool := range budgetedPools {
		counted[pool.Name]++
	}
	declared := processes.RegistryPoolSize + hnswfreeze.Connections + listenerConnections + int(healthPurpose.Size) + store.HealthRetirementAllowance
	for _, purpose := range []store.Purpose{
		store.SharedPurpose, docs.RoomsPurpose, docs.RoomAppendsPurpose, docs.CompactionPurpose, leasePurpose,
		outbox.PoolPurpose, outbox.RelayPurpose, texttreefill.PoolPurpose, events.HorizonPurpose,
		ratelimit.TargetedGraphQLPurpose, ratelimit.BulkGraphQLPurpose,
	} {
		if counted[purpose.Name] != 1 {
			t.Errorf("the pool %q is counted %d times among the pools connectionsPerProcess sums (budgetedPools), want once", purpose.Name, counted[purpose.Name])
		}
		declared += int(purpose.Size)
	}
	if declared != testlimits.ConnectionsPerProcess {
		t.Errorf("the pools the server opens, as their users declare them, with the health retirement allowance and the registry's, the HNSW freeze's and the listeners' connections, sum to %d, and testlimits.ConnectionsPerProcess states %d: raise the one with the other", declared, testlimits.ConnectionsPerProcess)
	}
	if got := connectionsPerProcess(); got != testlimits.ConnectionsPerProcess {
		t.Errorf("the server's pools and listeners sum to %d connections (connectionsPerProcess) and testlimits.ConnectionsPerProcess states %d", got, testlimits.ConnectionsPerProcess)
	}
	if got := declared + testHooksListenerConnections; got != testlimits.ConnectionsPerTestProcess {
		t.Errorf("a test process opens %d connections with the test hooks' listener and testlimits.ConnectionsPerTestProcess states %d", got, testlimits.ConnectionsPerTestProcess)
	}
	if got := minBudget(); got != testlimits.MinBudget {
		t.Errorf("every budgeted pool at its floor beside the unbudgeted connections is %d (minBudget) and testlimits.MinBudget states %d", got, testlimits.MinBudget)
	}
	if connectionsPerProcess() != 130 {
		t.Errorf("connectionsPerProcess() = %d, want 130: a change of the server's connection count is checked against the database's max_connections and the deployments' rolls (store.SharedPoolSize), then written here", connectionsPerProcess())
	}
}
