package api

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/testparallel"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// apiTestParallelism is how many of this package's tests run at once when the command line names
// no -parallel. Every test calls t.Parallel as its first statement but those that cannot run
// beside the others, each of which says why in a `Not parallel:` comment on its first line: it
// changes something the whole process shares (the environment, the default logger, the package's
// contract registry, a fixture under the source tree), or it holds a wall-clock bound the parallel
// tests' load could make it miss (docs/testing.md says which). Those run first, one at a time.
// TestEveryTestCallsParallelOrSaysWhyNot fails a test that does neither.
// Each parallel test clones a database of its own (testStore), whose pool holds up to four
// connections, and go test's default of GOMAXPROCS would run as many at once as the machine has
// cores: four on CI's runner, hundreds on a dev box, where they would open more connections than a
// test server allows. Four is the runner's own count.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const apiTestParallelism = 4

// guardKeep is what this package's guard keeps beyond fixtureenv's own test inputs:
// LEGION_OWED_TIMING, which enables TestClaimOwedTimingOnAChainOf1024Issues.
var guardKeep = []string{owedTimingEnabled}

// guardedAtStart is what TestMain's own Guard kept, read before any test of this package ran.
// TestTheGuardTestMainRanKeptTheGatedProofsInputs reads it rather than the live state, which a
// test that runs a Guard of its own would answer for.
var guardedAtStart []string

// TestMain sets the package's default -parallel (apiTestParallelism), and puts
// http.DefaultTransport under a value whose one method is RoundTrip: httptest.Server.Close closes
// the idle connections of the default transport only when it has a CloseIdleConnections method,
// and the GitHub and Dispatch stand-ins of these tests are reached over that transport
// (githubrest's client, dispatch.New with no transport), so one test's server closing beside
// another test's request would fail that request with "http: CloseIdleConnections called"
// (docs/testing.md, "A request on `http.DefaultTransport` beside other tests' servers").
//
// It strips environment variables that could send test commands to an unintended
// repository or remote, or give them a credential (fixtureenv.MustGuard).
// It then drops the migrated template testStore clones its databases from (testpg.Main), which
// wraps the run: the guard decides the environment the tests and the template's migration both
// run in.
//
// It ends with the two censuses of the pairs this run made: the answer id each door wrote, held
// to the answer table (routeAnswerProblems), and the type each door decoded a body into, held to
// the table of plugin request types (requestDecodedProblems). They are read here and nowhere
// else because no one case drives every door: the pairs are made by the tests of the routes
// themselves.
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(apiTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	http.DefaultTransport = struct{ http.RoundTripper }{http.DefaultTransport}
	fixtureenv.MustGuard(guardKeep...)
	guardedAtStart = fixtureenv.Kept()
	os.Exit(testpg.Main("legion_api_test", func() int { return withRouteCensus(m.Run()) }))
}

// Every test of this package calls t.Parallel() as its first statement or says why not
// (apiTestParallelism, testparallel.Require).
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}

// withRouteCensus is code, or 1 where a write of this run made a pair the answer table does not
// name or a decode made a pair the request table does not name. A run of one test holds that
// test's own pairs to the tables and no others, which reports no pair the run never made.
func withRouteCensus(code int) int {
	problems := append(routeAnswerProblems(), requestDecodedProblems()...)
	for _, problem := range problems {
		fmt.Fprintln(os.Stderr, "FAIL: "+problem)
	}
	if len(problems) > 0 {
		return 1
	}
	return code
}

// TestTheGuardTestMainRanKeptTheGatedProofsInputs checks what TestMain's guard kept. A guard
// called with no names would silently skip the owed timing test.
func TestTheGuardTestMainRanKeptTheGatedProofsInputs(t *testing.T) {
	t.Parallel()
	want := []string{"LEGION_OWED_TIMING"}
	if !slices.Equal(guardedAtStart, want) {
		t.Errorf("TestMain's guard kept %q, want %q", guardedAtStart, want)
	}
}

// TestTheGuardKeepsTheGatedProofsInputs checks that guardKeep preserves the owed timing input
// but drops a pod's Git and GitHub settings. Guard changes the package state read by
// RequireGuarded, so cleanup runs the package's own Guard again.
func TestTheGuardKeepsTheGatedProofsInputs(t *testing.T) {
	// Not parallel: t.Setenv, and fixtureenv.Guard rewrites the process's environment and the guard state RequireGuarded reads.
	t.Cleanup(func() {
		if err := fixtureenv.Guard(guardKeep...); err != nil {
			t.Error(err)
		}
	})
	pod := map[string]string{
		"GIT_DIR":          "/legion/repos/acme/widgets/.git",
		"GIT_CONFIG_COUNT": "1",
		"GH_TOKEN":         "a pod's token",
	}
	t.Setenv("LEGION_OWED_TIMING", "1")
	for name, value := range pod {
		t.Setenv(name, value)
	}
	if err := fixtureenv.Guard(guardKeep...); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("LEGION_OWED_TIMING"); got != "1" {
		t.Errorf("LEGION_OWED_TIMING=%q after Guard, want %q", got, "1")
	}
	for name := range pod {
		if got, set := os.LookupEnv(name); set {
			t.Errorf("the test process still holds %s=%q, which Guard takes out", name, got)
		}
	}
}
