package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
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

// taskBranch makes the GitHub branch of the row's task (record.PlanTask.BranchOf) start from the
// joined work of the tasks it needs, the work its first step starts on. A task that needs none
// starts at the default branch the issue's record names; one that needs some starts at the head of
// its first need's branch as the row first read it (needHeads), in the order of its needs. A task
// with several needs joins them on its join branch (<branch>.join), which keeps the task's own work
// out of the join, and its branch starts at that join branch's head. Each need is then merged at
// that head into the branch the join is made on in that order (ghbranch.Merge), whether the row
// created the branch or GitHub had it: a branch GitHub has keeps its head, so the row joins each
// need whose head the branch does not hold, and GitHub answers a need the branch holds with nothing
// to merge, which moves no ref, so a row that runs again changes nothing. A merge GitHub refuses as
// a conflict is no refusal: the branch stands on the needs that joined. On a plan that attests, a
// need that passed at no commit finished with no work to join (record.StoredPlan.JoinInputs gives
// it no head), so the row joins the other needs alone, and a task none of whose needs has a head
// starts at the default branch. Each start of the task
// queues the row (workflow's Engine.start), the first and a start again, so a need a later version
// gave a stopped task is joined into its branch when it starts again. A task none of whose steps
// implements then gets its pull request from Legion, where its branch holds work its base lacks
// (openTaskPullRequest), since no step of it opens one. Once its merges end, the end of the join is
// applied as a fact (intake.TaskJoined, joined) at the row's own generation, naming the branch,
// the needs it joined,
// each need GitHub refused as a conflict and whether the join branch merged into the task's branch
// (joinBranchAt): the workflow writes those on the task, for its first step to repair, and starts the
// step that waits for that join, and changes nothing where the task no longer waits for it, a task
// a stop and a later version changed while the row joined, whose start again queued a join of its
// own, or a run a re-admission carried to the next generation, whose join the settle of that
// re-admission queued again there (the workflow core's joinCarried). The row acts for the task's current
// attempt alone: it reads the task in one read-only transaction before it reads or writes anything
// on GitHub, and finishes without acting (no ref, no merge, no fact, no retry) where the task is
// not running, its step does not wait for a join, or its attempt is not the row's
// (record.PlanTask.JoinAttempt), a row that a stop and a later start of the task left behind. A row
// of a task its plan no longer holds, of a generation the issue has left, or of a tree that lingers
// finishes without acting too, as issueBranch's does. A row that asks only the open of the task's
// pull request (record.TaskBranch.OpenPullRequest), after those checks, joins nothing and is no
// join's attempt: it opens that pull request alone (openTaskPullRequestAfterJoin).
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
	if payload.OpenPullRequest {
		return r.openTaskPullRequestAfterJoin(ctx, row, issue, stored, task)
	}
	if payload.ReadAttestations {
		return r.readTaskAttestations(ctx, payload, issue, stored, task)
	}
	if task.State != record.TaskRunning || task.StepWait != record.StepWaitJoin || task.JoinAttempt != payload.Attempt {
		r.log.Info("outbox task branch of a join the task's step does not wait for; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "state", task.State, "wait", task.StepWait, "attempt", task.JoinAttempt, "row_attempt", payload.Attempt)
		return nil
	}
	needs := make([]record.PlanTask, 0, len(task.Needs))
	var inputs map[string]string
	var sourceHeads map[string]string
	if stored.TaskAttestations {
		var ready bool
		inputs, ready = stored.JoinInputs(task.Task)
		if !ready {
			// An input went back to its implementer: the join waits for it to pass again
			// (workflow's taskJoined queues this attempt for that), which is no failure.
			return wait.Errorf("join task %s of %s: an input has not passed its steps", task.Task, issue.Key)
		}
	}
	sourceHeads = maps.Clone(inputs)
	for _, id := range task.Needs {
		need, ok := stored.TaskOf(id)
		if !ok {
			return fmt.Errorf("make the branch of task %s of %s: it needs %s, which its plan holds no task of", task.Task, issue.Key, id)
		}
		if stored.TaskAttestations {
			if _, joins := inputs[id]; !joins {
				continue
			}
			// The legacy join helper reads BranchOf. Give it the recorded SHA rather than a
			// branch whose head can move during this operation.
			need.Branch = need.PassedHead
			if need.JoinedHead != "" {
				need.Branch = need.JoinedHead
			}
		}
		needs = append(needs, need)
	}
	branch := task.BranchOf(issue.Key)
	conflicts, unmerged, github, repo, err := r.joinBranchAt(ctx, row, payload.Heads, issue, task.Task, branch, needs, stored.TaskAttestations)
	var missing *needBranchMissing
	if errors.As(err, &missing) {
		return r.joinCannotEnd(ctx, row, issue, task, missing)
	}
	if err != nil {
		return fmt.Errorf("make the branch %s of task %s of %s: %w", branch, task.Task, issue.Key, err)
	}
	if !stored.Implements(task.Task) {
		base, err := stored.BaseOf(issue, task.Task)
		if err != nil {
			return err
		}
		if err := r.openTaskPullRequest(ctx, github, repo, issue, task.Task, branch, base); err != nil {
			return fmt.Errorf("open the pull request of task %s of %s, which no step of it implements: %w", task.Task, issue.Key, err)
		}
	}
	var head string
	if stored.TaskAttestations {
		read, cancel := context.WithTimeout(ctx, branchRowTimeout)
		defer cancel()
		head, err = ghbranch.Head(read, github, repo, branch)
		if err != nil {
			return err
		}
		// A branch can include the agent's own commits or a manual conflict repair. Check
		// every input at the resulting immutable head, outside the fact transaction.
		for id, source := range inputs {
			compared, err := github.Compare(read, source, head)
			if err != nil {
				return fmt.Errorf("check joined input %s of task %s: %w", id, task.Task, err)
			}
			if compared.Status != "ahead" && compared.Status != "identical" {
				delete(inputs, id)
			}
		}
		// Keep missing coverage explicit; a conflict is the agent's to repair, not a proof.
		if len(conflicts) == 0 && !unmerged {
			if !maps.Equal(inputs, sourceHeads) {
				return fmt.Errorf("join task %s of %s: its resulting head does not contain every input: inputs not contained: %s",
					task.Task, issue.Key, inputsNotContained(sourceHeads, inputs))
			}
		}
	}
	return r.joined(ctx, row, intake.TaskJoined{Issue: issue.Key, Generation: payload.Generation, Task: task.Task, Branch: branch, Needs: task.Needs,
		Conflicts: conflicts, Unmerged: unmerged, Attempt: payload.Attempt, Head: head, Inputs: inputs, SourceHeads: sourceHeads})
}

