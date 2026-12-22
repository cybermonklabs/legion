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
// out of the join, and its branch starts at that join branch's head. A reused join branch starts
// over at the first need on its first preparation if its earlier tip is kept.
// Later joins in that allocation create the join branch only if GitHub does not have it.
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
	var reusedRefs map[string]record.ReaddedRef
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err = r.records.Plan(ctx, tx, issue.Key, payload.Generation)
		if err != nil {
			return err
		}
		if task, ok := stored.TaskOf(payload.Task); ok && task.BranchAllocation != 0 &&
			task.BranchAllocation == payload.Allocation && !payload.ReadAttestations && task.StepWait == record.StepWaitJoin {
			reusedRefs, err = record.ReaddedTaskRefs(ctx, tx, issue.Key, payload.Generation, payload.Task)
		}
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
	conflicts, unmerged, github, repo, err := r.joinBranchAt(ctx, row, payload, issue, branch, needs, reusedRefs, stored.TaskAttestations)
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

// joinBranchAt keeps the task's own work out of a multi-need join by joining the needs
// on a separate ref. Its first preparation in a new allocation can replace that ref's tip
// only if the earlier work is kept. Later attempts in that allocation create it only if missing.
// GitHub's merge API takes no idempotency key, so retries use the same need commits and
// the kept join commit. The first step repairs need conflicts on the join ref and an unmerged
// join on the task's own ref.
func (r *outbox) joinBranchAt(ctx context.Context, row record.OutboxRow, payload record.TaskBranch, issue record.Issue, branch string, needs []record.PlanTask, refs map[string]record.ReaddedRef, immutable bool) (conflicts []string, unmerged bool, github githubrest.Client, repo ghrepo.Repository, err error) {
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
	ontoRef, ontoReadded := refs[onto]
	source := taskRefSource{registered: ontoRef, readded: ontoReadded}
	needMerge := record.TaskRefMerge{Branch: onto, JoinsNeed: true}
	if len(needs) == 0 {
		source.branch = issue.DefaultBranch
		err = r.startTaskRef(ctx, github, repo, &issue, payload.Allocation, onto, source)
	} else {
		first := needs[0].BranchOf(issue.Key)
		if onto != branch {
			needMerge.FirstNeedHead = heads[first]
		}
		source.head, source.needHeads = heads[first], needHeads
		err = r.startTaskRef(ctx, github, repo, &issue, payload.Allocation, onto, source)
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
		joined, err := r.mergeTaskRef(ctx, github, repo, issue.Key, heads[needBranch], message, needMerge)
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
	joinHead, err := r.joinHead(ctx, github, repo, row, payload.Heads, heads, payload.Task, branch, onto)
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	ownRef, ownReadded := refs[branch]
	if err := r.startTaskRef(ctx, github, repo, &issue, payload.Allocation, branch,
		taskRefSource{head: joinHead, needHeads: needHeads, registered: ownRef, readded: ownReadded}); err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	result, err := r.mergeTaskRef(ctx, github, repo, issue.Key, joinHead, issue.Key+mergeJoinedNeedsMessage, record.TaskRefMerge{Branch: branch})
	if err != nil {
		return nil, false, githubrest.Client{}, ghrepo.Repository{}, err
	}
	return conflicts, result == ghbranch.MergeConflict, github, repo, nil
}

func (r *outbox) mergeTaskRef(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue, head, message string, merge record.TaskRefMerge) (ghbranch.MergeResult, error) {
	result, sha, err := ghbranch.Merge(ctx, github, repo, merge.Branch, head, message, r.privateNameRules)
	if err != nil || sha == "" {
		return result, err
	}
	// A lost merge response leaves no record; a later no-op cannot certify the old commit.
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.KeepTaskRefMerge(ctx, tx, issue, sha, merge)
	}); err != nil {
		return 0, fmt.Errorf("record merge %s of %s on %s: %w", sha, issue, merge.Branch, err)
	}
	return result, nil
}

const (
	joinNeedMessage         = ": join the work of task "
	mergeJoinedNeedsMessage = ": merge the joined needs"
)

