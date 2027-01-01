package proxy

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var completionStarted = time.Date(2026, time.November, 8, 2, 4, 5, 60, time.UTC)

type completionResult struct {
	route, code, requestID, cut string
	underInitial                bool
}

func (want completionResult) check(t *testing.T, line map[string]any, completions answer.PolicyCompletions, started time.Time, initial policyrev.Head) {
	t.Helper()
	if line["route"] != want.route || line["code"] != want.code {
		t.Errorf("completion has route %v and code %v, want %q and %q", line["route"], line["code"], want.route, want.code)
	}
	if line["process"] != completions.Process || line["pod"] != completions.Pod {
		t.Errorf("completion identifies process %v and pod %v, want %q and %q", line["process"], line["pod"], completions.Process, completions.Pod)
	}
	text, _ := line["started_at"].(string)
	gotStarted, err := time.Parse(time.RFC3339, text)
	if err != nil || !gotStarted.Equal(started) {
		t.Errorf("completion started at %v (%v), want %v", line["started_at"], err, started)
	}
	checkCompletionNumber(t, line, "started_policy_revision", initial.Revision)
	if want.underInitial {
		checkCompletionNumber(t, line, "policy_revision", initial.Revision)
		checkCompletionNumber(t, line, "generation", initial.ProfileGeneration)
	} else if line["policy_revision"] != "" || line["generation"] != "" {
		t.Errorf("completion deciding revision and generation = %v and %v, want both empty", line["policy_revision"], line["generation"])
	}
	if id, present := line["request_id"]; present != (want.requestID != "") || present && id != want.requestID {
		t.Errorf("completion request id = %v (present %t), want %q when nonempty", id, present, want.requestID)
	}
	if cut, present := line["cut"]; present != (want.cut != "") || present && cut != want.cut {
		t.Errorf("completion cut = %v (present %t), want %q when nonempty", cut, present, want.cut)
	}
}

func checkCompletionNumber(t *testing.T, line map[string]any, field string, want int64) {
	t.Helper()
	text, _ := line[field].(string)
	got, err := strconv.ParseInt(text, 10, 64)
	if err != nil || got != want {
		t.Errorf("completion %s = %v (%v), want %d", field, line[field], err, want)
	}
}

func completionReceipts(t *testing.T, logs *logCapture) []map[string]any {
	t.Helper()
	var receipts []map[string]any
	for _, line := range logs.writtenLines(t) {
		if line["message"] == answer.PolicyCompletedMessage {
			receipts = append(receipts, line)
		}
	}
	return receipts
}

func oneCompletionOn(t *testing.T, receipts []map[string]any, route string) map[string]any {
	t.Helper()
	var found map[string]any
	for _, line := range receipts {
		if line["route"] == route {
			if found != nil {
				t.Fatalf("multiple completion lines for %q: %v", route, receipts)
			}
			found = line
		}
	}
	if found == nil {
		t.Fatalf("no completion line for %q in %v", route, receipts)
	}
	return found
}

func requireCompletionAnswer(t *testing.T, got proxyAnswer, status int, code string) {
	t.Helper()
	if gotCode := got.header.Get(codeHeader); got.status != status || gotCode != code {
		t.Fatalf("the command received %d, code %q, body %q; want %d and code %q", got.status, gotCode, got.body, status, code)
	}
}

