package cipher

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// loginRoute is the token login's path, which every cause below names, since do wraps a failed
// call as "broker <method> <path>: …".
const loginRoute = "/v1/launcher-credentials/token"

// listening accepts every connection and hands it to serve, which decides what a peer that took
// the connection then does with it. It answers its address.
func listening(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return listener.Addr().String()
}

// quietTLSServer is an httptest server over TLS whose handshake failures go nowhere: a row drives
// one on purpose, and the default server writes each to the test's own output. Each function in
// with changes the server's TLS settings before it starts.
func quietTLSServer(t *testing.T, with ...func(*tls.Config)) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{}
	for _, set := range with {
		set(server.TLS)
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

// nameServer is a DNS server of the test's own, so a row drives Go's real resolver through a real
// exchange rather than planting a *net.DNSError. It answers every question with rcode, echoing
// the question and carrying no record, which is all the resolver reads to tell "no such host"
// (RCODE 3, NXDOMAIN) from "server misbehaving" (RCODE 2, SERVFAIL).
//
// Every question goes here and none to the machine's own nameservers: the resolver's Dial drops
// the address it was handed and dials this server instead. That address is still one this
// machine's resolv.conf names, and the resolver puts it into the error it returns, so no row
// reads that error whole. Which nameserver a run names, and how many the resolver walks before
// it gives up, are the machine's to decide and not this test's: SERVFAIL sends Go on to the next
// nameserver where NXDOMAIN does not, so on a machine whose resolv.conf names two, this server
// answers both of a row's questions and the error names whichever the resolver asked with last.
//
// It answers over TCP as well as UDP, because a resolv.conf carrying `options use-vc` asks every
// question over TCP, and a port that only reads packets would refuse those rows their exchange.
//
// What a row does read is that this server answered at all, which is what makes the failure the
// row reads this exchange's and not the network's. That is also what a machine whose
// /etc/nsswitch.conf resolves host names out of /etc/hosts alone trips: such a run reaches no
// nameserver at all, and the row says so rather than reading a name the machine resolved.
func nameServer(t *testing.T, rcode byte) *net.Resolver {
	t.Helper()
	var answered atomic.Int64
	answerTo := func(question []byte) []byte {
		answer := make([]byte, len(question))
		copy(answer, question)
		answer[2] = 0x81                  // an answer to a question that asked for recursion
		answer[3] = 0x80 | (rcode & 0x0f) // recursion available, and this server's verdict
		clear(answer[6:12])               // no answer, authority or additional record
		answered.Add(1)
		return answer
	}
	packets, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for DNS questions over UDP: %v", err)
	}
	t.Cleanup(func() { packets.Close() })
	stream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for DNS questions over TCP: %v", err)
	}
	t.Cleanup(func() { stream.Close() })
	t.Cleanup(func() {
		if answered.Load() == 0 {
			t.Error("this row's own nameserver answered no question, so its failure is not the one it drove")
		}
	})
	go func() {
		question := make([]byte, 512)
		for {
			n, from, err := packets.ReadFrom(question)
			if err != nil {
				return
			}
			if n < 12 {
				continue
			}
			packets.WriteTo(answerTo(question[:n]), from)
		}
	}()
	go func() {
		for {
			conn, err := stream.Accept()
			if err != nil {
				return
			}
			// Over TCP each message is its own length in two bytes, then the message.
			go func() {
				defer conn.Close()
				for {
					var size [2]byte
					if _, err := io.ReadFull(conn, size[:]); err != nil {
						return
					}
					question := make([]byte, int(size[0])<<8|int(size[1]))
					if _, err := io.ReadFull(conn, question); err != nil || len(question) < 12 {
						return
					}
					if _, err := conn.Write(append(size[:], answerTo(question)...)); err != nil {
						return
					}
				}
			}()
		}
	}()
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			address := packets.LocalAddr().String()
			if strings.HasPrefix(network, "tcp") {
				address = stream.Addr().String()
			}
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
	}
}

