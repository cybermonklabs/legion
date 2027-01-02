//go:build testhooks

package main

import (
	"context"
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

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate/sqlstatetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/internal/testwait"
)

const budgetSampleEvery = 100 * time.Millisecond

const budgetTakeOverWithin = 15 * time.Second

const budgetHoldLapse = 2 * time.Second

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break (budgetTakeOverWithin, within which a surviving process must bind each intake durable that process 0 held), and its testlimits.MaxProcessesAtOnce processes take every slot of dispatchSlots.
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
	const bound = "dispatch delivery: NATS consumer bound"
	processes := make([]*dispatchProcess, testlimits.MaxProcessesAtOnce)
	processes[0] = start(0, app)
	phase = time.Now()
	processes[0].waitHealthy(t)
	intakes := append(slices.Clone(deliveryDurables), envoybustest.DispatchLegionStateDurable)
	for _, durable := range intakes {
		processes[0].awaitLoggedLine(t, logLine(bound, "name", durable))
	}
	t.Logf("process 0 became healthy and bound its initial durables in %v after start", time.Since(phase).Round(time.Millisecond))
	holds := make([]string, len(intakes))
	for i, durable := range intakes {
		holds[i] = "delivery-intake-" + durable
	}
	type intakeHold struct {
		Name   string
		Holder string
	}
	heldRows, err := database.Pool.Query(ctx, `select name, holder::text from duty_holds
		where name = any($1) and expires_at > now() order by name`, holds)
	if err != nil {
		t.Fatalf("read process 0's intake holds: %v", err)
	}
	held, err := pgx.CollectRows(heldRows, pgx.RowToStructByPos[intakeHold])
	if err != nil || len(held) != len(holds) {
		t.Fatalf("process 0 held %v of the intake holds %v once it bound them (%v)", held, holds, err)
	}
	names, holders := make([]string, len(held)), make([]string, len(held))
	for i, hold := range held {
		names[i], holders[i] = hold.Name, hold.Holder
	}
	processes[1] = start(1, app)
	for i := 2; i < len(processes); i++ {
		processes[i] = start(i, nil)
	}
	phase = time.Now()
	for _, process := range processes {
		process.waitHealthy(t)
		process.awaitLoggedLine(t, logLine("dispatch: pools scaled to the test connection budget", "budget", strconv.Itoa(budget)))
	}
	for _, durable := range deliveryDurables {
		processes[1].awaitLoggedLine(t, logLine("dispatch delivery: NATS consumer held by another process; standing by", "name", durable))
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
						{http.MethodGet, "/api/v2/artifacts/" + artifact + "?include=text", ""},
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

	processes[0].awaitLinesQueuedSoFar(t)
	phase = time.Now()
	if err := processes[0].Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the intakes' holder: %v", err)
	}
	<-processes[0].Exited
	holderExited := time.Now()
	lapsed, err := database.Pool.Exec(ctx, `update duty_holds set expires_at = statement_timestamp() + make_interval(secs => $3)
		where (name, holder::text) in (select * from unnest($1::text[], $2::text[]))`, names, holders, budgetHoldLapse.Seconds())
	if err != nil {
		t.Fatalf("set process 0's intake holds to lapse %v after its exit: %v", budgetHoldLapse, err)
	}
	if lapsed.RowsAffected() != int64(len(names)) {
		t.Fatalf("set %d of process 0's intake holds %v to lapse, want %d: a standby had taken one before process 0 exited",
			lapsed.RowsAffected(), names, len(names))
	}
	lockers := make([]pgx.Tx, len(names))
	for i, name := range names {
		locker, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that holds %s: %v", name, err)
		}
		t.Cleanup(func() { _ = locker.Rollback(context.Background()) })
		rows, err := locker.Query(ctx, `select name from duty_holds where name = $1 and holder::text = $2
			and expires_at <= statement_timestamp() + make_interval(secs => $3) for update`, name, holders[i], budgetHoldLapse.Seconds())
		if err != nil {
			t.Fatalf("lock %s: %v", name, err)
		}
		if locked, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(locked) != 1 {
			t.Fatalf("%s was not process 0's with at most %v left when the test locked it (%v): either the lapse did not reach it, "+
				"so the standbys wait out a deployment's hold, or more than %v passed between the lapse and the lock, so a standby took it already",
				name, budgetHoldLapse, err, budgetHoldLapse)
		}
		lockers[i] = locker
	}
	t.Logf("holder exit took %v; hold rows %v set to lapse in %v and locked %v after exit",
		holderExited.Sub(phase).Round(time.Millisecond), names, budgetHoldLapse, time.Since(holderExited).Round(time.Millisecond))
	phase = time.Now()
	for _, locker := range lockers {
		storetest.WaitForLockWaiters(t, locker, 1)
	}
	t.Logf("a takeover attempt queued behind each hold-row lock in %v", time.Since(phase).Round(time.Millisecond))
	for i, locker := range lockers {
		durable := strings.TrimPrefix(names[i], "delivery-intake-")
		if err := locker.Rollback(ctx); err != nil {
			t.Fatalf("let the standbys' takes of %s go: %v", names[i], err)
		}
		released := time.Now()
		untilWithin(t, budgetTakeOverWithin, testwait.Poll, "a surviving process to bind "+durable+" once the test lets the takes of its hold go", func() (withOutput[[]int], bool) {
			var binders []int
			for survivor, process := range processes[1:] {
				if process.loggedLine(logLine(bound, "name", durable)) {
					binders = append(binders, survivor+1)
				}
			}
			return readWith(binders, processes[1].Output), len(binders) > 0
		})
		t.Logf("a surviving process bound %s %v after the test let the takes of its hold go", durable, time.Since(released).Round(time.Millisecond))
	}
	phase = time.Now()
	waitForEveryEventPublished(t, database)
	outboxDrained := time.Now()

	byProcess, total, samples := peaks()
	var taken int
	if err := database.Pool.QueryRow(ctx, `select count(*) from duty_holds where name = any($1) and expires_at > now()
		and (name, holder::text) not in (select * from unnest($1::text[], $2::text[]))`, names, holders).Scan(&taken); err != nil {
		t.Fatalf("read the intake holds' holders when the count stopped: %v", err)
	}
	if taken != len(names) {
		t.Fatalf("the count of connections stopped when %d of the intake holds %v process 0 held had a new holder: it missed a takeover",
			taken, names)
	}
	t.Logf("outbox drained in %v after the takeover bind", outboxDrained.Sub(phase).Round(time.Millisecond))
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
	for _, survivor := range processes[1:] {
		survivor.awaitLinesQueuedSoFar(t)
	}
	for i, process := range processes {
		if output := process.Output.String(); outOfConnections(output) {
			t.Errorf("process %d met a server out of connections:\n%s", i, output)
		}
	}
}

