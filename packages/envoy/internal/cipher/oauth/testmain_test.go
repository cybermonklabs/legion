package oauth_test

import (
	"flag"
	"net/http"
	"os"
	"strconv"
	"testing"
)

// oauthTestParallelism is how many of this package's tests run at once when the command line names
// no -parallel. Each parallel test has a database of its own on the broker's test server and a
// pool of pgx's default size on it (storetest.URL), so go test's default of GOMAXPROCS could open
// more connections than the server allows on a dev box. Four is the runner's core count, the one
// the package's times were measured at (docs/testing/a-test-in-the-brokers-oauth-package-runs-beside-the-others.md).
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const oauthTestParallelism = 4

func TestMain(m *testing.M) {
	// A test server's Close leaves alone the connections of every request this process sends on
	// http.DefaultTransport (sharedTransport).
	http.DefaultTransport = sharedTransport{http.DefaultTransport}
	if err := flag.Set("test.parallel", strconv.Itoa(oauthTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(m.Run())
}

// sharedTransport delegates RoundTrip without exposing CloseIdleConnections. httptest.Server.Close
// closes the idle connections of http.DefaultTransport only if it has that method, so closing
// one test's server cannot interrupt another test's request on the default transport.
//
// These tests use http.DefaultClient in provider_test.go (post and the DPoP skew test),
// narrowing_test.go (postWithHeaders), exchange_test.go (postToken), person_signin_test.go
// (postTokenWith), launcher_key_test.go (launcherAPI.call and http.PostForm),
// restricted_machine_test.go, and dpop_proof_unstorable_test.go. The issuers' oidc.NewKeys
// reads also use the default transport: go-oidc uses http.DefaultClient for discovery, and
// Keys.HTTPClient has no transport of its own. A nil client in projectaccess.New uses
// http.DefaultClient through dispatchread.New (held_test.go, k3_dispatch_states_test.go,
// broker_refused_test.go, and project_access_failures_test.go).
//
// It is not a *http.Transport, so an unchecked assertion to that type after TestMain sets it
// panics. In cloud.google.com/go/auth, gdch.addCertToTransport and
// externalaccount.createX509Client assert that type at call time, but no test here loads GDCH
// or X.509 workload credentials. The library's internal.DefaultClient checks for a
// clonableTransport at call time and falls back to using the wrapper directly; these tests
// do not call it.
type sharedTransport struct{ http.RoundTripper }