type taskRefSource struct {
	branch     string
	head       string
	needHeads  []string
	registered record.ReaddedRef
	readded    bool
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
			head, err = ghbranch.TaskStartHead(ctx, github, repo, *issue, branch, source.branch)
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
	if join || source.readded {
		var merged []string
		switch {
		case source.registered.Unread && !join:
			var err error
			merged, err = r.unverifiedTaskRefMerges(ctx, github, repo, *issue, allocation, branch)
			if err != nil {
				return err
			}
		case source.readded && !join && source.registered.Head != "" && cp.Head != source.registered.Start:
			// Advancing main after a squash does not make the original pull request head an ancestor.
			pulls, err := github.PullRequestsOn(ctx, repo.Owner(), branch)
			if err != nil {
				return err
			}
			merged = ghbranch.TaskMergedHeads(*issue, pulls)
		}
		if _, err := r.moveTaskRefToStart(ctx, github, repo, *issue, allocation, branch, cp.Head, source, merged); err != nil {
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
	var retired, opened []int
	prepared := atStart
	if !atStart {
		var err error
		retired, prepared, err = r.prepareRetiredTaskRef(ctx, github, repo, issue, allocation, branch, cp.Head, source)
		if err != nil {
			return err
		}
	}
	if prepared {
		// The replacement's step still waits for the checkpoint, so this pull request is of the earlier work.
		after, err := github.PullRequestsOn(ctx, repo.Owner(), branch)
		if err != nil {
			return err
		}
		for _, pr := range after {
			switch pr.State {
			case "open":
				opened = append(opened, pr.Number)
			case "closed":
			default:
				return fmt.Errorf("read the pull requests on %s: pull request #%d has unknown state %q", branch, pr.Number, pr.State)
			}
			retired = append(retired, pr.Number)
		}
	}
	var fresh bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if len(retired) != 0 {
			if err := record.RetireTaskRefPullRequests(ctx, tx, issue.Key, repo.String(), retired); err != nil {
				return err
			}
		}
		if len(opened) != 0 {
			var err error
			fresh, err = r.records.MarkProcessed(ctx, tx, taskRefKeptOpenPull, taskRefKey(allocation, branch)+" opened")
			if err != nil {
				return err
			}
			if fresh {
				notice := record.Notice{Kind: record.TaskRefKeptNotice, Role: claim.RoleArchitect, Reason: fmt.Sprintf(
					"Pull requests from the earlier work are still open on %s: %s. Have an agent close them.", branch, taskRefPullNumbers(opened))}
				queued, err := record.NewOutboxRow(issue.Key, notice, r.now().UTC())
				if err != nil {
					return err
				}
				if err := r.records.Enqueue(ctx, tx, queued); err != nil {
					return err
				}
			}
		}
		return record.FinishTaskRefStart(ctx, tx, allocation, branch)
	}); err != nil {
		return err
	}
	if fresh {
		r.wake(issue.Key, record.OutboxKindNotice)
	}
	return nil
}

func (r *outbox) unverifiedTaskRefMerges(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue record.Issue, allocation int64, branch string) ([]string, error) {
	pulls, err := github.PullRequestsOn(ctx, repo.Owner(), branch)
	if err != nil {
		return nil, err
	}
	var open, retired []int
	for _, pull := range pulls {
		switch pull.State {
		case "open":
			open = append(open, pull.Number)
		case "closed":
			retired = append(retired, pull.Number)
		default:
			return nil, fmt.Errorf("read the pull requests on %s: pull request #%d has unknown state %q", branch, pull.Number, pull.State)
		}
	}
	if len(open) != 0 {
		numbers := taskRefPullNumbers(open)
		// Its own mark, so the notice about unkept commits still goes once the pull request closes.
		return nil, r.holdUnverifiedTaskRef(ctx, issue.Key, taskRefKey(allocation, branch)+" open-pull", branch,
			fmt.Sprintf("earlier pull requests %s are still open on %s", numbers, branch),
			fmt.Sprintf("Close %s. This lets the task start if Legion can verify that the earlier work is kept.", numbers))
	}
	if len(retired) != 0 {
		if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return record.RetireTaskRefPullRequests(ctx, tx, issue.Key, repo.String(), retired)
		}); err != nil {
			return nil, err
		}
	}
	return ghbranch.TaskMergedHeads(issue, pulls), nil
}

