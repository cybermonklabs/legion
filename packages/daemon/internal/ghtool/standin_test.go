package ghtool

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// startedAsTheStandIn says whether this process was started as the stand-in gh: this test binary
// run under the name `gh`, as standInGH links it.
func startedAsTheStandIn() bool {
	return filepath.Base(os.Args[0]) == "gh"
}

// standInCopyRefusal is why this process may start no copy of this test binary, nil when it may.
// A process run under the name `gh` was started as the stand-in, and TestMain runs such a process
// as the stand-in, so one that runs the tests runs in a build without TestMain, and a copy started
// there would run the tests again.
func standInCopyRefusal() error {
	if startedAsTheStandIn() {
		return fmt.Errorf("this process was started under the name gh (%s), so a test started it as the stand-in gh, but it runs the tests: this build of the tests has no TestMain that runs the stand-in, and a copy started here would run the tests again", os.Args[0])
	}
	return nil
}

// behaviour is how the stand-in answers a run: its stdout (or the response for its exact arguments,
// joined by spaces), its stderr, how long it sleeps first and its exit status; HelpDir is the saved
// help it answers --help from. Visibility is what it answers the leak guard's own read of a
// repository's visibility with, "public" where a behaviour names none; VisibilityRefused, where it
// is set, is what it prints for that read instead, exiting 1, as gh prints GitHub's refusal of the
// read (leakguardtest.GhReadNotFound).
type behaviour struct {
	Stdout    string
	Stderr    string
	Responses map[string]string
	Sleep     time.Duration
	Exit      int
	// Killed has the stand-in end itself with SIGKILL once it has printed, as a kill from outside
	// the tool would end gh.
	Killed            bool
	HelpDir           string
	Visibility        string
	VisibilityRefused string
}

// invocation is one run of the stand-in: its arguments, and for a run that is no help read, its
// whole environment, its working directory, and which of HOME, the XDG directories and the working
// directory were empty.
type invocation struct {
	Help  bool
	Argv  []string
	Env   []string
	Cwd   string
	Empty map[string]bool
}

// guardRead is whether this run is the leak guard's own read of a repository's visibility rather
// than a call of the tool's: the guard names the repository it reads in its child's environment
// (leakguard.VisibilityReadVar), which is how `legion gh` tells the two apart as well.
func (i invocation) guardRead() bool {
	return slices.ContainsFunc(i.Env, func(pair string) bool {
		return strings.HasPrefix(pair, leakguard.VisibilityReadVar+"=")
	})
}

// The stand-in gh is this test binary, linked as `gh` into a directory of its own (standInGH): run
// under that name it answers as gh, so the environment it records is exactly the one the tool gave
// it, with no shell between. It records every run in invocations.jsonl beside it, answers `<path>
// --help` with gh 2.98.0's help of that command, and answers every other run as behaviour.json
// beside it says. Every other run of this binary takes the package's migrated Postgres template,
// which the one test that records calls in the store clones (testpg.Main), and gives the bounds
// the tool's waits on a program take through programbound, its help reads' (ghroute.ReadHelp) and
// its leak guard's reads among them, testwait.DefaultSpan from when the wait starts, or what is left
// of the binary's deadline (testwait.BinaryDeadline) less 30 s where that comes first, so a stand-in
// a loaded machine makes slow is not stopped at a product bound. Under -timeout 0 the product's
// bounds hold.
//
// Only TestMain makes the stand-in of a copy a test starts: in a build of these tests without it,
// such a copy runs the tests, each of which starts copies that run them again. standInGH refuses
// to link a copy in such a process (standInCopyRefusal), and TestACopyStartedAsGhRunsAsTheStandIn
// fails in such a build by name.
func TestMain(m *testing.M) {
	if startedAsTheStandIn() {
		os.Exit(standIn())
	}
	if deadline, ok := testwait.BinaryDeadline(); ok {
		programbound.SetDeadline(deadline, testwait.DefaultSpan)
	}
	os.Exit(testpg.Main("legion_ghtool_test", func() int { return testwait.Run(m) }))
}
