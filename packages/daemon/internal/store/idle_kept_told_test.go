package store

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestTheArchitectIsToldOnceForEachKeptPod(t *testing.T) {
	t.Parallel()
	type read struct {
		pod    string
		role   claim.Role
		kept   bool
		unread bool
		told   bool
	}
	launcher := func(pod string, told bool) read {
		return read{pod: pod, role: claim.RoleArchitect, kept: true, told: told}
	}
	launcherUnread := func(pod string, told bool) read {
		return read{pod: pod, role: claim.RoleArchitect, kept: true, unread: true, told: told}
	}
	for _, row := range []struct {
		name  string
		reads []read
	}{
		{"another_pod_with_the_same_work", []read{launcher("pod-a", true), launcher("pod-b", true), launcher("pod-b", false)}},
		{"a_failed_architect_read_then_the_launcher", []read{
			{pod: "pod-a", role: claim.RoleArchitect, unread: true}, launcherUnread("pod-a", true), launcher("pod-a", false)}},
		{"a_role_read_then_the_launcher", []read{
			{pod: "pod-a", role: claim.RoleImplementer, told: true}, launcher("pod-a", true),
			{pod: "pod-a", role: claim.RoleImplementer, told: true}, launcher("pod-a", false)}},
		{"repeated_unread_retries", []read{
			launcherUnread("pod-a", true), launcherUnread("pod-a", false), launcherUnread("pod-a", false), launcher("pod-a", false)}},
		{"a_pod_the_runtime_could_not_name_then_its_uid", []read{
			launcherUnread("", true), launcherUnread("pod-a", false), launcher("pod-a", false), launcherUnread("pod-b", true)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			at := time.Now().UTC().Truncate(time.Millisecond)
			told := 0
			for i, r := range row.reads {
				at = at.Add(time.Minute)
				decline := IdleReleaseDecline{At: at, Role: r.role, Reason: pods.DeclineUnpushedWork, Head: "abc", Commits: 1,
					PodUID: r.pod, Kept: r.kept}
				if r.unread {
					decline.Reason, decline.Head, decline.Commits = pods.DeclineWorkspaceUnread, "", 0
				}
				if r.kept || !r.unread {
					message, err := record.NewOutboxRow(rootIssue, record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
						Reason: "the pod is kept"}, at)
					if err != nil {
						t.Fatal(err)
					}
					decline.Message = &IdleReleaseRow{Kind: string(message.Kind), Payload: message.Payload}
				}
				got, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, decline)
				if err != nil {
					t.Fatalf("decline %d (%+v): %v", i+1, r, err)
				}
				if got != r.told {
					t.Fatalf("decline %d (%+v) queued its message = %t, want %t", i+1, r, got, r.told)
				}
				if got {
					told++
				}
			}
			var queued int
			if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'workspace-kept'`,
				rootIssue).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if queued != told {
				t.Fatalf("outbox rows of %s = %d, want the %d messages the declines said they queued", rootIssue, queued, told)
			}
		})
	}
}