func (r *outbox) holdUnverifiedTaskRef(ctx context.Context, issue, mark, branch, reason, remedy string) error {
	notice := record.Notice{Kind: record.TaskJoinFailedNotice, Role: claim.RoleArchitect,
		Reason: "The re-added task cannot start: " + reason + ". " + remedy}
	var fresh bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		fresh, err = r.records.MarkProcessed(ctx, tx, "task-ref-retention", mark)
		if err != nil || !fresh {
			return err
		}
		queued, err := record.NewOutboxRow(issue, notice, r.now().UTC())
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, queued)
	}); err != nil {
		return fmt.Errorf("queue notice about the earlier work on %s: %w", branch, err)
	}
	if fresh {
		r.wake(issue, notice.OutboxKind())
	}
	return wait.New(reason)
}

const taskRefKeptOpenPull = "task-ref-kept-open-pull"

func taskRefKey(allocation int64, branch string) string {
	return fmt.Sprintf("%d:%s", allocation, branch)
}

func taskRefPullNumbers(numbers []int) string {
	var named strings.Builder
	for i, number := range numbers {
		if i != 0 {
			named.WriteString(", ")
		}
		fmt.Fprintf(&named, "#%d", number)
	}
	return named.String()
}

func (r *outbox) prepareRetiredTaskRef(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue *record.Issue, allocation int64, branch, head string, source taskRefSource) ([]int, bool, error) {
	previous, err := github.PullRequestsOn(ctx, repo.Owner(), branch)
	if err != nil {
		return nil, false, err
	}
	var retired, open []int
	for _, pr := range previous {
		switch pr.State {
		case "open":
			open = append(open, pr.Number)
		case "closed":
			retired = append(retired, pr.Number)
		default:
			return nil, false, fmt.Errorf("read the pull requests on %s: pull request #%d has unknown state %q", branch, pr.Number, pr.State)
		}
	}
	if len(open) != 0 {
		tip, err := ghbranch.Head(ctx, github, repo, branch)
		if err != nil {
			return nil, false, err
		}
		// The architect may close the pull request before this allocation finishes.
		kept := keptTaskRef{tip: tip, earlierPulls: open, pullRepo: repo.String()}
		if err := r.tellTaskRefKept(ctx, issue.Key, allocation, branch, kept); err != nil {
			return nil, false, err
		}
		return retired, false, nil
	}
	kept, err := store.ReadOnly(ctx, r.pool, "read whether an earlier pull request kept "+branch,
		func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return r.records.Processed(ctx, tx, taskRefKeptOpenPull, taskRefKey(allocation, branch))
		})
	if err != nil || kept {
		return retired, false, err
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.CheckTaskRefStart(ctx, tx, allocation, branch)
	}); err != nil {
		return nil, false, err
	}
	result, err := r.moveTaskRefToStart(ctx, github, repo, *issue, allocation, branch, head, source, ghbranch.TaskMergedHeads(*issue, previous))
	return retired, result.Outcome != ghbranch.Left, err
}

func (r *outbox) moveTaskRefToStart(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue record.Issue, allocation int64, branch, head string, source taskRefSource, merged []string) (ghbranch.Result, error) {
	joinRef := branch
	if !strings.HasSuffix(branch, claim.JoinBranchSuffix) {
		joinRef += claim.JoinBranchSuffix
	}
	var unkept []string
	var comparisonErr error
	start := ghbranch.RefStart{Head: head, MergedHeads: merged, BeforeKnown: source.readded && !source.registered.Unread, Before: source.registered.Head,
		BeforeKept: head == source.registered.Start, CanDiscard: func(ctx context.Context, tip string) (bool, error) {
			merges, err := store.ReadOnly(ctx, r.pool, "read task ref merges of "+issue.Key, func(ctx context.Context, tx pgx.Tx) (map[string]record.TaskRefMerge, error) {
				return record.TaskRefMerges(ctx, tx, issue.Key)
			})
			if err != nil {
				return false, err
			}
			unkept, comparisonErr = ghbranch.UnkeptTaskCommits(ctx, github, merges, joinRef, head, tip, source.needHeads)
			if errors.Is(comparisonErr, ghbranch.ErrTaskComparisonIncomplete) {
				return false, nil
			}
			return len(unkept) == 0 && comparisonErr == nil, comparisonErr
		}}
	graphql := githubrest.Client{Token: github.Token, API: githubrest.GraphQLEndpoint(r.githubAPI)}
	result, err := ghbranch.StartAt(ctx, github, graphql, repo, branch, start, r.privateNameRules)
	if err != nil || result.Outcome != ghbranch.Left {
		return result, err
	}
	if source.registered.Unread {
		reason := fmt.Sprintf("%s at %s holds commits not kept by the new start, a recorded Legion merge or a need: %s", branch, result.Tip, strings.Join(unkept, ", "))
		if comparisonErr != nil {
			reason = fmt.Sprintf("Legion cannot show that %s at %s is kept: %v", branch, result.Tip, comparisonErr)
		}
		return result, r.holdUnverifiedTaskRef(ctx, issue.Key, taskRefKey(allocation, branch), branch, reason,
			"Preserve the earlier work: push refs/tags/legion-cancelled/<work-id>/<head> as an archival tag for a cancellation, or record a transfer to another task.")
	}
	return result, r.tellTaskRefKept(ctx, issue.Key, allocation, branch, keptTaskRef{
		tip: result.Tip, beforeKnown: source.readded, before: source.registered.Head, commits: unkept, comparisonErr: comparisonErr,
	})
}

