// packages/envoy/internal/cipher/proxy/send_test.go
// A policy generation that activates between the decision of a handshake or a request and the moment
// it takes effect (connect.go's certificate, send.go). The fake broker commits it at that moment
// (fakeGrants.commit, activate), so nothing here waits for a race. The controls are
// proxy-handshake-not-decided-again, proxy-send-unchecked, proxy-unread-head-passes,
// proxy-activation-counts-as-a-try, proxy-broken-request-sent-again,
// proxy-removed-host-keeps-its-connection, proxy-switch-ends-open-calls, proxy-copy-under-another-credential,
// proxy-lost-request-refused-at-the-switch and proxy-lost-answer-refused (testdata/mutants).
package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// connectedTo is a connection the proxy has answered a CONNECT to host's port 443 on with 200, and
// nothing sent on it since.
func connectedTo(t *testing.T, r *rig, host string) net.Conn {
	t.Helper()
	answer, conn, _ := r.connectRaw(net.JoinHostPort(host, "443"), basic(workerPlaceholder))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT %s answered %d; want 200", host, answer.StatusCode)
	}
	if err := conn.SetDeadline(readDeadline(t)); err != nil {
		t.Fatal(err)
	}
	return conn
}

// moves are the two ways a process meets an activation: its notification, and a read that finds the
// head moved with the notification lost.
var moves = []struct {
	name string
	move func(f *fakeGrants, next proxyrules.Rules)
}{
	{"the notification received", (*fakeGrants).activate},
	{"the notification lost", (*fakeGrants).commit},
}

// TestAConnectAnsweredBeforeTheSwitchGetsNoCertificateForARemovedHost: the policy binds the host, the
// command has its 200 and has not started TLS, and the next policy, which does not bind the host,
// activates. The handshake gets no certificate, though the policy before signed one that is cached,
// and nothing goes to the service.
func TestAConnectAnsweredBeforeTheSwitchGetsNoCertificateForARemovedHost(t *testing.T) {
	inBothModes(t, map[int64][]string{1: {boundHost}, 2: {keptHost}}, func(t *testing.T, ca *Authorities) {
		for _, m := range moves {
			t.Run(m.name, func(t *testing.T) {
				r := newRig(t, Options{CA: ca})
				if _, err := ca.leaf(1, boundHost); err != nil {
					t.Fatalf("the first policy's leaf for the host: %v", err)
				}
				client := tls.Client(connectedTo(t, r, boundHost), &tls.Config{ServerName: boundHost, InsecureSkipVerify: true})
				m.move(r.grants, rulesOn(keptHost))
				if err := client.Handshake(); err == nil || !strings.Contains(err.Error(), "internal error") {
					t.Fatalf("the handshake after the switch = %v; want the proxy's alert, internal error", err)
				}
				if shown := client.ConnectionState().PeerCertificates; len(shown) != 0 {
					t.Errorf("the proxy showed %d certificate(s) for a host the policy no longer binds; want none", len(shown))
				}
				if dialed := r.dialedAddresses(); len(dialed) != 0 {
					t.Errorf("the proxy dialled %v; want nothing sent anywhere", dialed)
				}
			})
		}
	})
}

// TestAConnectAnsweredBeforeTheSwitchIsSignedByTheNewPolicyForAHostItKeeps: the same order with a
// next policy that binds the host still. The handshake succeeds against the root the command was
// given before the switch, with a leaf the new generation's authority signed.
func TestAConnectAnsweredBeforeTheSwitchIsSignedByTheNewPolicyForAHostItKeeps(t *testing.T) {
	inBothModes(t, map[int64][]string{1: {boundHost}, 2: {boundHost, keptHost}}, func(t *testing.T, ca *Authorities) {
		given := x509.NewCertPool()
		given.AddCert(rootIn(t, ca.ReleaseRoots()))
		for _, m := range moves {
			t.Run(m.name, func(t *testing.T) {
				r := newRig(t, Options{CA: ca})
				client := tls.Client(connectedTo(t, r, boundHost), &tls.Config{ServerName: boundHost, RootCAs: given})
				m.move(r.grants, rulesOn(boundHost, keptHost))
				if err := client.Handshake(); err != nil {
					t.Fatalf("the handshake after the switch, for a host both policies bind: %v", err)
				}
				if shown := client.ConnectionState().PeerCertificates[0]; !bytes.Equal(shown.Raw, cachedLeaf(ca.of[2], boundHost)) {
					t.Errorf("the handshake showed a leaf of serial %x, which the new policy's authority does not hold", shown.SerialNumber)
				}
				if cachedLeaf(ca.of[1], boundHost) != nil {
					t.Error("the policy before the switch signed for the handshake after it")
				}
			})
		}
	})
}

