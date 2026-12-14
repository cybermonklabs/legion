package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// Each shape of the start task names itself in its shape field (texts.ArchitectStartRecord.Shape),
// and these are those fields as the task renders them: a test reads the shape a root was given by
// the line its text carries. No label is part of another, so a task carries the label of its own
// shape and of no other.
const (
	// ArchitectFreshTreeLabel is in the task of a tree nobody has architected.
	ArchitectFreshTreeLabel = "shape: " + texts.ShapeFreshTree
	// ArchitectCarriedPhaseLabel is in the task of a root a hand-over carried in.
	ArchitectCarriedPhaseLabel = "shape: " + texts.ShapeCarriedPhase
	// ArchitectGateRowsLabel is in the task of a root that holds design gate rows while its gate
	// is not open.
	ArchitectGateRowsLabel = "shape: " + texts.ShapeGateStanding
	// ArchitectGateOpenLabel is in the task of a root at admitted whose design gate is open, as
	// the tree was last told it (record.TreeGate.ToldOpen).
	ArchitectGateOpenLabel = "shape: " + texts.ShapeGateOpen
	// ArchitectReadmittedLabel is in the task of a tree that ran at an earlier generation.
	ArchitectReadmittedLabel = "shape: " + texts.ShapeEarlierGeneration
	// ArchitectDecompositionLabel is the field that asks for a decomposition. Only a tree nobody
	// has architected is asked for one, so this label stands in that shape alone.
	ArchitectDecompositionLabel = "decompose: true"
)

// The acts a start task names first, in order (texts.ArchitectStartRecord.FirstAct): claim the
// root in Dispatch, have its root spec written, file every child of the decomposition, request
// approval of each document the deployment gates, register the design gate's steps, resume the
// tree from the phase a hand-over carried the root in with, carry a gate that stands part way on
// from where it stands, and take the tree up from where it stands.
const (
	FirstActClaim           = "claim"
	FirstActWriteSpec       = "write_spec"
	FirstActDecompose       = "decompose"
	FirstActRequestApproval = "request_approval"
	FirstActRegisterGate    = "register_gate"
	FirstActResumePhase     = "resume_phase"
	FirstActCarryGate       = "carry_gate"
	FirstActTakeUpTree      = "take_up_tree"
)

// What a root's own first phase waits for (texts.ArchitectStartRecord.FirstPhaseWaitsFor): its
// design gate to open, an admission slot, the open children under it, and the issues it is
// blocked by.
const (
	WaitsForGate     = "gate"
	WaitsForSlot     = "slot"
	WaitsForChildren = "children"
	WaitsForBlockers = "blockers"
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
	// where that merge went into another issue's branch (record.PullRequest.MergedIntoIssueBase),
	// nil for every other root. Such a merge is no merge of the root: it closes nothing and moves no
	// phase (merged, transition), so the root stays in merging until a person closes it, and its
	// task names the pull request and the base it merged into (carriedPhase). The reader reads it
	// with PhaseFinished, from the one row that answers both (phaseFinishedBy).
	StackedMerge *record.PullRequest
	// Gate is the steps the deployment gates and the design gate rows the root holds now
	// (record.Store.GatesOf). The zero value is a root that has registered nothing.
	Gate record.TreeGate
	// Documents is the document each step's row of Gate is bound to (stepDocuments), as the
	// reader read it, by step: a dispatch:// link on the issue whose document the row's artifact
	// is, or the bare artifact reference where the record does not say that issue, which the
	// outbox names from Dispatch when it runs the start row and queues the task, and the daemon's
	// rootTask when it writes a queued task again at its send (NameStartDocuments). It is the
	// catch-up's reading of the same rows (TreeCatchUp), so the two name one document for one row.
	// A start built without the reader holds none, and its rows name their documents as they
	// record them (gateSteps).
	Documents map[record.DesignStep]string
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
}

