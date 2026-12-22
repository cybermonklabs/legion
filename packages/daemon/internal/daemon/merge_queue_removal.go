package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// mergeQueueRead runs a merge-queue read (record.MergeQueueRead): the daemon's one read of a pull
// request that GitHub reported leaving the merge queue at the row's head, for a reason other than
// its merge or with no reason, from a listener that relays none (workflow's dequeued). GitHub's
// merge queue reports a removal in the same second as the merge it makes, so for a removal with no
// reason this read is what tells the merge from a removal once GitHub reports the merge. A read
// made while GitHub's REST answer still lags the merge answers the pull request open, which only a
// removal that is no `MERGE` one meets here: a `MERGE` removal reports the merge, which workflow's
// dequeued applies with no read. The merger is then told of a removal that was the merge: step 1
// of its role prompt reads the pull request merged and goes on to report the merge, and the
// merge's own event applies it, so no second read is made for it.
//
// Each attempt first reads the issue, its tree's root and its pull request record, and finishes
// the row without reading GitHub once the issue has left merging at the row's head (mergingAt,
// workflow.MergingAt): nobody would be told of what the read says. Otherwise it reads the pull
// request once, bounded by issueRead as the per-issue read bounds its own, and logs one line for
// that read with what it came to. The row's context has no deadline, and a running row renews its
// lease, so a read GitHub never answered would hold the issue's role-message lane without end; a
// read that runs out of issueRead is a failed read. A merged answer applies the merge as the
// webhook's merge would (workflow's merged), at the head and base GitHub answers for, and nothing
// is sent to the merger. A failed read is read again after the runtime's wait
// (workflowRuntime.mergeStateWait), or after GitHub's Retry-After when that is longer
// (readAgainAfter), as the merge-state ladder
// reads a state GitHub has not computed yet, up to mergeStateLadderReads attempts in all. The
// bound is on attempts, and each attempt makes at most one read: the row's tries
// (record.OutboxRow.Attempts) count an attempt that a database error or a failed apply ended too,
// so the log names the attempt and not a count of reads. Any other answer, or the failed read of
// the last attempt, applies intake.MergeQueueReadDone, whose transaction writes the merger's
// message (record.MergeQueueRemoval) while the issue still merges at that head, Unread when no
// read succeeded.
//
// A read that answered and is no merge first applies what it says about merging the head
// (applyMergeability, as every read of the pull request does, the base's rules read with it on a
// conflicting answer), under an event id that names the row and the attempt: mergeability moves no
// phase - a conflicting head is read a second time and merged forward in the phase the issue
// stands in (workflow's mergeability) - so recording it here moves nothing a removal must not
// move. It applies no synchronize of
// the head; the authoritative head-following reads apply that (followHead).
//
// Every fact is applied under an event id that names the row, so a row run again after its finish
// was lost applies none a second time. The read, its apply and the wait are the runtime's, which
// attach gives the outbox: an outbox a test builds by hand has none of them, and the row fails with
// an error that names the missing read rather than reading nothing.
func (r *outbox) mergeQueueRead(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRead) error {
	if r.readPullRequest == nil || r.applyMergeability == nil || r.mergeStateWait == nil {
		return errors.New("merge-queue read executor has no read of a pull request from GitHub")
	}
	_, pr, left, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	if left != "" {
		r.log.Info("outbox merge-queue read finished: the issue left merging at that head",
			"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "why", left)
		return nil
	}
	attempt := row.Attempts + 1
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, failed := r.readPullRequest(bounded, *pr)
	cancel()
	readAt := r.now().UTC()
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "attempt", attempt}
	switch {
	case failed == nil && pull.Merged:
		r.log.Info("outbox merge-queue read: GitHub answered merged; the merge is applied", append(attributes, "mergeCommit", pull.MergeCommitSHA)...)
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-queue-merged:%s:%d", row.Issue, row.ID),
			intake.PullRequestMerged{Repo: pr.Repo, Number: payload.Number, MergeSHA: pull.MergeCommitSHA,
				HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt}, r.handlers...); err != nil {
			return fmt.Errorf("apply the merge of %s's pull request #%d: %w", row.Issue, payload.Number, err)
		}
		return nil
	case failed == nil:
		applied, err := r.applyMergeability(ctx, github, *pr, pull, readAt, fmt.Sprintf("merge-queue-mergeability:%s:%d:%d", row.Issue, row.ID, attempt))
		if err != nil {
			return fmt.Errorf("apply the mergeability of %s's pull request #%d: %w", row.Issue, payload.Number, err)
		}
		r.log.Info("outbox merge-queue read: GitHub answered not merged; the merger is told", append(attributes, "state", pull.State,
			"mergeable", string(applied.Mergeable), "mergeState", string(applied.MergeState))...)
	case attempt < mergeStateLadderReads:
		delay := r.readAgainAfter(failed)
		r.log.Warn("outbox merge-queue read: the read of GitHub failed; it reads again",
			append(attributes, "attempts", mergeStateLadderReads, "wait", delay, "error", failed)...)
		return wait.Until(readAt.Add(delay), fmt.Sprintf("the merge-queue read of %s's pull request #%d reads GitHub again in %s, after the read of attempt %d of %d failed: %v",
			row.Issue, payload.Number, delay, attempt, mergeStateLadderReads, failed))
	default:
		r.log.Error("outbox merge-queue read: the read of the last attempt failed; the merger is told that no read succeeded",
			append(attributes, "attempts", mergeStateLadderReads, "error", failed)...)
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-queue-read:%s:%d", row.Issue, row.ID),
		intake.MergeQueueReadDone{Issue: row.Issue, Repo: pr.Repo, Number: payload.Number, Head: payload.Head, Unread: failed != nil}, r.handlers...); err != nil {
		return fmt.Errorf("apply the merge-queue read of %s's pull request %s#%d: %w", row.Issue, pr.Repo, payload.Number, err)
	}
	return nil
}

