package sessionproxy

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

// TestMain is the sessionproxy package's one: it runs every test in the package's binary behind a
// proxy that closes each connection it takes (tlstimeouttest.RunBehindAClosingProxy), so the
// record's Go probe of TestTheSessionProxysIAMCredentialsCallRecordsATLSHandshakeTimeout never
// GETs the real https://iamcredentials.googleapis.com/.
func TestMain(m *testing.M) {
	if os.Getenv("LEGION_SESSIONPROXY_LIVE") == "1" {
		flag.Parse()
		// Only the explicitly selected live driver may bypass the unit tests'
		// closing proxy. Setting the opt-in on an ordinary package run refuses it.
		if flag.Lookup("test.run").Value.String() != "^TestSessionProxyLive$" {
			fmt.Fprintln(os.Stderr, "LEGION_SESSIONPROXY_LIVE=1 requires -test.run=^TestSessionProxyLive$")
			os.Exit(2)
		}
		os.Exit(m.Run())
	}
	os.Exit(tlstimeouttest.RunBehindAClosingProxy(m))
}
