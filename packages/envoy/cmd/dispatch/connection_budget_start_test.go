package main

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
)

// The pair DISPATCH_CONNECTION_BUDGET and DISPATCH_CONNECTION_PROCESSES as the boot reads it, with
// no Postgres: processes whose connections fill the budget exactly fit; a budget one connection
// short refuses, naming the budget, the processes, the connections of one process and their
// product; either setting alone refuses, naming the other; neither is no budget; and a value that
// is not a positive integer refuses, naming its setting.
func TestTheConnectionBudgetRefusesAProductAboveIt(t *testing.T) {
	t.Parallel()
	demand := store.ConnectionsFor(roles.All, store.PoolSizes{})
	perProcess := strconv.Itoa(demand)
	full := 2 * demand
	type row struct {
		name   string
		values map[string]string
		want   connectionBudget
		// refusal is each part the error names; nil wants no error.
		refusal []string
	}
	rows := []row{
		{
			name:   "two processes fill the budget exactly",
			values: map[string]string{"DISPATCH_CONNECTION_BUDGET": strconv.Itoa(full), "DISPATCH_CONNECTION_PROCESSES": "2"},
			want:   connectionBudget{Budget: full, Processes: 2, ConnectionsPerProcess: demand},
		},
		{
			name:   "whitespace around each value is ignored",
			values: map[string]string{"DISPATCH_CONNECTION_BUDGET": " " + strconv.Itoa(full) + "\n", "DISPATCH_CONNECTION_PROCESSES": " 2 "},
			want:   connectionBudget{Budget: full, Processes: 2, ConnectionsPerProcess: demand},
		},
		{
			name:   "a budget one connection short of two processes",
			values: map[string]string{"DISPATCH_CONNECTION_BUDGET": strconv.Itoa(full - 1), "DISPATCH_CONNECTION_PROCESSES": "2"},
			refusal: []string{
				"DISPATCH_CONNECTION_BUDGET=" + strconv.Itoa(full-1) + ":",
				"DISPATCH_CONNECTION_PROCESSES=2 processes",
				"up to " + perProcess + " connections each",
				"hold " + strconv.Itoa(full) + " connections together",
			},
		},
		{name: "neither set", values: nil, want: connectionBudget{}},
		{
			name:   "both empty",
			values: map[string]string{"DISPATCH_CONNECTION_BUDGET": "", "DISPATCH_CONNECTION_PROCESSES": " "},
			want:   connectionBudget{},
		},
		{
			name:    "the budget alone",
			values:  map[string]string{"DISPATCH_CONNECTION_BUDGET": strconv.Itoa(full)},
			refusal: []string{"DISPATCH_CONNECTION_BUDGET=" + strconv.Itoa(full) + " is set without DISPATCH_CONNECTION_PROCESSES"},
		},
		{
			name:    "the processes alone",
			values:  map[string]string{"DISPATCH_CONNECTION_PROCESSES": "2"},
			refusal: []string{"DISPATCH_CONNECTION_PROCESSES=2 is set without DISPATCH_CONNECTION_BUDGET"},
		},
		// 10^17 processes at this demand can hold more connections than the largest int:
		// product taken in int wraps below the budget and would fit.
		{
			name:   "a process count whose product passes the largest int",
			values: map[string]string{"DISPATCH_CONNECTION_BUDGET": strconv.Itoa(full), "DISPATCH_CONNECTION_PROCESSES": "100000000000000000"},
			refusal: []string{
				"DISPATCH_CONNECTION_BUDGET=" + strconv.Itoa(full) + ":",
				"DISPATCH_CONNECTION_PROCESSES=100000000000000000 processes",
				"hold " + perProcess + "00000000000000000 connections together",
			},
		},
	}
	for name, other := range map[string]string{
		"DISPATCH_CONNECTION_BUDGET":    "DISPATCH_CONNECTION_PROCESSES",
		"DISPATCH_CONNECTION_PROCESSES": "DISPATCH_CONNECTION_BUDGET",
	} {
		for _, invalid := range []string{"0", "-5", "+3", "1.5", "lots"} {
			rows = append(rows, row{
				name:    name + "=" + invalid,
				values:  map[string]string{name: invalid, other: "2000"},
				refusal: []string{fmt.Sprintf("%s=%q (expected a positive integer)", name, invalid)},
			})
		}
	}
	for _, row := range rows {
		var problems settingProblems
		got := collectConnectionBudget(envGetter(row.values), roles.All, store.PoolSizes{}, &problems)
		err := problems.first()
		if row.refusal == nil {
			if err != nil || got != row.want {
				t.Errorf("%s (%v): got %+v, %v, want %+v and no error", row.name, row.values, got, err, row.want)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s (%v): got %+v and no error, want a refusal naming %q", row.name, row.values, got, row.refusal)
			continue
		}
		for _, part := range row.refusal {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("%s (%v): the refusal %q does not name %q", row.name, row.values, err, part)
			}
		}
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestWorkerConnectionBudgetUsesItsConfiguredPoolSizes(t *testing.T) {
	const shared, processes = 16, 2
	demand := store.ConnectionsFor(roles.Set(roles.Worker), store.PoolSizes{Shared: new(shared)})
	product := processes * demand
	values := map[string]string{
		"DISPATCH_ROLES":                "worker",
		"DISPATCH_POOL_SIZE_SHARED":     strconv.Itoa(shared),
		"DISPATCH_CONNECTION_PROCESSES": strconv.Itoa(processes),
		"DISPATCH_CONNECTION_BUDGET":    strconv.Itoa(product),
	}
	var logged cmdtest.LockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	boot := resolveWith(t, values)
	logConnectionBudget(boot.ConnectionBudget)
	want := fmt.Sprintf(`msg="dispatch: connection budget" budget=%d processes=%d connections_per_process=%d connections=%d`+"\n",
		product, processes, demand, product)
	if line := logged.Lines(`msg="dispatch: connection budget"`); !strings.HasSuffix(line, want) || strings.Count(line, "\n") != 1 {
		t.Errorf("the worker's start line is %q, want one ending %q", line, want)
	}

	values["DISPATCH_CONNECTION_BUDGET"] = strconv.Itoa(product - 1)
	_, err := resolveBootConfig(bootEnvironment(values))
	if err == nil {
		t.Fatal("the worker's boot resolved with a budget one connection short")
	}
	for _, part := range []string{
		fmt.Sprintf("DISPATCH_CONNECTION_BUDGET=%d:", product-1),
		fmt.Sprintf("DISPATCH_CONNECTION_PROCESSES=%d processes", processes),
		fmt.Sprintf("up to %d connections each", demand),
		fmt.Sprintf("hold %d connections together", product),
	} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the worker's boot refusal %q does not name %q", err, part)
		}
	}
}

