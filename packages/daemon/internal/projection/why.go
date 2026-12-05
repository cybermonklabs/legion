// Package projection: this file holds the one rendered answer an issue that is not working now
// carries on its own view (api.Issue.Why) — the five states, the sentence of each fill they can
// be read from, and the list render they share. Project calls whyStates once the line and
// `blocked` are both in hand (project.go), and why_state_test.go beside it reads the answers off
// a projected state. The waiting line's own sentence is the file next to it
// (waiting_line_reason.go), which a member of the line carries here as well.
package projection

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// whyStates fills the one rendered answer an issue that is not working now carries on its own
// view (api.Issue.Why): the state word, and the sentence that says why, from whichever fact
// holds the issue. state is the projection so far, whose `admission.active`,
// `admission.waiting` and `admission.blocked` are all filled and whose members of the line
// carry the sentence already rendered for them (api.WaitingLineView.Reason); own are this
// project's own records; running are the roots whose trees run (record.RunningRoots), which is
// what says the work of an issue in accepting, retro or merging is going on; held are the trees
// the work hold holds, by root, each with the record of its hold (heldTrees); stranded are the claims the
// daemon judges nothing will wake, handed to Project because this package may not read
// internal/workflow; rows is the Dispatch mirror this pass judged the links from, and facts the
// pass's own (record.LineFacts): its children-first judgement (ChildWaits, record.ChildWaitsOf),
// each tree's design gate by its root (Gates), which the design gate's sentence reads
// (heldReason), and the slot rule the state is read under (Rule).
//
// The five states are read in one order, so no issue carries two answers: claim_stopped, then
// held, then waiting, then blocked, then unlisted. claim_stopped is first because its fact is
// about the issue's worker rather than its place in a queue, and an issue at work whose worker
// stopped is the commonest question a reader brings. held comes next: the work hold
// (`gates.hold: work`) stops the worker of each member of the tree it holds at a phase worker's
// phase but merging, whose merger at work goes on, and at step, a role the deployment defines, so
// that is why such an issue does not work, whatever list places it (workHeld). An issue that
// matches none of the five carries no answer at all: an issue of `admission.active` whose worker is
// running, an issue at phase.Held whose hold came from a phase that keeps a slot and which holds
// that slot, which stands in that same list, and an issue whose work is running in accepting,
// retro or merging, which holds no slot since dispatch://INFRA-2560 and so stands in none of the
// three lists that place an issue, only in `admission.held` (atWorkInSlotlessPhase). An issue at
// phase.Held that gave its slot back to wait on another issue stands in the line and reads
// `waiting` (blockers.waitsOf). A hold from accepting, retro or merging keeps no slot
// (record.KeepsSlot, which reads record.StandsAt), and no worker of such an issue runs, so it is
// in neither of those two and is answered by the last arm. An issue of `admission.active` whose
// next change's start waits for the head its last pull request merged reads `waiting` instead
// (nextChangeStartWaitReason): no role of it starts while no place has given that head, so its
// slot holds no work.
//
// A blocked issue and an unlisted one may read the sentence of the held word the record carries
// for it; heldSentences states the rule, which covers the order of the blocked arm's three
// sentences, the words each arm serves and what every such sentence may say.
//
// The scope is this project's own records that the record holds in the workflow
// (record.InWorkflow). An issue the record does not hold there — done, backlog, icebox,
// triage — carries no answer, an issue of another project carries none, since admission is
// judged over this project's records alone, and an issue the workflow does not record at all,
// an operator's claim, is in no record of own and so carries none either.
//
// The three blocked fills read the links and the children-first waits from the two judgements
// this pass holds apart, and never from state.Admission.Blocked: that list merges both into one
// record.BlockedIssue apiece (blockers.Blocked), so a reader of it cannot tell a Dispatch link
// from an open child, and the fills need them apart. The published list is read for the two
// things only it says: which issues something holds, which is the `blocked` state's own
// membership, and what a member of the line a link holds waits on where the links half names
// nothing for it, the one fallback in this file (the waiting arm below).
func whyStates(state *api.State, own []record.Issue, running map[string]struct{}, holds map[string]record.WorkHold,
	stranded []supervise.Claim, rows map[string]blockers.Row, facts record.LineFacts,
) {
	// The stranded claim each issue's answer names. The set reports two kinds of claim and no
	// others (workflow.Stranded) — the worker of the issue's phase, and the tree's architect —
	// so where one issue has both, the worker is the one named: its stop is the one that holds
	// this issue's own phase, and the architect's is the whole tree's.
	stoppedAt := make(map[string]supervise.Claim, len(stranded))
	for _, stopped := range stranded {
		if named, known := stoppedAt[stopped.Issue]; known && named.Role != claim.RoleArchitect {
			continue
		}
		stoppedAt[stopped.Issue] = stopped
	}
	// The three lists that place an issue: the line and the blocked list each answer a state of
	// their own, read from their own set below, and `active` is read for `unlisted` alone, which
	// is the issue in none of the three. `admission.trees` is not among them, because it names
	// the roots of live trees rather than placing an issue, so a root stands here on the same
	// terms as a child.
	inLine := make(map[string]struct{}, len(state.Admission.Waiting))
	for _, key := range state.Admission.Waiting {
		inLine[key] = struct{}{}
	}
	// Which issues something holds and what the published list says each of them waits on: the
	// membership the `blocked` state is read by, and the fallback of the clause a member of the
	// line a link holds carries, for an issue the links half names nothing for — a root of the
	// line whose wait blockers.LineWaitsOn judged.
	blocked := make(map[string][]string, len(state.Admission.Blocked))
	for _, row := range state.Admission.Blocked {
		blocked[row.Issue] = row.BlockedBy
	}
	// The issues holding a slot, which `unlisted` is the complement of together with the two
	// sets above. Only those two sets' own arms read them, so this holds the slots alone: the
	// arm that reads it is reached only by an issue neither of them names.
	active := make(map[string]struct{}, len(state.Admission.Active))
	for _, key := range state.Admission.Active {
		active[key] = struct{}{}
	}
	// Each cycle the children-first judgement named, by the child whose own blocked_by link
	// holds it under an ancestor (record.OpenChild.Cycle): the one fact of the three blocked
	// fills a reader can get nowhere else.
	cycles := make(map[string]string, len(facts.ChildWaits))
	for _, wait := range facts.ChildWaits {
		for _, child := range wait.Open {
			if child.Cycle != "" {
				cycles[child.Key] = child.Cycle
			}
		}
	}
	// The one word the record carries for each issue it holds in the workflow that stands in
	// neither the slots nor the line, with the issues that hold it (record.HeldList, read into
	// state.Admission.Held before this pass runs). Every issue the `unlisted` arm reaches has a
	// row here, because that list is built over the same two lists this arm is the complement
	// of, so an issue in none of them is an issue of the held list. A key the map does not hold
	// reads the zero row all the same, whose word is no word of the ladder and whose sentence
	// is the fallback: an answer a reader can act on beats none where a later pass publishes
	// the two lists differently. The `blocked` arm reads it too, by the rule heldSentences states.
	causes := make(map[string]record.HeldIssue, len(state.Admission.Held))
	for _, row := range state.Admission.Held {
		causes[row.Issue] = row
	}
	for _, issue := range own {
		view, projected := state.Issues[issue.Key]
		if !projected || !record.InWorkflow(issue) {
			continue
		}
		stopped, stoppedClaim := stoppedAt[issue.Key]
		_, waiting := inLine[issue.Key]
		_, held := blocked[issue.Key]
		var why *api.WhyView
		switch {
		case stoppedClaim:
			why = &api.WhyView{State: api.WhyClaimStopped, Reason: claimStoppedReason(issue, stopped)}
		case workHeld(issue, running, holds):
			why = &api.WhyView{State: api.WhyHeld, Reason: workHeldReason(issue, holds[issue.Tree])}
		case waiting:
			// The member's own sentence, and one more clause where a link holds it as well as
			// the line. The clause is added here and never inside the line's own `reason`: the
			// two are separate fields, and only `why` carries it. Every member of
			// `admission.waiting` carries a view of the line with a sentence in it, since the
			// fill that listed it rendered one (Project, over record.LineEntry), so both are
			// read without a guard.
			reason := view.WaitingLine.Reason
			if held {
				// What this member waits on: the links this pass judged for it
				// (blockers.Holds), and the published row where that half names nothing — a
				// root of the line whose wait blockers.LineWaitsOn judged. The links are
				// judged for a member something holds and for no other, since a member
				// nothing holds reads no clause whatever they say.
				waitsOn := blockers.Holds(rows, issue)
				if len(waitsOn) == 0 {
					waitsOn = blocked[issue.Key]
				}
				if clause := linkReason(waitsOn); clause != "" {
					reason += " " + clause
				}
			}
			why = &api.WhyView{State: api.WhyWaiting, Reason: reason}
		case held:
			// The cycle first, then the held word's sentence where heldSentences serves the word
			// under `blocked`, then the links and children: heldSentences states the rule.
			cycle := cycles[issue.Key]
			if cycle == "" {
				if reason, serves := heldReason(api.WhyBlocked, causes[issue.Key], facts.Gates); serves {
					why = &api.WhyView{State: api.WhyBlocked, Reason: reason}
					break
				}
			}
			// The links this pass judged, read once for the two fills that name them: the
			// children fill names them after the children it waits for, and the link fill is
			// the whole of them.
			links := blockers.Holds(rows, issue)
			why = &api.WhyView{State: api.WhyBlocked, Reason: blockedReason(cycle, facts.ChildWaits[issue.Key], links)}
		default:
			// Neither the line nor `blocked` names it, so this arm reads out the kinds that
			// are working now before it names the rest, and reads the close of a merged issue
			// in verifying. The two working kinds carry no answer, because `why` answers for an
			// issue that is not working now: an issue holding one of the cap's slots, which
			// `admission.active` names, and an issue whose work is running in accepting, retro or
			// merging, which holds no slot and so stands in `admission.held` rather than in a
			// list this pass reads (atWorkInSlotlessPhase). The one slot holder that is not working
			// now is an issue whose next change's start waits for the head its last pull request
			// merged, which reads `waiting` while no place has given one.
			if _, placed := active[issue.Key]; placed {
				reason := nextChangeStartWaitReason(issue)
				if reason == "" {
					continue
				}
				why = &api.WhyView{State: api.WhyWaiting, Reason: reason}
				break
			}
			if atWorkInSlotlessPhase(issue, running, facts) {
				continue
			}
			cause := causes[issue.Key]
			// A merged issue in verifying, which no role works and which holds no slot, stands in
			// none of the three lists: it waits for its close, and the sentence names the first
			// thing the close waits for (closeWaitReason, over the view's closeWait). It reads
			// this where its tree still runs. A parked or closed tree's word wins over it
			// (treeStopped), the way an open link or child wins in the blocked arm above, so a
			// reader of an issue whose tree will move nothing reads that word, which says so,
			// rather than what the close waits for that nothing will reach.
			if issue.Phase == phase.Verifying && !treeStopped(cause.Reason) {
				why = &api.WhyView{State: api.WhyWaiting, Reason: closeWaitReason(view.CloseWait)}
				break
			}
			reason, _ := heldReason(api.WhyUnlisted, cause, facts.Gates)
			why = &api.WhyView{State: api.WhyUnlisted, Reason: reason}
		}
		// An issue whose sentence renders nothing is served no `why` at all, rather than a state
		// word with no reason beside it: it is the rule the line's own sentence is served by
		// (waitingLineReason), and the two answers a reader reads together stay together.
		if why.Reason == "" {
			continue
		}
		view.Why = why
		state.Issues[issue.Key] = view
	}
}

