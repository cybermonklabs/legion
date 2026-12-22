package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The validators of the board lane's kinds, status aside, and of the kinds whose message is held
// for its role (deliverHeld). Each drop writes the line its check always wrote, and does what the
// executor's own end did after that check: a held message's drop on its role's claim ends the row
// as the delivery's end does (heldClaim), and a conflict notice or a merge-forward message the
// workflow no longer owes ends its row's review hold (releaseReviewHold).

// validateMessage drops a message an earlier attempt of its row posted: Dispatch holds the row's
// marker in a message of the issue (messagePosted). Its executor posts (postMessage).
func (r *outbox) validateMessage(ctx context.Context, row record.OutboxRow, _ record.MessagePost) (struct{}, outboxkit.Verdict, error) {
	posted, err := r.messagePosted(ctx, row)
	if err != nil || !posted {
		return struct{}{}, outboxkit.Verdict{}, err
	}
	return struct{}{}, outboxkit.Verdict{Drop: "Dispatch holds its marker: an earlier attempt posted it"}, nil
}

// validateCloseWait drops a close-wait.md row of an issue the record no longer holds, or whose row
// stores no wait to write, with the line closeWaitNoneStored. The issue it read is what its
// executor writes (closeWaitPublish): the stored wait it renders, and the withdrawals and the end
// that version shows once.
func (r *outbox) validateCloseWait(ctx context.Context, row record.OutboxRow, payload record.CloseWaitPublish) (record.Issue, outboxkit.Verdict, error) {
	if r.dispatch == nil {
		return record.Issue{}, outboxkit.Verdict{}, errors.New("close-wait.md executor has no Dispatch client")
	}
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return record.Issue{}, outboxkit.Verdict{}, fmt.Errorf("read the stored wait of %s: %w", row.Issue, err)
	}
	if issue == nil || len(issue.CloseWait) == 0 {
		r.log.Warn(closeWaitNoneStored, "row", row.ID, "issue", row.Issue, "generation", payload.Generation)
		return record.Issue{}, outboxkit.Verdict{Drop: "its issue stores no wait to write"}, nil
	}
	return *issue, outboxkit.Verdict{}, nil
}

// architectStoppedWithTree finishes a notice whose architect stopped with its finished tree
// (stoppedWithTree), the last of validateNotice's checks, and answers whether it did. Nobody will
// hold the role for it, so a person's spec decision the notice carries goes to the controller
// (parkDecision), and so does a notice of the issue pod's disk (tellControllerOfKeptPod), before
// the line it always wrote and the end of the record of its pod no path can read
// (noReaderNoticeEnded). payload is the notice as it is to be published, tree the delivery's one
// read of its tree, and architect the claim it goes to. The drop that follows settles what a
// catch-up told (settleTold).
func (r *outbox) architectStoppedWithTree(ctx context.Context, row record.OutboxRow, payload record.Notice, tree treeSnapshot, architect claim.Token) (bool, error) {
	held, err := r.heldClaim(ctx, nil, architect)
	if err != nil {
		return false, err
	}
	if !stoppedWithTree(tree.root.Lingers(), held) {
		return false, nil
	}
	notice, key := payload.Published(row.ID)
	if err := r.parkDecision(ctx, row.Issue, tree.root.Key, payload, key, row.ID); err != nil {
		return false, err
	}
	if err := r.tellControllerOfKeptPod(ctx, row.Issue, row.ID, notice, key, architect, "it stopped with its finished tree"); err != nil {
		return false, err
	}
	r.log.Info("outbox notice finished undelivered: its architect stopped with its finished tree",
		"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "state", held.State, "stopping", held.Stopping)
	if err := r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect, "not delivered: its architect stopped with its finished tree"); err != nil {
		return false, err
	}
	return true, nil
}

// roleMessageValidation is what a role message's validator read, which its executor acts on (roleMessage):
// for a plain message, the pause of the stop under which the row is owed to its role, 0 for a row
// not owed (heldMessageOwed), and whether a wake bringing the role back owes it the row
// (wokenMessageOwed); for a conflict notice, the held message and its role's claim.
type roleMessageValidation struct {
	stopped  int64
	woken    bool
	conflict heldMessageRead
}