// ArchitectStartOf reads from the record what the first task of root's architect is derived from
// (ArchitectStart), all but Decided: whether a hand-over carried the root in at its generation
// and whether it brought a design gate with it (ArchitectCarried) and, for such a root, whether
// its phase is over by its own terminating fact (PhaseFinished) and whether that fact is a merge
// into another issue's branch (StackedMerge), the design gate rows it holds under steps and the
// document each of them is bound to (stepDocuments), the design-gate steps the deployment gates,
// the run and the phase entry its tree's architect claim last served, the roots that rest on its
// approval (restingRootsTask) and, for a root at phase.Admitted, whether a member of its tree
// runs. It is the one reader of them, which every derivation of a root architect's task reads
// them through.
//
// Decided is the caller's because it is what tells a task composed now from a held task narrowed.
// A task composed now names what its tree is owed and nothing claims (ParkedDecisionTask, which
// the engine reads beside this, architectStartWork). A held task names the decisions it already
// holds, and those that stay in the tree are what its narrowing writes (NarrowRootTask). The held
// task's own decisions are claimed by that task, so the unclaimed read would pass over them
// (record.Store.UnclaimedKept), and it takes a lock on every decision of the tree besides.
//
// The hand-over row is read only for a root past phase.Admitted, the one root the derivation
// reads Carried for (its first rule). At admission's promotion that row already stands for a root
// a hand-over carried in with its phase: the re-admission that carried it (admit's readmit) writes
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
	if start.Documents, err = stepDocuments(ctx, tx, store, start.Gate.Rows); err != nil {
		return ArchitectStart{}, err
	}
	// The root is this daemon's record, so its key chooses the claim project.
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
		finishedBy, err := phaseFinishedBy(ctx, store, renames, tx, root)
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

