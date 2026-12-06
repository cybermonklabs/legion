package projection

import (
	"context"
	"slices"
	"strings"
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

// The sentence table of `why` (heldSentences) is walked entry by entry through the whole pass:
// for each word and each state the table serves it under, a fixture whose issue takes that word
// is projected, and the issue must carry that word in its held row, stand in `admission.blocked`
// under `blocked` and outside it under `unlisted`, and read that state with the table's sentence
// for that word and state over its row's heldBy, which each fixture writes out in full: the walk
// compares the served sentence with that literal text, never with heldSentences itself, so a
// change to a row's text fails that row here. Each fixture is one this package already proves
// the word of (held_test.go, held_unrecorded_root_test.go); a blocked one adds a Dispatch link
// that holds the issue, or, for a root whose label is off, an open Dispatch child under it, which
// the children-first rule holds it for. A parent in awaiting_children stands in
// `admission.blocked` with its open children (blockers.ChildRows), and outside it once its last
// open child has gone.
//
// The walk is read off a projected state, never from the renderer alone, so the row the pass
// publishes and the sentence it serves are proved of one state. An entry no fixture walks fails
// the test: an entry added to the table is given a fixture here. Three words are the exceptions:
// at_work, since the issues that read it stand in accepting, retro or merging without a live
// binding (record.SlotRule.KeepsSlotAt) and are not held (record.HeldAtWork), one whose gate root
// runs is served no answer (atWorkInSlotlessPhase), and no fixture here builds an issue that reads
// it and is served the entry; and tree_closed and tree_parked, which the ladder no longer gives
// (R21 of dispatch://INFRA-3320: an issue under a done or parked parent with nothing above it in
// work is a root) and which stay in the vocabulary for a reader of an older state.
func TestEveryEntryOfTheHeldSentenceTableIsServedThroughTheWholePass(t *testing.T) {
	opened := projectedAt.Add(-time.Hour)
	// The Dispatch link a blocked fixture adds: LEGION-101, under the parent named, waits on
	// LEGION-900, which is open.
	linked := func(store projectionStore, parent string) projectionStore {
		store.mirror = []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}, Parent: parent},
			{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
		}
		return store
	}

	// An issue under a root whose own Dispatch parent the copy holds no row of: its chain is
	// unknown at that parent.
	unreadRoot := treeRoot("LEGION-100", "todo", phase.Admitted)
	unreadRoot.Parent = record.ParentOf("LEGION-99")
	unknownChain := projectionStore{issues: []record.Issue{unreadRoot,
		treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)}}
	// A root whose label is off.
	unlabelled := treeRoot("LEGION-100", "todo", phase.Admitted)
	unlabelled.HandedOver = false
	labelOff := projectionStore{issues: []record.Issue{unlabelled},
		gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)}}
	labelOffWithChild := labelOff
	labelOffWithChild.mirror = []record.DispatchIssueRow{{Key: "LEGION-101", Project: "LEGION", Status: "todo", Parent: "LEGION-100"}}
	// An issue whose parent is on the backlog under a root in Legion's work.
	ancestry := projectionStore{issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
		treeMember("LEGION-102", "LEGION-100", "LEGION-100", "backlog", phase.Admitted),
		treeMember("LEGION-101", "LEGION-100", "LEGION-102", "todo", phase.Admitted)}}
	// An issue under a root that handed work to a person, holding the slot its wait keeps under
	// an open gate.
	askingRoot := treeRoot("LEGION-100", "in_progress", phase.AwaitingPerson)
	askingRoot.Awaiting = &record.Awaiting{Ask: "ask-q", Since: record.EventMark{Seq: 5}}
	awaitingPerson := projectionStore{
		issues: []record.Issue{askingRoot, treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
		slots:  []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		gates:  map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}
	// An issue under a root whose design gate stands shut.
	shutTree := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "todo", phase.Admitted)},
		slots: []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": shutGate("LEGION-100")},
	}
	// An issue beneath an ancestor the daemon has accepted, under a root at admitted under an
	// open gate, with the rows the admission pass leaves. The ancestor, LEGION-101, stands in
	// merging without a live binding, so it needs no slot (record.KeepsSlot) and holds no row.
	// Dispatch names it a child of the root, and it is open, so the root's own first phase at
	// admitted waits for it
	// (the children-first wait): the root gave its row back for that wait and carries the mark of
	// the release (ReleasedForWaitAt), as LEGION-170 does in held_test.go. No issue holds a row.
	releasedRoot := treeRoot("LEGION-100", "todo", phase.Admitted)
	releasedRoot.ReleasedForWaitAt = &opened
	acceptedAncestor := projectionStore{
		issues: []record.Issue{releasedRoot,
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "needs_review", phase.Merging),
			treeMember("LEGION-102", "LEGION-100", "LEGION-101", "todo", phase.Admitted)},
		gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}
	// An issue at work under a root at work that holds no slot and that the line does not place,
	// so no word above unclassified is true of it.
	unclassified := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "in_progress", phase.Implementing),
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "in_progress", phase.Implementing)},
		slots: []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		gates: map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}
	// A sub-parent that held a phase start because a child of it is still open, under a root
	// under an open gate. It stands in awaiting_children, so it holds no slot and reads held; its
	// held-by is its open children, as the started parents' judgement reads them
	// (record.LineFacts.StartedParentWaits): here LEGION-102, which Dispatch shows open at todo
	// under it. The state places such a parent in admission.blocked with those children
	// (blockers.ChildRows), so it is walked under blocked. The unlisted fixture is the same parent
	// once its last open child has gone, here done, which no row of blocked names: it stands there
	// until the admission pass takes it back to the start it held, and its held row names nothing.
	// The root holds no row: its own first phase waits for its open child LEGION-101 (the
	// children-first wait), and the pass takes the row of such a waiter back.
	awaitingChildren := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted),
			treeMember("LEGION-101", "LEGION-100", "LEGION-100", "in_progress", phase.AwaitingChildren)},
		gates:  map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
		mirror: []record.DispatchIssueRow{{Key: "LEGION-102", Project: "LEGION", Status: "todo", Parent: "LEGION-101"}},
	}
	childrenFinished := awaitingChildren
	childrenFinished.mirror = []record.DispatchIssueRow{{Key: "LEGION-102", Project: "LEGION", Status: "done", Parent: "LEGION-101"}}
	// A root held before its retro for the issue beneath it, a parent whose plan has no acceptance
	// step (record.HoldForChildren), in a running tree under an open gate, and that child at work
	// holding the row its phase keeps. The parent keeps no slot while held before its retro,
	// even with a live binding (record.SlotRule.KeepsSlotAt).
	heldParent := treeRoot("LEGION-100", "needs_review", phase.Held)
	heldParent.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
	childrenBeforeRetro := projectionStore{
		issues: []record.Issue{heldParent, treeMember("LEGION-101", "LEGION-100", "LEGION-100", "in_progress", phase.Implementing)},
		slots:  []record.Slot{{Issue: "LEGION-101", Index: 0, AdmittedAt: projectedAt}},
		gates:  map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}
	// A root whose task was stopped in its merge (record.HoldTaskStopped), in a tree under
	// an open gate. The root has no live binding, so it keeps no slot where it stands.
	stoppedRoot := treeRoot("LEGION-100", "needs_review", phase.Held)
	stoppedRoot.Hold = &record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}
	taskStopped := projectionStore{
		issues: []record.Issue{stoppedRoot},
		gates:  map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": openGate("LEGION-100", opened)},
	}

	// A root on a new run, generation 2, that a person moved to in_progress: the merge of its pull
	// request closed it, the reopen opened the run at admitted with its gate cleared, and only a
	// person's todo queues it (record.LineFacts.AwaitsTodo). The blocked fixture is a child that
	// held its own gate as a root, on its new run at in_progress under a root at admitted that
	// holds its slot under a shut gate, which an unfinished Dispatch link holds where it stands:
	// its run starts as a root's does (record.Chains.StartsAsRoot), so it waits for its todo too.
	newRunRoot := treeRoot("LEGION-100", "in_progress", phase.Admitted)
	newRunRoot.Generation = 2
	awaitingTodo := projectionStore{issues: []record.Issue{newRunRoot}}
	newRunChild := treeMember("LEGION-101", "LEGION-101", "LEGION-100", "in_progress", phase.Admitted)
	newRunChild.Generation, newRunChild.HoldsGate = 2, true
	awaitingTodoLinked := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted), newRunChild},
		slots:  []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		gates:  map[string]map[record.DesignStep]record.DesignGate{"LEGION-100": shutGate("LEGION-100")},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "in_progress", Blockers: []string{"LEGION-900"}, Parent: "LEGION-100"},
			{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
		},
	}

	byRoot := []string{"LEGION-100"}
	const (
		unknownSentence = "Its Dispatch chain is unknown: the daemon's copy of Dispatch's issues cannot show it to its top at LEGION-99 " +
			"(a row the copy lacks, a loop or more than 32 links), and the daemon starts nothing of it while the chain is unknown."
		labelOffSentence = "No issue above it is in Legion's work and its record says the legion label is off, so nothing hands it to the daemon."
		ancestrySentence = "Its Dispatch parent is not in Legion's work, and LEGION-100, above that parent, is: it stands as LEGION-100's unreleased work."
		awaitingSentence = "Its top issue, LEGION-100, has handed work to a person, and the daemon starts nothing under it before that issue resumes."
		gateSentence     = "A design gate it waits for stands shut: LEGION-100 waits for a person's approval of each gated step's document " +
			"at its current version, and the daemon starts nothing under it until it opens."
		todoSentence = "It waits for a person's todo to start its run: Dispatch shows it in work at a status other than todo, " +
			"and the daemon starts no architect for its run before Dispatch shows the issue at todo."
	)
	fixtures := map[heldEntry]heldFixture{
		{record.HeldChainUnknown, api.WhyBlocked}: {linked(unknownChain, "LEGION-100"),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldChainUnknown, HeldBy: []string{"LEGION-99"}}, unknownSentence},
		{record.HeldChainUnknown, api.WhyUnlisted}: {unknownChain,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldChainUnknown, HeldBy: []string{"LEGION-99"}}, unknownSentence},
		{record.HeldLabelOff, api.WhyBlocked}: {labelOffWithChild,
			api.HeldIssue{Issue: "LEGION-100", Reason: record.HeldLabelOff}, labelOffSentence},
		{record.HeldLabelOff, api.WhyUnlisted}: {labelOff,
			api.HeldIssue{Issue: "LEGION-100", Reason: record.HeldLabelOff}, labelOffSentence},
		{record.HeldAncestry, api.WhyBlocked}: {linked(ancestry, "LEGION-102"),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldAncestry, HeldBy: byRoot}, ancestrySentence},
		{record.HeldAncestry, api.WhyUnlisted}: {ancestry,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldAncestry, HeldBy: byRoot}, ancestrySentence},
		{record.HeldRootAwaitingPerson, api.WhyBlocked}: {linked(awaitingPerson, "LEGION-100"),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldRootAwaitingPerson, HeldBy: byRoot}, awaitingSentence},
		{record.HeldRootAwaitingPerson, api.WhyUnlisted}: {awaitingPerson,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldRootAwaitingPerson, HeldBy: byRoot}, awaitingSentence},
		{record.HeldDesignGate, api.WhyBlocked}: {linked(shutTree, "LEGION-100"),
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldDesignGate, HeldBy: byRoot}, gateSentence},
		{record.HeldDesignGate, api.WhyUnlisted}: {shutTree,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldDesignGate, HeldBy: byRoot}, gateSentence},
		{record.HeldAwaitingTodo, api.WhyBlocked}: {awaitingTodoLinked,
			api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldAwaitingTodo}, todoSentence},
		{record.HeldAwaitingTodo, api.WhyUnlisted}: {awaitingTodo,
			api.HeldIssue{Issue: "LEGION-100", Reason: record.HeldAwaitingTodo}, todoSentence},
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
	unwalked := []record.HeldReason{record.HeldAtWork, record.HeldTreeClosed, record.HeldTreeParked}

	for word, entry := range heldSentences {
		for _, state := range entry.states {
			if _, walked := fixtures[heldEntry{word, state}]; !walked && !slices.Contains(unwalked, word) {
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

// The sentence rule heldSentences states: every sentence says what is true of the issue now and
// what does not start it, and never promises what will start it. The phrases below are some of
// the ways such a promise has been written, so a sentence that carries one breaks the rule; the
// literal-text walk above (TestEveryEntryOfTheHeldSentenceTableIsServedThroughTheWholePass) is
// what holds each sentence to its approved text.
//
// The last phrase is a claim the rule forbids for another reason: "nothing of that tree runs" or
// "starts" is false while a done member's production check is open, since a check look is the
// one start an issue out of the workflow still runs. What is true of such a tree is that the
// daemon starts no issue of it, which is what the sentences say.
func TestNoHeldSentencePromisesAStart(t *testing.T) {
	for word, entry := range heldSentences {
		sentence := entry.sentence("LEGION-1")
		for _, promise := range []string{"starts when", "start when", "will start", "is started",
			"nothing of that tree", "nothing of the tree", "nothing of this tree"} {
			if strings.Contains(sentence, promise) {
				t.Errorf("the sentence of %s breaks the sentence rule (%q): %s", word, promise, sentence)
			}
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
		slots: []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: projectedAt}},
		gates: map[string]map[record.DesignStep]record.DesignGate{
			"LEGION-100": openGate("LEGION-100", projectedAt.Add(-time.Hour))},
		mirror: []record.DispatchIssueRow{
			{Key: "LEGION-101", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-900"}, Parent: "LEGION-100"},
			{Key: "LEGION-900", Project: "LEGION", Status: "todo"},
		},
	}
	blockedWhy(t, store,
		api.HeldIssue{Issue: "LEGION-101", Reason: record.HeldDispatchBlocker, HeldBy: []string{"LEGION-900"}},
		[]string{"LEGION-900"},
		api.WhyView{State: api.WhyBlocked, Reason: "It waits on LEGION-900, which is not done."})
}

// A child whose own blocked_by link holds it under an issue above it reads the cycle sentence
// whatever its held word, because nothing else in the state says that the issue it waits on is
// waiting for it; `admission.held` still names its held word beside it. The child ran as a root
// and holds its own gate (record.Issue.HoldsGate), which stands shut, so its word is design_gate,
// which heldSentences serves under `blocked`; its Dispatch parent is a root under an open gate,
// which is what makes the children-first rule read the children under it and name the cycle.
func TestABlockedChildInACycleReadsTheCycleWhateverItsHeldWord(t *testing.T) {
	child := treeRoot("LEGION-101", "todo", phase.Admitted)
	child.HoldsGate = true
	store := projectionStore{
		issues: []record.Issue{treeRoot("LEGION-100", "todo", phase.Admitted), child},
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
	if row.Reason != wantRow.Reason || !slices.Equal(row.HeldBy, wantRow.HeldBy) {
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