// mergeQueueRemoval publishes the message of a merge-queue removal row (record.MergeQueueRemoval)
// to the Envoy topic of the worker on the issue's merger step (workerToken), and to nothing else:
// the pull request left the merge queue at the row's head, GitHub did not report it merged, and
// the row carries no reason for the removal, so the merger reads the reason on GitHub and acts on
// it, as the message says. It stops nothing it reaches, as a hook prompt stops nothing.
//
// Nothing else tells a merger of this removal: its pull request waits out of the queue with nobody
// to enqueue it again or send the issue back. The message waits for the session of the merger's
// current launch: a copy stored for the session of an earlier launch, whose stop has not reached
// the listener, would tell the merger of the new launch nothing.
//
// A merger the design gate holds may not know the gate closed, and woken by this message it could
// enqueue the pull request again against the gate, which holds the merge; a merger woken before
// what changed is recorded could enqueue it again before it reads that change.
func (r *outbox) mergeQueueRemoval(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRemoval) error {
	if r.notices == nil {
		return errors.New("merge-queue removal executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("merge-queue removal executor has no claim supervisor")
	}
	token, err := r.workerToken(ctx, row.Issue, claim.RoleMerger)
	if err != nil {
		return err
	}
	issue, pr, left, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "unread", payload.Unread}
	if left != "" {
		if raised, err := r.noticeRaised(ctx, row.ID); err != nil || !raised {
			if err == nil {
				r.log.Info("outbox merge-queue removal finished undelivered: the issue left merging at that head", append(attributes, "why", left)...)
			}
			return err
		}
	}
	repo := payload.RepoOf(issue.GitHubRepo)
	if pr != nil {
		repo = pr.Repo
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: issue, token: token, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, repo), attributes: attributes,
		delivered: "outbox merge-queue removal delivered to the merger", stale: left})
}

