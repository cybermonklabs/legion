package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// deadlineReader is the fake runtime whose launcher read of a pod's workspace records the
// deadline the daemon gave it, and answers the fake's reading.
type deadlineReader struct {
	*fake.Runtime
	deadline time.Time
	bounded  bool
}

func (r *deadlineReader) PodWorkspaceWork(ctx context.Context, issue string) (runtime.WorkspaceWork, error) {
	r.deadline, r.bounded = ctx.Deadline()
	return r.Runtime.PodWorkspaceWork(ctx, issue)
}

// The daemon gives the read of a pod's workspace (readPodWorkspace) the deployment's
// slow_command_timeout_seconds and one sweep interval more, so a read the runtime gives the pod's
// launcher or role's shim that budget for is not cut by the daemon first. On the checkout of a
// large repository the read did not end within one sweep interval, so the round kept the pod at
// each try and never replaced it.
func TestAPodWorkspaceReadIsBoundedByTheSlowCommandBudget(t *testing.T) {
	t.Parallel()
	const slow, sweep = 7 * time.Minute, time.Minute
	reader := &deadlineReader{Runtime: fake.NewRuntime()}
	s := &supervision{cfg: config.Config{SlowCommandTimeout: slow}, plan: plan{orphanSweep: sweep}, runtime: reader, log: quietLogger()}
	start := time.Now()
	s.readPodWorkspace(context.Background(), "LEGION-8", supervise.PodRound("pod-a"), runtime.Known{}, viaIssue, start)
	if !reader.bounded {
		t.Fatal("the daemon gave the read no deadline, want slow_command_timeout_seconds and a sweep interval")
	}
	if got := reader.deadline.Sub(start); got < slow+sweep {
		t.Fatalf("the daemon gave the read %v, want at least %v: slow_command_timeout_seconds (%v) and a sweep interval (%v)", got, slow+sweep, slow, sweep)
	}
}
