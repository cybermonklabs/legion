package oauth_test

import (
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testtransport"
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
	testtransport.Install()
	if err := flag.Set("test.parallel", strconv.Itoa(oauthTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Main(m))
}

// A request on http.DefaultTransport keeps its connection when another test server closes.
// These tests use http.DefaultClient in provider_test.go (post and the DPoP skew test),
// narrowing_test.go (postWithHeaders), exchange_test.go (postToken), person_signin_test.go
// (postTokenWith), launcher_key_test.go (launcherAPI.call and http.PostForm),
// restricted_machine_test.go, and dpop_proof_unstorable_test.go. The issuers' oidc.NewKeys
// reads also use the default transport: go-oidc uses http.DefaultClient for discovery, and
// Keys.HTTPClient has no transport of its own. A nil client in projectaccess.New uses
// http.DefaultClient through dispatchread.New (held_test.go, k3_dispatch_states_test.go,
// broker_refused_test.go, and project_access_failures_test.go). cloud.google.com/go/auth's
// internal.DefaultClient checks for a clonableTransport at call time and falls back to using the
// guarded transport directly; these tests do not call it. TestMain's testtransport.Install is what
// keeps the connection open.
func TestAnotherServersCloseLeavesTheDefaultTransportsConnectionOpen(t *testing.T) {
	t.Parallel()
	testtransport.RequireCloseLeavesConnectionOpen(t)
}