type keptTaskRef struct {
	tip           string
	beforeKnown   bool
	before        string
	commits       []string
	comparisonErr error
	earlierPulls  []int
	pullRepo      string
}

func (r *outbox) tellTaskRefKept(ctx context.Context, issue string, allocation int64, branch string, kept keptTaskRef) error {
	reason := fmt.Sprintf("The new task is starting on %s at %s without resetting that ref.", branch, kept.tip)
	switch {
	case len(kept.earlierPulls) != 0:
		reason += " Have an agent close the earlier work's pull requests: " + taskRefPullNumbers(kept.earlierPulls) + ". Legion does not close them."
	case kept.beforeKnown && kept.before == "":
		reason += " The ref did not exist at registration."
	case kept.beforeKnown && kept.tip != kept.before:
		reason += fmt.Sprintf(" The ref pointed to %s at registration.", kept.before)
	case len(kept.commits) != 0:
		reason += " It keeps these commits: " + strings.Join(kept.commits, ", ") + "."
	default:
		reason += " GitHub did not show a complete list of commits that would be dropped."
	}
	notice := record.Notice{Kind: record.TaskRefKeptNotice, Role: claim.RoleArchitect, Reason: reason}
	key := taskRefKey(allocation, branch)
	var fresh bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if len(kept.earlierPulls) != 0 {
			if err := record.RetireTaskRefPullRequests(ctx, tx, issue, kept.pullRepo, kept.earlierPulls); err != nil {
				return err
			}
			if _, err := r.records.MarkProcessed(ctx, tx, taskRefKeptOpenPull, key); err != nil {
				return err
			}
		}
		fresh, err = r.records.MarkProcessed(ctx, tx, "task-ref-kept", key)
		if err != nil || !fresh {
			return err
		}
		queued, err := record.NewOutboxRow(issue, notice, r.now().UTC())
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, queued)
	}); err != nil {
		return fmt.Errorf("queue notice for unchanged task ref %s: %w", branch, err)
	}
	if fresh {
		r.log.Warn("starting a task without resetting its ref", "issue", issue, "allocation", allocation,
			"branch", branch, "tip", kept.tip, "registration_read", kept.beforeKnown, "registration_tip", kept.before, "commits", kept.commits,
			"comparison_error", kept.comparisonErr, "earlier_pull_requests", kept.earlierPulls)
		r.wake(issue, notice.OutboxKind())
	}
	return nil
}

// GitHub's merge API takes no idempotency key. Keeping the join commit before the merge
// prevents a retry from picking up a push made after a lost answer. Under task attestations
// a need can pass again at a different commit; a checkpoint for the old inputs no longer
// serves. Invalid recorded inputs cannot be checkpointed because the outbox decodes full
// commit IDs only. A missing join branch is recreated on retry; it is not a missing need.
func (r *outbox) joinHead(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, row record.OutboxRow, kept, heads map[string]string, task, branch, onto string) (string, error) {
	if head := kept[onto]; head != "" && keepsEvery(kept, heads) {
		return head, nil
	}
	head, err := ghbranch.Head(ctx, github, repo, onto)
	if err != nil {
		return "", fmt.Errorf("read the head of the join branch %s: %w", onto, err)
	}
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

func keepsEvery(kept, heads map[string]string) bool {
	for key, head := range heads {
		if kept[key] != head {
			return false
		}
	}
	return true
}

// A newer row of the same allocation supersedes these heads. A worker that lost the
// lease must stop before it writes to GitHub.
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
