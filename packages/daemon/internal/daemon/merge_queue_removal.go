package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
// The row is held as an architect's notice is held (notice_exceptions.go, noticeAnswered), not
// ended as the row of a hook prompt nobody holds is (hookPrompt). That row can end because the
// listener keeps its prompt for the role's next holder (publishKeptToRole). Nothing else tells a
// merger of this removal: its pull request waits out of the queue with nobody to enqueue it again
// or send the issue back, and a merger whose pod was released would learn of it only when the
// release's backstop wakes it (backstop_minutes, an hour by default). So the row is delivered as
// deliverHeld delivers a held message: a released merger is woken, and the row waits until the
// session of the merger's current launch holds the role. A copy stored for the session of an
// earlier launch, whose stop has not reached the listener, would tell the merger of the new launch
// nothing.
//
// Each attempt first finishes the row undelivered, with one log line naming why, once the issue
// has left merging at the row's head (mergingAt, the read row's own rule); what follows - a claim
// that failed or retired, the design gate and the news the merger is owed, the wake and the
// publish - is deliverHeld's.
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
		r.log.Info("outbox merge-queue removal finished undelivered: the issue left merging at that head", append(attributes, "why", left)...)
		return nil
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: issue, phase: issue.Phase, token: token, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, pr.Repo), attributes: attributes,
		claimEnded: "outbox merge-queue removal finished undelivered: the merger's claim has failed or retired",
		delivered:  "outbox merge-queue removal delivered to the merger", mergeRules: supervise.MergerRulesApply(claim.RoleMerger, issue.Phase)})
}

// heldMessage is one message a row delivers to a role of its issue and holds until a session of
// that role takes it (deliverHeld): the issue, the message's phase, the role's claim token and
// role, what names the message in the row's waits and errors ("the merge-queue removal of
// LEGION-208"), the text published, the attributes of the row's log lines, and the two lines the
// delivery itself logs: the row's end on a claim that failed or retired, and the delivery. Each
// message is for the session of the role's current launch: it is published only once that launch
// has registered its session, and while the role's claim has no launch yet the row waits for the
// claim's first launch to register its session, whatever the listener would answer. It is
// delivered unless the listener names a session other than the one the claim records
// (deliverHeld). end, where set, is the row's end itself, which deletes the row: end's delivered
// argument says whether the row was delivered, and told is the launch the delivery reached, or
// zero if none is known. A merge-forward ask sets creditUnnamedHolder to credit the launch read
// before a publish whose answer names no holder. A conflict notice leaves it unset so that an
// unconfirmed recipient can still be told. A nil end leaves the row's end to its settle.
// A held message tells no launch below sentLaunch, the launch the row was sent at
// (record.MergeForwardMessage.SentLaunch). The row ends undelivered there and logs toldAlready.
// Zero sets no minimum. mergeRules is whether the message leads the merger to merge or enqueue the
// issue's pull request, so it ends with the merger's rules before one (supervise.MergingTask),
// which its caller sets where supervise.MergerRulesApply holds of the message's role and phase: a
// merge-queue removal, which leads it to enqueue again, and a merge-forward ask or landing to the
// merger in merging, each of which ends with record.MergedHeadApproval. A hold, which tells the
// merger not to merge, and a conflict notice do not set it. reviews is whether role is a review
// role on the issue, which the caller reads once for this attempt (supervise.Deps.RoleCommits;
// mergeForwardMessage composes its text by it), so the delivery reads no role's definition; the
// merger, one of Legion's roles, is none.
type heldMessage struct {
	issue               record.Issue
	phase               phase.Phase
	token               claim.Token
	role                claim.Role
	what                string
	message             string
	attributes          []any
	claimEnded          string
	delivered           string
	end                 func(ctx context.Context, delivered bool, told uint64) error
	creditUnnamedHolder bool
	sentLaunch          uint64
	toldAlready         string
	mergeRules          bool
	reviews             bool
}

