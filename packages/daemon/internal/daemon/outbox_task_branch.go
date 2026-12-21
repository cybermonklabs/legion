package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/steprecord"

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
// out of the join, and its branch starts at that join branch's head. A reused join branch starts
// over at the first need on its first preparation in a new allocation, if the extra commits are
// Legion's join merges or work held by an old or current need. Later joins in that allocation
// create the join branch only if GitHub does not have it. A reused task branch moves only if the
// start or a recorded merged head holds its old tip, or the extra commits pass the same check.
// Each need is then merged at that head into the branch the join is made on in that order
// (ghbranch.Merge), so the row joins each need whose head the branch does not hold, and GitHub
// answers a need the branch holds with nothing to merge, which moves no ref, so a row that runs
// again changes nothing. A merge GitHub refuses as a conflict is no refusal: the branch stands on
// the needs that joined. Each start of the task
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
// finishes without acting too, as issueBranch's does.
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
	if task.BranchAllocation != payload.Allocation {
		r.log.Info("outbox task branch of an earlier allocation; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "allocation", task.BranchAllocation, "row_allocation", payload.Allocation)
		return nil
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
			return wait.Errorf("join task %s of %s: its inputs have not passed at recorded heads", task.Task, issue.Key)
		}
	}
	sourceHeads = maps.Clone(inputs)
	for _, id := range task.Needs {
		need, ok := stored.TaskOf(id)
		if !ok {
			return fmt.Errorf("make the branch of task %s of %s: it needs %s, which its plan holds no task of", task.Task, issue.Key, id)
		}
		if stored.TaskAttestations {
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
	if task.BranchAllocation != 0 {
		var pending bool
		err := r.pool.QueryRow(ctx, `select exists (select from outbox where issue = $1 and id < $2
			and kind = $4 and payload->>'branch' = $3)`, issue.Key, row.ID, branch, string(record.OutboxKindTaskCopyRemove)).Scan(&pending)
		if err != nil {
			return err
		}
		if pending {
			return wait.Errorf("task %s of %s waits for removal of the earlier checkout on %s", task.Task, issue.Key, branch)
		}
	}
	conflicts, unmerged, github, repo, err := r.joinBranchAt(ctx, row, payload, issue, branch, needs, stored.TaskAttestations)
	var missing *needBranchMissing
	if errors.As(err, &missing) {
		return r.joinCannotEnd(ctx, row, issue, task, missing)
	}
	var held *taskRefHeld
	if errors.As(err, &held) {
		return r.taskRefCannotStart(ctx, row, issue, task, held)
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
		Conflicts: conflicts, Unmerged: unmerged, Attempt: payload.Attempt, Allocation: payload.Allocation, Head: head, Inputs: inputs, SourceHeads: sourceHeads})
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
// (record.StoredPlan.BaseOf), with github, the client of repo the row's join made its writes with
// (joinBranchAt, branchClient), within branchRowTimeout: the pull request of a task none of whose
// steps implements, which no step opens. It is opened once the join leaves branch holding a commit
// base lacks (githubrest.Comparison.AheadBy above 0, whatever the compare's status: ahead, or
// diverged once base moved on after the task's needs started), with the title `<KEY>: <task id>`
// and a body holding the line `Dispatch: <KEY>`, as an implementer's does. A branch that holds
// nothing base lacks gets none, no error and no commit, and a pull request open on branch already
// is kept (ghbranch.OpenPullRequest), so a row that runs again opens none. It runs after the check
// of the row's attempt (taskBranch), so a row of an attempt the task left opens nothing.
func (r *outbox) openTaskPullRequest(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue record.Issue, task, branch, base string) error {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	comparison, err := github.Compare(ctx, base, branch)
	if err != nil {
		return fmt.Errorf("compare %s with %s on %s: %w", branch, base, repo, err)
	}
	if comparison.AheadBy <= 0 {
		r.log.Info("outbox task branch holds nothing its base lacks; no pull request opened", "issue", issue.Key, "task", task,
			"branch", branch, "base", base, "status", comparison.Status)
		return nil
	}
	body := fmt.Sprintf("No step of task %s of %s implements, so Legion opened this pull request for the work its branch holds.\n\nDispatch: %s",
		task, issue.Key, issue.Key)
	number, err := ghbranch.OpenPullRequest(ctx, github, repo, branch, base, fmt.Sprintf("%s: %s", issue.Key, task), body, r.privateNameRules)
	if err != nil {
		return err
	}
	r.log.Info("outbox opened the pull request of a task no step of which implements", "issue", issue.Key, "task", task,
		"branch", branch, "base", base, "pullRequest", number)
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

// joinBranchAt joins needs onto branch, or onto a join branch (<branch><JoinBranchSuffix>) when two
// or more needs are joined, and incorporates that join branch into branch. The branch it joins
// onto is made at the default branch where there is no need, else at the first need's head. A
// reused join branch that holds only replaceable work starts over at the first need on its first
// preparation in a new allocation; later joins in that allocation create it only if it is missing.
// Each need is merged at its head (needHeads), so a run of row again makes and merges what its first
// run did; kept is the heads row kept (record.TaskBranch.Heads). immutable says each need's
// BranchOf names that need's recorded head, a commit, rather than a branch (taskBranch under task
// attestations). A need's merge conflict is returned by task ID. unmerged says GitHub refused as a
// conflict the merge of the join branch into branch, which only the task's own work on branch
// makes: the two conflicts are told apart, since the first step repairs each on another branch
// (workflow's joinToRepair). GitHub's 404 for a need's branch, to the read of a need's head, to the
// create at the first need's head or to the merge of a need, is a *needBranchMissing naming that
// need. github and repo are the client and the repository it made its writes with (branchClient),
// which the row's open of a pull request writes with too (openTaskPullRequest): a
// githubrest.Client is bound to no context, so each keeps its own timeout.
func (r *outbox) joinBranchAt(ctx context.Context, row record.OutboxRow, payload record.TaskBranch, issue record.Issue, branch string, needs []record.PlanTask, immutable bool) (conflicts []string, unmerged bool, github githubrest.Client, repo ghrepo.Repository, err error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err = r.branchClient(ctx, issue)
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	heads, err := r.needHeads(ctx, github, repo, row, payload.Heads, needs, immutable)
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	var needHeads []string
	if payload.Allocation != 0 && len(needs) != 0 {
		needHeads = make([]string, 0, len(needs))
		for _, need := range needs {
			needHeads = append(needHeads, heads[need.BranchOf(issue.Key)])
		}
	}
	onto := branch
	if len(needs) > 1 {
		onto += claim.JoinBranchSuffix
	}
	if len(needs) == 0 {
		err = r.startTaskRef(ctx, github, repo, &issue, payload.Allocation, onto, taskRefSource{branch: issue.DefaultBranch})
	} else {
		first := needs[0].BranchOf(issue.Key)
		err = r.startTaskRef(ctx, github, repo, &issue, payload.Allocation, onto, taskRefSource{head: heads[first], needHeads: needHeads})
		if githubAnswered(err, http.StatusNotFound) {
			err = &needBranchMissing{need: needs[0].Task, branch: first, err: err}
		}
	}
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	for _, need := range needs {
		message := issue.Key + joinNeedMessage + need.Task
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
	if err := r.startTaskRef(ctx, github, repo, &issue, payload.Allocation, branch, taskRefSource{branch: onto, needHeads: needHeads}); err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	result, err := ghbranch.Merge(ctx, github, repo, branch, onto, issue.Key+mergeJoinedNeedsMessage, r.privateNameRules)
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	return conflicts, result == ghbranch.MergeConflict, github, repo, nil
}

const (
	joinNeedMessage         = ": join the work of task "
	mergeJoinedNeedsMessage = ": merge the joined needs"
)

type taskRefSource struct {
	branch    string
	head      string
	needHeads []string
}

func (r *outbox) createTaskRef(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string, source taskRefSource) error {
	if source.head != "" {
		return ghbranch.CreateAt(ctx, github, repo, branch, source.head, r.privateNameRules)
	}
	return ghbranch.Create(ctx, github, repo, branch, source.branch, r.privateNameRules)
}

func (r *outbox) startTaskRef(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue *record.Issue, allocation int64, branch string, source taskRefSource) error {
	if allocation == 0 {
		return r.createTaskRef(ctx, github, repo, branch, source)
	}
	head := source.head
	join := strings.HasSuffix(branch, claim.JoinBranchSuffix)
	var cp record.TaskRefCheckpoint
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		cp, err = record.TaskRefStart(ctx, tx, allocation, branch)
		return err
	}); err != nil {
		return err
	}
	if cp.Head == "" {
		if head == "" {
			var err error
			head, err = taskRefBaseHead(ctx, github, repo, issue, branch, source.branch)
			if err != nil {
				return err
			}
		}
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			cp, err = record.KeepTaskRefStart(ctx, tx, allocation, branch, head)
			return err
		}); err != nil {
			return err
		}
	}
	if cp.Written {
		if join {
			return r.createTaskRef(ctx, github, repo, branch, source)
		}
		return ghbranch.CreateAt(ctx, github, repo, branch, cp.Head, r.privateNameRules)
	}
	start := ghbranch.RefStart{Head: cp.Head, CanDiscard: func(ctx context.Context, tip string) (bool, error) {
		return taskJoinCanDiscard(ctx, github, issue.Key, cp.Head, tip, source.needHeads)
	}}
	if join {
		if err := r.moveTaskRefToStart(ctx, github, repo, branch, start); err != nil {
			return err
		}
		return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.FinishTaskRefStart(ctx, tx, allocation, branch)
		})
	}
	atStart := false
	if cp.Checked {
		tip, err := ghbranch.Head(ctx, github, repo, branch)
		if err != nil && !ghbranch.NoBranch(err) {
			return err
		}
		atStart = tip == cp.Head
	}
	var retired []int
	if !atStart {
		var err error
		retired, err = r.prepareRetiredTaskRef(ctx, github, repo, issue, allocation, branch, start)
		if err != nil {
			return err
		}
	}
	// A pull request opened during the ref move belongs to the earlier work:
	// the replacement's step still waits for the preparation checkpoint.
	after, err := github.PullRequestsOn(ctx, repo.Owner(), branch)
	if err != nil {
		return err
	}
	for _, pr := range after {
		switch pr.State {
		case "open":
			if _, err := ghbranch.ClosePullRequest(ctx, github, repo, pr.Number,
				"This branch was assigned to new work while the pull request opened.", r.privateNameRules); err != nil {
				return err
			}
		case "closed":
		default:
			return fmt.Errorf("read the pull requests on %s: pull request #%d has unknown state %q", branch, pr.Number, pr.State)
		}
		retired = append(retired, pr.Number)
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if len(retired) != 0 {
			if err := record.RetireTaskRefPullRequests(ctx, tx, issue.Key, repo.String(), retired); err != nil {
				return err
			}
		}
		return record.FinishTaskRefStart(ctx, tx, allocation, branch)
	})
}

