//go:build e2e

package daemon

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

const heldListingLine = "admission reconcile: the stream may still hold or redeliver an event for this issue; holding it for the consumer to catch up"

const retryCommittedLine = "workflow: the retry after the boot took the issues a listing left out through admission, or owes them no read, but for each it left out again"

func (r *parentWaitsCloseLive) listVerifyingChild(personRoundTrip bool, dispatchURL string) {
	r.t.Helper()
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.Status != "in_progress" || child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 {
		r.t.Fatalf("the listing must be prepared from verifying/testing with retro at 1: %+v", child)
	}
	r.dispatchCaughtUp()
	r.seq = 2
	r.board.retainStatusChange(r.child, 2, "testing", r.key, true)
	if personRoundTrip {
		r.board.retainStatusChange(r.child, 3, "in_progress", r.key, false)
		r.board.retainStatusChange(r.child, 4, "testing", r.key, false)
		r.seq = 4
	}
	r.board.listing()
	r.cfg.DispatchURL = dispatchURL
}

func (r *parentWaitsCloseLive) holdFirstListingRetry() func() {
	clock := clocktest.New(time.Now())
	tune := r.tune
	r.tune = func(o *overrides) {
		tune(o)
		o.refreshClock = clock
	}
	delay := productionRepositoryReads().retry.Initial
	due := clock.Now().Add(delay)
	return func() {
		r.t.Helper()
		clock.AwaitArmedAt(r.t, "the repository refresher to arm its first listing retry", due)
		r.note("the repository refresher armed its first listing retry; advancing its clock by %s", delay)
		clock.Set(due)
	}
}

func daemonLogged(t *testing.T) string {
	t.Helper()
	path := os.Getenv(liveDaemonLogEnv)
	if path == "" {
		t.Fatal("the held-listing proof needs its runner's daemon log")
	}
	logged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(logged)
}

func logLineWithFields(text, message string, fields ...string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.Contains(line, message) {
			continue
		}
		words := strings.Fields(line)
		if !slices.ContainsFunc(fields, func(field string) bool { return !slices.Contains(words, field) }) {
			return line
		}
	}
	return ""
}