// validateRoleMessage holds a role message to its role before the publish (roleMessage): a
// conflict notice to the workflow's rule and its role's claim (validateConflictNotice), and a
// plain message to the order of its role's messages, to the debts that owe it to a role that is
// away, and to its role's pod: a role whose claim is released, and whom no wake is bringing back,
// ends the row with one line and no wake. An outbox with no publisher reads nothing, since its
// executor fails the row, and one with no supervisor (a test's), or a role no machine of this
// daemon holds, reads no debt and publishes as before.
func (r *outbox) validateRoleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) (roleMessageValidation, outboxkit.Verdict, error) {
	var read roleMessageValidation
	if r.notices == nil {
		return read, outboxkit.Verdict{}, nil
	}
	if payload.Conflict != nil {
		var verdict outboxkit.Verdict
		var err error
		read.conflict, verdict, err = r.validateConflictNotice(ctx, row, payload)
		return read, verdict, err
	}
	if r.supervisor == nil {
		return read, outboxkit.Verdict{}, nil
	}
	// Role messages reach their role in the order they were made: each retries on its own
	// backoff, so a newer one, with fewer attempts, can come due before an older one still owed
	// to the role (heldMessageOwed, wokenMessageOwed), and the role would act on the older list
	// last. A row waits while an older role message of its issue to the same role is in the
	// outbox. It waits on nothing newer, so no two rows wait on each other. The read sits with
	// the debts' reads, which only a daemon that supervises its claims makes.
	var older bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		older, err = r.records.OlderRoleMessageQueued(ctx, tx, row.Issue, payload.Role, row.ID)
		return err
	}); err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if older {
		return read, outboxkit.Verdict{}, routineWaiting{err: wait.Errorf("%s's role message for %s waits for an older role message to the role, which is still in the outbox",
			row.Issue, payload.Role)}
	}
	held, err := r.heldClaim(ctx, nil, claim.Token(payload.Role))
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if read.stopped, err = r.heldMessageOwed(ctx, row, held); err != nil {
		return read, outboxkit.Verdict{}, err
	}
	// A released claim's debt is read before the publish, which would raise a wake the queued
	// start already brings; a launched claim's only once the listener answers that no session
	// holds the role's topic (roleMessage), so a row a live holder takes makes no wake-debt read.
	if read.stopped == 0 && held.Released() {
		if read.woken, err = r.wokenMessageOwed(ctx, held); err != nil {
			return read, outboxkit.Verdict{}, err
		}
	}
	switch {
	case read.stopped != 0 || read.woken:
		if turn, parked := parkedLaunch(held); parked {
			return read, outboxkit.Verdict{}, r.parkedWait(turn, fmt.Sprintf("%s's role message for %s, owed to the role, waits for the role's launch, which the wake pacing holds until %s",
				row.Issue, payload.Role, turn.UTC().Format(time.RFC3339)))
		}
		if read.woken && held.Released() {
			return read, outboxkit.Verdict{}, routineWaiting{err: wait.Errorf("%s's role message for %s waits for the role, which a wake's queued start is bringing back",
				row.Issue, payload.Role)}
		}
	case held.Released():
		r.log.Info("outbox role message finished undelivered: its role's pod is released, and the message is not worth a wake",
			"row", row.ID, "issue", row.Issue, "role", payload.Role)
		return read, outboxkit.Verdict{Drop: "its role's pod is released, and the message is not worth a wake"}, nil
	}
	return read, outboxkit.Verdict{}, nil
}