func (r *outbox) prepareRetiredTaskRef(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue *record.Issue, allocation int64, branch string, start ghbranch.RefStart) ([]int, error) {
	previous, err := github.PullRequestsOn(ctx, repo.Owner(), branch)
	if err != nil {
		return nil, err
	}
	var retired []int
	if head := issue.NextChangeStart.Head; head != "" {
		start.MergedHeads = append(start.MergedHeads, head)
	}
	for _, pr := range previous {
		switch pr.State {
		case "open":
			return nil, &taskRefHeld{
				reason: fmt.Sprintf("cannot reuse %s at %s while pull request #%d is open on it", branch, pr.Head.SHA, pr.Number),
				remedy: "Finish the earlier pull request, or stop the new task with stop_task.",
			}
		case "closed":
			retired = append(retired, pr.Number)
			if pr.IsMerged() && pr.Base.Ref == issue.DefaultBranch && pr.Head.SHA != "" {
				start.MergedHeads = append(start.MergedHeads, pr.Head.SHA)
			}
		default:
			return nil, fmt.Errorf("read the pull requests on %s: pull request #%d has unknown state %q", branch, pr.Number, pr.State)
		}
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.CheckTaskRefStart(ctx, tx, allocation, branch)
	}); err != nil {
		return nil, err
	}
	if err := r.moveTaskRefToStart(ctx, github, repo, branch, start); err != nil {
		return nil, err
	}
	return retired, nil
}