// inputsNotContained names each input of sources that contained lacks, in the order of their ids,
// with the head it was joined from (`<id>=<sha>, …`), so the log of a held join says which input
// to merge.
func inputsNotContained(sources, contained map[string]string) string {
	var missing []string
	for _, id := range slices.Sorted(maps.Keys(sources)) {
		if _, ok := contained[id]; !ok {
			missing = append(missing, id+"="+sources[id])
		}
	}
	return strings.Join(missing, ", ")
}

// openTaskPullRequest opens the pull request of task of issue, on branch against base
// (record.StoredPlan.BaseOf), with github, the client of repo the row made its writes with
// (joinBranchAt, branchClient), within branchRowTimeout: the pull request of a task none of whose
// steps implements, which no step opens. It is opened once branch holds a commit base lacks
// (githubrest.Comparison.AheadBy above 0, whatever the compare's status: ahead, or diverged once
// base moved on after the task's needs started), at the end of the task's join or at a commit that
// lands on branch later (openTaskPullRequestAfterJoin), by pullRequestOfTask. A branch that holds
// nothing base lacks gets none, no error and no commit, and a pull request open on branch already
// is kept, so a row that runs again opens none. The join's row runs it after the check of the row's
// attempt (taskBranch), so a row of an attempt the task left opens nothing. GitHub's opened of the
// pull request records it as the task's own.
func (r *outbox) openTaskPullRequest(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue record.Issue, task, branch, base string) error {
	compare, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	comparison, err := github.Compare(compare, base, branch)
	if err != nil {
		return fmt.Errorf("compare %s with %s on %s: %w", branch, base, repo, err)
	}
	if comparison.AheadBy <= 0 {
		r.log.Info("outbox task branch holds nothing its base lacks; no pull request opened", "issue", issue.Key, "task", task,
			"branch", branch, "base", base, "status", comparison.Status)
		return nil
	}
	_, err = r.pullRequestOfTask(ctx, github, repo, issue, task, branch, base)
	return err
}