func outOfConnections(output string) bool {
	return sqlstatetest.InText(output, pgerrcode.TooManyConnections) || strings.Contains(output, "remaining connection slots")
}

func TestOnlyAConnectionRefusedForWantOfASlotReadsAsAServerOutOfConnections(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, output string
		out          bool
	}{
		{
			name:   "a leased pass's due time, whose nanoseconds hold " + pgerrcode.TooManyConnections,
			output: `{"time":"2026-12-09T18:39:07.979123456Z","severity":"INFO","message":"dispatch duty: leased pass skipped","lease":"document-compaction","due":"2026-12-09T18:39:07.841533005Z","period":"2026-12-09T18:00:00Z"}`,
		},
		{
			name:   "an artifact id that holds " + pgerrcode.TooManyConnections,
			output: `{"time":"2026-12-09T18:39:29.656123456Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v1/artifacts/{id}/text","path":"/api/v1/artifacts/6fcbda5b-fb97-479d-8628-da5653300d22/text","caller_kind":"user","caller":"alice","status":200}`,
		},
		{
			name:   "a port and a count that hold " + pgerrcode.TooManyConnections,
			output: `{"time":"2026-12-09T18:39:29.656123456Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v1/issues/{key}","host":"127.0.0.1:53300","status":200,"elapsed_ms":86,"bytes":1533004}`,
		},
		{
			name:   "pgx's refused connect when every slot is taken",
			output: `{"time":"2026-12-09T18:39:29.656123456Z","severity":"ERROR","message":"dispatch: register this server process","error":"probe the database: failed to connect to ` + "`user=postgres database=dispatch_test_0`: 127.0.0.1:5432 (127.0.0.1): server error: FATAL: sorry, too many clients already (SQLSTATE " + pgerrcode.TooManyConnections + `)"}`,
			out:    true,
		},
		{
			name:   "pgx's refused connect when only the superuser reserve is left",
			output: `{"time":"2026-12-09T18:39:29.656123456Z","severity":"ERROR","message":"dispatch: register this server process","error":"probe the database: failed to connect to ` + "`user=postgres database=dispatch_test_0`: 127.0.0.1:5432 (127.0.0.1): server error: FATAL: remaining connection slots are reserved for roles with the SUPERUSER attribute (SQLSTATE " + pgerrcode.TooManyConnections + `)"}`,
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

type connectionRelay struct {
	url  string
	held atomic.Int64
}

func startConnectionRelay(t *testing.T, databaseURL string) *connectionRelay {
	t.Helper()
	return startConnectionRelayOver(t, databaseURL, (&net.Dialer{}).DialContext)
}

func startConnectionRelayOver(
	t *testing.T, databaseURL string, dial func(ctx context.Context, network, addr string) (net.Conn, error),
) *connectionRelay {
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
			server, err := dial(context.Background(), "tcp", target.Host)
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
					if tcp, ok := server.(*net.TCPConn); ok {
						_ = tcp.CloseWrite()
					} else {
						_ = server.Close()
					}
				})
				both.Go(func() {
					_, _ = io.Copy(client, server)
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