// treeStopped is a held word that says the issue's whole tree will move nothing: its root stands
// parked in backlog or icebox, or its tree is closed (record.HeldTreeParked, record.HeldTreeClosed).
// `why` reads such a word in place of a verifying issue's close, since the close waits on what the
// tree will not reach and the word is what says so.
func treeStopped(reason record.HeldReason) bool {
	return reason == record.HeldTreeParked || reason == record.HeldTreeClosed
}

// claimStoppedReason is the sentence of an issue a stranded claim names (api.WhyClaimStopped):
// where the issue's work stands, which claim stopped and the state it stopped in, and that
// nothing will take it up again. The two fills are the two kinds of claim the stranded set
// reports — the worker of the issue's phase, named by its role, and the tree's architect, whose
// claim is the tree's rather than this issue's — and each names the state the set carries with
// the claim rather than one read of its own: the set is the daemon's judgement, and a claim at
// suspended, failed or retired that is not in it is waiting for a start the daemon has queued.
func claimStoppedReason(issue record.Issue, stopped supervise.Claim) string {
	if stopped.Role == claim.RoleArchitect {
		return fmt.Sprintf("Its phase is %s and its tree's architect claim is stranded at %s, so nothing will wake it.",
			issue.Phase, stopped.State)
	}
	return fmt.Sprintf("Its phase is %s and the %s's claim is stranded at %s, so nothing will wake it.",
		issue.Phase, stopped.Role, stopped.State)
}

