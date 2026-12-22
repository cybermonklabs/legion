package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The validators of the role-message, claim and documents lanes. Each holds a row to the check
// its executor made before it acted, with the same line, and hands the executor what that check
// read, so the row reads it once.

// validatePhaseEnded ends a phase-ended row before anything wakes its role or publishes, once its
// role's claim failed or was retired, or its hour passed with no wake coming (keptRoleMessageEnded),
// with the Info line "outbox phase-ended message finished undelivered: no live session holds the
// role" and the end's why. It hands the executor the claim's one read.
func (r *outbox) validatePhaseEnded(ctx context.Context, row record.OutboxRow, payload record.PhaseEnded) (keptRoleMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, errors.New("phase-ended executor has no Envoy publisher")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	return r.keptRoleMessageDrop(ctx, row, token, phaseEndedMessage(row, payload),
		"outbox phase-ended message finished undelivered: no live session holds the role")
}

// validateHookPrompt ends a hook prompt as phaseEnded's validator ends its row, but refuses it
// rather than dropping it: the end is the error (*keptRoleMessageUndelivered), a failure no retry
// repairs (hookPromptUndelivered), so settle finishes the row refused and finishRefused writes
// the message on the issue that names the prompt (tellHookPromptUndelivered).
func (r *outbox) validateHookPrompt(ctx context.Context, row record.OutboxRow, payload record.HookPrompt) (keptRoleMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, errors.New("hook prompt executor has no Envoy publisher")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	read, ended, err := r.keptRoleMessageOwed(ctx, row, token, hookPromptMessage(row, payload, token))
	if err == nil && ended != nil {
		return read, outboxkit.Verdict{}, ended
	}
	return read, outboxkit.Verdict{}, err
}

// validateCapPrompt ends a task agent's prompt as phaseEnded's validator ends its row, with the
// Info line "outbox cap prompt finished undelivered: no live session holds the role".
func (r *outbox) validateCapPrompt(ctx context.Context, row record.OutboxRow, payload record.CapPrompt) (keptRoleMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return keptRoleMessageRead{}, outboxkit.Verdict{}, errors.New("cap prompt executor has no Envoy publisher")
	}
	return r.keptRoleMessageDrop(ctx, row, payload.Claim, capPromptMessage(row, payload),
		"outbox cap prompt finished undelivered: no live session holds the role")
}

// keptRoleMessageDrop is the validator of a kept role message whose end tells nobody: an ended row
// (keptRoleMessageOwed) is dropped with line, logged at Info with the message's fields and the
// end's why.
func (r *outbox) keptRoleMessageDrop(ctx context.Context, row record.OutboxRow, token claim.Token, m keptRoleMessage, line string) (keptRoleMessageRead, outboxkit.Verdict, error) {
	read, ended, err := r.keptRoleMessageOwed(ctx, row, token, m)
	if err != nil || ended == nil {
		return read, outboxkit.Verdict{}, err
	}
	r.log.Info(line, append(m.fields, "why", ended.why)...)
	return read, outboxkit.Verdict{Drop: ended.why}, nil
}

// updateAskRead is the recipient and either its machine, which publishes and marks a pod update
// ask (supervise.Machine.PublishUpdateAsk), or the running project's release ask hook.
type updateAskRead struct {
	token   claim.Token
	machine *supervise.Machine
	hook    *releaseAskHook
}

// validateUpdateAsk passes an ask of the running project release through without reading a
// claim round. For any other ask it drops a row whose claim no longer records its round: the
// round ended, another replaced it, or this daemon no longer supervises the claim. The executor
// publishes a pod update ask under the machine's lock, where it checks the round again.
func (r *outbox) validateUpdateAsk(ctx context.Context, row record.OutboxRow, payload record.UpdateAsk) (updateAskRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return updateAskRead{}, outboxkit.Verdict{}, errors.New("update ask executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return updateAskRead{}, outboxkit.Verdict{}, errors.New("update ask executor has no claim supervisor")
	}
	token, err := payload.ClaimOf(r.project, row.Issue)
	if err != nil {
		return updateAskRead{}, outboxkit.Verdict{}, fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	if hook := r.release.runningHook(); hook != nil && payload.Round == projectReleaseRound(hook.id) {
		return updateAskRead{token: token, hook: hook}, outboxkit.Verdict{}, nil
	}
	machine, found := r.supervisor.Machine(token)
	view, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return updateAskRead{}, outboxkit.Verdict{}, err
	}
	if current := view.UpdateRound; !found || current != payload.Round {
		r.updateAskLeftRound(row, payload, token, current)
		return updateAskRead{}, outboxkit.Verdict{Drop: "the claim no longer records its round"}, nil
	}
	return updateAskRead{token: token, machine: machine}, outboxkit.Verdict{}, nil
}

