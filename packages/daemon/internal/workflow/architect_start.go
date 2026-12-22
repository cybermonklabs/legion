package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each shape of the start task carries one label of its own, as testerVerdictLabel ties a task's
// text to its reader: a test reads the shape a root was given by the label its text carries. No
// label is part of another, so a task carries the label of its own shape and of no other.
const (
	// ArchitectFreshTreeLabel is in the task of a tree nobody has architected.
	ArchitectFreshTreeLabel = "its tree is open at generation"
	// ArchitectCarriedPhaseLabel is in the task of a root a hand-over carried in.
	ArchitectCarriedPhaseLabel = "in the run a hand-over carried it into"
	// ArchitectGateRowsLabel is in the task of a root that holds design gate rows while its gate
	// is not open.
	ArchitectGateRowsLabel = "its design gate already stands part way"
	// ArchitectGateOpenLabel is in the task of a root at admitted whose design gate is open, as
	// the tree was last told it (record.TreeGate.ToldOpen).
	ArchitectGateOpenLabel = "its design gate is open"
	// ArchitectReadmittedLabel is in the task of a tree that ran at an earlier generation.
	ArchitectReadmittedLabel = "ran at an earlier generation"
	// ArchitectDecompositionLabel is the sentence that asks for a decomposition. Only a tree
	// nobody has architected is asked for one, so this label stands in that shape alone.
	ArchitectDecompositionLabel = "every child of your decomposition filed"
)

// ArchitectStart is everything the first task of a root architect is derived from, which is the
// record and nothing else. The record's part of it is read by one reader (ArchitectStartOf), and
// the derivation chooses the shape, so every start of a root architect and the narrowing of a held
// task read the root alike and derive the same shape from one record: admission's promotion and
// the sweep's raise (Engine.StartArchitect), the sweep's send of an entry the derivation raised
// (Engine.SendArchitectStart) and the daemon's narrowing of a held task (NarrowRootTask). What
// they can still differ in is the record, which each reads when it runs: a root that moved between
// a start and the narrowing of its held task is narrowed into the shape it stands in then. Decided
// is the one value the reader leaves to its caller (ArchitectStartOf says why).
type ArchitectStart struct {
	// Root is the tree's root as the record holds it: its key, its tree, the generation the tree
	// is open at, the phase it stands in and whether its run has stood in a phase of its own
	// (record.Issue.TakenBack).
	Root record.Issue
	// Carried says a hand-over carried the root in at the generation it stands at, which the
	// hand-over row of that generation says (ArchitectCarried): the root stands in the run that
	// hand-over carried it into, in the phase that came with it or in one it has moved to since,
	// which the record does not tell apart (ArchitectAtWork says why). The derivation reads it for
	// a root past phase.Admitted alone, so the reader reads that row for such a root alone.
	Carried bool
	// GateCarried says the hand-over that carried the root in brought its design gate with it
	// (record.HandedOverRoot.GateCarried), which it does where the tree it left had one. A tree
	// whose root was reopened in its linger has its gate cleared, so its children are handed over
	// with none, and their architects register their own steps
	// (internal/prompts/roles/architect-root.md). The reader reads it with Carried.
	GateCarried bool
	// PhaseFinished says the phase a carried root stands in is over by its own terminating fact
	// (PhaseFinished): it stands in merging and its pull request has merged, so the daemon starts
	// no worker of that phase again: the promotion that opens its tree passes it over (admit's
	// startMidPhaseMembers). The reader reads it for a carried root alone, the one root whose task
	// names that phase's worker.
	PhaseFinished bool
	// StackedMerge is the pull request whose merge finished a carried root's phase (PhaseFinished)
	// where that merge went into another issue's branch or a join branch
	// (record.PullRequest.MergedIntoIssueBase), nil for every other root. Such a merge is no merge
	// of the root: it closes nothing and moves no phase (merged, transition), so the root stays in
	// merging until a person closes it, or, after a merge into a join branch, whose change is on no
	// base, until a later merge of the task's branch, and its task says so in the words the merge's
	// notice uses (otherIssueBaseReason). The reader reads it with PhaseFinished, from the one row
	// that answers both (phaseFinishedBy).
	StackedMerge *record.PullRequest
	// Runs is the root's open runs (record.Store.OpenRuns), which say the role that works the phase
	// a carried root stands in (record.Issue.RunWorkerAt), whose start its task names. The reader
	// reads them for a carried root alone, as it reads PhaseFinished.
	Runs []record.Run
	// Gate is the steps the deployment gates and the design gate rows the root holds now
	// (record.Store.GatesOf). The zero value is a root that has registered nothing.
	Gate record.TreeGate
	// Served is the issue generation of the last confirmed task the tree's architect claim retired
	// that carried one (record.Store.ArchitectServed), zero where that tree has no architect claim
	// or its claim has retired no such task. It is a run, which the claim's own generation is not:
	// that counts the claim's launches, and the claim is kept from one run to the next.
	Served uint64
	// ServedEntry is the phase entry of the last confirmed task that claim retired that carried
	// one (supervise.Claim.ServedEntry, read by the same reader), zero where that tree has no
	// architect claim or its claim has retired no such task. A confirmed task of no entry, such as
	// a wake's, leaves it where it stood (supervise's retirePending, Claim.ServingEntry).
	ServedEntry int64
	// MembersRun says an issue of the root's tree other than the root stands past phase.Admitted
	// in the workflow (record.Store.TreeMembersRun): a member a re-admitted tree's first run starts
	// again (admit's startMidPhaseMembers), or one whose own first phase has started. The
	// derivation reads it for a root at phase.Admitted alone (its fourth and fifth rules), so the
	// reader reads it for such a root alone.
	MembersRun bool
	// Resting is each root that rests on the root's approval and is still in the workflow, as
	// restingRootsTask writes it (dispatch://INFRA-3320, R8), empty where there is none. It is a
	// fact of the record like the gate rows, so the reader fills it for every root: an ancestor
	// the daemon recorded in no live tree when a root came to rest on its approval was queued no
	// resting-root notice then (queueRestingRoot), and its start is where it hears of that root.
	Resting string
	// Decided is what a person decided on the tree while nobody in it could hear them, as
	// KeptDecisionsTask writes it, empty where there is nothing.
	Decided string
	// Requested says the root's open next change carries a request for new work (D17): its
	// generation is a next change (record.OnNextChange) and a request row stands carried by it.
	// The derivation reads it before any other rule, so the owner is told the request's
	// instruction (requestInstruction) whatever else holds of the root.
	Requested bool
}

