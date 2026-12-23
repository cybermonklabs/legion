package api

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// updateCutFixtures rewrites cutRequestLinesFixture from the request lines
// TestCaptureCutRequestLineFixtures captures.
var updateCutFixtures = flag.Bool("update-cut-fixtures", false,
	"rewrite testdata/cut-request-lines.txt from the request lines TestCaptureCutRequestLineFixtures captures")

// cutRequestLinesFixture holds the request line the server writes for each shape of line a count
// of the reads at a cut reads (TestCaptureCutRequestLineFixtures). accesslog's
// TestCutCountParserHandlesAllCapturedRequestLineShapes reads it.
var cutRequestLinesFixture = filepath.Join("testdata", "cut-request-lines.txt")

// cutFixtureTime is the time each captured line names in place of the time it was written.
var cutFixtureTime = time.Date(2026, 12, 1, 9, 0, 0, 250*int(time.Millisecond), time.UTC)

// cutFixtureAddress is the address each captured line names as its address and its peer in place
// of the request's.
const cutFixtureAddress = "192.0.2.1"

// cutFixtureMeasures are the fields of a request line that measure its run: the time it took, the
// bytes it wrote and its waits on others (accesslog.Timing). A captured line names each as 0.
var cutFixtureMeasures = []string{"elapsed_ms", "bytes", "db_ms", "db_calls", "db_wait_ms", "roster_wait_ms"}

// normalizeCutLine is the capture's ReplaceAttr: it writes the time, the addresses and the
// measures of a line as the fixture names them (cutFixtureTime, cutFixtureAddress,
// cutFixtureMeasures), which differ on every run, and leaves every other field as the server
// wrote it.
func normalizeCutLine(groups []string, attr slog.Attr) slog.Attr {
	switch {
	case len(groups) > 0:
		return attr
	case attr.Key == slog.TimeKey:
		return slog.Time(slog.TimeKey, cutFixtureTime)
	case attr.Key == "address" || attr.Key == "peer":
		return slog.String(attr.Key, cutFixtureAddress)
	case slices.Contains(cutFixtureMeasures, attr.Key):
		return slog.Int64(attr.Key, 0)
	}
	return attr
}

// cutStatementWaiting is the backend of this test's database whose statement, one the store
// bound under a cut (it names a shadow, `<table> as not materialized (`), waits on a lock, or 0
// when none does.
func cutStatementWaiting(t *testing.T, rig *asOfRig) int {
	t.Helper()
	var backend int
	err := rig.database.Pool.QueryRow(t.Context(), `
		select pid from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+` and query like '%as not materialized (%'
		order by pid limit 1`).Scan(&backend)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the backends that wait on a lock: %v", err)
	}
	return backend
}

// serveInterrupted serves request while the test holds events, which every shadow reads, so the
// request's first statement bound at its cut waits on the lock, and calls interrupt with that
// statement's backend once it waits. It lets events go once the interrupt has ended the wait, the
// handler having returned or the backend waiting no more, and answers what the request was
// answered.
func serveInterrupted(t *testing.T, rig *asOfRig, request *http.Request, interrupt func(backend int)) *httptest.ResponseRecorder {
	t.Helper()
	release := holdLock(t, rig.database, "lock table events in access exclusive mode")
	response := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.handler.ServeHTTP(response, request)
	}()
	backend := testwait.Until(t, "a statement the store bound under the cut to wait on events", func() (int, bool) {
		backend := cutStatementWaiting(t, rig)
		return backend, backend != 0
	})
	interrupt(backend)
	testwait.Until(t, fmt.Sprintf("the request to return or backend %d to wait no more", backend), func() (bool, bool) {
		select {
		case <-served:
			return true, true
		default:
		}
		var waits bool
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`)`, backend).Scan(&waits); err != nil {
			t.Fatalf("read whether backend %d waits: %v", backend, err)
		}
		return !waits, !waits
	})
	release()
	testwait.Receive(t, "the interrupted request's handler to return", served)
	return response
}

// requestLineFields are the fields of a request line as slog's text handler writes them, each as
// written, a quoted value whole.
func requestLineFields(line string) []string {
	var fields []string
	for rest := line; rest != ""; {
		key, after, _ := strings.Cut(rest, "=")
		end := strings.IndexByte(after, ' ')
		if strings.HasPrefix(after, `"`) {
			if literal, err := strconv.QuotedPrefix(after); err == nil {
				end = len(literal)
			}
		}
		if end < 0 {
			end = len(after)
		}
		fields = append(fields, key+"="+after[:end])
		rest = strings.TrimPrefix(after[end:], " ")
	}
	return fields
}

