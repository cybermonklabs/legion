//go:build !gcplive

package gcp_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"
)

// TestMain is the gcp package's one: it runs every test in the package's binary behind a proxy
// that closes each connection it takes (tlstimeouttest.RunBehindAClosingProxy), so the record's
// Go probe of TestTheUserinfoReadRecordsATLSHandshakeTimeout never GETs the real
// https://www.googleapis.com/. It is out of the gcplive build, as that test is: the live tests
// reach the real Secret Manager and Google's token endpoints through http.ProxyFromEnvironment,
// and that proxy would close their connections.
func TestMain(m *testing.M) { os.Exit(tlstimeouttest.RunBehindAClosingProxy(m)) }
