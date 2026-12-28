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

const (
	ArchitectFreshTreeLabel     = "its tree is open at generation"
	ArchitectCarriedPhaseLabel  = "in the run a hand-over carried it into"
	ArchitectReadmittedLabel    = "ran at an earlier generation"
	ArchitectDecompositionLabel = "the work divided into tasks or necessary independent children"
)

type ArchitectStart struct {
	Root            record.Issue
	Carried         bool
	PhaseFinished   bool
	Runs            []record.Run
	Served          uint64
	ServedEntry     int64
	MembersRun      bool
	Decided         string
	Requested       bool
	CarriedRequests []record.Defect
	RetainedChecks  []record.Defect
}

func ArchitectStartOf(ctx context.Context, tx pgx.Tx, store record.Store, renames ghrepo.Renames, root record.Issue) (ArchitectStart, error) {
	start := ArchitectStart{Root: root}
	project, err := claim.ProjectToken(claim.ProjectOfKey(root.Key))
	if err != nil {
		return ArchitectStart{}, err
	}
	if start.Served, start.ServedEntry, err = store.ArchitectServed(ctx, tx, project, root.Tree); err != nil {
		return ArchitectStart{}, err
	}
	if record.OnNextChange(root) {
		open, err := store.OpenDefects(ctx, tx, root.Key)
		if err != nil {
			return ArchitectStart{}, err
		}
		for _, defect := range open {
			if defect.CarriedBy != root.Generation {
				continue
			}
			if defect.Kind == record.DefectKindRequest {
				start.Requested = true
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
		start.Carried = true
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

func ArchitectStartTask(start ArchitectStart) string {
	carried := start.Carried && start.Root.Phase != phase.Admitted
	if !start.Requested && len(start.RetainedChecks) == 0 && start.Root.Phase != phase.Admitted && !carried {
		return start.Decided
	}
	var task strings.Builder
	if start.Decided != "" {
		task.WriteString(start.Decided)
		task.WriteString("\n\n")
	}
	switch {
	case len(start.RetainedChecks) != 0:
		fmt.Fprintf(&task, "%s is open again. Record the next change on this issue and leave completed tasks as they stand.", start.Root.Key)
		if len(start.CarriedRequests) != 0 {
			task.WriteString(" Read the requested scope on the issue, including any reason the requester recorded for reopening it. The change carries these requests:")
			task.WriteString(bulleted(reasonLines(start.CarriedRequests)))
		}
		task.WriteString("\nDispatch kept these failed checks after the previous close:")
		task.WriteString(bulleted(reasonLines(start.RetainedChecks)))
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
	default:
		writeFreshTree(&task, start)
	}
	return task.String()
}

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

const firstPhaseStarts = " The daemon starts its first phase itself once it holds an admission slot and nothing holds that phase back. " +
	"An open child under it holds that phase back, and so does an issue it is blocked by. " +
	"Each open child under it that is not released yet waits for its plan and its release, which you give once its work is ready, " +
	"as your role says, so do not wait for that phase."

func writeFreshTree(task *strings.Builder, start ArchitectStart) {
	runs := " while nothing in it runs"
	if start.MembersRun {
		runs = ""
	}
	fmt.Fprintf(task, "%s is yours and %s %d, holding an admission slot%s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch, have its root spec written and %s.%s",
		start.Root.Key, ArchitectFreshTreeLabel, start.Root.TreeRun(), runs, ArchitectDecompositionLabel, firstPhaseStarts)
}

func writeCarriedPhase(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and stands in %s, %s. "+
		"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. "+
		"Decompose nothing and release no child.",
		start.Root.Key, start.Root.Phase, ArchitectCarriedPhaseLabel)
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

func writeEarlierGeneration(task *strings.Builder, start ArchitectStart) {
	fmt.Fprintf(task, "%s is yours and its tree %s and is open again at generation %d, holding an admission slot. "+
		"Re-admission cleared the old generation. "+
		"Take it up in this turn, as your role says: claim it in Dispatch. Decompose nothing anew.%s",
		start.Root.Key, ArchitectReadmittedLabel, start.Root.TreeRun(), firstPhaseStarts)
}

func NarrowRootTask(start ArchitectStart, entry int64, decided string) string {
	if entry == 0 {
		return decided
	}
	start.Decided = decided
	return ArchitectStartTask(start)
}
