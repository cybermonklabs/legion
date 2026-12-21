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
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	// ArchitectFreshTreeLabel is in the task of a tree nobody has architected.
	ArchitectFreshTreeLabel = "its tree is open at generation"
	// ArchitectCarriedPhaseLabel is in the task of a root a hand-over carried in.
	ArchitectCarriedPhaseLabel = "in the run a hand-over carried it into"
	ArchitectWorkStartedLabel  = "its design completion is already recorded"
	// ArchitectReadmittedLabel is in the task of a tree that ran at an earlier generation.
	ArchitectReadmittedLabel    = "ran at an earlier generation"
	ArchitectDecompositionLabel = "every child of your decomposition filed"
)

// ArchitectStart supplies the same current record to a new start, a sweep retry, or the
// narrowing of a held task. The caller supplies only the kept decisions that the task can name.
type ArchitectStart struct {
	Root record.Issue
	// RequiresApproval is project policy, not the issue's current approval status.
	RequiresApproval bool
	// Carried applies to a root past admission in the run a hand-over brought it into.
	// The hand-over identifies the generation, not the phase it brought.
	Carried bool
	// PhaseFinished prevents restarting a carried merger whose pull request already merged.
	PhaseFinished bool
	// StackedMerge ended that merger's work but does not advance the root to verifying.
	StackedMerge *record.PullRequest
	Runs         []record.Run
	// Served is the issue generation the claim served, not its count of launches.
	// ServedEntry preserves evidence of earlier work even if a later wake had no entry.
	Served      uint64
	ServedEntry int64
	MembersRun  bool
	// Resting is a separate, approved dependency. It does not decide how this root starts.
	Resting   string
	Decided   string
	Requested bool
}

// ArchitectStartOf leaves the decisions to the caller. A held task already claims them, so
// another read for unclaimed decisions would omit precisely the ones being narrowed.
func ArchitectStartOf(ctx context.Context, tx pgx.Tx, store record.Store, renames ghrepo.Renames, steps []record.DesignStep,
	root record.Issue,
) (ArchitectStart, error) {
	start := ArchitectStart{Root: root, RequiresApproval: len(steps) != 0}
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
		start.Carried = true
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

// ArchitectStartTask gives the architect its first act in the root's current phase. An
// earlier served entry can mean the tree needs resuming even if its owner never reported a
// completed design. Only the issue's durable work-start receipt answers that second question.
// A root past admission with no carried phase or requested change has its own phase task.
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
	case start.Root.TakenBack, start.Served > 0 && start.Served < start.Root.TreeRun(), start.ServedEntry > 0,
		start.MembersRun && start.Root.TreeRun() > 1:
		writeEarlierGeneration(&task, start)
	case start.Root.WorkStart != nil:
		fmt.Fprintf(&task, "%s is yours and %s. Claim the root in Dispatch.", start.Root.Key, ArchitectWorkStartedLabel)
		writeContinuingWork(&task)
		writeImplementationApproval(&task, start.RequiresApproval)
	default:
		writeFreshTree(&task, start)
	}
	return task.String()
}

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

func writeFreshTree(task *strings.Builder, start ArchitectStart) {
	runs := " while nothing in it runs"
	if start.MembersRun {
		runs = ""
	}
	fmt.Fprintf(task, "%s is yours and %s %d, holding an admission slot%s. "+
		"Claim the root in Dispatch. Finish its spec and make sure you have %s.",
		start.Root.Key, ArchitectFreshTreeLabel, start.Root.TreeRun(), runs, ArchitectDecompositionLabel)
	writeDesignReport(task)
	writeImplementationApproval(task, start.RequiresApproval)
	if !start.MembersRun {
		task.WriteString(" Do not wait for a message to start the design.")
	}
}