// heldMessage is one message a row delivers to a role of its issue, which the notice core decides
// (deliverHeld): the issue, the message's phase, the role's claim token and role, what names the
// message in the row's waits and errors ("the merge-queue removal of LEGION-208"), the text
// published, the attributes of the row's log lines, and the line the delivery logs. Each message is
// for the session of the role's current launch: it is published only once that launch has
// registered its session. end, where set, is the row's end itself, which deletes the row: end's
// delivered argument says whether a session of the role took the message, and told is the launch
// the delivery reached, or zero if none is known. A merge-forward ask sets creditUnnamedHolder to
// credit the launch read before a publish whose answer names no holder. A conflict notice leaves it
// unset so that an unconfirmed recipient can still be told. A held message is published to no
// launch below sentLaunch, the launch the row was sent at (record.MergeForwardMessage.SentLaunch).
// reviews is whether role is a review role on the issue, which the caller reads once for this
// attempt (supervise.Deps.RoleCommits). stale, where not empty, is why the message's producer's
// rule no longer holds, read after the core raised it: it must not be published again.
type heldMessage struct {
	issue               record.Issue
	token               claim.Token
	role                claim.Role
	what                string
	message             string
	attributes          []any
	delivered           string
	end                 func(ctx context.Context, delivered bool, told uint64) error
	creditUnnamedHolder bool
	sentLaunch          uint64
	reviews             bool
	stale               string
}

// deliverHeld runs m through the notice core (runRoleNotice), the delivery a merge-queue removal, a
// merge-forward message and a conflict notice share once each has read what ends its row before
// the core raises it. The core publishes m's message to the role's topic and asks Envoy to keep it
// for the role's next session, starts a role whose session ended where a start can bring it back,
// and writes the message on its issue with one alert when the role cannot take it (a failed claim
// among them) or no session took it by the core's bound.
//
// What holds a publish (heldMessageHold) and a start (heldStartHold) leaves it owed for the row's
// next attempt. The delivery credits the launch read at the publish if the listener named that
// launch's session, or if it named no holder, kept nothing and m.creditUnnamedHolder is set. m.end
// runs once the core holds the message no more: delivered where a session of the role took it, and
// undelivered where the core wrote it on its issue, which also releases the review hold the row
// took (releaseReviewHold).
func (r *outbox) deliverHeld(ctx context.Context, row record.OutboxRow, m heldMessage) error {
	var publishLaunch supervise.ClaimView
	// Keeping the message can itself request the wake. The publish and the
	// explicit start use one gate reading for this attempt.
	var gateRead bool
	var gateErr error
	startHold := func(ctx context.Context) error {
		if !gateRead {
			gateErr = r.heldStartHold(ctx, m)
			gateRead = true
		}
		return gateErr
	}
	return r.runRoleNotice(ctx, row, roleNotice{token: m.token, role: m.role, what: m.what, message: m.message, fields: m.attributes,
		hold: func(ctx context.Context) error {
			if err := r.heldMessageHold(ctx, row, m, startHold); err != nil {
				return err
			}
			// Envoy can store the frame before the HTTP response reaches us. A relaunch
			// in between can reuse the session, but cannot change which launch took it.
			var err error
			publishLaunch, err = r.heldClaim(ctx, nil, m.token)
			return err
		},
		startHold: startHold,
		acceptedLaunch: func(delivery notify.Delivery) uint64 {
			if delivery.Holder == "" && m.creditUnnamedHolder || delivery.Holder != "" && publishLaunch.HoldsSession(delivery.Holder) {
				return publishLaunch.Generation
			}
			return 0
		},
		ended: func(ctx context.Context, how string, told uint64) error {
			if how != noticeReached {
				r.releaseReviewHold(row.Issue, m.token, row.ID)
				return r.endUndelivered(ctx, row, m.end)
			}
			r.log.Info(m.delivered, m.attributes...)
			if m.end == nil {
				return nil
			}
			return m.end(ctx, true, told)
		},
	})
}

