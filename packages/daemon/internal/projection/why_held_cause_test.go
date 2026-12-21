package projection

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// heldEntry names one entry of heldSentences: a held word and one state of `why` the table
// serves it under.
type heldEntry struct {
	word  record.HeldReason
	state api.WhyState
}

// heldFixture is the store one entry of heldSentences is walked over, the held row the
// projected state must give the issue it names, and the sentence that issue's `why` must read,
// written out in full here rather than read from the table, so that a changed row of the table
// fails its row of the walk.
type heldFixture struct {
	store    projectionStore
	row      api.HeldIssue
	sentence string
}

func withCompletedDesign(issue record.Issue, at time.Time) record.Issue {
	issue.WorkStart = &record.WorkStartMark{At: at, Generation: issue.Generation}
	return issue
}

// The sentence table of `why` (heldSentences) is walked entry by entry through the whole pass:
// for each word and each state the table serves it under, a fixture whose issue takes that word
// is projected, and the issue must carry that word in its held row, stand in `admission.blocked`
// under `blocked` and outside it under `unlisted`, and read that state with the table's sentence
// for that word and state over its row's heldBy, which each fixture writes out in full: the walk
// compares the served sentence with that literal text, never with heldSentences itself, so a
// change to a row's text fails that row here. Each fixture is one this package already proves
// the word of. A blocked fixture adds a Dispatch link or, for the label and ancestry holds,
// an open child that holds the root's first phase after it finishes design.
// A parent in awaiting_children stands in `admission.blocked` with its open children
// (blockers.ChildRows), and outside it once its last open child has gone.
//
// The walk is read off a projected state, never from the renderer alone, so the row the pass
// publishes and the sentence it serves are proved of one state. An entry no fixture walks fails
// the test: an entry added to the table is given a fixture here. at_work is the one exception.
// Under the daemon's rule, these issues stand in accepting, retro or merging without a live
// binding (record.SlotRule.KeepsSlotAt) and are not held (record.HeldAtWork). An issue whose
// tree runs gets no answer (atWorkInSlotlessPhase). No fixture here builds a member of a
// tree that does not run and to which `why` serves that entry.
func TestEveryEntryOfTheHeldSentenceTableIsServedThroughTheWholePass(t *testing.T) {
	t.Parallel()
	opened := projectedAt.Add(-time.Hour)
	// The Dispatch link a blocked fixture adds: LEGION-101 waits on LEGION-900, which is open.
	link := []record.DispatchIssueRow{
		{Key: "LEGION-101", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
		{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
	}
	linked := func(store projectionStore) projectionStore {
		store.mirror = link
		return store
	}

	// A member of a tree whose root has finished.
	closedTree := projectionStore{issues: []record.Issue{treeRoot("LEGION-100", "done", phase.Done),
		treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)}}
	// A member of a tree whose root a person parked in backlog, its linger run out.
	expired := projectedAt.Add(-time.Hour)
	parkedRoot := treeRoot("LEGION-100", "backlog", phase.Admitted)
	parkedRoot.LingerUntil = &expired
	parkedTree := projectionStore{issues: []record.Issue{parkedRoot,
		treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)}}
	// A root whose label is off.
	unlabelled := withCompletedDesign(treeRoot("LEGION-100", "todo", phase.Admitted), opened)
	unlabelled.HandedOver = false
	labelOff := projectionStore{issues: []record.Issue{unlabelled}}
	labelOffWithChild := labelOff
	labelOffWithChild.mirror = []record.DispatchIssueRow{{Key: "LEGION-101", Project: "LEGION", Status: "todo", Parent: "LEGION-100"}}
	// A root whose Dispatch chain reaches a live root waiting for its tree to be opened.
	underLive := withCompletedDesign(treeRoot("LEGION-101", "todo", phase.Admitted), opened)
	underLive.Parent, underLive.Ancestry = record.ParentOf("LEGION-100"), []string{"LEGION-100"}
	ancestry := projectionStore{issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted), underLive}}
	ancestryWithChild := ancestry
	ancestryWithChild.mirror = []record.DispatchIssueRow{{Key: "LEGION-102", Project: "LEGION", Status: "todo", Parent: "LEGION-101"}}
	// A member whose root handed work to a person. The root keeps its slot.
	askingRoot := treeRoot("LEGION-100", "in_progress", phase.AwaitingPerson)
	askingRoot.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
	awaitingPerson := projectionStore{
		issues:     []record.Issue{askingRoot, treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
		slots:      []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
	}
	noReport := projectionStore{
		issues:     []record.Issue{treeRoot("LEGION-100", "in_progress", phase.Admitted)},
		lifecycles: []string{"LEGION-100"},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-100", Project: "LEGION", Status: "in_progress", Blockers: []string{"LEGION-900"}},
			{Key: "LEGION-102", Project: "LEGION", Status: "backlog", Parent: "LEGION-100"},
			{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
		},
	}
	// The root gave its slot back while its first phase waits for the merging ancestor.
	releasedRoot := withCompletedDesign(treeRoot("LEGION-100", "todo", phase.Admitted), opened)
	releasedRoot.ReleasedForWaitAt = &opened
	acceptedAncestor := projectionStore{
		issues: []record.Issue{releasedRoot,
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "needs_review", phase.Merging),
			treeMember("LEGION-102", "LEGION-100", "LEGION-101", "todo", phase.Admitted)},
		lifecycles: []string{"LEGION-100"},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "needs_review", Parent: "LEGION-100"},
			{Key: "LEGION-102", Project: "LEGION", Status: "todo", Parent: "LEGION-101"},
		},
	}
	// The member of a triaged tree matches no earlier held reason.
	unclassified := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "triage", phase.Done),
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
	}
	// A started parent is blocked while an open child holds its next phase. After its last
	// child finishes, it stays unlisted until admission takes it back to that phase.
	waitingParent := treeMember("LEGION-101", "LEGION-100", "LEGION-100", "in_progress", phase.AwaitingChildren)
	waitingParent.ChildrenWait = &record.ChildrenWait{Start: phase.Reviewing, Since: opened}
	awaitingChildren := projectionStore{
		issues:     []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted), waitingParent},
		slots:      []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
		mirror:     []record.DispatchIssueRow{{Key: "LEGION-102", Project: "LEGION", Status: "todo", Parent: "LEGION-101"}},
	}
	childrenFinished := awaitingChildren
	childrenFinished.mirror = []record.DispatchIssueRow{{Key: "LEGION-102", Project: "LEGION", Status: "done", Parent: "LEGION-101"}}
	// The parent holds no admission slot while its retro waits for the child.
	heldParent := treeRoot("LEGION-100", "needs_review", phase.Held)
	heldParent.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	childrenBeforeRetro := projectionStore{
		issues:     []record.Issue{heldParent, treeMember("LEGION-101", "LEGION-100", "LEGION-100", "in_progress", phase.Implementing)},
		slots:      []record.Slot{{Issue: "LEGION-101", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
	}
	// A stopped merge without a live binding keeps no slot.
	stoppedRoot := treeRoot("LEGION-100", "needs_review", phase.Held)
	stoppedRoot.Hold = &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}
	taskStopped := projectionStore{
		issues:     []record.Issue{stoppedRoot},
		lifecycles: []string{"LEGION-100"},
	}

	byRoot := []string{"LEGION-100"}
	fixtures := map[heldEntry]heldFixture{
		{record.HeldTreeClosed, api.WhyBlocked}: {linked(closedTree),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldTreeClosed, HeldBy: byRoot},
			"Its tree is closed: LEGION-100 has finished, or lingers after leaving the workflow, or waits in the line for the promotion that opens its tree again, and the daemon starts no issue of that tree; in the last case that root's promotion ends this hold."},
		{record.HeldTreeClosed, api.WhyUnlisted}: {closedTree,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldTreeClosed, HeldBy: byRoot},
			"Its tree is closed: LEGION-100 has finished, or lingers after leaving the workflow, or waits in the line for the promotion that opens its tree again, and the daemon starts no issue of that tree; in the last case that root's promotion ends this hold."},
		{record.HeldTreeParked, api.WhyBlocked}: {linked(parkedTree),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldTreeParked, HeldBy: byRoot},
			"Its tree is parked: LEGION-100 stands in backlog or icebox, and the daemon starts no issue of that tree until that root is put back at todo."},
		{record.HeldTreeParked, api.WhyUnlisted}: {parkedTree,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldTreeParked, HeldBy: byRoot},
			"Its tree is parked: LEGION-100 stands in backlog or icebox, and the daemon starts no issue of that tree until that root is put back at todo."},
		{record.HeldLabelOff, api.WhyBlocked}: {labelOffWithChild,
			api.HeldIssue{Issue: "LEGION-100", Reason: record.HeldLabelOff},
			"It is the root of its own tree and its record says the legion label is off, so nothing hands it to the daemon."},
		{record.HeldLabelOff, api.WhyUnlisted}: {labelOff,
			api.HeldIssue{Issue: "LEGION-100", Reason: record.HeldLabelOff},
			"It is the root of its own tree and its record says the legion label is off, so nothing hands it to the daemon."},
		{record.HeldAncestry, api.WhyBlocked}: {ancestryWithChild,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldAncestry, HeldBy: byRoot},
			"Its Dispatch chain reaches live work above it: LEGION-100. It stands as that tree's unreleased work."},
		{record.HeldAncestry, api.WhyUnlisted}: {ancestry,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldAncestry, HeldBy: byRoot},
			"Its Dispatch chain reaches live work above it: LEGION-100. It stands as that tree's unreleased work."},
		{record.HeldRootAwaitingPerson, api.WhyBlocked}: {linked(awaitingPerson),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldRootAwaitingPerson, HeldBy: byRoot},
			"Its tree's root, LEGION-100, has handed work to a person, and the daemon starts no issue of that tree before that root resumes."},
		{record.HeldRootAwaitingPerson, api.WhyUnlisted}: {awaitingPerson,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldRootAwaitingPerson, HeldBy: byRoot},
			"Its tree's root, LEGION-100, has handed work to a person, and the daemon starts no issue of that tree before that root resumes."},
		{record.HeldDesignReport, api.WhyUnlisted}: {noReport,
			api.HeldIssue{Issue: "LEGION-100", Reason: record.HeldDesignReport, HeldBy: byRoot},
			"The first worker waits for the design report from the architect of LEGION-100."},
		{record.HeldAcceptedAncestor, api.WhyUnlisted}: {acceptedAncestor,
			api.HeldIssue{Issue: "LEGION-102", Reason: record.HeldAcceptedAncestor, HeldBy: []string{"LEGION-101"}},
			"The daemon has accepted the head of LEGION-101 that the last step of its task passed, and LEGION-101 stands above it, so nothing of its own work starts while that issue stands in retro or merging."},
		{record.HeldAwaitingChildren, api.WhyBlocked}: {awaitingChildren,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldAwaitingChildren, HeldBy: []string{"LEGION-102"}},
			"It waits on its open children: the daemon runs no phase of its own work, and holds the start it had, while a child of it is open."},
		{record.HeldAwaitingChildren, api.WhyUnlisted}: {childrenFinished,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldAwaitingChildren},
			"It waits on its open children: the daemon runs no phase of its own work, and holds the start it had, while a child of it is open."},
		{record.HeldChildrenBeforeRetro, api.WhyUnlisted}: {childrenBeforeRetro,
			api.HeldIssue{Issue: "LEGION-100", Reason: record.HeldChildrenBeforeRetro, HeldBy: []string{"LEGION-101"}},
			"It passed the last step of its task, which is not the owner's acceptance, so the daemon holds it before its retro while these issues beneath it are still in the workflow: LEGION-101. Its retro does not start while one of them is."},
		{record.HeldTaskStopped, api.WhyUnlisted}: {taskStopped,
			api.HeldIssue{Issue: "LEGION-100", Reason: record.HeldTaskStopped},
			"Its task was stopped, by its owner or by a failed step that had no step to return to, so no step of the task runs until a later version of its plan changes the task (register_plan) or, on a root, a person sets it todo; a retry of its hold starts none."},
		{record.HeldUnclassified, api.WhyUnlisted}: {unclassified,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldUnclassified},
			"The daemon holds it in the workflow, and it stands in neither the issues at work nor the waiting line, so no slot has been offered to it. No rule of the held list says what it waits for."},
	}

	for word, entry := range heldSentences {
		for _, state := range entry.states {
			if _, walked := fixtures[heldEntry{word, state}]; !walked && word != record.HeldAtWork {
				t.Errorf("heldSentences serves %s under %s, and no fixture here walks that entry", word, state)
			}
		}
	}

	for _, word := range record.HeldReasons {
		for _, state := range []api.WhyState{api.WhyBlocked, api.WhyUnlisted} {
			fixture, walked := fixtures[heldEntry{word, state}]
			if !walked {
				continue
			}
			t.Run(string(word)+" under "+string(state), func(t *testing.T) {
				entry, listed := heldSentences[word]
				if !listed || !slices.Contains(entry.states, state) {
					t.Fatalf("a fixture walks %s under %s, which heldSentences does not serve", word, state)
				}
				key := fixture.row.Issue
				projected, err := Project(context.Background(), Inputs{Store: fixture.store, Project: "LEGION", Now: projectedAt})
				if err != nil {
					t.Fatalf("Project: %v", err)
				}
				// The fixture's premise: its rows are the ones the admission pass leaves. Every
				// row names an issue whose phase keeps one (record.KeepsSlot) and that waits on no
				// other issue, since the pass takes the row of such a waiter back
				// (blockers.waitsOf), and every issue marked released for a wait still waits.
				issues := make(map[string]record.Issue, len(fixture.store.issues))
				for _, issue := range fixture.store.issues {
					issues[issue.Key] = issue
				}
				waits := make(map[string]bool, len(projected.Admission.Blocked))
				for _, blocked := range projected.Admission.Blocked {
					waits[blocked.Issue] = true
				}
				for _, slot := range fixture.store.slots {
					if holder := issues[slot.Issue]; !record.KeepsSlot(holder) || waits[slot.Issue] {
						t.Fatalf("the fixture gives %s, in %s, a row the pass does not leave it: its phase keeps a row %t, it waits on another issue %t",
							slot.Issue, holder.Phase, record.KeepsSlot(holder), waits[slot.Issue])
					}
				}
				for _, issue := range fixture.store.issues {
					if issue.ReleasedForWaitAt != nil && !waits[issue.Key] {
						t.Fatalf("the fixture marks %s released for a wait, and it waits on no other issue; blocked = %#v",
							issue.Key, projected.Admission.Blocked)
					}
				}
				row := heldRow(t, projected, key)
				if row.Reason != fixture.row.Reason || !slices.Equal(row.HeldBy, fixture.row.HeldBy) {
					t.Fatalf("the held row of %s = %#v, want %#v", key, row, fixture.row)
				}
				blocked := slices.ContainsFunc(projected.Admission.Blocked, func(b api.BlockedIssue) bool { return b.Issue == key })
				if blocked != (state == api.WhyBlocked) {
					t.Fatalf("%s stands in admission.blocked = %t, want %t; blocked = %#v",
						key, blocked, state == api.WhyBlocked, projected.Admission.Blocked)
				}
				view := projected.Issues[key]
				if view.Why == nil {
					t.Fatalf("%s carries no why; held = %#v, active = %v, waiting = %v",
						key, projected.Admission.Held, projected.Admission.Active, projected.Admission.Waiting)
				}
				want := api.WhyView{State: state, Reason: fixture.sentence}
				if *view.Why != want {
					t.Errorf("%s's why = %+v, want %+v", key, *view.Why, want)
				}
			})
		}
	}
}

