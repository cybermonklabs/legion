package sessionproxy

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"
)

// TestMain is the sessionproxy package's one: it runs every test in the package's binary behind a
// proxy that closes each connection it takes (tlstimeouttest.RunBehindAClosingProxy), so the
// record's Go probe of TestTheSessionProxysIAMCredentialsCallRecordsATLSHandshakeTimeout never
// GETs the real https://iamcredentials.googleapis.com/.
func TestMain(m *testing.M) { os.Exit(tlstimeouttest.RunBehindAClosingProxy(m)) }