// deliverHeld publishes m's message to the Envoy topic of m's role, and to nothing else, and holds
// the row until a session of that role takes it: the delivery a merge-queue removal and a
// merge-forward message share (mergeQueueRemoval, mergeForwardMessage), once each has read what
// ends its row on its own terms. It stops nothing it reaches, as a hook prompt stops nothing. A
// released role is woken (wakeForDelivery), and the row waits on its backoff until the woken
// session holds the role, or, while the wake pacing holds that resume, for its turn, reading the
// claim again at most parkedWakeBound apart (parkedWait), as it waits while the listener answers
// that nobody holds the role (notify.ErrNoHolder) or that its holder is unresponsive
// (notify.ErrHolderUnresponsive). A role with no claim yet, its start still owed, or with a claim
// no launch has reached, is no end either: the row waits for the claim's first launch to register
// its session, whatever the listener would answer, since a publish before it reaches no session of
// the claim and a listener that takes it names no launch told.
//
// The row finishes undelivered, logging m.claimEnded, once the role's claim has failed or
// retired. A review role the issue's plan defines whose issue pod's role-init
// prepares no recorded review commits for it receives nothing there (supervise.Deps.DeliveryWaits).
// One that is not released waits for the pod's replacement. A released one goes through the
// design gate and wake before the row waits for that replacement.
// A released merger is held by the rule that holds its start
// (mergerWaitsForTheDesignGate: the design gate, and the news of the approved design it is owed),
// and a released role of another kind while the root's design gate is closed (designGateClosed):
// such a role is neither woken nor told, and the row waits, since a role the gate holds may not
// know the gate closed, and woken by this message it would work against the gate. A role whose
// session holds it is told at once, gate or none, and m.delivered is logged. A review role — the
// reviewer, or a role of type review the issue's plan defines, as the caller read
// it for the attempt (m.reviews) — is told nothing by a process launched for a head other than the
// one its record holds now: the row waits while its machine starts it again, on its session, for
// the record's head (reviewerAtRecordedHead, supervise's ReviewHeadHolds). A message to a claim
// whose role is the reviewer ends with the rules of a deciding round, naming the head that process
// was launched at (supervise's Claim.ReviewContract), since a reviewer down while the head moved
// can read this message before any task. It is the claim's role that says so, as it is for each
// send of the claim's machine (supervise's Delivery.message), not m.role, which a row an older
// release stored can name apart from the claim it goes to. A message that sets mergeRules
// ends with the merger's rules before a merge or an enqueue (supervise.MergingTask), as its task of
// merging does, since a repository role file in `mode: replace` takes the place of the merger's
// own text. The three other answers of the confirmed publish route keep the ordinary retry, as they
// do for a hook prompt: a holder that did not confirm in time (notify.ErrNotDelivered), one that
// does not advertise the delivery mode (notify.ErrRefusedByHolder), and a forward the listener's
// own NATS grant denies (notify.ErrPublishDenied).
//
// Each message is for the session of the role's current launch, and the listener's word is the one
// evidence of who took it: its 200 names the session it stored the message for
// (notify.Publisher.Publish). A launch still coming up (supervise.Unregistered) can resume the
// session the claim records or start a fresh one in the same launch (supervise's startFresh), and
// the listener can still name the session of an earlier launch whose clean stop has not landed,
// so the message waits while the launch has not registered its session, and once it has, it is
// delivered unless the listener names a session other than the one the claim records, as the
// daemon's forget reads the listener's holder (supervise's mayForget). A copy stored for
// another session tells this launch nothing: the row waits, and its next attempt that composes the
// same text goes under the same key, so it is answered from the listener's record while that
// session still holds the role, and forwarded to this launch's session once it claims the role
// (the listener's settledBeforeForward). Without an added contract, the message uses the
// timestamped wire key of the row: a previous daemon may have published it but lost the finish.
// An added contract uses heldKey. If that key changes after the first publish was kept, the old
// row is settled without publishing it again, and a fresh row takes the current contract. A lost
// reply may mean the old contract reached the reviewer once; the new message names the current head.
//
// Where m has an end, the row ends undelivered at a claim that failed or retired, or delivered
// after the publish. The delivery credits the launch read before the publish if the listener
// named that launch's session, or if it named no holder and m.creditUnnamedHolder is set.
// A failed end leaves the row to retry, including the publish if the row was delivered.
// A row tells no launch below the one it was sent at. It ends undelivered instead (endUndelivered).
func (r *outbox) deliverHeld(ctx context.Context, row record.OutboxRow, m heldMessage) error {
	held, err := r.heldClaim(ctx, nil, m.token)
	if err != nil {
		return err
	}
	if supervise.FailedOrRetired(held.State) {
		if err := r.endUndelivered(ctx, row, m.end); err != nil {
			return err
		}
		r.log.Info(m.claimEnded, append(m.attributes, "state", held.State)...)
		r.releaseReviewHold(row.Issue, m.token, row.ID)
		return nil
	}
	var reviewWait error
	if r.supervisor != nil && r.supervisor.deps.DeliveryWaits != nil {
		reviewWait = r.supervisor.deps.DeliveryWaits(held.Claim, m.reviews, outboxHoldSource(row.ID))
		if reviewWait != nil && !held.Released() {
			return reviewWait
		}
	}
	// A role the project release stopped is not woken by this row (wakeForDelivery): the boot's
	// start brings it back, which the outbox holds behind the design gate itself for a merger
	// (mergerWaitsForTheDesignGate), and once that start's session holds the role it is told as
	// every role whose session holds it is, gate or none. So the gate is read here for a released
	// role alone.
	if held.Released() {
		if m.role == claim.RoleMerger {
			if err := r.mergerWaitsForTheDesignGate(ctx, m.issue, m.role); err != nil {
				return err
			}
		} else if closed, err := r.designGateClosed(ctx, m.issue); err != nil {
			return err
		} else if closed {
			return wait.Errorf("%s waits for the design gate of %s to open before it wakes the released %s", m.what, m.issue.Tree, m.role)
		}
	}
	// This runs before the publish, which would otherwise answer ErrNoHolder for the released
	// role on every attempt and wait for a session nothing brings back. A launch the wake pacing
	// holds is waited for inside wakeForDelivery until it runs, the claim read again at its turn
	// or parkedWakeBound on, whichever comes first (parkedWait).
	// A released review role still needs this wake: its launch can record the pod that must be
	// replaced. The pod wait blocks publication even if the wake has nothing to do.
	if err := r.wakeForDelivery(ctx, m.token, m.what, row.HeldByPause); err != nil {
		if reviewWait != nil && errors.Is(err, runtime.ErrAwaitingPodRound) {
			return reviewWait
		}
		return err
	}
	if reviewWait != nil {
		return reviewWait
	}
	launch, err := r.heldClaim(ctx, nil, m.token)
	if err != nil {
		return err
	}
	if launch.Generation == 0 {
		return wait.Errorf("%s waits for its %s's claim's first launch to register its session: no launch of that claim holds the role yet",
			m.what, m.role)
	}
	if supervise.Unregistered(launch.State) {
		return wait.Errorf("%s waits for its %s's launch %d, which is %s, to register its session: a publish now would reach an earlier launch's session or none",
			m.what, m.role, launch.Generation, launch.State)
	}
	if launch.Generation < m.sentLaunch {
		if err := r.endUndelivered(ctx, row, m.end); err != nil {
			return err
		}
		r.log.Info(m.toldAlready, append(m.attributes, "launch", launch.Generation, "sentLaunch", m.sentLaunch)...)
		return nil
	}
	message := m.message
	if m.reviews {
		if err := r.reviewerAtRecordedHead(ctx, m); err != nil {
			return err
		}
	}
	if contracted := r.supervisedClaim(m.token); contracted.Role == claim.RoleReviewer {
		message += contracted.ReviewContract(r.commentReviews())
	}
	if m.mergeRules {
		message = supervise.MergingTask(message, m.issue.Key, r.commentReviews())
	}
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	if message != m.message {
		key = heldKey(key, message)
	}
	if first := row.FirstPublish; first != nil && first.DedupeKey != key {
		return r.replaceHeldPublication(ctx, row, m.token)
	}
	holder, published := r.publishTo(ctx, row, notify.RoleTopicPrefix+string(m.token), message, message, key, m.role)
	switch {
	case published == nil && holder != "" && launch.Session != "" && !launch.HoldsSession(holder):
		return wait.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d: it waits for that session to hold the role",
			m.what, holder, launch.Session, m.role, launch.Generation)
	case published == nil:
		r.log.Info(m.delivered, m.attributes...)
		if m.end != nil {
			var told uint64
			if (holder == "" && m.creditUnnamedHolder) || (holder != "" && launch.HoldsSession(holder)) {
				told = launch.Generation
			}
			return m.end(ctx, true, told)
		}
		return nil
	case errors.Is(published, notify.ErrNoHolder):
		return wait.Errorf("%s waits for a session to hold its %s's role: %w", m.what, m.role, published)
	case errors.Is(published, notify.ErrHolderUnresponsive):
		return wait.Errorf("%s waits for its %s, whose session the listener reports %s: %w", m.what, m.role, notify.StateUnresponsive, published)
	}
	return fmt.Errorf("publish %s to its %s: %w", m.what, m.role, published)
}

