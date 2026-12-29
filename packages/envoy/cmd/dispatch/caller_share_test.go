package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const projectListFragment = `coalesce(open_asks.total, 0), p.gated_steps`

// TestTheServedProcessChargesEachCaller holds production's wiring: the built binary gives its
// router and its API one ledger on the registry /metrics serves (cmd/dispatch's main). A person's
// request and the shared token's with no session each charge their database time to their kind,
// so a scrape of /metrics shows the person counter and the address counter each at no less than
// the sum of the db_ms on that kind's lines, above 0, and less than 1 ms a line above it: a line's
// db_ms is that time cut to the millisecond.
//
// A line's db_ms is whole milliseconds, rounded down, and a fast runner answers the list's one
// statement in under 1 ms, so each request is made to spend at least 2 ms in the database: the
// test holds delivery_rank_project_revisions, a table the statement reads, in access exclusive
// mode, and lets it go once the database's own clock shows the statement's backend waiting behind
// it for 2 ms (heldListRequest). With the ledger's charge removed the counters stay at 0 while the
// lines carry that time, and the test fails.
func TestTheServedProcessChargesEachCaller(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	sent := 0
	for _, caller := range []struct {
		name, header, value, kind string
	}{
		{"the person", "X-Dispatch-User", dispatchTestLogin, "person"},
		{"the shared token with no session", "Authorization", "Bearer " + dispatchTestAgentToken, "address"},
	} {
		heldListRequest(t, database, process, caller.name, caller.header, caller.value)
		sent++
		testwait.Until(t, fmt.Sprintf("the access line for %s's request", caller.name), func() (withOutput[string], bool) {
			seen := len(accesslogtest.Lines(process.Output.String()))
			return readWith(fmt.Sprintf("%d of %d access lines", seen, sent), process.Output), seen >= sent
		})
		if spent, _ := chargedOnLines(t, process.Output.String()); spent[caller.kind] < 2 {
			t.Fatalf("%s's request waited 2 ms behind the held table by the database's clock, and its %s lines carry %d ms of db_ms:\n%s",
				caller.name, caller.kind, spent[caller.kind], process.Output.String())
		}
	}
	charged, lines := chargedOnLines(t, process.Output.String())
	scraped := scrapeMetrics(t, process)
	for _, kind := range []string{"person", "address"} {
		if counter := counterOn(t, scraped, kind); counter < charged[kind] || counter >= charged[kind]+lines[kind] {
			t.Errorf("/metrics carries %d ms for %s, want at least the %d ms of db_ms on its %d lines and less than 1 ms a line more:\n%s\nthe process's output:\n%s",
				counter, kind, charged[kind], lines[kind], metricLines(scraped, accesslog.CallerDatabaseSeconds), process.Output.String())
		}
	}
}

