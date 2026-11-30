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
// reason as no removal, and the issue closes on the merge's own event (plan D12 of
// dispatch://INFRA-3274, which adds no second read for it).
//
// Each attempt first reads the issue, its tree's root and its pull request record, and finishes
// the row without reading GitHub once the issue has left merging at the row's head (mergingAt,
// workflow.MergingAt): nobody would be told of what the read says. Otherwise it reads the pull
// request once, bounded by issueRead as the per-issue read bounds its own, and logs one line for
// that read with what it came to. The row's context has no deadline, and a running row renews its
// lease, so a read GitHub never answered would hold the issue's role-message lane without end; a
// read that runs out of issueRead is a failed read. A merged answer applies the merge as the
// webhook's merge would, at the head GitHub answers for (intake.PullRequestMerged, which closes the
// issue, and changes nothing when the merge is already recorded), and nothing is sent to the
// merger. A failed read is read again after the runtime's wait (workflowRuntime.mergeStateWait),
// or after GitHub's Retry-After when that is longer (readAgainAfter), as the merge-state ladder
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
	_, pr, left, err := r.mergingAt(ctx, row.Issue, payload.Number, payload.Head)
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
			intake.PullRequestMerged{Repo: pr.Repo, Number: payload.Number, MergeSHA: pull.MergeCommitSHA, HeadSHA: pull.Head.SHA}, r.handlers...); err != nil {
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
		intake.MergeQueueReadDone{Issue: row.Issue, Number: payload.Number, Head: payload.Head, Unread: failed != nil}, r.handlers...); err != nil {
		return fmt.Errorf("apply the merge-queue read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
	}
	return nil
}

// mergeQueueRemoval publishes the message of a merge-queue removal row (record.MergeQueueRemoval)
// to the Envoy topic of the issue's merger, and to nothing else: the pull request left the merge
// queue at the row's head, GitHub did not report it merged, and the event names no reason, so the
// merger reads the reason on GitHub and acts on it (step 5 of its role prompt). It stops nothing
// it reaches, as a hook prompt stops nothing.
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
	token, err := r.workerToken(ctx, row.Issue, claim.RoleMerger, "")
	if err != nil {
		return err
	}
	issue, pr, left, err := r.mergingAt(ctx, row.Issue, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "unread", payload.Unread}
	if left != "" {
		r.log.Info("outbox merge-queue removal finished undelivered: the issue left merging at that head", append(attributes, "why", left)...)
		return nil
	}
	delivered, err := r.deliverHeld(ctx, row, heldMessage{issue: issue, token: token, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, pr.Repo), attributes: attributes,
		delivered: "outbox merge-queue removal delivered to the merger"})
	if err == nil && delivered.ended != "" {
		r.log.Info("outbox merge-queue removal finished undelivered: the merger's claim has failed or retired", append(attributes, "state", delivered.ended)...)
	}
	return err
}

// heldMessage is one message a row delivers to a claim of its issue and holds until a session of
// that claim takes it (deliverHeld): the issue, the token of the claim the message reaches, the
// role the message names (a merge-forward message to the owner reaches the owner's claim, whatever
// role it names), what names the message in the row's waits and errors ("the merge-queue removal
// of LEGION-208"), the text published, the attributes of the row's log lines, and the line the
// delivery logs. Each message is for the session of the claim's current launch: it is published
// only once that launch has registered its session, and while the claim has no launch yet the row
// waits for the claim's first launch to register its session, whatever the listener would answer.
// It is delivered unless the listener names a session other than the one the claim records
// (deliverHeld). holds, where it is set, is what the message waits for once the claim's session
// runs and before it is published, even while that session holds the role: the owner's slot
// holding the App of the role the message asks an act as (mergeForwardMessage's ownerSlotActs).
// It answers nil once the message may be published, and a wait or an error that the row answers.
type heldMessage struct {
	issue      record.Issue
	token      claim.Token
	role       claim.Role
	what       string
	message    string
	attributes []any
	delivered  string
	holds      func(ctx context.Context) error
}

