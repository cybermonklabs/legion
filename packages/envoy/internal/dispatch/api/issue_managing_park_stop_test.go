package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestAManagingParentsParkNotifiesTheOpenIssuesBeneathTheChildInOtherProjects is the remote
// witness of the managing parent's park (R35), which Dispatch commits as the child's move to
// backlog with status_role managing_parent. R36 holds the open issues beneath it in every
// project: each open issue beneath the parked child is notified with the park's cause, its own
// project's included, also beneath a closed child of the parked child's project, which is passed
// through. Dispatch infers no reach from a shared project (issue_stop_fanout.go, TREE option B), so
// the open issue of the parked child's own project is notified although that project's daemon also
// holds it by its own walk (daemon/internal/workflow TestAManagingParentsParkHoldsTheOpenIssuesBeneathTheChild).
func TestAManagingParentsParkNotifiesTheOpenIssuesBeneathTheChildInOtherProjects(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, testServerOptions{})
	seedProject(t, rig.brokerTokenRig, legionOtherProject, "Other")
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	child := rig.issue(t, nil, parent, "in_progress")
	localUnder := rig.issueIn(t, brokerTestProject, child, "in_progress")
	foreignUnder := rig.issueIn(t, legionOtherProject, child, "in_progress", "legion")
	closedLocal := rig.issueIn(t, brokerTestProject, child, "in_progress")
	foreignUnderClosed := rig.issueIn(t, legionOtherProject, closedLocal, "in_progress", "legion")
	rig.moveAsPerson(t, closedLocal, "done")
	if notices := stopNotices(t, rig); len(notices) != 0 {
		t.Fatalf("premise: the rig holds stop notifications %+v before the park, want none", notices)
	}

	architect := rig.provenSession(t, childStatusArchitect)
	requireTaken(t, "the managing parent parks its active child",
		architect.send(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "backlog"}), http.StatusOK)
	// The fact the daemons take: the child's own move to backlog by the proven architect session,
	// with status_role managing_parent.
	requireManagingParkHistory(t, rig, parent, child)

	want := []string{localUnder, foreignUnder, foreignUnderClosed}
	slices.Sort(want)
	notices := stopNotices(t, rig)
	if got := reachedBy(notices); !slices.Equal(got, want) {
		t.Fatalf("the park of %s notified %v, want exactly %v: every open issue beneath it, %s of its own project included, and not the closed %s, which is passed through",
			child, got, want, localUnder, closedLocal)
	}
	source := rig.lastSeqOf(t, child)
	for _, got := range notices {
		if got.by != child || got.cause != contracts.DispatchStopCauseBacklog || got.bySeq != source {
			t.Errorf("the notification on %s = by %q, cause %q, by_seq %d; want %s, %s, %d",
				got.issue, got.by, got.cause, got.bySeq, child, contracts.DispatchStopCauseBacklog, source)
		}
	}
}
