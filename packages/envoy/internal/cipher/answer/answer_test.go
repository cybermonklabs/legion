package answer_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// idPattern is an answer id: 16 random bytes in hex.
var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// rig is one recorded handler: the logger its lines go to and the registry it counts on.
type rig struct {
	log      *logtest.Recorder
	registry *metrics.Registry
	handler  http.Handler
}

// newRig records next as cmd/cipherd does: behind the recorder, which a handler wraps that hands it
// the request with a context of its own, as withRequestDeadline does.
func newRig(t *testing.T, next http.Handler) *rig {
	t.Helper()
	return newRigOf(t, next, answer.Middleware)
}

// newRigOn is newRig with the recorder reading each arrival on clk (answer.MiddlewareOn, nil for
// clock.Real()).
func newRigOn(t *testing.T, clk clock.Clock, next http.Handler) *rig {
	t.Helper()
	return newRigOf(t, next, func(next http.Handler, answers *metrics.Counter) http.Handler {
		return answer.MiddlewareOn(next, answers, clk)
	})
}

// newRigOf is newRig behind the recorder middleware builds: answer.Middleware or
// answer.EdgeMiddleware.
func newRigOf(t *testing.T, next http.Handler, middleware func(http.Handler, *metrics.Counter) http.Handler) *rig {
	t.Helper()
	r := &rig{log: &logtest.Recorder{}, registry: metrics.New()}
	logtest.SetDefault(t, r.log)
	recorded := middleware(next, answer.NewAnswers(r.registry))
	r.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx, cancel := context.WithCancel(req.Context())
		defer cancel()
		recorded.ServeHTTP(w, req.WithContext(ctx))
	})
	return r
}

// serve answers req and returns the answer as a client reads it.
func (r *rig) serve(req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.handler.ServeHTTP(w, req)
	return w
}

// lines are the refusal lines written so far, each attribute by its key.
func (r *rig) lines(t *testing.T) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, record := range r.log.Records() {
		if record.Message != answer.RefusalMessage {
			continue
		}
		if record.Level != slog.LevelWarn {
			t.Errorf("a refusal line is at %v, want WARN", record.Level)
		}
		line := map[string]any{}
		record.Attrs(func(a slog.Attr) bool { line[a.Key] = a.Value.Any(); return true })
		lines = append(lines, line)
	}
	return lines
}

// count is the sample of broker_answers_total naming labels, 0 when the scrape holds none.
func (r *rig) count(t *testing.T, labels string) string {
	t.Helper()
	w := httptest.NewRecorder()
	r.registry.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(w.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "broker_answers_total{"+labels+"} "); ok {
			return value
		}
	}
	return "0"
}

// writeJSON answers status with the body text, as the broker's JSON writers do.
func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body+"\n")
}

// An answer that is no refusal carries its own id in its header, its body as the handler wrote
// it, and is counted served under HTTP_<status>; it writes no line.
// If this test fails because it is brittle, delete it.
func TestEveryAnswerCarriesAnIDOfItsOwn(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"served":true}`)
	}))
	first := r.serve(httptest.NewRequest(http.MethodGet, "/", nil))
	second := r.serve(httptest.NewRequest(http.MethodGet, "/", nil))
	for _, w := range []*httptest.ResponseRecorder{first, second} {
		if id := w.Header().Get(answer.Header); !idPattern.MatchString(id) {
			t.Errorf("%s = %q, want 32 hex digits", answer.Header, id)
		}
		if w.Code != http.StatusOK || w.Body.String() != "{\"served\":true}\n" {
			t.Errorf("answer = %d %q, want 200 and the body as written", w.Code, w.Body)
		}
	}
	if first.Header().Get(answer.Header) == second.Header().Get(answer.Header) {
		t.Errorf("two answers carry the same id %s", first.Header().Get(answer.Header))
	}
	if lines := r.lines(t); len(lines) != 0 {
		t.Errorf("answers that refused nothing wrote %v", lines)
	}
	if got := r.count(t, `outcome="served",code="HTTP_200",caller_class="public"`); got != "2" {
		t.Errorf("served answers counted %s, want 2", got)
	}

	// A handler that writes nothing answers 200 all the same, with its id.
	empty := newRig(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	if w := empty.serve(httptest.NewRequest(http.MethodGet, "/", nil)); w.Code != http.StatusOK || !idPattern.MatchString(w.Header().Get(answer.Header)) {
		t.Errorf("an empty answer = %d with id %q, want 200 with one", w.Code, w.Header().Get(answer.Header))
	}
}

// Each refusal writes one line at WARN naming its code - read from the body's code, else its
// error, else the code its writer noted, else HTTP_<status> - and the answer id its header
// carries, and a JSON object body gains answer_id, its length dropped since the body grew. The
// line holds no word of the refusal's message.
// If this test fails because it is brittle, delete it.
func TestARefusalWritesOneLineNamingItsCode(t *testing.T) {
	const message = "the words the caller reads"
	for _, row := range []struct {
		name     string
		status   int
		header   string
		body     string
		noted    string
		wantCode string
		// wantBody is the body the client reads, with ID standing for the answer id.
		wantBody string
	}{
		{"the broker's error object", http.StatusForbidden, "application/json", `{"code":"NOT_YOURS","error":"` + message + `"}`, "", "NOT_YOURS",
			`{"code":"NOT_YOURS","error":"` + message + `","answer_id":"ID"}`},
		{"an OAuth error", http.StatusBadRequest, "application/json;charset=UTF-8", `{"error":"invalid_grant","error_description":"` + message + `"}`, "", "invalid_grant",
			`{"error":"invalid_grant","error_description":"` + message + `","answer_id":"ID"}`},
		{"a body's code over the one noted", http.StatusBadRequest, "application/json", `{"code":"FROM_BODY","error":"` + message + `"}`, "NOTED", "FROM_BODY",
			`{"code":"FROM_BODY","error":"` + message + `","answer_id":"ID"}`},
		{"an empty object", http.StatusBadRequest, "application/json", `{ }`, "", "HTTP_400", `{ "answer_id":"ID"}`},
		{"an object that names its answer already", http.StatusConflict, "application/json", `{"code":"TAKEN","answer_id":"another"}`, "", "TAKEN",
			`{"code":"TAKEN","answer_id":"another"}`},
		{"a page whose writer noted its code", http.StatusForbidden, "text/html; charset=utf-8", "<p>" + message + "</p>", "ORIGIN_REFUSED", "ORIGIN_REFUSED",
			"<p>" + message + "</p>"},
		{"text with no code", http.StatusNotFound, "text/plain; charset=utf-8", "404 page not found", "", "HTTP_404", "404 page not found"},
		{"a code that is free text", http.StatusBadRequest, "application/json", `{"code":"not a code","error":"` + message + `"}`, "", "HTTP_400",
			`{"code":"not a code","error":"` + message + `","answer_id":"ID"}`},
		{"JSON text that is no object", http.StatusBadRequest, "application/json", `["NOT_AN_OBJECT"]`, "", "HTTP_400", `["NOT_AN_OBJECT"]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				rec := answer.FromContext(req.Context())
				rec.NoteCaller(answer.CallerSession, "enrollment-1")
				rec.NoteSecrets("FIRST_SECRET", "SECOND_SECRET")
				if row.noted != "" {
					answer.FromWriter(w).NoteCode(row.noted)
				}
				w.Header().Set("Content-Type", row.header)
				w.Header().Set("Content-Length", "1")
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body+"\n")
			}))
			w := r.serve(httptest.NewRequest(http.MethodPost, "/v1/somewhere", nil))
			id := w.Header().Get(answer.Header)
			if !idPattern.MatchString(id) {
				t.Fatalf("%s = %q, want 32 hex digits", answer.Header, id)
			}
			if want := strings.ReplaceAll(row.wantBody, "ID", id) + "\n"; w.Code != row.status || w.Body.String() != want {
				t.Errorf("answer = %d %q, want %d %q", w.Code, w.Body, row.status, want)
			}
			if got := w.Header().Get("Content-Length"); got != "" {
				t.Errorf("the answer keeps the handler's Content-Length %s", got)
			}
			lines := r.lines(t)
			if len(lines) != 1 {
				t.Fatalf("one refusal wrote %d lines, want 1: %v", len(lines), lines)
			}
			line := lines[0]
			want := map[string]any{
				"answer_id": id, "status": int64(row.status), "code": row.wantCode, "method": http.MethodPost, "route": "",
				"caller_class": answer.CallerSession, "caller": "enrollment-1", "secrets": []string{"FIRST_SECRET", "SECOND_SECRET"},
				"secrets_count": int64(2),
			}
			for key, value := range want {
				if got, err := json.Marshal(line[key]); err != nil || string(got) != mustJSON(t, value) {
					t.Errorf("the line's %s = %v, want %v (line %v)", key, line[key], value, line)
				}
			}
			if len(line) != len(want) {
				t.Errorf("the line carries %v, want exactly the fields %v", line, want)
			}
			for key, value := range line {
				if strings.Contains(mustJSON(t, value), message) {
					t.Errorf("the line's %s quotes the refusal's message: %v", key, value)
				}
			}
			if got := r.count(t, `outcome="refused",code="`+row.wantCode+`",caller_class="session"`); got != "1" {
				t.Errorf("the refusal counted %s, want 1", got)
			}
		})
	}
}