// heldTrees is the trees the work hold holds now, by root, each with the record of its hold: the
// records holds names (record.Store.WorkHolds) whose root is one of own at the tree run the
// record was written at. A record of an older tree run is of a run that has ended,
// whose hold the newer run is not held by.
func heldTrees(own []record.Issue, holds []record.WorkHold) map[string]record.WorkHold {
	if len(holds) == 0 {
		return nil
	}
	generations := make(map[string]uint64, len(own))
	for _, issue := range own {
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			generations[issue.Key] = issue.TreeRun()
		}
	}
	held := make(map[string]record.WorkHold, len(holds))
	for _, hold := range holds {
		if generation, recorded := generations[hold.Tree]; recorded && generation == hold.RootGeneration {
			held[hold.Tree] = hold
		}
	}
	return held
}

// workHeld is whether the work hold holds issue's work (api.WhyHeld): its tree runs and
// the hold holds it (heldTrees), and its phase is a phase worker's whom the hold stops
// (claim.HeldByWorkHold), or step, the phase a role the deployment defines runs as
// (plan.RunsAs), which phase.RoleFor names no role for and whose every role the hold stops. An
// issue whose phase is its architect's — a root writing its design, a member in accepting — or its
// merger's, whom the work hold does not stop (under either value the start of a merger that has
// not started waits at its own fence of the gate, the outbox's mergerWaitsForTheDesignGate, and a
// merger at work goes on), or that has not started is no issue the hold stops, and is answered as
// it would be without the hold.
func workHeld(issue record.Issue, running map[string]struct{}, holds map[string]record.WorkHold) bool {
	if _, held := holds[issue.Tree]; !held {
		return false
	}
	if _, runs := running[issue.Tree]; !runs {
		return false
	}
	return issue.Phase == phase.Step || claim.HeldByWorkHold(phase.RoleFor(issue.Phase))
}