func (r *outbox) moveTaskRefToStart(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string, start ghbranch.RefStart) error {
	graphql := githubrest.Client{Token: github.Token, API: githubrest.GraphQLEndpoint(r.githubAPI)}
	result, err := ghbranch.StartAt(ctx, github, graphql, repo, branch, start, r.privateNameRules)
	if err != nil {
		return err
	}
	if result.Outcome == ghbranch.Left {
		if strings.HasSuffix(branch, claim.JoinBranchSuffix) {
			return &taskRefHeld{
				reason: fmt.Sprintf("cannot rebuild %s at %s: GitHub did not confirm that its extra commits came only from joined needs", branch, result.Tip),
				remedy: "Save any independent commits on another branch before restoring the join ref, or stop the new task with stop_task.",
			}
		}
		return &taskRefHeld{
			reason: fmt.Sprintf("cannot reuse %s at %s: GitHub did not confirm that the old work will be kept, was merged, or came only from joined needs", branch, result.Tip),
			remedy: "Keep the earlier work and wait for it to be merged or transferred, or stop the new task with stop_task.",
		}
	}
	return nil
}

// taskJoinCanDiscard does not count a join's first parent as a need: it can hold the task's own work.
func taskJoinCanDiscard(ctx context.Context, github githubrest.Client, issue, start, tip string, needs []string) (bool, error) {
	extras, complete, err := github.CompareCommits(ctx, start, tip)
	if err != nil {
		return false, fmt.Errorf("read commits at %s not kept by %s: %w", tip, start, err)
	}
	if !complete || len(extras) == 0 {
		return false, nil
	}
	pending := make(map[string]bool, len(extras))
	var oldNeeds []string
	needPrefix, joinedMessage := issue+joinNeedMessage, issue+mergeJoinedNeedsMessage
	for _, commit := range extras {
		if !record.IsCommitID(commit.SHA) {
			return false, nil
		}
		if len(commit.Parents) >= 2 {
			if commit.Commit.Message == joinedMessage {
				// This merge's second parent is a join ref, not evidence that its work came from a need.
				continue
			}
			if id, ok := strings.CutPrefix(commit.Commit.Message, needPrefix); ok && steprecord.TaskIDHolds(id) {
				for _, parent := range commit.Parents[1:] {
					if !record.IsCommitID(parent.SHA) {
						return false, nil
					}
					oldNeeds = append(oldNeeds, parent.SHA)
				}
				continue
			}
		}
		pending[commit.SHA] = false
	}
	if len(pending) == 0 {
		return true, nil
	}
	seen := make(map[string]struct{}, len(needs)+len(oldNeeds)+1)
	seen[start] = struct{}{}
	for _, heads := range [][]string{needs, oldNeeds} {
		for _, head := range heads {
			if _, ok := seen[head]; ok {
				continue
			}
			if head == tip {
				return true, nil
			}
			seen[head] = struct{}{}
			ahead, complete, err := github.CompareCommits(ctx, head, tip)
			if err != nil {
				return false, fmt.Errorf("read commits at %s not held by need %s: %w", tip, head, err)
			}
			if !complete {
				return false, nil
			}
			// A commit in tip but not in head...tip is already held by head.
			for _, commit := range ahead {
				if !record.IsCommitID(commit.SHA) {
					return false, nil
				}
				if _, ok := pending[commit.SHA]; ok {
					pending[commit.SHA] = true
				}
			}
			for sha, notHeld := range pending {
				if notHeld {
					pending[sha] = false
				} else {
					delete(pending, sha)
				}
			}
			if len(pending) == 0 {
				return true, nil
			}
		}
	}
	return false, nil
}