// validateConflictNotice holds a conflict notice to the workflow's rule and to its role's claim
// before its delivery, which holds it until a session of the role takes it (deliverHeld), because
// the conflict can still require the owner's attention after that role resumes. A notice the
// workflow no longer owes (workflow.ConflictNoticeAt) finishes undelivered without waking the role
// and ends its review hold, and so does one whose role's claim has failed or retired (heldClaim),
// which also ends the notice in the workflow (the held message's end). What it read is the
// delivery's: the issue, the pull request the notice names, whether its role reviews a recorded
// head, and the role's claim.
func (r *outbox) validateConflictNotice(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) (heldMessageRead, outboxkit.Verdict, error) {
	if r.supervisor == nil {
		return heldMessageRead{}, outboxkit.Verdict{}, errors.New("conflict notice executor has no claim supervisor")
	}
	token := claim.Token(payload.Role)
	role, err := r.recipientRole(ctx, token)
	if err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, err
	}
	notice := *payload.Conflict
	var issue *record.Issue
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, err = workflow.ConflictNoticeAt(ctx, r.records, tx, row.Issue, notice, token)
		return err
	}); err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", role, "head", notice.Head}
	if issue == nil {
		r.log.Info("outbox conflict notice finished undelivered: the workflow no longer owes it", attributes...)
		r.releaseReviewHold(row.Issue, token, row.ID)
		return heldMessageRead{}, outboxkit.Verdict{Drop: "the workflow no longer owes it"}, nil
	}
	// Whether the role is a review role on the issue is read once for the attempt, by the daemon's
	// reader (supervise.Deps.RoleCommits) of the claim's role, and the delivery takes that answer
	// (heldMessage.reviews).
	reviews, err := r.supervisor.deps.RoleCommits.ReviewsRecordedHead(ctx, row.Issue, role)
	if err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, fmt.Errorf("the conflict notice for %s: read whether its %s reviews a recorded head: %w", row.Issue, role, err)
	}
	return r.validateHeldMessage(ctx, row, heldMessage{issue: *issue, phase: issue.Phase, token: token, role: role,
		what: "the conflict notice for " + row.Issue, message: record.ConflictNotice(pr), attributes: attributes,
		claimEnded: "outbox conflict notice finished undelivered: the role's claim has failed or retired",
		delivered:  "outbox conflict notice delivered", reviews: reviews,
		end: func(ctx context.Context, delivered bool, told uint64) error {
			return store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := intake.SerializeFacts(ctx, tx); err != nil {
					return err
				}
				if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
					return err
				}
				var current uint64
				held, err := r.heldClaim(ctx, tx, token)
				if err != nil {
					return err
				}
				if !supervise.FailedOrRetired(held.State) {
					current = held.Generation
				}
				return workflow.ConflictNoticeEnded(ctx, r.records, tx, row.Issue, notice, token, delivered, told, current, r.now().UTC())
			})
		},
	})
}

// validateMergeQueueRemoval holds a merge-queue removal to its issue's merging phase at the row's
// head (mergingAt, the read row's own rule) and to its merger's claim (heldClaim): a row of an
// issue that left merging at that head finishes undelivered with one line naming why, and so does
// one whose merger's claim has failed or retired. The merger's claim is read first (workerToken),
// as the row always read it, so a merger that works two claims fails the row rather than drop it.
// What it read is the delivery's (deliverHeld).
func (r *outbox) validateMergeQueueRemoval(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRemoval) (heldMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return heldMessageRead{}, outboxkit.Verdict{}, errors.New("merge-queue removal executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return heldMessageRead{}, outboxkit.Verdict{}, errors.New("merge-queue removal executor has no claim supervisor")
	}
	token, err := r.workerToken(ctx, row.Issue, claim.RoleMerger)
	if err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, err
	}
	issue, pr, left, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "unread", payload.Unread}
	if left != "" {
		r.log.Info("outbox merge-queue removal finished undelivered: the issue left merging at that head", append(attributes, "why", left)...)
		return heldMessageRead{}, outboxkit.Verdict{Drop: "the issue left merging at that head"}, nil
	}
	return r.validateHeldMessage(ctx, row, heldMessage{issue: issue, phase: issue.Phase, token: token, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, pr.Repo), attributes: attributes,
		claimEnded: "outbox merge-queue removal finished undelivered: the merger's claim has failed or retired",
		delivered:  "outbox merge-queue removal delivered to the merger"})
}

