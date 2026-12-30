package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const projectListFragment = `coalesce(open_asks.total, 0), p.gated_steps`

// Whole-millisecond db_ms truncates fast statements to zero, so each request holds its list
// statement behind an exclusive table lock until the database's clock confirms a 2 ms wait. The
// counter holds the time before that cut: at least the db_ms on its kind's lines, and less than
// 1 ms a line more.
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
			seen := len(process.linesMatching(logLine(accesslog.Message)))
			return readWith(fmt.Sprintf("%d of %d access lines", seen, sent), process.Output), seen >= sent
		})
		charged, _, err := chargedOnLines(process.serverLines())
		if err != nil {
			t.Fatal(err)
		}
		if spent := charged[caller.kind]; spent < 2 {
			t.Fatalf("%s's request waited 2 ms behind the held table by the database's clock, and its %s lines carry %d ms of db_ms:\n%s",
				caller.name, caller.kind, spent, process.Output.String())
		}
	}
	charged, lines, err := chargedOnLines(process.serverLines())
	if err != nil {
		t.Fatal(err)
	}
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
				_, err := serveUntilStopped(ctx, signal, server, startServing(t.Context(), signal, server, listener), service, database.Pool,
					func(time.Time) {}, func() {}, waitIntakes, deregister, nil, nil, quickHTTPDrain, shutdownProbes(0), nil)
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