func taskRefBaseHead(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue *record.Issue, branch, base string) (string, error) {
	if branch == claim.IssueBranch(issue.Key) && base == issue.DefaultBranch {
		if from := record.IssueBranchOf(*issue).From; from != nil && from.Base != "" && from.Base != base {
			head, err := ghbranch.Head(ctx, github, repo, from.Base)
			if !ghbranch.NoBranch(err) {
				return head, err
			}
		}
	}
	return ghbranch.Head(ctx, github, repo, base)
}

type taskRefHeld struct{ reason, remedy string }

func (e *taskRefHeld) Error() string { return e.reason }

func (r *outbox) taskRefCannotStart(ctx context.Context, row record.OutboxRow, issue record.Issue, task record.PlanTask, held *taskRefHeld) error {
	reason := fmt.Sprintf("task %s of %s waits: %s", task.Task, issue.Key, held.reason)
	notice := record.Notice{Kind: record.TaskJoinFailedNotice, Role: claim.RoleArchitect, Reason: reason + ". " + held.remedy}
	due := r.now().UTC()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.records.MarkProcessed(ctx, tx, "task-ref-held", strconv.FormatInt(row.ID, 10))
		if err != nil || !fresh {
			return err
		}
		queued, err := record.NewOutboxRow(issue.Key, notice, due)
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, queued)
	}); err != nil {
		return fmt.Errorf("queue a notice for the held branch of task %s of %s: %w", task.Task, issue.Key, err)
	}
	r.wake(issue.Key, notice.OutboxKind())
	return wait.New(reason)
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
// before the newer row's over the newer row's. The join branch's own merge into the task's branch
// keeps no head: every row of the task moves the join branch, but the lifecycle lane runs one row
// of an issue at a time, so the join branch's head after this run's merges of the needs is the
// work to merge.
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
		return nil, fmt.Errorf("keep the needs' heads on task branch row %d of %s: %w", row.ID, row.Issue, record.ErrOutboxLeaseLost)
	}
	if !saved {
		r.log.Info("outbox task branch row has a newer row of its task; joins the needs as they stand, keeping no head", "row", row.ID, "issue", row.Issue)
	}
	return heads, nil
}
