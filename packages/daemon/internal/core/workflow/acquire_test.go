package workflow

import (
	"testing"
)

const acquireIssue, acquireTree, acquireOperation = "ACME-2", "ACME-1", "0f8a6d2e-4c1b-4c3e-9a57-2d6b8e1f0c94"

// acquireRow is one row of the table of take-ins and takeovers: its edit of ACME-1's request for
// ACME-2 (operation acquireOperation, under parent ACME-1, at management revision 3), and the
// decision Acquire makes of it.
type acquireRow struct {
	name string
	edit func(*AcquireRequest)
	want AcquireDecision
}

func (row acquireRow) request() AcquireRequest {
	r := AcquireRequest{Issue: acquireIssue, Tree: acquireTree, Operation: acquireOperation, Parent: acquireTree, Revision: 3}
	if row.edit != nil {
		row.edit(&r)
	}
	return r
}

// acquireRows is the table, which acquire_leancopy_test.go also runs through the Lean copy.
func acquireRows() []acquireRow {
	const issue, tree = acquireIssue, acquireTree
	architect := AcquireClaim{Token: "acme-acme-2-architect", Issue: issue, Role: Architect, Session: "ses-b", State: "ready", Live: true, Kind: AcquireManages}
	unstarted := AcquireClaim{Token: "acme-acme-2-architect", Issue: issue, Role: Architect, State: "queued", Unstarted: true, Kind: AcquireManages}
	implementer := AcquireClaim{Token: "acme-acme-2-implementer", Issue: issue, Role: Implementer, Session: "ses-i", State: "working", Live: true, Kind: AcquireWorks}
	queued := AcquireStart{Issue: issue, Role: Architect, Kind: AcquireManages}
	exact := AcquireAcknowledgement{Operation: acquireOperation, Issue: issue, Tree: tree, Parent: tree, Session: "ses-b", Revision: 3}
	acknowledgedBy := func(edit func(*AcquireAcknowledgement)) func(*AcquireRequest) {
		return func(r *AcquireRequest) {
			ack := exact
			if edit != nil {
				edit(&ack)
			}
			r.Within, r.Claims, r.PlannedBy, r.Acknowledgements = issue, []AcquireClaim{architect}, []string{issue}, []AcquireAcknowledgement{ack}
		}
	}
	unacknowledged := AcquireDecision{Outcome: AcquireUnacknowledged, Holder: "the architect of ACME-2 (claim acme-acme-2-architect, ready, session ses-b)"}
	return []acquireRow{
		{name: "a queued root with no claim is taken", want: AcquireDecision{Outcome: AcquireTake}},
		{name: "a queued start that has not acted is held for the receipt", edit: func(r *AcquireRequest) {
			r.Within, r.Claims, r.Starts = issue, []AcquireClaim{unstarted}, []AcquireStart{queued}
		}, want: AcquireDecision{Outcome: AcquireTake}},
		{name: "a root whose architect released its claim without a plan is taken", edit: func(r *AcquireRequest) {
			r.Within = issue
		}, want: AcquireDecision{Outcome: AcquireTake}},
		{name: "a live managing claim holds it until it acknowledges", edit: func(r *AcquireRequest) {
			r.Within, r.Claims = issue, []AcquireClaim{architect}
		}, want: unacknowledged},
		{name: "a silent manager still holds it", edit: func(r *AcquireRequest) {
			silent := architect
			silent.State = "idle"
			r.Within, r.Claims = issue, []AcquireClaim{silent}
		}, want: AcquireDecision{Outcome: AcquireUnacknowledged, Holder: "the architect of ACME-2 (claim acme-acme-2-architect, idle, session ses-b)"}},
		{name: "a manager's start that runs now holds it", edit: func(r *AcquireRequest) {
			acting := queued
			acting.Acting = true
			r.Within, r.Starts = issue, []AcquireStart{acting}
		}, want: AcquireDecision{Outcome: AcquireHeld, Holder: "the start of the architect of ACME-2, which runs now"}},
		{name: "a Dispatch holder holds it", edit: func(r *AcquireRequest) {
			r.Claims = []AcquireClaim{{Issue: issue, Role: "Dispatch holder", Token: "person:ada", State: "claimed", Kind: AcquireHolds}}
		}, want: AcquireDecision{Outcome: AcquireHeld, Holder: "the Dispatch holder of ACME-2 (claim person:ada, claimed)"}},
		{name: "another owner's plan makes it a takeover", edit: func(r *AcquireRequest) {
			r.PlannedBy = []string{tree, issue}
		}, want: AcquireDecision{Outcome: AcquireTakeOver}},
		{name: "an admitted, unclaimed workflow with its own plan is taken over", edit: func(r *AcquireRequest) {
			r.Within, r.PlannedBy = issue, []string{issue}
		}, want: AcquireDecision{Outcome: AcquireTakeOver}},
		{name: "a running worker makes it a takeover and keeps its step", edit: func(r *AcquireRequest) {
			r.Within, r.Claims = issue, []AcquireClaim{implementer}
		}, want: AcquireDecision{Outcome: AcquireTakeOver}},
		{name: "a worker's start that runs now makes it a takeover", edit: func(r *AcquireRequest) {
			r.Within, r.Starts = issue, []AcquireStart{{Issue: issue, Role: Implementer, Acting: true, Kind: AcquireWorks}}
		}, want: AcquireDecision{Outcome: AcquireTakeOver}},
		{name: "the manager's exact acknowledgement hands it over", edit: acknowledgedBy(nil),
			want: AcquireDecision{Outcome: AcquireTakeOver}},
		{name: "an acknowledgement of another destination is no acknowledgement", edit: acknowledgedBy(func(a *AcquireAcknowledgement) {
			a.Tree = "ACME-9"
		}), want: unacknowledged},
		{name: "an acknowledgement of another parent is no acknowledgement", edit: acknowledgedBy(func(a *AcquireAcknowledgement) {
			a.Parent = ""
		}), want: unacknowledged},
		{name: "an acknowledgement of an earlier management revision is stale", edit: acknowledgedBy(func(a *AcquireAcknowledgement) {
			a.Revision = 2
		}), want: AcquireDecision{Outcome: AcquireStale, Holder: "the takeover of ACME-2 was acknowledged at management revision 2, and the issue is now at revision 3"}},
		{name: "a failed manager that kept its session neither holds nor acknowledges", edit: func(r *AcquireRequest) {
			failed := architect
			failed.State, failed.Live = "failed", false
			r.Within, r.Claims = issue, []AcquireClaim{failed}
		}, want: AcquireDecision{Outcome: AcquireTakeOver}},
		{name: "an unplanned issue with no running work needs a parent", edit: func(r *AcquireRequest) {
			r.Parent = ""
		}, want: AcquireDecision{Outcome: AcquireParentRequired, Holder: "ACME-2 has no plan and no running work, so it joins the tree as a child of a parent the taker names"}},
		{name: "a takeover may keep the parent", edit: func(r *AcquireRequest) {
			r.Parent, r.PlannedBy = "", []string{issue}
		}, want: AcquireDecision{Outcome: AcquireTakeOver}},
		{name: "an acknowledgement of another operation is no acknowledgement", edit: acknowledgedBy(func(a *AcquireAcknowledgement) {
			a.Operation = "5b1e0c7a-8d2f-4e6b-b3a9-7c4d1f2e8a60"
		}), want: unacknowledged},
		{name: "an acknowledgement by another session is no acknowledgement", edit: acknowledgedBy(func(a *AcquireAcknowledgement) {
			a.Session = "ses-old"
		}), want: unacknowledged},
		{name: "a running worker waits for its manager's acknowledgement", edit: func(r *AcquireRequest) {
			r.Within, r.Claims = issue, []AcquireClaim{implementer, architect}
		}, want: unacknowledged},
		{name: "the taking tree's own plan given ahead stands", edit: func(r *AcquireRequest) {
			r.PlannedBy = []string{tree}
		}, want: AcquireDecision{Outcome: AcquireTake}},
		{name: "open children need include_children", edit: func(r *AcquireRequest) {
			r.Children = []string{"ACME-3", "ACME-4"}
		}, want: AcquireDecision{Outcome: AcquireChildren, Holder: "ACME-3, ACME-4"}},
		{name: "a takeover's open children need include_children too", edit: func(r *AcquireRequest) {
			r.PlannedBy, r.Children = []string{issue}, []string{"ACME-3"}
		}, want: AcquireDecision{Outcome: AcquireChildren, Holder: "ACME-3"}},
		{name: "include_children takes them in", edit: func(r *AcquireRequest) {
			r.Children, r.IncludeChildren = []string{"ACME-3"}, true
		}, want: AcquireDecision{Outcome: AcquireTake}},
		{name: "a waiting take-in fences a second taker", edit: func(r *AcquireRequest) {
			r.Pending = "ACME-9"
		}, want: AcquireDecision{Outcome: AcquirePending, Holder: "the take-in of ACME-2 into the tree of ACME-9"}},
		{name: "a member of the taking tree is taken already", edit: func(r *AcquireRequest) {
			r.Within, r.Claims = tree, []AcquireClaim{architect}
		}, want: AcquireDecision{Outcome: AcquireTaken}},
		{name: "done work is not taken", edit: func(r *AcquireRequest) {
			r.Done = true
		}, want: AcquireDecision{Outcome: AcquireClosed, Holder: "ACME-2 is done"}},
	}
}