// taskPullRequest is the pull request of a task's branch onto its base that pullRequestOfTask
// answers, as GitHub answered it (Pull): the one it opened (Opened), or the one GitHub held open on
// the branch onto that base already, which it takes as the task's.
type taskPullRequest struct {
	Pull   githubrest.PullRequest
	Opened bool
}

// pullRequestOfTask gives task of issue the pull request of branch against base on repo, with
// github, within branchRowTimeout, once its caller found branch holding a commit base lacks: it
// opens one, with the title `<KEY>: <task id>` and a body holding the line `Dispatch: <KEY>`, as an
// implementer's does, or answers the one open on branch onto base already (ghbranch.OpenPullRequest),
// so a caller that runs again opens none. It makes no compare of its own: a base that came to hold
// every commit of branch since its caller's compare is GitHub's refusal of the open, an error, and
// the caller's row runs again on its backoff and compares again.
func (r *outbox) pullRequestOfTask(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue record.Issue, task, branch, base string) (taskPullRequest, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	body := fmt.Sprintf("No step of task %s of %s implements, so Legion opened this pull request for the work its branch holds.\n\nDispatch: %s",
		task, issue.Key, issue.Key)
	pull, opened, err := ghbranch.OpenPullRequest(ctx, github, repo, branch, base, fmt.Sprintf("%s: %s", issue.Key, task), body, r.privateNameRules)
	if err != nil {
		return taskPullRequest{}, err
	}
	r.log.Info("outbox holds the pull request of a task no step of which implements", "issue", issue.Key, "task", task,
		"branch", branch, "base", base, "pullRequest", pull.Number, "opened", opened, "head", pull.Head.SHA)
	return taskPullRequest{Pull: pull, Opened: opened}, nil
}

// openTaskPullRequestAfterJoin runs a row that asks the open of task's pull request
// (record.TaskBranch.OpenPullRequest), which the workflow queues when a commit lands on task's
// branch after its join (workflow's queueTaskPullRequestOpen): it opens the pull request where the
// branch holds a commit the task's base lacks (openTaskPullRequest). It reads again what the ask
// read, since the record can change while the row waits, and finishes without acting where a step
// of task now implements, task has ended or not started, or task has a pull request of its own in
// any state: one opened or recorded since the ask, or one closed without a merge, whose commits
// the task's owner, not Legion, decides about.
func (r *outbox) openTaskPullRequestAfterJoin(ctx context.Context, row record.OutboxRow, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) error {
	if stored.Implements(task.Task) || task.State != record.TaskRunning && task.State != record.TaskHeld && task.State != record.TaskPassed {
		r.log.Info("outbox open of a task's pull request for a task that implements or does not run; finished without acting", "row", row.ID,
			"issue", issue.Key, "task", task.Task, "state", task.State)
		return nil
	}
	var own *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		own, err = r.records.PullRequestRowOfTask(ctx, tx, task.ID)
		return err
	}); err != nil {
		return fmt.Errorf("read the pull request of task %s of %s: %w", task.Task, issue.Key, err)
	}
	if own != nil {
		r.log.Info("outbox open of a task's pull request for a task that has its own; finished without acting", "row", row.ID,
			"issue", issue.Key, "task", task.Task, "pullRequest", own.Number, "state", own.State)
		return nil
	}
	base, err := stored.BaseOf(issue, task.Task)
	if err != nil {
		return err
	}
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	if err := r.openTaskPullRequest(ctx, github, repo, issue, task.Task, task.BranchOf(issue.Key), base); err != nil {
		return fmt.Errorf("open the pull request of task %s of %s, which no step of it implements: %w", task.Task, issue.Key, err)
	}
	return nil
}

