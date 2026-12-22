package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A launcher reads the disk of a particular pod. Its decline records the pod the launcher
// actually read, not the pod from the queued check, and addresses a workspace-kept notice to
// the architect. A read that did not identify its pod supplies no identity to the decline.
func TestALauncherDeclineNamesThePodActuallyRead(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	for _, pod := range []string{"", "read-pod"} {
		payload := record.IssueWorkspaceCheck{Launcher: true, PodUID: "queued-pod"}
		work := runtime.WorkspaceWork{PodUID: pod, Count: 1}
		decline, _, _, err := rig.runner.declineFor(context.Background(), rig.issue.Key, payload, time.Now(), work, nil)
		if err != nil || decline.PodUID != pod || !decline.Kept || decline.Message == nil {
			t.Fatalf("launcher decline = %+v, %v, want pod %q kept with a notice", decline, err, pod)
		}
		value, unreadable := record.DecodeOutboxPayload(record.OutboxRow{Issue: rig.issue.Key,
			Kind: record.OutboxKind(decline.Message.Kind), Payload: decline.Message.Payload})
		notice, ok := value.(record.Notice)
		if unreadable != nil || !ok || notice.Kind != record.WorkspaceKeptNotice || notice.Role != claim.RoleArchitect {
			t.Fatalf("launcher decline payload = %+v, %v, want a workspace-kept notice to the architect", value, unreadable)
		}
	}
}
