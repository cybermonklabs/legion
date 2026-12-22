package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// testDeadlineEnv names, to this package's test binary run as `legion` (TestMain), the deadline of
// the test binary that started it, in RFC 3339 with nanoseconds, and testSpanEnv beside it the span
// of each wait under that deadline, a time.ParseDuration text (programbound.SetDeadline). Only this
// test binary reads them; the legion binary has no such variables.
const (
	testDeadlineEnv = "LEGION_CMD_TEST_DEADLINE"
	testSpanEnv     = "LEGION_CMD_TEST_SPAN"
)

// productBoundsEnv names the zero time as the deadline, which namedTestBound reads as none, whatever
// span is named beside it: it keeps the product's timers in a copy that would otherwise inherit this
// test binary's deadline and span. Tests that read a timer's own stop pass it explicitly.
var productBoundsEnv = testDeadlineEnv + "=" + (time.Time{}).Format(time.RFC3339Nano)

// testBoundMargin is how long before the test binary's deadline a wait of a test here gives up
// at the latest: the time a row whose fact never came has to fail by name, and its cleanups to
// run, before go test's alarm panics the binary. It is testwait.Receive's, and programbound's.
const testBoundMargin = 30 * time.Second

// boundByTheDeadline gives every bound legion registers with programbound, each beside its
// declaration, span from when its wait starts, or what is left of deadline less 30 s where that
// comes first. That applies in this process, in each run of this test binary as `legion` that
// inherits testDeadlineEnv and testSpanEnv, and in the standalone CLI fixture, which reads the
// same deadline and span from its sidecar file. TestMain passes this binary's own deadline
// (testwait.BinaryDeadline) and testwait.DefaultSpan. Each product bound fits the real program or
// service, and none is what a test here reads: each is all the time a stand-in has to start and
// answer, and a loaded machine makes starts slow. At a box load of about 1,100 a git behind a
// one-line script ran out ghroute.GitReadBound's 30 s in TestGhRepoGitConfigRefusalWithNoGitOrAnOldGit,
// and at a load average of 744 a run of this binary as `legion gh` reached the stand-in gh after
// visibilityAnswerBound's 15 s in TestLegionGhReadsOnlyWhatTheSharedCheckReadsAsARead. A program
// that never answers still fails its row by name within the span, however late in the run its wait
// starts. A test that reads a bound's own stop sets that bound itself, and a bound a test has set
// keeps that test's value.
func boundByTheDeadline(deadline time.Time, span time.Duration) error {
	programbound.SetDeadline(deadline, span)
	if err := os.Setenv(testDeadlineEnv, deadline.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return os.Setenv(testSpanEnv, span.String())
}

// boundByTheEnvironment is boundByTheDeadline for a run of this binary as `legion`, by the deadline
// and the span testDeadlineEnv and testSpanEnv name; a run that names no deadline keeps the
// product's bounds.
func boundByTheEnvironment() error {
	deadline, span, named, err := namedTestBound()
	if err != nil || !named {
		return err
	}
	return boundByTheDeadline(deadline, span)
}

// namedTestBound is the deadline testDeadlineEnv names to this run of the binary and the span
// testSpanEnv names beside it, and false where it names no deadline: a test binary under -timeout 0
// hands none on, and a test that runs `legion` with the product's own bounds names the zero time
// (productBoundsEnv) or none. A deadline named with no span, or with a span that is no positive
// duration, is an error.
func namedTestBound() (time.Time, time.Duration, bool, error) {
	named, ok := os.LookupEnv(testDeadlineEnv)
	if !ok {
		return time.Time{}, 0, false, nil
	}
	deadline, err := time.Parse(time.RFC3339Nano, named)
	if err != nil {
		return time.Time{}, 0, false, fmt.Errorf("%s=%q is no RFC 3339 time: %w", testDeadlineEnv, named, err)
	}
	if deadline.IsZero() {
		return time.Time{}, 0, false, nil
	}
	spanText, ok := os.LookupEnv(testSpanEnv)
	if !ok {
		return time.Time{}, 0, false, fmt.Errorf("%s=%q names a deadline and %s names no span beside it", testDeadlineEnv, named, testSpanEnv)
	}
	span, err := time.ParseDuration(spanText)
	if err != nil || span <= 0 {
		return time.Time{}, 0, false, fmt.Errorf("%s=%q beside %s=%q is no positive duration", testSpanEnv, spanText, testDeadlineEnv, named)
	}
	return deadline, span, true, nil
}

// standInContext is what a stand-in of this binary (ghRelayStandIn, ghRelayCurlStandIn) sends
// each request under: a context that ends at the span testSpanEnv names from this call, or once
// what is left of the deadline testDeadlineEnv names, less testBoundMargin, has passed where that
// comes first, so a stand-in whose answer never comes fails its row by name within the span, and
// that never ends where no deadline is named. The real gh and curl a stand-in plays put no bound of
// their own on a request here. A fixed one could end before what its row waits on had happened: the
// stand-in gh's 20 s ran out while the relay recorded the TLS handshake timeout its own 10 s
// transport bound had met, on a runner that stalled for about 12 s, and so ended the record before
// its curl had started (TestASignalDuringATLSRecordEndsTheCommandWithTheSignalsStatus).
func standInContext() (context.Context, context.CancelFunc, error) {
	deadline, span, named, err := namedTestBound()
	if err != nil {
		return nil, nil, err
	}
	if !named {
		ctx, cancel := context.WithCancel(context.Background())
		return ctx, cancel, nil
	}
	end := deadline.Add(-testBoundMargin)
	if within := time.Now().Add(span); within.Before(end) {
		end = within
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	return ctx, cancel, nil
}

// legionCopyEnviron is what a run of this binary as `legion` takes from the binary that started it,
// for an environment a test builds itself rather than from os.Environ, which already holds it:
// copyGORACE, and the deadline and the span of that binary (testDeadlineEnv, testSpanEnv), none
// under -timeout 0.
func legionCopyEnviron() []string {
	environ := []string{"GORACE=" + copyGORACE}
	for _, name := range []string{testDeadlineEnv, testSpanEnv} {
		if value, ok := os.LookupEnv(name); ok {
			environ = append(environ, name+"="+value)
		}
	}
	return environ
}

// A run of this binary as `legion` under productBoundsEnv keeps the product's bounds, and a
// stand-in it starts sends each request under a context that never ends.
func TestTheProductBoundsEnvironmentNamesNoDeadline(t *testing.T) {
	// Not parallel: it sets testDeadlineEnv in the whole process (t.Setenv).
	name, value, _ := strings.Cut(productBoundsEnv, "=")
	t.Setenv(name, value)
	if deadline, span, named, err := namedTestBound(); err != nil || named {
		t.Errorf("namedTestBound under %s = %s, %s, %t, %v, want no deadline named", productBoundsEnv, deadline, span, named, err)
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

// A named deadline takes the span named beside it: a stand-in's request ends at the span from its
// start where that comes first, and at the deadline less testBoundMargin where that comes first. A
// deadline named with no span, or with a span that is no positive duration, is an error.
func TestANamedDeadlineTakesTheSpanNamedBesideIt(t *testing.T) {
	// Not parallel: it sets testDeadlineEnv and testSpanEnv in the whole process (t.Setenv).
	t.Setenv(testDeadlineEnv, time.Now().Add(time.Hour).Format(time.RFC3339Nano))
	t.Setenv(testSpanEnv, "2m")
	began := time.Now()
	spanFirst, cancel, err := standInContext()
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if end, ok := spanFirst.Deadline(); !ok || end.Before(began.Add(2*time.Minute)) || end.After(time.Now().Add(2*time.Minute)) {
		t.Errorf("standInContext under a deadline 1h away and a span of 2m ends at %s (%t), want 2m from its start at %s", end, ok, began)
	}

	near := time.Now().Add(10 * time.Minute)
	t.Setenv(testDeadlineEnv, near.Format(time.RFC3339Nano))
	t.Setenv(testSpanEnv, "1h")
	deadlineFirst, cancel, err := standInContext()
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if end, ok := deadlineFirst.Deadline(); !ok || !end.Equal(near.Add(-testBoundMargin)) {
		t.Errorf("standInContext under a deadline 10m away and a span of 1h ends at %s (%t), want %s, the deadline less %s", end, ok, near.Add(-testBoundMargin), testBoundMargin)
	}

	for _, span := range []string{"", "0s", "-1s", "soon"} {
		if span == "" {
			if err := os.Unsetenv(testSpanEnv); err != nil {
				t.Fatal(err)
			}
		} else {
			t.Setenv(testSpanEnv, span)
		}
		if deadline, got, named, err := namedTestBound(); err == nil {
			t.Errorf("namedTestBound with a deadline and the span %q = %s, %s, %t, want an error", span, deadline, got, named)
		}
	}
}