// errHeldPublicationReplaced tells settle that the leased row and its successor committed together.
var errHeldPublicationReplaced = errors.New("the held message's changed contract was queued as a new publication")

func (r *outbox) replaceHeldPublication(ctx context.Context, row record.OutboxRow, token claim.Token) error {
	var successor int64
	if err := store.TransactScoped(ctx, r.pool, "replace a held message publication", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		var err error
		successor, err = r.records.EnqueueID(ctx, tx, record.OutboxRow{
			Kind: row.Kind, Issue: row.Issue, Payload: row.Payload, NextAt: r.nowFor(row.Kind),
		})
		return err
	}); err != nil {
		return fmt.Errorf("replace held publication of outbox row %d: %w", row.ID, err)
	}
	r.releaseReviewHold(row.Issue, token, row.ID)
	r.log.Info("outbox held publication replaced without sending the old text again", "row", row.ID, "successor", successor, "issue", row.Issue)
	return errHeldPublicationReplaced
}

// reviewerAtRecordedHead is nil once the review role m is for works at the head its record holds
// now, and otherwise the wait deliverHeld returns: while the machine raises the relaunch at that
// head, while it is deciding something else (supervise.ErrMachineBusy), or while the record does
// not answer. A review role with no machine here holds nothing back: the publish that follows
// waits for its holder.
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

// heldKey distinguishes a held message with an added contract from the base notice and from a
// retry whose contract changed. It appends the first 12 hexadecimal characters of the SHA-256
// of the composed message to the row's wire publish key.
func heldKey(key, message string) string {
	sum := sha256.Sum256([]byte(message))
	return key + ":" + hex.EncodeToString(sum[:6])
}

// endUndelivered is the end of row, a held message's, undelivered: the test's hook between the read
// that ends it and the end (beforeUndeliveredEnd), then end, where the message has one (a
// merge-forward ask's, endMergeForwardAsk), as undelivered to no launch. Every way a held message
// ends undelivered takes it: the workflow's rule of a merge-forward message (mergeForwardMessage),
// a claim that failed or retired, and a launch below the one the row was sent at (deliverHeld).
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
// the issue, the pull request the record holds for it, and why the workflow no longer works the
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
