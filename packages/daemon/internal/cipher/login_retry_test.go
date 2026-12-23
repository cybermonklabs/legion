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

const loginRoute = "/v1/launcher-credentials/token"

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

func nameServer(t *testing.T, rcode byte) *net.Resolver {
	t.Helper()
	var answered atomic.Int64
	answerTo := func(question []byte) []byte {
		answer := make([]byte, len(question))
		copy(answer, question)
		answer[2] = 0x81
		answer[3] = 0x80 | (rcode & 0x0f)
		clear(answer[6:12])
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

func resolvingWith(t *testing.T, resolver *net.Resolver) *http.Client {
	t.Helper()
	transport := &http.Transport{DialContext: (&net.Dialer{Resolver: resolver}).DialContext}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func failedCall(brokerURL, failure string) string {
	return fmt.Sprintf("broker POST %s: Post %q: %s", loginRoute, brokerURL+loginRoute, failure)
}

func fixed(value string) func() string { return func() string { return value } }

const failedLoginMsg = "agent-secrets: the token login failed; retrying"

func failedLoginLine(t *testing.T, brokerURL string, httpClient *http.Client) string {
	t.Helper()
	logged := &lockedLog{}
	client := &Client{
		URL: brokerURL, HTTP: httpClient, TokenFile: tokenFile(t, "token"),
		Log: slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{ReplaceAttr: withoutTime})),
	}
	ctx, cancel := context.WithCancel(context.Background())
	err := client.Start(ctx)
	cancel()
	if err == nil {
		t.Fatal("the login succeeded, want the failure this row drove")
	}
	return strings.TrimSuffix(logged.String(), "\n")
}

func withoutTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}

func outageLoginLine(t *testing.T, outage keySetAnswer, wait time.Duration) string {
	t.Helper()
	clock := clocktest.New(outageStart)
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
	line := strings.TrimSuffix(logged.String(), "\n")
	due := outageStart.Add(wait)
	clock.AwaitArmed(t, "the login loop's wait after the 503", 1)
	clock.Advance(wait - time.Nanosecond)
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
	withUnansweredRetry(t, shortWait, shortWait)
	withLoginRetry(t, longWait, longWait)
	for _, row := range []struct {
		name     string
		class    string
		schedule string
		rig      func(t *testing.T) (brokerURL string, client *http.Client, cause func() string)
		causeHas []string
	}{
		{
			name:     "a TLS certificate that does not verify",
			class:    "daemon-side-fault",
			schedule: "long",
			rig: func(t *testing.T) (string, *http.Client, func() string) {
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
				address := listening(t, func(conn net.Conn) {
					defer conn.Close()
					if _, err := conn.Read(make([]byte, 1)); err != nil {
						return
					}
					if tcp, ok := conn.(*net.TCPConn); ok {
						tcp.SetLinger(0)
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
		name        string
		status      int
		retryAfter  func() string
		least, most time.Duration
	}{
		{"a 429 asking 30 s", http.StatusTooManyRequests, fixed("30"), 30 * time.Second, 30 * time.Second},
		{"a 429 asking until a date 45 s ahead", http.StatusTooManyRequests, func() string {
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
