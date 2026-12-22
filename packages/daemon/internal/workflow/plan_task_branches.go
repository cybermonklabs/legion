package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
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

const earlierTaskRemedy = "Preserve the earlier work: have an agent push refs/tags/legion-cancelled/<work-id>/<head> as an archival tag for a cancellation, or record a transfer to another task."

type readdedTask struct {
	refs       map[string]intake.PlanRefRead
	branches   []string
	earlier    record.RemovedPlanTask
	repository string
}

func (e *Engine) readReaddedTasks(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given *givenVersion) error {
	if given.issue == nil || given.stored == nil {
		return nil
	}
	removed, err := record.RemovedPlanTasks(ctx, tx, fact.Issue, fact.Generation, given.version.Added)
	if err != nil || len(removed) == 0 {
		return err
	}
	choices, err := proposedPlanBranches(ctx, tx, given)
	if err != nil {
		return err
	}
	prs, err := e.store.TaskPullRequestRows(ctx, tx, fact.Issue)
	if err != nil {
		return err
	}
	given.readded = make(map[string]readdedTask, len(removed))
	for _, task := range given.tasks {
		earlier, ok := removed[task.Task]
		if !ok {
			continue
		}
		branches := record.ReaddTaskRefs(choices[task.Task].Ref, len(task.Needs))
		if earlier.Branch == "" {
			earlier.Branch = branches[0]
		}
		for _, pr := range prs {
			if pr.Task == task.Task || pr.Task == "" && (pr.Branch == earlier.Branch || pr.Branch == branches[0]) {
				earlier.PullRequests = append(earlier.PullRequests, pr.Number)
			}
		}
		repo := fact.Readded[branches[0]].Repository
		if repo == "" {
			repo = given.issue.GitHubRepo
			if repo == "" {
				repo = given.issue.Repo
			}
		}
		refs := make(map[string]intake.PlanRefRead, len(branches))
		for _, branch := range branches {
			read, ok := fact.Readded[branch]
			if !ok || read.Unread {
				read.ReaddedRef = record.ReaddedRef{Unread: true}
			} else if len(read.Unkept) != 0 {
				// The start is a proof that the observed tip may be replaced, not just the base we compared.
				read.Start = ""
			}
			refs[branch] = read
		}
		given.readded[task.Task] = readdedTask{refs: refs, branches: branches, earlier: earlier, repository: repo}
	}
	return nil
}

func (e *Engine) noticeReaddedTask(ctx context.Context, tx pgx.Tx, fact *intake.PlanGiven, task string, read readdedTask) error {
	branch := read.branches[0]
	knownOpen := read.refs[branch].OpenPulls
	pulls := slices.DeleteFunc(read.earlier.PullRequests, func(number int) bool { return slices.Contains(knownOpen, number) })
	slices.Sort(pulls)
	pulls, err := record.TakeTaskRefPullNotices(ctx, e.store, tx, fact.Issue, fact.Generation, read.repository, record.TaskRefPullEarlierWork, slices.Compact(pulls))
	if err != nil {
		return err
	}
	open := slices.Clone(knownOpen)
	slices.Sort(open)
	open, err = record.TakeTaskRefPullNotices(ctx, e.store, tx, fact.Issue, fact.Generation, read.repository, record.TaskRefPullOpen, slices.Compact(open))
	if err != nil {
		return err
	}
	var work []string
	for _, step := range read.earlier.RunSteps {
		work = append(work, "a run of step "+strconv.Itoa(step))
	}
	if read.earlier.Started {
		work = append(work, "a started place")
	}
	for _, number := range pulls {
		work = append(work, "pull request #"+strconv.Itoa(number))
	}
	var reasons []string
	if len(work) != 0 {
		reasons = append(reasons, fmt.Sprintf("Its earlier work on %s includes %s.", read.earlier.Branch, strings.Join(work, ", ")))
	}
	if len(open) != 0 {
		named := make([]string, len(open))
		for i, number := range open {
			named[i] = "pull request #" + strconv.Itoa(number)
		}
		reasons = append(reasons, fmt.Sprintf("Still open on %s: %s.", branch, strings.Join(named, ", ")))
	}
	for _, branch := range read.branches {
		ref := read.refs[branch]
		if !ref.Unread && len(ref.Unkept) != 0 {
			reasons = append(reasons, fmt.Sprintf(
				"%s at %s holds commits not kept by the new start, a recorded Legion merge or a need: %s.",
				branch, ref.Head, strings.Join(ref.Unkept, ", ")))
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	reason := fmt.Sprintf("Plan version %d re-added task %s. %s %s",
		fact.Plan.Version, task, strings.Join(reasons, " "), earlierTaskRemedy)
	if len(open) != 0 {
		reason += " Have an agent close the earlier open pull requests when the work is preserved."
	}
	return e.notice(ctx, tx, fact.Issue, record.Notice{Kind: record.TaskRefKeptNotice, Role: claim.RoleArchitect, Reason: reason})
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
