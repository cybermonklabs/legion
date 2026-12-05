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

// C1 of dispatch://INFRA-3107, read on Dispatch's chain (R21 of dispatch://INFRA-3320): every
// issue of the project in Legion's work stands in admission.active, in admission.waiting or in
// admission.held, and no issue stands in held and in one of the other two. The fixture carries
// one issue for each word of the ladder the chain still gives (record.HeldReasons, which the test
// walks) — an issue whose chain the copy cannot show (its parent has no row), a root whose label
// is off, an issue whose parent is on the backlog under a root at work, an issue under a root
// that waits on a person, a parent that holds a phase start while a child of it is open
// (awaiting_children), a root on a new run that Dispatch shows in_progress and that waits for a
// person's todo (R20), a root a person moved from todo to in_progress before its first promotion,
// which waits for a todo the same way, an issue under a shut design gate, a child an unfinished
// Dispatch link holds, a parent whose own children are still open, an issue beneath an accepted
// ancestor, a parent held before its retro for the issue beneath it, a task stopped in its merge,
// an issue in accepting, retro or merging that nothing holds, which reads at_work
// (record.HeldAtWork), a merged issue in verifying whose close waits, which reads close_waits
// (record.HeldCloseWaits), and an issue none of the others is true of — and the rows are read from
// the projected state, which is where a reader meets them. tree_closed and tree_parked are no
// longer given: an issue under a done or parked parent with nothing above it in work is a root.
//
// Six controls stand beside them, each an issue that must take no held row. Two are the shapes
// the requirement names: a slot holder, and a root a person answered, which stands in active and
// in waiting at once, the one overlap the contract states. Four more are the running tree's
// ordinary shapes, and they are what the disjointness of the lists turns on, each in the state
// the admission pass leaves it in: a root whose design gate is shut holds its slot and stands in
// active, and so does a root on a new run whose promotion started its architect, which holds its
// slot at in_progress as the root waiting for its todo does not; and a root whose children go
// first and one an unfinished link holds have each given their slot back for that wait
// (admit.releaseSlotsForWaits) and stand in waiting, with no word against any of them. A held
// list built from the ladder alone, rather than from the issues the slots and the line leave
// behind, would give all four a word and claim the daemon runs nothing of a tree it is running.
//
// admission.blocked is read as well: it keeps its own rows and its overlaps with the lists, so
// the child a link holds keeps its row there while it stands in held, and the two roots that gave
// their slot back for a wait keep theirs there while they stand in waiting.
func TestEveryIssueInTheWorkflowHasAPlace(t *testing.T) {
	opened := projectedAt.Add(-time.Hour)
	answeredAt := projectedAt.Add(-30 * time.Minute)
	releasedAt := projectedAt.Add(-45 * time.Minute)

	// An issue whose Dispatch parent the copy holds no row of: its chain is unknown, and it
	// waits for the daemon to read Dispatch again (R16).
	unknownChain := treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)
	// An issue on the backlog under the root revising its design below, and an issue under it:
	// its parent is out of Legion's work and the root above that parent is in it.
	onBacklog := treeMember("LEGION-110", "LEGION-160", "LEGION-160", "backlog", phase.Admitted)
	underBacklog := treeMember("LEGION-111", "LEGION-160", "LEGION-110", "todo", phase.Admitted)
	// A root the record says the Legion label is off: nothing hands it to the daemon.
	unlabelled := treeRoot("LEGION-120", "todo", phase.Admitted)
	unlabelled.HandedOver = false
	// A root waiting for its first start, which an unfinished Dispatch link names.
	queuedRoot := treeRoot("LEGION-130", "todo", phase.Admitted)
	// A root on a new run, generation 2: the merge of its pull request closed it and a person
	// reopened it straight to in_progress, so R20 opened the run at admitted with its design gate
	// cleared, and only a person's todo queues it (record.LineFacts.AwaitsTodo). Nothing holds
	// it. Beside it the control: the same new run once a todo queued it and its promotion
	// started its architect, holding its slot at the in_progress the promotion wrote.
	waitsForTodo := treeRoot("LEGION-140", "in_progress", phase.Admitted)
	waitsForTodo.Generation = 2
	promotedNewRun := treeRoot("LEGION-141", "in_progress", phase.Admitted)
	promotedNewRun.Generation = 2
	// A root on its first run that a person moved from todo to in_progress before its promotion:
	// it stands at admitted on no slot with its gate never designed, and only a person's todo
	// queues it, as it does the new run above.
	movedBeforeItsStart := treeRoot("LEGION-142", "in_progress", phase.Admitted)
	// A root that handed work to a person, holding the slot its wait keeps, and a member of its
	// tree: the daemon starts no issue of the tree before that root resumes. The root's gate
	// stands open, so the word its member reads is the wait and nothing else.
	askingRoot := treeRoot("LEGION-150", "in_progress", phase.AwaitingPerson)
	askingRoot.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
	askingMember := treeMember("LEGION-151", "LEGION-150", "LEGION-150", "todo", phase.Admitted)
	// A root at admitted whose architect is revising the design, holding its slot under a shut
	// gate, and a member of its tree.
	gatedRoot := treeRoot("LEGION-160", "todo", phase.Admitted)
	gatedMember := treeMember("LEGION-161", "LEGION-160", "LEGION-160", "todo", phase.Admitted)
	// A root at admitted under an open gate: its own first phase waits for the open children
	// Dispatch shows under it, so the admission pass has taken its slot back for that wait and marked it
	// (admit.releaseSlotsForWaits, record.Issue.ReleasedForWaitAt), and its members carry five of
	// the words: LEGION-171 dispatch_blocker, LEGION-172 at_work, LEGION-173 accepted_ancestor,
	// LEGION-174 unclassified and LEGION-176 close_waits. LEGION-172, in merging, is an ancestor
	// the daemon has accepted (record.Accepted) and holds no slot, since merging keeps none
	// (record.KeepsSlot); nothing of LEGION-173 under it starts while it stands in merging.
	// LEGION-174 is the issue at work in implementing, a phase that keeps a slot, that holds no row
	// and that the line does not place, and LEGION-175, at work holding one, is the plain slot
	// holder. LEGION-176, merged and waiting in verifying for its close, holds no slot and reads
	// close_waits (record.HeldCloseWaits).
	openRoot := treeRoot("LEGION-170", "todo", phase.Admitted)
	openRoot.ReleasedForWaitAt = &releasedAt
	blockedChild := treeMember("LEGION-171", "LEGION-170", "LEGION-170", "todo", phase.Admitted)
	merging := treeMember("LEGION-172", "LEGION-170", "LEGION-170", "needs_review", phase.Merging)
	beneathMerging := treeMember("LEGION-173", "LEGION-170", "LEGION-172", "todo", phase.Admitted)
	unplaced := treeMember("LEGION-174", "LEGION-170", "LEGION-170", "in_progress", phase.Implementing)
	slotHolder := treeMember("LEGION-175", "LEGION-170", "LEGION-170", "in_progress", phase.Implementing)
	verifyingMember := treeMember("LEGION-176", "LEGION-170", "LEGION-170", "testing", phase.Verifying)
	// A second root, which an unfinished Dispatch link names and whose own first phase waits for
	// its open child, so the pass has taken its slot back for that wait as well, and whose child
	// waits for a child nobody has released.
	linkedRoot := treeRoot("LEGION-180", "todo", phase.Admitted)
	linkedRoot.ReleasedForWaitAt = &releasedAt
	parentOfOpen := treeMember("LEGION-181", "LEGION-180", "LEGION-180", "todo", phase.Admitted)
	// A root a person answered, which waits in the line on the slot its wait kept.
	answeredRoot := treeRoot("LEGION-190", "in_progress", phase.AwaitingPerson)
	answeredRoot.Awaiting = &record.Awaiting{Ask: "ask-q", AnsweredAt: &answeredAt, AnsweredBy: record.AnsweredByAsk,
		Since: record.EventMark{Seq: 5}}
	// A root whose plan has no acceptance step, held before its retro for its child at work, which
	// holds the row its phase keeps, and a root whose task was stopped in its merge. Neither held
	// root keeps a row, since retro and merging keep none.
	heldParent := treeRoot("LEGION-195", "needs_review", phase.Held)
	heldParent.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	childAtWork := treeMember("LEGION-196", "LEGION-195", "LEGION-195", "in_progress", phase.Implementing)
	stoppedTask := treeRoot("LEGION-197", "needs_review", phase.Held)
	stoppedTask.Hold = &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}
	// A tree under an open gate whose sub-parent held a phase start because a child of it is
	// still open: it stands in awaiting_children, holding no slot, and its held-by is that open
	// child, LEGION-187, which Dispatch shows at todo under it (record.LineFacts.StartedParentWaits).
	// The sub-parent is open on the root's own Dispatch chain, so the root's own first phase waits
	// for it (children_first).
	waitingRoot := treeRoot("LEGION-185", "todo", phase.Admitted)
	waitingParent := treeMember("LEGION-186", "LEGION-185", "LEGION-185", "in_progress", phase.AwaitingChildren)

	store := projectionStore{
		issues: []record.Issue{unknownChain, onBacklog, underBacklog, unlabelled, queuedRoot, waitsForTodo, promotedNewRun,
			movedBeforeItsStart, askingRoot, askingMember, gatedRoot, gatedMember, openRoot, blockedChild, merging, beneathMerging,
			unplaced, slotHolder, verifyingMember, linkedRoot, parentOfOpen, answeredRoot, heldParent, childAtWork, stoppedTask,
			waitingRoot, waitingParent},
		slots: []record.Slot{
			{Issue: "LEGION-150", Index: 0, AdmittedAt: projectedAt},
			{Issue: "LEGION-160", Index: 1, AdmittedAt: projectedAt},
			{Issue: "LEGION-141", Index: 2, AdmittedAt: projectedAt},
			{Issue: "LEGION-175", Index: 3, AdmittedAt: projectedAt},
			{Issue: "LEGION-190", Index: 5, AdmittedAt: projectedAt},
			{Issue: "LEGION-196", Index: 6, AdmittedAt: projectedAt},
		},
		gates: map[string]map[record.DesignStep]record.DesignGate{
			"LEGION-150": openGate("LEGION-150", opened),
			"LEGION-160": shutGate("LEGION-160"),
			"LEGION-170": openGate("LEGION-170", opened),
			"LEGION-180": openGate("LEGION-180", opened),
			"LEGION-185": openGate("LEGION-185", opened),
			"LEGION-195": openGate("LEGION-195", opened),
			"LEGION-197": openGate("LEGION-197", opened),
		},
		// The mirror is the copy's rows of the issues the fixture names a link of, and of the open
		// child the parent in awaiting_children waits on, which the daemon records nothing of;
		// every other record's row says what its record does (projectionStore.copyRows). A row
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
		{Issue: "LEGION-101", Reason: record.HeldChainUnknown, HeldBy: []string{"LEGION-100"}},
		{Issue: "LEGION-111", Reason: record.HeldAncestry, HeldBy: []string{"LEGION-160"}},
		{Issue: "LEGION-120", Reason: record.HeldLabelOff},
		{Issue: "LEGION-140", Reason: record.HeldAwaitingTodo},
		{Issue: "LEGION-142", Reason: record.HeldAwaitingTodo},
		{Issue: "LEGION-151", Reason: record.HeldRootAwaitingPerson, HeldBy: []string{"LEGION-150"}},
		{Issue: "LEGION-161", Reason: record.HeldDesignGate, HeldBy: []string{"LEGION-160"}},
		{Issue: "LEGION-171", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		{Issue: "LEGION-172", Reason: record.HeldAtWork},
		{Issue: "LEGION-173", Reason: record.HeldAcceptedAncestor, HeldBy: []string{"LEGION-172"}},
		{Issue: "LEGION-174", Reason: record.HeldUnclassified},
		{Issue: "LEGION-176", Reason: record.HeldCloseWaits},
		{Issue: "LEGION-181", Reason: record.HeldChildrenFirst, HeldBy: []string{"LEGION-182"}},
		{Issue: "LEGION-185", Reason: record.HeldChildrenFirst, HeldBy: []string{"LEGION-186"}},
		{Issue: "LEGION-186", Reason: record.HeldAwaitingChildren, HeldBy: []string{"LEGION-187"}},
		{Issue: "LEGION-195", Reason: record.HeldChildrenBeforeRetro, HeldBy: []string{"LEGION-196"}},
		{Issue: "LEGION-197", Reason: record.HeldTaskStopped},
	}
	if !reflect.DeepEqual(got.Admission.Held, wantHeld) {
		t.Fatalf("admission.held = %#v, want %#v", got.Admission.Held, wantHeld)
	}
	// The fixture carries each word the ladder gives, so a word added to it with no issue here
	// fails rather than leaving the claim above false. tree_closed and tree_parked stay in the
	// vocabulary, and the ladder gives neither (record.HeldTreeClosed).
	for _, word := range record.HeldReasons {
		if word == record.HeldTreeClosed || word == record.HeldTreeParked {
			continue
		}
		if !slices.ContainsFunc(wantHeld, func(row api.HeldIssue) bool { return row.Reason == word }) {
			t.Errorf("the fixture carries no issue that reads %s (record.HeldReasons)", word)
		}
	}

	// LEGION-172, the accepted ancestor in merging, holds no slot row: merging keeps none
	// (record.KeepsSlot), so it stands in held as at_work rather than in active. LEGION-141, the new
	// run its promotion started, stands here in the order of its slot row and in no held row.
	// LEGION-185, the root above the parent in awaiting_children, holds none either: its own first
	// phase waits for that open parent.
	wantActive := []string{"LEGION-150", "LEGION-160", "LEGION-141", "LEGION-175", "LEGION-190", "LEGION-196"}
	if !reflect.DeepEqual(got.Admission.Active, wantActive) {
		t.Fatalf("admission.active = %#v, want %#v: every issue holding a slot row, the roots a hold keeps out of the line among them, and neither root that gave its slot back for a wait",
			got.Admission.Active, wantActive)
	}
	// The two roots that gave their slot back for a wait and the root a person answered are the
	// work that came back, oldest first; the root waiting for its tree to be opened starts after
	// them.
	wantWaiting := []string{"LEGION-170", "LEGION-180", "LEGION-190", "LEGION-130"}
	if !reflect.DeepEqual(got.Admission.Waiting, wantWaiting) {
		t.Fatalf("admission.waiting = %#v, want %#v", got.Admission.Waiting, wantWaiting)
	}

	held := make([]string, 0, len(got.Admission.Held))
	for _, row := range got.Admission.Held {
		held = append(held, row.Issue)
	}
	for _, issue := range store.issues {
		if !record.InLegionsWork(issue) {
			continue
		}
		active, waiting := slices.Contains(got.Admission.Active, issue.Key), slices.Contains(got.Admission.Waiting, issue.Key)
		if standing := slices.Contains(held, issue.Key); !standing && !active && !waiting {
			t.Errorf("%s stands in none of active, waiting and held, though the record holds it in the workflow", issue.Key)
		} else if standing && (active || waiting) {
			t.Errorf("%s stands in held and in active or waiting: the held list names no issue either of the two names", issue.Key)
		}
	}
	var both []string
	for _, key := range got.Admission.Active {
		if slices.Contains(got.Admission.Waiting, key) {
			both = append(both, key)
		}
	}
	// The one overlap the contract states: an issue holding a slot whose work came back waits in
	// the line for its next turn and is promoted without taking a second row.
	if want := []string{"LEGION-190"}; !reflect.DeepEqual(both, want) {
		t.Fatalf("the issues standing in active and in waiting = %#v, want %#v: the root a person answered",
			both, want)
	}

	// heldBy is absent where no issue holds the one that waits — a root whose label is off, a new
	// run that waits for a person's todo, a task that was stopped, an issue the pass names nowhere
	// — which is a nil slice the wire form then omits, and not an empty array. at_work and
	// close_waits are beside them: the accepted ancestor in merging reads at_work and nothing holds
	// it (record.HeldAtWork), and the merged issue in verifying reads close_waits and nothing holds
	// it either (record.HeldCloseWaits).
	for _, row := range got.Admission.Held {
		wire, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("marshal the held row of %s: %v", row.Issue, err)
		}
		holds := !slices.Contains([]record.HeldReason{record.HeldLabelOff, record.HeldAwaitingTodo, record.HeldTaskStopped,
			record.HeldAtWork, record.HeldCloseWaits, record.HeldUnclassified}, row.Reason)
		if (row.HeldBy != nil) != holds || strings.Contains(string(wire), `"heldBy"`) != holds {
			t.Errorf("the held row of %s reads %s, want heldBy carried %t under the word %s", row.Issue, wire, holds, row.Reason)
		}
	}

	// admission.blocked keeps its rows and its overlaps with the lists: the child a link holds
	// stands in held, and the two roots whose own first phase waits for their open children, and
	// for one of them an unfinished link, stand in waiting, having given their slot back for that
	// wait. A root's open children are every Dispatch child of it that is not done, as the copy
	// shows them, the ones the daemon runs among them. The parent in awaiting_children stands in
	// held and in blocked with its open child (blockers.ChildRows), and the root above it stands in
	// held and in blocked with that parent.
	wantBlocked := []api.BlockedIssue{
		{Issue: "LEGION-130", BlockedBy: []string{"LEGION-903"}},
		{Issue: "LEGION-170", BlockedBy: []string{"LEGION-171", "LEGION-172", "LEGION-174", "LEGION-175"}},
		{Issue: "LEGION-171", BlockedBy: []string{"LEGION-900"}},
		{Issue: "LEGION-180", BlockedBy: []string{"LEGION-901", "LEGION-181"}},
		{Issue: "LEGION-181", BlockedBy: []string{"LEGION-182"}},
		{Issue: "LEGION-185", BlockedBy: []string{"LEGION-186"}},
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
// hold a reader noticed first (C1 of dispatch://INFRA-3107), read over Dispatch's chain (R16, R19,
// R20 and R21 of dispatch://INFRA-3320). Each case below makes two of the words true of one issue
// at once and requires the earlier one, so the order itself is what is proved rather than each
// clause on its own; one case is the one exception the ladder states, accepted_ancestor taking
// the place of ancestry, and the last case is the control, an issue one word only is true of,
// which must read that word whatever the order says.
func TestTheHeldReasonIsTheFirstThatIsTrue(t *testing.T) {
	opened := projectedAt.Add(-time.Hour)
	openRoot := treeRoot("LEGION-1", "todo", phase.Admitted)
	slotted := []record.Slot{{Issue: "LEGION-1", Index: 0, AdmittedAt: projectedAt}}
	// LEGION-2 on a new run under parent, generation 2, at in_progress at admitted: it held its own
	// gate as a root (record.Issue.HoldsGate), so its new run starts as a root's does
	// (record.Chains.StartsAsRoot), and its gate holds no step, since the new run cleared it.
	newRunUnder := func(parent string) record.Issue {
		issue := treeMember("LEGION-2", "LEGION-2", parent, "in_progress", phase.Admitted)
		issue.Generation, issue.HoldsGate = 2, true
		return issue
	}

	for _, tc := range []struct {
		name  string
		store projectionStore
		issue string
		want  api.HeldIssue
	}{
		{
			// chain_unknown before label_off: an issue whose chain the copy cannot show is
			// neither a root nor an issue under a parent, so nothing is read past the chain.
			name: "an unlabelled issue whose parent the copy holds no row of",
			store: projectionStore{issues: []record.Issue{func() record.Issue {
				issue := treeMember("LEGION-2", "LEGION-1", "LEGION-1", "todo", phase.Admitted)
				issue.HandedOver = false
				return issue
			}()}},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldChainUnknown, HeldBy: []string{"LEGION-1"}},
		},
		{
			// label_off before design_gate: nothing hands such a root to Legion, so its gate is
			// not what holds it.
			name: "a root whose label is off under a shut gate",
			store: projectionStore{
				issues: []record.Issue{func() record.Issue {
					root := treeRoot("LEGION-1", "todo", phase.Admitted)
					root.HandedOver = false
					return root
				}()},
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": shutGate("LEGION-1")},
			},
			issue: "LEGION-1",
			want:  api.HeldIssue{Issue: "LEGION-1", Reason: record.HeldLabelOff},
		},
		{
			// ancestry before design_gate: the issue stands as the unreleased work of the root
			// above its parked parent, whatever that root's gate says.
			name: "an issue under a parent on the backlog under a root behind a shut gate",
			store: projectionStore{
				issues: []record.Issue{openRoot,
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "backlog", phase.Admitted),
					treeMember("LEGION-3", "LEGION-1", "LEGION-2", "todo", phase.Admitted)},
				slots: slotted,
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": shutGate("LEGION-1")},
			},
			issue: "LEGION-3",
			want:  api.HeldIssue{Issue: "LEGION-3", Reason: record.HeldAncestry, HeldBy: []string{"LEGION-1"}},
		},
		{
			// The exception: where the issue above the parent stands in its merge, the issue
			// reads accepted_ancestor in place of ancestry (INFRA-500 under INFRA-430 in R21).
			name: "an issue under a done parent under an issue in merging",
			store: projectionStore{
				issues: []record.Issue{treeRoot("LEGION-1", "retro", phase.Merging),
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "done", phase.Done),
					treeMember("LEGION-3", "LEGION-1", "LEGION-2", "todo", phase.Admitted)},
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
			},
			issue: "LEGION-3",
			want:  api.HeldIssue{Issue: "LEGION-3", Reason: record.HeldAcceptedAncestor, HeldBy: []string{"LEGION-1"}},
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
			// root_awaiting_person before awaiting_todo: R19's holds of an issue under a parent
			// are read before a new run's wait for its todo.
			name: "a new run under a root that waits on a person",
			store: projectionStore{
				issues: []record.Issue{func() record.Issue {
					root := treeRoot("LEGION-1", "in_progress", phase.AwaitingPerson)
					root.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
					return root
				}(), newRunUnder("LEGION-1")},
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldRootAwaitingPerson, HeldBy: []string{"LEGION-1"}},
		},
		{
			// awaiting_todo before design_gate: the new run's own gate stands shut, since the run
			// cleared it, and the architect that designs it again starts only once a todo queues
			// the run.
			name: "a root on a new run at in_progress, its own gate shut",
			store: projectionStore{issues: []record.Issue{func() record.Issue {
				root := treeRoot("LEGION-1", "in_progress", phase.Admitted)
				root.Generation = 2
				return root
			}()}},
			issue: "LEGION-1",
			want:  api.HeldIssue{Issue: "LEGION-1", Reason: record.HeldAwaitingTodo},
		},
		{
			// awaiting_todo before dispatch_blocker: an unfinished link holds the new run where it
			// stands as well, and the todo it waits for is read first, as its gate is.
			name: "a new run a link holds under a running root",
			store: projectionStore{
				issues: []record.Issue{openRoot, newRunUnder("LEGION-1")},
				slots:  slotted,
				gates:  map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
				mirror: []record.DispatchIssueRow{
					{Key: "LEGION-2", Project: "LEGION", Status: "in_progress", Blockers: []string{"LEGION-900"}, Parent: "LEGION-1"},
					{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
				},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldAwaitingTodo},
		},
		{
			// dispatch_blocker before accepted_ancestor: both hold the child at admitted, and the
			// link is the nearer wait, which a person can end by closing the issue it names. The
			// ancestor stands in merging, an accepted phase (record.Accepted).
			name: "a child a link holds under an accepted ancestor",
			store: projectionStore{
				issues: []record.Issue{openRoot,
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "needs_review", phase.Merging),
					treeMember("LEGION-3", "LEGION-1", "LEGION-2", "todo", phase.Admitted)},
				slots: slotted,
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
				mirror: []record.DispatchIssueRow{
					{Key: "LEGION-3", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}, Parent: "LEGION-2"},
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
				slots: slotted,
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
				mirror: []record.DispatchIssueRow{
					{Key: "LEGION-2", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}, Parent: "LEGION-1"},
					{Key: "LEGION-3", Project: "LEGION", Status: "backlog", Parent: "LEGION-2"},
					{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
				},
			},
			issue: "LEGION-2",
			want:  api.HeldIssue{Issue: "LEGION-2", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		},
		{
			// C2: no other word is true of an issue at work under a running root that holds
			// no slot, and the pass names it nowhere. It takes a row all the same, so that a
			// reader can see the gap is in the words and not in the list.
			name: "an issue the pass names nowhere",
			store: projectionStore{
				issues: []record.Issue{openRoot,
					treeMember("LEGION-2", "LEGION-1", "LEGION-1", "in_progress", phase.Implementing)},
				slots: slotted,
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": openGate("LEGION-1", opened)},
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
				slots: slotted,
				gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-1": shutGate("LEGION-1")},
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