// workHeldReason is the sentence of an issue the work hold holds (api.WhyHeld): its phase, its
// tree, and the version of the gated document that closed the tree's design gate.
func workHeldReason(issue record.Issue, hold record.WorkHold) string {
	return fmt.Sprintf("Its phase is %s, and the work hold holds the work of its tree %s until every gated step stands open again: "+
		"version %d of its %s document (%s) closed the design gate.", issue.Phase, hold.Tree, hold.Version, hold.Step, hold.ArtifactID)
}

// nextChangeStartWaitReason is the sentence of an issue whose next change's start waits for the
// final head its last pull request merged (api.WhyWaiting), and "" for every other issue. The
// condition is the one under which every start of the issue's roles carries the start at the
// branch and no place has given a head: the issue stands on a next change (record.OnNextChange)
// whose start at the branch has not run at its generation (record.Issue.BranchStartedGeneration),
// with a base to start from, which is when workflow's nextChangeStartAt names the branch; and its
// merge snapshot names no head (record.Merge.Head), whatever pull request number the snapshot
// names. The outbox's startMergedHead reads the same field, and writes any head GitHub answers
// onto the merge snapshot (record.Store.FillMergeHead), so the record names the head from then on
// and `why` reads `waiting` only while no place has given one; the mark that the start at the
// branch ran at the issue's generation ends the sentence as well.
func nextChangeStartWaitReason(issue record.Issue) string {
	if !record.OnNextChange(issue) || issue.BranchStartedGeneration >= issue.Generation ||
		(issue.Merge.Base == "" && issue.DefaultBranch == "") || issue.Merge.Head != "" {
		return ""
	}
	merged := "its last pull request merged"
	if issue.Merge.Number > 0 {
		merged = fmt.Sprintf("its last pull request, #%d, merged", issue.Merge.Number)
	}
	return fmt.Sprintf("Its next change's start at %s waits for the final head that %s: "+
		"a head that the record names, or that a read of GitHub gives. The record names none.",
		claim.IssueBranch(issue.Key), merged)
}

