package sessionproxy

import (
	"fmt"
	"net"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// TestMain is the sessionproxy package's one, and it governs every test in the package's binary:
// it keeps the Go probe of a TLS handshake timeout's record off the network
// (TestTheSessionProxysIAMCredentialsCallRecordsATLSHandshakeTimeout). On a timeout the record
// GETs https://<host>/ itself, on a transport of its own whose Proxy is http.ProxyFromEnvironment
// (tlstimeout's probeGo), so for the IAM Credentials call it would GET the real
// https://iamcredentials.googleapis.com/. So before any test runs, HTTPS_PROXY and https_proxy
// name a proxy of the binary's own, at a loopback address of its own (testnats.ListenLoopback),
// that closes each connection it takes at once, and NO_PROXY and no_proxy, which a pod sets, are
// unset, so no entry of theirs sends the probe around that proxy. It is here and not in a test
// because http.ProxyFromEnvironment reads the environment once in a process, at its first call, so
// a test's t.Setenv comes too late; and as a TestMain has no *testing.T, it sets them with
// os.Setenv and os.Unsetenv (fixtureenv.Unset says why). http.ProxyFromEnvironment never proxies a
// request to localhost or a loopback address, so the package's local fakes, each at a loopback
// address, are reached directly as before.
func TestMain(m *testing.M) { os.Exit(runBehindAClosingProxy(m)) }

func runBehindAClosingProxy(m *testing.M) int {
	proxy, err := testnats.ListenLoopback()
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen for the proxy that keeps the tests off the network:", err)
		return 1
	}
	defer proxy.Close()
	go closeEach(proxy)
	for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
		if err := os.Setenv(name, "http://"+proxy.Addr().String()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return m.Run()
}

// closeEach closes each connection listener takes, at once, until the listener is closed.
func closeEach(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
	}
}