// ArchitectStartTask is what a root architect is given with the start its admission queues: the
// one thing that tells a tree's architect, in the turn its own launch starts, that the tree is its
// to take up and what the first act is.
//
// A phase worker's start carries its phase's task, so a worker the daemon launches has work the
// moment it is ready. A root architect's start carried a task only where a person had decided
// something on its tree while nobody in that tree could hear it (ParkedDecisionTask), which is
// rare: the common fresh admission launched an architect with nothing at all, and the first thing
// the daemon ever gave it was the catch-up its ready writes. That catch-up states the tree and
// names no first act, which leaves the first act to the agent to infer from a context it has just
// been born into — and an architect that infers nothing holds its tree's admission slot while it
// sits idle, with the root unclaimed and its design gate unregistered, until a person messages the
// session. So the start says it instead, and the catch-up goes on stating the tree.
//
// The derivation serves two roots: one standing at phase.Admitted, which is where every tree the
// workflow opens stands, and one a hand-over carried in, past phase.Admitted in the run that
// hand-over carried it into. It gives every other root nothing. Which of five shapes a root it
// serves gets is read here rather than by each caller. The first rule that holds wins:
//
//  1. A hand-over carried the root in (Carried) and it is past phase.Admitted. It came into that
//     run with its phase records, its pull request and, where the row says so, its design gate
//     (GateCarried), so it is told to take up the phase it stands in and that it decomposes
//     nothing (internal/prompts/roles/architect-root.md, "decompose nothing and release no
//     child"). It is asked for no spec. The phase it stands in is the phase that came with it or
//     one it has moved to since, which the record does not tell apart, so the task says what
//     holds of either (carriedPhase).
//  2. The root is past phase.Admitted under its own power. It stands in a working phase, waits on
//     a person, or stands in accepting, and its work is told by that phase's own role, by the
//     resume the daemon composes when a person answers, or by the notice that moved it. A
//     first-act statement would be false of it, so this writes none: the answer is Decided and
//     Resting alone (architectLead), which is the empty string where a person has decided nothing
//     and no root rests on its approval.
//  3. The root holds design gate rows. The task reports its gate step by step. Where the gate is
//     not open it stands part way, and the architect carries it on from there. Where it is open
//     (record.TreeGate.Open), the root stands at admitted only while its first phase waits, for an
//     admission slot, an open child under it or an issue it is blocked by (a root released for
//     that wait, record.Issue.ReleasedForWaitAt, among them), and the daemon starts that phase
//     itself once nothing holds it, so that shape is one of its own.
//  4. The tree has run before: the root's run has stood in a phase of its own
//     (record.Issue.TakenBack), the tree's architect claim served a run below the root's
//     generation (Served) or served a phase entry (ServedEntry), or the root stands at a
//     generation after its first while a member of its tree runs (MembersRun). The tree ran at an
//     earlier generation, and re-admission cleared that generation and its design gate with it,
//     so the spec is registered again and nothing is decomposed anew.
//  5. Otherwise nobody has architected this tree, and the task asks for the whole first act. A
//     member of the tree can run here only at generation 1 (rule 4 takes it after), and the task
//     then says nothing that member makes false (freshTree).
//
// A root a hand-over carried in that stands at phase.Admitted falls past rule 1 to rules 3, 4 and
// 5. That is right: a child handed over before it ever started has no phase of its own to take up,
// and it writes its own spec like any tree nobody has architected.
//
// Four readings of rule 4 are worth stating, because they are easy to get wrong.
//
// The rule reads what the claim served, and not the claim's generation, which counts its
// launches: the claim is kept from one run to the next, so after relaunches in an earlier run its
// count can stand above the root's generation, and where it was never relaunched below it,
// whatever the tree has run.
//
// A served phase entry says the architect ran before, whatever run it was of. Within one
// generation the derivation is composed for the generation's first entry alone: admission's
// promotion and the sweep's raise of an entry for a row that names none (StartArchitect), the
// sweep's derived send again of that entry while the claim is owed it (SendArchitectStart), and
// the send-time narrowing of the held task of that entry (NarrowRootTask). Before each of those
// the claim has retired no confirmed task of that entry: the raise makes the entry new, a claim
// that retired its confirmed task was given the entry and is owed nothing (OwedEntry), and a task
// a let-go took back is not retired. An entry is never reset (Engine.ClearTreeGeneration
// keeps it), so a served entry is one of an earlier generation, or the 1 that the upgrade to this
// release gives every architect claim of the release before it
// (20261113182000_architect_entry_upgrade), whose tasks carried no entry. That is the reading
// that tells a re-admitted tree of the release before: its claim served entry 1 and, where that
// release's start carried no task, no run at all. A confirmed task of no entry, such as a wake's,
// leaves the served entry where it stood (supervise's retirePending, Claim.ServingEntry).
//
// A served run says the tree ran before only where it is below the root's generation. A claim can
// serve the root's own run before any task of its first entry: a wake's task carries the root's
// generation and no entry (wakeRow), and where it takes the place of a first-entry task that a
// provider error took back (supervise's replaceOwedTask), its turn's end leaves the claim serving
// this run and no entry, and the sweep then sends the first entry again. So a run equal to the
// root's generation says nothing of an earlier run. A claim that served nothing took no task of
// any run, so the record holds no earlier run of the tree for the task to carry on from, and a
// tree whose earlier generation ended with no phase of its own, whose claim served no entry and no
// earlier run, falls through to rule 5.
//
// A member that runs says the tree ran before only past the root's first generation, and it says
// so whatever the claim served. A tree's members are started by its own run: a child released
// under its architect's decomposition, or a child a person set todo, which waits at admitted for
// its slot and its tree's gate (workflow's enterChild) and runs once admission starts its first
// phase. A member still running when the root comes back at a later generation therefore ran in
// an earlier one, and the re-admitted tree's first run starts it again (admit's startMidPhaseMembers).
// That holds where the architect's claim served nothing: an architect that never confirmed its
// first task, whose tree's children ran all the same. At generation 1 there is no earlier run to
// carry on from, so a member that runs there leaves the root at rule 5.
//
// Each shape names what starts the tree's next work, and every fact of it holds of the root the
// shape is written for (dispatch://INFRA-2614, R3). Only the fresh tree is told that nothing else
// starts it (nothing_else_starts_it), and only while no member of its tree runs: it holds no gate
// row, so no person has a step of it to review, and a child released under its closed gate waits
// for that gate (api's WaveReleaseResponse). A fresh tree whose member runs is told instead that
// its own first phase waits for its gate. A carried root is told whether the daemon starts the
// worker of the phase it stands in (admit's startMidPhaseMembers for the phase that came with it,
// the transition that moved it for any phase after): it does, except where the phase is the
// architect's own, no role works it, or its merge has ended it. A root whose gate stands part way
// hears a person's review of a registered step as a notice. A root whose gate is open has its
// first phase started by the daemon. A tree that ran at an earlier generation has its members that
// stood mid-phase started again by its re-admission, whose notices reach the architect. The text
// is for the architect alone, and no reader of a task reads it back: what wrote an entry's task is
// a fact of the record (record.PhaseRow.EntryAwaiting, which SendArchitectStart reads), and
// whether a held task carries the first-task instruction is the entry it is of (NarrowRootTask).
//
// Decided, the kept-decisions task (KeptDecisionsTask), leads every shape rather than replacing
// it, a blank line between the two, since a person's decision is read first and a tree that owes
// one still has to be taken up. Resting comes after it in every shape, the second rule's among
// them, and before the shape's own record (architectLead): the roots that rest on the root's
// approval are no decision of its tree and no part of its first act, and the ancestor's architect
// is told of them whatever shape it is given (dispatch://INFRA-3320, R8). The text carries no
// shape's label, so a task still carries the label of its own shape alone.
func ArchitectStartTask(start ArchitectStart) string {
	lead := architectLead(start)
	facts, served := ArchitectStartFacts(start)
	if !served {
		return lead
	}
	task := taskText(facts)
	if lead != "" {
		task = lead + "\n\n" + task
	}
	return task
}

