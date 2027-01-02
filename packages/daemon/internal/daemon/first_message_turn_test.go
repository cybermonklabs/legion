package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func firstMessageRow(t *testing.T, rig *agentStartRig, token claim.Token, at time.Time) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{
		Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer, Agent: "step:2:p",
		Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), FirstMessage: true,
	}, at)
}

func TestARetainedFirstMessageWaitsForTheAffectedIssueRead(t *testing.T) {
	t.Parallel()
	rig := newAgentStartRig(t, false)
	putTwoStepPlan(t, rig)
	token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
	row := firstMessageRow(t, rig, token, time.Now())
	row.ID = 903

	entered := make(chan string, 1)
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rig.runner.readAffectedIssue = func(ctx context.Context, issue string) error {
		entered <- issue
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	finished := make(chan error, 1)
	go func() { finished <- rig.runner.execute(ctx, row) }()
	if issue := testwait.Receive(t, "retained message to reach its issue read", entered); issue != rig.issue.Key {
		t.Fatalf("the queued message read %q, want %q", issue, rig.issue.Key)
	}
	select {
	case err := <-finished:
		t.Fatalf("the message finished before its read: %v", err)
	default:
	}
	if _, found := rig.runner.supervisor.Machine(token); found {
		t.Fatalf("the queued message started %s before its issue read finished", token)
	}
	close(release)
	if err := testwait.Receive(t, "retained message to finish after the read", finished); err != nil {
		t.Fatalf("the read completed but the queued message returned %v", err)
	}
}