// resolvingWith is an HTTP client whose dials resolve through resolver.
func resolvingWith(t *testing.T, resolver *net.Resolver) *http.Client {
	t.Helper()
	transport := &http.Transport{DialContext: (&net.Dialer{Resolver: resolver}).DialContext}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

// failedCall is how a failed call reads once do has wrapped it, which is what the log line
// carries: the route, then net/http's own wrapper naming the whole URL it posted to, then the
// layer that failed.
func failedCall(brokerURL, failure string) string {
	return fmt.Sprintf("broker POST %s: Post %q: %s", loginRoute, brokerURL+loginRoute, failure)
}

// fixed is a value a row knows before the login it drives has run: a cause, or a Retry-After.
func fixed(value string) func() string { return func() string { return value } }

// failedLoginMsg is the message of the one line a failed login logs (Client.retryAfter).
const failedLoginMsg = "agent-secrets: the token login failed; retrying"

// failedLoginLine starts a Client on brokerURL through httpClient, whose first login must fail,
// and answers the one line that login logged, without its timestamp.
func failedLoginLine(t *testing.T, brokerURL string, httpClient *http.Client) string {
	t.Helper()
	logged := &lockedLog{}
	client := &Client{
		URL: brokerURL, HTTP: httpClient, TokenFile: tokenFile(t, "pod-credential-7Hq2Vx"), // a pod token, as a real one, shares no word with the broker's
		Log: slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{ReplaceAttr: withoutTime})),
	}
	ctx, cancel := context.WithCancel(context.Background())
	err := client.Start(ctx)
	cancel() // before the line is read, so the loop cannot write a second line into it
	if err == nil {
		t.Fatal("the login succeeded, want the failure this row drove")
	}
	return strings.TrimSuffix(logged.String(), "\n")
}

// withoutTime drops the timestamp from a log line, so a row can read the line whole.
func withoutTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}

// outageLoginLine starts a Client on a fake clock against a stand-in that answers its first token
// login with outage and every later one 200 with a credential in fakeBroker's shape that lives an
// hour on that clock, and answers the line the failed login logged, without its timestamp.
// wait is the wait the login loop must keep after the 503. Before it answers, it steps the clock
// and requires what the loop does with that wait: no login reaches the stand-in while the clock
// stands short of wait after the 503, the loop's next login reaches it once the clock has reached
// wait, the stand-in's 200 ends the outage, and the client then holds the credential that 200
// issued (LoginStatus) and waits next for its renewal, half its hour on, and for no retry.
func outageLoginLine(t *testing.T, outage keySetAnswer, wait time.Duration) string {
	t.Helper()
	clock := clocktest.New(outageStart)
	// logins is the client's clock at each token login the stand-in took. That clock moves only
	// when this test moves it, so it says where on the clock each login came.
	var mu sync.Mutex
	var logins []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		logins = append(logins, clock.Now())
		first := len(logins) == 1
		mu.Unlock()
		if first {
			outage.write(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"credential_id": "cred-1", "expires_at": clock.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
		})
	}))
	t.Cleanup(server.Close)
	taken := func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(logins)
	}
	logged := &lockedLog{}
	client := &Client{
		URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"),
		Log:   slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{ReplaceAttr: withoutTime})),
		clock: clock,
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := client.Start(ctx); err == nil {
		t.Fatal("the login succeeded, want the outage this row drove")
	}
	// The loop waits on the fake clock, which has not moved, so it has logged nothing yet: this is
	// the failed login's one line.
	line := strings.TrimSuffix(logged.String(), "\n")
	due := outageStart.Add(wait)
	clock.AwaitArmed(t, "the login loop's wait after the 503", 1)
	clock.Advance(wait - time.Nanosecond)
	// The loop is held on a timer of the clock again once it has done what that move let it do:
	// still the one it armed after the 503, or, had the move fired that one, the one it armed
	// after the login the move let through.
	clock.AwaitArmed(t, "the login loop's wait, the clock a nanosecond short of the wait after the 503", 1)
	if got := taken(); len(got) != 1 {
		t.Fatalf("with the client's clock %s after the 503, a nanosecond short of the %s wait, the token login reached the stand-in %d times, at %v on the client's clock; want the failed login alone",
			wait-time.Nanosecond, wait, len(got), got)
	}
	clock.Advance(time.Nanosecond)
	armed := clock.AwaitArmed(t, "the login loop's wait after the login the stand-in answered 200", 1)
	if got := taken(); len(got) != 2 || got[1].Before(due) {
		t.Fatalf("once the client's clock reached the %s wait after the 503, the token login had reached the stand-in at %v on the client's clock; want the failed login at %v, then one at %v or later",
			wait, got, outageStart, due)
	}
	if state := client.LoginStatus(); state.State != "issued" {
		t.Fatalf("after the stand-in answered the login 200, the login is %q (%s), want issued", state.State, state.reason)
	}
	if renew := due.Add(30 * time.Minute); len(armed) != 1 || !armed[0].Equal(renew) {
		t.Fatalf("after the stand-in answered the login 200 at %v, the login loop waits until %v, want only the credential's renewal at %v, half its hour on",
			due, armed, renew)
	}
	return line
}