// ArchitectStartFacts is the architect-start task of start's root, as the record of its kind, in
// the shape the derivation gives it (ArchitectStartTask), and false for a root the derivation
// serves no task.
func ArchitectStartFacts(start ArchitectStart) (texts.ArchitectStartRecord, bool) {
	if start.Root.Phase != phase.Admitted && !start.Carried {
		return texts.ArchitectStartRecord{}, false
	}
	task := texts.ArchitectStartRecord{TaskHead: texts.TaskHead{Kind: texts.ArchitectStart, Issue: start.Root.Key},
		Generation: start.Root.TreeRun(), Phase: start.Root.Phase, MembersRun: start.MembersRun}
	switch {
	case start.Root.Phase != phase.Admitted:
		carriedPhase(&task, start)
	case start.Gate.ToldOpen():
		gateOpenShape(&task, start)
	case len(start.Gate.Rows) > 0:
		gateStandingShape(&task, start)
	case start.Root.TakenBack, start.Served > 0 && start.Served < start.Root.TreeRun(), start.ServedEntry > 0,
		start.MembersRun && start.Root.TreeRun() > 1:
		earlierGeneration(&task, start)
	default:
		freshTree(&task, start)
	}
	return task, true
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

// freshTree is the task of a tree nobody has architected: the whole first act, since nothing of
// this tree has been claimed, decomposed or registered, while the root holds an admission slot.
//
// Where a member of the tree runs (MembersRun, which reaches here at generation 1 alone), the
// task does not say that nothing else starts the tree: that member's worker runs, and its notices
// reach the architect. It names what holds of the root itself, that its own first phase waits for
// its design gate. It still asks for the decomposition, since the architect files the children its
// spec names and reads the ones already filed in Dispatch.
func freshTree(task *texts.ArchitectStartRecord, start ArchitectStart) {
	task.Shape, task.HoldsSlot, task.Decompose = texts.ShapeFreshTree, true, true
	task.Gated = gatedNames(start.Gate.Steps)
	task.FirstAct = append([]string{FirstActClaim, FirstActWriteSpec, FirstActDecompose}, gateActs(start.Gate.Steps)...)
	if start.MembersRun {
		task.FirstPhaseWaitsFor = []string{WaitsForGate}
	} else {
		task.NothingElseStarts = true
	}
}

// carriedPhase is the task of a root a hand-over carried in. It stands in the run that hand-over
// carried it into, with the phase records and the pull request the carry brought and, where the
// hand-over row says so, the design gate (GateCarried), so it is asked for no spec and no
// decomposition (internal/prompts/roles/architect-root.md).
//
// The phase it names is the phase the root stands in now, which is the phase that came with it
// until the root moves on and one of that same run after. The record does not tell the two apart
// — the hand-over row names no phase, and nothing else the promotion writes says the root still
// stands where the carry put it (ArchitectAtWork says what was read) — so every fact here holds of
// either. Whether the daemon starts that phase's worker turns on that phase. A phase its own
// terminating fact has already ended (PhaseFinished: merging, its pull request merged) starts no
// worker: the promotion that opens the root's tree passes it over (admit's startMidPhaseMembers)
// and the merge ended the work, and the root moves into verifying, where it waits for its checks
// and the rest of its tree (closeMerged, judgeClose). A merge into another issue's branch
// (StackedMerge) ended the merger's work as well, but it moves nothing: it is no merge of the
// root, which stays in merging (merged, transition), so the task names that pull request and the
// base it merged into (MergedPullRequest, MergedInto), which the architect's prompt reads as the
// pr-merged-into-base notice of a root (PRMergedIntoBaseRecord.RootIssue). Otherwise it turns on
// the role that works the root at that phase (record.Issue.WorkerAt: phase.RoleFor's role, and at
// step the role of the root's running step that its plan names): the worker of a step a worker
// works is started by the daemon — by that promotion where the carry put the root there, by the
// transition that moved it where it moved on — admitted and accepting are the architect's own
// phases, and a phase no role works, which is held or a wait on a person, starts no worker until
// the architect retries it or the person answers.
func carriedPhase(task *texts.ArchitectStartRecord, start ArchitectStart) {
	role := start.Root.WorkerAt(start.Root.Phase)
	starts := !start.PhaseFinished && role != "" && role != claim.RoleArchitect
	task.Shape, task.GateCarried, task.Merged, task.DaemonStartsWorker = texts.ShapeCarriedPhase, &start.GateCarried, start.PhaseFinished, &starts
	if merged := start.StackedMerge; merged != nil {
		task.MergedPullRequest, task.MergedInto = pullRequestRef(*merged), merged.Base
	}
	task.FirstAct = []string{FirstActClaim, FirstActResumePhase}
}

// gateStandingShape is the task of a root that holds design gate rows while its gate is not open:
// where its gate stands, step by step, and then the tree taken up from there (take_up_tree, after
// carry_gate, as an earlier release's task said and dispatch://INFRA-2614's R3 has it: "a root that holds design
// gate rows is told where its gate stands and to take the tree up from there"), while its own
// first phase waits for the gate. A spec is registered under those rows already, so the task asks
// for no decomposition.
func gateStandingShape(task *texts.ArchitectStartRecord, start ArchitectStart) {
	task.Shape, task.Gates, task.Gated = texts.ShapeGateStanding, gateSteps(start), gatedNames(start.Gate.Steps)
	task.FirstAct = []string{FirstActClaim, FirstActCarryGate, FirstActTakeUpTree}
	task.FirstPhaseWaitsFor = []string{WaitsForGate}
}

// gateOpenShape is the task of a root at admitted whose design gate is open: where each step
// stands, which says why it is open, and then the tree taken up from where it stands. Such a root
// stands at admitted only while its first phase waits, so the task names what the daemon waits for
// before it starts that phase: an admission slot, which a root released for the wait holds none
// of, and the open children under it and the issues it is blocked by, which the waiting line reads
// (blockers.waitsOf).
func gateOpenShape(task *texts.ArchitectStartRecord, start ArchitectStart) {
	task.Shape, task.Gates, task.Gated = texts.ShapeGateOpen, gateSteps(start), gatedNames(start.Gate.Steps)
	task.FirstAct = []string{FirstActClaim, FirstActTakeUpTree}
	task.FirstPhaseWaitsFor = []string{WaitsForSlot, WaitsForChildren, WaitsForBlockers}
}

// earlierGeneration is the task of a tree that ran at an earlier generation, open again at its
// generation while the root holds an admission slot. Re-admission cleared that generation and its
// design gate with it, so the spec is registered again; the children of the old decomposition are
// not filed again. The task names nothing of what runs in the tree, since the re-admission starts
// again each member that stood mid-phase (admit's startMidPhaseMembers), and names only what the
// root's own first phase waits for.
func earlierGeneration(task *texts.ArchitectStartRecord, start ArchitectStart) {
	task.Shape, task.HoldsSlot, task.Gated = texts.ShapeEarlierGeneration, true, gatedNames(start.Gate.Steps)
	task.FirstAct = append([]string{FirstActClaim}, gateActs(start.Gate.Steps)...)
	task.FirstPhaseWaitsFor = []string{WaitsForGate}
}

// gatedNames is the name of each step the deployment gates, in its order, and none where it gates
// no step.
func gatedNames(steps []record.DesignStep) []string {
	if len(steps) == 0 {
		return nil
	}
	return record.StepNames(steps)
}

// gateActs is what the architect does about the design gate once the spec is written: a request
// for approval of each document the deployment gates and a registration of each of their steps,
// or, where it gates none, the one registration that opens the gate with no approval
// (prompts/roles/architect-root.md, its steps of the approval request and of each gated step's
// registration).
func gateActs(steps []record.DesignStep) []string {
	if len(steps) == 0 {
		return []string{FirstActRegisterGate}
	}
	return []string{FirstActRequestApproval, FirstActRegisterGate}
}

// gateSteps is where start's root's design gate stands, one step per entry, for each step the tree
// is gated on (record.TreeSteps: the deployment's steps, in its order, and a Verification document
// the root registered beside a deployment that gates the spec alone): the step, its document (the
// one start.Documents names for the step's row, which is the catch-up's reading of the same row: a
// dispatch:// link on the issue whose document the row's artifact is, the old root's for a row a
// hand-over carried, or the bare artifact reference where the record does not say that issue; for
// a step with no row, the root's own document; and, in a start built without ArchitectStartOf, the
// document of the issue the row records, or the root's own), the version registered (0 where it is
// not), and its state: unregistered, approved, open on an ancestor's approval, changes requested
// or unanswered. It reads the steps the gate holds the tree's work on (record.TreeGate.Required)
// rather than the gated list, so a deployment that gates no step still reports the one
// registration that opens its gate, whose state is registered, since under that deployment no
// person approves anything. A step open on an ancestor's approval (record.DesignGate.OnBasis)
// names that approval, the ancestor, its document and the version the approval stands for, and is
// never said to be approved by a person (dispatch://INFRA-3320, R2). A changes request below the
// registered version is an answer to a document the architect has moved past, which leaves the
// current version unanswered. Whether a step is open is the standing the tree was last told
// (record.ToldStanding), as every text reads it, and a person's approval of an older version that
// Dispatch reports current for a later one is named with both versions (olderApproval,
// dispatch://INFRA-6065 R3).
func gateSteps(start ArchitectStart) []texts.ArchitectGate {
	gate := start.Gate
	steps := gate.Required()
	gates := make([]texts.ArchitectGate, 0, len(steps))
	for _, step := range steps {
		row, registered := gate.Rows[step]
		document, named := start.Documents[step]
		switch {
		case !registered || !named && row.DocumentIssue == "":
			document = stepRef(start.Root.Key, step)
		case !named:
			document = stepRef(row.DocumentIssue, step)
		}
		at := texts.ArchitectGate{Step: string(step.OrSpec()), Document: document, Version: row.LatestVersion}
		switch {
		case !registered:
			at.State = texts.GateUnregistered
		case len(gate.Steps) == 0:
			at.State = texts.GateRegistered
		case row.OnBasis():
			at.State = texts.GateOpenOnBasis
			at.BasisIssue, at.BasisDocument, at.BasisVersion = row.Basis.Issue, stepRef(row.Basis.Issue, step.OrSpec()), row.Basis.Version
		case record.ToldStanding(row):
			at.State = texts.GateApproved
			at.ApprovedVersion, at.CurrentFor = olderApproval(row)
		case row.ToldChangesVersion != nil && *row.ToldChangesVersion == row.LatestVersion:
			at.State = texts.GateChangesRequested
		default:
			at.State = texts.GateUnanswered
		}
		gates = append(gates, at)
	}
	return gates
}

// NameStartDocuments is task, an architect-start task as ArchitectStartTask or NarrowRootTask
// wrote it, with each gate step's document that the task gives as the bare artifact reference
// (stepDocuments: a row the record does not say the document's issue of) named instead as the
// step's document of the issue issueOf answers holds the artifact, where it answers one
// (texts.NameStartDocuments). issueOf is the daemon's read of Dispatch when the outbox runs the
// start row and queues the task on the architect's claim, and when the daemon's rootTask writes a
// queued task again at its send because a decision it named left the tree or a newer decision
// replaced one it named; the claim's send of a task it queued asks Dispatch nothing again
// otherwise. Each read is made outside any transaction, so the workflow itself asks Dispatch
// nothing; a step it answers nothing for keeps the bare reference, and so does every step of a
// task that names none.
func NameStartDocuments(task string, issueOf func(artifact string) (string, bool)) string {
	return texts.NameStartDocuments(task, func(step, artifact string) (string, bool) {
		issue, ok := issueOf(artifact)
		if !ok {
			return "", false
		}
		return stepRef(issue, record.DesignStep(step)), true
	})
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
