// packages/envoy/cmd/cipher/client.go
//
// agent-secrets's broker client is internal/cipherclient/session's, the one Go client of the
// broker's session routes: newClient builds it on the HTTP client every agent-secrets call goes
// out on.
package main

import (
	"net/http"
	"os"
	"os/exec"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipherclient/session"
	"github.com/sjawhar/envoy/tlstimeout"
)

// newClient is the broker client every agent-secrets call goes out on, renewals among them. Its
// whole-call timeout is leasetime.RenewClientTimeout, the same figure the broker's lease bound
// charges a renewal an outage black-holes: a connection a front door accepts with nothing
// behind it costs this renewer the whole of it. The client refuses redirects (session.NewClient).
//
// Its transport is http.DefaultTransport with a record of each TLS handshake timeout it meets
// (tlstimeout.Transport, tlsTimeouts), which hands the call the transport's own error, so the call
// fails as it would without it.
func newClient(baseURL cipheraddr.Address) *session.Client {
	return session.NewClient(baseURL, &http.Client{
		Timeout:   leasetime.RenewClientTimeout,
		Transport: tlstimeout.Transport(http.DefaultTransport, tlsTimeouts),
	})
}

// tlsTimeouts is the record agent-secrets writes to its standard error when a call of one of its
// clients meets `net/http: TLS handshake timeout` (tlstimeout.Recorder.Record): the broker client
// (newClient); every client internal/cipherclient.HTTPClient makes once main has set it
// (recordTLSTimeouts): each trade, the sign-in issuer's calls, the pool identity's Google token
// exchange, the GitHub Actions token endpoint and the external-account exchange; the Google
// userinfo read of `--owner me`, on that same transport (internal/cipher/secretstore/gcp's
// userinfo); and the result grant's trade (cmdResultGrant). The line names the host the call went
// to, the phases of a fresh Go handshake and a curl handshake to it, this process's CPU and the
// cgroup's, at most once a minute. Its curl starts as cmd.Start starts it (startTLSTimeoutCurl). A
// test replaces it.
var tlsTimeouts = &tlstimeout.Recorder{Client: "agent-secrets", Stderr: os.Stderr, Start: startTLSTimeoutCurl}

// startTLSTimeoutCurl is the start of the record's curl (tlstimeout.Recorder.Start): cmd.Start,
// with nothing to do once the wait is over, since agent-secrets reaps no child it did not start.
func startTLSTimeoutCurl(cmd *exec.Cmd) (func(), error) { return func() {}, cmd.Start() }
