package projection

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// treeRoot is a tree's own root as the two tests here record one: a labelled issue whose key is
// its own tree, ranked by that key so the waiting line's order is the keys' own (lineIssue).
func treeRoot(key, status string, stands phase.Phase) record.Issue {
	return lineIssue(key, key, status, stands, key)
}

// slotlessPastReview is the daemon's own rule with no slot kept in accepting, retro or merging: a
// rule under which work past its review runs, or stops, on no row, which is where the ladder's
// at_work and task_stopped are read (record.HeldAtWork, record.HeldTaskStopped). The daemon's own
// rule keeps a row in each of those phases. Its phases are a copy, so no change reaches
// record.MainRule's own.
func slotlessPastReview() record.SlotRule {
	rule := record.MainRule
	rule.Name = "main with no slot past the review"
	rule.KeepsSlotIn = slices.DeleteFunc(slices.Clone(rule.KeepsSlotIn), record.PastReviewSlotPhase)
	return rule
}

// treeMember is an issue inside tree, hanging under parent: the shape every word of the ladder
// but label_off is read over.
func treeMember(key, tree, parent, status string, stands phase.Phase) record.Issue {
	issue := lineIssue(key, tree, status, stands, key)
	issue.Parent = record.ParentOf(parent)
	return issue
}

// openGate is a root's design gate with a person's approval standing on its current version,
// given at approvedAt: the gate of a tree whose work may run (record.TreeGate.Open), and the
// moment the line reads as the root's own work coming back (record.TreeGate.OpenedAt).
func openGate(root string, approvedAt time.Time) map[record.DesignStep]record.DesignGate {
	approved := 1
	return map[record.DesignStep]record.DesignGate{record.DesignStepSpec: {Issue: root, Step: record.DesignStepSpec,
		ArtifactID: "artifact-" + root, LatestVersion: 1, ApprovedVersion: &approved,
		ApprovedMark: record.EventMark{Seq: 7, At: approvedAt}, EverOpened: true}}
}

// shutGate is a root's design gate at a version later than the one a person approved: shut now,
// and open once, so the root's own record says this generation has run and it is no root still
// waiting for its tree to be opened (record.QueuedRoot).
func shutGate(root string) map[record.DesignStep]record.DesignGate {
	approved := 1
	return map[record.DesignStep]record.DesignGate{record.DesignStepSpec: {Issue: root, Step: record.DesignStepSpec,
		ArtifactID: "artifact-" + root, LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true}}
}

