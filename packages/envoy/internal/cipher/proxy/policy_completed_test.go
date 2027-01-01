package proxy

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// completionStarted is when every answer of these tests starts, on the clock of their completions.
var completionStarted = time.Date(2026, time.November, 8, 2, 4, 5, 60, time.UTC)

const policyReceiptMessage = "broker: policy request completed"

// completionLine is one whole completion line of the rig's process, which publishes revision 7 of
// generation 3 as each answer starts; revision and generation are "" for a refusal decided under
// none, and request is "" for a request whose grant the proxy did not read.
func completionLine(route, outcome, code, revision, generation, request string) map[string]any {
	line := map[string]any{"route": route, "outcome": outcome, "code": code, "policy_revision": revision,
		"generation": generation, "process": "process-1", "pod": "broker-1",
		"started_at": "2026-11-08T02:04:05.00000006Z", "started_policy_revision": "7"}
	if request != "" {
		line["request_id"] = request
	}
	return line
}

// TestEachAnswerThatReadAGrantWritesOneCompletionLine compares the proxy's HTTP answers and
// the completion receipts decoded from the broker's JSON log.
func TestEachAnswerThatReadAGrantWritesOneCompletionLine(t *testing.T) {
	stale := fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale)
	requireAnswer := func(t *testing.T, got proxyAnswer, status int, code string) {
		t.Helper()
		if gotCode := got.header.Get("Cipher-Proxy-Code"); got.status != status || gotCode != code {
			t.Fatalf("the command received %d, code %q, body %q; want %d and code %q", got.status, gotCode, got.body, status, code)
		}
	}
	call := func(t *testing.T, r *rig, status int, code string) {
		t.Helper()
		response, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
		requireAnswer(t, answeredBy(response, body), status, code)
	}
	connected := completionLine("airlock/connect", "answered", "", "7", "3", testRequest)
	for _, row := range []struct {
		name  string
		drive func(t *testing.T, r *rig)
		want  []map[string]any
	}{
		{"a call the released value goes into", func(t *testing.T, r *rig) {
			call(t, r, http.StatusOK, "")
		}, []map[string]any{completionLine("airlock/call", "answered", "", "7", "3", testRequest), connected}},
		{"a call its service refuses", func(t *testing.T, r *rig) {
			r.answerWith(func(w http.ResponseWriter, _ *http.Request, _ proxyrulestest.Request) bool {
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			})
			call(t, r, http.StatusServiceUnavailable, "")
		}, []map[string]any{completionLine("airlock/call", "answered", "", "7", "3", testRequest), connected}},
		{"a call whose release finds the policy stale", func(t *testing.T, r *rig) {
			r.grants.refuseValues(stale)
			call(t, r, http.StatusServiceUnavailable, "POLICY_STALE")
		}, []map[string]any{completionLine("airlock/call", "refused", "POLICY_STALE", "", "", testRequest), connected}},
		{"a CONNECT whose grant read finds the policy stale", func(t *testing.T, r *rig) {
			r.grants.refuseConnection(workerPlaceholder, stale)
			got := connectAnswer(t, r, net.JoinHostPort(boundHost, "443"), basic(workerPlaceholder))
			requireAnswer(t, got, http.StatusServiceUnavailable, "POLICY_STALE")
		}, []map[string]any{completionLine("airlock/connect", "refused", "POLICY_STALE", "", "", "")}},
		{"plain http to a bound host", func(t *testing.T, r *rig) {
			response, body := r.get(r.client(workerPlaceholder), "http://"+boundHost+"/v1/things")
			requireAnswer(t, answeredBy(response, body), http.StatusForbidden, "PLAIN_HTTP_TO_BOUND_HOST")
		}, []map[string]any{completionLine("airlock/forward", "refused", "PLAIN_HTTP_TO_BOUND_HOST", "7", "3", testRequest)}},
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
		}, []map[string]any{connected}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, Options{PolicyCompletions: answer.PolicyCompletions{Process: "process-1", Pod: "broker-1",
				Clock: clocktest.New(completionStarted),
				Head:  func() policyrev.Head { return policyrev.Head{Revision: 7, ProfileGeneration: 3} }}})
			row.drive(t, r)
			r.logs.linesAtLeast(t, policyReceiptMessage, len(row.want))
			var got []map[string]any
			for _, line := range r.logs.writtenLines(t) {
				if line["message"] != policyReceiptMessage {
					continue
				}
				if line["severity"] != "INFO" {
					t.Errorf("a completion receipt has severity %v, want INFO", line["severity"])
				}
				delete(line, "severity")
				delete(line, "message")
				delete(line, "time")
				got = append(got, line)
			}
			// A CONNECT's line can come after the line of the first call on its connection.
			slices.SortFunc(got, func(a, b map[string]any) int { return cmp.Compare(fmt.Sprint(a["route"]), fmt.Sprint(b["route"])) })
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("the completion lines are %v, want %v", got, row.want)
			}
		})
	}
}

