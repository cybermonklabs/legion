package api

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// guardKeep is what this package's guard keeps beyond fixtureenv's own test inputs:
// LEGION_OWED_TIMING, which enables TestClaimOwedTimingOnAChainOf1024Issues, and
// LEGION_STATE_ANSWER_OUT (stateAnswerOut), the directory the state test writes its answers into
// for a reader of an older release's schema.
var guardKeep = []string{owedTimingEnabled, stateAnswerOut}

// guardedAtStart is what TestMain's own Guard kept, read before any test of this package ran.
// TestTheGuardTestMainRanKeptTheGatedProofsInputs reads it rather than the live state, which a
// test that runs a Guard of its own would answer for.
var guardedAtStart []string

// TestMain strips environment variables that could send test commands to an unintended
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

// TestTheGuardTestMainRanKeptTheGatedProofsInputs checks what TestMain's guard kept. A guard
// called with no names would silently skip the owed timing test and write no state answers.
func TestTheGuardTestMainRanKeptTheGatedProofsInputs(t *testing.T) {
	want := []string{"LEGION_OWED_TIMING", "LEGION_STATE_ANSWER_OUT"}
	kept := slices.Sorted(slices.Values(guardedAtStart))
	if !slices.Equal(kept, want) {
		t.Errorf("TestMain's guard kept %q, want %q", kept, want)
	}
}

// TestTheGuardKeepsTheGatedProofsInputs checks that guardKeep preserves the owed timing input
// and the state answers' directory but drops a pod's Git and GitHub settings. Guard changes the
// package state read by RequireGuarded, so cleanup runs the package's own Guard again.
func TestTheGuardKeepsTheGatedProofsInputs(t *testing.T) {
	t.Cleanup(func() {
		if err := fixtureenv.Guard(guardKeep...); err != nil {
			t.Error(err)
		}
	})
	inputs := map[string]string{
		"LEGION_OWED_TIMING":      "1",
		"LEGION_STATE_ANSWER_OUT": "/tmp/state-answers",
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
			t.Errorf("%s=%q after Guard, want %q", name, got, value)
		}
	}
	for name := range pod {
		if got, set := os.LookupEnv(name); set {
			t.Errorf("the test process still holds %s=%q, which Guard takes out", name, got)
		}
	}
}