// C1 of dispatch://INFRA-3107: every issue of the project the daemon's record holds in the
// workflow stands in admission.active, in admission.waiting or in admission.held, and no issue
// stands in held and in one of the other two. The fixture carries one issue for each word of the
// ladder (record.HeldReasons, which the test walks) — a member of a tree whose root's request for
// new work waits for its merge read, a member of a closed tree, a member of a
// parked tree, a root whose label is off, a root whose Dispatch chain reaches another live root,
// a member of a tree whose root waits on a person, a parent that holds a phase start while a child
// of it is open (awaiting_children), a member under a shut design gate, a child an unfinished
// Dispatch link holds, a parent whose own children are still open, a parent held before its
// retro for the issue beneath it, a task stopped in its merge, an issue in merging that nothing
// holds, a merged issue in verifying whose close waits (record.HeldCloseWaits), and an issue
// none of the others is true of. Under the daemon's own rule the issue in merging and the task
// stopped there keep a row and stand in active; under a rule that keeps no slot past the review
// they read at_work and task_stopped (record.HeldAtWork, record.HeldTaskStopped). The ready child
// beneath the merging issue stands in the waiting line under both rules.
//
// Five controls stand beside them, each an issue that must take no held row: a slot holder, a
// root a person answered, which waits in the line on no row since a person's wait reserves none,
// and three of the running tree's ordinary shapes, which the disjointness of the lists turns on, each
// in the state the admission pass leaves it in: a root whose design gate is shut holds its slot
// and stands in active, and a root whose children go first and one an unfinished link holds have
// each given their slot back for that wait (admit.releaseSlotsForWaits) and stand in waiting, with
// no word against any of them. A held list built from the ladder alone, rather than from the issues
// the slots and the line leave behind, would give all three a word and claim the daemon runs
// nothing of a tree it is running. The root still waiting on its person holds no row either, and
// reads root_awaiting_person in held.
//
// admission.blocked is read as well: it keeps its own rows and its overlaps with the lists, so
// the child a link holds keeps its row there while it stands in held, and the two roots that gave
// their slot back for a wait keep theirs there while they stand in waiting.
func TestEveryIssueInTheWorkflowHasAPlace(t *testing.T) {
	opened := projectedAt.Add(-time.Hour)
	answeredAt := projectedAt.Add(-30 * time.Minute)
	releasedAt := projectedAt.Add(-45 * time.Minute)

	// A tree a person closed and a tree a person parked. Neither root is in the workflow, so
	// neither is a candidate for a word of its own, and each holds its member where it stands.
	closedRoot := treeRoot("LEGION-100", "done", phase.Done)
	closedMember := treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)
	parkedRoot := treeRoot("LEGION-110", "backlog", phase.Admitted)
	parkedMember := treeMember("LEGION-111", "LEGION-110", "LEGION-110", "todo", phase.Admitted)
	// A root the record says the Legion label is off: nothing hands it to the daemon.
	unlabelled := treeRoot("LEGION-120", "todo", phase.Admitted)
	unlabelled.HandedOver = false
	// A root waiting for its tree to be opened, which is a live tree already, and the root whose
	// Dispatch chain reaches it: that one is the first tree's unreleased work.
	queuedRoot := treeRoot("LEGION-130", "todo", phase.Admitted)
	underQueued := treeRoot("LEGION-140", "todo", phase.Admitted)
	underQueued.Parent, underQueued.Ancestry = record.ParentOf("LEGION-130"), []string{"LEGION-130"}
	// A root that handed work to a person, holding no row since its wait reserves none, and a
	// member of its tree: the daemon starts no issue of the tree before that root resumes. The
	// root's gate stands open, so the word its member reads is the wait and nothing else.
	askingRoot := treeRoot("LEGION-150", "in_progress", phase.AwaitingPerson)
	askingRoot.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
	askingMember := treeMember("LEGION-151", "LEGION-150", "LEGION-150", "todo", phase.Admitted)
	// A root at admitted whose architect is revising the design, holding its slot under a shut
	// gate, and a member of its tree.
	gatedRoot := treeRoot("LEGION-160", "todo", phase.Admitted)
	gatedMember := treeMember("LEGION-161", "LEGION-160", "LEGION-160", "todo", phase.Admitted)
	// A running tree under an open gate: its root waits for the one open child Dispatch shows
	// under it, so the admission pass has taken its slot back for that wait and marked it
	// (record.Issue.ReleasedForWaitAt). The merging member, LEGION-172, holds an active slot
	// under the daemon's rule and reads at_work under the rule that keeps no slot past review.
	// The ready child beneath it, LEGION-173, waits for admission under either rule. The
	// implementing member with no slot is unclassified, and the one with a slot is active.
	// The verifying member reads close_waits under both rules.
	openRoot := treeRoot("LEGION-170", "todo", phase.Admitted)
	openRoot.ReleasedForWaitAt = &releasedAt
	blockedChild := treeMember("LEGION-171", "LEGION-170", "LEGION-170", "todo", phase.Admitted)
	merging := treeMember("LEGION-172", "LEGION-170", "LEGION-170", "needs_review", phase.Merging)
	beneathMerging := treeMember("LEGION-173", "LEGION-170", "LEGION-172", "todo", phase.Admitted)
	unplaced := treeMember("LEGION-174", "LEGION-170", "LEGION-170", "in_progress", phase.Implementing)
	slotHolder := treeMember("LEGION-175", "LEGION-170", "LEGION-170", "in_progress", phase.Implementing)
	verifyingMember := treeMember("LEGION-176", "LEGION-170", "LEGION-170", "testing", phase.Verifying)
	// A second running tree, whose root an unfinished Dispatch link names, so the pass has taken
	// its slot back for that wait as well, and whose member waits for a child nobody has released.
	linkedRoot := treeRoot("LEGION-180", "todo", phase.Admitted)
	linkedRoot.ReleasedForWaitAt = &releasedAt
	parentOfOpen := treeMember("LEGION-181", "LEGION-180", "LEGION-180", "todo", phase.Admitted)
	// A root a person answered, which waits in the line on no row: its wait gave none back to keep.
	answeredRoot := treeRoot("LEGION-190", "in_progress", phase.AwaitingPerson)
	answeredRoot.Awaiting = &record.Awaiting{Ask: "ask-q", AnsweredAt: &answeredAt, AnsweredBy: record.AnsweredByAsk,
		Since: record.EventMark{Seq: 5}}
	// A root held before its retro for its child at work, and a root whose task was stopped in
	// its merge. The parent held for its child gives up its slot even with a binding. The
	// stopped root keeps its row in merging under the daemon's own rule, and holds none under a
	// rule that keeps none past the review.
	heldParent := treeRoot("LEGION-195", "needs_review", phase.Held)
	heldParent.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	childAtWork := treeMember("LEGION-196", "LEGION-195", "LEGION-195", "in_progress", phase.Implementing)
	stoppedTask := treeRoot("LEGION-197", "needs_review", phase.Held)
	stoppedTask.Hold = &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}
	// A running tree under an open gate whose sub-parent held a phase start because a child of it
	// is still open: it stands in awaiting_children, holding no slot, and its held-by is that open
	// child, LEGION-187, which Dispatch shows at todo under it (record.LineFacts.StartedParentWaits).
	waitingRoot := treeRoot("LEGION-185", "todo", phase.Admitted)
	waitingParent := treeMember("LEGION-186", "LEGION-185", "LEGION-185", "in_progress", phase.AwaitingChildren)
	waitingParent.ChildrenWait = &record.ChildrenWait{Start: phase.Reviewing, Since: releasedAt}
	// A root a person closed and then asked new work of, at done with the status todo, under the
	// linger its close armed, whose request waits for the read of its earlier merge
	// (record.Issue.MergeReadWaits), and a member of its tree: nothing of that tree opens before the
	// read's answer places the root, so the member reads root_merge_read. The root itself stands at
	// done, which the workflow holds no longer, so it takes no row.
	readingRoot := treeRoot("LEGION-198", "todo", phase.Done)
	readingRoot.LingerUntil, readingRoot.MergeReadWaits = &releasedAt, true
	readingMember := treeMember("LEGION-199", "LEGION-198", "LEGION-198", "todo", phase.Admitted)

	store := projectionStore{
		issues: []record.Issue{closedRoot, closedMember, parkedRoot, parkedMember, unlabelled, queuedRoot, underQueued,
			askingRoot, askingMember, gatedRoot, gatedMember, openRoot, blockedChild, merging, beneathMerging, unplaced,
			slotHolder, verifyingMember, linkedRoot, parentOfOpen, answeredRoot, heldParent, childAtWork, stoppedTask, waitingRoot, waitingParent,
			readingRoot, readingMember},
		slots: []record.Slot{
			{Issue: "LEGION-160", Index: 1, AdmittedAt: projectedAt},
			{Issue: "LEGION-172", Index: 2, AdmittedAt: projectedAt},
			{Issue: "LEGION-175", Index: 3, AdmittedAt: projectedAt},
			{Issue: "LEGION-196", Index: 6, AdmittedAt: projectedAt},
			{Issue: "LEGION-197", Index: 7, AdmittedAt: projectedAt},
		},
		lifecycles: []string{"LEGION-150", "LEGION-160", "LEGION-170", "LEGION-180", "LEGION-185", "LEGION-190", "LEGION-195", "LEGION-197"},
		gates: map[string]map[record.DesignStep]record.DesignGate{
			"LEGION-150": openGate("LEGION-150", opened),
			"LEGION-160": shutGate("LEGION-160"),
			"LEGION-170": openGate("LEGION-170", opened),
			"LEGION-180": openGate("LEGION-180", opened),
			"LEGION-185": openGate("LEGION-185", opened),
			"LEGION-195": openGate("LEGION-195", opened),
			"LEGION-197": openGate("LEGION-197", opened),
		},
		// The mirror names a Dispatch parent only where this fixture means the children-first
		// rule or a started parent's wait to read one: the child a link holds, which is the open
		// child of its tree's root, the child nobody has released, which is the open child of its
		// own parent, and the open child the parent in awaiting_children waits on. A row
		// with no parent is Dispatch's own answer that the issue hangs under nothing.
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-130", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-903"}},
			{Key: "LEGION-171", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}, Parent: "LEGION-170"},
			{Key: "LEGION-180", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-901"}},
			{Key: "LEGION-182", Project: "LEGION", Status: "backlog", Parent: "LEGION-181"},
			{Key: "LEGION-187", Project: "LEGION", Status: "todo", Parent: "LEGION-186"},
			{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
			{Key: "LEGION-901", Project: "LEGION", Status: "todo"},
			{Key: "LEGION-903", Project: "LEGION", Status: "todo"},
		},
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}

	wantHeld := []api.HeldIssue{
		{Issue: "LEGION-101", Reason: record.HeldTreeClosed, HeldBy: []string{"LEGION-100"}},
		{Issue: "LEGION-111", Reason: record.HeldTreeParked, HeldBy: []string{"LEGION-110"}},
		{Issue: "LEGION-120", Reason: record.HeldLabelOff},
		{Issue: "LEGION-140", Reason: record.HeldAncestry, HeldBy: []string{"LEGION-130"}},
		{Issue: "LEGION-150", Reason: record.HeldRootAwaitingPerson, HeldBy: []string{"LEGION-150"}},
		{Issue: "LEGION-151", Reason: record.HeldRootAwaitingPerson, HeldBy: []string{"LEGION-150"}},
		{Issue: "LEGION-161", Reason: record.HeldDesignGate, HeldBy: []string{"LEGION-160"}},
		{Issue: "LEGION-171", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		{Issue: "LEGION-174", Reason: record.HeldUnclassified},
		{Issue: "LEGION-176", Reason: record.HeldCloseWaits},
		{Issue: "LEGION-181", Reason: record.HeldChildrenFirst, HeldBy: []string{"LEGION-182"}},
		{Issue: "LEGION-186", Reason: record.HeldAwaitingChildren, HeldBy: []string{"LEGION-187"}},
		{Issue: "LEGION-195", Reason: record.HeldChildrenBeforeRetro, HeldBy: []string{"LEGION-196"}},
		{Issue: "LEGION-199", Reason: record.HeldRootMergeRead, HeldBy: []string{"LEGION-198"}},
	}
	if !reflect.DeepEqual(got.Admission.Held, wantHeld) {
		t.Fatalf("admission.held = %#v, want %#v", got.Admission.Held, wantHeld)
	}

	// The merging member and the stopped merge keep their rows under the daemon's own rule.
	// Neither root that waits on a person nor the root waiting for its first slot holds a row.
	wantActive := []string{"LEGION-160", "LEGION-172", "LEGION-175", "LEGION-196", "LEGION-197"}
	if !reflect.DeepEqual(got.Admission.Active, wantActive) {
		t.Fatalf("admission.active = %#v, want %#v: every issue holding a slot row, the roots a hold keeps out of the line among them, and neither root that gave its slot back for a wait or waits on a person",
			got.Admission.Active, wantActive)
	}
	// The root at admitted waiting for its first slot comes first; then the two roots that gave
	// their slot back for a wait and the root a person answered, the work that came back, oldest
	// first; the root awaiting promotion and the ready child follow them.
	wantWaiting := []string{"LEGION-185", "LEGION-170", "LEGION-180", "LEGION-190", "LEGION-130", beneathMerging.Key}
	if !reflect.DeepEqual(got.Admission.Waiting, wantWaiting) {
		t.Fatalf("admission.waiting = %#v, want %#v", got.Admission.Waiting, wantWaiting)
	}

	// Under a rule that keeps no slot past the review, the issue in merging and the task stopped
	// there hold no row, and each reads the word that speaks of an issue keeping none where it
	// stands; every other list and word stays as the daemon's own rule reads it.
	slotless := store
	slotless.slots = slices.DeleteFunc(slices.Clone(store.slots), func(slot record.Slot) bool {
		return slot.Issue == "LEGION-172" || slot.Issue == "LEGION-197"
	})
	pastReview, err := Project(context.Background(), Inputs{Store: slotless, Project: "LEGION", Now: projectedAt, SlotRule: slotlessPastReview()})
	if err != nil {
		t.Fatalf("Project under %q: %v", slotlessPastReview().Name, err)
	}
	wantPastReview := slices.Clone(wantHeld)
	wantPastReview = slices.Insert(wantPastReview, slices.IndexFunc(wantPastReview, func(row api.HeldIssue) bool { return row.Issue == unplaced.Key }),
		api.HeldIssue{Issue: "LEGION-172", Reason: record.HeldAtWork})
	wantPastReview = slices.Insert(wantPastReview, slices.IndexFunc(wantPastReview, func(row api.HeldIssue) bool { return row.Issue == readingMember.Key }),
		api.HeldIssue{Issue: "LEGION-197", Reason: record.HeldTaskStopped})
	if !reflect.DeepEqual(pastReview.Admission.Held, wantPastReview) {
		t.Fatalf("under %q admission.held = %#v, want %#v", slotlessPastReview().Name, pastReview.Admission.Held, wantPastReview)
	}
	if want := []string{"LEGION-160", "LEGION-175", "LEGION-196"}; !reflect.DeepEqual(pastReview.Admission.Active, want) {
		t.Fatalf("under %q admission.active = %#v, want %#v", slotlessPastReview().Name, pastReview.Admission.Active, want)
	}
	if !reflect.DeepEqual(pastReview.Admission.Waiting, wantWaiting) {
		t.Fatalf("under %q admission.waiting = %#v, want %#v", slotlessPastReview().Name, pastReview.Admission.Waiting, wantWaiting)
	}
	// The fixture carries each word of the ladder across the two rules, so a word added to it
	// with no issue here fails rather than leaving the claim above false.
	for _, word := range record.HeldReasons {
		if !slices.ContainsFunc(wantPastReview, func(row api.HeldIssue) bool { return row.Reason == word }) {
			t.Errorf("the fixture carries no issue that reads %s (record.HeldReasons)", word)
		}
	}

	for _, state := range []api.State{got, pastReview} {
		held := make([]string, 0, len(state.Admission.Held))
		for _, row := range state.Admission.Held {
			held = append(held, row.Issue)
		}
		for _, issue := range store.issues {
			if !record.InWorkflow(issue) {
				continue
			}
			active, waiting := slices.Contains(state.Admission.Active, issue.Key), slices.Contains(state.Admission.Waiting, issue.Key)
			if standing := slices.Contains(held, issue.Key); !standing && !active && !waiting {
				t.Errorf("%s stands in none of active, waiting and held, though the record holds it in the workflow", issue.Key)
			} else if standing && (active || waiting) {
				t.Errorf("%s stands in held and in active or waiting: the held list names no issue either of the two names", issue.Key)
			}
		}
		// The overlap the contract allows is an issue holding a slot whose work came back. No
		// issue here is one: the root a person answered holds no row, since its wait gave none back
		// to keep, and waits in the line alone.
		for _, key := range state.Admission.Active {
			if slices.Contains(state.Admission.Waiting, key) {
				t.Errorf("%s stands in active and in waiting: no holder here has work that came back", key)
			}
		}

		// heldBy is nil, not an empty array, for reasons that name no blocking issue.
		// The wire answer omits it in those cases.
		for _, row := range state.Admission.Held {
			wire, err := json.Marshal(row)
			if err != nil {
				t.Fatalf("marshal the held row of %s: %v", row.Issue, err)
			}
			holds := !slices.Contains([]record.HeldReason{record.HeldLabelOff, record.HeldTaskStopped, record.HeldAtWork, record.HeldCloseWaits, record.HeldUnclassified}, row.Reason)
			if (row.HeldBy != nil) != holds || strings.Contains(string(wire), `"heldBy"`) != holds {
				t.Errorf("the held row of %s reads %s, want heldBy carried %t under the word %s", row.Issue, wire, holds, row.Reason)
			}
		}
	}

	// admission.blocked keeps its rows and its overlaps with the lists: the child a link holds
	// stands in held, and the root whose own first phase waits for its open child and the root an
	// unfinished link names stand in waiting, having given their slot back for that wait. The
	// parent in awaiting_children stands in held and in blocked with its open child
	// (blockers.ChildRows).
	wantBlocked := []api.BlockedIssue{
		{Issue: "LEGION-130", BlockedBy: []string{"LEGION-903"}},
		{Issue: "LEGION-170", BlockedBy: []string{"LEGION-171"}},
		{Issue: "LEGION-171", BlockedBy: []string{"LEGION-900"}},
		{Issue: "LEGION-180", BlockedBy: []string{"LEGION-901"}},
		{Issue: "LEGION-181", BlockedBy: []string{"LEGION-182"}},
		{Issue: "LEGION-186", BlockedBy: []string{"LEGION-187"}},
	}
	if !reflect.DeepEqual(got.Admission.Blocked, wantBlocked) {
		t.Fatalf("admission.blocked = %#v, want %#v", got.Admission.Blocked, wantBlocked)
	}
}