// Processes whose connections fill the budget exactly start: the process logs one start line
// naming the budget, the processes, the connections of one process and their product, and serves
// /healthz. It reaches its database through a counting relay, whose accepts are the control of
// TestDispatchRefusesAConnectionBudgetItsProcessesPassAndOpensNoConnection: that relay sees the
// process's connections.
func TestDispatchStartsAtAConnectionBudgetItsProcessesFillExactly(t *testing.T) {
	t.Parallel()
	const processes = 2
	budget := processes * store.ConnectionsPerProcess
	process, relay := startDispatchUnderConnectionBudget(t, budget, processes)
	process.waitHealthy(t)
	output := process.Output.String()
	want := fmt.Sprintf(`msg="dispatch: connection budget" budget=%d processes=%d connections_per_process=%d connections=%d`,
		budget, processes, store.ConnectionsPerProcess, budget)
	if lines := process.Output.Lines(`msg="dispatch: connection budget"`); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, want+"\n") {
		t.Errorf("Dispatch logged the start lines %q, want one ending %q:\n%s", lines, want, output)
	}
	if strings.Contains(output, `msg="dispatch: no connection budget is set"`) {
		t.Errorf("Dispatch said no connection budget is set, under DISPATCH_CONNECTION_BUDGET=%d and DISPATCH_CONNECTION_PROCESSES=%d:\n%s", budget, processes, output)
	}
	if accepted := relay.accepted.Load(); accepted == 0 {
		t.Errorf("the relay in front of the database took no connection from the serving process, so a count of 0 shows nothing about a refused one:\n%s", output)
	}
}

