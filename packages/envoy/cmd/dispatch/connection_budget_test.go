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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
	"github.com/sjawhar/envoy/oplimit"
)

const budgetSampleEvery = 100 * time.Millisecond

const budgetTakeOverWithin = 15 * time.Second

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break (budgetTakeOverWithin, within which the standby must bind the delivery durable), and its testlimits.MaxProcessesAtOnce processes take every slot of dispatchSlots.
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
		env := map[string]string{
			"DISPATCH_TEST_POOL_BUDGET":          strconv.Itoa(budget),
			"DISPATCH_TEST_DELIVERY_SHORT_HOLDS": "1",
		}
		maps.Copy(env, extra)
		process := startDispatchProcessWith(t, relays[i].url, dispatchOptions{
			NATSURL: natsURL, SigningKey: multiprocessSigningKey, Env: env,
		})
		t.Logf("process %d start preparation and launch took %v", i, time.Since(started).Round(time.Millisecond))
		return process
	}
	const bound = "dispatch delivery: NATS consumer bound"
	processes := make([]*dispatchProcess, testlimits.MaxProcessesAtOnce)
	diagStop, diagDone := make(chan struct{}), make(chan struct{})
	var diagLog strings.Builder
	go func() {
		defer close(diagDone)
		conn, err := pgx.Connect(ctx, databaseURL)
		if err != nil {
			fmt.Fprintf(&diagLog, "diag connect: %v\n", err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		seen := map[int32]bool{}
		slowBefore := map[string]bool{}
		holdsBefore := map[string]string{}
		for {
			at := time.Now().UTC().Format("15:04:05.000")
			rows, err := conn.Query(ctx, `select a.pid, coalesce(a.application_name, ''), coalesce(a.state, ''),
				coalesce(a.wait_event_type, '') || '/' || coalesce(a.wait_event, ''),
				coalesce(extract(epoch from clock_timestamp() - a.query_start), -1)::float8,
				coalesce(extract(epoch from clock_timestamp() - a.xact_start), -1)::float8,
				coalesce(to_char(a.backend_start at time zone 'UTC', 'HH24:MI:SS.MS'), ''),
				left(regexp_replace(coalesce(a.query, ''), '\s+', ' ', 'g'), 220),
				pg_blocking_pids(a.pid)::text,
				coalesce((select string_agg(l.locktype || ' ' || coalesce(l.relation::regclass::text, l.transactionid::text, '') || ' ' || l.mode, '; ')
					from pg_locks l where l.pid = a.pid and not l.granted), '')
				from pg_stat_activity a
				where a.datname = current_database() and a.backend_type = 'client backend' and a.pid <> pg_backend_pid()`)
			if err != nil {
				fmt.Fprintf(&diagLog, "%s diag read: %v\n", at, err)
				return
			}
			slowNow := map[string]bool{}
			for rows.Next() {
				var pid int32
				var app, state, wait, started, query, blockers, waiting string
				var queryAge, xactAge float64
				if err := rows.Scan(&pid, &app, &state, &wait, &queryAge, &xactAge, &started, &query, &blockers, &waiting); err != nil {
					fmt.Fprintf(&diagLog, "%s diag scan: %v\n", at, err)
					break
				}
				if !seen[pid] {
					seen[pid] = true
					fmt.Fprintf(&diagLog, "%s new backend pid=%d app=%q started=%s\n", at, pid, app, started)
				}
				if waiting == "" && (state != "active" || queryAge <= 0.2) && (!strings.HasPrefix(state, "idle in transaction") || xactAge <= 0.2) {
					continue
				}
				key := fmt.Sprintf("pid=%d state=%s wait=%s query=%q", pid, state, wait, query)
				slowNow[key] = true
				if !slowBefore[key] {
					fmt.Fprintf(&diagLog, "%s slow pid=%d app=%q state=%s wait=%s query_age=%.2f xact_age=%.2f blockers=%s waiting_for=%q query=%q\n",
						at, pid, app, state, wait, queryAge, xactAge, blockers, waiting, query)
				}
			}
			rows.Close()
			for key := range slowBefore {
				if !slowNow[key] {
					fmt.Fprintf(&diagLog, "%s ended %s\n", at, key)
				}
			}
			slowBefore = slowNow
			holdRows, err := conn.Query(ctx, `select name, holder::text || ' expires=' || to_char(expires_at at time zone 'UTC', 'HH24:MI:SS.MS') || ' xmin=' || xmin::text
				from duty_holds where name in ('delivery-intake-delivery-events', 'delivery-intake-legion-state-events', 'search-text-versions-fill')`)
			if err != nil {
				fmt.Fprintf(&diagLog, "%s diag holds: %v\n", at, err)
				return
			}
			for holdRows.Next() {
				var name, row string
				if err := holdRows.Scan(&name, &row); err != nil {
					fmt.Fprintf(&diagLog, "%s diag hold scan: %v\n", at, err)
					break
				}
				if holdsBefore[name] != row {
					holdsBefore[name] = row
					fmt.Fprintf(&diagLog, "%s hold %s holder=%s\n", at, name, row)
				}
			}
			holdRows.Close()
			select {
			case <-diagStop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	processes[0] = start(0, app)
	phase = time.Now()
	processes[0].waitHealthy(t)
	for _, durable := range append(slices.Clone(deliveryDurables), envoybustest.DispatchLegionStateDurable) {
		processes[0].awaitLoggedLine(t, logLine(bound, "name", durable))
	}
	t.Logf("process 0 became healthy and bound its initial durables in %v after start", time.Since(phase).Round(time.Millisecond))
	close(diagStop)
	<-diagDone
	t.Logf("diag: database sampler from process 0's start to its bind:\n%s", diagLog.String())
	t.Logf("diag: process 0 output to its bind:\n%s", processes[0].Output.String())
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

	processes[0].awaitLinesQueuedSoFar(t)
	phase = time.Now()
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
	type holdRow struct {
		Name string
		Left float64
	}
	rows, err := locker.Query(ctx, `select name, extract(epoch from expires_at - statement_timestamp())::float8
		from duty_holds where name = any($1) for update`, holds)
	if err != nil {
		t.Fatalf("lock the intakes' hold rows: %v", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowToStructByPos[holdRow])
	if err != nil || len(locked) != len(holds) {
		t.Fatalf("locked the hold rows %v (%v), want %v: process 0 held no hold to lapse", locked, err, holds)
	}
	ttl := intakeHoldTTL(t)
	for _, hold := range locked {
		if left := time.Duration(hold.Left * float64(time.Second)); left > ttl/2 {
			t.Fatalf("process 0's %s had %v left when it exited, more than %v, half the intake hold's %v: "+
				"the processes ran without DISPATCH_TEST_DELIVERY_SHORT_HOLDS, so the standby waits out a deployment's hold",
				hold.Name, left.Round(time.Millisecond), ttl/2, ttl)
		}
	}
	t.Logf("holder exit took %v; hold rows locked %v after exit",
		holderExited.Sub(phase).Round(time.Millisecond), time.Since(holderExited).Round(time.Millisecond))
	phase = time.Now()
	storetest.WaitForLockWaiters(t, locker, len(holds))
	t.Logf("the takeover attempt queued behind the hold-row lock in %v", time.Since(phase).Round(time.Millisecond))
	if err := locker.Rollback(ctx); err != nil {
		t.Fatalf("let the standby's takings of the holds go: %v", err)
	}
	released := time.Now()
	for _, durable := range deliveryDurables {
		for !processes[1].loggedLine(logLine(bound, "name", durable)) {
			if time.Since(released) > budgetTakeOverWithin {
				t.Fatalf("the standby did not bind %s within %v of taking its hold\n%s",
					durable, budgetTakeOverWithin, processes[1].Output.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	t.Logf("the standby bound the delivery durable %v after it took the hold", time.Since(released).Round(time.Millisecond))
	phase = time.Now()
	waitForEveryEventPublished(t, database)
	outboxDrained := time.Now()

	byProcess, total, samples := peaks()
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
	return store.TextNamesSQLState(output, pgerrcode.TooManyConnections) || strings.Contains(output, "remaining connection slots")
}

func intakeHoldTTL(t *testing.T) time.Duration {
	t.Helper()
	for _, row := range oplimit.All() {
		if row.Package == "internal/dispatch/delivery" && row.Name == "intakeHoldTTL" {
			ttl, err := time.ParseDuration(row.Value)
			if err != nil {
				t.Fatalf("read delivery's intakeHoldTTL %q: %v", row.Value, err)
			}
			return ttl
		}
	}
	t.Fatal("delivery declares no intakeHoldTTL among its operating limits")
	return 0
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