// TestTheNextRequestForARemovedHostIsRefusedAfterTheSwitch: a connection whose handshake finished and
// whose first request was carried before the switch. The next request on it is refused, and the
// service is sent nothing of it. The refusal ends the connection, on HTTP/1.1 and on HTTP/2 alike, so
// the request after it goes on a CONNECT of its own, which the new policy tunnels to the service.
func TestTheNextRequestForARemovedHostIsRefusedAfterTheSwitch(t *testing.T) {
	inBothModes(t, map[int64][]string{1: {boundHost}, 2: {keptHost}}, func(t *testing.T, ca *Authorities) {
		for _, m := range moves {
			t.Run(m.name, func(t *testing.T) {
				r := newRig(t, Options{CA: ca})
				r.trust.AddCert(r.service.Authority().Certificate())
				client := r.client(workerPlaceholder)
				defer client.CloseIdleConnections()
				if answer, body, _ := onConnection(t, client, "/v1/before", workerPlaceholder); answer.StatusCode != http.StatusOK {
					t.Fatalf("the request before the switch = %d %q; want 200", answer.StatusCode, body)
				}
				m.move(r.grants, rulesOn(keptHost))
				answer, body, reused := onConnection(t, client, "/v1/after", workerPlaceholder)
				if !reused {
					t.Fatal("the request after the switch opened a new connection; want it on the open one")
				}
				if answer.StatusCode != http.StatusForbidden || answer.Header.Get(codeHeader) != codeNoBoundName || answer.Header.Get(forwardedHeader) != "false" {
					t.Errorf("the request after the switch = %d %s, forwarded %s (%s); want 403 %s, not forwarded", answer.StatusCode, answer.Header.Get(codeHeader), answer.Header.Get(forwardedHeader), body, codeNoBoundName)
				}
				if seen := r.requests(); len(seen) != 1 {
					t.Errorf("the service was sent %d requests; want the one before the switch", len(seen))
				}
				answer, body, reused = onConnection(t, client, "/v1/again", workerPlaceholder)
				if reused || answer.StatusCode != http.StatusOK {
					t.Errorf("the request after the refusal = %d %s (%s), on the refused connection: %t; want 200 through a tunnel of its own", answer.StatusCode, answer.Header.Get(codeHeader), body, reused)
				}
			})
		}
	})
}

// atItsDial has overtake run once, as the proxy next dials.
func (r *rig) atItsDial(overtake func()) {
	once := sync.OnceFunc(overtake)
	r.holdDial = func(ctx context.Context) context.Context {
		once()
		return ctx
	}
}

// TestARequestThePolicyOvertakesIsDecidedAgainBeforeItIsSent: a policy activates after a request was
// decided and its values read, while its service is dialled, and once a connection kept from an
// earlier request is held for it. The request is decided again: one the new policy admits reaches
// the service once and whole, and one it refuses is answered 403 with nothing sent.
func TestARequestThePolicyOvertakesIsDecidedAgainBeforeItIsSent(t *testing.T) {
	const sentBody = `{"the": "whole body"}`
	for _, kept := range []bool{false, true} {
		for _, row := range []struct {
			name   string
			next   proxyrules.Rules
			status int
			sent   int
		}{
			{"the next policy admits it", rulesOn(boundHost, keptHost), http.StatusOK, 1},
			{"the next policy refuses it", rulesOn(keptHost), http.StatusForbidden, 0},
		} {
			t.Run(fmt.Sprintf("on a kept connection %t, %s", kept, row.name), func(t *testing.T) {
				r := newRig(t, Options{})
				client := r.client(workerPlaceholder)
				overtake := func() { r.grants.activate(row.next) }
				if kept {
					if answer, body, _ := onConnection(t, client, "/v1/before", workerPlaceholder); answer.StatusCode != http.StatusOK {
						t.Fatalf("the request before the switch = %d %q; want 200", answer.StatusCode, body)
					}
					r.grants.overtakeNext(overtake)
				} else {
					r.atItsDial(overtake)
				}
				before, reads := len(r.requests()), r.grants.connectionReads()
				answer, body := r.do(client, http.MethodPost, "https://"+boundHost+"/v1/things", sentBody, "Authorization", "Bearer "+workerPlaceholder)
				if answer.StatusCode != row.status {
					t.Errorf("the overtaken request = %d %s (%s); want %d", answer.StatusCode, answer.Header.Get(codeHeader), body, row.status)
				}
				if row.sent == 0 && answer.Header.Get(forwardedHeader) != "false" {
					t.Errorf("the refusal says forwarded %q; want false, since nothing was sent", answer.Header.Get(forwardedHeader))
				}
				sent := r.requests()[before:]
				if len(sent) != row.sent {
					t.Fatalf("the service was sent %d requests; want %d", len(sent), row.sent)
				}
				if row.sent == 1 && (sent[0].Body != sentBody || sent[0].Header.Get("Authorization") != "Bearer "+workerValue) {
					t.Errorf("the service read the body %q and Authorization %q; want the whole request with its value", sent[0].Body, sent[0].Header.Get("Authorization"))
				}
				if got := r.grants.connectionReads() - reads; got < 2 {
					t.Errorf("the overtaken request read its grant %d times; want once for each decision", got)
				}
			})
		}
	}
}