// TestACompletionLineNamesTheRevisionTheProxyDecidedUnder: a carried call names the revision its
// reads were made under although the policy moves while the service answers, and one the proxy
// refuses after the policy moved names none, since nothing says which revision refused it. Each
// names the revision it started under. A call the watch ended as its request was held back, which is
// then decided again and answered, names no cut: what was ended is the decision before.
// If this test fails because it is brittle, delete it.
func TestACompletionLineNamesTheRevisionTheProxyDecidedUnder(t *testing.T) {
	for _, row := range []struct {
		name  string
		serve func(w http.ResponseWriter, move func())
		want  map[string]any
	}{
		{"a call that outlasts the revision it was carried under", func(w http.ResponseWriter, move func()) {
			answerOf(w).carry()
			move()
			w.WriteHeader(http.StatusNotFound)
		}, completionLine(routeCall, "answered", "", "7", "3", testRequest)},
		{"a carried call cut after the policy moved", func(w http.ResponseWriter, move func()) {
			answerOf(w).carry()
			move()
			fail(w, http.StatusBadGateway, codeUpstream, "cut")
		}, completionLine(routeCall, "refused", codeUpstream, "", "", testRequest)},
		{"an answer the proxy writes itself", func(w http.ResponseWriter, move func()) {
			w.WriteHeader(http.StatusOK)
			move()
		}, completionLine(routeCall, "answered", "", "7", "3", testRequest)},
		{"a call ended before it was sent, and then decided again", func(w http.ResponseWriter, _ func()) {
			answerOf(w).carry()
			answerOf(w).endedBy(codePolicyStale)
			answerOf(w).decidesAgain()
			answerOf(w).carry()
			w.WriteHeader(http.StatusOK)
		}, completionLine(routeCall, "answered", "", "7", "3", testRequest)},
	} {
		t.Run(row.name, func(t *testing.T) {
			var records logtest.Recorder
			head := policyrev.Head{Revision: 7, ProfileGeneration: 3}
			s := &Server{log: slog.New(&records), completions: answer.PolicyCompletions{Process: "process-1", Pod: "broker-1",
				Clock: clocktest.New(completionStarted), Head: func() policyrev.Head { return head }}}
			s.record(http.StatusOK, func(w http.ResponseWriter, _ *http.Request) {
				answerOf(w).readsGrant(s.completions, routeCall)
				answerOf(w).ofRequest(testRequest)
				row.serve(w, func() { head = policyrev.Head{Revision: 8, ProfileGeneration: 4} })
			}).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
			got := records.Records()
			if len(got) != 1 || got[0].Message != answer.PolicyCompletedMessage {
				t.Fatalf("the proxy wrote %v, want one completion line", got)
			}
			fields := map[string]any{}
			got[0].Attrs(func(a slog.Attr) bool { fields[a.Key] = a.Value.Any(); return true })
			if !reflect.DeepEqual(fields, row.want) {
				t.Errorf("the completion line is %v, want %v", fields, row.want)
			}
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
				r := newRig(t, Options{Clock: fakeClock(), PolicyCompletions: answer.PolicyCompletions{Process: "process-1", Pod: "broker-1",
					Clock: clocktest.New(completionStarted),
					Head:  func() policyrev.Head { return policyrev.Head{Revision: 7, ProfileGeneration: 3} }}})
				finish := row.open(t, r)
				awaitHeldUnder(t, r.proxy, 1, 1)
				want := completionLine(row.route, "answered", "", "7", "3", testRequest)
				if ends {
					want["cut"] = row.code
					r.grants.activate(row.ends)
				} else {
					r.grants.activate(rulesOn(boundHost, keptHost))
					awaitHeldUnder(t, r.proxy, 2, 1)
					finish()
				}
				got := testwait.Until(t, "the call's completion line", func() (map[string]any, bool) {
					for _, line := range r.logs.lines(answer.PolicyCompletedMessage) {
						if line.fields["route"] == row.route {
							return line.fields, true
						}
					}
					return nil, false
				})
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the completion line is %v, want %v", got, want)
				}
			})
		}
	}
}