// TestEachAnswerThatReadAGrantWritesOneCompletionLine compares the proxy's HTTP answers and
// the completion receipts decoded from the broker's JSON log.
func TestEachAnswerThatReadAGrantWritesOneCompletionLine(t *testing.T) {
	stale := fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale)
	const staleCode = "POLICY_STALE"
	const plainHTTPCode = "PLAIN_HTTP_TO_BOUND_HOST"
	call := func(t *testing.T, r *rig, status int, code string) {
		t.Helper()
		response, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		requireCompletionAnswer(t, answeredBy(response, body), status, code)
	}
	requestID := testConnection().RequestID
	connected := completionResult{route: routeConnect, requestID: requestID, underInitial: true}
	for _, row := range []struct {
		name  string
		drive func(t *testing.T, r *rig)
		want  []completionResult
	}{
		{"a call the released value goes into", func(t *testing.T, r *rig) {
			call(t, r, http.StatusOK, "")
		}, []completionResult{{route: routeCall, requestID: requestID, underInitial: true}, connected}},
		{"a call its service refuses", func(t *testing.T, r *rig) {
			r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			})
			call(t, r, http.StatusServiceUnavailable, "")
		}, []completionResult{{route: routeCall, requestID: requestID, underInitial: true}, connected}},
		{"a call whose release finds the policy stale", func(t *testing.T, r *rig) {
			r.grants.refuseValues(stale)
			call(t, r, http.StatusServiceUnavailable, staleCode)
		}, []completionResult{{route: routeCall, code: staleCode, requestID: requestID}, connected}},
		{"a CONNECT whose grant read finds the policy stale", func(t *testing.T, r *rig) {
			r.grants.refuseConnection(workerPlaceholder, stale)
			got := connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			requireCompletionAnswer(t, got, http.StatusServiceUnavailable, staleCode)
		}, []completionResult{{route: routeConnect, code: staleCode}}},
		{"plain http to a bound host", func(t *testing.T, r *rig) {
			response, body := r.get(r.client(workerPlaceholder), "http://"+boundHost+"/v1/things")
			requireCompletionAnswer(t, answeredBy(response, body), http.StatusForbidden, plainHTTPCode)
		}, []completionResult{{route: routeForward, code: plainHTTPCode, requestID: requestID, underInitial: true}}},
		{"a tunnel, after a probe and a CONNECT with no credential, which read no grant", func(t *testing.T, r *rig) {
			probe, err := http.DefaultClient.Do(r.healthzRequest(t))
			if err != nil {
				t.Fatalf("GET the proxy port: %v", err)
			}
			bodyOf(t, probe)
			target := net.JoinHostPort(tunnelHost, "443")
			if got := connectAnswer(t, r, target); probe.StatusCode != http.StatusBadRequest || got.status != http.StatusProxyAuthRequired {
				t.Fatalf("the probe answered %d and the CONNECT with no credential %d, want 400 and 407", probe.StatusCode, got.status)
			}
			if opened, _, _ := r.connectRaw(target, basic(workerPlaceholder)); opened.StatusCode != http.StatusOK {
				t.Fatalf("the tunnel answered %d, want 200", opened.StatusCode)
			}
		}, []completionResult{connected}},
	} {
		t.Run(row.name, func(t *testing.T) {
			initial := policyrev.Head{Revision: 7, ProfileGeneration: 3}
			clk := clocktest.New(completionStarted)
			started := clk.Now()
			completions := answer.PolicyCompletions{Process: "process-1", Pod: "broker-1",
				Clock: clk, Head: func() policyrev.Head { return initial }}
			r := newRig(t, Options{PolicyCompletions: completions})
			row.drive(t, r)
			if err := r.proxy.Shutdown(testwait.Context(t)); err != nil {
				t.Fatalf("drain the proxy before reading its log: %v", err)
			}
			receipts := completionReceipts(t, r.logs)
			if len(receipts) != len(row.want) {
				t.Fatalf("the proxy wrote %d completion lines, want %d: %v", len(receipts), len(row.want), receipts)
			}
			for _, want := range row.want {
				want.check(t, oneCompletionOn(t, receipts, want.route), completions, started, initial)
			}
		})
	}
}