// ArchitectStartOf reads from the record what the first task of root's architect is derived from
// (ArchitectStart), all but Decided: whether a hand-over carried the root in at its generation
// and whether it brought a design gate with it (ArchitectCarried) and, for such a root, whether
// its phase is over by its own terminating fact (PhaseFinished) and whether that fact is a merge
// into another issue's branch (StackedMerge), the design gate rows it holds under steps, the
// design-gate steps the deployment gates, the run and the phase entry its tree's architect claim
// last served, the roots that rest on its approval (restingRootsTask) and, for a root at
// phase.Admitted, whether a member of its tree runs. It is the one reader of them, which every
// derivation of a root architect's task reads them through.
//
// Decided is the caller's because it is what tells a task composed now from a held task narrowed.
// A task composed now names what its tree is owed and nothing claims (ParkedDecisionTask, which
// the engine reads beside this, architectStartWork). A held task names the decisions it already
// holds, and those that stay in the tree are what its narrowing writes (NarrowRootTask). The held
// task's own decisions are claimed by that task, so the unclaimed read would pass over them
// (record.Store.UnclaimedKept), and it takes a lock on every decision of the tree besides.
//
// The hand-over row is read only for a root past phase.Admitted, the one root the derivation
// reads Carried for (its first rule, and its rule 0 where a hand-over carried the root in). At
// admission's promotion that row already stands for a root a hand-over carried in with its phase:
// the re-admission that carried it (admit's readmit) writes
// it at the generation it opens, in the promotion's own pass or one before it, and nothing raises
// a queued root's generation before its promotion. A root whose mark says it left another tree
// without its run (record.Issue.HandedOverFrom) holds no row, and it stands at phase.Admitted,
// where Carried decides nothing. So the row gives the promotion the answer the mark gave it, and
// every reader after the promotion, whose write clears the mark, the same answer again. The pull
// request PhaseFinished reads is read for a carried root alone, and only in merging, the one phase
// it answers for, and StackedMerge is read from that same row.
//
// Whether a member runs is read in the caller's transaction, at the moment the task is composed,
// by each of the three that compose it. Admission's promotion composes it (StartArchitect) after
// the re-admission has set the root back to admitted and cleared its generation, which rewrites no
// member's phase or status (Engine.ClearTreeGeneration), and before it starts again the
// members that stood mid-phase (admit's startMidPhaseMembers), which writes start rows and no
// member's record; so the read finds exactly the members that promotion starts. The sweep's
// send of an entry the derivation raised (SendArchitectStart) and the daemon's narrowing of a
// held task at its send (NarrowRootTask, the daemon's rootTask) each read the members as they
// stand when that send is made.
func ArchitectStartOf(ctx context.Context, tx pgx.Tx, store record.Store, renames ghrepo.Renames, steps []record.DesignStep,
	root record.Issue,
) (ArchitectStart, error) {
	start := ArchitectStart{Root: root, Gate: record.TreeGate{Steps: steps}}
	var err error
	if start.Gate.Rows, err = store.GatesOf(ctx, tx, root.Key); err != nil {
		return ArchitectStart{}, err
	}
	// The root is the reading daemon's own record, so its key's project is the daemon's, whose
	// claim answers where two claim projects hold a root architect claim of it.
	project, err := claim.ProjectToken(claim.ProjectOfKey(root.Key))
	if err != nil {
		return ArchitectStart{}, err
	}
	if start.Served, start.ServedEntry, err = store.ArchitectServed(ctx, tx, project, root.Tree); err != nil {
		return ArchitectStart{}, err
	}
	if start.Resting, err = restingRootsTask(ctx, tx, store, root.Key); err != nil {
		return ArchitectStart{}, err
	}
	if start.Requested, err = changeCarriesRequest(ctx, tx, store, root); err != nil {
		return ArchitectStart{}, err
	}
	if root.Phase == phase.Admitted {
		if start.MembersRun, err = store.TreeMembersRun(ctx, tx, root.Tree); err != nil {
			return ArchitectStart{}, err
		}
		return start, nil
	}
	handed, err := ArchitectCarried(ctx, tx, store, root)
	if err != nil {
		return ArchitectStart{}, err
	}
	if handed != nil {
		start.Carried, start.GateCarried = true, handed.GateCarried
		if start.Runs, err = store.OpenRuns(ctx, tx, []string{root.Key}); err != nil {
			return ArchitectStart{}, err
		}
		finishedBy, err := phaseFinishedByRun(ctx, store, renames, tx, root.Key, root.Phase)
		if err != nil {
			return ArchitectStart{}, err
		}
		start.PhaseFinished = finishedBy != nil
		if start.PhaseFinished && finishedBy.MergedIntoIssueBase {
			start.StackedMerge = finishedBy
		}
	}
	return start, nil
}

