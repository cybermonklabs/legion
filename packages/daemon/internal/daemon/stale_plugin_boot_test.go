package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The boot's stale-plugin pass holds the API's start until it returns, so it is bounded as a
// whole (stalePluginBootBound). Over a store that takes each read and never answers, the pass's
// own bound permits at most the first read of two stale claims to complete, long before that
// read's own bound (stalePluginReadBound), and the pass reads no more. Scheduling can use the
// budget before any read starts. One line names the two claims left to the next sweep, with no
// per-read failure line. A pass bounded only read by read fails: its first read would end at the
// read's own bound and the pass would go on to the second.
func TestTheBootsStalePluginPassHoldsTheBootForOneBoundWhateverTheFleet(t *testing.T) {
	t.Parallel()
	const bound = 100 * time.Millisecond
	var ended []error
	hung := func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error) {
		<-ctx.Done()
		ended = append(ended, ctx.Err())
		return "", fmt.Errorf("the role %s of the plan of %s: %w", role, issue, ctx.Err())
	}
	logs := &logtest.Buffer{}
	s := stalePassSupervision(t, logs, hung)
	s.claims = staleProbers(t, 2)

	s.bootStalePlugins(s.claims, bound)

	if len(ended) > 1 {
		t.Fatalf("the pass completed %d reads, which ended %v; want at most one within the pass's own bound", len(ended), ended)
	}
	for _, err := range ended {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a completed read ended %v, want context.DeadlineExceeded", err)
		}
	}
	lines := loggedLines(t, logs.String(), "supervise: the stale-plugin pass's bound ended before it read every claim")
	if len(lines) != 1 || lines[0]["claims"] != float64(2) {
		t.Fatalf("the lines naming the claims left = %+v, want one naming 2; it logged:\n%s", lines, logs.String())
	}
	if failed := loggedLines(t, logs.String(), stalePassReadFailed); len(failed) != 0 {
		t.Fatalf("the pass wrote %d lines of a failed read for reads its own bound ended, want none", len(failed))
	}
}
