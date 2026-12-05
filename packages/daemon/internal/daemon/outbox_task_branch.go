package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// branchClient is the client a write of one of issue's branches is made with, and the repository
// it writes: the repository GitHub holds the one the issue's record names under now (serving), as
// the implement App for that repository's owner, the App of the roles that write an issue's
// branches (appauth.AppRoleFor) and the one workspace provisioning clones with. Each write is a
// REST call on the repository as GitHub holds it today, even if its recorded owner has changed.
func (r *outbox) branchClient(ctx context.Context, issue record.Issue) (githubrest.Client, ghrepo.Repository, error) {
	recorded, err := issue.Repository()
	if err != nil {
		return githubrest.Client{}, ghrepo.Repository{}, err
	}
	repo := r.repositories.serving(recorded)
	github, err := implementClient(ctx, r.tokens, r.githubAPI, repo)
	if err != nil {
		return githubrest.Client{}, ghrepo.Repository{}, fmt.Errorf("mint the implement App token for %s: %w", repo, err)
	}
	return github, repo, nil
}

// taskBranch creates the task's branch from the default branch or its needs.
// Two or more needs are joined on a separate branch so the task's own work
// stays out of the join. An existing task branch keeps its own commits.
// The row records the needs that conflicted and retries other GitHub errors.
// Rows for earlier generations, removed tasks or issues out of Legion's work do nothing.
func (r *outbox) taskBranch(ctx context.Context, row record.OutboxRow, payload record.TaskBranch) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox task branch serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	if !record.InLegionsWork(issue) {
		r.log.Info("outbox task branch of an issue out of Legion's work; finished without acting",
			"row", row.ID, "issue", issue.Key, "task", payload.Task)
		return nil
	}
	var stored *record.StoredPlan
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err = r.records.Plan(ctx, tx, issue.Key, payload.Generation)
		return err
	}); err != nil {
		return fmt.Errorf("read the plan of %s for the branch of its task %s: %w", issue.Key, payload.Task, err)
	}
	task, ok := stored.TaskOf(payload.Task)
	if !ok {
		r.log.Info("outbox task branch of a task the plan no longer holds; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "generation", payload.Generation)
		return nil
	}
	needs := make([]record.PlanTask, 0, len(task.Needs))
	for _, id := range task.Needs {
		need, ok := stored.TaskOf(id)
		if !ok {
			return fmt.Errorf("make the branch of task %s of %s: it needs %s, which its plan holds no task of", task.Task, issue.Key, id)
		}
		needs = append(needs, need)
	}
	branch := task.BranchOf(issue.Key)
	conflicts, err := r.joinBranch(ctx, issue, branch, needs)
	if err != nil {
		return fmt.Errorf("make the branch %s of task %s of %s: %w", branch, task.Task, issue.Key, err)
	}
	return r.writeJoinConflicts(ctx, row, payload, task, conflicts)
}