// TestAStoppingServerLogsTheShareLinesOfEachMinuteThatEndsBeforeItExits holds that the share loop
// runs as long as the process does. A caller spends time in a minute, the server is told to stop
// inside that minute, and the minute ends while the stop still waits: for a request that holds a
// statement open past the HTTP drain, or, with every request ended, for a connection that something
// else took before the pool closes. The minute's line comes in both. So does the line of the next
// minute, which ends after serveUntilStopped has returned, as minutes can while main's own defers
// close NATS and end the GitHub loops.
//
// Controls, each a planted edit: startShares runs the loop on the server's own context, and both
// rows fail while the stop waits; the loop ends once serveUntilStopped has returned, and both fail
// at the next minute.
//
//nolint:paralleltest // it replaces the process's default logger (capturedLog).
func TestAStoppingServerLogsTheShareLinesOfEachMinuteThatEndsBeforeItExits(t *testing.T) {
	const heldStatement = `select count(*) from projects`
	for _, row := range []struct {
		name        string
		requestOpen bool
	}{
		{"a request that holds a statement open", true},
		{"no request open and a connection that something else holds as the pool closes", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			logged := capturedLog(t)
			minute := time.Date(2026, 12, 28, 13, 20, 0, 0, time.UTC)
			fake := clocktest.New(minute.Add(30 * time.Second))
			shares := accesslog.NewShares(metrics.New(), fake)
			ctx, signal := context.WithCancel(context.Background())
			defer signal()
			(&jobRunner{roles: roles.All}).startShares(ctx, shares)
			fake.AwaitArmedAt(t, "the share loop's first minute boundary", minute.Add(time.Minute))
			spend := func() {
				accesslog.HandlerFunc("/spends", func(_ http.ResponseWriter, r *http.Request) {
					accesslog.Note(r.Context(), accesslog.KindUser, "spender@d.example")
					accesslog.TimingOf(r.Context()).AddDatabase(600*time.Millisecond, 1)
				}, shares)(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/spends", nil))
			}
			var want []string
			requireMinuteLogged := func(when string) {
				t.Helper()
				start := minute.Add(time.Duration(len(want)) * time.Minute)
				end := start.Add(time.Minute)
				if armed := fake.Armed(); !slices.Equal(armed, []time.Time{end}) {
					t.Fatalf("%s, the share loop waits for %v, want the end of the minute, %v", when, armed, end)
				}
				fake.Set(end)
				fake.AwaitArmedAt(t, "the share loop's next minute boundary, armed once its report is out", end.Add(time.Minute))
				want = append(want, accesslogtest.ShareLine(start, "person", "spender@d.example", 600, "1.000", 600))
				if lines := accesslogtest.ShareLines(logged.String()); !slices.EqualFunc(lines, want, strings.HasSuffix) {
					t.Fatalf("%s, the share lines are %q, want them to end %q", when, lines, want)
				}
			}

			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: accesslog.HandlerFunc("/holds", func(w http.ResponseWriter, r *http.Request) {
				if _, err := database.Pool.Exec(r.Context(), heldStatement); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
			}, nil)}
			letGo := func() {}
			waits := make(chan struct{})
			waitIntakes, deregister := func() { close(waits) }, func() {}
			if !row.requestOpen {
				waitIntakes, deregister = func() {}, func() {
					defer close(waits)
					taken, err := database.Pool.Acquire(context.Background())
					if err != nil {
						t.Errorf("take a connection before the pool closes: %v", err)
						return
					}
					letGo = taken.Release
				}
			}
			service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
			stopped := make(chan error, 1)
			go func() {
				_, err := serveUntilStopped(ctx, signal, server, startServing(signal, server, listener), service, database.Pool,
					func(time.Time) {}, func() {}, waitIntakes, deregister, nil, nil, quickHTTPDrain, shutdownProbes(0))
				stopped <- err
			}()
			spend()
			if row.requestOpen {
				hold := coverageHold(t, database, "projects")
				answered := make(chan error, 1)
				go func() {
					response, err := http.Get("http://" + listener.Addr().String() + "/holds")
					if err == nil {
						_ = response.Body.Close()
						if response.StatusCode != http.StatusOK {
							err = errors.New(response.Status)
						}
					}
					answered <- err
				}()
				storetest.WaitForStatementBehind(t, database, hold, heldStatement)
				letGo = func() {
					endHold(t, hold)
					if err := testwait.Receive(t, "the last request to answer", answered); err != nil {
						t.Fatalf("the last request answered %v", err)
					}
				}
			}

			signal()
			testwait.Receive(t, "the stop to reach the wait that outlasts the minute", waits)
			if !row.requestOpen {
				testwait.Until(t, "the pool to begin to close", func() (error, bool) {
					_, err := database.Pool.Leases()
					return err, errors.Is(err, store.ErrPoolClosed)
				})
			}
			requireMinuteLogged("while the stop waits")
			select {
			case err := <-stopped:
				t.Fatalf("the server stopped (%v) before what it waits for was let go, so this row proves nothing", err)
			default:
			}
			letGo()
			if err := testwait.Receive(t, "serveUntilStopped to return", stopped); err != nil {
				t.Fatalf("serveUntilStopped: %v", err)
			}
			spend()
			requireMinuteLogged("once serveUntilStopped has returned")
		})
	}
}

