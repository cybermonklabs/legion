package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

// budgetSampleEvery is how often the row below reads its relays' counts and pg_stat_activity.
const budgetSampleEvery = 100 * time.Millisecond

// budgetTakeOverWithin is what the row below gives the standby to bind both delivery durables once
// it holds both holds: one takeOverFinishWithin (10 s, internal/dispatch/delivery) with a margin. A
// take-over that stalls on the lease pool never binds, so this is a hang guard.
const budgetTakeOverWithin = 15 * time.Second

// testlimits.MaxProcessesAtOnce Dispatch processes on one database and one NATS server, each with
// its pools scaled to the budget the smallest server a suite runs on gives it
// (testlimits.MinServerConnections plus the server's superuser reserve, where testlimits.PoolBudget
// gives store.MinBudget, every pool at its smallest), boot, serve load at once, hand both delivery
// intakes' durables over from a dead holder, and drain the outbox, and none is read holding more
// than that budget: on every read, every 100 ms from before the first start until the outbox has
// drained, no process holds more connections to Postgres than its budget.
//
// Each process reaches Postgres through a relay of its own (connectionRelay), and a process's
// count is the connections its relay holds open to the server, the harness's own reads through the
// relay's URL among them: each from the moment the relay's dial succeeds, before its first byte
// reaches Postgres, until both of its directions have closed.
// That counts a connection a little longer than its backend lives, which only makes the budget
// stricter: it never leaves out a connection the process holds. pg_stat_activity cannot say whose
// a backend is. Its client_port is the port the server sees, which behind a service container
// (CI's Postgres, reached through docker's proxy) is not the port the relay dialed from.
// Its application_name is not the process's either: Dispatch names some of its pools' connections
// itself, whatever the connection string sets - dispatch-rooms, dispatch-room-appends,
// dispatch-compaction and dispatch-health, the same in every process
// (store.Pool.openSeparateLocked) - and its shared
// listener and room-sync sender by a process id it mints at boot (store.Pool.Dedicated,
// docs.ListenerApplicationPrefix). So pg_stat_activity gives the row only the database's count of
// client backends, its sampler's own left out, which it logs. The processes together stay inside
// that server's connections less the reserve and the suite's own testlimits.SuiteHeadroom whenever
// each stays inside its budget, since PoolBudget gives each at most a MaxProcessesAtOnce-th of
// that, so the row counts them one by one.
//
// On a server that small the connection guard gives every process that budget itself
// (requireConnectionCeiling); on a larger one, as every CI lane's, the row gives it, so the claim is
// held wherever the suite runs. What reaches each pool:
//   - The load. Every process holds a live socket on the event feed and a document's room open in
//     an editor that types into it, and serves many more requests at once than its shared pool has
//     connections - issue reads, renames and document reads - each of which must succeed. The
//     processes' requests start together, released at once when every process is set up.
//   - The outbox. Whichever process holds it publishes the renames' events to the stream, every
//     one of them by the row's end.
//   - The intake take-over. Process 0 boots first, with the GitHub App, and binds both delivery
//     durables and the Legion state intake's, which runs with or without the App; process 1 has
//     the App too and stands by for both delivery durables; the other processes have none, so
//     their delivery intakes are idle. Process 0 is killed, and while its holds lapse the row holds
//     both delivery hold rows locked, so process 1's two takings of them (duty.TryHold) queue and
//     are let go at one moment, and its two take-overs run at once: each holds its consumer lease's
//     connection while its SetToken takes another, which is what the lease pool's minimum of four
//     is argued from for all three intakes (minimumPoolSizes, internal/dispatch/store/pool.go).
//     Both must bind within budgetTakeOverWithin of the release.
//
// None of the processes' logs may show the server out of connections (SQLSTATE 53300,
// outOfConnections).
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break (budgetTakeOverWithin, within which the standby must bind both durables), and its testlimits.MaxProcessesAtOnce processes take every slot of dispatchSlots.
func TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget(t *testing.T) {
	phase := time.Now()
	ctx := context.Background()
	database := storetest.Open(t)
	seedDeliverySettings(t, database)
	databaseURL := databaseURLOf(t, database)
	t.Logf("database fixture and delivery settings ready in %v", time.Since(phase).Round(time.Millisecond))
	phase = time.Now()
	_, natsURL := multiprocessNATS(t)
	t.Logf("NATS fixture ready in %v", time.Since(phase).Round(time.Millisecond))
	phase = time.Now()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	}))
	t.Cleanup(github.Close)
	app := githubAppEnv(t, github.URL)
	t.Logf("GitHub App fixture ready in %v", time.Since(phase).Round(time.Millisecond))

	phase = time.Now()
	sampler, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect the sampler: %v", err)
	}
	t.Cleanup(func() { _ = sampler.Close(context.Background()) })
	reserve := serverInt(t, sampler, "superuser_reserved_connections")
	smallest := testlimits.MinServerConnections() + reserve
	budget, err := testlimits.PoolBudget(smallest, reserve)
	if err != nil {
		t.Fatalf("the budget of a %d-connection server: %v", smallest, err)
	}
	t.Logf("a %d-connection server with %d reserved gives each of %d processes %d connections",
		smallest, reserve, testlimits.MaxProcessesAtOnce, budget)

	relays := make([]*connectionRelay, testlimits.MaxProcessesAtOnce)
	for i := range relays {
		relays[i] = startConnectionRelay(t, databaseURL)
	}
	peaks := sampleConnections(t, sampler, relays)
	t.Logf("connection sampler and %d relays ready in %v", len(relays), time.Since(phase).Round(time.Millisecond))
	// Every slot is reserved before the shared build, so each start takes a reserved slot and none
	// sets requireRunsAlone's marker in the test process's environment, which cmdtest.Build's memo
	// key holds: every start's lookup finds the binary built here.
	dispatchSlots.reserve(t, testlimits.MaxProcessesAtOnce)
	phase = time.Now()
	cmdtest.Build(t, "envoy-dispatch", serverTag)
	t.Logf("shared envoy-dispatch binary resolved in %v", time.Since(phase).Round(time.Millisecond))
	start := func(i int, extra map[string]string) *dispatchProcess {
		started := time.Now()
		env := map[string]string{"DISPATCH_TEST_POOL_BUDGET": strconv.Itoa(budget)}
		maps.Copy(env, extra)
		process := startDispatchProcessWith(t, relays[i].url, dispatchOptions{
			NATSURL: natsURL, SigningKey: multiprocessSigningKey, Env: env,
		})
		t.Logf("process %d start preparation and launch took %v", i, time.Since(started).Round(time.Millisecond))
		return process
	}
	const bound = `msg="dispatch delivery: NATS consumer bound"`
	processes := make([]*dispatchProcess, testlimits.MaxProcessesAtOnce)
	processes[0] = start(0, app)
	phase = time.Now()
	processes[0].waitHealthy(t)
	for _, durable := range append(slices.Clone(deliveryDurables), bus.DispatchLegionStateDurable) {
		processes[0].awaitLog(t, bound, "name="+durable)
	}
	t.Logf("process 0 became healthy and bound its initial durables in %v after start", time.Since(phase).Round(time.Millisecond))
	processes[1] = start(1, app)
	for i := 2; i < len(processes); i++ {
		processes[i] = start(i, nil)
	}
	phase = time.Now()
	for _, process := range processes {
		process.waitHealthy(t)
		process.awaitLog(t, "dispatch: pools scaled to the test connection budget", "budget="+strconv.Itoa(budget))
	}
	for _, durable := range deliveryDurables {
		processes[1].awaitLog(t, `msg="dispatch delivery: NATS consumer held by another process; standing by"`, "name="+durable)
	}
	t.Logf("all %d processes passed health and budget checks and process 1 reached delivery standby in %v after all starts", len(processes), time.Since(phase).Round(time.Millisecond))

	phase = time.Now()
	var failures sync.Map
	var load sync.WaitGroup
	release := make(chan struct{})
	goAhead := sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		goAhead()
		load.Wait()
	})
	// Each process's project and issues are its own, so the processes make them at once, one
	// goroutine each. A goroutine may not end the test, so each keeps its first error, and the test
	// fails on the first process's error once every goroutine has returned.
	type httpFixture struct {
		keys, artifacts []string
		took            time.Duration
		err             error
	}
	fixtures := make([]httpFixture, len(processes))
	var making sync.WaitGroup
	for i, process := range processes {
		making.Go(func() {
			fixture := &fixtures[i]
			started := time.Now()
			defer func() { fixture.took = time.Since(started) }()
			project := fmt.Sprintf("BUDGET%d", i)
			if fixture.err = process.tryCreateProject(project, "Budget"); fixture.err != nil {
				return
			}
			fixture.keys = make([]string, 4)
			fixture.artifacts = make([]string, len(fixture.keys))
			for k := range fixture.keys {
				fixture.keys[k], fixture.artifacts[k], fixture.err = process.tryCreateIssueIn(project, fmt.Sprintf("Budget %d", k), "before")
				if fixture.err != nil {
					return
				}
			}
		})
	}
	making.Wait()
	t.Logf("all %d processes' HTTP fixtures made at once in %v", len(processes), time.Since(phase).Round(time.Millisecond))
	for i, fixture := range fixtures {
		if fixture.err != nil {
			t.Fatalf("process %d could not make its project and issues: %v", i, fixture.err)
		}
	}
	for i, process := range processes {
		keys, artifacts := fixtures[i].keys, fixtures[i].artifacts
		feedOpening := time.Now()
		process.openLiveEvents(t)
		feedReady := time.Now()
		editor := process.openEditor(t, artifacts[0], "before\n")
		replaceText(t, editor, "before", "typed")
		t.Logf("process %d fixtures: HTTP %v, live event feed %v, editor open and edit %v", i,
			fixtures[i].took.Round(time.Millisecond), feedReady.Sub(feedOpening).Round(time.Millisecond), time.Since(feedReady).Round(time.Millisecond))
		const workers, rounds = 16, 8
		for worker := range workers {
			load.Go(func() {
				<-release
				for round := range rounds {
					key, artifact := keys[(worker+round)%len(keys)], artifacts[(worker+round)%len(artifacts)]
					for _, request := range []struct{ method, path, body string }{
						{http.MethodGet, "/api/v1/issues/" + key, ""},
						{http.MethodPatch, "/api/v1/issues/" + key, fmt.Sprintf(`{"title":"Budget %d %d"}`, worker, round)},
						{http.MethodGet, "/api/v1/artifacts/" + artifact + "/text", ""},
					} {
						answer, err := process.trySend(request.method, request.path, request.body, asUser(dispatchTestLogin))
						if err != nil || answer.status != http.StatusOK {
							failures.Store(fmt.Sprintf("process %d: %s %s", i, request.method, request.path),
								fmt.Sprintf("%d %v %s", answer.status, err, answer.body))
						}
					}
				}
			})
		}
	}
	t.Logf("all %d processes' fixtures and load workers ready in %v", len(processes), time.Since(phase).Round(time.Millisecond))
	loaded := time.Now()
	goAhead()
	load.Wait()
	t.Logf("the processes served their load in %v", time.Since(loaded).Round(time.Millisecond))

	phase = time.Now()
	// The holder dies with both holds live, as a task killed mid-deploy does, so they lapse rather
	// than being released (a stopped process releases them, and the standby's polls find them free
	// one at a time).
	if err := processes[0].Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the intakes' holder: %v", err)
	}
	<-processes[0].Exited
	holderExited := time.Now()
	holds := make([]string, len(deliveryDurables))
	for i, durable := range deliveryDurables {
		holds[i] = "delivery-intake-" + durable
	}
	locker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the intakes' hold rows: %v", err)
	}
	t.Cleanup(func() { _ = locker.Rollback(context.Background()) })
	rows, err := locker.Query(ctx, `select name from duty_holds where name = any($1) for update`, holds)
	if err != nil {
		t.Fatalf("lock the intakes' hold rows: %v", err)
	}
	if locked, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(locked) != len(holds) {
		t.Fatalf("locked the hold rows %v (%v), want %v: process 0 held no hold to lapse", locked, err, holds)
	}
	t.Logf("holder exit took %v; hold rows locked %v after exit",
		holderExited.Sub(phase).Round(time.Millisecond), time.Since(holderExited).Round(time.Millisecond))
	phase = time.Now()
	// Each lapses at most 15 s (the hold's TTL) after process 0's last renewal, and the standby
	// tries for it at the lapse: each of its takings queues behind the row lock held here. The wait
	// ends on that fact, one backend for each hold, and its one bound is the test binary's deadline
	// (less testwait's margin), which fails the test naming the count it last read.
	storetest.WaitForLockWaiters(t, locker, len(holds))
	t.Logf("both takeover attempts queued behind the hold-row locks in %v", time.Since(phase).Round(time.Millisecond))
	if err := locker.Rollback(ctx); err != nil {
		t.Fatalf("let the standby's takings of the holds go: %v", err)
	}
	released := time.Now()
	for _, durable := range deliveryDurables {
		for !processes[1].logged(bound, "name="+durable) {
			if time.Since(released) > budgetTakeOverWithin {
				t.Fatalf("the standby did not bind %s within %v of taking its hold, with both durables' take-overs under way at once\n%s",
					durable, budgetTakeOverWithin, processes[1].Output.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	t.Logf("the standby bound both durables %v after it took both holds at once", time.Since(released).Round(time.Millisecond))
	phase = time.Now()
	waitForEveryEventPublished(t, database)
	outboxDrained := time.Now()

	byProcess, total, samples := peaks()
	t.Logf("outbox drained in %v after both takeover binds", outboxDrained.Sub(phase).Round(time.Millisecond))
	failures.Range(func(request, failure any) bool {
		t.Errorf("%s answered %s, want 200", request, failure)
		return true
	})
	t.Logf("%d samples: peak connections held open to Postgres by process %v, budget %d; at most %d client backends on the database at once, the sampler's own left out",
		samples, byProcess, budget, total)
	if samples < 10 {
		t.Fatalf("the connections were read %d times, too few to hold the row to", samples)
	}
	for i, peak := range byProcess {
		if peak == 0 {
			t.Errorf("process %d never showed a connection: its relay held none, so the count does not see the process", i)
		}
		if peak > budget {
			t.Errorf("process %d held %d connections to Postgres at once, over its budget of %d", i, peak, budget)
		}
	}
	for i, process := range processes {
		if output := process.Output.String(); outOfConnections(output) {
			t.Errorf("process %d met a server out of connections:\n%s", i, output)
		}
	}
}

// outOfConnections reports whether a Dispatch process's output shows Postgres refusing it a
// connection because the server had no slot left for it: pgx's error for that, which ends in its
// SQLSTATE (pgerrcode.TooManyConnections, read with store.TextNamesSQLState), or Postgres's
// message that the remaining slots are reserved, in whatever form the output carries it. The
// digits 53300 alone are no such sign, since a timestamp's nanoseconds, a port, an id or a count
// can hold them.
func outOfConnections(output string) bool {
	return store.TextNamesSQLState(output, pgerrcode.TooManyConnections) || strings.Contains(output, "remaining connection slots")
}

// outOfConnections, which the budget row's guard calls, reads a connection Postgres refused for
// want of a slot as a server out of connections, and nothing else that holds the digits 53300. pgx
// v5.13.0, the version packages/envoy/go.mod requires, writes the server's refusal as
// PgError.Error does,
//
//	pe.Severity + ": " + pe.Message + " (SQLSTATE " + pe.Code + ")"
//
// ($GOMODCACHE/github.com/jackc/pgx/v5@v5.13.0/pgconn/errors.go), and a refused connect puts
// "failed to connect to `user=<user> database=<database>`: <address> (<host>): server error: "
// before it (ConnectError.Error and perDialConnectError.Error in that file, and connectOne in
// pgconn.go beside it). Postgres refuses with "sorry, too many clients already" once every slot is
// taken, and with "remaining connection slots are reserved for ..." once only the superuser
// reserve is left, which PostgreSQL 16 and later end "for roles with the SUPERUSER attribute" and
// earlier releases "for non-replication superuser connections".
func TestOnlyAConnectionRefusedForWantOfASlotReadsAsAServerOutOfConnections(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, output string
		out          bool
	}{
		{
			name:   "a leased pass's due time, whose nanoseconds hold " + pgerrcode.TooManyConnections,
			output: `time=2026-12-09T18:39:07.979Z level=INFO msg="dispatch duty: leased pass skipped" lease=document-compaction due=2026-12-09T18:39:07.841533005Z period=2026-12-09T18:00:00Z`,
		},
		{
			name:   "an artifact id that holds " + pgerrcode.TooManyConnections,
			output: `time=2026-12-09T18:39:29.656Z level=INFO msg="dispatch: request" method=GET route=/api/v1/artifacts/{id}/text path=/api/v1/artifacts/6fcbda5b-fb97-479d-8628-da5653300d22/text caller_kind=user caller=alice status=200`,
		},
		{
			name:   "a port and a count that hold " + pgerrcode.TooManyConnections,
			output: `time=2026-12-09T18:39:29.656Z level=INFO msg="dispatch: request" method=GET route=/api/v1/issues/{key} host=127.0.0.1:53300 status=200 elapsed_ms=86 bytes=1533004`,
		},
		{
			name:   "pgx's refused connect when every slot is taken",
			output: `level=ERROR msg="dispatch: register this server process" error="probe the database: failed to connect to ` + "`user=postgres database=dispatch_test_0`: 127.0.0.1:5432 (127.0.0.1): server error: FATAL: sorry, too many clients already (SQLSTATE " + pgerrcode.TooManyConnections + ")\"",
			out:    true,
		},
		{
			name:   "pgx's refused connect when only the superuser reserve is left",
			output: `level=ERROR msg="dispatch: register this server process" error="probe the database: failed to connect to ` + "`user=postgres database=dispatch_test_0`: 127.0.0.1:5432 (127.0.0.1): server error: FATAL: remaining connection slots are reserved for roles with the SUPERUSER attribute (SQLSTATE " + pgerrcode.TooManyConnections + ")\"",
			out:    true,
		},
		{
			name:   "the remaining-slots wording of PostgreSQL 15 and earlier, with no SQLSTATE",
			output: "FATAL:  remaining connection slots are reserved for non-replication superuser connections",
			out:    true,
		},
	} {
		if !row.out && !strings.Contains(row.output, pgerrcode.TooManyConnections) {
			t.Fatalf("%s: the output holds no %s, so it says nothing of the digits alone:\n%s", row.name, pgerrcode.TooManyConnections, row.output)
		}
		if got := outOfConnections(row.output); got != row.out {
			t.Errorf("%s: outOfConnections = %v, want %v:\n%s", row.name, got, row.out, row.output)
		}
	}
}

// connectionRelay forwards the database connections dialed through its url to the test's Postgres,
// one Dispatch process's and the harness's own reads for it, and counts the connections it holds
// open there (held), so a row whose processes share one database counts each process's
// connections by the relay they pass through. It also keeps the process id of the backend of each
// connection it holds open (backends), read from that connection's startup, so a row tells one
// process's backends in pg_stat_activity from another's, which neither a backend's client_port nor
// its application_name tells (TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget).
type connectionRelay struct {
	url      string
	held     atomic.Int64
	backends sync.Map
}

// startConnectionRelay starts a relay to the server databaseURL names, until the test ends, and
// returns it with url, the same URL through the relay. A connection is counted in held from the
// moment the relay's dial to the server succeeds, before the first byte reaches Postgres, until
// both its directions have closed. databaseURL asks for no TLS (sslmode=disable, as databaseURLOf
// writes it), so the relay reads each startup's answer (relayStartup).
func startConnectionRelay(t *testing.T, databaseURL string) *connectionRelay {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("parse the database URL: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the connection relay: %v", err)
	}
	through := *target
	through.Host = listener.Addr().String()
	relay := &connectionRelay{url: through.String()}
	var open sync.Map
	t.Cleanup(func() {
		_ = listener.Close()
		open.Range(func(conn, _ any) bool {
			_ = conn.(net.Conn).Close()
			return true
		})
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			relay.held.Add(1)
			open.Store(client, true)
			open.Store(server, true)
			go func() {
				var both sync.WaitGroup
				both.Go(func() {
					_, _ = io.Copy(server, client)
					_ = server.(*net.TCPConn).CloseWrite()
				})
				both.Go(func() {
					pid, err := relayStartup(client, server)
					if err == nil {
						if pid != 0 {
							relay.backends.Store(pid, true)
							defer relay.backends.Delete(pid)
						}
						_, _ = io.Copy(client, server)
					}
					_ = client.(*net.TCPConn).CloseWrite()
				})
				both.Wait()
				_ = client.Close()
				_ = server.Close()
				open.Delete(client)
				open.Delete(server)
				relay.held.Add(-1)
			}()
		}
	}()
	return relay
}

// relayStartup forwards server's messages to client up to the end of the connection's startup,
// its ReadyForQuery or an ErrorResponse, and answers the process id of the connection's backend,
// which the server sends in its BackendKeyData before the startup ends; 0 where it sent none, as
// for a CancelRequest, which the server answers by closing.
func relayStartup(client io.Writer, server io.Reader) (int32, error) {
	var pid int32
	for {
		var header [5]byte
		if _, err := io.ReadFull(server, header[:]); err != nil {
			return pid, err
		}
		size := binary.BigEndian.Uint32(header[1:])
		if size < 4 {
			return pid, fmt.Errorf("a startup message of type %q states its length as %d", header[0], size)
		}
		message := make([]byte, len(header)+int(size)-4)
		copy(message, header[:])
		if _, err := io.ReadFull(server, message[len(header):]); err != nil {
			return pid, err
		}
		if header[0] == 'K' && len(message) >= len(header)+4 {
			pid = int32(binary.BigEndian.Uint32(message[len(header):]))
		}
		if _, err := client.Write(message); err != nil {
			return pid, err
		}
		if header[0] == 'Z' || header[0] == 'E' {
			return pid, nil
		}
	}
}

// sampleConnections reads, every budgetSampleEvery until the returned stop is called, how many
// connections each relay holds open to Postgres and how many client backends pg_stat_activity
// lists on conn's database, conn's own left out; stop answers the highest count each relay's
// process reached, the highest count of client backends in one read, and how many reads were
// made. The test's cleanup stops the reads too, before conn closes, for a test that ends before it
// calls stop.
func sampleConnections(t *testing.T, conn *pgx.Conn, relays []*connectionRelay) (stop func() (byProcess []int, total, samples int)) {
	t.Helper()
	done, finished := make(chan struct{}), make(chan struct{})
	byProcess := make([]int, len(relays))
	var total, samples int
	var failed error
	go func() {
		defer close(finished)
		ticker := time.NewTicker(budgetSampleEvery)
		defer ticker.Stop()
		for {
			var backends int
			if err := conn.QueryRow(context.Background(), `
				select count(*) from pg_stat_activity
				where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid()`,
			).Scan(&backends); err != nil {
				failed = err
				return
			}
			for i, relay := range relays {
				byProcess[i] = max(byProcess[i], int(relay.held.Load()))
			}
			total = max(total, backends)
			samples++
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	halt := sync.OnceFunc(func() {
		close(done)
		<-finished
	})
	t.Cleanup(halt)
	return func() ([]int, int, int) {
		halt()
		if failed != nil {
			t.Fatalf("read pg_stat_activity: %v", failed)
		}
		return byProcess, total, samples
	}
}