// heldSentences serves under `blocked` exactly the words the ladder reads before
// dispatch_blocker (record.HeldBefore), and under `unlisted` every word of the ladder but
// dispatch_blocker, children_first and close_waits, which no unlisted issue carries: every issue
// the ladder gives dispatch_blocker or children_first stands in `admission.blocked`, and every
// issue it gives close_waits stands in verifying, which whyStates answers `waiting` before it
// reads a held word (closeWaitReason). Each of its words is a word of the ladder. A reorder of the
// ladder, or an entry that drifts from it, fails here.
func TestTheHeldSentenceTableServesTheWordsTheLadderSendsToEachArm(t *testing.T) {
	for word := range heldSentences {
		if !slices.Contains(record.HeldReasons, word) {
			t.Errorf("heldSentences has an entry for %q, which is no word of the ladder (record.HeldReasons)", word)
		}
	}
	for _, word := range record.HeldReasons {
		_, blocked := heldWordReason(api.WhyBlocked, record.HeldIssue{Reason: word})
		// A root without a report has not reached the first-phase link or child checks.
		if want := record.HeldBefore(word, record.HeldDispatchBlocker) && word != record.HeldDesignReport; blocked != want {
			t.Errorf("heldSentences serves %s under blocked = %t, want %t", word, blocked, want)
		}
		_, unlisted := heldWordReason(api.WhyUnlisted, record.HeldIssue{Reason: word})
		if want := word != record.HeldDispatchBlocker && word != record.HeldChildrenFirst && word != record.HeldCloseWaits; unlisted != want {
			t.Errorf("heldSentences serves %s under unlisted = %t, want %t", word, unlisted, want)
		}
	}
}