// validateMergeQueueRead drops a merge-queue read once its issue has left merging at the row's
// head (mergingAt), an issue the record does not hold among them, and hands the executor the pull
// request that read holds.
func (r *outbox) validateMergeQueueRead(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRead) (*record.PullRequest, outboxkit.Verdict, error) {
	if r.readPullRequest == nil || r.applyMergeability == nil || r.mergeStateWait == nil {
		return nil, outboxkit.Verdict{}, errors.New("merge-queue read executor has no read of a pull request from GitHub")
	}
	_, pr, left, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return nil, outboxkit.Verdict{}, err
	}
	if left != "" {
		r.log.Info("outbox merge-queue read finished: the issue left merging at that head",
			"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "why", left)
		return nil, outboxkit.Verdict{Drop: left}, nil
	}
	return pr, outboxkit.Verdict{}, nil
}

// validateConflictConfirm reads, in one read-only transaction, the issue and the row of the pull
// request the payload names, a row of another issue read as none, and drops the second read once
// it would decide nothing (conflictReadLeft). It hands the executor the pull request it read.
func (r *outbox) validateConflictConfirm(ctx context.Context, row record.OutboxRow, payload record.ConflictConfirm) (*record.PullRequest, outboxkit.Verdict, error) {
	if r.readPullRequest == nil || r.followHead == nil || r.readMergeabilityAnswer == nil || r.applyMergeabilityAnswer == nil || r.mergeStateWait == nil || r.queueMergeStateFollow == nil {
		return nil, outboxkit.Verdict{}, errors.New("conflict confirm executor has no read of a pull request from GitHub")
	}
	var issue *record.Issue
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, row.Issue); err != nil || issue == nil {
			return err
		}
		if pr, err = r.records.PullRequestRowByNumber(ctx, tx, payload.RepoOf(issue.GitHubRepo), payload.Number); err != nil {
			return err
		}
		if pr != nil && pr.Issue != row.Issue {
			pr = nil
		}
		return nil
	}); err != nil {
		return nil, outboxkit.Verdict{}, fmt.Errorf("read the record of %s: %w", row.Issue, err)
	}
	if left := conflictReadLeft(issue, pr, payload); left != "" {
		r.log.Info("outbox conflict confirm finished without a read", "row", row.ID, "issue", row.Issue, "repo", payload.Repo,
			"pullRequest", payload.Number, "head", payload.Head, "why", left)
		return nil, outboxkit.Verdict{Drop: left}, nil
	}
	return pr, outboxkit.Verdict{}, nil
}

// validatePullRequestBranchRead drops a branch read whose issue moved on since the close that
// queued it: the record holds no such issue, holds it at another generation than the row's, or
// names no GitHub repository of it. It hands the executor the issue it read. It is not
// validateGeneration, which fails on an issue the record does not hold and reads no repository.
func (r *outbox) validatePullRequestBranchRead(ctx context.Context, row record.OutboxRow, payload record.PullRequestBranchRead) (record.Issue, outboxkit.Verdict, error) {
	if r.openPullRequestsOn == nil || r.heardSpelling == nil || r.mergeStateWait == nil {
		return record.Issue{}, outboxkit.Verdict{}, errors.New("branch read executor has no read of a branch's open pull requests from GitHub")
	}
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return record.Issue{}, outboxkit.Verdict{}, fmt.Errorf("read the record of %s: %w", row.Issue, err)
	}
	if issue == nil || issue.Generation != payload.Generation || issue.GitHubRepo == "" {
		r.log.Info("outbox branch read finished: the issue moved on since the close of its last open pull request, so nothing is read",
			"row", row.ID, "issue", row.Issue, "closed", fmt.Sprintf("%s#%d", payload.Repo, payload.Number), "generation", payload.Generation)
		return record.Issue{}, outboxkit.Verdict{Drop: "the issue moved on since the close of its last open pull request"}, nil
	}
	return *issue, outboxkit.Verdict{}, nil
}

