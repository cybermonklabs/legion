package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/pods"
)

// Only a wake after release includes the recreated-workspace notice; a pause keeps the workspace.
func TestOnlyAReleaseWakeCarriesTheWorkspaceNotice(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic, pods.WakeBackstop, pods.WakeDelivery} {
		task := WakeTask(kind, "its detail", StoppedByRelease)
		if !strings.Contains(task, WorkspaceAfterRelease) {
			t.Errorf("WakeTask(%s) after a release = %q, want it to say %q", kind, task, WorkspaceAfterRelease)
		}
		for _, stop := range []WakeStop{StoppedByPause, stoppedByCancelledRelease, StoppedByExit} {
			if other := WakeTask(kind, "its detail", stop); strings.Contains(other, WorkspaceAfterRelease) {
				t.Errorf("WakeTask(%s) after stop %d = %q, want no recreated-workspace notice", kind, stop, other)
			}
		}
	}
}