// The control of the blocked arm: a child of a running tree whose root reported its design with
// approval off can still be held by a Dispatch link. It carries dispatch_blocker, which
// heldSentences does not serve under `blocked`, so its `why` is the link's own text
// (blockedReason) and not a held word's.
func TestABlockedIssueWhoseWordIsDispatchBlockerReadsItsLinks(t *testing.T) {
	root := treeRoot("LEGION-100", "todo", phase.Admitted)
	root.WorkStart = &record.WorkStartMark{At: projectedAt, Claim: "legion-LEGION-100-architect"}
	store := projectionStore{
		issues: []record.Issue{root,
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
		slots:      []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
			{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
		},
	}
	blockedWhy(t, store,
		api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		[]string{"LEGION-900"},
		api.WhyView{State: api.WhyBlocked, Reason: "It waits on LEGION-900, which is not done."})
}

// The cycle sentence takes precedence even if the child has another reason that keeps it
// out of the line.
func TestABlockedChildInACycleReadsTheCycleWhateverItsHeldWord(t *testing.T) {
	t.Parallel()
	parent := withCompletedDesign(treeRoot("LEGION-100", "in_progress", phase.Admitted), projectedAt.Add(-time.Hour))
	child := treeRoot("LEGION-101", "todo", phase.Admitted)
	child.HandedOver = false
	store := projectionStore{
		issues:     []record.Issue{parent, child},
		lifecycles: []string{parent.Key},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "todo", Parent: "LEGION-100", Blockers: []string{"LEGION-100"}},
		},
	}
	blockedWhy(t, store,
		api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldLabelOff},
		[]string{"LEGION-100"},
		api.WhyView{State: api.WhyBlocked,
			Reason: "A blocked_by link holds it under LEGION-100, which stands above it in its own tree."})
}