// blockedReason is the sentence of an issue something holds where it stands (api.WhyBlocked),
// from the three judgements the state's `blocked` has merged by the time it is published: the
// cycle a child's own blocked_by link makes with an ancestor, the open children below an issue
// whose first phase waits for them, and the Dispatch links an issue waits on.
//
// The cycle is read first and alone, because a cycle is a link too and reading either of the
// others first would hide the one fact a reader cannot get anywhere else — that the issue it
// waits on is the issue waiting for it, and that only a person taking the link off ends it.
//
// The other two are two holds and not one, and an issue both of them hold reads both sentences,
// the children first because they are the issues below it and the links are not. Closing the
// children would free an issue a link holds as well no sooner than it frees nothing, which the
// children sentence alone tells a reader it would, and `admission.blocked` has named both all
// along (blockers.Blocked merges them into one row). links is what the links half judged for
// this issue (blockers.Holds) alone, and the published row is read nowhere here: where that
// half names nothing for an issue that list holds, the row came from the children-first
// judgement (record.ChildWaitRows), which is a parent whose open children the second arm
// answers or a cycle child the first one does, so the last line is reached with the links in
// hand.
func blockedReason(cycle string, wait record.ChildWait, links []string) string {
	if cycle != "" {
		return fmt.Sprintf("A blocked_by link holds it under %s, which stands above it in its own tree.", cycle)
	}
	if len(wait.Open) > 0 {
		open := make([]string, 0, len(wait.Open))
		for _, child := range wait.Open {
			open = append(open, child.Key)
		}
		children := fmt.Sprintf("Its own first phase waits for the open issues below it: %s.", englishIssues(open))
		if clause := linkReason(links); clause != "" {
			return children + " " + clause
		}
		return children
	}
	return linkReason(links)
}

// linkReason is the clause that names the Dispatch issues an issue waits on that are not done:
// the whole sentence of the link fill of `blocked`, and the last clause of a member of the line
// a link holds as well (whyStates). The relative clause agrees with the list, so one issue reads
// `which is not done`. An empty list renders nothing: an issue whose blockers this pass cannot
// name is served no sentence naming none.
func linkReason(waitsOn []string) string {
	switch len(waitsOn) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("It waits on %s, which is not done.", waitsOn[0])
	}
	return fmt.Sprintf("It waits on %s, which are not done.", englishIssues(waitsOn))
}

