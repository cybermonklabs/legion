package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The validators of the lifecycle lane's kinds but supervise (validateSupervise). Each reads what
// decides whether its row is still owed and drops a stale one with the line its check writes;
// where its executor acts on that read, it hands the read on. An environment check its executor
// makes first — a runner with no supervisor, a runtime that releases no pod or provisions every
// workspace in its pod — reads nothing here and drops nothing: the validator lets the row through
// to its executor, which makes that check as before.

// unread is the executor of a kind whose validator hands it no read: execute, called without one.
func unread[P record.OutboxPayload](execute func(context.Context, record.OutboxRow, P) error) func(context.Context, record.OutboxRow, P, struct{}) error {
	return func(ctx context.Context, row record.OutboxRow, payload P, _ struct{}) error {
		return execute(ctx, row, payload)
	}
}

// validateIssueWorkspaceCheck drops the workspace check of a release that is over, and the check
// of a release the store cancels before any read (store.IssueReleaseCheck): the project is paused,
// or the pod was given work since the release's mark. Such a drop cancels the release first
// (cancelRelease), which resumes what the release suspended. The check of a left pod's close
// (record.IssueWorkspaceCheck.LeftPodClose) reads no release, and passes through to its executor
// (checkLeftPodWorkspace).
func (r *outbox) validateIssueWorkspaceCheck(ctx context.Context, row record.OutboxRow, payload record.IssueWorkspaceCheck) (struct{}, outboxkit.Verdict, error) {
	if r.supervisor == nil || payload.LeftPodClose() {
		return struct{}{}, outboxkit.Verdict{}, nil
	}
	if _, ok := r.supervisor.deps.Runtime.(runtime.IssueReleaser); !ok {
		return struct{}{}, outboxkit.Verdict{}, nil
	}
	decision, err := r.trees.IssueReleaseCheck(ctx, r.project, row.Issue, row.ID)
	if err != nil {
		return struct{}{}, outboxkit.Verdict{}, err
	}
	switch decision.Act {
	case store.ReleaseOver:
		r.log.Info("outbox release workspace check finished without acting: the pod's release is over",
			"row", row.ID, "issue", row.Issue)
		return struct{}{}, outboxkit.Verdict{Drop: "the pod's release is over"}, nil
	case store.ReleaseCancel:
		// The project is paused (ReleaseCausePaused): the pause deletes no pod, so the release is
		// cancelled before any role stops, whatever reached its roles first. Or the pod was given
		// work since the mark (ReleaseCauseOvertaken): a read beside that work could miss what it
		// makes, so the release is cancelled before the read, and the pass decides the pod again.
		hold, why := releaseHold(decision.Cause)
		if err := r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why); err != nil {
			return struct{}{}, outboxkit.Verdict{}, err
		}
		return struct{}{}, outboxkit.Verdict{Drop: why}, nil
	}
	return struct{}{}, outboxkit.Verdict{}, nil
}

// releaseOfRow is the release a teardown row names, as the store reads its mark.
func releaseOfRow(row record.OutboxRow, payload record.IssueRelease) store.IssueReleased {
	return store.IssueReleased{Issue: row.Issue, Tree: payload.Tree, IssueGeneration: payload.Generation,
		TreeGeneration: payload.TreeGeneration, Row: row.ID}
}

// validateIssueRelease is the teardown's first read of its release (store.Store.IssueRelease), which
// it hands to the executor (releaseIssue): a release that is over drops the row, and so does one
// the store no longer authorizes, after its cancel (cancelRelease). A wait the read answers — the
// release's workspace check or a role stop still queued — goes back as it is. The read the
// teardown is taken on is the runtime's own, under its pod lock (releaseIssue's authorize).
func (r *outbox) validateIssueRelease(ctx context.Context, row record.OutboxRow, payload record.IssueRelease) (store.ReleaseDecision, outboxkit.Verdict, error) {
	if r.supervisor == nil {
		return store.ReleaseDecision{}, outboxkit.Verdict{}, nil
	}
	if _, ok := r.supervisor.deps.Runtime.(runtime.IssueReleaser); !ok {
		return store.ReleaseDecision{}, outboxkit.Verdict{}, nil
	}
	first, err := r.trees.IssueRelease(ctx, r.project, releaseOfRow(row, payload), record.OutOfWorkflow)
	if err != nil {
		return store.ReleaseDecision{}, outboxkit.Verdict{}, err
	}
	switch first.Act {
	case store.ReleaseOver:
		r.log.Info("outbox release teardown finished without acting: the pod's release is over",
			"row", row.ID, "issue", row.Issue)
		return first, outboxkit.Verdict{Drop: "the pod's release is over"}, nil
	case store.ReleaseCancel:
		hold, why := releaseHold(first.Cause)
		if err := r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why); err != nil {
			return first, outboxkit.Verdict{}, err
		}
		return first, outboxkit.Verdict{Drop: why}, nil
	}
	return first, outboxkit.Verdict{}, nil
}