// TestARequestWhoseCommandLeftIsAnsweredToNobody: as a request's connection is ready, its command goes
// away, the watch of its grant ends the call, and the policy moves, in that order. Its context then ends
// for the command's going and holds no reason of the watch's. The last check refuses the request, which
// is neither decided again nor sent, and its end is logged as any request's whose command has gone.
//
// Control: proxy-gone-command-answered, which answers the request with the watch's reason, though it
// has none, and so panics.
func TestARequestWhoseCommandLeftIsAnsweredToNobody(t *testing.T) {
	r := newRig(t, Options{Clock: fakeClock()})
	client := r.client(workerPlaceholder)
	if answer, body, _ := onConnection(t, client, "/v1/before", workerPlaceholder); answer.StatusCode != http.StatusOK {
		t.Fatalf("the request before = %d %q; want 200", answer.StatusCode, body)
	}
	ctx, leaves := context.WithCancel(testwait.Context(t))
	defer leaves()
	r.grants.overtakeNext(func() {
		var left *carriedCall
		r.proxy.carried.mu.Lock()
		for _, g := range r.proxy.carried.watches {
			for call := range g.members {
				if call.r.URL.Path == "/v1/left" {
					left = call
				}
			}
		}
		r.proxy.carried.mu.Unlock()
		if left == nil {
			t.Error("the proxy carries no call of the request at its last check")
			return
		}
		leaves()
		<-left.r.Context().Done()
		left.end(undecidedInTime)
		r.grants.activate(rulesOn(boundHost, keptHost))
	})
	request, err := newRequest(ctx, http.MethodGet, "https://"+boundHost+"/v1/left", "", "Authorization", "Bearer "+workerPlaceholder)
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := client.Do(request); !errors.Is(err, context.Canceled) {
		t.Fatalf("the request whose command left = %v, %v; want the command's own end", answer, err)
	}
	r.logs.linesAtLeast(t, upstreamMessage, 1)
	if panics := r.logs.lines(netHTTPMessage); len(panics) != 0 {
		t.Errorf("net/http logged %v; want no line of its own", panics)
	}
	if seen := r.requests(); len(seen) != 1 {
		t.Errorf("the service was sent %d requests; want the one before alone", len(seen))
	}
}

// TestActivationsOneAfterAnotherRefuseNoRequest: more activations than a request has tries under one
// policy overtake it, each at the last check of the decision before. Each policy admits it, so it is
// decided under every one of them and reaches its service once. Under one policy the tries are
// bounded all the same, and another policy starts them again.
func TestActivationsOneAfterAnotherRefuseNoRequest(t *testing.T) {
	const decisionsPerPolicy = 3
	const activations = decisionsPerPolicy + 2
	r := newRig(t, Options{})
	client := r.client(workerPlaceholder)
	if answer, body, _ := onConnection(t, client, "/v1/before", workerPlaceholder); answer.StatusCode != http.StatusOK {
		t.Fatalf("the request before = %d %q; want 200", answer.StatusCode, body)
	}
	var made atomic.Int64
	var overtake func()
	overtake = func() {
		if made.Add(1) < activations {
			r.grants.overtakeNext(overtake)
		}
		r.grants.activate(rulesOn(boundHost, keptHost))
	}
	r.grants.overtakeNext(overtake)
	answer, body, _ := onConnection(t, client, "/v1/overtaken", workerPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Errorf("a request %d activations overtook = %d %s (%s); want 200", activations, answer.StatusCode, answer.Header.Get(codeHeader), body)
	}
	if got := made.Load(); got != activations {
		t.Errorf("%d activations overtook the request; want %d", got, activations)
	}
	if seen := r.requests(); len(seen) != 2 {
		t.Errorf("the service was sent %d requests; want the overtaken one once beside the first", len(seen))
	}

	var tries policyTries
	one := requests.AirlockPolicy{Head: policyrev.Head{ProfileGeneration: 1}}
	for try := range decisionsPerPolicy {
		if !tries.under(one) {
			t.Fatalf("try %d under one policy is refused; want %d", try+1, decisionsPerPolicy)
		}
	}
	if tries.under(one) {
		t.Errorf("try %d under one policy is allowed; want it refused", decisionsPerPolicy+1)
	}
	if !tries.under(requests.AirlockPolicy{Head: policyrev.Head{ProfileGeneration: 2}}) {
		t.Error("the first try under the next policy is refused")
	}
}