// mustJSON is value as JSON text.
func mustJSON(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// A refusal whose writer noted a hint names it on its line as hint, cut to its first 256 bytes as
// every text field is, and the caller reads the body its writer wrote: the hint is the line's
// alone. A refusal with no hint noted names none (TestARefusalWritesOneLineNamingItsCode).
//
// The named revert: leave the noted hint out of the line finish writes, and this fails.
// If this test fails because it is brittle, delete it.
func TestARefusalsLineNamesTheHintItsWriterNoted(t *testing.T) {
	long := strings.Repeat("abcdefghij", 100)
	const body = `{"error":"invalid_request","error_description":"the words the caller reads"}`
	for _, row := range []struct{ name, noted, want string }{
		{"a hint", "Mandatory parameter 'subject_token_type' is missing.", "Mandatory parameter 'subject_token_type' is missing."},
		{"a hint past the field's bound", long, long[:answer.FieldBytes]},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				answer.FromContext(req.Context()).NoteHint(row.noted)
				writeJSON(w, http.StatusBadRequest, body)
			}))
			w := r.serve(httptest.NewRequest(http.MethodPost, "/v1/oauth/token", nil))
			id := w.Header().Get(answer.Header)
			if want := strings.TrimSuffix(body, "}") + `,"answer_id":"` + id + "\"}\n"; w.Body.String() != want {
				t.Errorf("the answer's body = %q, want %q", w.Body, want)
			}
			lines := r.lines(t)
			if len(lines) != 1 {
				t.Fatalf("one refusal wrote %d lines, want 1: %v", len(lines), lines)
			}
			if got := lines[0]["hint"]; got != row.want {
				t.Errorf("the line's hint = %.80q, want %.80q", got, row.want)
			}
			if got := lines[0]["code"]; got != "invalid_request" {
				t.Errorf("the line's code = %v, want invalid_request", got)
			}
		})
	}
}

// A 429, the OAuth device grant's slow_down and authorization_pending, a 500 and a 503 each write
// no line and are counted under their own outcome; each still carries its id.
// If this test fails because it is brittle, delete it.
func TestTheAnswersThatWriteNoLineAreCounted(t *testing.T) {
	for _, row := range []struct {
		name, body, labels string
		status             int
	}{
		{"a 429", `{"code":"RATE_LIMITED","error":"too many"}`, `outcome="rate_limited",code="RATE_LIMITED"`, http.StatusTooManyRequests},
		{"slow_down", `{"error":"slow_down"}`, `outcome="rate_limited",code="slow_down"`, http.StatusBadRequest},
		{"authorization_pending", `{"error":"authorization_pending"}`, `outcome="pending",code="authorization_pending"`, http.StatusBadRequest},
		{"a 500", `{"code":"INTERNAL","error":"read failed"}`, `outcome="failed",code="HTTP_500"`, http.StatusInternalServerError},
		{"a 503", `{"code":"DATABASE_UNAVAILABLE","error":"ping failed"}`, `outcome="failed",code="HTTP_503"`, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, row.status, row.body)
			}))
			w := r.serve(httptest.NewRequest(http.MethodPost, "/", nil))
			if w.Code != row.status || !idPattern.MatchString(w.Header().Get(answer.Header)) {
				t.Errorf("answer = %d with id %q, want %d with one", w.Code, w.Header().Get(answer.Header), row.status)
			}
			if lines := r.lines(t); len(lines) != 0 {
				t.Errorf("%s wrote %v, want no line", row.name, lines)
			}
			if got := r.count(t, row.labels+`,caller_class="public"`); got != "1" {
				t.Errorf("%s counted %s under %s, want 1", row.name, got, row.labels)
			}
		})
	}
}