// joined applies fact, the end of the join row made (intake.TaskJoined), through the outbox's
// handlers, which write what the join found on the task and start the step that waits for it, under
// an id of the issue, the generation, the task and the row, so a row that runs again applies one
// fact. A fact that fails fails the row, which joins again on its backoff and finds each need
// joined.
func (r *outbox) joined(ctx context.Context, row record.OutboxRow, fact intake.TaskJoined) error {
	id := fmt.Sprintf("task-joined:%s:%d:%s:%d", fact.Issue, fact.Generation, fact.Task, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...); err != nil {
		return fmt.Errorf("apply the end of the join of task %s of %s: %w", fact.Task, fact.Issue, err)
	}
	return nil
}

// joinBranchAt joins needs onto branch, the branch of task, or onto a join branch
// (<branch><JoinBranchSuffix>) when two or more needs are joined, and incorporates that join branch
// into branch. The branch it joins onto is made at the default branch where there is no need, else
// at the first need's head, and each need is merged at its head (needHeads), and the join branch is
// merged into branch at the head it stood at after those merges (joinHead), so a run of row again
// makes and merges what its first run did; kept is the heads row kept (record.TaskBranch.Heads).
// immutable says each need's BranchOf names that need's recorded head, a commit, rather than a
// branch (taskBranch under task attestations). A need's merge conflict is returned by task ID.
// unmerged says GitHub refused as a conflict the merge of the join branch into branch, which only
// the task's own work on branch makes: the two conflicts are told apart, since the first step
// repairs each on another branch (workflow's joinToRepair). GitHub's 404 for a need's branch, to the
// read of a need's head, to the create at the first need's head or to the merge of a need, is a
// *needBranchMissing naming that need. github and repo are the client and the repository it made its
// writes with (branchClient), which the row's open of a pull request writes with too
// (openTaskPullRequest): a githubrest.Client is bound to no context, so each keeps its own timeout.
func (r *outbox) joinBranchAt(ctx context.Context, row record.OutboxRow, kept map[string]string, issue record.Issue, task, branch string, needs []record.PlanTask, immutable bool) (conflicts []string, unmerged bool, github githubrest.Client, repo ghrepo.Repository, err error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err = r.branchClient(ctx, issue)
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	heads, err := r.needHeads(ctx, github, repo, row, kept, needs, immutable)
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	onto := branch
	if len(needs) > 1 {
		onto += claim.JoinBranchSuffix
	}
	if len(needs) == 0 {
		err = ghbranch.Create(ctx, github, repo, onto, issue.DefaultBranch, r.privateNameRules)
	} else {
		first := needs[0].BranchOf(issue.Key)
		err = ghbranch.CreateAt(ctx, github, repo, onto, heads[first], r.privateNameRules)
		if githubAnswered(err, http.StatusNotFound) {
			err = &needBranchMissing{need: needs[0].Task, branch: first, err: err}
		}
	}
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	for _, need := range needs {
		message := fmt.Sprintf("%s: join the work of task %s", issue.Key, need.Task)
		needBranch := need.BranchOf(issue.Key)
		joined, err := ghbranch.Merge(ctx, github, repo, onto, heads[needBranch], message, r.privateNameRules)
		if err != nil {
			if githubAnswered(err, http.StatusNotFound) && !mergeBaseMissing(err) {
				return nil, false, githubrest.Client{}, ghrepo.Repository{}, &needBranchMissing{need: need.Task, branch: needBranch, err: err}
			}
			return nil, false, githubrest.Client{}, ghrepo.Repository{}, fmt.Errorf("join task %s's branch %s: %w", need.Task, needBranch, err)
		}
		if joined == ghbranch.MergeConflict {
			conflicts = append(conflicts, need.Task)
		}
	}
	if onto == branch {
		return conflicts, false, github, repo, nil
	}
	joinHead, err := r.joinHead(ctx, github, repo, row, kept, heads, task, branch, onto)
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	if err := ghbranch.CreateAt(ctx, github, repo, branch, joinHead, r.privateNameRules); err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	result, err := ghbranch.Merge(ctx, github, repo, branch, joinHead, fmt.Sprintf("%s: merge the joined needs", issue.Key), r.privateNameRules)
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	return conflicts, result == ghbranch.MergeConflict, github, repo, nil
}