// TestAHeadThatCannotBeReadSendsNothing: the last check is no pass while the head cannot be read or
// the process is behind it. The request is refused in the words of the read, with nothing sent, and
// the next one goes once the head answers.
func TestAHeadThatCannotBeReadSendsNothing(t *testing.T) {
	for _, row := range []struct {
		name, code string
		err        error
	}{
		{"the database does not answer", codeGrantUnreadable, databaseDown},
		{"the process is behind the head", codePolicyStale, fmt.Errorf("%w: head revision 8", policy.ErrPolicyStale)},
		{"the head read reports a grant error without reading a grant", "GRANT_UNREADABLE", fmt.Errorf("read the head: %w", requests.ErrGrantNotLive)},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, Options{})
			client := r.client(workerPlaceholder)
			if answer, body, _ := onConnection(t, client, "/v1/before", workerPlaceholder); answer.StatusCode != http.StatusOK {
				t.Fatalf("the request before = %d %q; want 200", answer.StatusCode, body)
			}
			r.grants.failHead(row.err)
			answer, body, _ := onConnection(t, client, "/v1/during", workerPlaceholder)
			if answer.StatusCode != http.StatusServiceUnavailable || answer.Header.Get(codeHeader) != row.code || answer.Header.Get(forwardedHeader) != "false" {
				t.Errorf("a request whose last check failed = %d %s, forwarded %s (%s); want 503 %s, not forwarded", answer.StatusCode, answer.Header.Get(codeHeader), answer.Header.Get(forwardedHeader), body, row.code)
			}
			if seen := r.requests(); len(seen) != 1 {
				t.Errorf("the service was sent %d requests; want the one before", len(seen))
			}
			r.grants.failHead(nil)
			if answer, body, _ := onConnection(t, client, "/v1/after", workerPlaceholder); answer.StatusCode != http.StatusOK {
				t.Errorf("the request once the head answers = %d %q; want 200", answer.StatusCode, body)
			}
		})
	}
}

// TestARequestItsTransportWouldSendAgainIsDecidedAgain: the service reads a request on a kept
// connection and closes it with no answer. net/http's Transport sends one again by itself only where
// HTTP lets a client repeat it and it has no body, and a policy that activates in between changes
// nothing of that. A request the Transport would repeat is decided again, and its second copy is the
// last, sent only as the first one was. Where the new policy gives the request another credential, or
// refuses it, the first copy may have been done, so nothing is sent again and the answer is that copy's
// own failure, as for a request the Transport would not repeat: no refusal takes its place. The rows with
// no activation are the measure of how often the service reads each.
//
// A row with an activation runs with this process told of it and with the notice lost. The row whose next
// policy refuses the request runs with it lost alone, so its second connection is what finds the new head:
// a process that is told decides the open call at once, and can end it with that refusal before the
// connection asks.
//
// Controls: proxy-lost-request-refused-at-the-switch, which refuses the second copy with 503 for the
// activation alone, proxy-broken-request-sent-again, which decides every broken request again,
// proxy-copy-under-another-credential, which sends the second copy with the credential changed, and
// proxy-lost-answer-refused, which answers the new policy's refusal.
func TestARequestItsTransportWouldSendAgainIsDecidedAgain(t *testing.T) {
	const nextValue = "the-real-value-of-the-next-policy"
	keyed := []string{"Idempotency-Key", "the key of this request"}
	for _, row := range []struct {
		name, method, body string
		headers            []string
		// next is the hosts the policy that activates binds, and nil for no activation.
		next      []string
		status    int
		forwarded string
		// values is the value the service read in each copy of the request, in order.
		values []string
		// keeps is whether the next policy gives the request the credential it had.
		keeps bool
	}{
		{"a GET, and no activation", http.MethodGet, "", nil, nil, http.StatusOK, "true", []string{workerValue, workerValue}, false},
		{"a GET the next policy admits as it was", http.MethodGet, "", nil, []string{boundHost, keptHost}, http.StatusOK, "true", []string{workerValue, workerValue}, true},
		{"a GET the next policy gives another credential", http.MethodGet, "", nil, []string{boundHost, keptHost}, http.StatusBadGateway, "unknown", []string{workerValue}, false},
		{"a GET the next policy refuses", http.MethodGet, "", nil, []string{keptHost}, http.StatusBadGateway, "unknown", []string{workerValue}, false},
		{"a POST with an idempotency key and no body, and no activation", http.MethodPost, "", keyed, nil, http.StatusOK, "true", []string{workerValue, workerValue}, false},
		{"a POST with an idempotency key and no body the next policy admits as it was", http.MethodPost, "", keyed, []string{boundHost, keptHost}, http.StatusOK, "true", []string{workerValue, workerValue}, true},
		{"a POST with an idempotency key and no body the next policy gives another credential", http.MethodPost, "", keyed, []string{boundHost, keptHost}, http.StatusBadGateway, "unknown", []string{workerValue}, false},
		{"a POST, and no activation", http.MethodPost, "", nil, nil, http.StatusBadGateway, "unknown", []string{workerValue}, false},
		{"a POST the next policy admits", http.MethodPost, "", nil, []string{boundHost, keptHost}, http.StatusBadGateway, "unknown", []string{workerValue}, false},
		{"a POST with an idempotency key and a body, and no activation", http.MethodPost, "a body", keyed, nil, http.StatusBadGateway, "unknown", []string{workerValue}, false},
		{"a POST with an idempotency key and a body the next policy admits", http.MethodPost, "a body", keyed, []string{boundHost, keptHost}, http.StatusBadGateway, "unknown", []string{workerValue}, false},
	} {
		ways := moves[1:]
		if slices.Contains(row.next, boundHost) {
			ways = moves
		}
		for _, way := range ways {
			name := row.name
			if row.next != nil {
				name += ", " + way.name
			}
			t.Run(name, func(t *testing.T) {
				r := newRig(t, Options{})
				leaf, _, err := r.service.Authority().Leaf([]string{boundHost})
				if err != nil {
					t.Fatal(err)
				}
				var mu sync.Mutex
				var values []string
				service := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
					if request.URL.Path != "/v1/lost" {
						io.WriteString(w, "the service answered")
						return
					}
					_, _ = io.Copy(io.Discard, request.Body)
					mu.Lock()
					values = append(values, strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer "))
					first := len(values) == 1
					mu.Unlock()
					if !first {
						io.WriteString(w, "the service answered the copy")
						return
					}
					if row.next != nil {
						if !row.keeps {
							r.grants.setValues(testGrantID, map[string]requests.AirlockSecret{
								workerName: {Slots: map[string]string{requests.SlotValue: nextValue}},
							})
						}
						way.move(r.grants, rulesOn(row.next...))
					}
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Errorf("take the service's connection over: %v", err)
						return
					}
					conn.Close()
				}))
				service.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
				service.StartTLS()
				t.Cleanup(service.Close)
				r.dialTo[net.JoinHostPort(boundHost, "443")] = service.Listener.Addr().String()

				client := r.client(workerPlaceholder)
				if answer, body, _ := onConnection(t, client, "/v1/before", workerPlaceholder); answer.StatusCode != http.StatusOK {
					t.Fatalf("the request that opens the kept connection = %d %q; want 200", answer.StatusCode, body)
				}
				answer, body := r.do(client, row.method, "https://"+boundHost+"/v1/lost", row.body, append([]string{"Authorization", "Bearer " + workerPlaceholder}, row.headers...)...)
				if answer.StatusCode != row.status || answer.Header.Get(forwardedHeader) != row.forwarded {
					t.Errorf("the request whose connection broke = %d %s, forwarded %s (%s); want %d, forwarded %s",
						answer.StatusCode, answer.Header.Get(codeHeader), answer.Header.Get(forwardedHeader), body, row.status, row.forwarded)
				}
				if code := answer.Header.Get(codeHeader); row.status == http.StatusBadGateway && code != codeUpstream {
					t.Errorf("the broken request is answered with the code %q; want its connection's failure, %s", code, codeUpstream)
				}
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(values, row.values) {
					t.Errorf("the service read the request with the values %q; want %q", values, row.values)
				}
			})
		}
	}
}