// An answer the handler noted as carried (NoteCarried) is an upstream's own, whatever its status: a
// 404 or a 403 of GitHub's goes on with its body byte for byte, no answer_id added and its length
// kept, writes no refusal line and is counted served under HTTP_<status>, as the airlock counts a
// service's answer (CountCarried). Named revert: drop the carried checks of WriteHeader and finish,
// and the 404 is held, gains answer_id and writes a refusal line.
func TestACarriedAnswerGoesOnAsItCameAndRefusesNothing(t *testing.T) {
	const body = `{"message":"Not Found","documentation_url":"https://docs.github.com/rest","status":"404"}`
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				answer.FromWriter(w).NoteCarried()
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", fmt.Sprint(len(body)))
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}))
			w := r.serve(httptest.NewRequest(http.MethodPost, "/", nil))
			if w.Code != status || w.Body.String() != body || w.Header().Get("Content-Length") != fmt.Sprint(len(body)) {
				t.Errorf("answer = %d %q with length %q, want %d and the body as it came", w.Code, w.Body, w.Header().Get("Content-Length"), status)
			}
			if !idPattern.MatchString(w.Header().Get(answer.Header)) {
				t.Errorf("%s = %q, want the answer's id", answer.Header, w.Header().Get(answer.Header))
			}
			if lines := r.lines(t); len(lines) != 0 {
				t.Errorf("a carried %d wrote %v, want no line", status, lines)
			}
			if got := r.count(t, fmt.Sprintf(`outcome="served",code="HTTP_%d",caller_class="public"`, status)); got != "1" {
				t.Errorf("a carried %d counted %s served, want 1", status, got)
			}
		})
	}
}

// A code a writer noted for the refusal it was about to write names no other answer: a writer
// that notes one and then answers 500 instead, as the approval page does when its template
// fails, is counted failed under HTTP_500, and writes no line.
func TestACodeNotedForARefusalNamesNoOtherAnswer(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		answer.FromWriter(w).NoteCode("RECORD_ID_INPUT")
		http.Error(w, "the approval page failed to render", http.StatusInternalServerError)
	}))
	if w := r.serve(httptest.NewRequest(http.MethodGet, "/", nil)); w.Code != http.StatusInternalServerError {
		t.Fatalf("answer = %d, want 500", w.Code)
	}
	if lines := r.lines(t); len(lines) != 0 {
		t.Errorf("a 500 wrote %v, want no line", lines)
	}
	if got := r.count(t, `outcome="failed",code="HTTP_500",caller_class="public"`); got != "1" {
		t.Errorf("the 500 counted %s under HTTP_500, want 1", got)
	}
	if got := r.count(t, `outcome="failed",code="RECORD_ID_INPUT",caller_class="public"`); got != "0" {
		t.Errorf("the 500 counted %s under the code noted for a refusal, want 0", got)
	}
}

// An answer whose caller had gone (NoteCallerEnded) is counted cancelled, under the code its
// status gives, and writes no line: a 503 is not counted failed, nor a refusal refused, since
// nobody reads the answer.
func TestAnAnswerWhoseCallerEndedIsCountedCancelled(t *testing.T) {
	for _, row := range []struct {
		name, body, code, otherwise string
		status                      int
	}{
		{"a 503", `{"code":"REQUEST_ENDED","error":"the request ended"}`, "HTTP_503", `outcome="failed",code="HTTP_503"`, http.StatusServiceUnavailable},
		{"a refusal", `{"code":"NOT_YOURS","error":"another session's"}`, "NOT_YOURS", `outcome="refused",code="NOT_YOURS"`, http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				answer.FromContext(req.Context()).NoteCallerEnded()
				writeJSON(w, row.status, row.body)
			}))
			if w := r.serve(httptest.NewRequest(http.MethodGet, "/", nil)); w.Code != row.status {
				t.Fatalf("answer = %d, want %d", w.Code, row.status)
			}
			if lines := r.lines(t); len(lines) != 0 {
				t.Errorf("an answer whose caller ended wrote %v, want no line", lines)
			}
			if got := r.count(t, `outcome="cancelled",code="`+row.code+`",caller_class="public"`); got != "1" {
				t.Errorf("counted %s cancelled under %s, want 1", got, row.code)
			}
			if got := r.count(t, row.otherwise+`,caller_class="public"`); got != "0" {
				t.Errorf("counted %s under %s, want 0", got, row.otherwise)
			}
		})
	}
}

// Arrived is when Middleware first saw the request, on the clock it was given, before the handler
// ran, and, on a request no Recorder records, the present of the clock it is asked on.
func TestArrivedIsWhenTheRequestReachedTheRecorder(t *testing.T) {
	fake := clocktest.New(time.Now())
	reached := fake.Now()
	var arrived, handled time.Time
	r := newRigOn(t, fake, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// The handler's own work before it reads the arrival, a proof check say, takes 50 ms on
		// the recorder's clock.
		fake.Advance(50 * time.Millisecond)
		arrived, handled = answer.FromContext(req.Context()).Arrived(fake), fake.Now()
		w.WriteHeader(http.StatusNoContent)
	}))
	r.serve(httptest.NewRequest(http.MethodGet, "/", nil))
	if !arrived.Equal(reached) || handled.Sub(arrived) != 50*time.Millisecond {
		t.Errorf("Arrived() = %s, want %s, when the recorder saw the request, 50 ms before the handler read it at %s", arrived, reached, handled)
	}
	fake.Advance(time.Second)
	if got := answer.FromContext(context.Background()).Arrived(fake); !got.Equal(fake.Now()) {
		t.Errorf("Arrived() on no Recorder = %s, want the present of the clock it is asked on, %s", got, fake.Now())
	}
}