// The architect's catch-up can arrive after launch. A fresh tree's start task
// gives it its first act so it does not sit idle while holding an admission slot.
//
// The claim's generation counts launches, not tree runs: the same claim can serve
// several runs. A wake can serve the current run before its first architect entry,
// so a served run equal to the current one does not prove earlier work.
// A member still running after re-admission does prove earlier work, even when the
// architect never confirmed its first task. At the tree's first run it proves none.
//
// A prior decision comes first, but it does not replace the instruction that takes
// up the tree. Roots that rely on its approval are not part of that first act.
func ArchitectStartTask(start ArchitectStart) string {
	lead := architectLead(start)
	carried := start.Carried && start.Root.Phase != phase.Admitted
	if !start.Requested && start.Root.Phase != phase.Admitted && !carried {
		return lead
	}
	var task strings.Builder
	if lead != "" {
		task.WriteString(lead)
		task.WriteString("\n\n")
	}
	switch {
	case start.Requested:
		task.WriteString(requestedTask(start.Root))
		if carried {
			task.WriteString(" ")
			writeCarriedPhase(&task, start)
		}
	case carried:
		writeCarriedPhase(&task, start)
	case start.Gate.ToldOpen():
		writeGateOpen(&task, start)
	case len(start.Gate.Rows) > 0:
		writeGateStanding(&task, start)
	case start.Root.TakenBack, start.Served > 0 && start.Served < start.Root.TreeRun(), start.ServedEntry > 0,
		start.MembersRun && start.Root.TreeRun() > 1:
		writeEarlierGeneration(&task, start)
	default:
		writeFreshTree(&task, start)
	}
	return task.String()
}

// architectLead is what leads every shape of a root architect's task: Decided, then Resting, a
// blank line between them, either left out where it is empty, and the empty string where both
// are.
func architectLead(start ArchitectStart) string {
	switch {
	case start.Decided == "":
		return start.Resting
	case start.Resting == "":
		return start.Decided
	}
	return start.Decided + "\n\n" + start.Resting
}