// heldMessageHold is what holds a publish of m to its role's session at an attempt, nil once it may
// go. A message whose producer's rule no longer holds (m.stale) is held for good. A review role the
// deployment or the issue's plan defines whose issue pod's role-init prepares no recorded review
// commits for it receives nothing there (supervise.Deps.DeliveryWaits). A failed claim with a
// replacement queued passes the start's gate and then waits for the new launch to register.
// Otherwise an existing launch must register and be at least the launch named by the row; a queued
// claim that has launched is a session the daemon ended, and its role's topic is published to.
// A review role's registered launch must also work at the recorded head (reviewerAtRecordedHead).
func (r *outbox) heldMessageHold(ctx context.Context, row record.OutboxRow, m heldMessage, startHold func(context.Context) error) error {
	if m.stale != "" {
		return wait.Errorf("%s is no longer owed (%s): it is not published, and is written on its issue at the core's bound", m.what, m.stale)
	}
	held, err := r.heldClaim(ctx, nil, m.token)
	if err != nil {
		return err
	}
	if r.supervisor != nil && r.supervisor.deps.DeliveryWaits != nil {
		if reviewWait := r.supervisor.deps.DeliveryWaits(held.Claim, m.reviews, outboxHoldSource(row.ID)); reviewWait != nil {
			return reviewWait
		}
	}
	// A claim whose session ended (queued, its session kept) is #11652's released claim: a kept
	// copy published to it would start it through Envoy's wake, so its publish waits on what holds
	// its start (heldStartHold), the design gate among it.
	if held.State == supervise.StateQueued && held.Session != "" {
		if err := startHold(ctx); err != nil {
			return err
		}
	}
	if held.State == supervise.StateFailed {
		if err := startHold(ctx); err != nil {
			return err
		}
		return wait.Errorf("%s waits for a new %s launch to register: the previous launch is %s", m.what, m.role, held.State)
	}
	if held.Generation == 0 && held.State == "" {
		return nil
	}
	if held.Generation == 0 {
		return wait.Errorf("%s waits for its %s's claim's first launch to register its session: no launch of that claim holds the role yet",
			m.what, m.role)
	}
	// A queued claim that has launched is a session the daemon ended, which registered: its role's
	// topic is published to, and the listener holds the message for the session's next start.
	if supervise.Unregistered(held.State) && (held.State != supervise.StateQueued || !held.Launched()) {
		return wait.Errorf("%s waits for its %s's launch %d, which is %s, to register its session: a publish now would reach an earlier launch's session or none",
			m.what, m.role, held.Generation, held.State)
	}
	if held.Generation < m.sentLaunch {
		return wait.Errorf("%s was sent at launch %d of its %s, and launch %d holds the role: it is not published to an earlier launch, and is written on its issue at the core's bound",
			m.what, m.sentLaunch, m.role, held.Generation)
	}
	// A relaunched role can still be registered in Envoy under its previous session. A
	// kept publish while that registration stands would store the message for the old
	// session, not for the process that owns the workspace now. An unclaimed role can
	// still take a kept copy for its next holder.
	if held.Generation > 1 && held.Session != "" {
		holder, _, err := r.notices.RoleHolder(ctx, string(m.token))
		if err != nil {
			return fmt.Errorf("read the holder of %s before publishing %s: %w", m.token, m.what, err)
		}
		if holder != "" && !held.HoldsSession(holder) {
			return wait.Errorf("%s waits for the session of launch %d to hold %s; Envoy still names %s",
				m.what, held.Generation, m.token, holder)
		}
	}
	if m.reviews {
		return r.reviewerAtRecordedHead(ctx, m)
	}
	return nil
}