// atWorkInSlotlessPhase is an issue whose work is running now in a phase that holds no slot:
// accepting, where the architect that owns the issue reads the head the issue's worker built, its
// retro, and its merge. Since dispatch://INFRA-2560 such an issue holds none of the cap's slots
// (record.SlotRule.PhaseKeepsSlot), so `admission.active` does not name it and it reaches the last arm of
// whyStates standing in none of the three lists that place an issue: the held list names it
// instead, under the ladder's at_work where no earlier word is true of it (record.HeldAtWork).
// "Holds no slot because its phase keeps none" is read of the rule the state is read under
// (record.LineFacts.InSlotlessPhase over facts): under the daemon's own those are
// the three phases above, and under a rule that keeps a slot in one of them an issue standing
// there without its slot is no issue at work this arm leaves alone, and is served `unlisted`.
//
// It is served no answer, which is the answer of every issue that is working now: holding a slot
// and being at work were one thing until that change separated them, and the slot holder at work
// carries none either. Served `unlisted` instead it would read a sentence of the held list about
// an issue `why` exists to leave alone, and a reader of `why` would take an issue whose worker
// runs for one that is not working. This arm is the one place `why` parts from the held list:
// the list says where the issue stands, and `why` that nothing is to be answered for it.
//
// The phase alone cannot say it, and that is what this reads the work for. An issue standing in a
// phase that holds no slot is an issue the cap has stopped counting, not by that alone an issue a
// worker is running: a member of a tree that has
// stopped stands in exactly the same phase as a member of a tree that is working. The two terms
// of work are the tree and the claim, which is the pair the measure of a stalled tree reads
// (admit's tellStalledTrees, over record.RunningRoots and record.TreeQuiet.AtWork), and this
// file reads each of them where it is already answered.
//
// The tree is this arm's own term: running is the roots whose trees run (record.RunningRoots,
// over record.TreeRuns), and nothing of a tree that does not run is being worked on, whatever
// phase its members stand in. A root a person parked is the shape that proves it: its linger
// suspends every claim of its members while their Dispatch status stands, so the record holds
// them in the workflow (record.InWorkflow) and whyStates reads them, and nothing of them runs
// again until the root is admitted afresh. Such a member is served `unlisted` with its held
// word's sentence, as it was before accepting, retro and merging stopped holding a slot: the park
// takes the slot of every member of the tree it stops back whatever the phase
// (record.NeedsSlot), so such a member stood in none of the three lists then either.
//
// The claim is the first arm's and is not read again here. A claim nothing will wake is the
// daemon's own judgement (workflow.Stranded, which refuses a tree that does not run by this same
// rule), and whyStates reads it before everything else as claim_stopped, so the claims left for
// this arm are the live ones: at work, or resting between turns with the daemon to prompt them.
// A resting claim is no work under way for the stalled-tree measure, but that measure asks it of
// a whole tree nothing of which has moved for hours; one idle worker of one issue says nothing
// of the sort, and an issue served `unlisted` between two turns of the worker doing its work
// would tell a reader the work had stopped.
//
// A held issue answers false here whatever phase its hold came from, which is the first term of
// the pair below and not a reading of the raw phase: the rule's complement reads the phase a hold
// came from (record.StandsAt), so an issue held from its retro stands in its retro in every
// rule the slot is judged by, and the term beside it is what puts the record's own `held` back
// for this one question. A hold is what stops the work: no worker of a held issue runs, so it is
// served `unlisted` with its held word's sentence — never at_work's, which the ladder refuses a
// held issue (record.HeldReasonOf) — and the hold is what a reader of it asks about.
func atWorkInSlotlessPhase(issue record.Issue, running map[string]struct{}, facts record.LineFacts) bool {
	if issue.Phase == phase.Held || !facts.InSlotlessPhase(issue) {
		return false
	}
	_, runs := running[issue.Tree]
	return runs
}

