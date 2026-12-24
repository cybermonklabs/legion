package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnUnavailableArchitectsNoticeStaysOnItsIssueWithoutAnAlert(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	const body = "Retain this work for the issue's architect."
	rig := newCoreRig(t, false, true)
	rig.queue(issue, record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: body})
	rig.run()

	if posts := rig.dispatch.postsOn(issue); len(posts) != 1 || !strings.Contains(posts[0], body) {
		t.Fatalf("issue received %q, want exactly one message containing %q", posts, body)
	}
	rig.untold(controllerRoleTopic)
	if sent, alerts := rig.alerts.state(); sent != 0 || len(alerts) != 0 {
		t.Fatalf("unavailable architect sent %d operator alert requests (%d accepted); want none", sent, len(alerts))
	}
}

func TestALegacyRefusedStartNoticeStaysOnItsIssue(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	const reason = "Step 2 names the role checker, whose model is no longer listed."
	rig := newCoreRig(t, false, true)
	row := rig.queue(issue, record.ControllerNotice{Kind: record.CoreObligationControllerNotice,
		Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-1/default/2/checker/1", Episode: 1}, Reason: reason})
	rig.onItsIssue(issue, record.CoreObligationOwnerNotice, row)
	if posts := rig.dispatch.postsOn(issue); !strings.Contains(posts[0], reason) {
		t.Fatalf("the issue post lost the original refusal: %q", posts[0])
	}
	if left := outboxRows(t, rig.pool); left != 0 {
		t.Fatalf("%d rows left, want the older controller row settled without sending it there", left)
	}
}