// TestACompletionLineNamesTheRevisionTheProxyDecidedUnder: a carried call names the revision its
// reads were made under although the policy moves while the service answers, and one the proxy
// refuses after the policy moved names none, since nothing says which revision refused it. Each
// names the revision it started under. A call the watch ended as its request was held back, which is
// then decided again and answered, names no cut: what was ended is the decision before.
func TestACompletionLineNamesTheRevisionTheProxyDecidedUnder(t *testing.T) {
	for _, row := range []struct {
		name         string
		serve        func(w http.ResponseWriter, move func())
		status       int
		code         string
		underInitial bool
	}{
		{"a call that outlasts the revision it was carried under", func(w http.ResponseWriter, move func()) {
			answerOf(w).carry()
			move()
			w.WriteHeader(http.StatusNotFound)
		}, http.StatusNotFound, "", true},
		{"a carried call cut after the policy moved", func(w http.ResponseWriter, move func()) {
			answerOf(w).carry()
			move()
			fail(w, http.StatusBadGateway, codeUpstream, "cut")
		}, http.StatusBadGateway, codeUpstream, false},
		{"an answer the proxy writes itself", func(w http.ResponseWriter, move func()) {
			w.WriteHeader(http.StatusOK)
			move()
		}, http.StatusOK, "", true},
		{"a call ended before it was sent, and then decided again", func(w http.ResponseWriter, _ func()) {
			answerOf(w).carry()
			answerOf(w).endedBy(codePolicyStale)
			answerOf(w).decidesAgain()
			answerOf(w).carry()
			w.WriteHeader(http.StatusOK)
		}, http.StatusOK, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := newLogCapture()
			initial := policyrev.Head{Revision: 7, ProfileGeneration: 3}
			head := initial
			clk := clocktest.New(completionStarted)
			started := clk.Now()
			completions := answer.PolicyCompletions{Process: "process-1", Pod: "broker-1",
				Clock: clk, Head: func() policyrev.Head { return head }}
			s := &Server{log: slog.New(logs), completions: completions}
			recorder := httptest.NewRecorder()
			s.record(http.StatusOK, func(w http.ResponseWriter, _ *http.Request) {
				answerOf(w).readsGrant(s.completions, routeCall)
				answerOf(w).ofRequest(testRequest)
				clk.Advance(time.Second)
				row.serve(w, func() { head = policyrev.Head{Revision: 8, ProfileGeneration: 4} })
			}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
			response := recorder.Result()
			requireCompletionAnswer(t, answeredBy(response, bodyOf(t, response)), row.status, row.code)
			lines := logs.writtenLines(t)
			if len(lines) != 1 || lines[0]["message"] != answer.PolicyCompletedMessage {
				t.Fatalf("the proxy wrote %v, want one completion line", lines)
			}
			want := completionResult{route: routeCall, code: row.code, requestID: testRequest, underInitial: row.underInitial}
			want.check(t, lines[0], completions, started, initial)
		})
	}
}

// Both servers of the port hand their requests to record, a call on a connection already open included.
func TestTheProxyTakesARequestOnlyOnceTheProcessMayServe(t *testing.T) {
	var order []string
	s := New(Options{Grants: newFakeGrants(), MayServe: func() { order = append(order, "may serve") }})
	s.record(http.StatusOK, func(http.ResponseWriter, *http.Request) { order = append(order, "request") }).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if want := []string{"may serve", "request"}; !slices.Equal(order, want) {
		t.Errorf("the proxy took a request in the order %q; want %q", order, want)
	}
}

// openStream is a GET of target through the proxy, whose service has sent the first line of its answer
// and goes on with it.
func openStream(t *testing.T, r *rig, target string, headers ...string) {
	t.Helper()
	request, err := newRequest(testwait.Context(t), http.MethodGet, target, "", headers...)
	if err != nil {
		t.Fatal(err)
	}
	streamed, err := r.client(workerPlaceholder).Do(request)
	if err != nil {
		t.Fatalf("GET %s through the proxy: %v", target, err)
	}
	t.Cleanup(func() { streamed.Body.Close() })
	if line, err := bufio.NewReader(streamed.Body).ReadString('\n'); err != nil || line != "a line of the stream\n" {
		t.Fatalf("the stream's first line is %q (%v), want the service's", line, err)
	}
}