// heldDelivery is what deliverHeld did with a held message where it answered no wait and no error:
// ended is the state of the role's claim where that claim has failed or retired and nothing was
// published, "" where the message was published. Of a published message, told is the role's claim
// as it was read before the publish, and recipient the session the listener says it stored the
// message for ("" where it names none: whom the message reached, which a message to the owner
// records via ownerToldMark). What a claim's end or a row's end does to the row is its caller's to
// decide.
type heldDelivery struct {
	ended     supervise.ClaimState
	told      supervise.Claim
	recipient string
}

// launch is the launch whose session the listener stored a published message for: told's, where
// the listener named told's session, and 0 where it named no holder or the message was not
// published, by the rule ownerToldMark reads whom a message reached by.
func (d heldDelivery) launch() uint64 {
	if d.recipient != "" && d.told.HoldsSession(d.recipient) {
		return d.told.Generation
	}
	return 0
}

// deliverHeld publishes m's message to the Envoy topic of m's claim (m.token), and to nothing
// else, and holds the row until a session of that claim takes it: the delivery a merge-queue
// removal, a merge holds change and a merge-forward message share (mergeQueueRemoval,
// mergeHoldsChanged, mergeForwardMessage), once each has read what ends its row on its own terms.
// It stops nothing it reaches, as a hook prompt stops nothing. A released role is woken
// (wakeForDelivery), and the row waits on its backoff until the woken session holds the role, or,
// while the wake pacing holds that resume, for its turn, reading the claim again at most
// parkedWakeBound apart (parkedWait), as it waits while the listener answers that nobody holds the
// role (notify.ErrNoHolder) or that its holder is unresponsive (notify.ErrHolderUnresponsive). A
// role with no claim yet, its start still owed, or with a claim no launch has reached, is no end
// either: the row waits for the claim's first launch to register its session, whatever the
// listener would answer, since a publish before it reaches no session of the claim and a listener
// that takes it names no launch told.
//
// It reads, in this order, what ends or holds the row. A role's claim that has failed or retired
// is reported to the caller (heldDelivery.ended), with nothing published, and the caller decides
// whether its row waits for the claim's next start or ends. A released merger is held by the rule
// that holds its start (mergerWaitsForTheDesignGate: the design gate, and the news of the approved
// design it is owed), and a released role of another kind while the root's design gate is closed
// (designGateClosed): such a role is neither woken nor told, and the row waits, since a role the
// gate holds may not know the gate closed, and woken by this message it would work against the
// gate. A role whose session holds it is told, gate or none, once m.holds, where it is set,
// answers nil: until then the row waits, though the session holds the role. Once the message is
// published, m.delivered is logged; the publish answers the session the listener stored it for
// (publishTo), which it reports beside the claim read before the publish. The three other answers
// of the confirmed publish route keep the ordinary retry, as they do for a hook prompt: a holder
// that did not confirm in time (notify.ErrNotDelivered), one that does not advertise the delivery
// mode (notify.ErrRefusedByHolder), and a forward the listener's own NATS grant denies
// (notify.ErrPublishDenied).
//
// Each message is for the session of the claim's current launch, and the listener's word is the one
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
// settledBeforeForward).
func (r *outbox) deliverHeld(ctx context.Context, row record.OutboxRow, m heldMessage) (heldDelivery, error) {
	held := r.supervisedClaim(m.token)
	if supervise.FailedOrRetired(held.State) {
		return heldDelivery{ended: held.State}, nil
	}
	if held.Released() {
		if m.role == claim.RoleMerger {
			if err := r.mergerWaitsForTheDesignGate(ctx, m.issue, m.role); err != nil {
				return heldDelivery{}, err
			}
		} else if closed, err := r.designGateClosed(ctx, m.issue); err != nil {
			return heldDelivery{}, err
		} else if closed {
			return heldDelivery{}, wait.Errorf("%s waits for the design gate of %s to open before it wakes the released %s", m.what, m.issue.Tree, m.role)
		}
	}
	// This runs before the publish, which would otherwise answer ErrNoHolder for the released
	// role on every attempt and wait for a session nothing brings back. A launch the wake pacing
	// holds is waited for until it runs, the claim read again at its turn or parkedWakeBound on,
	// whichever comes first (parkedWait).
	if waits, turn, err := r.wakeForDelivery(ctx, m.token, m.what, row.HeldByPause); err != nil {
		return heldDelivery{}, err
	} else if !turn.IsZero() {
		return heldDelivery{}, r.parkedWait(turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
			m.what, m.role, turn.UTC().Format(time.RFC3339)))
	} else if waits {
		return heldDelivery{}, wait.Errorf("%s waits for its %s's released pod to come back", m.what, m.role)
	}
	launch := r.supervisedClaim(m.token)
	if launch.Generation == 0 {
		return heldDelivery{}, wait.Errorf("%s waits for its %s's claim's first launch to register its session: no launch of that claim holds the role yet",
			m.what, m.role)
	}
	if supervise.Unregistered(launch.State) {
		return heldDelivery{}, wait.Errorf("%s waits for its %s's launch %d, which is %s, to register its session: a publish now would reach an earlier launch's session or none",
			m.what, m.role, launch.Generation, launch.State)
	}
	// The slot is written and asked only once the session runs: a released claim's pod has no slot
	// to write, and its launch writes the App the runtime judges then.
	if m.holds != nil {
		if err := m.holds(ctx); err != nil {
			return heldDelivery{}, err
		}
	}
	holder, published := r.publishTo(ctx, notify.RoleTopicPrefix+string(m.token), m.message, m.message, record.OutboxKey(row.ID))
	switch {
	case published == nil && holder != "" && launch.Session != "" && !launch.HoldsSession(holder):
		return heldDelivery{}, wait.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d: it waits for that session to hold the role",
			m.what, holder, launch.Session, m.role, launch.Generation)
	case published == nil:
		r.log.Info(m.delivered, m.attributes...)
		return heldDelivery{told: launch.Claim, recipient: holder}, nil
	case errors.Is(published, notify.ErrNoHolder):
		return heldDelivery{}, wait.Errorf("%s waits for a session to hold its %s's role: %w", m.what, m.role, published)
	case errors.Is(published, notify.ErrHolderUnresponsive):
		return heldDelivery{}, wait.Errorf("%s waits for its %s, whose session the listener reports %s: %w", m.what, m.role, notify.StateUnresponsive, published)
	}
	return heldDelivery{}, fmt.Errorf("publish %s to its %s: %w", m.what, m.role, published)
}

