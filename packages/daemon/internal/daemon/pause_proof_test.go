package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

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
		value, err := record.DecodeOutboxPayload(record.OutboxRow{Issue: rig.issue.Key,
			Kind: record.OutboxKind(decline.Message.Kind), Payload: decline.Message.Payload})
		notice, ok := value.(record.Notice)
		if err != nil || !ok || notice.Kind != record.WorkspaceKeptNotice || notice.Role != claim.RoleArchitect {
			t.Fatalf("launcher decline payload = %+v, %v, want a workspace-kept notice to the architect", value, err)
		}
	}
}

func TestARoleDeclineNamesThePodTheReadNamed(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	rig.rt.ScriptIssuePod(rig.issue.Key, "sandbox-pod")
	unread := errors.New("the role's shim did not answer the read")
	for _, tc := range []struct {
		read, queued string
		failed       error
		want         string
	}{
		{read: "read-pod", queued: "read-pod", want: "read-pod"},
		{read: "read-pod", want: "read-pod"},
		{queued: "queued-pod", want: "queued-pod"},
		{queued: "queued-pod", failed: unread, want: "queued-pod"},
		{want: "sandbox-pod"},
		{failed: unread, want: "sandbox-pod"},
	} {
		payload := record.IssueWorkspaceCheck{Role: claim.RoleImplementer, Claim: rig.token, PodUID: tc.queued}
		work := runtime.WorkspaceWork{PodUID: tc.read, Count: 1}
		decline, _, _, err := rig.runner.declineFor(context.Background(), rig.issue.Key, payload, time.Now(), work, tc.failed)
		if err != nil || decline.PodUID != tc.want {
			t.Errorf("role decline of a read of pod %q queued over pod %q (read error %v), while the Sandbox holds sandbox-pod = pod %q, %v; want pod %q",
				tc.read, tc.queued, tc.failed, decline.PodUID, err, tc.want)
		}
	}
}