// validateWorkspaceRemove reads the row's issue, which it hands to the executor (removeWorkspace),
// and drops a removal of a tree the issue left, or of a linger that has ended: the removal belongs
// to the linger it expired, the root generation it names. Once re-admission ends that linger, the
// tree's new run may already work in the workspace again, even in a later linger of the tree, so a
// removal still backing off finishes without acting.
func (r *outbox) validateWorkspaceRemove(ctx context.Context, row record.OutboxRow, payload record.WorkspaceRemove) (record.Issue, outboxkit.Verdict, error) {
	if r.supervisor == nil || r.podsProvision() {
		return record.Issue{}, outboxkit.Verdict{}, nil
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return record.Issue{}, outboxkit.Verdict{}, err
	}
	if payload.Tree != "" && payload.Tree != issue.Tree {
		r.log.Info("outbox workspace removal of a tree the issue left; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", payload.Tree, "current", issue.Tree, "linger", payload.Linger)
		return issue, outboxkit.Verdict{Drop: "it serves a tree the issue left"}, nil
	}
	// Past the fence above, the tree the row names is the issue's own.
	root, err := r.root(ctx, issue)
	if err != nil {
		return issue, outboxkit.Verdict{}, err
	}
	if root == nil || !root.LingersAt(payload.Linger) {
		r.log.Info("outbox workspace removal of a linger that has ended; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", issue.Tree, "linger", payload.Linger)
		return issue, outboxkit.Verdict{Drop: "the linger it serves has ended"}, nil
	}
	return issue, outboxkit.Verdict{}, nil
}