// stuckConn is a connection to a service that can stop reading: once it sticks, each write on it waits
// until free is called, and stuck says that one does.
type stuckConn struct {
	net.Conn
	sticks atomic.Bool
	stuck  chan struct{}
	freed  chan struct{}
	free   func()
	closed atomic.Bool
}

func newStuckConn(conn net.Conn) *stuckConn {
	c := &stuckConn{Conn: conn, stuck: make(chan struct{}, 1), freed: make(chan struct{})}
	c.free = sync.OnceFunc(func() { close(c.freed) })
	return c
}

func (c *stuckConn) Write(p []byte) (int, error) {
	if c.sticks.Load() {
		select {
		case c.stuck <- struct{}{}:
		default:
		}
		<-c.freed
	}
	return c.Conn.Write(p)
}

// TestARequestWaitingForItsConnectionFinishesAsItWasAuthorized: a policy activates after a request's
// last check let it go, while it waits for an HTTP/2 connection that another request's write holds up,
// since its service has stopped reading. It won over the activation, so where the new policy admits the
// call it is written once, with the value it was authorized with, and answered. Where the new policy
// refuses the call, it ends as an open call does, and nothing of it is written. Neither closes the
// connection, which carries the other request too, and the service reads that one once.
//
// Control: proxy-switch-ends-open-calls, which ends both requests with 503 for the activation alone.
func TestARequestWaitingForItsConnectionFinishesAsItWasAuthorized(t *testing.T) {
	const nextValue = "ghp-the-worker-token-after-the-switch"
	for _, row := range []struct {
		name   string
		next   proxyrules.Rules
		status int
	}{
		{"the next policy admits it", rulesOn(boundHost, keptHost), http.StatusOK},
		{"the next policy refuses it", rulesOn(keptHost), http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, Options{})
			var service *stuckConn
			r.dialled = func(conn net.Conn) net.Conn {
				service = newStuckConn(conn)
				return service
			}
			client := r.client(workerPlaceholder)
			post := func(path string) <-chan called {
				return r.callInBackground(client, http.MethodPost, "https://"+boundHost+path, "a body", "Authorization", "Bearer "+workerPlaceholder)
			}
			// letGo waits until calls open calls are held under generation, each let go by its last check.
			letGo := func(generation int64, calls int) {
				awaitHeldUnder(t, r.proxy, generation, calls)
				testwait.Until(t, fmt.Sprintf("the last check to let %d calls go", calls), func() (int, bool) {
					r.proxy.carried.mu.Lock()
					defer r.proxy.carried.mu.Unlock()
					let := 0
					for _, p := range r.proxy.carried.policies {
						for call := range p.calls {
							if call.rec.mayHaveLeft() {
								let++
							}
						}
					}
					return let, let == calls
				})
			}
			if first := <-post("/v1/opens"); first.err != nil || first.answer.StatusCode != http.StatusOK || service == nil {
				t.Fatalf("the request that opens the connection = %+v; want 200 on the dialled connection", first)
			}
			service.sticks.Store(true)
			t.Cleanup(service.free)
			holds := post("/v1/holds")
			<-service.stuck
			waits := post("/v1/waits")
			letGo(1, 2)

			r.grants.setValues(testGrantID, storedValues(workerName, nextValue))
			r.grants.activate(row.next)
			if row.status == http.StatusOK {
				letGo(2, 2)
				service.free()
			}
			overtaken := <-waits
			if overtaken.err != nil || overtaken.answer.StatusCode != row.status {
				t.Fatalf("the waiting request = %+v; want %d", overtaken, row.status)
			}
			if service.closed.Load() {
				t.Error("the proxy closed the connection, which carries another request")
			}
			service.free()
			other := <-holds
			if other.err != nil || other.answer.StatusCode != row.status {
				t.Errorf("the other request on the connection = %+v; want %d", other, row.status)
			}
			// A request on the same connection after it, so that one written late would be seen by now.
			if row.status == http.StatusOK {
				if after := <-post("/v1/after"); after.err != nil || after.answer.StatusCode != http.StatusOK {
					t.Fatalf("the request after it = %+v; want 200", after)
				}
			}
			written := map[string][]string{}
			for _, seen := range r.requests() {
				written[seen.Path] = append(written[seen.Path], seen.Header.Get("Authorization"))
			}
			var want []string
			if row.status == http.StatusOK {
				want = []string{"Bearer " + workerValue}
				if !slices.Equal(written["/v1/holds"], want) {
					t.Errorf("the service was sent the other request with %q; want %q", written["/v1/holds"], want)
				}
			}
			if !slices.Equal(written["/v1/waits"], want) {
				t.Errorf("the service was sent the waiting request with %q; want %q", written["/v1/waits"], want)
			}
		})
	}
}

