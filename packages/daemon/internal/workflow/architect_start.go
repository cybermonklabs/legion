package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	ArchitectFreshTreeLabel     = "its tree is open at generation"
	ArchitectCarriedPhaseLabel  = "in the run a hand-over carried it into"
	ArchitectGateRowsLabel      = "its design gate already stands part way"
	ArchitectGateOpenLabel      = "its design gate is open"
	ArchitectReadmittedLabel    = "ran at an earlier generation"
	ArchitectDecompositionLabel = "the work divided into tasks or necessary independent children"
)

type ArchitectStart struct {
	Root               record.Issue
	Carried            bool
	GateCarried        bool
	PhaseFinished      bool
	Runs               []record.Run
	Gate               record.TreeGate
	WithdrawnApprovals map[record.DesignStep]bool
	reportedApprovals  []record.KeptApproval
	Served             uint64
	ServedEntry        int64
	MembersRun         bool
	Decided            string
	CarriedRequests    []record.Defect
	RetainedChecks     []record.Defect
}

func ArchitectStartOf(ctx context.Context, tx pgx.Tx, store record.Store, renames ghrepo.Renames, steps []record.DesignStep,
	root record.Issue,
) (ArchitectStart, error) {
	start := ArchitectStart{Root: root, Gate: record.TreeGate{Steps: steps}}
	var err error
	if start.Gate.Rows, err = store.GatesOf(ctx, tx, root.Key); err != nil {
		return ArchitectStart{}, err
	}
	for _, step := range start.Gate.Required() {
		gate := start.Gate.Rows[step]
		approval, err := record.GateApprovalIdentity(ctx, tx, gate)
		if err != nil {
			return ArchitectStart{}, err
		}
		withdrawn, err := store.KeptApprovalWithdrawn(ctx, tx, approval)
		if err != nil {
			return ArchitectStart{}, err
		}
		if withdrawn {
			if start.WithdrawnApprovals == nil {
				start.WithdrawnApprovals = map[record.DesignStep]bool{}
			}
			start.WithdrawnApprovals[step] = true
		} else if len(steps) > 0 && approval.Approved > 0 && record.ToldStanding(gate) {
			start.reportedApprovals = append(start.reportedApprovals, approval)
		}
	}
	project, err := claim.ProjectToken(claim.ProjectOfKey(root.Key))
	if err != nil {
		return ArchitectStart{}, err
	}
	if start.Served, start.ServedEntry, err = store.ArchitectServed(ctx, tx, project, root.Tree); err != nil {
		return ArchitectStart{}, err
	}
	if record.OnNextChange(root) && root.Readmitted() != nil && root.ClosedOnChecksAt != nil {
		open, err := store.OpenDefects(ctx, tx, root.Key)
		if err != nil {
			return ArchitectStart{}, err
		}
		for _, defect := range open {
			if defect.CarriedBy != root.Generation {
				continue
			}
			if defect.Kind == record.DefectKindRequest {
				start.CarriedRequests = append(start.CarriedRequests, defect)
			}
			if retainedClosedCheck(root, defect) {
				start.RetainedChecks = append(start.RetainedChecks, defect)
			}
		}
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
	}
	return start, nil
}

// ReportedGateApprovals returns the personal approvals named by ArchitectStartTask's gate summary.
func (start ArchitectStart) ReportedGateApprovals() []record.KeptApproval {
	if start.Root.Phase != phase.Admitted || len(start.CarriedRequests) != 0 || len(start.RetainedChecks) != 0 {
		return nil
	}
	return start.reportedApprovals
}