// endUndelivered is the end of row, a merge-forward message's, undelivered: the test's hook
// between the read that ends it and the end (beforeUndeliveredEnd), then end, where the message has
// one (an ask's, endMergeForwardAsk, and a review's whose claim ended, endLostReview), as
// undelivered to no launch, with ended, the state deliverHeld read the claim in where it had failed
// or retired, and "" where the workflow's rule ended the row. Both ways a merge-forward message
// ends undelivered take it: the workflow's rule of the message, and the failed or retired claim of
// an agent other than the issue's owner (mergeForwardMessage); a message to the owner whose claim
// failed or retired waits for that claim's next start instead. The other held messages, a
// merge-queue removal's and a merge holds change's, end on a failed or retired merger with a log
// line alone.
func (r *outbox) endUndelivered(ctx context.Context, row record.OutboxRow, end func(context.Context, bool, uint64, supervise.ClaimState) error,
	ended supervise.ClaimState) error {
	if r.beforeUndeliveredEnd != nil {
		r.beforeUndeliveredEnd(row)
	}
	if end == nil {
		return nil
	}
	return end(ctx, false, 0, ended)
}

// mergingAt reads, in one transaction, what a merge-queue row reads of its issue before it acts:
// the issue, the pull request the record holds for it, and why the workflow no longer works the
// issue's merging phase at head of pull request number, "" while it does (workflow.MergingAt).
// The read row and the delivery row read it at every attempt, as every fence of a row is read just
// before the row acts, and through the read the fact between them judges the issue by (workflow's
// mergeQueueReadDone), so none of the three tells a merger of an issue another of them found gone
// from merging. An issue the record does not hold has left merging too.
func (r *outbox) mergingAt(ctx context.Context, key string, number int, head string) (record.Issue, *record.PullRequest, string, error) {
	var issue *record.Issue
	var pr *record.PullRequest
	var left string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, left, err = workflow.MergingAt(ctx, r.records, tx, key, number, head)
		return err
	}); err != nil {
		return record.Issue{}, nil, "", fmt.Errorf("read the merging phase of %s: %w", key, err)
	}
	if issue == nil {
		return record.Issue{}, nil, "the issue is not recorded", nil
	}
	return *issue, pr, left, nil
}