// Close notes that the proxy closed the connection.
func (c *stuckConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

// TestAPlainForwardThePolicyOvertakesIsDecidedAgain: a plain-HTTP request to a host the policy does
// not bind, overtaken while its service is dialled. A next policy that binds the host refuses it as
// plain HTTP to a bound host, with nothing sent, and any other forwards it once.
func TestAPlainForwardThePolicyOvertakesIsDecidedAgain(t *testing.T) {
	const plainHost = "plain.example.net"
	for _, row := range []struct {
		name    string
		next    proxyrules.Rules
		status  int
		sent    int64
		reopens bool
	}{
		{"the next policy binds the host", rulesOn(boundHost, plainHost), http.StatusForbidden, 0, false},
		{"the next policy leaves the host alone", rulesOn(keptHost), http.StatusOK, 1, false},
		{"a later policy cannot revive a forward the watcher ended", rulesOn(boundHost, plainHost), http.StatusForbidden, 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, Options{})
			var served atomic.Int64
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				served.Add(1)
				io.WriteString(w, "the plain service answered")
			}))
			t.Cleanup(service.Close)
			r.addresses[plainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.61")}
			r.dialTo[net.JoinHostPort(plainHost, "80")] = service.Listener.Addr().String()
			var afterDial func()
			if row.reopens {
				writing, write, dial := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
				logged := sync.OnceFunc(func() { close(write) })
				resume := sync.OnceFunc(func() { close(dial) })
				t.Cleanup(logged)
				t.Cleanup(resume)
				r.logs.hold = func(record slog.Record) {
					if record.Message == unreadEndedMessage {
						writing <- struct{}{}
						<-write
					}
				}
				r.atItsDial(func() {
					r.grants.activate(row.next)
					<-dial
				})
				afterDial = func() {
					testwait.Receive(t, "the watcher to record its refusal before closing the forward", writing)
					r.grants.activate(rulesOn(keptHost))
					resume()
				}
			} else {
				r.atItsDial(func() { r.grants.activate(row.next) })
			}
			call := r.callInBackground(r.client(workerPlaceholder), http.MethodGet, "http://"+plainHost+"/status", "")
			if afterDial != nil {
				afterDial()
			}
			result := testwait.Receive(t, "the overtaken forward to answer", call)
			if result.err != nil {
				t.Fatal(result.err)
			}
			answer, body := result.answer, result.body
			if answer.StatusCode != row.status || row.sent == 0 && answer.Header.Get(codeHeader) != codePlainHTTP {
				t.Errorf("the overtaken forward = %d %s (%s); want %d", answer.StatusCode, answer.Header.Get(codeHeader), body, row.status)
			}
			if got := served.Load(); got != row.sent {
				t.Errorf("the plain service read %d requests; want %d", got, row.sent)
			}
		})
	}
}