// The line names the pattern of the route the mux matched, read from the request the recorder
// hands the mux, though a handler outside the recorder handed it a request of its own, and an empty
// route for the mux's own 404 and 405. A caller's X-Correlation-Id is kept as its printable ASCII,
// at most 256 bytes.
func TestTheLineNamesTheRouteAndTheCallersCorrelationID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/things/{name}", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusBadRequest, `{"code":"THING_INVALID","error":"no"}`)
	})
	r := newRig(t, mux)
	sent := "abc\x01\tdef" + strings.Repeat("x", 300)
	for _, call := range []struct{ method, path, correlation string }{
		{http.MethodPost, "/v1/things/one", sent},
		{http.MethodGet, "/v1/nothing", ""},
		{http.MethodGet, "/v1/things/one", ""},
	} {
		req := httptest.NewRequest(call.method, call.path, nil)
		if call.correlation != "" {
			req.Header.Set("X-Correlation-Id", call.correlation)
		}
		r.serve(req)
	}
	lines := r.lines(t)
	if len(lines) != 3 {
		t.Fatalf("three refusals wrote %d lines: %v", len(lines), lines)
	}
	wantCorrelation := ("abcdef" + strings.Repeat("x", 300))[:256]
	for i, want := range []map[string]any{
		{"route": "POST /v1/things/{name}", "code": "THING_INVALID", "status": int64(400), "correlation_id": wantCorrelation},
		{"route": "", "code": "HTTP_404", "status": int64(404)},
		{"route": "", "code": "HTTP_405", "status": int64(405)},
	} {
		for key, value := range want {
			if lines[i][key] != value {
				t.Errorf("line %d's %s = %v, want %v", i, key, lines[i][key], value)
			}
		}
		if _, ok := want["correlation_id"]; !ok {
			if got, sent := lines[i]["correlation_id"]; sent {
				t.Errorf("line %d carries correlation_id %v for a caller that sent none", i, got)
			}
		}
	}
}

// TestTheEdgesAnswersNameTheirPortAndItsUnroutedOnesWriteNoLine: behind EdgeMiddleware, a route's
// refusal writes its line naming port=edge and is counted with port="edge", and the mux's own 404,
// 405 and the 400 it answers a request for * (GET * HTTP/1.1), which anyone on the internet can
// send at any rate, are counted with port="edge" and write no line. The same requests behind
// Middleware, the API port's, write a line for each of the four, none naming a port, and count
// samples with no port label.
//
// The named reverts: record the edge with Middleware, and its lines name no port and its 404, 405
// and 400 write lines; drop unrouted's check, and the edge's 404, 405 and 400 write lines; drop its
// request-for-* clause, and the edge's 400 writes a line.
func TestTheEdgesAnswersNameTheirPortAndItsUnroutedOnesWriteNoLine(t *testing.T) {
	mux := func() *http.ServeMux {
		m := http.NewServeMux()
		m.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusBadRequest, `{"code":"EDGE_GRANT_REFUSED","error":"no"}`)
		})
		return m
	}
	send := func(r *rig) {
		for _, call := range []struct{ method, target string }{
			{http.MethodPost, "/v1/oauth/token"},
			{http.MethodGet, "/wp-login.php"},
			{http.MethodGet, "/v1/oauth/token"},
			{http.MethodGet, "*"},
		} {
			req := httptest.NewRequest(call.method, call.target, nil)
			if call.target == "*" && req.RequestURI != "*" {
				t.Fatalf("a request for * reads its target as %q, want *", req.RequestURI)
			}
			r.serve(req)
		}
	}

	edge := newRigOf(t, mux(), answer.EdgeMiddleware)
	send(edge)
	lines := edge.lines(t)
	if len(lines) != 1 || lines[0]["code"] != "EDGE_GRANT_REFUSED" || lines[0]["port"] != answer.PortEdge {
		t.Fatalf("the edge's four refusals wrote lines %v; want one, the route's EDGE_GRANT_REFUSED naming port=edge", lines)
	}
	for _, labels := range []string{
		`outcome="refused",code="EDGE_GRANT_REFUSED",caller_class="public",port="edge"`,
		`outcome="refused",code="HTTP_404",caller_class="public",port="edge"`,
		`outcome="refused",code="HTTP_405",caller_class="public",port="edge"`,
		`outcome="refused",code="HTTP_400",caller_class="public",port="edge"`,
	} {
		if got := edge.count(t, labels); got != "1" {
			t.Errorf("the edge's broker_answers_total{%s} = %s, want 1", labels, got)
		}
	}

	api := newRigOf(t, mux(), answer.Middleware)
	send(api)
	lines = api.lines(t)
	if len(lines) != 4 {
		t.Fatalf("the API port's four refusals wrote %d lines, want 4: %v", len(lines), lines)
	}
	for i, line := range lines {
		if port, named := line["port"]; named {
			t.Errorf("the API port's line %d names port %v, want none", i, port)
		}
	}
	for _, labels := range []string{
		`outcome="refused",code="EDGE_GRANT_REFUSED",caller_class="public"`,
		`outcome="refused",code="HTTP_404",caller_class="public"`,
		`outcome="refused",code="HTTP_405",caller_class="public"`,
		`outcome="refused",code="HTTP_400",caller_class="public"`,
	} {
		if got := api.count(t, labels); got != "1" {
			t.Errorf("the API port's broker_answers_total{%s} = %s, want 1", labels, got)
		}
	}
}