// validateMergeForwardMessage holds a merge-forward message to the workflow's rule for these rows
// (workflow.MergeForwardAt), read with its issue, its pull request and whether its tree lingers in
// one transaction, and to its role's claim (heldClaim): a message the workflow no longer delivers
// finishes undelivered with one line naming why and ends its review hold, and so does one whose
// role's claim has failed or retired. An ask's row ends in the transaction of its own that holds
// the fact lock either way (endMergeForwardAsk). What it read is the delivery's (deliverHeld): the
// issue, the message composed with its pull request's repository and its role's review policy, and
// the claim.
func (r *outbox) validateMergeForwardMessage(ctx context.Context, row record.OutboxRow, payload record.MergeForwardMessage) (heldMessageRead, outboxkit.Verdict, error) {
	if r.notices == nil {
		return heldMessageRead{}, outboxkit.Verdict{}, errors.New("merge-forward message executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return heldMessageRead{}, outboxkit.Verdict{}, errors.New("merge-forward message executor has no claim supervisor")
	}
	token, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, fmt.Errorf("the %s of %s: %w", payload.Role, row.Issue, err)
	}
	var issue *record.Issue
	var pr *record.PullRequest
	var left string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, left, err = workflow.MergeForwardAt(ctx, r.records, tx, r.deployment, row.Issue, payload)
		return err
	}); err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, fmt.Errorf("read the issue and the pull request of %s: %w", row.Issue, err)
	}
	if issue == nil {
		left = "the issue is not recorded"
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", payload.Role, "step", payload.Step, "head", payload.Head}
	var end func(context.Context, bool, uint64) error
	ask := payload.Step == record.MergeForwardAsk
	if ask {
		end = func(ctx context.Context, delivered bool, told uint64) error {
			return r.endMergeForwardAsk(ctx, row, payload, token, delivered, told, attributes)
		}
	}
	if left != "" {
		if err := r.endUndelivered(ctx, row, end); err != nil {
			return heldMessageRead{}, outboxkit.Verdict{}, err
		}
		r.log.Info("outbox merge-forward message finished undelivered: the workflow no longer delivers it", append(attributes, "why", left)...)
		r.releaseReviewHold(row.Issue, token, row.ID)
		return heldMessageRead{}, outboxkit.Verdict{Drop: "the workflow no longer delivers it"}, nil
	}
	// A review role — the reviewer, or a role of type review the deployment or the issue's plan
	// defines — is told that its process starts again at the new head, as the machine relaunches it
	// (record.MergeForwardMessage.MessageOf). Whether it is one is read once for the attempt, for the
	// row's issue (supervise.Deps.RoleCommits), and the delivery takes that answer
	// (heldMessage.reviews); a read that fails leaves the row to its next attempt.
	reviews, err := r.supervisor.deps.RoleCommits.ReviewsRecordedHead(ctx, row.Issue, payload.Role)
	if err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, fmt.Errorf("the merge-forward %s of %s: read whether its %s reviews a recorded head: %w", payload.Step, row.Issue, payload.Role, err)
	}
	return r.validateHeldMessage(ctx, row, heldMessage{issue: *issue, phase: payload.Phase, token: token, role: payload.Role,
		what: fmt.Sprintf("the merge-forward %s of %s", payload.Step, row.Issue), message: payload.MessageOf(row.Issue, *pr, reviews),
		attributes: attributes,
		claimEnded: "outbox merge-forward message finished undelivered: the role's claim has failed or retired",
		delivered:  "outbox merge-forward message delivered", end: end, sentLaunch: payload.SentLaunch,
		creditUnnamedHolder: ask, reviews: reviews,
		toldAlready: "outbox merge-forward ask finished undelivered: the launch that holds the role was told it already"})
}

// heldMessageRead is what the validator of a held message's row read for its delivery (deliverHeld):
// the message, and its role's claim as the machine views it.
type heldMessageRead struct {
	message heldMessage
	claim   supervise.ClaimView
}

// validateHeldMessage reads the claim of m's role, the read the delivery acts on (deliverHeld), and finishes
// the row undelivered, logging m.claimEnded, once that claim has failed or retired: the test's hook
// and m's end, where m has one (endUndelivered), then the line, then the end of the row's review
// hold (releaseReviewHold).
func (r *outbox) validateHeldMessage(ctx context.Context, row record.OutboxRow, m heldMessage) (heldMessageRead, outboxkit.Verdict, error) {
	held, err := r.heldClaim(ctx, nil, m.token)
	if err != nil {
		return heldMessageRead{}, outboxkit.Verdict{}, err
	}
	if supervise.FailedOrRetired(held.State) {
		if err := r.endUndelivered(ctx, row, m.end); err != nil {
			return heldMessageRead{}, outboxkit.Verdict{}, err
		}
		r.log.Info(m.claimEnded, append(m.attributes, "state", held.State)...)
		r.releaseReviewHold(row.Issue, m.token, row.ID)
		return heldMessageRead{}, outboxkit.Verdict{Drop: "its role's claim has failed or retired"}, nil
	}
	return heldMessageRead{message: m, claim: held}, outboxkit.Verdict{}, nil
}