func TestAnOvertakenPlainForwardAfterTheCommandLeavesIsAnUpstreamFailure(t *testing.T) {
	const plainHost = "plain.example.net"
	r := newRig(t, Options{Clock: fakeClock()})
	var sent atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		sent.Add(1)
	}))
	t.Cleanup(service.Close)
	r.addresses[plainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.61")}
	r.dialTo[net.JoinHostPort(plainHost, "80")] = service.Listener.Addr().String()
	ctx, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://"+plainHost+"/status", nil)
	request.SetBasicAuth("agent", workerPlaceholder)
	request.Header.Set("Proxy-Authorization", request.Header.Get("Authorization"))
	request.Header.Del("Authorization")
	var checked atomic.Bool
	r.grants.overtakeNext(func() {
		checked.Store(true)
		leave()
		r.grants.commit(rulesOn(keptHost))
	})
	answer := httptest.NewRecorder()
	r.proxy.outer.Handler.ServeHTTP(answer, request)
	if !checked.Load() || answer.Code != http.StatusBadGateway || answer.Header().Get(codeHeader) != codeUpstream {
		t.Errorf("the canceled forward = %d %q after a send check: %t; want 502 %s after the check",
			answer.Code, answer.Header().Get(codeHeader), checked.Load(), codeUpstream)
	}
	if got := sent.Load(); got != 0 {
		t.Errorf("the plain service read %d requests; want 0", got)
	}
}

func TestAPlainForwardDoesNotRelayHintsAfterItsPolicyCut(t *testing.T) {
	const plainHost = "plain.example.net"
	r := newRig(t, Options{})
	sent, sendHints := make(chan struct{}), make(chan struct{})
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		close(sent)
		select {
		case <-sendHints:
		case <-request.Context().Done():
			return
		}
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
	}))
	t.Cleanup(service.Close)
	r.addresses[plainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.61")}
	r.dialTo[net.JoinHostPort(plainHost, "80")] = service.Listener.Addr().String()

	ending, logEnd := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(logEnd) })
	r.logs.hold = func(record slog.Record) {
		if record.Message == unreadEndedMessage {
			close(ending)
			<-logEnd
		}
	}
	var hints atomic.Int64
	trace := &httptrace.ClientTrace{Got1xxResponse: func(status int, _ textproto.MIMEHeader) error {
		if status == http.StatusEarlyHints {
			hints.Add(1)
		}
		return nil
	}}
	ctx := httptrace.WithClientTrace(testwait.Context(t), trace)
	request, err := newRequest(ctx, http.MethodGet, "http://"+plainHost+"/status", "")
	if err != nil {
		t.Fatal(err)
	}
	answers := sendInBackground(r.client(workerPlaceholder), request)
	testwait.Receive(t, "the forward to reach the service", sent)
	r.grants.activate(rulesOn(boundHost, plainHost))
	testwait.Receive(t, "the watcher to record the policy cut before canceling the forward", ending)
	close(sendHints)
	got := testwait.Receive(t, "the final answer after the service sends hints", answers)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.answer.StatusCode != http.StatusForbidden || got.answer.Header.Get(codeHeader) != codePlainHTTP {
		t.Errorf("the cut forward = %d %s (%s); want 403 %s", got.answer.StatusCode, got.answer.Header.Get(codeHeader), got.body, codePlainHTTP)
	}
	if count := hints.Load(); count != 0 {
		t.Errorf("the command received %d early hints after the policy cut; want none", count)
	}
}

func TestThePolicyCutInterruptsAnEarlyHintWrite(t *testing.T) {
	const plainHost = "plain.example.net"
	writing, writeExpired := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(writeExpired) })
	r := newRig(t, Options{}, func(conn net.Conn) net.Conn {
		return &heldHintConn{Conn: conn, writing: writing, expired: writeExpired, resume: resume}
	})
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Link", "</style.css>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		select {
		case <-request.Context().Done():
		case <-t.Context().Done():
		}
	}))
	t.Cleanup(service.Close)
	t.Cleanup(resume)
	r.addresses[plainHost] = []netip.Addr{netip.MustParseAddr("93.184.216.61")}
	r.dialTo[net.JoinHostPort(plainHost, "80")] = service.Listener.Addr().String()

	answer := r.callInBackground(r.client(workerPlaceholder), http.MethodGet, "http://"+plainHost+"/status", "")
	testwait.Receive(t, "the allowed hint to reach the downstream socket's blocked write", writing)
	r.grants.activate(rulesOn(boundHost, plainHost))
	if _, expired := testwait.Within(writeExpired, 3*time.Second); !expired {
		t.Error("the policy cut set no write deadline while an early hint was blocked")
		return
	}
	if got := testwait.Receive(t, "the command to lose the blocked connection", answer); got.err == nil {
		t.Errorf("the command received status %d (%s); want its blocked connection to close", got.answer.StatusCode, got.body)
	}
}

type heldHintConn struct {
	net.Conn
	writing chan<- struct{}
	expired <-chan struct{}
	resume  func()
}