func ArchitectStartTask(start ArchitectStart) string {
	carried := start.Carried && start.Root.Phase != phase.Admitted
	reopened := len(start.CarriedRequests) != 0 || len(start.RetainedChecks) != 0
	if !reopened && start.Root.Phase != phase.Admitted && !carried {
		return start.Decided
	}
	var task strings.Builder
	if start.Decided != "" {
		task.WriteString(start.Decided)
		task.WriteString("\n\n")
	}
	switch {
	case reopened:
		fmt.Fprintf(&task, "%s is open again. Record the next change on this issue and leave completed tasks as they stand.", start.Root.Key)
		if repo, err := ghrepo.Parse("earlier merge repository", start.Root.NextChangeFollowsRepo); err == nil && start.Root.NextChangeFollows > 0 {
			fmt.Fprintf(&task, " This change follows the merged pull request <https://github.com/%s/pull/%d>.", repo, start.Root.NextChangeFollows)
		}
		if len(start.CarriedRequests) != 0 {
			task.WriteString(" Read the requested scope on the issue, including any reason the requester recorded for reopening it. The change carries these requests:")
			task.WriteString(bulleted(reasonLines(start.CarriedRequests)))
		}
		if len(start.RetainedChecks) != 0 {
			task.WriteString("\nDispatch kept these failed checks after the previous close:")
			task.WriteString(bulleted(reasonLines(start.RetainedChecks)))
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

func writeCarriedPhase(task *strings.Builder, start ArchitectStart) {
	gate := ", and that hand-over brought no design gate"
	if start.GateCarried {
		gate = ", with the design gate that hand-over brought"
	}
	fmt.Fprintf(task, "%s is yours and stands in %s, %s%s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. "+
		"Decompose nothing and release no child.",
		start.Root.Key, start.Root.Phase, ArchitectCarriedPhaseLabel, gate)
	if start.PhaseFinished {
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

func writeGateStanding(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and %s: %s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch, carry that gate on from where it stands "+
		"and take the tree up from there. Its own first phase starts only once its design gate opens.",
		start.Root.Key, ArchitectGateRowsLabel, gateStanding(start.Gate, start.WithdrawnApprovals))
}

func writeGateOpen(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and %s: %s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch and take the tree up from where it stands. "+
		"The daemon starts its first phase itself once it holds an admission slot and nothing holds that phase back. "+
		"An open child under it holds that phase back, and so does an issue it is blocked by. "+
		"Each open child under it that is not released yet waits for its plan and its release, which you give once its work is ready, "+
		"as your role says, so do not wait for that phase.",
		start.Root.Key, ArchitectGateOpenLabel, gateStanding(start.Gate, start.WithdrawnApprovals))
}

func writeEarlierGeneration(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and its tree %s and is open again at generation %d, holding an admission slot. "+
		"Re-admission cleared the old generation and its design gate with it. "+
		"Take it up in this turn, as your role says: claim it in Dispatch, then",
		start.Root.Key, ArchitectReadmittedLabel, start.Root.TreeRun())
	writeGateAsk(task, start.Gate.Steps, " again")
	task.WriteString(" Decompose nothing anew. Its own first phase starts only once its design gate opens again.")
}

func writeGateAsk(task *strings.Builder, steps []record.DesignStep, again string) {
	switch {
	case len(steps) == 1:
		fmt.Fprintf(task, " request approval of %s in Dispatch%s. Dispatch reads that approval itself, so there is nothing to register.", gatedDocuments(steps), again)
	case len(steps) > 1:
		fmt.Fprintf(task, " request approval of each document this deployment gates in Dispatch%s: %s. "+
			"Dispatch reads those approvals itself, so there is nothing to register.", again, gatedDocuments(steps))
	default:
		task.WriteString(" carry on as your role says: the design gate is off, so the spec needs no approval, and there is nothing to register.")
	}
}

func gateStanding(gate record.TreeGate, withdrawn map[record.DesignStep]bool) string {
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
		case withdrawn[step]:
			said = append(said, fmt.Sprintf("its %s is registered at version %d and a person took back the approval",
				step.Document(), row.LatestVersion))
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

func gatedDocuments(steps []record.DesignStep) string {
	named := make([]string, len(steps))
	for i, step := range steps {
		named[i] = "its " + step.Document()
	}
	return listed(named, "and")
}

func NarrowRootTask(start ArchitectStart, entry int64, decided string) string {
	if entry == 0 {
		return decided
	}
	start.Decided = decided
	return ArchitectStartTask(start)
}