// TestACompletionLineNamesTheRefusalThatEndedItsCall: each kind of call that is open at an activation
// and whose answer has begun. Its completion line says answered either way, since it has. Where the
// next policy ends the call, the line names that refusal's code as its cut, and where the call runs on
// to its own end under the next policy, it names none. The control is proxy-cut-unnamed.
func TestACompletionLineNamesTheRefusalThatEndedItsCall(t *testing.T) {
	const plainHost = "plain.example.net"
	serveUntil := func(finish <-chan struct{}) http.HandlerFunc {
		return func(w http.ResponseWriter, request *http.Request) {
			_, _ = io.WriteString(w, "a line of the stream\n")
			_ = http.NewResponseController(w).Flush()
			select {
			case <-finish:
			case <-request.Context().Done():
			}
		}
	}
	for _, row := range []struct {
		name, route string
		// open opens the call, and answers what ends it as it would end by itself.
		open func(t *testing.T, r *rig) (finish func())
		// ends is a next policy that ends the call, with the refusal code names.
		ends proxyrules.Rules
		code string
	}{
		{"a streamed answer", routeCall, func(t *testing.T, r *rig) func() {
			finish := make(chan struct{})
			serve := serveUntil(finish)
			r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
				serve(w, request)
				return true
			})
			openStream(t, r, "https://"+boundHost+"/v1/stream", "Authorization", "Bearer "+workerPlaceholder)
			return func() { close(finish) }
		}, rulesOn(keptHost), codeNotAllowed},
		{"a joined connection", routeCall, func(t *testing.T, r *rig) func() {
			newSocketStand(r)
			conn, _ := dialSocket(t, r, workerPlaceholder)
			exchange(t, conn, websocket.TextMessage, "before the switch")
			return func() { conn.Close() }
		}, rulesOn(keptHost), codeNotAllowed},
		{"a plain-HTTP forward", routeForward, func(t *testing.T, r *rig) func() {
			finish := make(chan struct{})
			service := httptest.NewServer(serveUntil(finish))
			t.Cleanup(service.Close)
			r.addresses[plainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.61")}
			r.dialTo[net.JoinHostPort(plainHost, "80")] = service.Listener.Addr().String()
			openStream(t, r, "http://"+plainHost+"/stream")
			return func() { close(finish) }
		}, rulesOn(boundHost, plainHost), codePlainHTTP},
	} {
		for _, ends := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, ended by the next policy: %t", row.name, ends), func(t *testing.T) {
				initial := policyrev.Head{Revision: 7, ProfileGeneration: 3}
				clk := clocktest.New(completionStarted)
				started := clk.Now()
				completions := answer.PolicyCompletions{Process: "process-1", Pod: "broker-1",
					Clock: clk, Head: func() policyrev.Head { return initial }}
				r := newRig(t, Options{Clock: fakeClock(), PolicyCompletions: completions})
				finish := row.open(t, r)
				awaitHeldUnder(t, r.proxy, 1, 1)
				want := completionResult{route: row.route, requestID: testConnection().RequestID, underInitial: true}
				if ends {
					want.cut = row.code
					r.grants.activate(row.ends)
				} else {
					r.grants.activate(rulesOn(boundHost, keptHost))
					awaitHeldUnder(t, r.proxy, 2, 1)
					finish()
				}
				testwait.Eventually(t, "the call's completion line", func() bool {
					for _, line := range r.logs.lines(answer.PolicyCompletedMessage) {
						if line.fields["route"] == row.route {
							return true
						}
					}
					return false
				})
				if err := r.proxy.Shutdown(testwait.Context(t)); err != nil {
					t.Fatalf("drain the proxy before reading its log: %v", err)
				}
				want.check(t, oneCompletionOn(t, completionReceipts(t, r.logs), row.route), completions, started, initial)
			})
		}
	}
}