// heldStartHold is what holds the core's start of m's role: a merger is held by the rule that
// holds its start (mergerWaitsForTheDesignGate: the design gate, and the news of the approved design
// it is owed), since a merger the gate holds may not know the gate closed, and started by this
// message it would work against the gate. Any other role whose session ended is held while the
// record shows its tree's design gate closed (designGateClosed): started by this message, it would
// work against the gate too.
func (r *outbox) heldStartHold(ctx context.Context, m heldMessage) error {
	if m.stale != "" {
		return wait.Errorf("%s is no longer owed (%s): its %s is not started for it", m.what, m.stale, m.role)
	}
	if m.role == claim.RoleMerger {
		return r.mergerWaitsForTheDesignGate(ctx, m.issue, m.role)
	}
	closed, err := r.designGateClosed(ctx, m.issue)
	if err != nil {
		return err
	}
	if closed {
		return wait.Errorf("%s waits for the design gate of %s to open before it starts the %s", m.what, m.issue.Tree, m.role)
	}
	return nil
}

// reviewerAtRecordedHead is nil once the review role m is for works at the head its record holds
// now, and otherwise the wait heldMessageHold returns: while the machine raises the relaunch at that
// head, while it is deciding something else (supervise.ErrMachineBusy), or while the record does
// not answer. A review role with no machine here holds nothing back: the publish that follows
// goes to whoever holds the role.
func (r *outbox) reviewerAtRecordedHead(ctx context.Context, m heldMessage) error {
	if r.supervisor == nil {
		return nil
	}
	machine, ok := r.supervisor.Machine(m.token)
	if !ok {
		return nil
	}
	holds, err := machine.ReviewHeadHolds(ctx)
	switch {
	case errors.Is(err, supervise.ErrMachineBusy):
		return wait.Errorf("%s waits for its %s's machine, which is deciding something else", m.what, m.role)
	case err != nil:
		return fmt.Errorf("read which head %s's %s works at: %w", m.what, m.role, err)
	case !holds:
		return wait.Errorf("%s waits for its %s to be started again at the head its record holds, the one head that process can read", m.what, m.role)
	}
	return nil
}

// endUndelivered is the end of row, a held message's, undelivered: the test's hook before the end
// (beforeUndeliveredEnd), then end, where the message has one (a merge-forward ask's,
// endMergeForwardAsk, a conflict notice's), as undelivered to no launch. Every way a held message
// ends undelivered takes it: the workflow's rule of a merge-forward message before the core raised
// it (mergeForwardMessage), and the core's writing it on its issue.
func (r *outbox) endUndelivered(ctx context.Context, row record.OutboxRow, end func(context.Context, bool, uint64) error) error {
	if r.beforeUndeliveredEnd != nil {
		r.beforeUndeliveredEnd(row)
	}
	if end == nil {
		return nil
	}
	return end(ctx, false, 0)
}

// mergingAt reads, in one transaction, what a merge-queue row reads of its issue before it acts:
// the issue (the merge-queue removal's held message names it, heldMessage.issue), the pull request
// the record holds for it, and why the workflow no longer works the
// issue's merging phase at head of pull request number of the repository repoOf names, "" while it
// does (workflow.MergingAt), repoOf being the row's RepoOf (record.MergeQueueRead.RepoOf,
// MergeQueueRemoval.RepoOf), which names the issue's own repository for a row of the release
// before, which names none. The read row and the delivery row read it at every attempt, as every
// fence of a row is read just before the row acts, and through the read the fact between them
// judges the issue by (workflow's mergeQueueReadDone), so none of the three tells a merger of an
// issue another of them found gone
// from merging. An issue the record does not hold has left merging too.
func (r *outbox) mergingAt(ctx context.Context, key string, repoOf func(issueRepo string) string, number int, head string) (record.Issue, *record.PullRequest, string, error) {
	var issue *record.Issue
	var pr *record.PullRequest
	var left string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, left, err = workflow.MergingAt(ctx, r.records, tx, key, repoOf, number, head)
		return err
	}); err != nil {
		return record.Issue{}, nil, "", fmt.Errorf("read the merging phase of %s: %w", key, err)
	}
	if issue == nil {
		return record.Issue{}, nil, "the issue is not recorded", nil
	}
	return *issue, pr, left, nil
}
