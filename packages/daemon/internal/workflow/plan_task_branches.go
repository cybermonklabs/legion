package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func branchRefusals(ctx context.Context, tx pgx.Tx, given givenVersion) ([]plan.Refusal, error) {
	choices, err := proposedPlanBranches(ctx, tx, &given)
	if err != nil {
		return nil, err
	}
	type branchOwner struct {
		task string
		kept bool
	}
	owners := make(map[string]branchOwner, len(given.tasks))
	var refused []plan.Refusal
	for _, task := range given.tasks {
		id := task.Task
		choice := choices[id]
		branch, kept := choice.Ref, choice.Kept
		holder, held := owners[branch]
		switch {
		case held && (holder.kept || !kept):
			refused = append(refused, heldTaskBranch(id, branch, holder.task))
			continue
		case held:
			refused = append(refused, heldTaskBranch(holder.task, branch, id))
		}
		owners[branch] = branchOwner{task: id, kept: kept}
	}
	return refused, nil
}

func proposedPlanBranches(ctx context.Context, tx pgx.Tx, given *givenVersion) (map[string]record.TaskBranchChoice, error) {
	key, generation := given.version.Issue, given.version.Generation
	ids := make([]string, len(given.tasks))
	for i, task := range given.tasks {
		ids[i] = task.Task
	}
	choices, err := record.ProposedTaskBranches(ctx, tx, key, generation, given.stored, ids)
	if err != nil {
		return nil, fmt.Errorf("read branches for the plan of %s at generation %d: %w", key, generation, err)
	}
	return choices, nil
}

func heldTaskBranch(task, branch, holder string) plan.Refusal {
	return plan.Refusal{Task: task, Reason: fmt.Sprintf("task %s needs branch %s, which task %s holds", task, branch, holder)}
}

const earlierTaskRemedy = "Record the earlier work's disposition first: have the worker push the archival tag refs/tags/legion-cancelled/<work-id>/<head> for a cancellation, or record a transfer to another task."

func (e *Engine) checkReaddedTasks(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given *givenVersion) ([]plan.Refusal, error) {
	if given.issue == nil || given.stored == nil {
		return nil, nil
	}
	removed, err := record.RemovedPlanTasks(ctx, tx, fact.Issue, fact.Generation, given.version.Added)
	if err != nil || len(removed) == 0 {
		return nil, err
	}
	choices, err := proposedPlanBranches(ctx, tx, given)
	if err != nil {
		return nil, err
	}
	prs, err := e.store.TaskPullRequestRows(ctx, tx, fact.Issue)
	if err != nil {
		return nil, err
	}
	given.readded = make(map[string]map[string]intake.PlanRefRead, len(removed))
	var refusals []plan.Refusal
	for _, task := range given.tasks {
		earlier, ok := removed[task.Task]
		if !ok {
			continue
		}
		branches := record.ReaddTaskRefs(choices[task.Task].Ref, len(task.Needs))
		if earlier.Branch == "" {
			earlier.Branch = branches[0]
		}
		var work []string
		for _, step := range earlier.RunSteps {
			work = append(work, "a run of step "+strconv.Itoa(step))
		}
		if earlier.Started {
			work = append(work, "a started place")
		}
		pulls := earlier.PullRequests
		for _, pr := range prs {
			if pr.Task == task.Task || pr.Task == "" && (pr.Branch == earlier.Branch || pr.Branch == branches[0]) {
				pulls = append(pulls, pr.Number)
			}
		}
		for _, branch := range branches {
			pulls = append(pulls, fact.Readded[branch].OpenPulls...)
		}
		slices.Sort(pulls)
		for _, number := range slices.Compact(pulls) {
			work = append(work, "pull request #"+strconv.Itoa(number))
		}
		if len(work) != 0 {
			refusals = append(refusals, plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
				"Cannot re-add task %s: its earlier work on %s includes %s. %s", task.Task, earlier.Branch, strings.Join(work, ", "), earlierTaskRemedy)})
			continue
		}
		refs := make(map[string]intake.PlanRefRead, len(branches))
		for _, branch := range branches {
			read, ok := fact.Readded[branch]
			if !ok || read.Unread {
				read.ReaddedRef = record.ReaddedRef{Unread: true}
			} else if len(read.Unkept) != 0 {
				refusals = append(refusals, plan.Refusal{Task: task.Task, Reason: fmt.Sprintf(
					"Cannot re-add task %s: %s at %s holds commits not kept by the new start, a recorded Legion merge or a need: %s. %s",
					task.Task, branch, read.Head, strings.Join(read.Unkept, ", "), earlierTaskRemedy)})
			}
			refs[branch] = read
		}
		given.readded[task.Task] = refs
	}
	return refusals, nil
}

func rememberRemovedTasks(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, stored *record.StoredPlan, removed []string, prs []record.PullRequest) error {
	var readmitted map[string]string
	var readBranches bool
	for _, id := range removed {
		task, _ := stored.TaskOf(id)
		branch, head := task.Branch, task.JoinedHead
		if head == "" {
			head = task.PassedHead
		}
		prBranch := branch
		if prBranch == "" {
			if !readBranches {
				var err error
				readmitted, err = record.ReadmittedTaskBranches(ctx, tx, fact.Issue, fact.Generation)
				if err != nil {
					return fmt.Errorf("read the former task branches of %s at generation %d: %w", fact.Issue, fact.Generation, err)
				}
				readBranches = true
			}
			prBranch = stored.PredictedTaskBranch(fact.Issue, task, readmitted)
		}
		var pulls []int
		for _, pr := range prs {
			if pr.Task == id || pr.Task == "" && pr.Branch == prBranch {
				pulls = append(pulls, pr.Number)
				if len(pulls) == 1 && pr.HeadSHA != "" {
					head = pr.HeadSHA
				}
				if branch == "" {
					branch = pr.Branch
				}
			}
		}
		if branch == "" {
			branch = prBranch
		}
		if err := record.KeepTaskRemoval(ctx, tx, task, fact.Plan.Version, branch, head, pulls); err != nil {
			return err
		}
	}
	return nil
}