// validateIssueBranch drops an issue branch of a generation its issue has left (validateGeneration),
// of a member of a lingering tree, and, for a generation that is no next change, of a run whose own
// pull request merged (recordedOwnMerge): issueBranch says why each makes no branch. It hands the
// issue it read to the executor.
func (r *outbox) validateIssueBranch(ctx context.Context, row record.OutboxRow, payload record.IssueBranch) (record.Issue, outboxkit.Verdict, error) {
	issue, verdict, err := validateGeneration(r, "outbox issue branch serves an earlier generation; finished without acting",
		func(p record.IssueBranch) uint64 { return p.Generation })(ctx, row, payload)
	if err != nil || verdict.Drop != "" {
		return issue, verdict, err
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return issue, outboxkit.Verdict{}, err
	}
	if root != nil && root.Lingers() {
		r.log.Info("outbox issue branch of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key, "tree", issue.Tree)
		return issue, outboxkit.Verdict{Drop: "its issue's tree lingers"}, nil
	}
	if !record.OnNextChange(issue) {
		merged, err := r.recordedOwnMerge(ctx, issue.Key)
		if err != nil {
			return issue, outboxkit.Verdict{}, err
		}
		if merged != nil {
			r.log.Info("outbox issue branch of a run whose own pull request merged; finished without acting", "row", row.ID, "issue", issue.Key,
				"generation", payload.Generation, "pullRequest", merged.Number, "head", merged.HeadSHA)
			return issue, outboxkit.Verdict{Drop: "its run's own pull request merged"}, nil
		}
	}
	return issue, outboxkit.Verdict{}, nil
}

// taskBranchValidation is what a task branch's validator read, which its executor acts on: the
// issue, the plan at the row's generation and the row's task in it, and, for an attestation read
// (record.TaskBranch.ReadAttestations), what that read's one transaction found.
type taskBranchValidation struct {
	issue       record.Issue
	stored      *record.StoredPlan
	task        record.PlanTask
	attestation taskAttestationRead
}

// taskAttestationRead is what an attestation read's one read-only transaction found of the run it
// serves (validateTaskAttestations): the attestations of the issue's generation, the run's count of
// starts, and the head of the run's pull request where GitHub merged it at the task's joined head.
type taskAttestationRead struct {
	evidence   []record.Attestation
	starts     int64
	mergedHead string
}

// validateTaskBranch drops a task branch of a generation its issue has left (validateGeneration), of
// a member of a lingering tree, or of a task the plan at the row's generation no longer holds; then
// an attestation read the task no longer waits for (validateTaskAttestations), or a join the task's
// step does not wait for at the row's attempt (record.PlanTask.JoinAttempt). taskBranch says why
// each acts on nothing. It hands the issue, the plan and the task to the executor.
func (r *outbox) validateTaskBranch(ctx context.Context, row record.OutboxRow, payload record.TaskBranch) (taskBranchValidation, outboxkit.Verdict, error) {
	var read taskBranchValidation
	issue, verdict, err := validateGeneration(r, "outbox task branch serves an earlier generation; finished without acting",
		func(p record.TaskBranch) uint64 { return p.Generation }, func(p record.TaskBranch) []any { return []any{"task", p.Task} })(ctx, row, payload)
	read.issue = issue
	if err != nil || verdict.Drop != "" {
		return read, verdict, err
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if root != nil && root.Lingers() {
		r.log.Info("outbox task branch of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "tree", issue.Tree)
		return read, outboxkit.Verdict{Drop: "its issue's tree lingers"}, nil
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		read.stored, err = r.records.Plan(ctx, tx, issue.Key, payload.Generation)
		return err
	}); err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("read the plan of %s for the branch of its task %s: %w", issue.Key, payload.Task, err)
	}
	task, ok := read.stored.TaskOf(payload.Task)
	if !ok {
		r.log.Info("outbox task branch of a task the plan no longer holds; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "generation", payload.Generation)
		return read, outboxkit.Verdict{Drop: "the plan no longer holds its task"}, nil
	}
	read.task = task
	if payload.ReadAttestations {
		return r.validateTaskAttestations(ctx, payload, read)
	}
	if task.State != record.TaskRunning || task.StepWait != record.StepWaitJoin || task.JoinAttempt != payload.Attempt {
		r.log.Info("outbox task branch of a join the task's step does not wait for; finished without acting", "row", row.ID, "issue", issue.Key,
			"task", payload.Task, "state", task.State, "wait", task.StepWait, "attempt", task.JoinAttempt, "row_attempt", payload.Attempt)
		return read, outboxkit.Verdict{Drop: "the task's step does not wait for its join"}, nil
	}
	return read, outboxkit.Verdict{}, nil
}

// validateTaskAttestations holds a task's attestation read (readTaskAttestations) to the task it
// reads: it drops a read of a run without task attestations, of an attempt the task left, or of a
// task that neither passed nor waits at its step for the read; it waits while an input of the task
// is running; it drops a read of a run that is no longer the task's at its place and entry
// (record.PlanTask.ReadsRun), and one whose answer is already recorded for the inputs the task
// needs now (record.StoredPlan.ReadStands). What its transaction read of the run goes to the
// executor.
func (r *outbox) validateTaskAttestations(ctx context.Context, payload record.TaskBranch, read taskBranchValidation) (taskBranchValidation, outboxkit.Verdict, error) {
	issue, stored, task := read.issue, read.stored, read.task
	if !stored.TaskAttestations || task.JoinAttempt != payload.Attempt ||
		(task.State != record.TaskPassed && (task.State != record.TaskRunning || task.StepWait != record.StepWaitAttestation)) {
		return read, outboxkit.Verdict{Drop: "its task waits for no attestation read of its attempt"}, nil
	}
	if _, ready := stored.JoinInputs(task.Task); !ready {
		return read, outboxkit.Verdict{}, wait.Errorf("read attestation ancestry of task %s: an input is running", task.Task)
	}
	var current bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
		if err != nil {
			return err
		}
		current = found && task.ReadsRun(run, payload.AttestationPosition, payload.AttestationEntry)
		if !current {
			r.log.Info("outbox task attestation read serves a stale run; finished without acting", "issue", issue.Key,
				"task", task.Task, "found", found, "run_entry", run.Entry.Entry, "payload_entry", payload.AttestationEntry,
				"position", task.Place.Position, "payload_position", payload.AttestationPosition)
			return nil
		}
		read.attestation.starts = run.Ref.Starts()
		read.attestation.evidence, err = r.records.Attestations(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		pr, err := r.records.PullRequestRowOfRun(ctx, tx, run.Ref)
		if err != nil {
			return err
		}
		if pr != nil && pr.State == record.PullRequestMerged && pr.HeadSHA == task.JoinedHead {
			read.attestation.mergedHead = pr.HeadSHA
		}
		return nil
	}); err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if !current {
		return read, outboxkit.Verdict{Drop: "it serves a stale run"}, nil
	}
	if stored.ReadStands(task, read.attestation.evidence) {
		return read, outboxkit.Verdict{Drop: "a read of the task's head already stands"}, nil
	}
	return read, outboxkit.Verdict{}, nil
}

// taskCopyValidation is what the validator of a removal of a task's working copy read, which its
// executor acts on: the issue, and whether a step_stop row queued before the removal is still in
// the outbox (record.Store.StepStopQueued).
type taskCopyValidation struct {
	issue    record.Issue
	stopping bool
}

// validateTaskCopyRemove reads the issue, its plan at the issue's generation and whether a step
// stop queued before the row is still in the outbox, in one read-only transaction after the
// issue's, and drops a removal whose branch a task of that plan holds (record.StoredPlan.TaskOfBranch):
// removeTaskCopy says why. The wait for that step stop is the executor's, after this drop.
func (r *outbox) validateTaskCopyRemove(ctx context.Context, row record.OutboxRow, payload record.TaskCopyRemove) (taskCopyValidation, outboxkit.Verdict, error) {
	var read taskCopyValidation
	if r.supervisor == nil || r.podsProvision() {
		return read, outboxkit.Verdict{}, nil
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	read.issue = issue
	var stored *record.StoredPlan
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if stored, err = r.records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		read.stopping, err = r.records.StepStopQueued(ctx, tx, issue.Key, row.ID)
		return err
	}); err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("read the plan of %s for the removal of task %s's working copy: %w", issue.Key, payload.Task, err)
	}
	if stored != nil {
		// The copy is of the issue's own repository: GitHub's spelling of it, or the record's own for
		// a record written before it carried GitHub's, as TaskOfBranch reads the issue's repository.
		own := issue.GitHubRepo
		if own == "" {
			own = issue.Repo
		}
		if holder, held := stored.TaskOfBranch(issue, own, payload.Branch); held {
			r.log.Info("outbox removal of a task's working copy whose branch a task of the plan holds; finished without acting", "row", row.ID,
				"issue", issue.Key, "task", payload.Task, "branch", payload.Branch, "holder", holder, "generation", issue.Generation)
			return read, outboxkit.Verdict{Drop: "a task of the plan holds its branch"}, nil
		}
	}
	return read, outboxkit.Verdict{}, nil
}

