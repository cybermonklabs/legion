package daemon

import (
	"context"
	"fmt"
	"maps"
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
// REST call, so a tree recorded before a transfer gets its branches on the repository as GitHub
// holds it today rather than a write to an owner whose installation has lost it.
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
// Rows for earlier generations, removed tasks or lingering trees do nothing.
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
	root, err := r.root(ctx, issue)
	if err != nil {
		return err
	}
	if root != nil && root.Lingers() {
		r.log.Info("outbox task branch of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "tree", issue.Tree)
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
	conflicts, err := r.joinBranch(ctx, row, payload.Heads, issue, branch, needs)
	if err != nil {
		return fmt.Errorf("make the branch %s of task %s of %s: %w", branch, task.Task, issue.Key, err)
	}
	return r.writeJoinConflicts(ctx, row, task, conflicts)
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
func (r *outbox) writeJoinConflicts(ctx context.Context, row record.OutboxRow, joined record.PlanTask, conflicts []string) error {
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
// or more needs are joined, and incorporates that join branch into branch. The branch it joins
// onto is made at the default branch where there is no need, else at the first need's head, and
// each need is merged at its head, the heads as the row first read them (needHeads), so a run of
// the row again makes and merges what its first run did. A need's merge conflict is returned by
// task ID.
func (r *outbox) joinBranch(ctx context.Context, row record.OutboxRow, kept map[string]string, issue record.Issue, branch string, needs []record.PlanTask) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return nil, err
	}
	heads, err := r.needHeads(ctx, github, repo, row, kept, issue.Key, needs)
	if err != nil {
		return nil, err
	}
	onto := branch
	if len(needs) > 1 {
		onto += claim.JoinBranchSuffix
	}
	if len(needs) == 0 {
		err = ghbranch.Create(ctx, github, repo, onto, issue.DefaultBranch, r.privateNameRules)
	} else {
		err = ghbranch.CreateAt(ctx, github, repo, onto, heads[needs[0].BranchOf(issue.Key)], r.privateNameRules)
	}
	if err != nil {
		return nil, err
	}
	var conflicts []string
	for _, need := range needs {
		message := fmt.Sprintf("%s: join the work of task %s", issue.Key, need.Task)
		needBranch := need.BranchOf(issue.Key)
		joined, err := ghbranch.Merge(ctx, github, repo, onto, heads[needBranch], message, r.privateNameRules)
		if err != nil {
			return nil, fmt.Errorf("join task %s's branch %s: %w", need.Task, needBranch, err)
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

// needHeads is the commit each need's branch is merged at, by branch: the one the row kept
// (record.TaskBranch.Heads), else the one GitHub answers for the branch now. GitHub's merge API
// takes no idempotency key, so the commits read here are kept on the row, under its lease, before
// any write is sent (store.CheckpointTaskBranch): a run of the row after an answer that was lost
// then merges the commit its first run merged, never one pushed to the need since. A newer row of
// the task takes the heads off the older rows when it is queued (record's
// supersedeTaskBranchHeads), and an older row keeps none while the newer one is queued, so an
// older row joins the needs as they stand when it runs and never writes a join of heads read
// before the newer row's over the newer row's. The join branch's own merge into the task's branch
// keeps no head: every row of the task moves the join branch, but the lifecycle lane runs one row
// of an issue at a time, so the join branch's head after this run's merges of the needs is the
// work to merge.
func (r *outbox) needHeads(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, row record.OutboxRow, kept map[string]string, issue string, needs []record.PlanTask) (map[string]string, error) {
	heads := maps.Clone(kept)
	if heads == nil {
		heads = map[string]string{}
	}
	read := false
	for _, need := range needs {
		branch := need.BranchOf(issue)
		if heads[branch] != "" {
			continue
		}
		head, err := ghbranch.Head(ctx, github, repo, branch)
		if err != nil {
			return nil, fmt.Errorf("read the head of task %s's branch: %w", need.Task, err)
		}
		// The outbox decodes a kept head strictly, so a row that kept one the decoder refuses
		// would fail every later run, and no run could clear it.
		if !record.IsCommitID(head) {
			return nil, fmt.Errorf("read the head of task %s's branch %s: GitHub answered %q, which is no full commit id", need.Task, branch, head)
		}
		heads[branch], read = head, true
	}
	if !read {
		return heads, nil
	}
	var held, saved bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, saved, err = store.CheckpointTaskBranch(ctx, tx, row.ID, row.LeaseToken, heads)
		return err
	}); err != nil {
		return nil, err
	}
	if !held {
		return nil, fmt.Errorf("keep the needs' heads on task branch row %d of %s: %w", row.ID, issue, record.ErrOutboxLeaseLost)
	}
	if !saved {
		r.log.Info("outbox task branch row has a newer row of its task; joins the needs as they stand, keeping no head", "row", row.ID, "issue", issue)
	}
	return heads, nil
}