func TestChargedOnLinesSumsTheRequestLinesOfTheCloudForm(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
		read    bool
	}{
		{"text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }, false},
		{"slogJSON", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }, false},
		{"Cloud", logging.NewCloudHandler, true},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			render := func(t *testing.T, message string, attrs ...slog.Attr) string {
				t.Helper()
				var written strings.Builder
				record := slog.NewRecord(time.Date(2026, 12, 18, 17, 51, 17, 21_000_000, time.UTC), slog.LevelInfo, message, 0)
				record.AddAttrs(attrs...)
				if err := form.handler(&written).Handle(context.Background(), record); err != nil {
					t.Fatal(err)
				}
				return written.String()
			}
			requestAttrs := func(kind string, milliseconds int64) []slog.Attr {
				attrs := []slog.Attr{
					slog.String("method", http.MethodGet),
					slog.String("route", "/api/v1/projects"),
					slog.String("path", "/api/v1/projects"),
					slog.String("caller", "example-caller"),
					slog.String("host", "127.0.0.1:8766"),
					slog.String("address", "127.0.0.1"),
					slog.String("peer", "127.0.0.1"),
					slog.String("user_agent", "caller-share-reader"),
					slog.Int("status", http.StatusOK),
					slog.Int64("elapsed_ms", 43),
					slog.Int64("bytes", 123),
					slog.Int64("db_ms", milliseconds),
					slog.Int64("db_calls", 2),
					slog.Int64("db_wait_ms", 0),
					slog.Int64("roster_wait_ms", 0),
					slog.Int64("github_calls", 0),
				}
				if kind != "" {
					attrs = append(attrs, slog.String("caller_kind", kind))
				}
				return attrs
			}
			process := func(t *testing.T, output string) *dispatchProcess {
				t.Helper()
				p := &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}}
				if _, err := io.WriteString(p.Output, output); err != nil {
					t.Fatal(err)
				}
				return p
			}
			var output strings.Builder
			for _, request := range []struct {
				kind         string
				milliseconds int64
			}{
				{accesslog.KindUser, 7},
				{accesslog.KindUser, 11},
				{accesslog.KindSession, 13},
				{accesslog.KindSharedToken, 17},
				{"", 19},
				{accesslog.KindToken, 23},
			} {
				output.WriteString(render(t, accesslog.Message, requestAttrs(request.kind, request.milliseconds)...))
			}
			output.WriteString(render(t, "dispatch: request authenticated with a previous shared agent token",
				slog.Int("entry", 2),
				slog.String("address", "127.0.0.1"),
				slog.String("user_agent", "caller-share-reader"),
				slog.String("path", "/api/v1/projects"),
			))
			for _, nearMiss := range []struct {
				message, kind string
				milliseconds  int64
			}{
				{"dispatch: requests", accesslog.KindUser, 29},
				{"not dispatch: request", accesslog.KindSession, 31},
			} {
				attrs := append(requestAttrs(nearMiss.kind, nearMiss.milliseconds), slog.String("detail", accesslog.Message))
				output.WriteString(render(t, nearMiss.message, attrs...))
			}
			output.WriteString(strings.TrimSuffix(render(t, accesslog.Message, requestAttrs(accesslog.KindUser, 101)...), "\n"))
			p := process(t, output.String())
			completed, want, wantLines := 0, map[string]int64{}, map[string]int64{}
			if form.read {
				completed = 6
				want, wantLines = map[string]int64{"person": 18, "session": 13, "address": 59}, map[string]int64{"person": 2, "session": 1, "address": 3}
			}
			if got := len(p.linesMatching(logLine(accesslog.Message))); got != completed {
				t.Errorf("read %d completed request lines, want %d", got, completed)
			}
			if got, lines, err := chargedOnLines(p.serverLines()); err != nil || !maps.Equal(got, want) || !maps.Equal(lines, wantLines) {
				t.Errorf("chargedOnLines = %v, %v, %v; want %v on %v lines", got, lines, err, want, wantLines)
			}
			for _, field := range []string{"status", "elapsed_ms", "bytes", "db_ms", "db_calls", "db_wait_ms", "roster_wait_ms"} {
				for _, invalid := range []struct {
					name    string
					value   slog.Value
					missing bool
				}{
					{name: "missing", missing: true},
					{name: "not-an-integer", value: slog.StringValue("not-an-integer")},
					{name: "negative", value: slog.Int64Value(-1)},
					{name: "fractional", value: slog.Float64Value(1.5)},
					{name: "overflow", value: slog.Uint64Value(1 << 63)},
				} {
					t.Run(field+"/"+invalid.name, func(t *testing.T) {
						t.Parallel()
						var attrs []slog.Attr
						for _, attr := range requestAttrs(accesslog.KindUser, 7) {
							if attr.Key == field {
								if invalid.missing {
									continue
								}
								attr.Value = invalid.value
							}
							attrs = append(attrs, attr)
						}
						line := render(t, accesslog.Message, attrs...)
						lines := process(t, line).serverLines()
						if !form.read {
							if len(lines) != 0 {
								t.Errorf("read %q as a line of the server", line)
							}
							return
						}
						got, _, err := chargedOnLines(lines)
						if err == nil {
							t.Errorf("chargedOnLines = %v, %v; want a refusal for %s in %q", got, err, field, line)
						}
					})
				}
			}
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

func chargedOnLines(output []dispatchlog.Line) (milliseconds, lines map[string]int64, err error) {
	milliseconds, lines = map[string]int64{}, map[string]int64{}
	for _, line := range output {
		if line.Message != accesslog.Message {
			continue
		}
		var spent int64
		for _, name := range []string{"status", "elapsed_ms", "bytes", "db_ms", "db_calls", "db_wait_ms", "roster_wait_ms"} {
			raw, found := line.Field(name)
			value, err := strconv.ParseUint(raw, 10, 63)
			if !found || err != nil {
				return nil, nil, fmt.Errorf("access-log line %q has no non-negative int64 %s: %q", line.Raw, name, raw)
			}
			if name == "db_ms" {
				spent = int64(value)
			}
		}
		kind := "address"
		callerKind, _ := line.Field("caller_kind")
		switch callerKind {
		case accesslog.KindUser:
			kind = "person"
		case accesslog.KindSession:
			kind = "session"
		}
		milliseconds[kind] += spent
		lines[kind]++
	}
	return milliseconds, lines, nil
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