// Processes whose connections pass the budget by one refuse the start before anything connects:
// the process exits 1 through the boot configuration's refusal, naming the budget, the processes,
// the connections of one process and their product, and never serves. Its DATABASE_URL names a
// relay to the test's Postgres that counts each connection it accepts, and it accepted none, so
// the process opened no connection, not even one it closed again.
func TestDispatchRefusesAConnectionBudgetItsProcessesPassAndOpensNoConnection(t *testing.T) {
	t.Parallel()
	const processes = 2
	product := processes * store.ConnectionsPerProcess
	budget := product - 1
	process, relay := startDispatchUnderConnectionBudget(t, budget, processes)
	if err := process.healthy(t); err == nil {
		t.Fatalf("Dispatch started and serves under DISPATCH_CONNECTION_BUDGET=%d with DISPATCH_CONNECTION_PROCESSES=%d, which may hold %d connections, and the relay to its database accepted %d connection(s):\n%s",
			budget, processes, product, relay.accepted.Load(), process.Output.String())
	}
	process.WaitExit(t, "its refused start")
	output := process.Output.String()
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("Dispatch exited %d, want 1:\n%s", code, output)
	}
	refusal := process.Output.Lines(`msg="dispatch: resolve boot config"`)
	for _, part := range []string{
		"DISPATCH_CONNECTION_BUDGET=" + strconv.Itoa(budget) + ":",
		"DISPATCH_CONNECTION_PROCESSES=" + strconv.Itoa(processes) + " processes",
		"up to " + strconv.Itoa(store.ConnectionsPerProcess) + " connections each",
		"hold " + strconv.Itoa(product) + " connections together",
	} {
		if !strings.Contains(refusal, part) {
			t.Errorf("Dispatch's boot refusal does not name %q:\n%s", part, output)
		}
	}
	if strings.Contains(output, `msg="dispatch: listening"`) || strings.Contains(output, `msg="dispatch: connection budget"`) {
		t.Errorf("Dispatch went on past the boot configuration it refused:\n%s", output)
	}
	if accepted := relay.accepted.Load(); accepted != 0 {
		t.Errorf("the relay in front of the database accepted %d connection(s) from the refused process, want none:\n%s", accepted, output)
	}
}

// A process with neither setting checks nothing, starts and serves, and says once that no
// connection budget is set.
func TestDispatchWithNoConnectionBudgetSaysSoOnceAndStarts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	output := process.Output.String()
	if lines := process.Output.Lines(`msg="dispatch: no connection budget is set"`); strings.Count(lines, "\n") != 1 {
		t.Errorf("Dispatch logged %q, want one line saying no connection budget is set:\n%s", lines, output)
	}
	if strings.Contains(output, `msg="dispatch: connection budget"`) {
		t.Errorf("Dispatch logged a connection budget with neither setting:\n%s", output)
	}
}

// startDispatchUnderConnectionBudget starts Dispatch on a database of its own under budget and
// processes, with DATABASE_URL naming a counting relay to that database. The harness reads the
// server's connection ceiling on the database's own URL, so every connection the relay counts is
// the process's.
func startDispatchUnderConnectionBudget(t *testing.T, budget, processes int) (*dispatchProcess, *countingRelay) {
	t.Helper()
	direct := storetest.Open(t).Pool.Config().ConnString()
	relay := startCountingRelay(t, direct)
	process := startDispatchProcessWith(t, direct, dispatchOptions{Env: map[string]string{
		"DATABASE_URL":                  relay.url,
		"DISPATCH_CONNECTION_BUDGET":    strconv.Itoa(budget),
		"DISPATCH_CONNECTION_PROCESSES": strconv.Itoa(processes),
	}})
	return process, relay
}

// countingRelay forwards each connection it accepts to the test's Postgres, and counts the accepts.
type countingRelay struct {
	// url is the database's URL through the relay.
	url      string
	accepted atomic.Int64
}