// TestEachFailedLoginLogsItsClassItsScheduleAndItsCause drives the classes a failed token login
// falls in, each against a real server or a real resolver rather than a planted error, as
// internal/dispatch/unreachable_test.go drives transportFailure's own shapes.
//
// The five long-retry rows of faults on the daemon's own side were a change: a TLS handshake that
// fails, a TLS alert the far side sent or the daemon sent itself, and a name that does not resolve
// are faults on the daemon's own side, which asking again in seconds only repeats, so they wait
// the schedule a refusal waits instead of the pod renewer's. The 408 and the 429 are the latest
// change: like a 5xx they are an outage, a broker that could not take the login now, so they wait
// the short schedule, where they waited a refusal's. The other short-retry rows — a refused
// connection, a connection reset after it was accepted, a timeout, a DNS failure that is not "not
// found", and a 5xx — and the 403 refusal on the long schedule are the behaviour this client
// already had, and are coverage of it rather than proof of a change.
//
// Each row reads the whole log the login wrote, not a line of it: one failed login is one line,
// and a second line per failure would be a regression an operator sees.
func TestEachFailedLoginLogsItsClassItsScheduleAndItsCause(t *testing.T) {
	const (
		shortWait = 5 * time.Second
		longWait  = time.Hour
	)
	// Both waits outlast a row, so the loop's next attempt never writes a second line.
	withUnansweredRetry(t, shortWait, shortWait)
	withLoginRetry(t, longWait, longWait)
	for _, row := range []struct {
		name     string
		class    string
		schedule string
		// rig answers the broker's URL, the client to reach it with, and the whole cause the log
		// line must carry, read once the login has failed.
		rig func(t *testing.T) (brokerURL string, client *http.Client, cause func() string)
		// causeHas replaces cause for the rows that cannot know their cause in full. Every one of
		// its parts must be in the cause the line carries.
		causeHas []string
	}{
		{
			name:     "a TLS certificate that does not verify",
			class:    "daemon-side-fault",
			schedule: "long",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// Nothing trusts the certificate httptest mints for itself, as the daemon trusts
				// nothing of a front door whose certificate it was never given.
				server := quietTLSServer(t)
				return server.URL, &http.Client{}, fixed(failedCall(server.URL,
					"tls: failed to verify certificate: x509: certificate signed by unknown authority"))
			},
		},
		{
			name:     "a TLS alert",
			class:    "daemon-side-fault",
			schedule: "long",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// A front door that asks for a client certificate the daemon does not hold: the
				// server ends the handshake with its alert, which Go's own server sends as
				// handshake_failure. The exchange is pinned to TLS 1.2, where that alert ends the
				// handshake itself; at TLS 1.3 the server decides after the client's handshake is
				// done, so the client would meet the alert at whichever write or read reaches it
				// first.
				server := quietTLSServer(t, func(c *tls.Config) {
					c.ClientAuth, c.MaxVersion = tls.RequireAnyClientCert, tls.VersionTLS12
				})
				return server.URL, server.Client(), fixed(failedCall(server.URL, "remote error: tls: handshake failure"))
			},
		},
		{
			name:     "a TLS alert the daemon sends itself",
			class:    "daemon-side-fault",
			schedule: "long",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// A front door whose first TLS record holds a handshake message of a type no
				// version of TLS defines (255, of length 0): the client answers it with an
				// unexpected_message alert of its own, which no wait fixes any more than the far
				// side's.
				address := listening(t, func(conn net.Conn) {
					defer conn.Close()
					if _, err := conn.Write([]byte{22, 3, 3, 0, 4, 255, 0, 0, 0}); err == nil {
						_, _ = io.Copy(io.Discard, conn)
					}
				})
				brokerURL := "https://" + address
				return brokerURL, &http.Client{}, fixed(failedCall(brokerURL, "local error: tls: unexpected message"))
			},
		},
		{
			name:     "an answer that is not TLS",
			class:    "daemon-side-fault",
			schedule: "long",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// An https:// broker URL pointed at a port that serves plain HTTP, which only a
				// real connection reveals: readAgentSecrets (internal/config) refuses a scheme
				// that is not https, or http to a loopback host, and cannot see this.
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
				t.Cleanup(server.Close)
				brokerURL := "https://" + strings.TrimPrefix(server.URL, "http://")
				return brokerURL, &http.Client{}, fixed(failedCall(brokerURL,
					"http: server gave HTTP response to HTTPS client"))
			},
		},
		{
			name:     "a name that does not resolve",
			class:    "daemon-side-fault",
			schedule: "long",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				const brokerURL = "https://broker.invalid"
				return brokerURL, resolvingWith(t, nameServer(t, 3)), nil
			},
			causeHas: []string{
				failedCall("https://broker.invalid", "dial tcp: lookup broker.invalid on "),
				": no such host",
			},
		},
		{
			name:     "a refused connection",
			class:    "broker-unavailable",
			schedule: "short",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				address := testport.Refused(t)
				brokerURL := "http://" + address
				return brokerURL, &http.Client{}, fixed(failedCall(brokerURL,
					"dial tcp "+address+": connect: connection refused"))
			},
		},
		{
			name:     "a connection reset after it was accepted",
			class:    "broker-unavailable",
			schedule: "short",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// The request goes in and the peer then resets the connection, as a broker whose
				// process dies mid-exchange does. The cause names the connection's own two
				// addresses, one of them the ephemeral port this client dialed from, so the row
				// reads the layer and not the whole line.
				address := listening(t, func(conn net.Conn) {
					defer conn.Close()
					if _, err := conn.Read(make([]byte, 1)); err != nil {
						return
					}
					if tcp, ok := conn.(*net.TCPConn); ok {
						tcp.SetLinger(0) // close with a reset, not with a FIN
					}
				})
				return "http://" + address, &http.Client{}, nil
			},
			causeHas: []string{"read: connection reset by peer"},
		},
		{
			name:     "a timeout",
			class:    "broker-unavailable",
			schedule: "short",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// A front door that takes the connection and never answers, which a pod whose
				// node is gone leaves behind.
				done := t.Context().Done()
				address := listening(t, func(conn net.Conn) {
					<-done
					conn.Close()
				})
				brokerURL := "http://" + address
				return brokerURL, &http.Client{Timeout: 200 * time.Millisecond}, fixed(failedCall(brokerURL,
					"context deadline exceeded (Client.Timeout exceeded while awaiting headers)"))
			},
		},
		{
			name:     `a DNS failure that is not "not found"`,
			class:    "broker-unavailable",
			schedule: "short",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				const brokerURL = "https://broker.invalid"
				return brokerURL, resolvingWith(t, nameServer(t, 2)), nil
			},
			causeHas: []string{
				failedCall("https://broker.invalid", "dial tcp: lookup broker.invalid on "),
				": server misbehaving",
			},
		},
		{
			name:     "a 5xx",
			class:    "broker-unavailable",
			schedule: "short",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// The broker answering a token login 500, as it does while its database is away.
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"code":"INTERNAL","error":"token login failed"}`)
				}))
				t.Cleanup(server.Close)
				return server.URL, server.Client(), fixed("broker answered 500 INTERNAL: token login failed")
			},
		},
		{
			name:     "a 408",
			class:    "broker-unavailable",
			schedule: "short",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// A front door that did not take the login in time, with a page of its own.
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusRequestTimeout)
					fmt.Fprint(w, "request timed out")
				}))
				t.Cleanup(server.Close)
				return server.URL, server.Client(), fixed("broker answered 408 UNKNOWN: request timed out")
			},
		},
		{
			name:     "a 429",
			class:    "broker-unavailable",
			schedule: "short",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusTooManyRequests)
					fmt.Fprint(w, `{"code":"RATE_LIMITED","error":"too many token logins"}`)
				}))
				t.Cleanup(server.Close)
				return server.URL, server.Client(), fixed("broker answered 429 RATE_LIMITED: too many token logins")
			},
		},
		{
			name:     "a 403",
			class:    "broker-refusal",
			schedule: "long",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
				// The broker refusing the token, as it refuses a ServiceAccount no entry lists.
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, `{"code":"TOKEN_REFUSED","error":"no entry lists this account"}`)
				}))
				t.Cleanup(server.Close)
				return server.URL, server.Client(), fixed("broker answered 403 TOKEN_REFUSED: no entry lists this account")
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			brokerURL, httpClient, cause := row.rig(t)
			got := failedLoginLine(t, brokerURL, httpClient)
			t.Logf("the line: %s", got)
			wait := longWait
			if row.schedule == "short" {
				wait = shortWait
			}
			head := fmt.Sprintf("level=ERROR msg=%q class=%s schedule=%s retry_in=%s error=",
				failedLoginMsg, row.class, row.schedule, wait)
			if !strings.HasPrefix(got, head) {
				t.Fatalf("the line\n\t%s\nwants the head\n\t%s", got, head)
			}
			gotCause, err := strconv.Unquote(strings.TrimPrefix(got, head))
			if err != nil {
				t.Fatalf("the line\n\t%s\ncarries an error the handler did not quote: %v", got, err)
			}
			if len(row.causeHas) > 0 {
				for _, part := range row.causeHas {
					if !strings.Contains(gotCause, part) {
						t.Fatalf("the cause\n\t%s\nwants a part naming %q", gotCause, part)
					}
				}
				return
			}
			if want := cause(); gotCause != want {
				t.Fatalf("the cause\n\t%s\nwant\n\t%s", gotCause, want)
			}
		})
	}
}

// TestALoginTheBrokerRateLimitedWaitsItsRetryAfter pins the wait after a token login answered 429
// or 503: the short schedule's step, or the Retry-After the answer names where it asks longer, in
// seconds or as an HTTP date, though never longer than the long schedule's most for a 429 and a
// minute for a 503. The broker's token login route answers a 429 with the wait its buckets refill
// in (by default 30 s per source address, a minute per account), and a login sent before then is
// refused again; one the account's bucket refuses has spent a request of its address's bucket and
// a token verification first. It answers a 503 with the spacing of its reads of the key set of the
// token's issuer when it could not read that set, and a login sent before then is answered the
// same; each 503 row replays the broker's own answer (keySetOutage) asking the row's wait. The
// rows of a 429 asking 30 s, a date 45 s ahead, a day and a number past int64 were a change: before
// it, a 429 waited the short step whatever it asked. The rows of a 503 are the latest change: the
// row asking 30 s waited the step until it, because only a 429's Retry-After was read, which is the
// behaviour the change replaces, a login sent again within the broker's wait; it now waits the
// 30 s, the row asking 90 s waits a minute, the most a 503's Retry-After is read as, and the row
// asking 1 s waits the step, which is longer. The other rows wait the step, as they did: a 429
// asking less than the step, naming no Retry-After, a date already past, a negative number or no
// wait at all.
//
// Each 503 row then follows the login loop on the client's clock, a fake (outageLoginLine): no
// login reaches the stand-in while that clock stands a nanosecond short of the row's wait after
// the 503, the loop's next login reaches it once the clock has reached the wait, the stand-in
// answers that login 200, and the client then holds the credential the 200 issued and waits for
// its renewal, not for a retry. The login route's gate (awaitRoute) also holds a login until the
// 503's Retry-After has passed, so these steps prove the loop's wait and that gate together; the
// line alone names the loop's wait.
func TestALoginTheBrokerRateLimitedWaitsItsRetryAfter(t *testing.T) {
	const step = 2 * time.Second
	withUnansweredRetry(t, step, 10*time.Second)
	withLoginRetry(t, 30*time.Second, 5*time.Minute)
	outage := keySetOutage(t)
	for _, row := range []struct {
		name   string
		status int
		// retryAfter is the Retry-After the answer carries, read as it is written; "" carries none.
		retryAfter func() string
		// least and most bound the wait the login's log line names.
		least, most time.Duration
	}{
		{"a 429 asking 30 s", http.StatusTooManyRequests, fixed("30"), 30 * time.Second, 30 * time.Second},
		{"a 429 asking until a date 45 s ahead", http.StatusTooManyRequests, func() string {
			// An HTTP date names whole seconds, so the wait is a little under 45 s.
			return time.Now().Add(45 * time.Second).UTC().Format(http.TimeFormat)
		}, 40 * time.Second, 45 * time.Second},
		{"a 429 asking a day waits the long schedule's most", http.StatusTooManyRequests, fixed("86400"), 5 * time.Minute, 5 * time.Minute},
		{"a 429 asking a number past int64 waits the long schedule's most", http.StatusTooManyRequests, fixed("99999999999999999999999"), 5 * time.Minute, 5 * time.Minute},
		{"a 429 asking 1 s", http.StatusTooManyRequests, fixed("1"), step, step},
		{"a 429 naming no Retry-After", http.StatusTooManyRequests, fixed(""), step, step},
		{"a 429 naming a date already past", http.StatusTooManyRequests, fixed("Mon, 02 Jan 2006 15:04:05 GMT"), step, step},
		{"a 429 naming a negative number", http.StatusTooManyRequests, fixed("-30"), step, step},
		{"a 429 naming no wait", http.StatusTooManyRequests, fixed("soon"), step, step},
		{"a 503 asking 30 s", http.StatusServiceUnavailable, fixed("30"), 30 * time.Second, 30 * time.Second},
		{"a 503 asking 90 s", http.StatusServiceUnavailable, fixed("90"), time.Minute, time.Minute},
		{"a 503 asking 1 s", http.StatusServiceUnavailable, fixed("1"), step, step},
	} {
		t.Run(row.name, func(t *testing.T) {
			var sent atomic.Value
			var got string
			if row.status == http.StatusServiceUnavailable {
				value := row.retryAfter()
				sent.Store(value)
				got = outageLoginLine(t, outage.asking(value), row.least)
			} else {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					value := row.retryAfter()
					sent.Store(value)
					if value != "" {
						w.Header().Set("Retry-After", value)
					}
					w.WriteHeader(row.status)
					fmt.Fprint(w, `{"code":"RATE_LIMITED","error":"too many token logins"}`)
				}))
				t.Cleanup(server.Close)
				got = failedLoginLine(t, server.URL, server.Client())
			}
			head := fmt.Sprintf("level=ERROR msg=%q class=broker-unavailable schedule=short retry_in=", failedLoginMsg)
			rest, headed := strings.CutPrefix(got, head)
			waited, _, named := strings.Cut(rest, " error=")
			if !headed || !named {
				t.Fatalf("the line\n\t%s\nwants the head\n\t%s<wait> error=", got, head)
			}
			wait, err := time.ParseDuration(waited)
			if err != nil || wait < row.least || wait > row.most {
				t.Fatalf("a login answered %d with Retry-After %q waits %s before the next (%v), want %s to %s",
					row.status, sent.Load(), waited, err, row.least, row.most)
			}
		})
	}
}
