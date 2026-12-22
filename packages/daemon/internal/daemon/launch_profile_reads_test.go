package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
)

// Boot replay calls the store's guarded reader for the project's unapplied launches. The trace
// checks this call path in addition to the record package's test of the reader's guard.
func TestReplayLaunchesSendsItsReadOfTheProjectsLaunches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	trace := &sqlcheck.Tracer{All: true}
	st, err := store.OpenGated(ctx, testpg.Clone(t, "legion_daemon_test"), pg.Gate{}, trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	t.Cleanup(st.Close)
	testpg.ForProject(st.Pool())
	w := &workflowRuntime{pool: st.Pool(), projectID: testpg.Project}
	if err := w.replayLaunches(ctx, 5*time.Second); err != nil {
		t.Fatalf("replay the launches: %v", err)
	}
	for _, read := range trace.Since(0) {
		if read.Err == nil && slices.ContainsFunc(read.Callers, func(frame string) bool {
			return strings.HasPrefix(frame, "internal/daemon.(*workflowRuntime).replayLaunches")
		}) {
			return
		}
	}
	t.Fatalf("the trace saw replayLaunches send no read of tree state across the project, so no check sees the read its guard holds")
}