// changeCarriesRequest says whether issue's open next change (record.OnNextChange) carries a request
// for new work that still holds: a request row its generation carries that no withdrawal ended.
func changeCarriesRequest(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue) (bool, error) {
	if !record.OnNextChange(issue) {
		return false, nil
	}
	open, err := store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(open, func(defect record.Defect) bool {
		return defect.Kind == record.DefectKindRequest && defect.CarriedBy == issue.Generation
	}), nil
}

// writeFreshTree writes the task of a tree nobody has architected: the whole first act, since
// nothing of this tree has been claimed, decomposed or registered.
//
// Where a member of the tree runs (MembersRun, which reaches here at generation 1 alone), the
// task says neither that nothing in the tree runs nor that nothing else starts it and no message
// is coming: that member's worker runs, and its notices reach the architect. It closes on what
// holds of the root itself, that its own first phase starts only once its design gate opens. It
// still asks for the decomposition, since the architect files the children its spec names and
// reads the ones already filed in Dispatch.
func writeFreshTree(task *strings.Builder, start ArchitectStart) {
	runs, closing := " while nothing in it runs", " Nothing else starts this tree, and no message is coming."
	if start.MembersRun {
		runs, closing = "", " Its own first phase starts only once its design gate opens."
	}
	fmt.Fprintf(task, "%s is yours and %s %d, holding an admission slot%s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch, have its root spec written and %s, then",
		start.Root.Key, ArchitectFreshTreeLabel, start.Root.TreeRun(), runs, ArchitectDecompositionLabel)
	writeGateAsk(task, start.Gate.Steps, "")
	task.WriteString(closing)
}

// writeCarriedPhase writes the task of a root a hand-over carried in. It stands in the run that
// hand-over carried it into, with the phase records and the pull request the carry brought and,
// where the hand-over row says so, the design gate (GateCarried), so it is asked for no spec and
// no decomposition (internal/prompts/roles/architect-root.md).
//
// The phase it names is the phase the root stands in now, which is the phase that came with it
// until the root moves on and one of that same run after. The record does not tell the two apart
// — the hand-over row names no phase, and nothing else the promotion writes says the root still
// stands where the carry put it (ArchitectAtWork says what was read) — so every clause here holds
// of either. What its closing sentence says turns on that phase. A phase its own terminating fact
// has already ended (PhaseFinished: merging, its pull request merged) starts no worker: the
// promotion that opens the root's tree passes it over (admit's startMidPhaseMembers) and the merge
// ended the work, and the root moves into verifying, where it waits for its checks and the rest of
// its tree (closeMerged, judgeClose). A merge into another issue's branch or a join branch
// (StackedMerge) ended the merger's work as well, but it moves nothing: it is no merge of the root,
// which stays in merging (merged, transition), so the sentence says what the merge's notice says
// of a root (otherIssueBaseReason), that the merge into that base closes nothing and moves no phase
// and that a person closes the root, or, for a join branch, that its change is on no base and the
// root is not to be closed for it (joinMergeWords). Otherwise it turns on the role that works the
// root at that phase
// (record.Issue.RunWorkerAt over its open runs: the role of today's step at that phase, and at
// step the role of the open run of the root's step there, else of the step its plan names there):
// the worker of a step a worker works is started by the daemon — by that promotion where the
// carry put the root there, by the transition that moved it where it moved on — admitted and
// accepting are the architect's own phases, and a phase no role works, which is held or a wait on
// a person, starts no worker until the architect retries it or the person answers.
func writeCarriedPhase(task *strings.Builder, start ArchitectStart) {
	gate := ", and that hand-over brought no design gate"
	if start.GateCarried {
		gate = ", with the design gate that hand-over brought"
	}
	fmt.Fprintf(task, "%s is yours and stands in %s, %s%s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. "+
		"Decompose nothing and start no child.",
		start.Root.Key, start.Root.Phase, ArchitectCarriedPhaseLabel, gate)
	switch {
	case start.StackedMerge != nil:
		fmt.Fprintf(task, " Pull request #%d merged into `%s`, so the daemon starts no worker for that phase. "+
			"This merge closes nothing and moves no phase, so the root stays in merging. "+mergeEndingOf(start.StackedMerge.Base, true).words(),
			start.StackedMerge.Number, start.StackedMerge.Base)
		return
	case start.PhaseFinished:
		task.WriteString(" Its pull request has merged, so the daemon starts no worker for that phase. The root moves into " +
			"verifying, where it waits for its checks and the rest of its tree before the daemon closes it.")
		return
	}
	switch start.Root.RunWorkerAt(start.Runs, "", start.Root.Phase) {
	case claim.RoleArchitect:
		task.WriteString(" That phase is your own, so the daemon starts no worker for it.")
	case "":
		task.WriteString(" No worker works that phase, so the daemon starts none for it.")
	default:
		task.WriteString(" The daemon starts that phase's own worker itself.")
	}
}