// joinHead is the commit the join branch onto is merged into branch, the branch of task, at: the one
// the row kept (record.TaskBranch.Heads, under onto's name) while the row kept it beside heads, the
// needs' heads this run joined (needHeads), else the one GitHub answers for onto once the needs are
// merged into it, kept on the row beside heads, under its lease, before the merge is sent
// (store.CheckpointTaskBranch). GitHub's merge API takes no idempotency key, but it answers a merge
// whose head is a commit the base holds with nothing to merge and moves no ref, so a run of the row
// after an answer that was lost merges nothing more, never a commit pushed to the join branch
// since. Under task attestations a need's head is the commit its record holds, and an input that
// passes again at another commit within the join's attempt changes it: the join head kept beside
// the earlier commit no longer serves, and is read again once the new one is merged. The record
// does not hold a recorded head to a full commit id, and the outbox decodes a kept head strictly,
// so where a need's head is none the row keeps nothing and its next run reads the join head again.
// A join branch GitHub does not have when its head is read is a plain error, no wait for a need's
// branch: the row's next run makes it again.
func (r *outbox) joinHead(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, row record.OutboxRow, kept, heads map[string]string, task, branch, onto string) (string, error) {
	if head := kept[onto]; head != "" && keepsEvery(kept, heads) {
		return head, nil
	}
	head, err := ghbranch.Head(ctx, github, repo, onto)
	if err != nil {
		return "", fmt.Errorf("read the head of the join branch %s: %w", onto, err)
	}
	// The outbox decodes a kept head strictly, as needHeads says.
	if !commitid.Valid(head) {
		return "", fmt.Errorf("read the head of the join branch %s: GitHub answered %q, which is no full commit id", onto, head)
	}
	for _, key := range slices.Sorted(maps.Keys(heads)) {
		if !commitid.Valid(heads[key]) {
			r.log.Info("outbox task branch keeps no join head: a need's head is no full commit id", "row", row.ID, "issue", row.Issue,
				"task", task, "branch", branch, "need_head", heads[key], "join_head", head)
			return head, nil
		}
	}
	keep := maps.Clone(heads)
	if keep == nil {
		keep = map[string]string{}
	}
	keep[onto] = head
	saved, err := r.keepTaskBranchHeads(ctx, row, keep)
	if err != nil {
		return "", err
	}
	r.log.Info("outbox task branch keeps the join branch's head for its merge into the task's branch", "row", row.ID, "issue", row.Issue,
		"task", task, "branch", branch, "join_head", head, "kept", saved)
	return head, nil
}

// keepsEvery says whether kept holds each of heads at the same commit.
func keepsEvery(kept, heads map[string]string) bool {
	for key, head := range heads {
		if kept[key] != head {
			return false
		}
	}
	return true
}

// keepTaskBranchHeads writes heads over the heads task branch row row keeps, under its lease
// (store.CheckpointTaskBranch), and answers whether they were written: they are not where a newer
// row of the task is queued. A lease the row no longer holds is record.ErrOutboxLeaseLost.
func (r *outbox) keepTaskBranchHeads(ctx context.Context, row record.OutboxRow, heads map[string]string) (bool, error) {
	var held, saved bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, saved, err = store.CheckpointTaskBranch(ctx, tx, row.ID, row.LeaseToken, heads)
		return err
	}); err != nil {
		return false, err
	}
	if !held {
		return false, fmt.Errorf("keep the heads on task branch row %d of %s: %w", row.ID, row.Issue, record.ErrOutboxLeaseLost)
	}
	return saved, nil
}

// needBranchMissing is a join that cannot end: GitHub has no branch, branch, of the need need, so
// the row waits for that branch on its backoff (joinCannotEnd).
type needBranchMissing struct {
	need, branch string
	err          error
}

func (e *needBranchMissing) Error() string {
	return fmt.Sprintf("GitHub has no branch %s of the need %s: %v", e.branch, e.need, e.err)
}

func (e *needBranchMissing) Unwrap() error { return e.err }

// mergeBaseMissing says whether err is GitHub's 404 to a merge whose base, not its head, it lacks
// ("Base does not exist"): the task's own branch, which names no need.
func mergeBaseMissing(err error) bool {
	var answer *githubrest.Answer
	return errors.As(err, &answer) && strings.Contains(answer.Body, "Base does not exist")
}

