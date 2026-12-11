package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// mergeQueueRead runs a merge-queue read (record.MergeQueueRead): the daemon's one read of a pull
// request that GitHub reported leaving the merge queue at the row's head. GitHub's event names no
// reason for the removal, and GitHub's merge queue reports a removal in the same second as the
// merge it makes, so this read is what tells the merge from a removal once GitHub reports the
// merge. A read made before GitHub reports it answers the pull request open, and the merger is
// told of a removal that was the merge: step 5 of its role prompt reads that removal's `merged`
// reason as no removal, and the merge's own event applies the merge (plan D12 of
// dispatch://INFRA-3274, which adds no second read for it).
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
// stands in (workflow's mergeability, dispatch://INFRA-4374 R1, R2) - so recording it here moves
// nothing a removal must not move (dispatch://INFRA-3274/spec R1). It applies no synchronize of
// the head, which is the per-issue read's to apply (followHead).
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
// the event names no reason, so the merger reads the reason on GitHub and acts on it (step 5 of its
// role prompt). It stops nothing it reaches, as a hook prompt stops nothing.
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
	return r.deliverHeld(ctx, row, heldMessage{issue: issue, token: token, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, pr.Repo), attributes: attributes,
		claimEnded: "outbox merge-queue removal finished undelivered: the merger's claim has failed or retired",
		delivered:  "outbox merge-queue removal delivered to the merger"})
}