// blockedWhy projects store through the whole pass and proves of the issue wantRow names that
// its held row is wantRow, that it stands in `admission.blocked` held by wantBlocked — so its
// `why` is the blocked arm's — and that its `why` is want.
func blockedWhy(t *testing.T, store projectionStore, wantRow api.HeldIssue, wantBlocked []string, want api.WhyView) {
	t.Helper()
	key := wantRow.Issue
	state, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	row := heldRow(t, state, key)
	if row.Issue != wantRow.Issue || row.Reason != wantRow.Reason || !slices.Equal(row.HeldBy, wantRow.HeldBy) {
		t.Fatalf("the held row of %s = %#v, want %#v", key, row, wantRow)
	}
	if !slices.ContainsFunc(state.Admission.Blocked, func(b api.BlockedIssue) bool {
		return b.Issue == key && slices.Equal(b.BlockedBy, wantBlocked)
	}) {
		t.Fatalf("%s stands in no blocked row held by %v, so its why is not the blocked arm's; blocked = %#v",
			key, wantBlocked, state.Admission.Blocked)
	}
	view := state.Issues[key]
	if view.Why == nil {
		t.Fatalf("%s carries no why", key)
	}
	if *view.Why != want {
		t.Errorf("%s's why = %+v, want %+v", key, *view.Why, want)
	}
}