// taskJoinToldPrefix begins the last error of a task_branch row whose join cannot end once its
// task's owner is told (joinCannotEnd), the one record that the notice was written, so the row's
// next 404 tells nobody again; a try that fails for another cause between two such answers
// replaces the last error, and the next 404 tells again.
const taskJoinToldPrefix = "the owner is told: "

// joinCannotEnd is the failure of the row of task of issue whose join waits for missing, a need's
// branch GitHub does not have: the row tries again on its backoff, the task's step keeps its wait
// for the join, and at the row's first such answer the issue's architect, the task's owner, is told
// once, in a task-join-failed notice that names the task, the need and the branch.
func (r *outbox) joinCannotEnd(ctx context.Context, row record.OutboxRow, issue record.Issue, task record.PlanTask, missing *needBranchMissing) error {
	words := fmt.Sprintf("task %s of %s waits for the join of its needs: GitHub has no branch %s of its need %s", task.Task, issue.Key, missing.branch, missing.need)
	if !strings.HasPrefix(row.LastError, taskJoinToldPrefix) {
		notice := record.Notice{Kind: record.TaskJoinFailedNotice, Role: claim.RoleArchitect, Reason: words + ". Push that branch again, or stop the task with stop_task."}
		if err := r.enqueueNotice(ctx, issue.Key, notice.Kind, notice); err != nil {
			return err
		}
	}
	return fmt.Errorf("%s%s: %w", taskJoinToldPrefix, words, missing.err)
}

// needHeads is the commit each need's branch is merged at, by branch: under task attestations
// (immutable) each need's BranchOf is already the commit its record holds, so it is its own head
// and nothing is read or kept; else the one the row kept (record.TaskBranch.Heads), else the one
// GitHub answers for the branch now, and a branch GitHub does not have is a *needBranchMissing.
// GitHub's merge API takes no idempotency key, so the commits read here are kept on the row, under
// its lease, before any write is sent (store.CheckpointTaskBranch): a run of the row after an
// answer that was lost then merges the commit its first run merged, never one pushed to the need
// since. A newer row of the task takes the heads off the older rows when it is queued (record's
// supersedeTaskBranchHeads), and an older row keeps none while the newer one is queued, so an
// older row joins the needs as they stand when it runs and never writes a join of heads read
// before the newer row's over the newer row's. The join branch's head is kept beside these once the
// needs are merged into it (joinHead).
func (r *outbox) needHeads(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, row record.OutboxRow, kept map[string]string, needs []record.PlanTask, immutable bool) (map[string]string, error) {
	if immutable {
		heads := make(map[string]string, len(needs))
		for _, need := range needs {
			commit := need.BranchOf(row.Issue)
			heads[commit] = commit
		}
		return heads, nil
	}
	heads := maps.Clone(kept)
	if heads == nil {
		heads = map[string]string{}
	}
	read := false
	for _, need := range needs {
		branch := need.BranchOf(row.Issue)
		if heads[branch] != "" {
			continue
		}
		head, err := ghbranch.Head(ctx, github, repo, branch)
		if ghbranch.NoBranch(err) {
			return nil, &needBranchMissing{need: need.Task, branch: branch, err: err}
		}
		if err != nil {
			return nil, fmt.Errorf("read the head of task %s's branch: %w", need.Task, err)
		}
		// The outbox decodes a kept head strictly, so a row that kept one the decoder refuses
		// would fail every later run, and no run could clear it.
		if !commitid.Valid(head) {
			return nil, fmt.Errorf("read the head of task %s's branch %s: GitHub answered %q, which is no full commit id", need.Task, branch, head)
		}
		heads[branch], read = head, true
	}
	if !read {
		return heads, nil
	}
	saved, err := r.keepTaskBranchHeads(ctx, row, heads)
	if err != nil {
		return nil, err
	}
	if !saved {
		r.log.Info("outbox task branch row has a newer row of its task; joins the needs as they stand, keeping no head", "row", row.ID, "issue", row.Issue)
	}
	return heads, nil
}