// heldSentences is the sentence table of `why`'s held words: for each word of record.HeldReason
// that `why` can serve, the states it serves the word under (states) and the sentence it serves
// (sentence), rendered over heldBy, the issues of the row record.HeldList published for the
// issue, joined by englishIssues. It is the one statement of the rule below; whyStates reads it
// in both arms that serve a held word, through heldReason (heldWordReason). The design gate's
// word is the one exception to the table's sentence: a tree whose root holds a step on an
// ancestor's approval reads basisGateReason instead.
//
// The arms. A blocked issue (api.WhyBlocked) reads one of three sentences, in this order. First,
// a child whose own blocked_by link holds it under an ancestor in its tree (a children-first
// cycle, record.OpenChild.Cycle) reads the cycle sentence alone (blockedReason), whatever its
// held word: nothing else in the state says the issue it waits on is waiting for it, and
// `admission.held` still names the held word beside it. Else, an issue whose word this table
// serves under `blocked` reads that sentence rather than the sentence of the links or children
// that hold it: closing those would not free it while that word stands, so `why` and
// `admission.held` name one cause. Those served there are the words the ladder reads before
// dispatch_blocker (record.HeldBefore), and a test holds the two lists equal. Else — the word is
// dispatch_blocker, children_first or a later one, or the issue has no held row — it reads
// blockedReason, whose own text names the links and children.
//
// An issue the record holds in the workflow that stands in none of the three lists that place
// one (api.WhyUnlisted) reads its word's sentence under `unlisted`. Every word but
// dispatch_blocker, children_first and close_waits can reach that arm: dispatch_blocker and
// children_first cannot because every issue the ladder gives either of them stands in
// `admission.blocked`, and close_waits cannot because every issue the ladder gives it stands in
// verifying, which whyStates answers `waiting` before it reads a held word (closeWaitReason). The
// state word is `unlisted` and not `held`, because `held` is a phase of the workflow, whose issues
// the daemon has started: one held from a phase that keeps a slot stands in `admission.active`, or
// in `admission.waiting` while it waits on another issue (blockers.waitsOf).
// at_work's entry is served to few issues: the issues that read at_work stand in accepting, retro
// or merging and are not held (record.HeldAtWork), and one whose work runs in a tree that runs is
// served no answer at all (atWorkInSlotlessPhase), so that entry is served only to a member in
// accepting, retro or merging of a tree that runs nothing.
//
// The fallback is unclassified's sentence, the ladder's own last word, which says that no rule
// of the held list names what the issue waits for. An unlisted issue whose word the table lacks,
// or does not serve under `unlisted`, reads it, and so does an unlisted issue whose key the held
// list carries no row for at all. A word added to the ladder (record.HeldReasonOf) is given its
// entry here; given none, it reads the fallback, which says less than the row beside it knows.
//
// The sentence rule. Every sentence here says what is true of the issue now and what does not
// start it, and never promises what will start it: the ladder names the first of the words true
// of an issue, so the end of that one hold starts nothing where a later word holds it too. The
// ladder is the authority on which issue reads which word (record.HeldReasonOf), and each
// constant's own doc comment is the authority on what the word means.
var heldSentences = map[record.HeldReason]heldSentence{
	record.HeldTreeClosed: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its tree is closed: " + heldBy + " has finished, or lingers after leaving the workflow, " +
			"or waits in the line for the promotion that opens its tree again, and the daemon starts no issue of that tree; " +
			"in the last case that root's promotion ends this hold."
	}},
	record.HeldTreeParked: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its tree is parked: " + heldBy + " stands in backlog or icebox, " +
			"and the daemon starts no issue of that tree until that root is put back at todo."
	}},
	record.HeldLabelOff: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(string) string {
		return "It is the root of its own tree and its record says the legion label is off, " +
			"so nothing hands it to the daemon."
	}},
	record.HeldAncestry: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its Dispatch chain reaches live work above it: " + heldBy + ". " +
			"It stands as that tree's unreleased work."
	}},
	record.HeldRootAwaitingPerson: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "Its tree's root, " + heldBy + ", has handed work to a person, " +
			"and the daemon starts no issue of that tree before that root resumes."
	}},
	record.HeldAwaitingChildren: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(string) string {
		return "It waits on its open children: the daemon runs no phase of its own work, and holds the " +
			"start it had, while a child of it is open."
	}},
	record.HeldDesignGate: {states: []api.WhyState{api.WhyBlocked, api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "The design gate of its tree stands shut: " + heldBy + " waits for a person's approval of each gated " +
			"step's document at its current version, and the daemon starts no issue of that tree until it opens."
	}},
	record.HeldAcceptedAncestor: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "The daemon has accepted the head of " + heldBy + " that the last step of its task passed, and " + heldBy + " stands above it, " +
			"so nothing of its own work starts while that issue stands in retro or merging."
	}},
	record.HeldChildrenBeforeRetro: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(heldBy string) string {
		return "It passed the last step of its task, which is not the owner's acceptance, so the daemon holds it before its retro " +
			"while these issues beneath it are still in the workflow: " + heldBy + ". Its retro does not start while one of them is."
	}},
	record.HeldTaskStopped: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(string) string {
		return "Its task was stopped, by its owner or by a failed step that had no step to return to, so no step of the task runs " +
			"until a later version of its plan changes the task (register_plan) or, on a root, a person sets it todo; a retry of its hold starts none."
	}},
	record.HeldAtWork: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(string) string {
		return "It stands in a phase that keeps no admission slot, and the waiting line does not carry it: " +
			"its workers run as they did, and no other issue holds it."
	}},
	record.HeldUnclassified: {states: []api.WhyState{api.WhyUnlisted}, sentence: func(string) string {
		return "The daemon holds it in the workflow, and it stands in neither the issues at work nor the waiting line, " +
			"so no slot has been offered to it. No rule of the held list says what it waits for."
	}},
}

// heldSentence is one entry of heldSentences: the states of `why` that serve the word's
// sentence, and the sentence over heldBy, the issues of the word's row already joined by
// englishIssues.
type heldSentence struct {
	states   []api.WhyState
	sentence func(heldBy string) string
}

