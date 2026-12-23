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

type heldEntry struct {
	word  record.HeldReason
	state api.WhyState
}

type heldFixture struct {
	store    projectionStore
	row      api.HeldIssue
	sentence string
}

// The sentence table of `why` (heldSentences) is walked entry by entry through the whole pass:
// for each word and each state the table serves it under, a fixture whose issue takes that word
// is projected, and the issue must carry that word in its held row, stand in `admission.blocked`
// under `blocked` and outside it under `unlisted`, and read that state with the table's sentence
// for that word and state over its row's heldBy, which each fixture writes out in full: the walk
// compares the served sentence with that literal text, never with heldSentences itself, so a
// change to a row's text fails that row here. Each fixture is one this package already proves
// the word of (held_test.go, held_triaged_root_test.go); a blocked one adds a Dispatch link that
// holds the issue, or, for a root whose label is off and for the root of an ancestry hold, an
// open Dispatch child under it, which the children-first rule holds it for (the ancestry root's
// gate opened as well, since that rule reads only the children of a root under an open gate).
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
	opened := projectedAt.Add(-time.Hour)
	link := []record.DispatchIssueRow{
		{Key: "LEGION-101", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}},
		{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
	}
	linked := func(store projectionStore) projectionStore {
		store.mirror = link
		return store
	}

	readingRoot := treeRoot("LEGION-100", "todo", phase.Done)
	readingRoot.LingerUntil, readingRoot.MergeReadWaits = &opened, true
	mergeRead := projectionStore{issues: []record.Issue{readingRoot,
		treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)}}
	closedTree := projectionStore{issues: []record.Issue{treeRoot("LEGION-100", "done", phase.Done),
		treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)}}
	expired := projectedAt.Add(-time.Hour)
	parkedRoot := treeRoot("LEGION-100", "backlog", phase.Admitted)
	parkedRoot.LingerUntil = &expired
	parkedTree := projectionStore{issues: []record.Issue{parkedRoot,
		treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)}}
	unlabelled := treeRoot("LEGION-100", "todo", phase.Admitted)
	unlabelled.HandedOver = false
	labelOff := projectionStore{issues: []record.Issue{unlabelled},
		gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)}}
	labelOffWithChild := labelOff
	labelOffWithChild.mirror = []record.DispatchIssueRow{{Key: "LEGION-101", Project: "LEGION", Status: "todo", Parent: "LEGION-100"}}
	underLive := treeRoot("LEGION-101", "todo", phase.Admitted)
	underLive.Parent, underLive.Ancestry = record.ParentOf("LEGION-100"), []string{"LEGION-100"}
	ancestry := projectionStore{issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted), underLive}}
	ancestryWithChild := ancestry
	ancestryWithChild.gates = map[string]map[record.DesignStep]record.DesignGate{"LEGION-101": openGate("LEGION-101", opened)}
	ancestryWithChild.mirror = []record.DispatchIssueRow{{Key: "LEGION-102", Project: "LEGION", Status: "todo", Parent: "LEGION-101"}}
	askingRoot := treeRoot("LEGION-100", "in_progress", phase.AwaitingPerson)
	askingRoot.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
	awaitingPerson := projectionStore{
		issues:     []record.Issue{askingRoot, treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
		slots:      []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
		gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}
	shutTree := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
		slots:      []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
		gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": shutGate("LEGION-100")},
	}
	unclassified := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "triage", phase.Done),
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
		gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}
	waitingParent := treeMember("LEGION-101", "LEGION-100", "LEGION-100", "in_progress", phase.AwaitingChildren)
	waitingParent.ChildrenWait = &record.ChildrenWait{Start: phase.Reviewing, Since: opened}
	awaitingChildren := projectionStore{
		issues:     []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted), waitingParent},
		slots:      []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
		gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
		mirror:     []record.DispatchIssueRow{{Key: "LEGION-102", Project: "LEGION", Status: "todo", Parent: "LEGION-101"}},
	}
	childrenFinished := awaitingChildren
	childrenFinished.mirror = []record.DispatchIssueRow{{Key: "LEGION-102", Project: "LEGION", Status: "done", Parent: "LEGION-101"}}
	heldParent := treeRoot("LEGION-100", "needs_review", phase.Held)
	heldParent.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	childrenBeforeRetro := projectionStore{
		issues:     []record.Issue{heldParent, treeMember("LEGION-101", "LEGION-100", "LEGION-100", "in_progress", phase.Implementing)},
		slots:      []record.Slot{{Issue: "LEGION-101", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
		gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}
	stoppedRoot := treeRoot("LEGION-100", "needs_review", phase.Held)
	stoppedRoot.Hold = &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}
	taskStopped := projectionStore{
		issues:     []record.Issue{stoppedRoot},
		lifecycles: []string{"LEGION-100"},
		gates:      map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}

	byRoot := []string{"LEGION-100"}
	fixtures := map[heldEntry]heldFixture{
		{record.HeldRootMergeRead, api.WhyBlocked}: {linked(mergeRead),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldRootMergeRead, HeldBy: byRoot},
			"Its tree's root, LEGION-100, has a request for new work that waits for the daemon's read of its earlier merge, and the daemon starts no issue of that tree until that read places the root, or, where Legion cannot tell whether that merge happened, until a person ends the wait."},
		{record.HeldRootMergeRead, api.WhyUnlisted}: {mergeRead,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldRootMergeRead, HeldBy: byRoot},
			"Its tree's root, LEGION-100, has a request for new work that waits for the daemon's read of its earlier merge, and the daemon starts no issue of that tree until that read places the root, or, where Legion cannot tell whether that merge happened, until a person ends the wait."},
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
		{record.HeldDesignGate, api.WhyBlocked}: {linked(shutTree),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldDesignGate, HeldBy: byRoot},
			"The design gate of its tree stands shut: LEGION-100 waits for a person's approval of each gated step's document at its current version, and the daemon starts no issue of that tree until it opens."},
		{record.HeldDesignGate, api.WhyUnlisted}: {shutTree,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldDesignGate, HeldBy: byRoot},
			"The design gate of its tree stands shut: LEGION-100 waits for a person's approval of each gated step's document at its current version, and the daemon starts no issue of that tree until it opens."},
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
		if want := record.HeldBefore(word, record.HeldDispatchBlocker); blocked != want {
			t.Errorf("heldSentences serves %s under blocked = %t, want %t: the ladder reads it before dispatch_blocker = %t",
				word, blocked, want, want)
		}
		_, unlisted := heldWordReason(api.WhyUnlisted, record.HeldIssue{Reason: word})
		if want := word != record.HeldDispatchBlocker && word != record.HeldChildrenFirst && word != record.HeldCloseWaits; unlisted != want {
			t.Errorf("heldSentences serves %s under unlisted = %t, want %t", word, unlisted, want)
		}
	}
}