// A refusal's line lists the secret names its request named in the request's order, up to 32 KiB
// of names, and says how many the request named (secrets_count) and, when it left names out, how
// many it left out (secrets_omitted). Cloud Logging refuses an entry over 256 KiB, and GKE drops a
// jsonPayload entry over that size, so a line that listed every name of a request naming
// thousands would leave that refusal with no record at all (ca-refusal-record, Verification v9).
// A request below the bound still lists every name, with its count and no secrets_omitted. The
// line is read as the broker writes it, through its own JSON handler, so its size is the entry's.
//
// The named revert: list every name the request noted, with no bound and no counts (fbaa5626);
// the row of 4,000 names then writes a line of about a MiB, and this test fails.
// If this test fails because it is brittle, delete it.
func TestARefusalsLineBoundsTheNamesItLists(t *testing.T) {
	const (
		nameBytes  = 256
		listBudget = 32 << 10
		entryLimit = 256 << 10
	)
	named := make([]string, 4000)
	for i := range named {
		prefix := fmt.Sprintf("NAME_%04d_", i)
		named[i] = prefix + strings.Repeat("X", nameBytes-len(prefix))
	}
	for _, row := range []struct {
		name  string
		names []string
	}{
		{"4,000 names of 256 bytes", named},
		{"three names", named[:3]},
	} {
		t.Run(row.name, func(t *testing.T) {
			out := &logtest.Buffer{}
			logtest.SetDefault(t, logging.NewCloudHandler(out))
			handler := answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				answer.FromContext(req.Context()).NoteSecrets(row.names...)
				writeJSON(w, http.StatusBadRequest, `{"code":"NAMES_REFUSED","error":"no"}`)
			}), nil)
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/requests", nil))

			var refusals []string
			for line := range strings.Lines(out.String()) {
				if strings.Contains(line, `"message":"`+answer.RefusalMessage+`"`) {
					refusals = append(refusals, line)
				}
			}
			if len(refusals) != 1 {
				t.Fatalf("one refusal wrote %d lines under %q, want 1", len(refusals), answer.RefusalMessage)
			}
			text := refusals[0]
			if len(text) >= entryLimit {
				t.Fatalf("the refusal's line is %d bytes, want under the %d bytes of one Cloud Logging entry", len(text), entryLimit)
			}
			var line struct {
				Secrets  []string `json:"secrets"`
				Count    *int     `json:"secrets_count"`
				Omitted  *int     `json:"secrets_omitted"`
				Severity string   `json:"severity"`
			}
			if err := json.Unmarshal([]byte(text), &line); err != nil {
				t.Fatalf("the refusal's line is not one JSON object: %v", err)
			}
			if line.Count == nil || *line.Count != len(row.names) {
				t.Fatalf("secrets_count = %v, want %d, the names the request named", line.Count, len(row.names))
			}
			if len(line.Secrets) == 0 || len(line.Secrets) > len(row.names) || !slices.Equal(line.Secrets, row.names[:len(line.Secrets)]) {
				t.Fatalf("the line lists %d names, want the first names the request named, in its order", len(line.Secrets))
			}
			listed := 0
			for _, name := range line.Secrets {
				listed += len(name)
			}
			if listed > listBudget {
				t.Fatalf("the line lists %d bytes of names, want at most %d", listed, listBudget)
			}
			left := len(row.names) - len(line.Secrets)
			switch {
			case left == 0 && line.Omitted != nil:
				t.Fatalf("a line that lists every name carries secrets_omitted %d", *line.Omitted)
			case left > 0 && (line.Omitted == nil || *line.Omitted != left):
				t.Fatalf("secrets_omitted = %v, want %d, the names the line left out", line.Omitted, left)
			case left > 0 && listed+2*nameBytes <= listBudget:
				t.Fatalf("the line left %d names out but lists only %d bytes of the %d it may", left, listed, listBudget)
			}
			if len(row.names) <= 3 && left != 0 {
				t.Fatalf("a request of %d names below the bound lists %d of them", len(row.names), len(line.Secrets))
			}
		})
	}
}

// The bound on a refusal line's names takes 32 KiB of names as the line writes them, each with its
// two quotes, and not a byte more: a request naming 128 names of 254 bytes, 256 each as written,
// lists all 128, with secrets_count 128 and no secrets_omitted, and one naming 129 lists the first
// 128 and says it left one out. The first name past the bound ends the list, so a short name after
// it that would still fit is left out too and the list stays a prefix of what the request named,
// whether the two come in one note or each in a note of its own, as a release notes its grant's
// names (requests/machine_read.go). Each other row notes its names in two notes, which the line
// reads as one.
// If this test fails because it is brittle, delete it.
func TestARefusalsLineListsNamesUpToItsBound(t *testing.T) {
	named := make([]string, 129)
	for i := range named {
		prefix := fmt.Sprintf("NAME_%03d_", i)
		named[i] = prefix + strings.Repeat("X", 254-len(prefix))
	}
	// 127 names written as 256 bytes and one of 200, written as 202, leave 54 bytes of the bound,
	// which the next name passes and "SHORT", written as 7, would not.
	shortAfter := slices.Concat(named[:127], []string{strings.Repeat("Y", 200), named[127], "SHORT"})
	for _, row := range []struct {
		name   string
		noted  []string
		listed int
		// omitted is the line's secrets_omitted, nil for a line that carries none.
		omitted any
		// eachAlone notes each name in a note of its own, rather than the names in two notes.
		eachAlone bool
	}{
		{"128 names of 254 bytes", named[:128], 128, nil, false},
		{"129 names of 254 bytes", named, 128, int64(1), false},
		{"a short name after the first name past the bound", shortAfter, 128, int64(2), false},
		{"a short name after the first name past the bound, each noted alone", shortAfter, 128, int64(2), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				rec := answer.FromContext(req.Context())
				if row.eachAlone {
					for _, name := range row.noted {
						rec.NoteSecrets(name)
					}
				} else {
					rec.NoteSecrets(row.noted[:len(row.noted)/2]...)
					rec.NoteSecrets(row.noted[len(row.noted)/2:]...)
				}
				writeJSON(w, http.StatusBadRequest, `{"code":"NAMES_REFUSED","error":"no"}`)
			}))
			r.serve(httptest.NewRequest(http.MethodPost, "/", nil))
			lines := r.lines(t)
			if len(lines) != 1 {
				t.Fatalf("one refusal wrote %d lines, want 1: %v", len(lines), lines)
			}
			line := lines[0]
			if got, _ := line["secrets"].([]string); !slices.Equal(got, row.noted[:row.listed]) {
				t.Errorf("the line lists %d names, want the first %d the request named", len(got), row.listed)
			}
			if got := line["secrets_count"]; got != int64(len(row.noted)) {
				t.Errorf("secrets_count = %v, want %d, every name the request named", got, len(row.noted))
			}
			if got := line["secrets_omitted"]; got != row.omitted {
				t.Errorf("secrets_omitted = %v, want %v", got, row.omitted)
			}
		})
	}
}