// writeJoinConflicts writes conflicts, what the join of the needs of joined found, onto the task as
// it stands now. joined is the task as the row read it, at the generation the row serves, before
// the GitHub calls of the join, which hold no transaction, so a fact can land while they run: the
// owner's stop of the task and a later version that changes it, or admission's re-admission of the
// issue, which carries its run to a new generation. The write therefore runs in a transaction of
// its own that first takes the lock every fact applies under (serializedTx), and judges there the
// issue's generation and the task at it, by its branch, its version and its needs:
//   - The task as joined: the conflicts are written onto it. At the row's own generation that is
//     the task the row read. At a later one it is the task of the run admission carried there
//     (record.Store.CarryPlan, carried), in the same branch at the same version: the run goes on
//     at that generation, and nothing joins its task again, since this row's retry would serve a
//     generation the issue has left and finish without acting.
//   - At the row's own generation, a task a later version changed: nothing is written, and the row
//     waits (wait.ErrWaiting), so its next run joins the needs the task holds then.
//   - Any other: nothing is written, and the row finishes. The plan no longer holds the task, or a
//     later generation holds a task that is not the one joined: a plan carried from its start,
//     whose task's first start there joins its needs itself (workflow's startTaskCopy), or a task a
//     later version changed there, which this join no longer describes.
func (r *outbox) writeJoinConflicts(ctx context.Context, row record.OutboxRow, payload record.TaskBranch, joined record.PlanTask, conflicts []string) error {
	var generation uint64
	var written bool
	if err := serializedTx(ctx, r.pool, "serialize the write with every fact", func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, joined.Issue)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("workflow issue %s is not recorded", joined.Issue)
		}
		generation = issue.Generation
		if !record.InLegionsWork(*issue) || payload.Returns < issue.Returns {
			return nil
		}
		// An in-flight join of an unchanged carried task may finish in its new
		// generation, but a move within the row's own run must keep the entry.
		if generation == joined.Generation && payload.Entry != 0 {
			phases, err := r.records.Phases(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if record.LateAt(record.IssueFence(*issue, phases), payload) {
				return nil
			}
		}
		stored, err := r.records.Plan(ctx, tx, joined.Issue, generation)
		if err != nil {
			return err
		}
		now, holds := stored.TaskOf(joined.Task)
		switch {
		case holds && sameJoin(now, joined):
			written = true
			return r.records.SetJoinConflicts(ctx, tx, joined.Issue, generation, joined.Task, conflicts)
		case holds && generation == joined.Generation:
			return wait.Errorf("the task changed while its needs were joined, to version %d needing %v from version %d needing %v; the row joins again",
				now.PlanVersion, now.Needs, joined.PlanVersion, joined.Needs)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("write the join's conflicts of task %s of %s: %w", joined.Task, joined.Issue, err)
	}
	if !written {
		r.log.Info("outbox task branch joined the needs of a task its run no longer holds as joined; finished without writing its conflicts", "row", row.ID,
			"issue", joined.Issue, "task", joined.Task, "joined_at", joined.Generation, "generation", generation)
		return nil
	}
	r.log.Info("outbox task branch joined its needs", "row", row.ID, "issue", joined.Issue, "task", joined.Task, "branch", joined.BranchOf(joined.Issue),
		"needs", joined.Needs, "conflicts", conflicts, "generation", generation, "joined_at", joined.Generation)
	return nil
}

// sameJoin says whether task now is the task joined as the join read it: the same branch, at the
// same version of its plan, with the same needs in the same order.
func sameJoin(now, joined record.PlanTask) bool {
	return now.Branch == joined.Branch && now.PlanVersion == joined.PlanVersion && slices.Equal(now.Needs, joined.Needs)
}

// joinBranch joins needs onto branch, or onto a join branch (<branch><JoinBranchSuffix>) when two
// or more needs are joined, and incorporates that join branch into branch. A need's merge conflict
// is returned by task ID.
func (r *outbox) joinBranch(ctx context.Context, issue record.Issue, branch string, needs []record.PlanTask) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return nil, err
	}
	onto := branch
	if len(needs) > 1 {
		onto += claim.JoinBranchSuffix
	}
	base := issue.DefaultBranch
	if len(needs) > 0 {
		base = needs[0].BranchOf(issue.Key)
	}
	if err := ghbranch.Create(ctx, github, repo, onto, base, r.privateNameRules); err != nil {
		return nil, err
	}
	var conflicts []string
	for _, need := range needs {
		message := fmt.Sprintf("%s: join the work of task %s", issue.Key, need.Task)
		joined, err := ghbranch.Merge(ctx, github, repo, onto, need.BranchOf(issue.Key), message, r.privateNameRules)
		if err != nil {
			return nil, err
		}
		if joined == ghbranch.MergeConflict {
			conflicts = append(conflicts, need.Task)
		}
	}
	if onto != branch {
		if err := ghbranch.Create(ctx, github, repo, branch, onto, r.privateNameRules); err != nil {
			return nil, err
		}
		result, err := ghbranch.Merge(ctx, github, repo, branch, onto, fmt.Sprintf("%s: merge the joined needs", issue.Key), r.privateNameRules)
		if err != nil {
			return nil, err
		}
		if result == ghbranch.MergeConflict {
			return nil, fmt.Errorf("merge the join branch %s into %s: GitHub reported a conflict", onto, branch)
		}
	}
	return conflicts, nil
}
