package api

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// guardKeep is what this package's guard keeps beyond fixtureenv's own test inputs: the operator's
// input to the gated reading, which switches it on and is no credential. LEGION_OWED_TIMING gates
// the owed route's timed reading on a large tree (TestClaimOwedTimingOnAChainOf1024Issues), which a
// person runs to read the time the suite does not hold. LEGION_TEST_PG_DSN needs no entry:
// fixtureenv's own testInput keeps every LEGION_TEST_ and LEGION_E2E name by prefix.
var guardKeep = []string{owedTimingEnabled}

// guardedAtStart is what TestMain's own Guard kept, read before any test of this package ran.
// TestTheGuardTestMainRanKeptTheGatedProofsInputs reads it rather than the live state, which a
// test that runs a Guard of its own would answer for.
var guardedAtStart []string

// TestMain takes out of the process every variable that could lead a git or a gh this package's
// tests run to a repository, remote or credential not the test's own (fixtureenv.MustGuard),
// keeping guardKeep, the gated reading's own input. Nothing in this package re-executes the test
// binary, so there is no helper-child branch before the guard.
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
	fixtureenv.MustGuard(guardKeep...)
	guardedAtStart = fixtureenv.Kept()
	os.Exit(testpg.Main("legion_api_test", func() int { return withRouteCensus(m.Run()) }))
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

// TestTheGuardTestMainRanKeptTheGatedProofsInputs holds this package's entry point to the name its
// gated reading reads, from what that Guard recorded rather than from a Guard of its own. Without
// it, a TestMain that called fixtureenv.Guard() with no names would leave every test of this
// package green — TestTheGuardKeepsTheGatedProofsInputs below runs its own Guard with guardKeep,
// so it answers for the list rather than for the entry point — and the loss would show only as an
// operator's gated reading skipping, with nothing red (dispatch://INFRA-917 R1).
func TestTheGuardTestMainRanKeptTheGatedProofsInputs(t *testing.T) {
	want := []string{"LEGION_OWED_TIMING"}
	kept := slices.Sorted(slices.Values(guardedAtStart))
	if !slices.Equal(kept, want) {
		t.Errorf("TestMain's guard kept %q, want the gated reading's input %q", kept, want)
	}
}

// TestTheGuardKeepsTheGatedProofsInputs holds guardKeep to the input the gated reading reads: with
// it set to a value of this test's, and a pod's own GIT_DIR, GIT_CONFIG_COUNT and GH_TOKEN planted
// beside it, a Guard of guardKeep leaves it as the test set it and takes the pod's three out. The
// input is written out here rather than read from guardKeep, so that dropping it from guardKeep
// fails this test naming it. Guard writes the package state the rest of the run reads
// (RequireGuarded reads what the last Guard kept), so the cleanup runs the package's own Guard
// again, as internal/fixtureenv's own guard test does.
func TestTheGuardKeepsTheGatedProofsInputs(t *testing.T) {
	t.Cleanup(func() {
		if err := fixtureenv.Guard(guardKeep...); err != nil {
			t.Error(err)
		}
	})
	inputs := map[string]string{
		"LEGION_OWED_TIMING": "1",
	}
	pod := map[string]string{
		"GIT_DIR":          "/legion/repos/acme/widgets/.git",
		"GIT_CONFIG_COUNT": "1",
		"GH_TOKEN":         "a pod's token",
	}
	for name, value := range inputs {
		t.Setenv(name, value)
	}
	for name, value := range pod {
		t.Setenv(name, value)
	}
	if err := fixtureenv.Guard(guardKeep...); err != nil {
		t.Fatal(err)
	}
	for name, value := range inputs {
		if got := os.Getenv(name); got != value {
			t.Errorf("%s=%q after Guard, want the gated reading's input %q kept", name, got, value)
		}
	}
	for name := range pod {
		if got, set := os.LookupEnv(name); set {
			t.Errorf("the test process still holds %s=%q, which Guard takes out", name, got)
		}
	}
}