// heldWordReason is the sentence heldSentences gives the word of cause under state, over the
// issues of cause's row, and whether the table serves that word under state. Where it does not,
// the sentence is the table's fallback, unclassified's, which the unlisted arm serves and the
// blocked arm passes over for blockedReason (heldSentences states the rule).
func heldWordReason(state api.WhyState, cause record.HeldIssue) (string, bool) {
	entry, listed := heldSentences[cause.Reason]
	serves := listed && slices.Contains(entry.states, state)
	if !serves {
		entry = heldSentences[record.HeldUnclassified]
	}
	return entry.sentence(englishIssues(cause.HeldBy)), serves
}

// heldReason is the sentence of cause's held word under state, and whether the table serves the
// word under state (heldWordReason). The design gate's word reads its own words instead for a tree
// whose root holds a step on an ancestor's approval (basisGateReason), since the table's sentence
// says that a person's approval of each gated step's document is what that root waits for.
func heldReason(state api.WhyState, cause record.HeldIssue, gates map[string]record.TreeGate) (string, bool) {
	reason, serves := heldWordReason(state, cause)
	if serves && cause.Reason == record.HeldDesignGate && len(cause.HeldBy) == 1 {
		if words := basisGateReason(cause.HeldBy[0], gates[cause.HeldBy[0]]); words != "" {
			return words, true
		}
	}
	return reason, serves
}

// basisGateReason is the sentence of the design gate's word for the tree of root, where root holds
// a step the tree is gated on that stands open on an ancestor's approval or waits on an ancestor's
// approval request (dispatch://INFRA-3320, R1 and R2); "" for a root that holds neither, which
// reads the table's sentence. The steps are the ones the gate holds the tree's work on
// (record.TreeGate.Required, over record.TreeSteps): the deployment's, in the order it names them,
// and a Verification document the root registered beside a deployment that gates the spec alone,
// which holds the tree as the spec does. Each is named with its own state: a step open on an
// ancestor's approval names that approval and no person's approval of the root's document, and a
// step that waits on an ancestor's request names that request. The sentence keeps the rule of
// heldSentences: it says what is true now and what does not start the tree, and promises nothing.
func basisGateReason(root string, gate record.TreeGate) string {
	steps := gate.Required()
	if !slices.ContainsFunc(steps, func(step record.DesignStep) bool { return gate.Rows[step].Basis != nil }) {
		return ""
	}
	words := []string{"The design gate of its tree stands shut, and the daemon starts no issue of that tree until it opens."}
	for _, step := range steps {
		row, registered := gate.Rows[step]
		switch {
		case !registered:
			words = append(words, fmt.Sprintf("No document of %s is registered for its %s step.", root, step))
		case row.OnBasis():
			// The basis version is the ancestor's latest version Dispatch reported the person's
			// approval standing for, which can be above the version the person approved
			// (record.GateBasis.Version), so the sentence names it as that.
			words = append(words, fmt.Sprintf("The %s step of %s stands open on an ancestor's approval: a person's approval of the %s of %s stands for its version %d.",
				step, root, step.Document(), row.Basis.Issue, row.Basis.Version))
		case row.PendingOnBasis():
			words = append(words, fmt.Sprintf("The %s step of %s waits on the ancestor's approval request %s, which asks a person to approve version %d of the %s of %s.",
				step, root, row.Basis.Pending.Ask, row.Basis.Version, step.Document(), row.Basis.Issue))
		case record.GateOpen(row):
			words = append(words, fmt.Sprintf("The %s step of %s stands open on a person's approval.", step, root))
		default:
			words = append(words, fmt.Sprintf("The %s step of %s waits for a person's approval of its %s at version %d.",
				step, root, step.Document(), row.LatestVersion))
		}
	}
	return strings.Join(words, " ")
}

// englishIssues is a list of issue keys as a person writes it: `INFRA-123` alone,
// `INFRA-123 and INFRA-456` for two, and `INFRA-1, INFRA-2 and INFRA-3` for three or more, in
// the order the judgement that named them gave them. It is the one list render the sentences of
// `why` share (whyStates), so no two of them punctuate a list differently.
func englishIssues(keys []string) string {
	if len(keys) < 2 {
		return strings.Join(keys, "")
	}
	return strings.Join(keys[:len(keys)-1], ", ") + " and " + keys[len(keys)-1]
}