func heldListRequest(t *testing.T, database *store.Store, process *dispatchProcess, name, header, value string) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds delivery_rank_project_revisions: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatalf("lift the holder's statement_timeout: %v", err)
	}
	if _, err := holder.Exec(ctx, `lock table delivery_rank_project_revisions in access exclusive mode`); err != nil {
		t.Fatalf("hold delivery_rank_project_revisions: %v", err)
	}
	type answer struct {
		status string
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, process.url("/api/v1/projects"), nil)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		request.Header.Set(header, value)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		answered <- answer{status: response.Status}
	}()
	testwait.Eventually(t, fmt.Sprintf("%s's list statement to wait 2 ms behind the held table", name), func() bool {
		select {
		case early := <-answered:
			t.Fatalf("GET /api/v1/projects as %s answered %q (%v) before its statement queued behind the held table:\n%s",
				name, early.status, early.err, process.Output.String())
		default:
		}
		rows, err := database.Pool.Query(ctx, `
			select distinct a.pid from pg_stat_activity a
			join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.state = 'active' and strpos(a.query, $1) > 0
			  and not l.granted and l.relation = 'delivery_rank_project_revisions'::regclass
			  and clock_timestamp() - l.waitstart >= interval '2 milliseconds'
		`, projectListFragment)
		if err != nil {
			t.Fatalf("read the list statement's backend: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the list statement's backend: %v", err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return true
			}
		}
		return false
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let delivery_rank_project_revisions go: %v", err)
	}
	got := testwait.Receive(t, fmt.Sprintf("GET /api/v1/projects as %s to answer once the table was let go", name), answered)
	if got.err != nil || got.status != "200 OK" {
		t.Fatalf("GET /api/v1/projects as %s answered %q (%v):\n%s", name, got.status, got.err, process.Output.String())
	}
}

var callerKindField = regexp.MustCompile(` caller_kind=(\S+) `)

func chargedOnLines(t *testing.T, output string) (milliseconds, lines map[string]int64) {
	t.Helper()
	milliseconds, lines = map[string]int64{}, map[string]int64{}
	for _, line := range accesslogtest.Lines(output) {
		kind := "address"
		if match := callerKindField.FindStringSubmatch(line); match != nil {
			switch match[1] {
			case accesslog.KindUser:
				kind = "person"
			case accesslog.KindSession:
				kind = "session"
			}
		}
		milliseconds[kind] += accesslogtest.Timings(t, line)[0]
		lines[kind]++
	}
	return milliseconds, lines
}

func counterOn(t *testing.T, scraped, kind string) int64 {
	t.Helper()
	sample := regexp.MustCompile(`\n` + regexp.QuoteMeta(accesslog.CallerDatabaseSeconds) + `\{caller_kind="` + regexp.QuoteMeta(kind) + `"\} (\d+)\.(\d{3})\n`)
	match := sample.FindStringSubmatch(scraped)
	if match == nil {
		t.Fatalf("/metrics carries no %s series for %s:\n%s", accesslog.CallerDatabaseSeconds, kind, metricLines(scraped, accesslog.CallerDatabaseSeconds))
	}
	seconds, _ := strconv.ParseInt(match[1], 10, 64)
	milliseconds, _ := strconv.ParseInt(match[2], 10, 64)
	return seconds*1000 + milliseconds
}

func scrapeMetrics(t *testing.T, process *dispatchProcess) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, process.url("/metrics"), nil)
	if err != nil {
		t.Fatalf("build the scrape: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics answered %s (%v):\n%s", response.Status, err, body)
	}
	return "\n" + string(body)
}

func metricLines(scraped, metric string) string {
	var lines []string
	for _, line := range strings.Split(scraped, "\n") {
		if strings.Contains(line, metric) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}