// A hand-over record names the run, not the phase it originally carried. Describe the
// current phase and whether it still has work for a worker.
func writeCarriedPhase(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and stands in %s, %s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. "+
		"Decompose nothing and release no child.",
		start.Root.Key, start.Root.Phase, ArchitectCarriedPhaseLabel)
	switch {
	case start.StackedMerge != nil:
		fmt.Fprintf(task, " Pull request #%d merged into `%s`, so the daemon starts no worker for that phase. "+
			"This merge closes nothing and moves no phase, so the root stays in merging. "+endRootWords,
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

func writeEarlierGeneration(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and its tree %s and is open again at generation %d, holding an admission slot. "+
		"Claim the root in Dispatch. Do not split the work again.",
		start.Root.Key, ArchitectReadmittedLabel, start.Root.TreeRun())
	if start.Root.WorkStart == nil {
		task.WriteString(" Continue the existing design.")
		writeDesignReport(task)
	} else {
		writeContinuingWork(task)
	}
	writeImplementationApproval(task, start.RequiresApproval)
}

func writeDesignReport(task *strings.Builder) {
	task.WriteString(" If you wrote a plan, give it to Legion first. " +
		"When the design is complete, call `handoff_complete` once with `design_complete: true`, a summary, and a report as a JSON object.")
}

func writeContinuingWork(task *strings.Builder) {
	task.WriteString(" Continue from the existing plan. Do not report the design again. " +
		"The daemon starts the root's first step when it has an admission slot, no blockers, and no open children. " +
		"Give each unreleased child its plan and release without waiting for that step.")
}

func writeImplementationApproval(task *strings.Builder, required bool) {
	if required {
		task.WriteString(" Implementation waits for approval of the requirements and the Verification document.")
	}
}

// NarrowRootTask uses the held task's entry, not its text, to decide whether to repeat its
// first-task instruction. Re-derive it because the root may have changed while delivery waited.
func NarrowRootTask(start ArchitectStart, entry int64, decided string) string {
	start.Decided = decided
	if entry == 0 {
		return architectLead(start)
	}
	return ArchitectStartTask(start)
}

// The task text is independent of the ChildDesign flag carried by the request.
const DesignReportInstructionLabel = "Design report:"

func (e *Engine) PrepareChildDesign(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	_, err := e.prepareChildDesign(ctx, tx, issue)
	return err
}

func (e *Engine) prepareChildDesign(ctx context.Context, tx pgx.Tx, issue record.Issue) (ownerRestart, error) {
	token, err := stepClaim(issue, issue.Key, claim.RoleArchitect)
	if err != nil {
		return ownerLeft, err
	}
	run, err := e.store.RoleRun(ctx, tx, token, issue, claim.RoleArchitect)
	if err != nil {
		return ownerLeft, err
	}
	if childArchitectQueued(run, issue.Tree) {
		return ownerStartQueued, nil
	}
	if childArchitectLive(issue, run.Claim) {
		return ownerElsewhere, nil
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return ownerLeft, err
	}
	start.ChildDesign = true
	if held := run.Claim; held != nil && held.Tree == issue.Tree && held.Pending.ChildDesignOf(start.Generation) {
		start.Task = ""
	} else {
		var separator string
		if start.Task != "" {
			separator = "\n\n"
		}
		start.Task = start.Task + separator + DesignReportInstructionLabel + " Own the design of " + issue.Key +
			". Report the completed design with handoff_complete and design_complete: true."
	}
	if err := e.queueIssueBranchAndArchitect(ctx, tx, issue, start); err != nil {
		return ownerLeft, err
	}
	return ownerRestarted, nil
}

func childArchitectLive(issue record.Issue, held *record.RoleClaim) bool {
	if held == nil || held.Tree != issue.Tree {
		return false
	}
	switch held.State {
	case "", supervise.StateFailed, supervise.StateRetired:
		return false
	case supervise.StateSuspended:
		switch held.SuspendedBy {
		case supervise.SuspendedByDaemon:
			return false
		case supervise.SuspendedByReleased, supervise.SuspendedByExit:
			generation := issue.ArchitectGeneration()
			return held.ServingGeneration == generation ||
				supervise.HoldsWork(held.Pending) && held.Pending.Generation == generation
		default:
			return true
		}
	default:
		return !supervise.SaidReady(held.State) || childArchitectServing(held, issue)
	}
}

func (e *Engine) startChildArchitectForFirstPhase(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	run, child, err := e.ownArchitectRun(ctx, tx, issue)
	if err != nil || !child || childArchitectQueued(run, issue.Tree) ||
		run.Claim != nil && supervise.SaidReady(run.Claim.State) && childArchitectServing(run.Claim, issue) {
		return err
	}
	start, err := e.childArchitectStart(ctx, tx, issue)
	if err != nil {
		return err
	}
	return e.queueIssueBranchAndArchitect(ctx, tx, issue, start)
}

func childArchitectQueued(run record.RoleRun, tree string) bool {
	for _, queued := range run.Queued {
		if startActs(queued, 0, "") && queued.Request.Tree == tree {
			return true
		}
	}
	return false
}

func childArchitectServing(held *record.RoleClaim, issue record.Issue) bool {
	return held.Tree == issue.Tree && (held.ServingGeneration >= issue.Generation ||
		supervise.HoldsWork(held.Pending) && held.Pending.StillWorked(issue.Generation, "", held.State))
}

func (e *Engine) queueIssueBranchAndArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue, start record.SuperviseRequest) error {
	if err := e.enqueue(ctx, tx, issue.Key, record.IssueBranchOf(issue)); err != nil {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, start)
}
