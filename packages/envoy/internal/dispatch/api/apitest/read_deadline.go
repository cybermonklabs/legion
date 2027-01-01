//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/horizontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const ApiReadBound = 700 * time.Millisecond

type ReadAnswerForTest struct {
	Status  int
	Header  http.Header
	Body    []byte
	Took    time.Duration
	Request string
}

func ReadThroughBoundary(t *testing.T, server *httptest.Server, method, path string) ReadAnswerForTest {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	sent := time.Now()
	client := server.Client()
	client.Timeout = 30 * time.Second
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("%s %s: read the body: %v", method, path, err)
	}
	return ReadAnswerForTest{Status: response.StatusCode, Header: response.Header, Body: body, Took: time.Since(sent), Request: method + " " + path}
}

// ReadOnClock serves request under production's answer bounds, counted on fake alone.
func ReadOnClock(handler http.Handler, fake *clocktest.Fake, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	httpanswer.Wrap(handler, httpanswer.Options{Clock: fake}).ServeHTTP(response, request)
	return response
}

// AlmostDeclaredFor is the longest that work bounded by own may take under the read bound that its
// route declares for it.
func AlmostDeclaredFor(own time.Duration) time.Duration {
	return own + httpanswer.OwnBoundMargin - time.Millisecond
}

type SlowStatements struct {
	Clock *clocktest.Fake
	mu    sync.Mutex
	slow  map[string]time.Duration
}

// Read serves request on the clock, which moves by slow's time as the first statement that contains
// its text starts.
func (s *SlowStatements) Read(t *testing.T, handler http.Handler, request *http.Request, slow map[string]time.Duration) *httptest.ResponseRecorder {
	t.Helper()
	s.mu.Lock()
	s.slow = maps.Clone(slow)
	s.mu.Unlock()
	response := ReadOnClock(handler, s.Clock, request)
	s.mu.Lock()
	defer s.mu.Unlock()
	for text := range s.slow {
		t.Errorf("%s %s sent no statement that contains %q", request.Method, request.URL, text)
	}
	return response
}

func (s *SlowStatements) start(sql string) {
	var takes time.Duration
	s.mu.Lock()
	for text, by := range s.slow {
		if strings.Contains(sql, text) {
			takes += by
			delete(s.slow, text)
		}
	}
	s.mu.Unlock()
	if takes > 0 {
		s.Clock.Advance(takes)
	}
}

func (s *SlowStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.start(data.SQL)
	return ctx
}

func (*SlowStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *SlowStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		s.start(queued.SQL)
	}
	return ctx
}

func (*SlowStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*SlowStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func RequireReadTimeoutAnswer(t *testing.T, answer ReadAnswerForTest, bound time.Duration, head bool) {
	t.Helper()
	if answer.Status != http.StatusServiceUnavailable {
		t.Fatalf("%s answered %d %q, want the read deadline's 503", answer.Request, answer.Status, answer.Body)
	}
	if got := answer.Header.Get("Retry-After"); got != "1" {
		t.Errorf("%s: Retry-After = %q, want 1", answer.Request, got)
	}
	if got := answer.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control = %q, want no-store", answer.Request, got)
	}
	if answer.Took < bound || answer.Took > bound+time.Second {
		t.Errorf("%s: the 503 came %s after the request, want within a second after its %s bound", answer.Request, answer.Took, bound)
	}
	if head {
		return
	}
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer.Body, &refusal); err != nil {
		t.Fatalf("%s: the 503's body %q is not the server's error body: %v", answer.Request, answer.Body, err)
	}
	if refusal.Code != apicode.RequestTimeout.Name() || !strings.Contains(refusal.Error, bound.String()) {
		t.Errorf("%s: the 503's body = %+v, want code %s and an error that names the %s bound", answer.Request, refusal, apicode.RequestTimeout.Name(), bound)
	}
}

func AccessLineOf(t *testing.T, logged *LogBuffer, method, path string) string {
	t.Helper()
	return testwait.Until(t, "the access-log row of "+method+" "+path, func() (string, bool) {
		for _, line := range accesslogtest.Lines(logged.String()) {
			if got, _ := horizontest.Field(line, "path"); got != path {
				continue
			}
			if got, _ := horizontest.Field(line, "method"); got == method {
				return line, true
			}
		}
		return "", false
	})
}

func RequireReadDeadlineLine(t *testing.T, line string) {
	t.Helper()
	if status, _ := horizontest.Field(line, "status"); status != "503" {
		t.Errorf("the row's status = %s, want 503: %s", status, line)
	}
	if cut, _ := horizontest.Field(line, "cut"); cut != "read_deadline" {
		t.Errorf("the row's cut = %q, want read_deadline: %s", cut, line)
	}
	if aborted, ok := horizontest.Field(line, "aborted"); ok {
		t.Errorf("the row names aborted=%s: %s", aborted, line)
	}
}