// wordFor is the held row the projected state gives one issue: the word for why nothing of it
// runs and the issues that hold it (heldRow).
func wordFor(t *testing.T, store projectionStore, key string) api.HeldIssue {
	t.Helper()
	state, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	return heldRow(t, state, key)
}

// heldRow is the row of admission.held that state gives key. It fails where the issue stands in
// no held row at all, and says where it stands instead, because that is the other way a case of
// the ladder can go wrong.
func heldRow(t *testing.T, state api.State, key string) api.HeldIssue {
	t.Helper()
	for _, row := range state.Admission.Held {
		if row.Issue == key {
			return row
		}
	}
	t.Fatalf("%s stands in no held row; held = %#v, active = %v, waiting = %v",
		key, state.Admission.Held, state.Admission.Active, state.Admission.Waiting)
	return api.HeldIssue{}
}

// The word one issue reads is the first word of the ladder that is true of it, and not whichever
// hold a reader noticed first (C1 of dispatch://INFRA-3107). Each case below makes two of the
// words true of one issue at once and requires the earlier one, so the order itself is what is
// proved rather than each clause on its own; the last case is the control, an issue one word only
// is true of, which must read that word whatever the order says.
func TestTheHeldReasonIsTheFirstThatIsTrue(t *testing.T) {
	opened := projectedAt.Add(-time.Hour)
	lingering, expired := projectedAt.Add(time.Hour), projectedAt.Add(-time.Hour)
	openRoot := treeRoot("LEGION-1", "todo", phase.Admitted)
	slotted := []record.Slot{{Issue: "LEGION-1", Index: 0, AdmittedAt: projectedAt}}

	// A root parked in backlog whose linger is still running, and the same root once it has run
	// out. The two cases differ in nothing but the deadline against the moment the pass reads the
	// record (record.LineFacts.Now), and they are here because that moment is the one fact of the
	// ladder a clock decides: every park arms a linger (the workflow's beginLinger) and nothing
	// but a re-admission or a request on the root clears it, so a word that read Issue.Lingers
	// instead would give every parked tree's member tree_closed for ever and leave tree_parked
	// unreachable.
	parkedWithLinger := func(until time.Time) projectionStore {
		root := treeRoot("LEGION-1", "backlog", phase.Admitted)
		root.LingerUntil = &until
		return projectionStore{issues: []record.Issue{root,
			treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)}}
	}

	for _, tc := range []struct {
		name  string
		store projectionStore
		issue string
		want  api.HeldIssue
	}{
		{
			// root_merge_read before tree_closed: the root's linger still runs, which tree_closed
			// reads, and its request for new work waits for the read of its earlier merge, which
			// is what ends the hold, not the linger.
			name: "a root whose request waits for its merge read while its linger runs",
			store: projectionStore{issues: []record.Issue{func() record.Issue {
				root := treeRoot("LEGION-1", "todo", phase.Done)
				root.LingerUntil, root.MergeReadWaits = &lingering, true
				return root
			}(), treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)}},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldRootMergeRead, HeldBy: []string{"LEGION-1"}},
		},
		{
			// The control: a merge read whose request a person withdrew by moving the root to
			// backlog, while its linger runs, holds nothing the read's answer ends; the linger is
			// what tree_closed names.
			name: "a root moved to backlog while its merge read stands",
			store: projectionStore{issues: []record.Issue{func() record.Issue {
				root := treeRoot("LEGION-1", "backlog", phase.Done)
				root.LingerUntil, root.MergeReadWaits = &lingering, true
				return root
			}(), treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)}},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldTreeClosed, HeldBy: []string{"LEGION-1"}},
		},
		{
			// tree_closed before design_gate: the daemon starts no issue of a closed tree, whatever
			// its gate says.
			name: "a closed tree under a shut gate",
			store: projectionStore{
				issues: []record.Issue{treeRoot("LEGION-1", "done", phase.Done),
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)},
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": shutGate("LEGION-1")},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldTreeClosed, HeldBy: []string{"LEGION-1"}},
		},
		{
			// tree_parked before dispatch_blocker: the link would hold the child where it stands
			// if its tree ran, and its tree is stopped.
			name: "a parked tree with an unfinished Dispatch link",
			store: projectionStore{
				issues: []record.Issue{treeRoot("LEGION-1", "backlog", phase.Admitted),
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)},
				mirror: []record.DispatchIssueRow{
					{Key: "LEGION-2", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
					{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
				},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldTreeParked, HeldBy: []string{"LEGION-1"}},
		},
		{
			// label_off before ancestry: nothing hands such a root to Legion, so the release that
			// would bring it into the tree its chain reaches is not what holds it.
			name: "a root whose label is off whose chain reaches a live root",
			store: projectionStore{issues: []record.Issue{func() record.Issue {
				root := treeRoot("LEGION-1", "todo", phase.Admitted)
				root.HandedOver = false
				root.Parent, root.Ancestry = record.ParentOf("LEGION-9"), []string{"LEGION-9"}
				return root
			}(), treeRoot("LEGION-9", "todo", phase.Admitted)}},
			issue: "LEGION-1",
			want:  api.HeldIssue{Issue: "LEGION-1", Reason: record.HeldLabelOff},
		},
		{
			// root_awaiting_person before design_gate: the daemon starts no issue of such a tree
			// before the root resumes, which comes before anything its architect does to the
			// design.
			name: "a root that waits on a person whose gate is also shut",
			store: projectionStore{
				issues: []record.Issue{func() record.Issue {
					root := treeRoot("LEGION-1", "in_progress", phase.AwaitingPerson)
					root.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
					return root
				}(), treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)},
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": shutGate("LEGION-1")},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldRootAwaitingPerson, HeldBy: []string{"LEGION-1"}},
		},
		{
			name: "a Dispatch link holds a child whose parent is merging",
			store: projectionStore{
				issues: []record.Issue{openRoot,
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "needs_review", phase.Merging),
					treeMember("LEGION-3", "LEGION-1", "LEGION-2", "todo", phase.Admitted)},
				slots:      slotted,
				lifecycles: []string{"LEGION-1"},
				gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
				mirror: []record.DispatchIssueRow{
					{Key: "LEGION-3", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
					{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
				},
			},
			issue: "LEGION-3",
			want:  api.HeldIssue{Issue: "LEGION-3", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		},
		{
			// dispatch_blocker before children_first: the child waits on both, and the link is
			// read first, so the row names the issue a person can close rather than the child
			// nobody has released.
			name: "a child a link holds whose own children are open",
			store: projectionStore{
				issues: []record.Issue{openRoot,
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)},
				slots:      slotted,
				lifecycles: []string{"LEGION-1"},
				gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
				mirror: []record.DispatchIssueRow{
					{Key: "LEGION-2", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
					{Key: "LEGION-3", Project: "LEGION", Status: "backlog", Parent: "LEGION-2"},
					{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
				},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		},
		{
			name:  "a member of a parked tree whose linger is still running",
			store: parkedWithLinger(lingering),
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldTreeClosed, HeldBy: []string{"LEGION-1"}},
		},
		{
			name:  "a member of a parked tree whose linger has run out",
			store: parkedWithLinger(expired),
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldTreeParked, HeldBy: []string{"LEGION-1"}},
		},
		{
			// C2: none of the other words is true of an issue at work in a running tree that holds
			// no slot, and the pass names it nowhere. It takes a row all the same, so that a
			// reader can see the gap is in the words and not in the list.
			name: "an issue the pass names nowhere",
			store: projectionStore{
				issues: []record.Issue{openRoot,
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "in_progress", phase.Implementing)},
				slots:      slotted,
				lifecycles: []string{"LEGION-1"},
				gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldUnclassified},
		},
		{
			// The control: one word only is true of this member — its tree runs, its root holds
			// its slot and waits on nobody, no link and no child holds it, no ancestor above it
			// is accepted and it keeps a slot where it stands — so the order decides nothing and
			// it must read that word.
			name: "a member under a shut gate and nothing else",
			store: projectionStore{
				issues: []record.Issue{treeRoot("LEGION-1", "todo", phase.Admitted),
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)},
				slots:      slotted,
				lifecycles: []string{"LEGION-1"},
				gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": shutGate("LEGION-1")},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldDesignGate, HeldBy: []string{"LEGION-1"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := wordFor(t, tc.store, tc.issue); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the held row of %s = %#v, want %#v", tc.issue, got, tc.want)
			}
		})
	}
}