// The control of the blocked arm: a child of a running tree under an open gate that a Dispatch
// link holds carries dispatch_blocker, which heldSentences does not serve under `blocked`, so
// its `why` is the link's own text (blockedReason) and not a held word's.
func TestABlockedIssueWhoseWordIsDispatchBlockerReadsItsLinks(t *testing.T) {
	store := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
		slots:      []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		lifecycles: []string{"LEGION-100"},
		gates: map[string]map[record.DesignStep]record.DesignGate{
			"LEGION-100": openGate("LEGION-100", projectedAt.Add(-time.Hour))},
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

// A child whose own blocked_by link holds it under an issue above it in its tree reads the
// cycle sentence whatever its held word, because nothing else in the state says that the issue
// it waits on is waiting for it; `admission.held` still names its held word beside it. The
// child is a tree of its own under a shut design gate, so its word is design_gate, which
// heldSentences serves under `blocked`; its Dispatch parent is a root under an open gate, which
// is what makes the children-first rule read the children under it and name the cycle.
func TestABlockedChildInACycleReadsTheCycleWhateverItsHeldWord(t *testing.T) {
	store := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
			treeRoot("LEGION-101", "todo", phase.Admitted)},
		gates: map[string]map[record.DesignStep]record.DesignGate{
			"LEGION-100": openGate("LEGION-100", projectedAt.Add(-time.Hour)),
			"LEGION-101": shutGate("LEGION-101")},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "todo", Parent: "LEGION-100", Blockers: []string{"LEGION-100"}},
		},
	}
	blockedWhy(t, store,
		api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldDesignGate, HeldBy: []string{"LEGION-101"}},
		[]string{"LEGION-100"},
		api.WhyView{State: api.WhyBlocked,
			Reason: "A blocked_by link holds it under LEGION-100, which stands above it in its own tree."})
}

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
