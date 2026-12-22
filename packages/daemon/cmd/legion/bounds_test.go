package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// testDeadlineEnv names, to this package's test binary run as `legion` (TestMain), the deadline of
// the test binary that started it, in RFC 3339 with nanoseconds. This test binary reads it, and so
// does the `legion` these tests build, which is linked to (programbound.linkedDeadlineEnv); the
// legion binary of a release or an image reads no such variable.
const testDeadlineEnv = "LEGION_CMD_TEST_DEADLINE"

// productBoundsEnv names the zero time as the deadline, which namedTestDeadline reads as none: it
// keeps the product's timers in a copy that would otherwise inherit this test binary's deadline.
// Tests that read a timer's own stop pass it explicitly.
var productBoundsEnv = testDeadlineEnv + "=" + (time.Time{}).Format(time.RFC3339Nano)

// testBoundMargin is how long before the test binary's deadline a wait of a test here gives up
// at the latest: the time a row whose fact never came has to fail by name, and its cleanups to
// run, before go test's alarm panics the binary. It is testwait.Receive's, and programbound's.
const testBoundMargin = 30 * time.Second

// boundByTheDeadline gives every bound legion registers with programbound, each beside its
// declaration, what is left of deadline less 30 s when its wait starts, in this process and in
// each run of this binary as `legion` whose environment is this process's own (testDeadlineEnv),
// and in each run of legionBuild's `legion` that a test hands it on to (withTheDeadline), which
// that `legion` is linked to read (programbound.linkedDeadlineEnv). TestMain passes it this
// binary's own deadline (testwait.BinaryDeadline). Each product bound fits the real program or
// service, and none is what a test here reads: each is all the time a stand-in has to start and
// answer, and a loaded machine makes starts slow. At a box load of about 1,100 a git behind a
// one-line script ran out ghroute.GitReadBound's 30 s in
// TestGhRepoGitConfigRefusalWithNoGitOrAnOldGit, and at a load average of 744 a run of this binary
// as `legion gh` reached the stand-in gh after visibilityAnswerBound's 15 s in
// TestLegionGhReadsOnlyWhatTheSharedCheckReadsAsARead. A program that never answers still fails
// its row by name before the binary's deadline, however late in the run its wait starts. A test
// that reads a bound's own stop sets that bound itself, and a bound a test has set keeps that
// test's value.
func boundByTheDeadline(deadline time.Time) error {
	programbound.SetDeadline(deadline)
	return os.Setenv(testDeadlineEnv, deadline.Format(time.RFC3339Nano))
}

// boundByTheEnvironment is boundByTheDeadline for a run of this binary as `legion`, by the deadline
// testDeadlineEnv names; a run that names none keeps the product's bounds.
func boundByTheEnvironment() error {
	deadline, named, err := namedTestDeadline()
	if err != nil || !named {
		return err
	}
	return boundByTheDeadline(deadline)
}

// namedTestDeadline is the deadline testDeadlineEnv names to this run of the binary, and false
// where it names none: a test binary under -timeout 0 hands none on, and a test that runs `legion`
// with the product's own bounds names the zero time (productBoundsEnv) or none.
func namedTestDeadline() (time.Time, bool, error) {
	named, ok := os.LookupEnv(testDeadlineEnv)
	if !ok {
		return time.Time{}, false, nil
	}
	deadline, err := time.Parse(time.RFC3339Nano, named)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("%s=%q is no RFC 3339 time: %w", testDeadlineEnv, named, err)
	}
	return deadline, !deadline.IsZero(), nil
}

// standInContext is what a stand-in of this binary (ghRelayStandIn, ghRelayCurlStandIn) sends
// each request under: a context that ends once what is left of the deadline testDeadlineEnv
// names, less testBoundMargin, has passed, so a stand-in whose answer never comes fails its row by
// name before go test's alarm panics the binary, and that never ends where no deadline is named.
// The real gh and curl a stand-in plays put no bound of their own on a request here. A fixed one
// could end before what its row waits on had happened: the stand-in gh's 20 s ran out while the
// relay recorded the TLS handshake timeout its own 10 s transport bound had met, on a runner that
// stalled for about 12 s, and so ended the record before its curl had started
// (TestASignalDuringATLSRecordEndsTheCommandWithTheSignalsStatus).
func standInContext() (context.Context, context.CancelFunc, error) {
	deadline, named, err := namedTestDeadline()
	if err != nil {
		return nil, nil, err
	}
	if !named {
		ctx, cancel := context.WithCancel(context.Background())
		return ctx, cancel, nil
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(-testBoundMargin))
	return ctx, cancel, nil
}

// legionCopyEnviron is what a run of this binary as `legion` takes from the binary that started it,
// for an environment a test builds itself rather than from os.Environ, which already holds it:
// copyGORACE, and the deadline of that binary (testDeadlineEnv), none under -timeout 0.
func legionCopyEnviron() []string {
	environ := []string{"GORACE=" + copyGORACE}
	if deadline, ok := os.LookupEnv(testDeadlineEnv); ok {
		environ = append(environ, testDeadlineEnv+"="+deadline)
	}
	return environ
}

// withTheDeadline is env, the whole environment a test builds itself for a run of legionBuild's
// `legion`, with this test binary's deadline (testDeadlineEnv) added where it has one, none under
// -timeout 0: that `legion` reads its deadline from the variable (programbound.linkedDeadlineEnv),
// so a run without it would keep the product's bounds.
func withTheDeadline(env []string) []string {
	if deadline, ok := os.LookupEnv(testDeadlineEnv); ok {
		return append(slices.Clip(env), testDeadlineEnv+"="+deadline)
	}
	return env
}

// A run of this binary as `legion` under productBoundsEnv keeps the product's bounds, and a
// stand-in it starts sends each request under a context that never ends.
func TestTheProductBoundsEnvironmentNamesNoDeadline(t *testing.T) {
	// Not parallel: it sets testDeadlineEnv in the whole process (t.Setenv).
	name, value, _ := strings.Cut(productBoundsEnv, "=")
	t.Setenv(name, value)
	if deadline, named, err := namedTestDeadline(); err != nil || named {
		t.Errorf("namedTestDeadline under %s = %s, %t, %v, want no deadline named", productBoundsEnv, deadline, named, err)
	}
	ctx, cancel, err := standInContext()
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if deadline, ok := ctx.Deadline(); ok || ctx.Err() != nil {
		t.Errorf("standInContext under %s has deadline %s (%t) and error %v, want a context that never ends", productBoundsEnv, deadline, ok, ctx.Err())
	}
}