// TestCaptureCutRequestLineFixtures captures the request line the server's own handler chain
// writes (register's routes, each behind accesslog's handler, on a real Postgres through the cut
// decorator, as the other past-time tests serve them) for each shape of line that a count of the
// reads at a cut must read, in this order:
//
//  1. 200 at as_of on GET /api/v1/issues/{key};
//  2. 200 at the token's cut on GET /api/v1/issues/{key};
//  3. 200 at as_of on a second route that answers as_of, GET /api/v1/issues/{key}/asks;
//  4. 200 at no cut on GET /api/v1/issues/{key};
//  5. 404 at as_of: the read at the cut of an issue written after it;
//  6. 499 at as_of: the client closes the request while its statement bound at the cut waits on
//     a lock the test holds on events, so the line names accesslog.StatusClientClosed;
//  7. 500 at the token's cut: the test cancels that statement on its backend (pg_cancel_backend,
//     SQLSTATE 57014, as TestNearCopyChecksRecordTheStepAReadWaitedAt cancels a statement and as a
//     statement_timeout ends one), so the handler answers 500 INTERNAL;
//  8. 200 at no cut with the user agent `probe cut=as_of decoy`, which the line writes quoted;
//  9. HEAD at as_of on /api/v1/issues/{key}, which the mux serves with the GET route's handler.
//
// Each request writes exactly one request line, of its shape's method, route, status and cut,
// which horizontest.Field reads. The line's time, its address and peer and its measures differ on
// every run, so the capture's logger writes them as the fixture names them (normalizeCutLine);
// every other field is the server's own. Under -update-cut-fixtures the lines are written to
// cutRequestLinesFixture; without it they are compared with that file field by field, so the file
// stays what the server writes.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the request lines.
func TestCaptureCutRequestLineFixtures(t *testing.T) {
	rig := newAsOfRig(t)
	issue := createInteractionIssue(t, rig.handler, "CUTLINE", "Read at a cut", "")
	rig.settle(t)
	cut := rig.cut(t)
	awaitDatabasePast(t, rig.database, cut.Time())
	later := asOfIssue(t, rig.handler, map[string]any{"project": "CUTLINE", "title": "Written after the cut"})
	rig.settle(t)
	token := rig.cutCaller(t, cut)
	logged := &logBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, &slog.HandlerOptions{ReplaceAttr: normalizeCutLine}))

	const issueRoute, asksRoute = "/api/v1/issues/{key}", "/api/v1/issues/{key}/asks"
	const decoy = "probe cut=as_of decoy"
	target := "/api/v1/issues/" + issue.Key
	serve := func(request *http.Request) int {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response.Code
	}
	shapes := []struct {
		name string
		send func(t *testing.T) int
		// answered is the status the client is sent; the line names status, which differs from
		// it where the client closed the request.
		answered, status int
		method, route    string
		cut, userAgent   string
	}{
		{name: "200 at as_of", send: func(t *testing.T) int {
			return documentRead(t, rig.handler, withAsOf(t, target, cut)).status
		}, answered: http.StatusOK, status: http.StatusOK, method: http.MethodGet, route: issueRoute, cut: "as_of"},
		{name: "200 at the token's cut", send: func(t *testing.T) int {
			return rig.read(t, token, target, false).status
		}, answered: http.StatusOK, status: http.StatusOK, method: http.MethodGet, route: issueRoute, cut: "token"},
		{name: "200 at as_of on a second route", send: func(t *testing.T) int {
			return documentRead(t, rig.handler, withAsOf(t, target+"/asks", cut)).status
		}, answered: http.StatusOK, status: http.StatusOK, method: http.MethodGet, route: asksRoute, cut: "as_of"},
		{name: "200 at no cut", send: func(t *testing.T) int {
			return documentRead(t, rig.handler, target).status
		}, answered: http.StatusOK, status: http.StatusOK, method: http.MethodGet, route: issueRoute},
		{name: "404 at as_of", send: func(t *testing.T) int {
			return documentRead(t, rig.handler, withAsOf(t, "/api/v1/issues/"+later.Key, cut)).status
		}, answered: http.StatusNotFound, status: http.StatusNotFound, method: http.MethodGet, route: issueRoute, cut: "as_of"},
		{name: "499 at as_of", send: func(t *testing.T) int {
			ctx, closeClient := context.WithCancel(t.Context())
			defer closeClient()
			request := newDispatchRequest(t, http.MethodGet, withAsOf(t, target, cut), nil, "alice").WithContext(ctx)
			return serveInterrupted(t, rig, request, func(int) { closeClient() }).Code
		}, answered: http.StatusInternalServerError, status: accesslog.StatusClientClosed, method: http.MethodGet, route: issueRoute, cut: "as_of"},
		{name: "500 at the token's cut", send: func(t *testing.T) int {
			request := rig.key.presenting(t, http.MethodGet, target, token.token, nil)
			return serveInterrupted(t, rig, request, func(backend int) {
				var cancelled bool
				if err := rig.database.Pool.QueryRow(t.Context(), `select pg_cancel_backend($1)`, backend).Scan(&cancelled); err != nil || !cancelled {
					t.Fatalf("cancel the statement of backend %d: cancelled %t, %v", backend, cancelled, err)
				}
			}).Code
		}, answered: http.StatusInternalServerError, status: http.StatusInternalServerError, method: http.MethodGet, route: issueRoute, cut: "token"},
		{name: "200 at no cut with a decoy user agent", send: func(t *testing.T) int {
			request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
			request.Header.Set("User-Agent", decoy)
			return serve(request)
		}, answered: http.StatusOK, status: http.StatusOK, method: http.MethodGet, route: issueRoute, userAgent: decoy},
		{name: "HEAD at as_of", send: func(t *testing.T) int {
			return serve(newDispatchRequest(t, http.MethodHead, withAsOf(t, target, cut), nil, "alice"))
		}, answered: http.StatusOK, status: http.StatusOK, method: http.MethodHead, route: issueRoute, cut: "as_of"},
	}
	captured := make([]string, 0, len(shapes))
	for _, shape := range shapes {
		mark := logged.Len()
		answered := shape.send(t)
		lines := accesslogtest.Lines(logged.String()[mark:])
		if len(lines) != 1 {
			t.Fatalf("%s: the request wrote %d request lines, want one:\n%s", shape.name, len(lines), strings.Join(lines, "\n"))
		}
		line := lines[0]
		if answered != shape.answered {
			t.Fatalf("%s: the request was answered %d, want %d: %s", shape.name, answered, shape.answered, line)
		}
		for key, want := range map[string]string{"method": shape.method, "route": shape.route, "status": strconv.Itoa(shape.status)} {
			if got, _ := horizontest.Field(line, key); got != want {
				t.Fatalf("%s: the line names %s=%q, want %q: %s", shape.name, key, got, want, line)
			}
		}
		if got, found := horizontest.Field(line, "cut"); got != shape.cut || found != (shape.cut != "") {
			t.Fatalf("%s: the line names cut %q (present %t), want %q (present %t): %s", shape.name, got, found, shape.cut, shape.cut != "", line)
		}
		if got, _ := horizontest.Field(line, "user_agent"); got != shape.userAgent {
			t.Fatalf("%s: the line names user_agent %q, want %q: %s", shape.name, got, shape.userAgent, line)
		}
		captured = append(captured, line)
	}

	written := strings.Join(captured, "\n") + "\n"
	if *updateCutFixtures {
		if err := os.WriteFile(cutRequestLinesFixture, []byte(written), 0o644); err != nil {
			t.Fatalf("write %s: %v", cutRequestLinesFixture, err)
		}
		return
	}
	data, err := os.ReadFile(cutRequestLinesFixture)
	if err != nil {
		t.Fatalf("read %s: %v (run with -update-cut-fixtures to write it)", cutRequestLinesFixture, err)
	}
	held := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(held) != len(captured) {
		t.Fatalf("%s holds %d lines and the server wrote %d; run with -update-cut-fixtures.\nheld:\n%s\nwritten:\n%s",
			cutRequestLinesFixture, len(held), len(captured), data, written)
	}
	for index, shape := range shapes {
		heldFields, writtenFields := requestLineFields(held[index]), requestLineFields(captured[index])
		for field := range max(len(heldFields), len(writtenFields)) {
			heldField, writtenField := "", ""
			if field < len(heldFields) {
				heldField = heldFields[field]
			}
			if field < len(writtenFields) {
				writtenField = writtenFields[field]
			}
			if heldField != writtenField {
				t.Errorf("%s line %d (%s), field %d: the file holds %q, the server wrote %q; run with -update-cut-fixtures",
					cutRequestLinesFixture, index+1, shape.name, field+1, heldField, writtenField)
			}
		}
	}
}