// writeGateStanding writes the task of a root that holds design gate rows while its gate is not
// open: where its gate stands, step by step, and then the tree taken up from there. A spec is
// registered under those rows already, so the task asks for no decomposition.
func writeGateStanding(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and %s: %s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch, carry that gate on from where it stands "+
		"and take the tree up from there. Its own first phase starts only once its design gate opens.",
		start.Root.Key, ArchitectGateRowsLabel, gateStanding(start.Gate))
}

// writeGateOpen writes the task of a root at admitted whose design gate is open: where each step
// stands, which says why it is open, and then the tree taken up from where it stands. Such a root
// stands at admitted only while its first phase waits, so the task says what the daemon waits
// for before it starts that phase: an admission slot, which a root released for the wait holds
// none of, and the open children under it and the issues it is blocked by, which the waiting line
// reads (blockers.waitsOf). Its architect can plan eligible children's work and set them to
// todo in Dispatch without waiting for the parent's phase.
func writeGateOpen(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and %s: %s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch and take the tree up from where it stands. "+
		"The daemon starts its first phase itself once it holds an admission slot and nothing holds that phase back. "+
		"An open child under it holds that phase back, and so does an issue it is blocked by. "+
		"Each open child under it that has not started yet waits for its plan and for your todo in Dispatch, which you give in this turn, "+
		"as your role says, so do not wait for that phase.",
		start.Root.Key, ArchitectGateOpenLabel, gateStanding(start.Gate))
}

// writeEarlierGeneration writes the task of a tree that ran at an earlier generation. Re-admission
// cleared that generation and its design gate with it, so the spec is registered again; the
// children of the old decomposition are not filed again. The task says nothing of what runs in
// the tree, since the re-admission starts again each member that stood mid-phase (admit's
// startMidPhaseMembers), and says only what the root's own first phase waits for.
func writeEarlierGeneration(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and its tree %s and is open again at generation %d, holding an admission slot. "+
		"Re-admission cleared the old generation and its design gate with it. "+
		"Take it up in this turn, as your role says: claim it in Dispatch, then",
		start.Root.Key, ArchitectReadmittedLabel, start.Root.TreeRun())
	writeGateAsk(task, start.Gate.Steps, " again")
	task.WriteString(" Decompose nothing anew. Its own first phase starts only once its design gate opens again.")
}

// writeGateAsk writes what the architect does about the design gate once the spec is written: a
// request for approval of each document the deployment gates and a registration of each of their
// steps, or, where it gates none, the one registration that opens the gate with no approval. again
// is " again" for a tree whose earlier generation's gate re-admission cleared, and empty for a tree
// registering a first time.
func writeGateAsk(task *strings.Builder, steps []record.DesignStep, again string) {
	switch {
	case len(steps) == 1:
		fmt.Fprintf(task, " request approval of %s and register that step of its design gate%s.", gatedDocuments(steps), again)
	case len(steps) > 1:
		fmt.Fprintf(task, " request approval of each document this deployment gates and register each of their steps of its design gate%s: %s.",
			again, gatedDocuments(steps))
	default:
		fmt.Fprintf(task, " register that spec%s at its current version, which opens the design gate with no approval.", again)
	}
}

