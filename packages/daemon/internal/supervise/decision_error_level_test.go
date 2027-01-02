package supervise

import (
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

func TestADecisionThatEndsInALaunchWaitIsLoggedAsAWarning(t *testing.T) {
	t.Parallel()
	gated := fmt.Errorf("Dispatch no longer allows the architect of LEGION-7 to start: %w", ErrLaunchWaits)
	unread := errors.New("the store did not answer")
	routine := wait.Routine(wait.New("the Dispatch snapshot is older than the readmission"))
	stopped := errors.Join(ErrLaunchWaits, fmt.Errorf("spawn LEGION-7: %w", runtime.ErrProcessStartStopped))
	for _, tc := range []struct {
		name string
		err  error
		want slog.Level
	}{
		{"a launch that waits for what its spec reads", gated, slog.LevelWarn},
		{"a reviewer that waits for a recorded pull request", ErrReviewPullRequestWaits, slog.LevelWarn},
		{"a launch wait beside a routine wait", errors.Join(ErrLaunchWaits, routine), slog.LevelWarn},
		{"a routine wait", wait.Routine(wait.New("the start waits for a slot")), slog.LevelDebug},
		{"a launch wait for an issue that stopped before its process was made", stopped, slog.LevelWarn},
		{"a stop before the process beside a fault", errors.Join(stopped, unread), slog.LevelError},
		{"a stop before the process with no launch wait", runtime.ErrProcessStartStopped, slog.LevelError},
		{"a launch wait joined to a fault", errors.Join(gated, unread), slog.LevelError},
		{"a launch wait and a fault wrapped together", fmt.Errorf("read the architect's issue LEGION-7: %w: %w", ErrLaunchWaits, unread), slog.LevelError},
		{"a wait that is no launch wait", wait.New("the start waits for a turn"), slog.LevelError},
		{"control: a refusal that is no wait", errors.New("the runtime refused the launch"), slog.LevelError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DecisionErrorLevel(tc.err); got != tc.want {
				t.Fatalf("DecisionErrorLevel(%v) = %s, want %s", tc.err, got, tc.want)
			}
		})
	}
}