func (c *heldHintConn) Write(data []byte) (int, error) {
	if bytes.HasPrefix(data, []byte("HTTP/1.1 103 ")) {
		close(c.writing)
		<-c.expired
	}
	return c.Conn.Write(data)
}

func (c *heldHintConn) SetWriteDeadline(when time.Time) error {
	err := c.Conn.SetWriteDeadline(when)
	if err == nil && when.Equal(pastDeadline) {
		c.resume()
	}
	return err
}

// TestATunnelThePolicyOvertakesIsReadWhereTheNewPolicyBindsItsHost: a CONNECT to a host the policy
// does not bind, overtaken while the host is dialled by a policy that binds it. The command gets no
// tunnel: the proxy opens the TLS itself.
func TestATunnelThePolicyOvertakesIsReadWhereTheNewPolicyBindsItsHost(t *testing.T) {
	r := newRig(t, Options{})
	r.atItsDial(func() { r.grants.activate(rulesOn(boundHost, tunnelHost)) })
	client := tls.Client(connectedTo(t, r, tunnelHost), &tls.Config{ServerName: tunnelHost, RootCAs: r.trust})
	if err := client.Handshake(); err != nil {
		t.Fatalf("the handshake on the overtaken CONNECT: %v", err)
	}
	if err := client.ConnectionState().PeerCertificates[0].CheckSignatureFrom(r.authority.Certificate()); err != nil {
		t.Error("the overtaken CONNECT was tunnelled to a host the policy at the head binds; want it read by the proxy")
	}
}

// TestATokenExchangeThePolicyOvertakesIsMadeOnceUnderTheNewOne: the exchange the broker makes with a
// name's real federated token is a send of its own. Overtaken while its endpoint is dialled, it is
// decided again: made once where the new policy admits it, and not at all where it does not.
func TestATokenExchangeThePolicyOvertakesIsMadeOnceUnderTheNewOne(t *testing.T) {
	for _, row := range []struct {
		name            string
		next            proxyrules.Rules
		status, answers int
	}{
		{"the next policy admits it", azureRules(), http.StatusOK, 1},
		{"the next policy refuses it", rulesOn(keptHost), http.StatusForbidden, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, stand := newAzureRig(t, Options{})
			r.atItsDial(func() { r.grants.activate(row.next) })
			answer, body := tokenRequest(t, r, r.client(azureFederatedPlaceholder), azureFederatedPlaceholder)
			if answer.StatusCode != row.status {
				t.Errorf("the overtaken exchange = %d (%s); want %d", answer.StatusCode, body, row.status)
			}
			if made := stand.Exchanges(); len(made) != row.answers {
				t.Errorf("the endpoint was sent %d exchanges; want %d", len(made), row.answers)
			}
		})
	}
}

// TestAnOwnerLookupThePolicyOvertakesIsAskedOnce: the lookup the proxy sends GitHub before it can
// decide a call carries a token of the grant. Overtaken while GitHub is dialled, it is not sent, and
// the call decided again asks each installation once.
func TestAnOwnerLookupThePolicyOvertakesIsAskedOnce(t *testing.T) {
	rr := newRoutedRig(t, routedStand(), appGrant(routedApp, "acme", "beta"))
	rr.atItsDial(func() { rr.grants.activate(rr.grants.AirlockRules()) })
	answer, body := rr.call(http.MethodPost, "/graphql", enqueueByID("PR_kwDOcT-zys4AAAAB"), rr.holder(routedApp, "acme"))
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the enqueue answered %d %s; want 200", answer.StatusCode, body)
	}
	calls := rr.standCalls(0)
	lookups := 0
	for _, call := range calls {
		if strings.HasPrefix(call.Path, "/repositories/") {
			lookups++
		}
	}
	if len(calls) != 3 || lookups != 2 {
		t.Errorf("GitHub was sent %+v; want one lookup for each installation and the enqueue", calls)
	}
	if logged := rr.logs.ownerLookups(); len(logged) != 2 {
		t.Errorf("the proxy logged %d lookups; want the two GitHub answered", len(logged))
	}
}

// TestTheHoldIsAskedOnlyUnderAPolicyThatChecksProjects: the gate is there while either policy a
// process can serve checks projects, and a request of one that checks none asks Dispatch about
// nobody. The control is TestAHoldCheckPastItsBoundWritesItsError, the same grant and gate under a
// policy that checks them.
func TestTheHoldIsAskedOnlyUnderAPolicyThatChecksProjects(t *testing.T) {
	gate, keeper := stalledHold(t)
	r := newRig(t, Options{Hold: gate})
	r.grants.checksNoProjects = true
	r.grants.setConnection(workerPlaceholder, heldConnection())
	answer, body := r.get(r.client(workerPlaceholder), "https://"+boundHost+"/v1/things", "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Errorf("the call = %d %q; want 200", answer.StatusCode, body)
	}
	select {
	case <-keeper.stalled:
		t.Error("the proxy asked whether the person is held under a policy that checks no project")
	default:
	}
}