// heldMessage is one message a row delivers to a role of its issue and holds until a session of
// that role takes it (deliverHeld): the issue, the role's claim token and the role, what names the
// message in the row's waits and errors ("the merge-queue removal of LEGION-208"), the text
// published, the attributes of the row's log lines, and the two lines the delivery itself logs: the
// row's end on a claim that failed or retired, and the delivery. Each message is for the session
// of the role's current launch: it is published only once that launch has registered its session,
// and while the role's claim has no launch yet the row waits for the claim's first launch to
// register its session, whatever the listener would answer. It is delivered unless the listener
// names a session other than the one the claim records (deliverHeld). end, where set, is the row's
// end itself, which deletes the row: end's delivered argument says whether the row was delivered,
// and told is the launch the delivery reached, or zero if none is known. A merge-forward ask
// sets creditUnnamedHolder to credit the launch read before a publish whose answer names no
// holder. A conflict notice leaves it unset so that an unconfirmed recipient can still be told.
// A nil end leaves the row's end to its settle.
// A held message tells no launch below sentLaunch, the launch the row was sent at
// (record.MergeForwardMessage.SentLaunch). The row ends undelivered there and logs toldAlready.
// Zero sets no minimum.
type heldMessage struct {
	issue               record.Issue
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
// retired. A reviewer whose issue pod is below the contract floor receives nothing there
// (supervise.Deps.DeliveryWaits, reviewerPods.waits): the row waits for the pod's update round,
// which ends with the reviewer relaunched in the pod that replaces it, registered and ready there,
// each a change of the reviewer's claim, so the row waits for any change of that claim
// (launchWait, record.WaitForClaim) and the reviewer is told in that pod. A reviewer that is not
// released waits so at once; a released reviewer goes through the
// design gate and the wake first, and then waits so. A released merger is held by the rule that
// holds its start (mergerWaitsForTheDesignGate: the design gate, and the news of the approved
// design it is owed),
// and a released role of another kind while the root's design gate is closed (designGateClosed):
// such a role is neither woken nor told, and the row waits for the gate's opening, or the news
// being recorded, which makes it due at once (record.WaitForGate, record.WaitForNews,
// dispatch://INFRA-4131/spec#b-r-wait-event), since a role the gate holds may not know the gate
// closed, and woken by this message it would work against the gate. A role whose session holds it
// is told at once, gate or none, and m.delivered is logged. A reviewer is told nothing by a
// process launched at another head than the one its record holds now: its clone stands where that
// launch made it, so the row waits while its machine starts it again, on its session, at the
// record's head (reviewerAtRecordedHead, supervise's ReviewHeadHolds), for a change of the
// reviewer's claim (record.WaitForClaim): that relaunch, its registration and its ready are each
// one, and a read of the head that finds the machine's lock held waits for the machine to tell
// that refusal (machineBusyWait). Every other failed publish (publishFailed) keeps the row waiting
// for its role (roleWait) on the capped backoff of a role wait
// (dispatch://INFRA-4131/spec#b-r-capped), as it does for a hook prompt: no session holds the
// role (notify.ErrNoHolder), its holder is unresponsive (notify.ErrHolderUnresponsive), a holder
// did not confirm in time (notify.ErrNotDelivered), one does not advertise the delivery mode
// (notify.ErrRefusedByHolder), a forward the listener's own NATS grant denies
// (notify.ErrPublishDenied), any other refusal or 5xx of the listener's, and a publish that did
// not reach the listener or could not read its answer, which its wait's lines name as the
// listener's last answer. The one exception is a message the listener refuses for itself, a 400
// or a 413 with its own error (notify.ErrMessageRefused): no retry of the same message changes
// that answer, so settle ends the row undelivered at that run, with one line at Error and no wait
// (messageRefused, permanentRefusal, finishRefused), and m.end, a merge-forward ask's, does not
// run: its end would send the same ask again to the launch it reads (workflow.MergeForwardAskEnded).
//
// Each message is for the session of the role's current launch, and the listener's word is the one
// evidence of who took it: its 200 names the session it stored the message for
// (notify.Publisher.Publish). A launch still coming up (supervise.Unregistered) can resume the
// session the claim records or start a fresh one in the same launch (supervise's startFresh), and
// the listener can still name the session of an earlier launch whose clean stop has not landed,
// so the message waits while the launch has not registered its session, and once it has, it is
// delivered unless the listener names a session other than the one the claim records, as the
// daemon's forget reads the listener's holder (supervise's mayForget). A copy stored for
// another session tells this launch nothing: the row waits, and its next attempt under the same
// key is answered from the listener's record while that session still holds the role, and
// forwarded to this launch's session once it claims the role (the listener's
// settledBeforeForward). It waits as a publish refused because no session holds the role waits,
// its answer being the listener's word that it stored the message for that other session
// (storedForAnotherSession, which reads as notify.ErrNoHolder): while the claim said it is ready
// and has started no turn since, until the claim's first turn start or roleNameBound after its
// ready, whichever comes first (roleWaiting.awaitsName), and from that run on on the capped
// backoff from its first step, for the claim's next ready alone (record.WaitForReady), so no later
// turn start makes it due again or restarts its step (the architect's rule,
// dispatch://INFRA-4131/comment/fe3ac339-1061-4f33-bbbc-9287b6db62c5).
//
// Where m has an end, the row ends undelivered at a claim that failed or retired, or delivered
// after the publish. The delivery credits the launch read before the publish if the listener
// named that launch's session, or if it named no holder and m.creditUnnamedHolder is set.
// A failed end leaves the row to retry, including the publish if the row was delivered.
// A row tells no launch below the one it was sent at. It ends undelivered instead (endUndelivered).
func (r *outbox) deliverHeld(ctx context.Context, row record.OutboxRow, m heldMessage) error {
	// claimEnded ends the row undelivered for a claim that failed or retired, in state, read here
	// or by the gate just before the publish, and logs m.claimEnded once that end is made.
	claimEnded := func(state supervise.ClaimState) error {
		if err := r.endUndelivered(ctx, row, m.end); err != nil {
			return err
		}
		r.log.Info(m.claimEnded, append(m.attributes, "state", state)...)
		return nil
	}
	held := r.supervisedClaim(m.token)
	if supervise.FailedOrRetired(held.State) {
		return claimEnded(held.State)
	}
	var reviewerWait error
	if m.role == claim.RoleReviewer && r.supervisor != nil && r.supervisor.deps.DeliveryWaits != nil {
		if err := r.supervisor.deps.DeliveryWaits(held.Claim); err != nil {
			reviewerWait = launchWait(m.token, err)
		}
		if reviewerWait != nil && !held.Released() {
			return reviewerWait
		}
	}
	if held.Released() {
		if m.role == claim.RoleMerger {
			if err := r.mergerWaitsForTheDesignGate(ctx, m.issue, m.role); err != nil {
				return err
			}
		} else if closed, err := r.designGateClosed(ctx, m.issue); err != nil {
			return err
		} else if closed {
			return eventWait(record.WaitForGate(m.issue.Tree),
				wait.Errorf("%s waits for the design gate of %s to open before it wakes the released %s", m.what, m.issue.Tree, m.role))
		}
	}
	// This runs before the publish, which would otherwise answer ErrNoHolder for the released
	// role on every attempt and wait for a session nothing brings back. A launch the wake pacing
	// holds is waited for until it runs, the claim read again at its turn or parkedWakeBound on,
	// whichever comes first (parkedWait). Either wait, for the launch this row's wake asked or for
	// the one the pacing holds, is one for any change of the role's claim (launchWait), so that
	// launch and its ready make the row due at once. A released reviewer still needs this wake: its
	// launch can record the pod that must be replaced. The floor wait blocks publication even if the
	// wake has nothing to do.
	if waits, turn, err := r.wakeForDelivery(ctx, m.token, m.what, row.HeldByPause); err != nil {
		if reviewerWait != nil && errors.Is(err, runtime.ErrAwaitingPodRound) {
			return reviewerWait
		}
		return err
	} else if !turn.IsZero() {
		return launchWait(m.token, r.parkedWait(turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
			m.what, m.role, turn.UTC().Format(time.RFC3339))))
	} else if waits {
		return launchWait(m.token, wait.Errorf("%s waits for its %s's released pod to come back", m.what, m.role))
	}
	if reviewerWait != nil {
		return reviewerWait
	}
	topic := notify.RoleTopicPrefix + string(m.token)
	gate := r.roleWaitGate(row, topic)
	if gate.ended != "" {
		return claimEnded(gate.view.State)
	}
	if gate.wait != nil {
		return gate.wait
	}
	launch := gate.view
	if launch.Generation < m.sentLaunch {
		if err := r.endUndelivered(ctx, row, m.end); err != nil {
			return err
		}
		r.log.Info(m.toldAlready, append(m.attributes, "launch", launch.Generation, "sentLaunch", m.sentLaunch)...)
		return nil
	}
	if m.role == claim.RoleReviewer {
		if err := r.reviewerAtRecordedHead(ctx, m); err != nil {
			return err
		}
	}
	holder, published := r.publishTo(ctx, topic, m.message, m.message, record.OutboxKey(row.ID))
	switch {
	case published == nil && holder != "" && launch.Session != "" && !launch.HoldsSession(holder):
		return r.roleWait(topic, launch, storedForAnotherSession{holder: holder, session: launch.Session},
			wait.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d: it waits for that session to hold the role",
				m.what, holder, launch.Session, m.role, launch.Generation))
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
		return r.roleWait(topic, launch, published, wait.Errorf("%s waits for a session to hold its %s's role: %w", m.what, m.role, published))
	case errors.Is(published, notify.ErrHolderUnresponsive):
		return r.roleWait(topic, launch, published, wait.Errorf("%s waits for its %s, whose session the listener reports %s: %w",
			m.what, m.role, notify.StateUnresponsive, published))
	}
	return r.roleWait(topic, launch, published, wait.Errorf("%s waits for its %s to take it: %w", m.what, m.role, published))
}