// validateCheckLook reads the production check the look's bound names (productionCheck), which it
// hands to the executor (checkLook), and drops the row where the record holds no such check or it
// has closed. The workflow reads the check again in the fact's own transaction.
func (r *outbox) validateCheckLook(ctx context.Context, row record.OutboxRow, payload record.CheckLook) (record.ProductionCheck, outboxkit.Verdict, error) {
	check, err := r.productionCheck(ctx, row.Issue, payload.OpenedAt)
	if err != nil {
		return record.ProductionCheck{}, outboxkit.Verdict{}, err
	}
	var why string
	switch {
	case check == nil:
		why = "the row names no recorded production check"
	case !check.Open():
		why = fmt.Sprintf("the check closed as %s", check.Outcome)
	}
	if why != "" {
		r.log.Info("outbox check look bound finished without acting", "row", row.ID, "issue", row.Issue, "look", payload.Look, "why", why)
		return record.ProductionCheck{}, outboxkit.Verdict{Drop: why}, nil
	}
	return *check, outboxkit.Verdict{}, nil
}

// validateRetroBound drops the bound of a retro after a close whose retro is not open (runRetro):
// its report ended it, or the run is one a later run's record replaced. The workflow reads the
// retro again in the fact's own transaction.
func (r *outbox) validateRetroBound(ctx context.Context, row record.OutboxRow, payload record.RetroBound) (struct{}, outboxkit.Verdict, error) {
	retro, err := r.runRetro(ctx, row.Issue, payload.Generation)
	if err != nil {
		return struct{}{}, outboxkit.Verdict{}, err
	}
	if retro == nil || !retro.Open() {
		r.log.Info("retro bound finishes without acting: the retro of no phase of the run is not open", "row", row.ID, "issue", row.Issue,
			"run", payload.Generation)
		return struct{}{}, outboxkit.Verdict{Drop: "the retro of no phase of the run is not open"}, nil
	}
	return struct{}{}, outboxkit.Verdict{}, nil
}