// A refusal's line counts each name it lists by what it writes for it, not by the name's own
// bytes: a request naming 40,000 names of one control byte, each written as "\u0001", 8 bytes,
// lists the first 4,096 of them, 32 KiB as written, and says it left the rest out. Its line, read
// as the broker writes it, stays under the 262,144 bytes of one Cloud Logging entry; counted by
// the names' own bytes, the list would take 32,768 of them, and the line would be about 288 KiB,
// which GKE drops.
// If this test fails because it is brittle, delete it.
func TestARefusalsLineCountsTheNamesAsItWritesThem(t *testing.T) {
	const (
		listBudget = 32 << 10
		entryLimit = 256 << 10
		nameBytes  = len(`"\u0001"`)
	)
	named := slices.Repeat([]string{"\x01"}, 40000)
	out := &logtest.Buffer{}
	logtest.SetDefault(t, logging.NewCloudHandler(out))
	handler := answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		answer.FromContext(req.Context()).NoteSecrets(named...)
		writeJSON(w, http.StatusBadRequest, `{"code":"NAMES_REFUSED","error":"no"}`)
	}), nil)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/requests", nil))

	var refusals []string
	for line := range strings.Lines(out.String()) {
		if strings.Contains(line, `"message":"`+answer.RefusalMessage+`"`) {
			refusals = append(refusals, line)
		}
	}
	if len(refusals) != 1 {
		t.Fatalf("one refusal wrote %d lines under %q, want 1", len(refusals), answer.RefusalMessage)
	}
	text := refusals[0]
	if len(text) >= entryLimit {
		t.Fatalf("the refusal's line is %d bytes, want under the %d bytes of one Cloud Logging entry", len(text), entryLimit)
	}
	var line struct {
		Secrets json.RawMessage `json:"secrets"`
		Count   *int            `json:"secrets_count"`
		Omitted *int            `json:"secrets_omitted"`
	}
	if err := json.Unmarshal([]byte(text), &line); err != nil {
		t.Fatalf("the refusal's line is not one JSON object: %v", err)
	}
	var listed []string
	if err := json.Unmarshal(line.Secrets, &listed); err != nil || len(listed) == 0 || !slices.Equal(listed, named[:len(listed)]) {
		t.Fatalf("the line's secrets are %.80s (%v), want the first names the request named", line.Secrets, err)
	}
	// The list as the line writes it is its brackets, its names, and a comma between each two.
	written := len(line.Secrets) - len("[]") - (len(listed) - 1)
	if written > listBudget {
		t.Fatalf("the line lists %d names written as %d bytes, want at most %d", len(listed), written, listBudget)
	}
	if written+nameBytes <= listBudget {
		t.Fatalf("the line left names out but lists only %d bytes of the %d it may", written, listBudget)
	}
	if line.Count == nil || *line.Count != len(named) {
		t.Fatalf("secrets_count = %v, want %d, the names the request named", line.Count, len(named))
	}
	if left := len(named) - len(listed); line.Omitted == nil || *line.Omitted != left {
		t.Fatalf("secrets_omitted = %v, want %d, the names the line left out", line.Omitted, left)
	}
}

// Every text field of a line the broker writes about a request is cut to its first 256 bytes where
// it enters the line (answer.ClipFields), so the line stays under the 262,144 bytes of one Cloud
// Logging entry whatever the caller sends (ca-refusal-record, Verification v15). Each row sends
// 300 KB through one field: the API port's method and X-Correlation-Id, through the recorder; a
// correlation id handed to answer.RefusalLine whole; a port's own field before correlation_id and
// one after it, as the airlock's proxy port names its host and its slot; and the forms a line
// built by answer.ClipFields alone writes, as the airlock's call line is - a string, an error, as
// its upstream failure line names the transport's, a slog.Attr holding either, and a key with no
// value after it, which slog writes as the value of !BADKEY. Each row writes its line through the
// broker's own JSON handler (logging.NewCloudHandler), reads its length, and reads the field back
// as the first 256 bytes of what was sent. The airlock's own rows, sent through its proxy, are
// proxy's TestEveryLineOfTheAirlockCutsEachFieldTheCallerWrote.
//
// The named revert: let one field pass answer.ClipFields uncut; that field's row writes a line of
// about 300 KB and fails. The X-Correlation-Id row is the one exception, since the recorder keeps
// at most 256 bytes of that header before the line is built (answer.CorrelationID): reverting
// both that and the clip is what fails it.
// If this test fails because it is brittle, delete it.
func TestEveryFieldTheCallerWroteIsCutToItsFirst256Bytes(t *testing.T) {
	const entryLimit = 256 << 10
	// The caller's text: not one byte repeated, so its first 256 bytes are no other 256 of it.
	sent := strings.Repeat("abcdefghij", 30000)
	want := sent[:256]
	// refused is one request to the API port, changed by edit, that its route refuses.
	refused := func(edit func(*http.Request)) {
		req := httptest.NewRequest(http.MethodPost, "/v1/requests", nil)
		edit(req)
		answer.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusBadRequest, `{"code":"NAMES_REFUSED","error":"no"}`)
		}), nil).ServeHTTP(httptest.NewRecorder(), req)
	}
	// airlockLine is a refusal's line as the airlock's proxy port fills it (refusalFields).
	airlockLine := answer.RefusalLine{ID: answer.NewID(), Status: http.StatusForbidden, Code: "NOT_ALLOWED",
		Method: http.MethodGet, CallerClass: answer.CallerAirlock}
	for _, row := range []struct {
		name, field string
		// write writes the row's one line.
		write func()
	}{
		{"the API port's method", "method", func() {
			refused(func(req *http.Request) { req.Method = sent })
		}},
		// The recorder's own clip, not ClipFields: CorrelationID keeps at most 256 bytes of the
		// header, so this row pins that cut and the line's clip never sees a longer one.
		{"the API port's X-Correlation-Id", "correlation_id", func() {
			refused(func(req *http.Request) { req.Header.Set("X-Correlation-Id", sent) })
		}},
		{"a correlation id handed to the line whole", "correlation_id", func() {
			line := airlockLine
			line.Correlation = sent
			slog.Warn(answer.RefusalMessage, line.Fields(nil)...)
		}},
		{"a port's own field before correlation_id", "host", func() {
			slog.Warn(answer.RefusalMessage, airlockLine.Fields([]any{"host", sent, "reason", "not allowed by rule", "path", "/v1/"})...)
		}},
		{"a port's own field after correlation_id", "slot", func() {
			slog.Warn(answer.RefusalMessage, airlockLine.Fields(nil, "issue", "INFRA-1352", "slot", sent)...)
		}},
		{"a field of a line built by answer.ClipFields", "path", func() {
			slog.Info("a call line", answer.ClipFields([]any{"answer_id", answer.NewID(), "method", http.MethodGet, "path", sent, "status", http.StatusOK})...)
		}},
		{"an error of a line built by answer.ClipFields", "error", func() {
			slog.Warn("an upstream line", answer.ClipFields([]any{"host", "example.com", "path", "/v1/", "error", errors.New(sent)})...)
		}},
		{"a slog.Attr's string value", "path", func() {
			slog.Info("a call line", answer.ClipFields([]any{"method", http.MethodGet, slog.String("path", sent)})...)
		}},
		{"a slog.Attr's error", "error", func() {
			slog.Warn("an upstream line", answer.ClipFields([]any{"host", "example.com", slog.Any("error", errors.New(sent))})...)
		}},
		{"a key with no value after it, which slog writes under !BADKEY", "!BADKEY", func() {
			slog.Info("a call line", answer.ClipFields([]any{"method", http.MethodGet, sent})...)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			out := &logtest.Buffer{}
			logtest.SetDefault(t, logging.NewCloudHandler(out))
			row.write()
			lines := slices.Collect(strings.Lines(out.String()))
			if len(lines) != 1 {
				t.Fatalf("the row wrote %d lines, want 1", len(lines))
			}
			if size := len(lines[0]); size >= entryLimit {
				t.Fatalf("the line is %d bytes, want under the %d bytes of one Cloud Logging entry", size, entryLimit)
			}
			var fields map[string]any
			if err := json.Unmarshal([]byte(lines[0]), &fields); err != nil {
				t.Fatalf("the line is not one JSON object: %v", err)
			}
			if kept, _ := fields[row.field].(string); kept != want {
				t.Fatalf("the line's %s is %d bytes, want the first 256 of the %d sent: %.80q", row.field, len(kept), len(sent), kept)
			}
		})
	}
}