// storedForAnotherSession is the listener's 200 to a held message's publish (deliverHeld) naming
// holder, a session other than session, the one the role's claim records: the listener stored the
// message for the session that holds the role there, such as an earlier launch's whose stop has
// not landed, so the claim's session does not hold its role's name yet. It is that publish's answer
// in its role wait (roleWait, roleWaiting.answer), which marks the publish as the launch's one
// where the launch is one that is published to once (markPublished), and it reads as
// notify.ErrNoHolder, since no session of the claim holds the role: a row the claim said it is
// ready for waits for its session to take the role's name as a refused publish does
// (roleWaiting.awaitsName, failedReady).
type storedForAnotherSession struct{ holder, session string }

func (e storedForAnotherSession) Error() string {
	return fmt.Sprintf("the listener stored it for session %s, which holds the role, and not for %s, the claim's session", e.holder, e.session)
}

// Is reads the answer as notify.ErrNoHolder: no session of the claim holds the role.
func (e storedForAnotherSession) Is(target error) bool { return target == notify.ErrNoHolder }

// reviewerAtRecordedHead is nil once the reviewer m is for works at the head its record holds now,
// and otherwise the wait deliverHeld returns: while the machine raises the relaunch at that head,
// while it is deciding something else (supervise.ErrMachineBusy), or while the record does not
// answer. A reviewer with no machine here holds nothing back: the publish that follows waits for
// its holder.
//
// Each of its two waits is one for any change of the reviewer's claim (record.WaitForClaim,
// dispatch://INFRA-4131/spec#b-r-wait-event). The relaunch at the record's head is a launch of the
// claim, and its registration and its ready change the claim again, each told to the daemon's
// claim-change hook (supervise.Deps.ClaimChanged) at the end of its decision (launchWait). A lock
// the machine refused is told to the same hook by the next section of the machine to end in unlock
// (machineBusyWait). So the row runs at each of them, and between them on the capped backoff of a
// wait.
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
		return machineBusyWait(m.token, wait.Errorf("%s waits for its reviewer's machine, which is deciding something else", m.what))
	case err != nil:
		return fmt.Errorf("read which head %s's reviewer works at: %w", m.what, err)
	case !holds:
		return launchWait(m.token, wait.Errorf("%s waits for its reviewer to be started again at the head its record holds, so its clone stands there", m.what))
	}
	return nil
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