// validateForwardMergeRead drops a forward-merge read no longer owed: its pull request was closed,
// moved on, superseded or answered, or its issue left merging (workflow.ForwardMergeReadAt).
func (r *outbox) validateForwardMergeRead(ctx context.Context, row record.OutboxRow, payload record.ForwardMergeRead) (struct{}, outboxkit.Verdict, error) {
	var current bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := workflow.ForwardMergeReadAt(ctx, r.records, tx, row.Issue, payload)
		current = pr != nil
		return err
	}); err != nil {
		return struct{}{}, outboxkit.Verdict{}, fmt.Errorf("read the forward-merge observation of %s: %w", row.Issue, err)
	}
	if !current {
		r.log.Info("outbox forward-merge read is no longer owed; the row finishes", "row", row.ID, "issue", row.Issue,
			"pullRequest", payload.Number, "read", payload.ID, "head", payload.Head)
		return struct{}{}, outboxkit.Verdict{Drop: "it is no longer owed"}, nil
	}
	return struct{}{}, outboxkit.Verdict{}, nil
}

// validateClaimRelease reads the holder Dispatch shows (dispatch.Client.IssueRow) and drops every
// release whose claim the row does not take, before the DELETE: a left session's row whose claim
// another holder holds, which judges nothing of that holder and writes nothing; and every row the
// decision table leaves the claim with (judgeClaim), whose reason is written into the issue's
// record in the transaction that read what decided it (recordClaimLeft), with its Warn line for a
// claim Dispatch names no actor for and for a holder the daemon cannot attribute. A claim the
// table finds takeable is handed to the executor with the read, whose DELETE goes out after that
// transaction commits (takeClaim).
func (r *outbox) validateClaimRelease(ctx context.Context, row record.OutboxRow, release record.ClaimRelease) (dispatch.Issue, outboxkit.Verdict, error) {
	if r.dispatch == nil {
		return dispatch.Issue{}, outboxkit.Verdict{}, errors.New("claim release executor has no Dispatch client")
	}
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return dispatch.Issue{}, outboxkit.Verdict{}, fmt.Errorf("read Dispatch issue %s before its claim release: %w", row.Issue, err)
	}
	if release.Session != "" && !issue.ClaimUnread && issue.Claim != nil &&
		(issue.Claim.Kind != "session" || issue.Claim.ID != release.Session) {
		// Another holder than the left session: this row judged nothing of it, so the issue's
		// record keeps whatever a row that did judge it wrote.
		return issue, outboxkit.Verdict{Drop: "another holder than the left session holds the claim"}, nil
	}
	holder := claimHolder(issue)
	// The record, the tree's lifecycle and the claims the holder is judged against are read in
	// one transaction, so they are one state of the record, and the entry that says why the claim
	// stays is written from that state in the same transaction.
	var verdict claimVerdict
	var reason record.ClaimLeftReason
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if verdict, reason, err = r.judgeClaim(ctx, tx, row.Issue, release, issue); err != nil {
			return err
		}
		switch verdict {
		case claimTakeable, claimUnrecorded:
			return nil
		}
		return r.recordClaimLeft(ctx, tx, row.Issue, holder, reason)
	}); err != nil {
		return dispatch.Issue{}, outboxkit.Verdict{}, fmt.Errorf("judge the Dispatch claim of %s against its record: %w", row.Issue, err)
	}
	switch reason {
	case record.ClaimLeftUnread:
		r.log.Warn("outbox claim release left a claim Dispatch names no actor for", "issue", row.Issue, "row", row.ID)
	case record.ClaimLeftUnattributed:
		r.log.Warn("outbox claim release left a claim the daemon cannot attribute to the issue's tree",
			"issue", row.Issue, "holder", holder)
	}
	switch {
	case verdict == claimTakeable:
		return issue, outboxkit.Verdict{}, nil
	case verdict == claimUnrecorded:
		return issue, outboxkit.Verdict{Drop: "the record holds no such issue"}, nil
	case reason == "":
		return issue, outboxkit.Verdict{Drop: "Dispatch shows no claim on the issue"}, nil
	}
	return issue, outboxkit.Verdict{Drop: "the claim stays: " + string(reason)}, nil
}