// A port that hands a refusal's line many fields of its own, before correlation_id and after it,
// gets every one of them back from answer.RefusalLine.Fields, in order, each text value cut to its
// first 256 bytes: the line's own fields, the names, the hint, then the extras, then
// correlation_id, then the trailing fields. Fields builds the list by append from a fixed
// capacity, not from one summed from the lengths of what it is handed, whose sum could overflow.
// The caller's own slices are not cut in place: the line is a copy.
//
// The named reverts: drop the hint, the extras or the trailing fields, put correlation_id after
// the trailing fields, or skip ClipFields, and this fails.
// If this test fails because it is brittle, delete it.
func TestARefusalsLineKeepsEveryFieldAPortAddsInOrder(t *testing.T) {
	const pairs = 5000
	long := strings.Repeat("abcdefghij", 100)
	var extras, trailing, wantExtras, wantTrailing []any
	for i := range pairs {
		extra, tail := fmt.Sprintf("%d before %s", i, long), fmt.Sprintf("%d after %s", i, long)
		extras = append(extras, fmt.Sprintf("extra_%d", i), extra)
		trailing = append(trailing, fmt.Sprintf("trailing_%d", i), tail)
		wantExtras = append(wantExtras, fmt.Sprintf("extra_%d", i), extra[:answer.FieldBytes])
		wantTrailing = append(wantTrailing, fmt.Sprintf("trailing_%d", i), tail[:answer.FieldBytes])
	}
	line := answer.RefusalLine{ID: "0123456789abcdef0123456789abcdef", Status: http.StatusForbidden, Code: "REQUEST_NOT_ALLOWED",
		Method: http.MethodGet, CallerClass: answer.CallerAirlock, Caller: "grant@enrollment", Correlation: "the-caller's-id",
		Hint: "the refusal's hint"}
	line.Secrets.Note("A_SECRET")
	want := []any{
		"answer_id", line.ID, "status", line.Status, "code", line.Code, "method", line.Method, "route", "",
		"caller_class", line.CallerClass, "caller", line.Caller, "secrets", []string{"A_SECRET"}, "secrets_count", 1, "hint", line.Hint,
	}
	want = append(append(append(want, wantExtras...), "correlation_id", line.Correlation), wantTrailing...)

	got := line.Fields(extras, trailing...)
	if len(got) != len(want) {
		t.Fatalf("Fields answered %d values, want %d: the line's 20, %d extras, correlation_id's 2 and %d trailing", len(got), len(want), 2*pairs, 2*pairs)
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("Fields' value %d is %.80q, %d bytes as text, want %.80q, %d bytes", i, got[i], len(fmt.Sprint(got[i])), want[i], len(fmt.Sprint(want[i])))
		}
	}
	if extras[1] != fmt.Sprintf("0 before %s", long) || trailing[1] != fmt.Sprintf("0 after %s", long) {
		t.Fatalf("Fields cut the caller's own extras or trailing fields in place: %.80q, %.80q", extras[1], trailing[1])
	}
}