// startCountingRelay starts a relay to the database databaseURL names, on a loopback address of its
// own (testport.ListenLoopback), until the test ends.
func startCountingRelay(t *testing.T, databaseURL string) *countingRelay {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the database URL does not parse")
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the database relay: %v", err)
	}
	through := *target
	through.Host = listener.Addr().String()
	relay := &countingRelay{url: through.String()}
	done := make(chan struct{})
	var conns sync.WaitGroup
	t.Cleanup(func() {
		close(done)
		_ = listener.Close()
		conns.Wait()
	})
	conns.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			relay.accepted.Add(1)
			conns.Go(func() { forwardConnection(client, target.Host, done) })
		}
	})
	return relay
}

// forwardConnection copies client to upstream and back until either side ends or done closes,
// then closes both and returns once both copies have.
func forwardConnection(client net.Conn, upstream string, done <-chan struct{}) {
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		_ = client.Close()
		return
	}
	copied := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(server, client)
		copied <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, server)
		copied <- struct{}{}
	}()
	remaining := 2
	select {
	case <-copied:
		remaining--
	case <-done:
	}
	_ = client.Close()
	_ = server.Close()
	for ; remaining > 0; remaining-- {
		<-copied
	}
}

// connectionBudgetReachesTheBoot hands name, one of DISPATCH_CONNECTION_BUDGET and
// DISPATCH_CONNECTION_PROCESSES, to the boot (resolveBootConfig) through the settings read alone,
// and reads it back from the boot and from the start line main logs (logConnectionBudget): set
// with the other, its value, trimmed, in the boot and the line; unset with the other, no budget
// and the line saying so; set alone, a refusal naming the other; and a value that is not a
// positive integer refuses startup naming it.
func connectionBudgetReachesTheBoot(t *testing.T, name string) {
	t.Helper()
	other := map[string]string{
		"DISPATCH_CONNECTION_BUDGET":    "DISPATCH_CONNECTION_PROCESSES",
		"DISPATCH_CONNECTION_PROCESSES": "DISPATCH_CONNECTION_BUDGET",
	}[name]
	const processes = 3
	demand := store.ConnectionsFor(roles.All, store.PoolSizes{})
	budget := processes*demand + 1
	values := map[string]string{
		"DISPATCH_CONNECTION_BUDGET":    " " + strconv.Itoa(budget) + " ",
		"DISPATCH_CONNECTION_PROCESSES": " " + strconv.Itoa(processes) + " ",
	}
	var logged cmdtest.LockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
	boot := resolveWith(t, values)
	if want := (connectionBudget{Budget: budget, Processes: processes, ConnectionsPerProcess: demand}); boot.ConnectionBudget != want {
		t.Errorf("%v: ConnectionBudget = %+v, want %+v", values, boot.ConnectionBudget, want)
	}
	logConnectionBudget(boot.ConnectionBudget)
	want := fmt.Sprintf(`msg="dispatch: connection budget" budget=%d processes=%d connections_per_process=%d connections=%d`+"\n",
		budget, processes, demand, processes*demand)
	if line := logged.Lines(`msg="dispatch: connection budget"`); !strings.HasSuffix(line, want) || strings.Count(line, "\n") != 1 {
		t.Errorf("%v: the start line is %q, want one ending %q", values, line, want)
	}
	if boot := resolveWith(t, nil); boot.ConnectionBudget != (connectionBudget{}) {
		t.Errorf("neither set: ConnectionBudget = %+v, want none", boot.ConnectionBudget)
	}
	logConnectionBudget(connectionBudget{})
	if line := logged.Lines("no connection budget"); !strings.HasSuffix(line, `msg="dispatch: no connection budget is set"`+"\n") || strings.Count(line, "\n") != 1 {
		t.Errorf("neither set: the start line is %q, want one saying no connection budget is set", line)
	}
	refusedWith(t, map[string]string{name: values[name]}, name+"="+strings.TrimSpace(values[name])+" is set without "+other)
	for _, invalid := range []string{"0", "-5", "+3", "1.5", "lots"} {
		refusedWith(t, map[string]string{name: invalid, other: values[other]}, fmt.Sprintf("%s=%q (expected a positive integer)", name, invalid))
	}
}
