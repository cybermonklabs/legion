package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
)

// replayLaunches holds treelock.ProjectRead's guard over its read of every unapplied launch of the
// project. record's read fence test (TestEveryProjectReadOfTreeStateRefusesUnderATreeScope), which
// requires every function that holds the guard to show the trace the read it guards, cannot call
// it, since this package imports record. Called here on a store a sqlcheck.Tracer sees, it sends
// that read: the trace sees a read of tree state across the project sent through replayLaunches.
// A replay that reads nothing, or reads only by a key, fails.
func TestReplayLaunchesSendsItsReadOfTheProjectsLaunches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	trace := &sqlcheck.Tracer{All: true}
	st, err := store.OpenTraced(ctx, testpg.Clone(t, "legion_daemon_test"), trace)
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