func TestAcquireDecidesTakeInAndTakeover(t *testing.T) {
	t.Parallel()
	for _, row := range acquireRows() {
		t.Run(row.name, func(t *testing.T) {
			if got := Acquire(row.request()); got != row.want {
				t.Fatalf("Acquire = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestAcknowledgementRequiresTheCurrentRevisionAndALiveStartedManager(t *testing.T) {
	t.Parallel()
	live := AcquireClaim{Issue: acquireIssue, Role: Architect, Session: "ses-b", Live: true, Kind: AcquireManages}
	failed, unstarted, worker := live, live, live
	failed.Session, failed.Live = "ses-f", false
	unstarted.Session, unstarted.Unstarted = "ses-u", true
	worker.Session, worker.Kind = "ses-w", AcquireWorks
	r := AcquireRequest{Issue: acquireIssue, Tree: acquireTree, Revision: 3, Claims: []AcquireClaim{live, failed, unstarted, worker}}
	for _, tc := range []struct {
		name, session string
		revision      uint64
		want          AcknowledgeOutcome
	}{
		{"current manager", "ses-b", 3, AcknowledgeRecord},
		{"earlier revision", "ses-b", 2, AcknowledgeStale},
		{"future revision", "ses-b", 4, AcknowledgeStale},
		{"freshness comes first", "ses-other", 2, AcknowledgeStale},
		{"failed manager", "ses-f", 3, AcknowledgeNotManager},
		{"unstarted manager", "ses-u", 3, AcknowledgeNotManager},
		{"worker", "ses-w", 3, AcknowledgeNotManager},
		{"unrelated session", "ses-other", 3, AcknowledgeNotManager},
		{"empty session", "", 3, AcknowledgeNotManager},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AcknowledgeTakeover(r, tc.session, tc.revision); got != tc.want {
				t.Fatalf("AcknowledgeTakeover(session %q, revision %d) = %s, want %s", tc.session, tc.revision, got, tc.want)
			}
		})
	}
}

func TestATakenInIssueStartsOnlyFromItsSelectedPlan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ takenIn, selected, want bool }{
		{false, false, true}, {false, true, true}, {true, false, false}, {true, true, true},
	} {
		if got := TakenInMayStart(row.takenIn, row.selected); got != row.want {
			t.Errorf("TakenInMayStart(%v, %v) = %v, want %v", row.takenIn, row.selected, got, row.want)
		}
	}
}

// claimRow is one row of the table of subset claims: its edit of ACME-1's claim of tasks a and b of
// ACME-2, a child of ACME-1 that the tree of ACME-5 manages, and the decision Claim makes of it.
type claimRow struct {
	name string
	edit func(*ClaimRequest)
	want ClaimDecision
}

func (row claimRow) request() ClaimRequest {
	r := ClaimRequest{Issue: acquireIssue, Tree: acquireTree, Within: "ACME-5", TreeChain: []string{acquireTree},
		IssueChain: []string{acquireIssue, acquireTree}, Tasks: []ClaimTask{
			{ID: "a", State: "waiting", Found: true},
			{ID: "b", State: "running", Found: true, AwaitsAgent: true},
		}}
	if row.edit != nil {
		row.edit(&r)
	}
	return r
}

func claimRows() []claimRow {
	return []claimRow{
		{name: "a ready task at no act and one waiting for its agent are claimed", want: ClaimDecision{Outcome: ClaimTake}},
		{name: "a sibling branch is in the composition", edit: func(r *ClaimRequest) {
			r.TreeChain, r.IssueChain = []string{"ACME-6", "ACME-1"}, []string{acquireIssue, "ACME-1"}
		}, want: ClaimDecision{Outcome: ClaimTake}},
		{name: "a parent is in the composition", edit: func(r *ClaimRequest) {
			r.TreeChain, r.IssueChain = []string{"ACME-6", acquireIssue}, []string{acquireIssue}
		}, want: ClaimDecision{Outcome: ClaimTake}},
		{name: "an issue of another Dispatch tree is outside the composition", edit: func(r *ClaimRequest) {
			r.IssueChain = []string{acquireIssue, "ACME-9"}
		}, want: ClaimDecision{Outcome: ClaimOutside, Holder: "ACME-2 is outside the composition of the tree of ACME-1"}},
		{name: "an issue with no recorded ancestry is outside it", edit: func(r *ClaimRequest) {
			r.IssueChain = nil
		}, want: ClaimDecision{Outcome: ClaimOutside, Holder: "ACME-2 is outside the composition of the tree of ACME-1"}},
		{name: "work the claiming tree manages is its own", edit: func(r *ClaimRequest) {
			r.Within = acquireTree
		}, want: ClaimDecision{Outcome: ClaimTaken}},
		{name: "done work is not claimed", edit: func(r *ClaimRequest) {
			r.Done = true
		}, want: ClaimDecision{Outcome: ClaimClosed, Holder: "ACME-2 is done"}},
		{name: "a waiting take-in of the source fences the claim", edit: func(r *ClaimRequest) {
			r.Pending = "ACME-9"
		}, want: ClaimDecision{Outcome: ClaimPending, Holder: "the take-in of ACME-2 into the tree of ACME-9"}},
		{name: "a task the selected plan does not hold is missing", edit: func(r *ClaimRequest) {
			r.Tasks[1].Found = false
		}, want: ClaimDecision{Outcome: ClaimMissing, Task: "b", Holder: "the selected plan of ACME-2 has no task b"}},
		{name: "another operation's claim holds the task", edit: func(r *ClaimRequest) {
			r.Tasks[1].Claim = "the claim 5b1e0c7a of the tree of ACME-9"
		}, want: ClaimDecision{Outcome: ClaimHeld, Task: "b", Holder: "the claim 5b1e0c7a of the tree of ACME-9"}},
		{name: "a start of the task that runs now holds it", edit: func(r *ClaimRequest) {
			r.Tasks[0].Acting = "the start of the implementer of ACME-2, which runs now"
		}, want: ClaimDecision{Outcome: ClaimHeld, Task: "a", Holder: "the start of the implementer of ACME-2, which runs now"}},
		{name: "a running task's worker keeps it, and the whole subset is refused", edit: func(r *ClaimRequest) {
			r.Tasks[1].AwaitsAgent, r.Tasks[1].Ran = false, true
		}, want: ClaimDecision{Outcome: ClaimHeld, Task: "b", Holder: "task b of ACME-2, which is running"}},
		{name: "a task whose step ran is not claimed again at no act", edit: func(r *ClaimRequest) {
			r.Tasks[0].Ran = true
		}, want: ClaimDecision{Outcome: ClaimHeld, Task: "a", Holder: "task a of ACME-2, which is waiting"}},
		{name: "a finished task is not claimed", edit: func(r *ClaimRequest) {
			r.Tasks[0].State = "done"
		}, want: ClaimDecision{Outcome: ClaimHeld, Task: "a", Holder: "task a of ACME-2, which is done"}},
		{name: "a task with unmet needs is not ready", edit: func(r *ClaimRequest) {
			r.Tasks[0].Unmet = []string{"c", "d"}
		}, want: ClaimDecision{Outcome: ClaimNotReady, Task: "a", Holder: "task a of ACME-2 needs c, d"}},
		{name: "the first task that cannot be claimed is named", edit: func(r *ClaimRequest) {
			r.Tasks[0].Unmet = []string{"c"}
			r.Tasks[1].Found = false
		}, want: ClaimDecision{Outcome: ClaimNotReady, Task: "a", Holder: "task a of ACME-2 needs c"}},
	}
}

func TestClaimDecidesAReadySubsetWithoutTheSourcePlan(t *testing.T) {
	t.Parallel()
	for _, row := range claimRows() {
		t.Run(row.name, func(t *testing.T) {
			if got := Claim(row.request()); got != row.want {
				t.Fatalf("Claim = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestAClaimThatWaitsForDispatchHoldsTheSourceStart(t *testing.T) {
	t.Parallel()
	if ClaimedMayStart(true) || !ClaimedMayStart(false) {
		t.Fatalf("ClaimedMayStart(pending) = %t, ClaimedMayStart(none) = %t; want false and true", ClaimedMayStart(true), ClaimedMayStart(false))
	}
}
