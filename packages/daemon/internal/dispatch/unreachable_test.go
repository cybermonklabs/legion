package dispatch

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// transportFailure's five shapes, each reproduced against a real server rather than a synthetic
// error: a certificate the client does not trust, a TLS alert (fault.TLSAlert reads one on the
// handshake or on a later record alike; this row's ends the handshake), an https:// URL pointed
// at a plain-HTTP port, and an https:// URL pointed at a port that answers in neither TLS nor
// HTTP/1.x all stay loud refusals no wait fixes, each one classified by fault.DispatchTransport; a dial the
// network refuses is wrapped as a TransientError, exactly what a real outage produces, so
// Unreachable rides it out and fault.DispatchTransport does not classify it as permanent. dispatchBase's scheme check
// (internal/config) catches a scheme that is not http or https at load time, but not a correct
// https:// whose port does not serve TLS, which only a real connection attempt reveals.
func TestTransportFailureClassifiesEachRealServerShape(t *testing.T) {
	for _, testCase := range []struct {
		name          string
		client        func(t *testing.T) *HTTPClient
		wantTransient bool
	}{
		{
			name: "a certificate the client does not trust",
			client: func(t *testing.T) *HTTPClient {
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
					w.Write([]byte("[]"))
				}))
				t.Cleanup(server.Close)
				// The default client trusts no certificate the test server minted for itself.
				return New(server.URL, BearerTransport("test-token", nil))
			},
			wantTransient: false,
		},
		{
			name: "a TLS alert: a front door that demands a client certificate the client does not hold",
			client: func(t *testing.T) *HTTPClient {
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
				}))
				server.Config.ErrorLog = log.New(io.Discard, "", 0)
				// Pinned to TLS 1.2, where the server's alert ends the handshake itself; at TLS 1.3
				// the server decides once the client's handshake is done, and the client meets the
				// alert at whichever write or read reaches it first.
				server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MaxVersion: tls.VersionTLS12}
				server.StartTLS()
				t.Cleanup(server.Close)
				// The client trusts the server's certificate, so the alert is all that fails.
				return New(server.URL, BearerTransport("test-token", server.Client().Transport))
			},
			wantTransient: false,
		},
		{
			name: "an https:// URL pointed at a plain-HTTP port",
			client: func(t *testing.T) *HTTPClient {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK)
				}))
				t.Cleanup(server.Close)
				return New("https://"+strings.TrimPrefix(server.URL, "http://"), BearerTransport("test-token", nil))
			},
			wantTransient: false,
		},
		{
			// net/http turns the client's tls.RecordHeaderError into http.ErrSchemeMismatch only
			// where the answer starts "HTTP/" (net/http/client.go). A port that answers in neither
			// TLS nor HTTP/1.x, such as an SSH server, leaves the record error itself, and no wait
			// fixes that either. Python's http.server, which answers the TLS client hello as an
			// HTTP/0.9 request with no status line, gave the real `legion start` the same error:
			// "tls: first record does not look like a TLS handshake".
			name: "an https:// URL pointed at a port that answers in neither TLS nor HTTP/1.x",
			client: func(t *testing.T) *HTTPClient {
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
						go func() {
							defer conn.Close()
							if _, err := conn.Write([]byte("SSH-2.0-OpenSSH_9.6\r\n")); err == nil {
								_, _ = io.Copy(io.Discard, conn)
							}
						}()
					}
				}()
				return New("https://"+listener.Addr().String(), BearerTransport("test-token", nil))
			},
			wantTransient: false,
		},
		{
			name: "a dial the network refuses",
			client: func(t *testing.T) *HTTPClient {
				return New("http://"+testport.Refused(t), BearerTransport("test-token", nil))
			},
			wantTransient: true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			client := testCase.client(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := client.ListIssues(ctx, "ACME", nil)
			if err == nil {
				t.Fatal("ListIssues must fail")
			}
			var transient *TransientError
			if got := errors.As(err, &transient); got != testCase.wantTransient {
				t.Fatalf("errors.As(err, &TransientError{}) = %t, want %t (err: %v)", got, testCase.wantTransient, err)
			}
			if got := Unreachable(err); got != testCase.wantTransient {
				t.Fatalf("Unreachable(%v) = %t, want %t", err, got, testCase.wantTransient)
			}
			if got := fault.Dispatch(fault.DispatchTransport, err).Class == fault.Permanent; got == testCase.wantTransient {
				t.Fatalf("permanent transport refusal of %v = %t, want %t", err, got, !testCase.wantTransient)
			}
		})
	}
}