// designChangesRead is what a design_changes row's validator read in one read-only transaction:
// the tree's root and what its tree owes (record.OwedNews over record.TreeNewsFacts).
type designChangesRead struct {
	root record.Issue
	owed record.TreeNews
}

// validateDesignChanges is the first step of a design_changes row (designChanges): it reads what
// the tree owes, and drops the row where the record no longer holds the root, with its Info line,
// or where the tree owes nothing, with no lock taken.
func (r *outbox) validateDesignChanges(ctx context.Context, row record.OutboxRow, _ record.DesignNewsReconcile) (designChangesRead, outboxkit.Verdict, error) {
	if r.dispatch == nil {
		return designChangesRead{}, outboxkit.Verdict{}, errors.New("design_changes executor has no Dispatch client")
	}
	var root *record.Issue
	var owed record.TreeNews
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if root, err = r.records.Issue(ctx, tx, row.Issue); err != nil || root == nil {
			return err
		}
		facts, err := record.TreeNewsFacts(ctx, r.records, tx, r.gatedSteps, root.Tree)
		owed = record.OwedNews(facts)
		return err
	}); err != nil {
		return designChangesRead{}, outboxkit.Verdict{}, fmt.Errorf("read what the tree of %s owes of its approved design: %w", row.Issue, err)
	}
	if root == nil {
		r.log.Info("outbox design_changes of a tree the record does not hold; finished without acting", "row", row.ID, "issue", row.Issue)
		return designChangesRead{}, outboxkit.Verdict{Drop: "the record does not hold the tree's root"}, nil
	}
	if len(owed.Members) == 0 && !owed.ArchitectOwed() {
		return designChangesRead{}, outboxkit.Verdict{Drop: "the tree owes nothing"}, nil
	}
	return designChangesRead{root: *root, owed: owed}, outboxkit.Verdict{}, nil
}

// closeReadStart carries the issue and when the attempt began, before its first read.
type closeReadStart struct {
	issue record.Issue
	began time.Time
}

// validateCloseRead drops a close read of an unknown issue or one whose checks nothing will use.
func (r *outbox) validateCloseRead(ctx context.Context, row record.OutboxRow, _ record.CloseRead) (closeReadStart, outboxkit.Verdict, error) {
	log := r.log.With("row", row.ID, "issue", row.Issue)
	began := r.now()
	log.Info("outbox close read starts", "attempt", row.Attempts+1)
	if r.dispatch == nil {
		err := errors.New("close read executor has no Dispatch client")
		log.Info(closeReadEnded, "outcome", "no_client", "error", err)
		return closeReadStart{}, outboxkit.Verdict{}, err
	}
	issue, used, err := r.checksReadUsed(ctx, row.Issue)
	if err != nil {
		return closeReadStart{}, outboxkit.Verdict{}, closeReadRecordFailed(log, row, err)
	}
	if issue == nil {
		r.closeReads.ended(row.ID)
		closeReadNoRecord(log)
		return closeReadStart{}, outboxkit.Verdict{Drop: "the record holds no such issue"}, nil
	}
	if !used {
		r.closeReads.ended(row.ID)
		log.Info(closeReadEnded, "outcome", "unused", "phase", issue.Phase, "status", issue.Status, "change", issue.NextChange, "open_checks", 0)
		return closeReadStart{}, outboxkit.Verdict{Drop: "nothing reads its issue's checks now"}, nil
	}
	return closeReadStart{issue: *issue, began: began}, outboxkit.Verdict{}, nil
}