// gateStanding says where a root's design gate stands, one clause per step the tree is gated on
// (record.TreeSteps: the deployment's steps, in its order, and a Verification document the root
// registered beside a deployment that gates the spec alone): whether the root has registered the
// step, at which document version, and what opened that version or what a person has said of it.
// It reads the steps the gate holds the tree's work on (record.TreeGate.Required) rather than the
// gated list, so a deployment that gates no step still reports the one registration that opens
// its gate; under that deployment no person approves anything, so no clause of it names one. A
// step open on an ancestor's approval (record.DesignGate.OnBasis) names that approval
// (basisApproval) and that no person approved the root's version, never that a person approved it
// (dispatch://INFRA-3320, R2). A changes request below the registered version is an answer to a
// document the architect has moved past, which leaves the current version unanswered. Whether a
// step is open is the standing the tree was last told (record.ToldStanding), as every text reads
// it, and a person's approval of an older version that Dispatch reports current for the latest is
// named with that version (approvedAtWords, dispatch://INFRA-6065 R3).
func gateStanding(gate record.TreeGate) string {
	steps := gate.Required()
	said := make([]string, 0, len(steps))
	for _, step := range steps {
		row, registered := gate.Rows[step]
		switch {
		case !registered:
			said = append(said, fmt.Sprintf("its %s is not registered", step.Document()))
		case len(gate.Steps) == 0:
			said = append(said, fmt.Sprintf("its %s is registered at version %d, which opened the gate with no approval",
				step.Document(), row.LatestVersion))
		case row.OnBasis():
			said = append(said, fmt.Sprintf("its %s is registered at version %d, which no person has approved, and its %s step stands open "+
				"on an ancestor's approval, since %s", step.Document(), row.LatestVersion, step, basisApproval(row)))
		case record.ToldStanding(row) && approvedNamed(row, row.LatestVersion) < row.LatestVersion:
			said = append(said, fmt.Sprintf("its %s is registered at version %d and a person has approved it %s",
				step.Document(), row.LatestVersion, strings.TrimSuffix(approvedAtWords(row), ",")))
		case record.ToldStanding(row):
			said = append(said, fmt.Sprintf("its %s is registered at version %d and a person has approved that version",
				step.Document(), row.LatestVersion))
		case row.ToldChangesVersion != nil && *row.ToldChangesVersion == row.LatestVersion:
			said = append(said, fmt.Sprintf("its %s is registered at version %d and a person has asked for changes to it",
				step.Document(), row.LatestVersion))
		default:
			said = append(said, fmt.Sprintf("its %s is registered at version %d and no person has answered it",
				step.Document(), row.LatestVersion))
		}
	}
	return strings.Join(said, "; ")
}

// gatedDocuments names every gated step's own document, in the deployment's order, as a sentence
// lists them (listed): "its Verification document and its primary document".
func gatedDocuments(steps []record.DesignStep) string {
	named := make([]string, len(steps))
	for i, step := range steps {
		named[i] = "its " + step.Document()
	}
	return listed(named, "and")
}

// NarrowRootTask is a root architect's held task rewritten from what it still names of its tree's
// kept decisions (the daemon's rootTask, which drops a decision whose issue has left this tree,
// and one that is no longer the person's word). decided is the decisions' own text, written again
// from what stays by the wording it always was (KeptDecisionsTask), which the caller renders in
// its own transaction from the gates as they stand at the narrowing, so every decision it names is
// asked again whether it is still the person's word (SupersedingApproval). Where the task it
// rewrites carried the first-task instruction that instruction is written again with it: a
// decision leaving the tree says nothing about whether the tree has been taken up, and a rewrite
// that dropped the instruction would hand a fresh architect the empty task the instruction exists
// to replace.
// start is the record as it stands at the narrowing (ArchitectStartOf), whose Decided this sets
// to decided; the shape is derived again from it, so a root that moved between the send and the
// narrowing is rewritten into the shape it stands in now, and a root that moved past admitted
// under its own power, which the derivation serves no first act, is rewritten into the kept
// decisions' own text with no first-task instruction. Every rewrite names the roots that rest on
// the root's approval as the record shows them then (Resting), after the decisions, as every shape
// does (architectLead), so a task left naming no decision still names them (dispatch://INFRA-3320,
// R8). The empty string is a task that names nothing, which its caller retires rather than sends.
//
// entry is the phase entry the held task is of (supervise.Delivery.Entry), and it is what says
// whether the task was the derivation's, not the task's text. A task that holds kept decisions
// was queued by a start that claimed them (EnqueueNaming), and two starts of a root's architect
// do that: StartArchitect and SendArchitectStart's derived send, each of which carries the entry
// its task is the work of. The one other raise of an architect entry, the resume of an answered
// root (ResumeAwaitedRoot), names no kept decision, so its task is never narrowed. A task of no
// entry was queued by a release before the architect held an entry, whose start carried a task
// only where it named decisions, and whose text was those decisions alone, so it is rewritten into
// the decisions and the resting roots alone.
func NarrowRootTask(start ArchitectStart, entry int64, decided string) string {
	start.Decided = decided
	if entry == 0 {
		return architectLead(start)
	}
	return ArchitectStartTask(start)
}