// The bound counts each name as the bytes the line writes for it (answer.ListedBytes), measured
// here on what the broker's own JSON handler writes for a secrets list naming that name alone,
// for each escape the list's writer makes: a quote and a backslash, the control bytes with a short
// escape and those without, U+2028 and U+2029, bytes that are not UTF-8, and the bytes it writes
// as they are, the HTML characters among them. The count allocates nothing.
// If this test fails because it is brittle, delete it.
func TestTheBoundCountsANameAsTheLineWritesIt(t *testing.T) {
	const opening = `"secrets":[`
	for _, name := range []string{
		"", "PLAIN_NAME", `"`, `\`, "\b", "\f", "\n", "\r", "\t", "\x00", "\x01", "\x1f", "\x7f",
		"<", ">", "&", "\u2028", "\u2029", "\xff", "\xc3", "\xe2\x80", "\xed\xa0\x80", "\xf4\x90\x80\x80",
		"é", "\ufffd", "😀", "A\x01B\"C\\D\u2028E\xffF<G>H&\bI\u2029",
	} {
		var out strings.Builder
		slog.New(logging.NewCloudHandler(&out)).Warn(answer.RefusalMessage, "secrets", []string{name})
		text := out.String()
		start := strings.Index(text, opening)
		if start < 0 || !strings.HasSuffix(text, "]}\n") {
			t.Fatalf("the line for %q is %q, want it to end with a secrets list", name, text)
		}
		written := len(text) - start - len(opening) - len("]}\n")
		if got := answer.ListedBytes(name); got != written {
			t.Errorf("ListedBytes(%q) = %d, want %d, what the line writes for it: %s", name, got, written, text[start:])
		}
		if allocs := testing.AllocsPerRun(10, func() { answer.ListedBytes(name) }); allocs != 0 {
			t.Errorf("ListedBytes(%q) allocates %v times, want none", name, allocs)
		}
	}
}

// unwrapping is a writer a handler wraps the recorder in, as http.ResponseController expects.
type unwrapping struct{ http.ResponseWriter }

func (u unwrapping) Unwrap() http.ResponseWriter { return u.ResponseWriter }

// A handler reaches the recorder through its request's context and through a writer that wraps
// it, and one that runs behind none notes nothing and does not fail.
// If this test fails because it is brittle, delete it.
func TestAHandlerReachesTheRecorderItRunsBehind(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		wrapped := unwrapping{w}
		if answer.FromWriter(wrapped) != answer.FromContext(req.Context()) || answer.FromWriter(wrapped) == nil {
			t.Error("the writer and the context reach different recorders")
		}
		answer.FromWriter(wrapped).NoteCode("NOTED_THROUGH_A_WRAPPER")
		wrapped.WriteHeader(http.StatusForbidden)
	}))
	w := r.serve(httptest.NewRequest(http.MethodGet, "/", nil))
	if lines := r.lines(t); len(lines) != 1 || lines[0]["code"] != "NOTED_THROUGH_A_WRAPPER" || lines[0]["answer_id"] != w.Header().Get(answer.Header) {
		t.Errorf("lines = %v, want one naming the noted code and the answer's id", lines)
	}

	none := answer.FromWriter(httptest.NewRecorder())
	if none != nil || answer.FromContext(context.Background()) != nil {
		t.Fatal("a request no middleware records reached a recorder")
	}
	none.NoteCaller(answer.CallerAccount, "dispatch")
	none.NoteSecrets("A_SECRET")
	none.NoteCode("A_CODE")
	if none.ID() != "" {
		t.Errorf("no recorder answers the id %q", none.ID())
	}
}

// A refusal streamed with io.Copy, from a reader that is no io.WriterTo so the copy reaches the
// recorder's ReadFrom, is held and gains its answer_id as one written with Write does; a handler
// that flushes its refusal sends it at once, and the line still names its code from what it had
// written. A connection a handler takes is the handler's, the answer counted, once the handler
// has returned, as the 101 an upgrade is.
// If this test fails because it is brittle, delete it.
func TestARecordedAnswerStillStreamsFlushesAndHijacks(t *testing.T) {
	copied := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		_, _ = io.Copy(w, struct{ io.Reader }{strings.NewReader(`{"code":"GONE"}`)})
	}))
	w := copied.serve(httptest.NewRequest(http.MethodGet, "/", nil))
	if want := `{"code":"GONE","answer_id":"` + w.Header().Get(answer.Header) + `"}`; w.Body.String() != want {
		t.Errorf("a copied refusal = %q, want %q", w.Body, want)
	}

	flushed := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"code":"STREAMED",`)
		w.(http.Flusher).Flush()
		// The server's writer holds what was written before the flush, sent on by it.
		inner, _ := answer.FromWriter(w).Unwrap().(*httptest.ResponseRecorder)
		if inner == nil || !inner.Flushed || inner.Code != http.StatusForbidden || inner.Body.String() != `{"code":"STREAMED",` {
			t.Error("the flush did not send the refusal written so far to the server's writer")
		}
		_, _ = io.WriteString(w, `"error":"the rest"}`)
	}))
	w = flushed.serve(httptest.NewRequest(http.MethodGet, "/", nil))
	if !w.Flushed || w.Code != http.StatusForbidden || w.Body.String() != `{"code":"STREAMED","error":"the rest"}` {
		t.Errorf("a flushed refusal = %d %q (flushed %v), want 403 as written, flushed", w.Code, w.Body, w.Flushed)
	}
	if lines := flushed.lines(t); len(lines) != 1 || lines[0]["code"] != "HTTP_403" {
		t.Errorf("lines = %v, want one naming HTTP_403, the code of a body cut at its flush", lines)
	}

	hijacked := newRig(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack through the recorder: %v", err)
			return
		}
		defer conn.Close()
		_, _ = buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: close\r\n\r\n")
		_ = buffered.Flush()
	}))
	// returned is closed once the recorder has returned, so it has counted the answer.
	returned := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(returned)
		hijacked.handler.ServeHTTP(w, req)
	}))
	defer server.Close()
	conn, err := (&net.Dialer{}).Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The read below takes the shared wait's moment as its deadline (testwait.GiveUpAt).
	if end, bounded := testwait.GiveUpAt(t); bounded {
		if err := conn.SetReadDeadline(end); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: example\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || status != "HTTP/1.1 101 Switching Protocols\r\n" {
		t.Fatalf("the hijacked connection answered %q, %v", status, err)
	}
	testwait.Receive(t, "the recorder to return from the hijacked answer", returned)
	if got := hijacked.count(t, `outcome="served",code="HTTP_101",caller_class="public"`); got != "1" {
		t.Errorf("a hijacked answer counted %s served HTTP_101 answers, want 1", got)
	}
}

// A handler that panics is counted failed, and its panic goes on to the server.
func TestAPanickingHandlerIsCountedFailed(t *testing.T) {
	r := newRig(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	func() {
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler {
				t.Errorf("the panic reached the server as %v, want http.ErrAbortHandler", recovered)
			}
		}()
		r.serve(httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	if got := r.count(t, `outcome="failed",code="HTTP_500",caller_class="public"`); got != "1" {
		t.Errorf("a panicking handler counted %s failed answers, want 1", got)
	}
}
