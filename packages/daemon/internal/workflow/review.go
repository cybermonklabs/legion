package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// NoRecordedPullRequestLine is the line that names a checks settlement dropped because no pull
// request the daemon records matches its repository and number (checks): a settlement that
// reaches the engine with no record, one the daemon applies with no stream position. A settlement
// a durable consumer delivers for a pull request the daemon does not record is kept for the path
// that records it (intake's kept.go) and is not dropped; one whose pull request no path records
// within the kept facts' bound is deleted, and the deletion pass counts it
// (intake.Consumers.DeleteExpiredKeptFacts).
const NoRecordedPullRequestLine = "workflow: a checks settlement was dropped: no pull request is recorded for it"

// checks applies a CI settlement to the pull request and tells the roles that work the issue what
// it says (tellChecks). It moves nothing: a failed CI check is information the worker holding the
// phase decides on - rerun, wait, or fix - and not the daemon's to read the semantics of
// (dispatch://INFRA-714/spec R1). A failed check that a CI job runs is judged by Dispatch's check
// states instead, and for a task that takes a fix the fix rule starts the fix (fixRule). The
// record as it stood before the settlement is kept for reports of a marked run's new
// observations, with or without a resolved task (reportRuns, reportRunsWithoutTask).
//
// It runs for every settlement fact, after the wake (wakeOnSettlement), and each settlement it
// does not apply is named by one INFO line once the fact commits, since a pull request whose head
// got no CI message otherwise leaves nothing to say whether the daemon dropped its settlement or
// never heard it (dispatch://INFRA-4135 R6): one that no recorded pull request matches
// (NoRecordedPullRequestLine); one that
// stands for no head the record holds (classify.SettlementFor), with the record's head, the head
// its checks stand at and whether a head run is open; and one of the head that the fence takes as
// stale or conflicting (classify.ClassifySettlement), with the generation and snapshot the record
// holds. A redelivery of a settlement already applied is no drop and logs nothing. Each line
// begins with the settlement's identity (intake.SettlementIdentity), by which it is matched to
// the listener's line that published the settlement, and is written once for each identity
// (logDroppedSettlement).
func (e *Engine) checks(ctx context.Context, tx pgx.Tx, fact intake.PullRequestChecks, woken []claim.Token) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		e.logDroppedSettlement(ctx, fact, NoRecordedPullRequestLine)
		return intake.Result{}, nil
	}
	// The listener settles every commit of the pull request, its head or not, and a settlement
	// stands only for the commit it names: it is for the head only when it names the head. While a
	// head run is open the settlement is recorded in it whether it stands or not
	// (classify.ApplyCheckSettlement). A list of commit statuses the decoder could not read costs
	// the settlement nothing else: the fact names no status, and the pull request keeps the
	// statuses it holds for the head, since a settlement's statuses are merged into those per
	// context and a context it leaves out stays as it is kept (classify.ApplySettlement,
	// intake.PullRequestChecks.StatusesUnread).
	candidate := settlementCandidate(fact)
	before := *pr
	settled, applied := classify.ApplyCheckSettlement(*pr, candidate)
	if !applied {
		e.logUnappliedSettlement(ctx, fact, *pr, candidate)
		if pr.Run != nil {
			*pr = settled
			if err := e.store.PutPullRequest(ctx, tx, *pr); err != nil {
				return intake.Result{}, err
			}
		}
		// The write above is one of the three pull-request writes of this package that mark no
		// movement of the issue (record.Issue.MovedAt, the rule in engine_dispatch.go's
		// dispatchIssue), the others being a push onto the base branch, which is no news of the
		// pull request either (base_push.go's basePush, record.Store.SetPullRequestBaseMoved), and
		// the launch a merge forward's ask was last told (merge_forward.go's recordAskEnd), which
		// changes the merge forward alone. It records the fence the daemon read and decides nothing
		// — no run and no outcome changed — so it is the daemon learning what it already knew,
		// which is never a movement. Marking it would refresh a stopped tree's quiet time at every
		// duplicate settlement the listener sends, and a tree that stopped with a settled head
		// would never be found at all. The write is made with the store's own PutPullRequest and
		// not through putPullRequest, though that helper's own test would mark nothing for most
		// writes of this shape: the settlement that pushes an open head run past its bound of
		// steps closes the run and decides nothing, and the helper would read the run's closing
		// as news. internal/admit's TestTheRecordKeepsWhenAnIssueLastMoved drives that write in
		// its case of the listener's settlement that decides nothing, and fails where this write
		// goes through the helper.
		//
		// A settlement that does not stand for the head tells nobody, and GitHub's merge state is
		// read for the head all the same (Apply's askMergeState): a run GitHub counts for the head
		// can settle on a commit the record does not stand at, and the state is the only answer
		// that says so.
		return intake.Result{}, nil
	}
	// The settlement that applies is the other half of that pair, and it is news: the head it
	// settled on, the runs it reports and what each of them concluded are new to the record, and
	// a GitHub event of the issue's pull request is a movement of the issue
	// (dispatch://INFRA-2560 R3). So this write goes through the helper that marks it
	// (putPullRequest) while the duplicate above does not, and a tree whose last news was its CI
	// settling is measured from that settlement rather than from whatever moved the issue before
	// it.
	*pr = settled
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellChecks(ctx, tx, before, pr, woken, fact.StatusesUnread)
}

// settlementCandidate is the settlement fact as the apply step reads it, and the one place it is
// built from the fact: checks applies it, and the wake (wakeOnSettlement) asks the apply step
// whether it applies before it wakes anyone, so the two read one candidate and cannot drift. It is
// the fact as delivered: a list of commit statuses the decoder could not read is no status here,
// whatever the wake's task names in its place.
func settlementCandidate(fact intake.PullRequestChecks) classify.SettlementCandidate {
	return classify.SettlementCandidate{Head: fact.HeadSHA, CheckRuns: fact.CheckRuns, Generation: fact.Generation, Snapshot: fact.Snapshot,
		Failing: fact.Failing, Cancelled: fact.Cancelled, Concluded: fact.Concluded, Statuses: fact.Statuses}
}

// logUnappliedSettlement names a settlement checks does not apply to pr, the record as it stood
// before the settlement: one that stands for no head the record holds, and one of its head the
// fence takes as stale or conflicting. Every other settlement not applied, the redelivery of one
// applied (classify.SettlementDuplicate) among them, logs nothing.
func (e *Engine) logUnappliedSettlement(ctx context.Context, fact intake.PullRequestChecks, pr record.PullRequest, candidate classify.SettlementCandidate) {
	stood, stands := classify.SettlementFor(pr, candidate)
	if !stands {
		e.logDroppedSettlement(ctx, fact, "workflow: a checks settlement stands for no head the record holds",
			"recorded_head", pr.HeadSHA, "checked_head", pr.CheckedHead, "head_run_open", pr.Run != nil, "issue", pr.Issue)
		return
	}
	switch classified := classify.ClassifySettlement(stood, candidate); classified {
	case classify.SettlementStale, classify.SettlementConflict:
		e.logDroppedSettlement(ctx, fact, "workflow: a checks settlement of the head was not applied",
			"classification", string(classified), "recorded_generation", stood.Generation, "recorded_snapshot", stood.Snapshot, "issue", pr.Issue)
	}
}

// logDroppedSettlement writes msg at INFO once the fact's transaction commits, after the
// settlement's identity and then args, unless the engine has logged a drop of the same settlement
// already: one settlement delivered many times writes one line, and the identity is marked in the
// commit's own hook, so a fact rolled back neither writes the line nor keeps its retry from
// writing it (Engine.droppedSettlements).
func (e *Engine) logDroppedSettlement(ctx context.Context, fact intake.PullRequestChecks, msg string, args ...any) {
	identity := fact.Identity()
	args = append(identity.Attributes(), args...)
	store.OnCommit(ctx, func() {
		if e.droppedSettlements.Add(identity) {
			e.log.Info(msg, args...)
		}
	})
}

// conflictConfirmWait is how long after a first CONFLICTING read of a head the read that can
// confirm it comes, at the least (dispatch://INFRA-4374 R2). GitHub documents that `mergeable` is
// computed by a background job and that a client asks again "after giving the job time to
// complete", and it documents no time for the job (https://docs.github.com/en/rest/pulls/pulls,
// "Get a pull request"). The daemon already waits 30 seconds between reads of a head GitHub
// answers `unknown` for (the daemon's mergeStateWait); the spec's floor of one minute is two of
// those waits, and this is that floor. It is compared with the reads' own times, and with the
// engine's clock where a fact carries none, so tests control it.
const conflictConfirmWait = time.Minute

// MergeStateReadLine is the line mergeability writes, once its fact commits, for each read of a
// pull request's merge state whose pull request the record holds: whatever GitHub answered -
// clean, a conflict or `unknown` - and whatever the engine then decides of it, a read it drops for
// a head the record has left or for being older than the read the record holds included. It names
// the issue, the repository and the pull request; the head GitHub answered for (head) and the one
// the record stands at (recordedHead); the base branch GitHub named, else the record's (base); the
// base commit GitHub's answer names (baseSha, intake.PullRequestMergeability.BaseSHA), empty where
// it names none; GitHub's mergeability and merge state; and the moment the reader had the answer
// in hand (readAt), zero for a fact that carries none. The base commit is the one the answer names,
// not one GitHub says it computed the mergeability against (record.ConflictRead).
//
// A line is a read whose fact committed, not every call made to GitHub: a read whose fact rolled
// back writes none, and its caller reads again; a fact applied again under an event id already
// applied writes none, since no handler runs for it; a read of a pull request the record does not
// hold writes none; and a fact minted by something that read no GitHub - a test's - writes one all
// the same.
const MergeStateReadLine = "workflow: GitHub's merge state of a pull request was read"

// mergeability records what GitHub's last read found for whether the pull request's head can be
// merged into its base (intake.PullRequestMergeability, readPullRequest's own GitHub answer), and
// acts on a conflict only once a second read has confirmed it and R0's decision says the head
// must be merged forward now (classify.ConflictNeedsMerge). Each read of a pull request the record
// holds is logged before anything is decided of it, the reads dropped below included
// (MergeStateReadLine).
//
// A head that conflicts with its base is judged in two reads (dispatch://INFRA-4374 R2). GitHub
// computes mergeability in a background job and can answer CONFLICTING about a base it has not
// caught up with, so the first CONFLICTING read of an open pull request's head records itself
// (record.PullRequest.ConflictRead: the head, the base branch and the time of the read), queues the
// read that asks GitHub again once conflictConfirmWait has passed (record.ConflictConfirm), logs
// itself, and acts on nothing. A later CONFLICTING read of the same head and the same base branch,
// made conflictConfirmWait or more after the first, confirms the conflict: the record holds the
// head conflicting (ConflictingHead) from then on, drops the first read, and decides. A
// CONFLICTING read sooner than the wait changes nothing of the first read, and one of another
// head or another base branch is a first read of its own. The base branch is compared by name and
// never by commit: GitHub's base.sha does not name the base it computed against, and a conflict
// with a newer base is still a conflict. A MERGEABLE read releases the first read and logs both
// reads. An UNKNOWN read leaves it as it is, and the second read's own row releases it once its
// last attempt still answers UNKNOWN, while the first read is still the one the row was queued for
// (conflictConfirmDone, record.ConflictConfirm.FirstReadAt). After a release, the next CONFLICTING
// read is a first read again, with a row of its own.
//
// The decision is R0's (dispatch://INFRA-4374 R0, classify.ConflictNeedsMerge), read on the
// base's rules for its required checks, which the confirming read carries
// (intake.PullRequestMergeability.Rules), and on the head's checks the same read found
// (record.PullRequest.HeadChecks, written on the record before the decision). A reason to act asks
// the agent of the task's implementation step, or in merging the merger, to merge the base forward, and the issue keeps its
// phase (mergeForward); the ask of a required check with no pass on the head
// (record.ConflictCheckNotGreen) names each such check (classify.RequiredWithNoPass).
// No reason leaves the conflict recorded and logged with the checks the
// base requires, those green on the head and the head's checks, and the task's steps go on at that
// head. Where the base's rules decide, a required check with no pass while a check of the head
// still runs is no reason yet: a merge pushed onto the head would cancel that run, and the
// settlement of the head's checks owes the read that decides the conflict again
// (mergeStateOwed). A CONFLICTING read of a head the record
// already holds conflicting decides again in the same way, since the phase the issue has reached
// since, or the end of the head's checks, can need what the read before did not; mergeForward
// asks nothing twice for one head.
//
// GitHub's own merge state for the head rides along on the same fact: it is what says whether
// GitHub would merge this head now, which the tri-state mergeability cannot, and it is what an
// approval standing on the head waits for (reviewRound). So in reviewing the round is asked again
// once the state is recorded, whatever the read decided - this read is the one that moves an
// approved issue on to its task's next step (accepting, in the default steps), as often as not.
// The base the read names is recorded with
// them, since that read is the only one that names the base of a pull request opened before the
// record kept one: it is what a push onto that branch finds the pull request by (basePush), and a
// read that answers for a base push already recorded clears the push's mark, the two having been
// read together.
//
// A read that answers for another head than the record stands at is dropped whole, and logged.
// Either GitHub or the record may have moved since the other was read. An approval must never
// advance on another head's verdict, and its read time must not stamp the recorded head.
//
// A read GitHub answered before the read the record holds of its head
// (record.PullRequest.StateReadAt) is dropped whole as well, and logged: nothing is written,
// nothing decided and no round asked again. The readers of the pull request run apart, and the
// per-issue read dates its answer before it follows the head under the fact lock (daemon's
// readIssuePullRequest), so a MERGEABLE answer made before a push to the base can be applied after
// the CONFLICTING answer of a read made since. Applied, it would release that conflict's first
// read, and the record would say mergeable while GitHub says CONFLICTING. A fact that carries no
// read time is never dropped for its time.
//
// The read time the fact carries (intake.PullRequestMergeability.ReadAt) is what
// record.PullRequest.StateReadAt is written from, and it is the one thing a read that confirms
// what is recorded still moves: the row is written for it alone. A fact that carries none - every
// one minted by something that did not read GitHub, as a test's PullRequestMergeability is -
// writes no stamp and erases none, so the recorded one stands as the last real read left it. The
// two reads of a conflict are timed by the same read time, and by the engine's clock for a fact
// that carries none.
//
// Whatever the read decides, it is also the judgement the conflict-round exemption is read from
// (record.PullRequest.ConflictingHead, recordRound): a confirmed conflict holds the pull request's
// own head conflicting, a MERGEABLE read of that same head releases it, and an UNKNOWN read,
// which is what GitHub answers for a head sitting in the merge queue, leaves the mark as it is -
// GitHub has not computed an answer, so there is nothing to record and nothing to take back. The
// mark is a second column rather than a reading of Mergeability because every read rewrites that
// one from GitHub's answer: the UNKNOWN of a read on the ladder that follows would lose the
// conflict, and the next round at the conflicting head would count.
func (e *Engine) mergeability(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMergeability) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return intake.Result{}, err
	}
	base := pr.Base
	if fact.Base != "" {
		base = fact.Base
	}
	e.logOnCommit(ctx, MergeStateReadLine,
		"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", fact.HeadSHA, "recordedHead", pr.HeadSHA,
		"base", base, "baseSha", fact.BaseSHA, "mergeable", string(fact.Mergeable), "mergeState", string(fact.MergeState), "readAt", fact.ReadAt)
	if fact.HeadSHA != pr.HeadSHA {
		e.logOnCommit(ctx, "workflow: GitHub's merge state answered for a head the record does not hold; the read is dropped",
			"issue", pr.Issue, "pullRequest", pr.Number, "answered", fact.HeadSHA, "head", pr.HeadSHA,
			"mergeable", string(fact.Mergeable), "mergeState", string(fact.MergeState))
		return intake.Result{}, nil
	}
	if !fact.ReadAt.IsZero() && fact.ReadAt.Before(pr.StateReadAt) {
		e.logOnCommit(ctx, "workflow: GitHub's merge state answered before the read the record holds; the read is dropped",
			"issue", pr.Issue, "pullRequest", pr.Number, "head", pr.HeadSHA, "readAt", fact.ReadAt, "stateReadAt", pr.StateReadAt,
			"mergeable", string(fact.Mergeable), "mergeState", string(fact.MergeState))
		return intake.Result{}, nil
	}
	if fact.MergeState == record.MergeStateDraft && !pr.Draft && !fact.ReadAt.IsZero() && fact.ReadAt.Before(pr.DraftChangedAt) {
		// GitHub answers `draft` only for a draft. This compares when the answer arrived (ReadAt,
		// the daemon's clock at the end of its read) with when the daemon recorded the pull request
		// ready (DraftChangedAt, the same clock): an answer that arrived before that record answered
		// for the draft the pull request then was, and a round told stuck on it would be told on a
		// state the record no longer holds (writeDraft clears that answer for the same reason). A
		// `draft` answer that arrives after the ready record is kept, even though GitHub may have
		// read it while the pull request was still a draft: it can tell a round stuck once, until
		// a later read replaces it, the same arrival-time ordering every merge-state read has
		// (StateReadAt). Kept, it is also the only sign of a converted_to_draft the daemon never
		// received. GitHub's updated_at (DraftAt) is no fence here: it moves on every push and
		// other activity that leaves the flag as it is.
		e.logOnCommit(ctx, "workflow: GitHub's merge state answers draft from before the daemon recorded the pull request ready; the read is dropped",
			"issue", pr.Issue, "pullRequest", pr.Number, "head", pr.HeadSHA, "readAt", fact.ReadAt, "draftChangedAt", pr.DraftChangedAt,
			"mergeable", string(fact.Mergeable))
		return intake.Result{}, nil
	}
	readAt := fact.ReadAt
	if readAt.IsZero() {
		readAt = e.now()
	}
	prior := *pr
	conflicting, first, decide := pr.ConflictingHead, pr.ConflictRead, false
	switch fact.Mergeable {
	case record.MergeabilityConflicting:
		switch {
		case pr.State != record.PullRequestOpen:
			// A pull request that is not open merges nothing, so its conflict is nothing to act on.
		case conflicting == pr.HeadSHA:
			decide = true
		case first != nil && first.Head == pr.HeadSHA && first.Base == base:
			if readAt.Sub(first.At) >= conflictConfirmWait {
				conflicting, first, decide = pr.HeadSHA, nil, true
			}
		default:
			first = &record.ConflictRead{Head: pr.HeadSHA, Base: base, At: readAt}
			if err := e.enqueueAt(ctx, tx, pr.Issue, record.ConflictConfirm{Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, FirstReadAt: readAt}, readAt.Add(conflictConfirmWait)); err != nil {
				return intake.Result{}, err
			}
			e.logOnCommit(ctx, "workflow: a conflict read waits for a second read",
				"issue", pr.Issue, "pullRequest", pr.Number, "head", pr.HeadSHA, "base", base, "readAt", readAt)
		}
	case record.MergeabilityMergeable:
		if conflicting == pr.HeadSHA {
			conflicting = ""
			if notice := pr.ConflictNotice; notice != nil && !notice.Delivered {
				// The queued notice is no longer due. A new confirmation can assign it again.
				pr.ConflictNotice = nil
			}
		}
		if first != nil {
			e.logOnCommit(ctx, "workflow: a second read did not confirm the conflict",
				"issue", pr.Issue, "pullRequest", pr.Number, "head", first.Head, "base", first.Base,
				"firstReadAt", first.At, "readAt", readAt, "mergeable", string(fact.Mergeable), "mergeState", string(fact.MergeState))
			first = nil
		}
	}
	stateReadAt := pr.StateReadAt
	if !fact.ReadAt.IsZero() {
		stateReadAt = fact.ReadAt
	}
	// Every read of the head that answers `mergeable` null counts on from the last, whatever merge
	// state it gives beside it (`blocked`, `unknown`): GitHub has not computed whether the head
	// merges until it answers MERGEABLE or CONFLICTING, and a count that a null `unknown` read set
	// back would let reads alternating `blocked` and `unknown` walk past both of the round's
	// conditions for good (record.PullRequest.NullMergeableReads, classify.MergeOutcomeOf). A
	// computed answer, another head, or a reopen (pullRequestOpened builds the record afresh)
	// starts the count again. The count, the rollup and the null reads speak of the read that writes
	// them (record.PullRequest.EvidenceReadAt), and a run counts on only from evidence the record's
	// last read wrote (classify.NullMergeableStanding).
	nulls, since := 0, time.Time{}
	if fact.Mergeable == record.MergeabilityUnknown {
		nulls, since = 1, stateReadAt
		if classify.NullMergeableStanding(*pr) {
			nulls, since = pr.NullMergeableReads+1, pr.NullMergeableSince
		}
	}
	// The last clause is the confirming read's: it answers what is already recorded, and the time
	// it was read is the whole of what it has to say.
	if pr.Mergeability != fact.Mergeable || pr.MergeState != fact.MergeState || !classify.SameCount(pr.ReviewsRequested, fact.ReviewsRequested) ||
		pr.HeadChecks != fact.HeadChecks || pr.NullMergeableReads != nulls || !pr.NullMergeableSince.Equal(since) ||
		!pr.EvidenceReadAt.Equal(stateReadAt) || pr.Base != base || pr.BaseMoved != "" || pr.ConflictingHead != conflicting ||
		pr.ConflictRead != first || !stateReadAt.Equal(pr.StateReadAt) {
		pr.Mergeability, pr.MergeState, pr.ReviewsRequested, pr.HeadChecks = fact.Mergeable, fact.MergeState, fact.ReviewsRequested, fact.HeadChecks
		pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt = nulls, since, stateReadAt
		pr.Base, pr.BaseMoved, pr.ConflictingHead, pr.ConflictRead, pr.StateReadAt = base, "", conflicting, first, stateReadAt
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return intake.Result{}, err
		}
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	issue, w := &s.issue, s.walk
	at, hold := s.standing()
	var reviewer record.PhaseRow
	if s.reviewRoundOpen() {
		reviewer, err = e.phaseRowOn(ctx, tx, *issue, w, claim.RoleReviewer)
		if err != nil {
			return intake.Result{}, err
		}
	}
	if decide {
		green := classify.GreenContexts(*pr)
		why := classify.ConflictNeedsMerge(at, hold, s.reviewerRunsAt(at), w.Line, pr, &reviewer, fact.Rules, green)
		if why != "" {
			var checks []string
			if why == record.ConflictCheckNotGreen {
				checks = classify.RequiredWithNoPass(fact.Rules, green)
			}
			if err := e.mergeForward(ctx, tx, s, pr, why, checks); err != nil {
				return intake.Result{}, err
			}
		} else {
			// Rules is nil for a read that carried none, which a place where the merge comes next
			// before merging decides on too: the conflict waits there for merging whatever the rules
			// (classify.ConflictNeedsMerge, classify.MergeComesNext). The head's checks say whether a
			// required check with no pass waits for a check of the head still running
			// (record.HeadChecksRunning), whose settlement owes the read that decides again
			// (mergeStateOwed).
			var required []string
			if fact.Rules != nil {
				required = fact.Rules.Required
			}
			e.logOnCommit(ctx, "workflow: a confirmed conflict needs no merge yet",
				"issue", pr.Issue, "pullRequest", pr.Number, "head", pr.HeadSHA, "base", base, "phase", at,
				"required", required, "green", green, "headChecks", pr.HeadChecks)
		}
		if err := e.tellConfirmedConflict(ctx, tx, s, pr); err != nil {
			return intake.Result{}, err
		}
	}
	// A read of the head the record holds decides the testing move again: a read answered after the
	// tester's completion says whether the pull request left the tested head (formerHead). A read
	// dropped above, of another head or answered before the record's own, decides nothing.
	if s.at() == phase.Testing {
		if err := e.redecideTestingOn(ctx, tx, s, pr, atHeadRead); err != nil {
			return intake.Result{}, err
		}
		if !s.reviewRoundOpen() {
			return intake.Result{}, nil
		}
		// A join of the tester and the reviewer settles its round too, on the task as the testing
		// move left it.
		again, err := e.scopeAgain(ctx, tx, s)
		if err != nil {
			return intake.Result{}, err
		}
		s = again
	}
	if !s.reviewRoundOpen() {
		return intake.Result{}, nil
	}
	if fact.Mergeable == record.MergeabilityMergeable || decide && pr.HeadChecks == record.HeadChecksConcluded {
		if deferredReviewOf(reviewer, pr) != nil {
			return intake.Result{}, e.finishDeferredReview(ctx, tx, s, reviewer, pr, byMergeState)
		}
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return intake.Result{}, err
	}
	before, err := e.weighRound(ctx, tx, s, reviewer, e.withPull(pulls, prior))
	if err != nil {
		return intake.Result{}, err
	}
	_, err = e.settleRound(ctx, tx, s, reviewer, pulls, before, byMergeState)
	return intake.Result{}, err
}

// settledChecks is what the CI settlement standing for the pull request's head says: the head it
// settled on, and each check it reports with what it came to, in name order; "" while no
// settlement stands. A check the settlement names as failed failed, one it names as cancelled was
// cancelled, one whose run GitHub skipped (record.RunSkipped) was skipped, and one it reports as a
// run and names no other way succeeded - the listener settles a commit once every check it has
// seen is terminal. Nothing here judges those conclusions: a job GitHub never started is named
// skipped and decides nothing, and what they mean for the work is the reading worker's
// (dispatch://INFRA-714/spec R1). The line is the whole of what the daemon knows of that head's
// CI, so two settlements that leave it the same say nothing new (tellChecks).
//
// Each check is named by the word GitHub gave its run (record.AttemptRun.GitHubConclusion) where
// the settlement carried one, and by the daemon's conclusion where it did not (shownAs). GitHub's
// word is what tells a check that ran from one that did not, where the daemon's conclusion takes
// every run that neither failed nor was cancelled as succeeded or skipped. A skipped check ran
// nothing on the head, and a role that read it as a pass would believe a suite held back for the
// merge queue passed on a head where it never ran (dispatch://INFRA-4135 R1), so where the line
// names any check skipped it says once, after the commit statuses, that a skipped check ran
// nothing (skippedClause). A settlement that carries no word and names no run skipped, as a
// listener of an earlier release sends, gives the line the daemon gave before it read either.
//
// Each name's conclusion is the newest run of it among the settlements of the head the fence
// stands at, which is what the record holds (classify.SettlementFor): a settlement stands only
// for the head it names, so a check re-run there and passed is no longer red however its earlier
// run ended. A check still running on that head is in no settlement of it - the listener settles
// a commit only once every check it has seen there is terminal - so this line names it not at
// all: a pending check is no verdict, and never a failure.
//
// A check run's name is whoever wrote the workflow's text, and this line is read into an agent's
// prompt, so each name is quoted as a Go string (strconv.Quote): the quotes bound it, and a quote
// or a newline inside it is escaped rather than closing the one around it. A name of ordinary
// characters reads as itself inside the quotes.
//
// After the check runs it names each commit status the record keeps for the checked head, with
// its state, in context order (namedStatuses), and nothing where it keeps none, so the line of a
// head that carries no status reads as it did before the daemon kept any. A status is an entry of
// its own kind, apart from the check runs: a context that shares a check run's name is named in
// both places.
func settledChecks(pr record.PullRequest) string {
	return settledViewOf(pr).line()
}

// settledView is what the CI settlement standing for a pull request's head says, in the parts
// settledChecks spells into its line: the head it settled on, "" while no settlement stands; each
// check it reports with the word the line names it by; and the commit statuses it names for that
// head, as the line names them. Beside them it keeps the id of the run that decided each check the
// record holds a run of (record.AttemptRun.ID), which the line does not name: a newer run of a
// name is a run id the earlier view did not hold for it. Each part is read from the record once,
// so the line and the test of what a settlement changes of the one standing before it
// (changesOnlySkippedRuns) read the same words and cannot drift apart.
type settledView struct {
	head     string
	shown    map[string]string
	runs     map[string]int64
	statuses string
}

// settledViewOf is the settledView of pr, each part read as settledChecks says.
func settledViewOf(pr record.PullRequest) settledView {
	if pr.CheckedHead == "" {
		return settledView{}
	}
	shown := shownOf(pr.CheckRuns, pr.Failing, pr.Cancelled)
	// The fence holds one run per name (classify's mergeAttemptSets), the run that decided it.
	runs := make(map[string]int64, len(pr.CheckRuns))
	for _, run := range pr.CheckRuns {
		runs[run.Name] = run.ID
	}
	return settledView{head: pr.CheckedHead, shown: shown, runs: runs, statuses: namedStatuses(keptStatuses(pr, pr.CheckedHead))}
}

// shownOf is each check a settlement names, by the word its line names the check by: its
// conclusion, which is failed for a name of failing, else cancelled for a name of cancelled, else
// skipped for a run GitHub skipped, else succeeded; and, for a check of runs, the word GitHub gave
// its run where that conclusion is the run's own (shownAs). A name of several runs is shown by its
// last. It is the one precedence of a settlement's conclusions, which the line standing for a head
// (settledViewOf), and through it the CI list of a wake and a message (ciListed), read.
func shownOf(runs []record.AttemptRun, failing, cancelled []string) map[string]string {
	conclusions := make(map[string]record.RunConclusion, len(runs)+len(failing)+len(cancelled))
	for _, run := range runs {
		conclusions[run.Name] = record.RunSucceeded
		if run.Conclusion == record.RunSkipped {
			conclusions[run.Name] = record.RunSkipped
		}
	}
	for _, name := range cancelled {
		conclusions[name] = record.RunCancelled
	}
	for _, name := range failing {
		conclusions[name] = record.RunFailed
	}
	shown := make(map[string]string, len(conclusions))
	for name, conclusion := range conclusions {
		shown[name] = string(conclusion)
	}
	for _, run := range runs {
		shown[run.Name] = shownAs(run, conclusions[run.Name])
	}
	return shown
}

// line is the view spelled as settledChecks says: "" while no settlement stands.
func (v settledView) line() string {
	if v.head == "" {
		return ""
	}
	if len(v.shown) == 0 {
		return "CI settled at " + v.head + " reporting no check" + v.statuses
	}
	return "CI settled at " + v.head + ": " + namedConclusions(v.shown) + v.statuses + skippedClause(v.shown)
}

// changesOnlySkippedRuns says whether v, the settlement now standing for the head, changes nothing
// of told, the one that stood before it applied, but runs whose checks it names skipped, beside
// newer runs of checks that keep the word success: the two stand for
// the same head, told being one; they name the same commit statuses alike; each check told names
// keeps the word told names it by; each run of v that is new to the head or a newer run of its
// name than told's (another run id) is a run of a check named skipped, by GitHub's word or by the
// daemon's conclusion, the two being spelled alike (record.RunSkipped), or a newer run of a check
// told names success, by GitHub's word (success) or, where the settlement carried no word, by the
// daemon's conclusion (record.RunSucceeded, shownAs); and at least one is skipped.
//
// An event can add skipped checks to a head or replace skipped runs with newer ones without
// changing its CI verdict. A title or body edit can also rerun pr-title
// (.github/workflows/pr-title.yaml), leaving a newer run that stays success. These changes
// alone carry no new result: at least one skipped run is required, and every other newer run
// must preserve success. A name told knows only from the settlement's failed or cancelled list
// carries no run id, and is weighed by its word alone.
//
// A newer run of a check told names failed or cancelled, or by any word but success, is news
// whatever skipped runs stand beside it, so a settlement that holds one is never this. A re-run
// that fails again leaves such a settlement: `gh run rerun --failed` runs the failed job again
// with the jobs that depend on it, which skip again under new run ids; a full re-run gives each
// skipped job a new run; and a review or an edit can land while the re-run runs. The worker that
// re-ran the red check is woken by that settlement (wakeOnSettlement), even where its line, which
// keeps the failed check's word, is told's already, so that tellChecks tells it to no role. So is
// a newer run GitHub skipped of a check told failed or cancelled: the check keeps that word, since
// a skipped run says nothing of it (record.AttemptRun.RanNothing), and the run is a newer run of it.
//
// A settlement in which no run changed - a newer generation of the same runs, or one whose commit
// statuses the decoder could not read - is never this, and neither is one whose only change is
// newer runs that keep their word, with no skipped run among them: tellChecks tells none whose
// line is told's already, and the wake (wakeOnSettlement) wakes on it. A head's first settlement,
// where none stood before it (told.head "") or the one that stood is another head's, is never
// this; nor is one in which a skipped run replaces a run of a check told neither failed nor
// cancelled, since that check's word changed, nor one that adds a run of a check new to the head
// that is not skipped, nor one that changes a commit status beside its skipped runs.
func (v settledView) changesOnlySkippedRuns(told settledView) bool {
	if told.head == "" || v.head != told.head || v.statuses != told.statuses {
		return false
	}
	for name, word := range told.shown {
		if now, kept := v.shown[name]; !kept || now != word {
			return false
		}
	}
	skipped := false
	for name, word := range v.shown {
		_, said := told.shown[name]
		id, ran := v.runs[name]
		toldID, toldRan := told.runs[name]
		if said && ran == toldRan && id == toldID {
			continue
		}
		switch {
		case word == string(record.RunSkipped):
			skipped = true
		case !said:
			return false
		case word != "success" && word != string(record.RunSucceeded):
			return false
		}
		// Else a newer run of a check told names success, by GitHub's word or by the daemon's
		// conclusion (shownAs), whose word the loop above holds kept.
	}
	return skipped
}

// headChecks is every check run GitHub reported on the pull request's current head with what that
// run concluded, in name order; "" when the record holds none. It is the line the notice of a head
// GitHub will not merge from names (stuckMergeStateReason), where the settlement's own line would
// not be true: a settlement standing for the head can be of the code head below it, and a name
// whose newest run is there ran on other heads of the tree and not on this one. What GitHub
// weighs for the merge is the current head, so that is the head whose checks the notice names,
// and a required check whose run is missing here is the thing its reader looks for.
//
// Each run is named by the word GitHub gave it where the settlement carried one, and by its
// conclusion where it did not (shownAs), and where any run is named skipped the line says once,
// after the commit statuses, that a skipped check ran nothing on this head (skippedClause), as
// settledChecks does and for the same reason: a required check GitHub skipped is one that never
// ran there, and its reader must not take it for a pass (dispatch://INFRA-4135 R1).
//
// Each run of the fence carries the head it ran on and its conclusion (record.AttemptRun), so
// this is a reading of the fence and not of a settlement, through classify.HeadRuns, the one test
// of a run's head the daemon's readers share: a check run on this head that a newer run of the
// same name on another head has replaced in the fence is not named, and nor is a run stored before
// the fence carried its head.
//
// After the runs it names each commit status the record keeps for the current head, with its
// state (namedStatuses), when the checked head is the current head (classify.Settled), and none
// otherwise: a status the record keeps is stamped with the head whose settlement named it, and one
// of another head says nothing of this one.
func headChecks(pr record.PullRequest) string {
	runs := classify.HeadRuns(pr)
	shown := make(map[string]string, len(runs))
	for _, run := range runs {
		shown[run.Name] = shownAs(run, run.Conclusion)
	}
	if len(shown) == 0 {
		return ""
	}
	var statuses []record.CommitStatus
	if classify.Settled(pr) {
		statuses = keptStatuses(pr, pr.HeadSHA)
	}
	return "GitHub reported on head " + pr.HeadSHA + ": " + namedConclusions(shown) + namedStatuses(statuses) + skippedClause(shown)
}

// shownAs is what a text names run's check as, conclusion being what the text concludes the check
// came to: the word GitHub gave the run (record.AttemptRun.GitHubConclusion) where the settlement
// carried one and the run's own conclusion is that conclusion, and the conclusion otherwise. The
// word is the run's, so it names the check only where that run is what decided it: a name the
// settlement's lists give another conclusion than its run's is named by the lists' conclusion, and
// a run with no word - from a listener that sends none, or a word the decoder refused - by the
// daemon's conclusion, as before the daemon kept a word. Unlike a check's name, the word is shown
// unquoted: the decoder keeps only a word of lower-case letters and underscores (intake's
// conclusionWord), so it can carry nothing else into the agent's prompt the line is read into.
func shownAs(run record.AttemptRun, conclusion record.RunConclusion) string {
	if run.GitHubConclusion != "" && run.Conclusion == conclusion {
		return run.GitHubConclusion
	}
	return string(conclusion)
}

// namedConclusions is each check name with what the line names it as (shownAs: GitHub's word where
// the settlement carried one, else the daemon's conclusion), in name order, as both lines above
// spell it.
func namedConclusions(shown map[string]string) string {
	names := make([]string, 0, len(shown))
	for name := range shown {
		names = append(names, name)
	}
	slices.Sort(names)
	for i, name := range names {
		names[i] = strconv.Quote(name) + " " + shown[name]
	}
	return strings.Join(names, ", ")
}

// skippedRanNothing is what each text the roles read of a head's CI says once where it names a
// check skipped: GitHub skipped the check, so it ran nothing on the head, and a role must not read
// it as a pass (dispatch://INFRA-4135 R1).
const skippedRanNothing = "a skipped check ran nothing on this head"

// neutralWord is GitHub's word for a check run that ran and proved nothing. The listener groups such
// a run skipped, by the one table of conclusion classes, so the decoder gives it the conclusion
// skipped beside its word; the texts name it by its word, neutral, and never say it ran nothing.
const neutralWord = "neutral"

// skippedClause is what settledChecks and headChecks add after the commit statuses where they name
// any check skipped, by GitHub's word or by the daemon's conclusion, the two being spelled alike
// (record.RunSkipped); "" where they name none, so a line with no skipped check reads as before. A
// run the skipped group names with the word neutral is named neutral (shownAs) and adds no clause.
func skippedClause(shown map[string]string) string {
	for _, word := range shown {
		if word == string(record.RunSkipped) {
			return "; " + skippedRanNothing
		}
	}
	return ""
}

// keptStatuses is every commit status pr keeps for head (record.PullRequest.Statuses), in context
// order; none when what pr keeps is another head's. The stamp is what keeps a list out of a text
// about another head (record.CommitStatus.StampedWith): a daemon of an earlier release moves
// checked_head after a rollback and leaves the list as this one left it (record.CommitStatus.Head).
func keptStatuses(pr record.PullRequest, head string) []record.CommitStatus {
	var kept []record.CommitStatus
	for _, status := range pr.Statuses {
		if status.StampedWith(head) {
			kept = append(kept, status)
		}
	}
	slices.SortFunc(kept, func(a, b record.CommitStatus) int { return strings.Compare(a.Context, b.Context) })
	return kept
}

// namedStatuses is what settledChecks and headChecks add after the check runs for statuses: each
// context, quoted as a check name is (namedConclusions), with its state as GitHub spells it, in
// the order given; "" for none.
func namedStatuses(statuses []record.CommitStatus) string {
	if len(statuses) == 0 {
		return ""
	}
	named := make([]string, len(statuses))
	for i, status := range statuses {
		named[i] = strconv.Quote(status.Context) + " " + string(status.State)
	}
	return "; commit statuses: " + strings.Join(named, ", ")
}

// ciMessageEnd is the sentence that ends the CI message tellChecks sends.
const ciMessageEnd = ". Nothing moved on it: decide whether to re-run the checks, wait for them, or fix the code."

// tellChecks tells the roles that work the pull request's task what the settlement now standing for
// the pull request's head says (settledChecks), and moves nothing: the daemon passes the CI result
// on, and the worker that holds the phase decides whether to re-run, wait or fix, except where
// Legion itself acts next (ciNext). The settlement reaches the task whose branch the pull request
// is on (settlementReachOn). Each step's stored worker and the task's implementation worker are
// told, with the owning architect (owningArchitect): acceptance stays with the issue's own
// architect, even with no claim, and in other phases the ordinary owner walk selects the
// architect. Another task's agent of the same role hears nothing. In merging the implementer is
// not told: the merge and what breaks it are the merger's to decide, and the merger asks the
// implementer when it needs it. A role named twice, the implementer holding the step, is told once
// (eachRecipient, addressRoles).
//
// A task whose run takes a fix (record.Store.RunFixesCI) gets the listener's report instead
// (reportRuns), on its task scope (pullRequestScopeIn) where it can be resolved: each receiver one
// row of the runs and statuses the settlement newly put on the record, which assigns nothing,
// since Dispatch's state of each check decides and the fix rule alone assigns a repair (fixRule).
// Without one merging task it still commits, starts no fix and reports that reason by ordinary
// worker messages (reportRunsWithoutTask); the owner gets a ci-failed notice to decide which task
// holds a failure at the head, and no copy when the head holds no failure.
//
// Every other task, one whose run takes no fix, is told by role message: before is the record as
// it stood before the settlement was applied, pr the record after it, and told is what the
// settlement standing for the head said before this one (settledViewOf of before), so a repeated
// settlement that changes no conclusions tells nobody: what is new is the settlement's line, which
// names no App and no run id, so a settlement that changes an App alone tells nobody again, and
// neither does a settlement that stands for no head. The message names the head, then the head's
// CI as a settlement wake's task lists it (ciListed: each check's word, its App and a red check's
// run id, then the commit statuses), with the sentence that a skipped check ran nothing where the
// line names one (skippedClause) between the two parts, and then ciMessageEnd, in one role message
// for each receiver (settlementMessage, record.RoleMessage), each on its own role topic. Where
// Legion itself acts next for the task (ciNext, on the task scope pullRequestScopeIn resolves: the
// task held at its end for its CI or for its fix, a fix that runs, the testing move waiting for
// Dispatch's states), the receiver gets one report of the settlement's runs and statuses naming
// that act (record.CINews with Next) in its place, so no receiver is told to decide what Legion
// decides; an unresolved scope names no next act. A settlement that reports no run and no status
// has nothing such a report can carry, and is told by the role message. Once the role messages are
// queued the line `workflow: a CI settlement is told` names, from those rows, the pull request,
// the head, the checks, the statuses and each role told. Linger holds a member of a closed tree
// where it stood (record.TreeLingers): every role of the tree is suspended there, so the
// settlement is recorded and nobody is told. A parent waiting in awaiting_children is told nothing
// either, and neither is the architect that owns it: no role works the parent while it waits, and
// its next testing round runs the checks on its head merged with the base's tip
// (dispatch://INFRA-3320 R11, R12), so the settlement is recorded and no message goes out.
//
// Nor is a settlement of the same head told whose only change since told is runs of checks it
// names skipped, each new to the head or a newer run of its name, beside newer runs of checks that
// keep the word success (settledView.changesOnlySkippedRuns).
// An event may add skipped checks or replace skipped runs without changing the head's verdict.
// A title or body edit may also rerun pr-title, leaving a newer run that stays success. If these
// are the only changes, telling the settlement would send roles a message that says nothing new
// of the head's CI. Such a settlement wakes no released pod either
// (wakeOnSettlement). It is still recorded (checks), so the next one told names those checks with
// the rest. Each settlement is weighed against the one standing before it, whether that one was
// told or not, as the line is. A skipped run that replaces a run told by another word changes
// that check and is told, and so are a settlement that adds a run of a check new to the head that
// is not skipped beside its skipped runs, one that changes a commit status beside its skipped
// runs, and a head's first settlement, whatever it names skipped.
//
// A newer run of a check told names failed or cancelled, or by any word but success, is news
// whatever skipped runs stand beside it: a re-run that fails again settles as a newer failed run
// beside newer runs of the jobs that depend on it, which `gh run rerun --failed` runs again and
// which skip again, and beside the skipped runs of a review or an edit that landed while it ran.
// Such a settlement is told where its line is not told's, a skipped check new to the head among
// its runs, and wakes the released worker that re-ran the red check either way
// (wakeOnSettlement); where its line, which keeps the failed check's word, is told's already, no
// role is told. A settlement whose only change is newer runs that keep their word, with no
// skipped run among them, is not told either, its line being told's already, and it wakes the
// released worker.
//
// A claim whose released pod this same settlement woke is told no role message: its wake task
// already names the settlement (WakeTask with pods.WakeChecks), and a message about the same
// settlement would reach it as a second wake of one release, described to the worker as something
// somebody published to its role topic. woken is each such claim (wakeOnSettlement), none when the
// settlement woke nobody. The recipients are resolved to claims first (addressRoles) and the woken
// ones left out then, so a woken claim that also works another recipient role's step is told
// no role message either, and every other claim — a live one, and one the wake did not reach —
// is told as before. If this settlement already woke the architect, the wake delivers its task.
// A report that names what Legion does next reaches the woken claim all the same: it carries the
// act the wake's detail names (settlementDetail), and as a row of no reader it is finished
// undelivered for a released claim, as a role message is.
//
// A holder this daemon cannot name is an error here, and with it the settlement's whole
// transaction: the settlement moves no issue, so there is nothing kept by telling the rest, and
// the next settlement of the head asks again.
//
// The settlement's reach and implementation worker share one read of the issue's plan.
func (e *Engine) tellChecks(ctx context.Context, tx pgx.Tx, before record.PullRequest, pr *record.PullRequest, woken []claim.Token, statusesUnread bool) error {
	told, now := settledViewOf(before), settledViewOf(*pr)
	// A settlement whose only change is skipped runs tells no task of either kind, so it reads
	// nothing of the issue.
	if now.changesOnlySkippedRuns(told) {
		return nil
	}
	settled := now.line()
	recorded, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || recorded == nil {
		return err
	}
	if recorded.Phase == phase.AwaitingChildren {
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, recorded.Key, recorded.Generation)
	if err != nil {
		return err
	}
	scope, steps, selected, err := e.settlementReachOn(ctx, tx, *recorded, *pr, stored)
	if err != nil {
		return err
	}
	issue := *recorded
	at, hold, task := issue.Phase, issue.Hold, ""
	if selected {
		at, hold = scope.standing()
		task = scope.walk.Task
	}
	// Only a resolved task scope can name a next act or a task's CI news: the task whose branch
	// the pull request is on, or the task that merges for a branch no one task holds
	// (pullRequestScopeIn). Without one no task is invented.
	ps, scopeErr := pullRequestScopeIn(*recorded, stored, *pr)
	fixesCI, err := e.store.RunFixesCI(ctx, tx, recorded.Key, recorded.Generation)
	if err != nil {
		return err
	}
	if at == phase.AwaitingChildren {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	if fixesCI {
		if scopeErr != nil {
			return e.reportRunsWithoutTask(ctx, tx, issue, before, *pr)
		}
		return e.reportRuns(ctx, tx, ps.issue, ps.walk, before, *pr)
	}
	if settled == "" || settled == told.line() {
		return nil
	}
	// Acceptance stays with the issue's own architect, even with no claim.
	// In other phases the ordinary owner walk selects the architect. If this
	// settlement already woke the architect, the wake delivers its task.
	owner := issue.Key
	if at != phase.Accepting {
		owner, err = e.owningArchitect(ctx, tx, *recorded)
		if err != nil {
			return err
		}
	}
	recipients := []roleRecipient{{issue: owner, role: claim.RoleArchitect, row: issue.Key}}
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	tell := func(task string, role claim.Role) error {
		if role == claim.RoleArchitect {
			return nil
		}
		to := roleRecipient{issue: issue.Key, role: role, row: issue.Key}
		var err error
		if task != "" {
			s, ok := scopeOrNoPlan(issue, stored, task)
			if !ok {
				return fmt.Errorf("tell the checks of %s to task %s: its plan holds no such task", issue.Key, task)
			}
			// Keep the worker of this task's selected place after its run ends or stops,
			// including a run whose entry was uncounted.
			var run record.Run
			if place, placed := s.walk.runPlace(role); placed {
				run, _ = record.RunOfStep(runs, issue.Key, record.RunningStep{Task: place.Task, Place: place.TaskPlace()})
			}
			to.worker, err = entryWorker(s, role, run)
		}
		if err != nil {
			return err
		}
		recipients = append(recipients, to)
		return nil
	}
	working := record.StandsAtOf(at, hold)
	for _, step := range steps {
		if step.Phase != working {
			continue
		}
		if err := tell(step.Task, step.Role); err != nil {
			return err
		}
	}
	stopped, ok, err := e.store.StoppedStep(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	if ok {
		if err := tell(stopped.Task, stopped.Role); err != nil {
			return err
		}
	}
	if working != phase.Merging {
		if scopeErr != nil {
			return scopeErr
		}
		if role, named := implementationAgent(ps.walk, ps.standsAt()); named {
			if err := tell(task, role); err != nil {
				return err
			}
		}
	}
	checks, statuses := ciListed(*pr, statusesUnread)
	body := "Pull request " + prName(pr.Repo, pr.Number) + ": CI settled at " + now.head + checks + skippedClause(now.shown) + statuses + ciMessageEnd
	observedRuns, observedStatuses := settledRuns(*pr)
	var tokens []string
	var row record.RoleMessage
	if err := e.eachRecipient(ctx, tx, issue.Project, recipients, func(to roleRecipient, token claim.Token) error {
		var next ciNextOf
		if scopeErr == nil {
			var err error
			if next, err = e.ciNext(ctx, tx, ps.issue, ps.walk, to.role); err != nil {
				return err
			}
		}
		if next.Next == record.CINextNone || len(observedRuns) == 0 && len(observedStatuses) == 0 {
			if slices.Contains(woken, token) {
				return nil
			}
			row = settlementMessage(string(token), *pr, body)
			tokens = append(tokens, row.Role)
			return e.enqueue(ctx, tx, to.row, row)
		}
		if next.Tested == pr.CheckedHead {
			next.Tested = ""
		}
		return e.enqueue(ctx, tx, to.row, record.CINews{Purpose: record.CINewsRuns, Role: string(token), Generation: issue.Generation,
			Task: ps.walk.Task, Repo: pr.Repo, PullRequest: pr.Number, Head: pr.CheckedHead, Next: next.Next, Tested: next.Tested,
			Runs: observedRuns, Statuses: observedStatuses, Body: runsBody(issue.Key, pr.Number, pr.CheckedHead, observedRuns, observedStatuses, next)})
	}); err != nil {
		return err
	}
	if len(tokens) > 0 {
		e.logOnCommit(ctx, "workflow: a CI settlement is told", "issue", issue.Key, "pull_request", row.PullRequest, "head", row.Head,
			"checks", row.Checks, "statuses", row.Statuses, "told", tokens)
	}
	return nil
}

// owningArchitect is the key of the issue whose architect owns issue now: the end of the owner
// walk from issue itself, as the outbox routes a notice of issue's phase, over the architect
// claims of issue's tree this transaction reads (record.ReadOwnerWalk). That is issue's own
// architect while its claim holds its role, else the nearest one above it whose claim does, else
// the tree root's. A tree root is its own without a read.
func (e *Engine) owningArchitect(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		return issue.Tree, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	walk, err := record.ReadOwnerWalk(ctx, e.store, tx, project, issue.Tree)
	if err != nil {
		return "", err
	}
	return walk.Owner(issue, false), nil
}

// answerSkew bounds how far GitHub's clock, which stamps a review's submission, and the daemon's,
// which stamps the reviewer's completion (record.PhaseRow.CompletedAt), may disagree. No ordering
// between the two avoids comparing those clocks: the delivery order is the race itself, and the
// completion has no GitHub-side stamp. GitHub's review ids come closest, but GitHub assigns one
// when a review is created, not when it is submitted, so a draft created before the completion
// and submitted after it would read as already seen; reading them would also put a GitHub call on
// the completion path. The bound is sized to skew alone, since a real answer follows the completion
// within the minute the stuck notice, the architect's request and the reviewer's review take. Its
// two costs: a GitHub clock more than answerSkew ahead makes a review submitted before the
// completion read as the reviewer's answer, and tell again; an answer submitted within answerSkew
// of the completion reads as delivered late, and tells only when the round's stuck cause or head
// changes (stuckAs). The same two clocks meet where a review is placed against the raise of the
// reviewer's entry (earlierRound), which takes a review submitted within answerSkew of it.
const answerSkew = 10 * time.Second

// byReviewer says whether review is the reviewer's own review-App session, not merely a review the
// review App submitted: the controller now holds the review App's token too, so every review-App
// role's review arrives under the same bot login (Config.ReviewAppLogin). What tells the reviewer's
// review from any other review-App session's - the controller's, an architect's, a sibling tree's
// role - is the Legion footer every Legion role appends to a pull-request review
// (intake.PullRequestReview.LegionSession), matched against reviewerSession, the session the
// claims record holds for the claim the daemon starts the reviewer under (reviewersClaim), in the
// reviewer's first round as in every later one. It is the one predicate of the reviewer's own
// review: it says who decides a round (DecidesRound), whose review is the reviewer's answer
// (reviewersAnswer), and whose review moves the commit the reviewer read
// (record.PhaseRow.ReviewedHead). With no session recorded, no review is the reviewer's, since
// nothing recorded says one is: the outbox makes the reviewer's claim with none, and the claim
// holds none until the reviewer's agent registers, nor again after its session is forgotten until
// the next one registers. A review-App review that comes then waits (RefusedWhileNoSession).
func (e *Engine) byReviewer(review intake.PullRequestReview, reviewerSession string) bool {
	return e.byReviewApp(review.Author) && reviewerSession != "" && review.LegionSession() == reviewerSession
}

// DecidesRound says whether review may decide a review round: it is the reviewer's own review-App
// session (byReviewer, with reviewerSession as ReviewerSession reads it), or its author has write
// access or higher to the repository, which intake read from GitHub before the fact reached this
// transaction (intake.ResolveAuthorCanWrite, for a webhook's review and the daemon's own read of a
// pull request's reviews alike). On a public repository any account can review a pull request, so
// anyone else's review decides nothing. GitHub's 404, or a 403 that is not its rate limit, reads as
// no write access; any other failed read is retried before the review reaches here. A review-App
// review that is not the reviewer's own session decides nothing either, in the reviewer's first
// round as in every later one: it is set aside, not counted as a writer's - the daemon never asks
// GitHub about the review App's own login (daemon's reviewerCanWrite) - or dropped as a
// stranger's. It is the half of the whole judgement (RefusesRound) that answers for who wrote a
// review. A refusal it leaves stands at every head (RefusedAtEveryHead), since an account's
// standing and a session's claim are not things the record's next head changes, save one: a
// review-App review that comes while the reviewer's claim records no session waits
// (RefusedWhileNoSession), since the session the claim records later says whose it is.
func (e *Engine) DecidesRound(review intake.PullRequestReview, reviewerSession string) bool {
	return e.byReviewer(review, reviewerSession) || review.AuthorCanWrite
}

// RoundRefusal is RefusesRound's answer: why a review must not decide a review round, and how long
// that refusal stands. Both places that judge a review must know how long one stands - the webhook
// path keeps on the reviewer's row only a refusal the round could still be spared (review), and
// the daemon's read of GitHub's list remembers only one that will stand on the read after it
// (daemon's reviewToApply) - and they read it here rather than judging the review a second time.
type RoundRefusal struct {
	// Reason is the whole of why the review must not decide the round, "" when nothing refuses it.
	Reason string
	// Lasts is how long the refusal stands, read only where Reason is not "".
	Lasts RefusalLasts
}

// RefusalLasts is how long a refusal of a review stands (RoundRefusal.Lasts), one of its three
// values. The zero value is none of them, so a refusal whose writer names no Lasts stands at no
// head: the reviewer's row keeps nothing of it (review), and the daemon's read does not remember
// it (daemon's reviewToApply).
type RefusalLasts int

const (
	// RefusedAtThisHead is a refusal at the head the record holds now and no further: a review-App
	// review refused for the head its footer names, since the head the record holds changes. It is
	// the one refusal the reviewer's row keeps for the stuck notice (review), as a decision the
	// round could still have had, and the next read of the pull request's reviews judges the review
	// again at the head the record holds then (daemon's reviewToApply).
	RefusedAtThisHead RefusalLasts = iota + 1
	// RefusedAtEveryHead is a refusal that stands whatever the record comes to hold: who wrote the
	// review (DecidesRound), and a person's review read from GitHub's list, whose commit_id is
	// GitHub's own and moves with the pull request. It is no decision the round lost, so the
	// reviewer's row keeps nothing of it, and the daemon's read remembers it (reviewToApply).
	RefusedAtEveryHead
	// RefusedWhileNoSession is the refusal of a review App's review only because the reviewer's
	// claim records no session yet, so that nothing recorded says whether it is the reviewer's own:
	// the review waits. It is no decision the round lost, so the reviewer's row keeps nothing of it
	// for the stuck notice (review), and it does not stand at every head: the next read of the pull
	// request's reviews (daemon's reviewToApply) judges it again by the session recorded then.
	RefusedWhileNoSession
)

// RefusesRound is the whole of why review, one that decides (intake.PullRequestReview.Decides),
// must not decide pr's round, a RoundRefusal with no reason when nothing refuses it: who wrote it
// (DecidesRound, with reviewerSession as ReviewerSession reads it), then the head it says it read
// (refusesRound), where besideFix, the commit the running review step started at beside a fix of
// its task as ReviewBesideFix reads it, decides beside pr's head. A review-App review judged while
// reviewerSession is "" waits (RefusedWhileNoSession). Two places judge a review - this engine,
// for the review a webhook delivers, and the daemon's read of GitHub's list of a pull request's
// reviews (daemon's reviewToApply), which applies only a review this would take - and both ask
// this one judgement, each with the commit the review step started at beside a fix
// (ReviewBesideFix), so neither judges by a narrower rule than the other, and neither asks a
// second one to learn how long a refusal stands: the answer carries that (RoundRefusal.Lasts).
func (e *Engine) RefusesRound(review intake.PullRequestReview, pr record.PullRequest, reviewerSession, besideFix string) RoundRefusal {
	if !e.DecidesRound(review, reviewerSession) {
		switch {
		case !e.byReviewApp(review.Author):
			return RoundRefusal{Reason: "its author is neither the review App nor an account with write access to the repository", Lasts: RefusedAtEveryHead}
		case reviewerSession == "":
			return RoundRefusal{Reason: "the reviewer's claim records no session, so the next read of the pull request's reviews judges it again", Lasts: RefusedWhileNoSession}
		}
		return RoundRefusal{Reason: "the review App submitted it from a session that is not the reviewer's", Lasts: RefusedAtEveryHead}
	}
	return e.refusesRound(review, pr, besideFix)
}

// refusesRound is the second half of that judgement (RefusesRound): why a review that decides
// (intake.PullRequestReview.Decides) and that DecidesRound counts must still not decide pr's
// round, a RoundRefusal with no reason when nothing refuses it. The whole rule, in this order:
//
//   - A review the daemon read from GitHub's list of pr's reviews
//     (intake.PullRequestReview.ReadFromList) that the review App did not submit decides nothing,
//     at every head the record can come to hold. The list answers with GitHub's own commit_id for
//     every review it holds, and that id moves to the pull request's current head
//     (dispatch://INFRA-1557), so a person's listed approval would stand for code it never read,
//     and no head the record reaches makes the list's answer evidence of the code it read. The
//     same person's review by webhook decides as it always has, on the commit_id the event
//     carried.
//   - A review the review App submitted, listed or by webhook, decides only when the head its
//     Legion footer names (intake.PullRequestReview.LegionHead) is pr's current head, compared
//     exactly, or besideFix, the commit the running review step started at where a fix of its
//     task ran beside it ("" for none, ReviewBesideFix), so its refusal stands at the head the
//     record holds now and no further. The footer is the review's own word for the code it read,
//     written in the body it was submitted with; no clock answers for a force push that puts an
//     earlier head back, and GitHub's commit_id for the review moves with the pull request. A
//     review step that started at X ends with the review of X, also after the fix beside it
//     pushed, since only the fix pushes while it runs.
//   - Every other review - a person's, delivered by its webhook - decides as it did before, save
//     that its approval ends the round only once the reviewer has completed it
//     (personApprovalRound).
func (e *Engine) refusesRound(review intake.PullRequestReview, pr record.PullRequest, besideFix string) RoundRefusal {
	if !e.byReviewApp(review.Author) {
		if review.ReadFromList {
			return RoundRefusal{Reason: "a person's review read from the list", Lasts: RefusedAtEveryHead}
		}
		return RoundRefusal{}
	}
	head := review.LegionHead()
	switch {
	case head == "":
		return RoundRefusal{Reason: "footer names no head", Lasts: RefusedAtThisHead}
	case head == pr.HeadSHA || head == besideFix:
		return RoundRefusal{}
	case besideFix != "":
		return RoundRefusal{Reason: fmt.Sprintf("footer names %s, not the head %s nor %s, the commit its review step started at beside a fix", head, pr.HeadSHA, besideFix),
			Lasts: RefusedAtThisHead}
	}
	return RoundRefusal{Reason: fmt.Sprintf("footer names %s, not the head %s", head, pr.HeadSHA), Lasts: RefusedAtThisHead}
}

// ReviewerSession is the session of pr's task's reviewer, the session a review-App review's Legion
// footer must name to be the reviewer's own (byReviewer), read on the pull request's task copy
// (pullRequestScope, reviewersClaim) as review reads it: "" when the issue has no record, the
// reviewer's claim has no row, or its session is empty, in which case no review-App review is the
// reviewer's, and each waits (RefusedWhileNoSession). The daemon's read of a pull request's
// reviews reads it before it judges one (RefusesRound), as review does, so both judge a review-App
// review alike, in the reviewer's first round as in every later one.
func (e *Engine) ReviewerSession(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (string, error) {
	recorded, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || recorded == nil {
		return "", err
	}
	s, err := pullRequestScope(ctx, e.store, tx, *recorded, pr)
	if err != nil {
		return "", err
	}
	_, session, err := e.reviewersClaim(ctx, tx, s)
	return session, err
}

// reviewersClaim reads this task's stored reviewer claim and the session its current launch holds.
func (e *Engine) reviewersClaim(ctx context.Context, tx pgx.Tx, s TaskScope) (claim.Token, string, error) {
	if !recordsSteps(s.issue) {
		return "", "", nil
	}
	token, err := e.taskWorkerOf(ctx, tx, s, claim.RoleReviewer)
	if err != nil || token == "" {
		return "", "", err
	}
	session, _, err := e.store.ClaimSession(ctx, tx, token)
	return token, session, err
}

// reviewersAnswer says whether fact is the reviewer's answer to a round it completed undecided: a
// review from the reviewer's own review-App session (byReviewer), more than answerSkew after the
// completion was applied. A review submitted before the completion but delivered after it is not,
// since the completion comes through the API and the review by webhook; nor is one with no
// submission time, or anyone else's, the review App's other sessions included.
func (e *Engine) reviewersAnswer(fact intake.PullRequestReview, reviewer record.PhaseRow, reviewerSession string) bool {
	return e.byReviewer(fact, reviewerSession) && fact.SubmittedAt.After(reviewer.CompletedAt.Add(answerSkew))
}

func (e *Engine) review(ctx context.Context, tx pgx.Tx, fact intake.PullRequestReview) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return intake.Result{}, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	issue := &s.issue
	resolvedIssue(ctx, issue.Key)
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return intake.Result{}, err
	}
	// The reviewer's entry is its run's, the run of its step where the task stands (entryRunOn).
	entry, err := e.entryRunOn(ctx, tx, *issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return intake.Result{}, err
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return intake.Result{}, err
	}
	own := pulls.own == pr
	// reviewerSession is the session of the reviewer's claim (reviewersClaim), "" when none is
	// recorded, in which case a review-App review waits (RefusedWhileNoSession). It is read only for
	// a review the review App submitted: no other author's review ever reaches the compare.
	var reviewerClaim claim.Token
	var reviewerSession string
	byApp := e.byReviewApp(fact.Author)
	if byApp {
		reviewerClaim, reviewerSession, err = e.reviewersClaim(ctx, tx, s)
		if err != nil {
			return intake.Result{}, err
		}
	}
	// The reviewer's answer tells whenever it leaves the round stuck; any other review, only when it
	// changes how the round is stuck, as weighRound weighs the round it found.
	before, by := round{}, byAnswer
	reviewerAnswered := e.reviewersAnswer(fact, reviewer, reviewerSession)
	if !reviewerAnswered {
		if before, err = e.weighRound(ctx, tx, s, reviewer, pulls); err != nil {
			return intake.Result{}, err
		}
		by = byOtherReview
	}
	state := strings.ToLower(fact.State)
	decides := fact.Decides()
	// A review written while the next round waits for its agent is consumed, so ending that wait
	// cannot let the review decide a later round. Entry and time fences read the stored run.
	if decides {
		if why, seen := earlierRound(fact, entry, byApp, s.walk.Wait); why != "" {
			e.logOnCommit(ctx, "workflow: a review of a round that is over decides nothing: "+why, "issue", issue.Key, "pull_request", pr.Number,
				"author", fact.Author, "state", state, "submitted_at", fact.SubmittedAt, "footer_entry", fact.LegionEntry(),
				"entry", entry.Entry.Entry, "entry_raised_at", entry.StartedAt)
			if seen {
				return intake.Result{}, e.seeReview(ctx, tx, pr, fact)
			}
			return intake.Result{}, nil
		}
		if !reviewFresh(*pr, fact) {
			return intake.Result{}, nil
		}
	}
	refused := ""
	if decides {
		// besideFix is read only for a review the review App submitted: no other author's review is
		// held to the head its footer names.
		besideFix := ""
		if e.byReviewApp(fact.Author) {
			if besideFix, err = e.reviewBesideFix(ctx, tx, s); err != nil {
				return intake.Result{}, err
			}
		}
		if refusal := e.RefusesRound(fact, *pr, reviewerSession, besideFix); refusal.Reason != "" {
			args := []any{"issue", issue.Key, "pull_request", pr.Number, "author", fact.Author, "state", state,
				"footer_session", fact.LegionSession(), "reviewer_session", reviewerSession, "reviewer_claim", string(reviewerClaim),
				"footer_head", fact.LegionHead(), "head", pr.HeadSHA, "beside_fix", besideFix, "read_from_list", fact.ReadFromList,
				"body_truncated", fact.BodyTruncated}
			switch {
			case refusal.Lasts == RefusedWhileNoSession:
				e.warnOnCommit(ctx, "workflow: a review of the review App waits: "+refusal.Reason, args...)
			case e.byReviewApp(fact.Author):
				e.warnOnCommit(ctx, "workflow: a review decides nothing: "+refusal.Reason, args...)
			default:
				e.logOnCommit(ctx, "workflow: a review decides nothing: "+refusal.Reason, args...)
			}
			decides = false
			if refusal.Lasts == RefusedAtThisHead {
				refused = refusal.Reason
			}
		}
	}
	if !decides {
		// The stuck notice of a round nothing decided is built from the record when the reviewer
		// completes (reviewRound, stuckUndecided), which is after the refused review arrived, so
		// the refusal is kept for it to name: on the reviewer's row for the issue's own pull
		// request, and on a linked pull request's own decision for that one. It is written only
		// where no deciding decision is held, so a refusal reaching a round an approval already
		// decided cannot erase it, and it lives with that decision, which every entry into
		// reviewing clears (clearHandoff) before its start, and no review-App review writes one
		// while that start waits for its agent (earlierRound): no later round inherits the
		// refusal of an earlier one.
		switch {
		case refused == "":
		case own && (reviewer.Decision == nil || reviewer.Decision.State == ""):
			decision := reviewDecisionCopy(reviewer.Decision)
			decision.Refused = refused
			reviewer.Decision = &decision
			if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
				return intake.Result{}, err
			}
		case !own && pr.Linked && (pr.ReviewDecision == nil || pr.ReviewDecision.State == ""):
			decision := reviewDecisionCopy(pr.ReviewDecision)
			decision.Refused = refused
			pr.ReviewDecision = &decision
			if err := e.putPullRequest(ctx, tx, *pr); err != nil {
				return intake.Result{}, err
			}
			pulls = e.withPull(pulls, *pr)
		}
		_, err := e.settleReview(ctx, tx, s, reviewer, pulls, before, by, reviewerAnswered)
		return intake.Result{}, err
	}
	if err := e.seeReview(ctx, tx, pr, fact); err != nil {
		return intake.Result{}, err
	}
	// The decision belongs to the review round, not to the pull request's head: the round must
	// still know, when the reviewer completes, what the review decided, on which head, and what
	// it said for the next round's implementer. The round is open while the task stands in
	// reviewing, or at a join that holds the reviewer's step, a hold from either counted as
	// standing there (TaskScope.reviewRoundStands), since the retry puts it back there with the
	// reviewer's work kept. A review outside the round decides nothing and counts no round. An
	// approval is judged against the head it names when the review ends (classify.ApprovalStands).
	// Every review that gets here decides the round, and the only review-App review that does is
	// the reviewer's own (RefusesRound), so a review the review App did not submit is a person's,
	// whose approval waits for the reviewer's completion (reviewRound).
	if !s.reviewRoundStands() {
		return intake.Result{}, nil
	}
	decision := record.ReviewDecision{State: state, Body: fact.Body, Head: e.reviewHead(fact), Person: !byApp}
	ownDecided, err := e.decideEach(ctx, tx, &pulls, *pr, decision)
	if err != nil {
		return intake.Result{}, err
	}
	if ownDecided {
		if e.byReviewer(fact, reviewerSession) {
			if why := reviewedCommitStays(fact, entry); why != "" {
				e.logOnCommit(ctx, "workflow: the reviewer's own review moves no reviewed commit: "+why,
					"issue", issue.Key, "pull_request", pr.Number, "head", decision.Head, "footer_entry", fact.LegionEntry(), "entry", entry.Entry.Entry)
			} else if err := recordReview(ctx, tx, e.store, *issue, &reviewer, entry, decision.Head); err != nil {
				return intake.Result{}, err
			}
		}
		reviewer.Decision = &decision
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return intake.Result{}, err
		}
	}
	_, err = e.settleReview(ctx, tx, s, reviewer, pulls, before, by, reviewerAnswered)
	return intake.Result{}, err
}

// decideEach writes decision, a deciding review of pr, as the decision of each pull request of
// pulls it is of, and says whether that is the issue's own, whose decision the caller writes on the
// reviewer's row. A head shared by round members is one review of each; an excluded draft must
// not decide the round through another member's shared head.
// Each pull request gets a decision of its own, so a told mark written on one later is no other's.
func (e *Engine) decideEach(ctx context.Context, tx pgx.Tx, pulls *roundPulls, pr record.PullRequest, decision record.ReviewDecision) (bool, error) {
	inRound := mergesInRound(pr, e.roundsOwn(pulls.own, pr))
	shares := func(other record.PullRequest) bool {
		return e.samePullRequest(other, pr) || inRound && decision.Head != "" && other.HeadSHA == decision.Head
	}
	ownDecided := pulls.own != nil && shares(*pulls.own)
	for at := range pulls.others {
		other := pulls.others[at]
		if !shares(other) {
			continue
		}
		whole, err := e.pullRequest(ctx, tx, other.Repo, other.Number)
		if err != nil {
			return false, err
		}
		if whole == nil {
			continue
		}
		of := decision
		whole.ReviewDecision = &of
		if err := e.putPullRequest(ctx, tx, *whole); err != nil {
			return false, err
		}
		pulls.others[at] = *whole
	}
	return ownDecided, nil
}

// takeBackPushedDecision clears the decision of a review round pr holds of its own
// (record.PullRequest.ReviewDecision: the decision of a linked pull request, dispatch://INFRA-5910
// decision 7) once a push leaves it a decision of other code than the head.
func takeBackPushedDecision(pr *record.PullRequest) {
	if d := pr.ReviewDecision; d != nil && !classify.ApprovalStands(*pr, d.Head) {
		pr.ReviewDecision = nil
	}
}

// reviewedCommitStays is why review, a deciding review of the reviewer's own session (byReviewer)
// that its round has just taken, leaves the commit the reviewer read where it stands
// (record.PhaseRow.ReviewedHead), entry being the run of the reviewer's entry where the task stands
// (entryRunOn), and "" where the review moves it to the head its footer names. That head is never
// empty here: the round took the review, so RefusesRound gave no reason for it, and it refuses a
// review-App review whose footer names no head (refusesRound).
//
// A review moves the commit only when it is of the entry that stands. The reviewer's run holds the
// task of an entry (record.RunEntry.Task), which a new generation's clear empties until the next
// entry is raised (record.Store.ClearTreeGeneration, StartPromotedWorker), and the review's footer
// names that entry (intake.PullRequestReview.LegionEntry), the number every task the reviewer is
// given in reviewing ends with (reviewround.EntryLabel). The number is never reset and each entry
// raises it, so a review of an earlier entry - submitted before a re-admission and applied after
// it, however late, or before a carried hand-over's promotion and applied after it - names a number
// the run has left and moves nothing, and the first review of a new generation reads the whole
// change. No time is compared here: a review's submission time is GitHub's clock and an entry's is
// the daemon's, so the entry the footer names is what says whether the review read the round that
// stands. A run the store's upgrade filled from a row the entry upgrade filled
// (20261111225552_phase_entry) can hold no task, and a review of that round moves nothing. Where
// the commit stays, the cost is a next round that reads more: from an older commit, or the whole
// change. Who decides the round is not changed by any of this; a review of an earlier round decides
// nothing by a rule of its own (earlierRound), which compares those two clocks within answerSkew,
// and which review applies before this.
func reviewedCommitStays(review intake.PullRequestReview, entry record.Run) string {
	switch named := review.LegionEntry(); {
	case entry.Entry.Task == "":
		return "the reviewer's run holds no entry's task"
	case named == 0:
		return "its footer names no entry"
	case named != entry.Entry.Entry:
		return fmt.Sprintf("its footer names entry %d and the reviewer's run stands at entry %d", named, entry.Entry.Entry)
	}
	return ""
}

// earlierRound fences a review against the stored entry. A review-App review received during an
// agent wait is consumed, since it cannot be a review of the round that has not started. A
// person's decision during that wait remains valid. Other old reviews are judged again on replay
// by their submission time and footer, with answerSkew allowing the two clocks to differ.
// promotion raised the entry in the middle of it. A late review of an earlier round whose GitHub
// time runs ahead of the daemon's clock is taken by the same rule, and decides only when its
// footer names the pull request's current head (refusesRound).
func earlierRound(review intake.PullRequestReview, entry record.Run, byApp bool, wait record.StepWait) (why string, seen bool) {
	if byApp && wait == record.StepWaitAgent {
		return fmt.Sprintf("a step of its task waits for its agent, so no round has begun since the reviewer's run stood at entry %d, the round the review is of", entry.Entry.Entry), true
	}
	raised := entry.StartedAt
	if review.SubmittedAt.IsZero() || raised.IsZero() || !review.SubmittedAt.Before(raised.Add(-answerSkew)) {
		return "", false
	}
	if !byApp {
		return fmt.Sprintf("it was submitted at %s, before entry %d was raised at %s", review.SubmittedAt, entry.Entry.Entry, raised), false
	}
	if named := review.LegionEntry(); named != 0 && named != entry.Entry.Entry {
		return fmt.Sprintf("its footer names entry %d and it was submitted at %s, before entry %d was raised at %s",
			named, review.SubmittedAt, entry.Entry.Entry, raised), false
	}
	return "", false
}

// reviewFresh compares this review with the newest deciding review already consumed.
func reviewFresh(pr record.PullRequest, review intake.PullRequestReview) bool {
	return review.ID == 0 || review.Order().After(pr.ReviewSeen)
}

// seeReview records a consumed deciding review without changing the round.
func (e *Engine) seeReview(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, review intake.PullRequestReview) error {
	if review.ID == 0 || !reviewFresh(*pr, review) {
		return nil
	}
	pr.ReviewSeen = review.Order()
	return e.putPullRequest(ctx, tx, *pr)
}

// reviewHead is the head review read, which is the head its decision is recorded against and the
// head an approval of it is weighed at when the round ends (classify.ApprovalStands). The two
// sources differ because only one of them is the review's own word. A review the review App
// submitted names the head it read in its Legion footer (intake.PullRequestReview.LegionHead),
// which is why it decides the round at all (refusesRound); GitHub's commit_id for that same
// review is the pull request's head as GitHub holds it, and GitHub moves it onto each later head
// (dispatch://INFRA-1557). Recorded from commit_id, an approval of the head its footer names
// would stand for the head after it the moment that head arrived, approving code the reviewer
// never read. A person's review carries no footer, so it is recorded on the commit_id its
// webhook was delivered with, the head it decides on and the one GitHub had not yet moved.
func (e *Engine) reviewHead(review intake.PullRequestReview) string {
	if e.byReviewApp(review.Author) {
		return review.LegionHead()
	}
	return review.CommitID
}

// The fact that wrote a review-stuck notice, its summary.
const (
	byCompletion       = "the reviewer's completion"
	byAnswer           = "the reviewer's review"
	byOtherReview      = "a review that is not the reviewer's answer"
	byPush             = "a push"
	byDraft            = "GitHub's draft flag of the pull request"
	byMergeState       = "GitHub's merge state for the head"
	byMerge            = "the pull request's merge"
	byMergeStateUnread = "a read of GitHub's merge state for the head that failed"
)

// mergeStateUnread rechecks an approved round's merge-state deadline after a failed GitHub
// read. The failure gives no merge decision and does not release a technical handoff's
// deferred notice. Ignore failed reads of a closed pull request or a different head.
func (e *Engine) mergeStateUnread(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMergeStateUnread) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != fact.HeadSHA {
		return intake.Result{}, err
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return intake.Result{}, err
	}
	return intake.Result{}, e.reaskRound(ctx, tx, s, pr, *pr, byMergeStateUnread)
}

// roundOutcome is what a review round comes to after a fact (reviewRound).
type roundOutcome int

const (
	// roundOpen is a round still owed its reviewer's completion or its decision, or waiting on the
	// head a push is bringing; or an issue not in reviewing, since one held
	// from reviewing ends only once the retry restores it; or an approval that stands on the head
	// of a pull request closed without merging, which the architect decides (reviewRound).
	roundOpen roundOutcome = iota
	// roundApproved ends the round: its approval approves the head's code (classify.ApprovalStands),
	// and the merge state GitHub gave for that head is one the round ends on
	// (classify.MergeOutcomeOf), or the pull request has already merged at it. No CI verdict is
	// read: the reviewer reads the head's checks on GitHub before it approves, a settlement moves
	// no issue (dispatch://INFRA-714/spec R1), and the merger's enqueue answers the merge state at
	// merging.
	roundApproved
	// roundRejected ends the round: its reviewer requested changes, whether or not it has
	// completed (reviewRound).
	roundRejected
	// roundStuck is a round that nothing on its way will end (stuckCause): one its reviewer
	// completed without a decision of the head, or one whose approval GitHub will not merge from.
	roundStuck
)

// stuckCause is why a round that nothing on its way will end is stuck.
type stuckCause int

const (
	// stuckUndecided: no review decided it. A COMMENT decides nothing, and neither does a review in
	// any state but approved or changes_requested, nor one DecidesRound does not count.
	stuckUndecided stuckCause = iota + 1
	// stuckApprovedOtherCode: its approval is of a head whose code the current head may not carry.
	stuckApprovedOtherCode
	// stuckMergeState: its approval approves the head's code, and GitHub answers for that head,
	// whose own checks have all concluded, with a merge state the round waits on and is told of
	// (classify.MergeOutcome's told waits): behind its base, a draft, dirty with no second read
	// confirming it, blocked while GitHub holds a review request open on it, or blocked or unknown
	// while GitHub has answered its `mergeable` null past classify's floor or bound. Nothing the
	// daemon does moves it: GitHub's answer is about the head on the branch, and only a push that
	// earns the answer the base wants, the review GitHub asked for, or GitHub's own computation
	// changes it. This cause alone does not wait for the reviewer's completion, save for a person's
	// approval (record.ReviewDecision.Person), which waits for it first: the reviewer's approval
	// has already decided the round, and the completion is no part of what holds it.
	stuckMergeState
)

// round is reviewRound's account of a review round. A stuck round names its cause, the head it is
// stuck at, the merge state GitHub gave for that head, what held the head beside that state when
// the cause is stuckMergeState (a record.StuckHold, which the told mark keys a held head by), and
// what the architect, the reviewer and a restarted reviewer are told of it. waitsOnMergeState is
// the one thing the round is owed from outside the record: an approval that stands on the head
// with GitHub's answer for it not one that ends the round, which the daemon reads GitHub for
// (settleRound, daemon's readMergeState). It is set for the round that waits quietly and for the
// stuck one alike, since the state GitHub gives a head changes under it, and a read is the only
// thing that would ever say so. Which round that is, is classify.RoundWaitsOnMergeState, and which
// of the two it is, classify.MergeOutcomeOf: the engine and the state build read those rules, so
// the issue's view carries a mergeWait exactly for the rounds the daemon reads GitHub for.
// invalidated says at least one pull request needs another code review rather than only a later
// GitHub merge-state answer or the head of a push on its way. A wait on one pull request cannot
// hide a changed head on another. codeOnItsWay says the round holds an approval while a push is on
// its way (classify.CodeOnItsWay): the head the push brings decides that approval, so the round
// holds as it is, neither invalidated nor waiting on GitHub, until that head arrives.
type round struct {
	outcome           roundOutcome
	cause             stuckCause
	head              string
	state             record.MergeState
	hold              record.StuckHold
	reason            string
	waitsOnMergeState bool
	invalidated       bool
	codeOnItsWay      bool
	body              string
	other             *record.PullRequest
}

// decisionOf is the decision r is stuck on, row being the reviewer's row the round was judged on:
// row's own for a round of the issue's own pull request, and for a round of another pull request
// the round judges (round.other) the decision that pull request holds of its own
// (record.PullRequest.ReviewDecision).
func (r round) decisionOf(row record.PhaseRow) *record.ReviewDecision {
	if r.other == nil {
		return row.Decision
	}
	return r.other.ReviewDecision
}

// stuckAs says whether r is stuck in the same way as other: the same cause at the same head. A
// fact that is not the reviewer's own tells only when the round is stuck in a new way, so a second
// push classified late at the same head tells nothing. It is read for the two causes a review
// decides - the round nothing decided, and the approval of other code - and not for a round GitHub
// will not merge from, which is deduped against the mark the notice leaves on the decision instead
// (settleRound, told): other is recomputed from the record as the fact found it, so it remembers
// nothing of an answer GitHub gave and took back, and `behind`, `unknown`, `behind` would tell
// twice.
func (r round) stuckAs(other round) bool {
	return r.outcome == roundStuck && other.outcome == roundStuck &&
		r.cause == other.cause && r.head == other.head
}

// stuckMergeStateReason is what the architect and the reviewer are told of an approval standing
// on a head whose merge state the round waits on and is told of (outcome, one of
// classify.MergeOutcome's told waits, reviewRound): the head, the pull request, the state in
// GitHub's own spelling, what holds the head as the outcome names it - GitHub answering
// `mergeable` null for it read after read, or the review requests it holds open - every check run
// GitHub reported on that head with the conclusion it came to, and every commit status the record
// keeps for that head with its state (headChecks), which is the whole of what the daemon knows of
// the head's own CI. The outcome decides which hold is named, so this repeats none of
// classify.MergeOutcomeOf's conditions and reads no evidence that rule did not take as standing.
// There is always a run to name: the only caller builds this reason for a round it has already
// reported a head for, which it does only once GitHub has reported a check run on that head itself
// and every one of them has concluded (classify.ChecksConcludedOnHead), and that gate and
// headChecks read the same runs of the fence (classify.HeadRuns), so headChecks names at least the
// run the gate found.
//
// It names the head's own check runs rather than everything the settlement standing for the head
// reports, which can be the code head's below it: GitHub weighs the current head for the merge,
// so a name whose newest run ran on another head of the tree says nothing about why this head is
// held, and naming it here would read as a run GitHub made on this one.
//
// It ends with what ends the round at that head, which is classify.MergeOutcomeOf's
// MergeEndsRound spelled for a person. It says nothing of what clears the state: a push that earns
// what the base requires is one way, marking a draft ready for review another, and the requested
// review a third.
func stuckMergeStateReason(pr record.PullRequest, outcome classify.MergeOutcome) string {
	held := ""
	switch outcome {
	case classify.MergeWaitsToldNullMergeable:
		held = fmt.Sprintf(" GitHub has answered `mergeable` null for it on %d read(s) in a row since %s, and has not computed whether it merges cleanly into its base; the daemon reads it again.",
			pr.NullMergeableReads, pr.NullMergeableSince.UTC().Format(time.RFC3339))
	case classify.MergeWaitsToldReviewRequested:
		held = fmt.Sprintf(" GitHub holds %d review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet.", *pr.ReviewsRequested)
	}
	return fmt.Sprintf("the reviewer approved head %s on pull request %s, and GitHub reports that head %s rather than one it would merge.%s %s. The issue waits in reviewing until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open",
		pr.HeadSHA, prName(pr.Repo, pr.Number), pr.MergeState, held, headChecks(pr))
}

// mergesInRound excludes linked drafts, but keeps the task's own pull request.
func mergesInRound(pr record.PullRequest, own bool) bool {
	return !pr.Draft || own
}

// reviewRound judges the task's own pull request and ready linked pull requests.
// Drafts remain in pulls so withPull can restore their prior flags. roundAt
// opens the round in reviewing and at joins holding the reviewer's step.
func (e *Engine) reviewRound(at phase.Phase, row record.PhaseRow, pulls roundPulls) round {
	if at != phase.Reviewing {
		return round{}
	}
	r := e.pullRound(at, pulls.fixRuns, row, pulls.own, true)
	if r.outcome == roundRejected {
		return r
	}
	invalidated, onItsWay := r.invalidatesReport(), r.codeOnItsWay
	for i := range pulls.others {
		other := &pulls.others[i]
		if !mergesInRound(*other, false) {
			continue
		}
		o := e.pullRound(at, pulls.fixRuns, decisionRow(row, other.ReviewDecision), other, false)
		o.other = other
		invalidated = o.invalidatesReport() || invalidated
		onItsWay = o.codeOnItsWay || onItsWay
		switch {
		case o.outcome == roundRejected:
			return o
		case o.outcome == roundStuck && r.outcome != roundStuck,
			o.outcome == roundOpen && r.outcome == roundApproved:
			r = o
		}
	}
	r.invalidated, r.codeOnItsWay = invalidated, onItsWay
	return r
}

// invalidatesReport says whether this pull request's outcome takes back an already reported
// review. GitHub's merge-state wait leaves the code review and its completed handoff intact, and
// so does a push on its way, whose head decides the approval once it arrives.
func (r round) invalidatesReport() bool {
	return r.outcome != roundApproved && r.outcome != roundRejected && !r.waitsOnMergeState && !r.codeOnItsWay
}

// decisionRow is row, the reviewer's row, holding decision in place of its own: the row a round of
// one pull request other than the issue's own is judged on (pullRound).
func decisionRow(row record.PhaseRow, decision *record.ReviewDecision) record.PhaseRow {
	row.Decision = decision
	return row
}

// pullRound is the round of one pull request pr of a task whose round is judged at at
// (TaskScope.roundAt), judged on row, the reviewer's row or decisionRow of it; own says whether pr
// is the task's own (reviewRound), and fixRuns whether a fix of the issue runs (roundPulls.fixRuns).
// It judges nothing outside an open round.
func (e *Engine) pullRound(at phase.Phase, fixRuns bool, row record.PhaseRow, pr *record.PullRequest, own bool) round {
	if at != phase.Reviewing {
		return round{}
	}
	completed := row.Completed()
	decided := ""
	if row.Decision != nil {
		decided = row.Decision.State
	}
	if decided == "changes_requested" {
		return round{outcome: roundRejected, body: row.Decision.Body}
	}
	if pr == nil {
		return round{}
	}
	switch {
	case decided == "approved" && classify.ApprovalStands(*pr, row.Decision.Head):
		if held, approved := personApprovalRound(at, fixRuns, row, pr, pr.HeadSHA, own); !approved {
			return held
		}
		switch pr.State {
		case record.PullRequestClosed:
			return round{}
		case record.PullRequestMerged:
			return round{outcome: roundApproved}
		}
		// Only an open pull request is left, and only its round can wait on GitHub's answer. An
		// approval whose head GitHub answers a state the round ends on ends it here, and so does an
		// approval of a head held in a confirmed conflict, which waits on no answer of GitHub's,
		// since none changes until the base is merged forward: classify.RoundWaitsOnMergeState holds
		// for neither, whatever the merge state of the second.
		if !classify.RoundWaitsOnMergeState(at, false, fixRuns, row, pr) {
			return round{outcome: roundApproved}
		}
		outcome := classify.MergeOutcomeOf(*pr, e.now())
		if !outcome.Told() {
			return round{waitsOnMergeState: true}
		}
		return round{outcome: roundStuck, cause: stuckMergeState, head: pr.HeadSHA, state: pr.MergeState, hold: outcome.Hold(),
			waitsOnMergeState: true, reason: stuckMergeStateReason(*pr, outcome)}
	case decided == "approved" && classify.CodeOnItsWay(*pr):
		// A push is on its way from the head: the head it brings, not this one, decides whether
		// the approval stands (classify.ApprovalStands, ApprovalSetAside), so the round holds as it
		// is until that head arrives.
		return round{codeOnItsWay: true}
	case !completed:
		return round{}
	case decided == "":
		return round{outcome: roundStuck, cause: stuckUndecided, head: pr.HeadSHA, reason: undecidedReason(row, *pr)}
	case classify.ApprovalSetAside(*pr, row.Decision.Head):
		return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.HeadSHA,
			reason: fmt.Sprintf("the reviewer approved %s on pull request %s, which does not approve head %s: a push since may have changed code, so only an APPROVE of %s or a REQUEST_CHANGES ends the round",
				row.Decision.Head, prName(pr.Repo, pr.Number), pr.HeadSHA, pr.HeadSHA)}
	}
	return round{}
}

// personApprovalRound is the one rule of a person's approval (record.ReviewDecision.Person), row
// being the reviewer's row holding an approval of of, the head the approval must be of: pr's head,
// or the commit the running review step started at beside a fix of its task (ReviewBesideFix), in a
// round judged at at (TaskScope.roundAt), fixRuns saying a fix of the issue runs. An agent can
// submit an approval on a person's account, and nothing in the review tells it from the person's
// own, so a round it ended could take a head the reviewer never approved to acceptance, or to the
// retro and the merge where no acceptance step follows. So the approval ends the round only once
// the reviewer has completed it (record.PhaseRow.HandoffCommit), whatever the pull request's state.
// For the task's own pull request (own), the completion must name of; for a linked pull request
// the completion need not name the linked head. Until the completion the round waits, and the
// reviewer's own review, submitted after the person's, is the newest deciding review and decides
// the round in its place (review). A completion at another head, or at none, leaves an own round
// stuck on code the reviewer has not read (stuckApprovedOtherCode, personApprovalUnreadReason), so
// the architect asks it for a review of of.
//
// It answers approved for an approval that is no person's, and for a person's once the reviewer
// has completed under those rules: the caller then weighs it as any approval of of. Otherwise it
// answers the round the approval leaves: waiting, on GitHub's answer for the head too where the
// approval stands there (classify.RoundWaitsOnMergeState), or stuck.
func personApprovalRound(at phase.Phase, fixRuns bool, row record.PhaseRow, pr *record.PullRequest, of string, own bool) (round, bool) {
	switch {
	case !row.Decision.Person:
		return round{}, true
	case !row.Completed():
		return round{waitsOnMergeState: classify.RoundWaitsOnMergeState(at, false, fixRuns, row, pr)}, false
	case own && row.HandoffCommit != of:
		return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.HeadSHA, reason: personApprovalUnreadReason(row, *pr, of)}, false
	}
	return round{}, true
}

// roundPulls keeps the task's own pull request (scopePullRequestRow), nil for none, and each open
// linked pull request for the task that works the links (worksLinks). Drafts stay among others:
// reviewRound skips them, but withPull needs their place to restore the flag before a fact.
// fixRuns says a fix of the issue runs (record.Issue.RunningFix), read where the round's pulls are
// read (roundPullsOn), so an approval GitHub holds blocked beside the fix waits on nothing it
// tells (classify.RoundWaitsOnMergeState).
type roundPulls struct {
	own     *record.PullRequest
	others  []record.PullRequest
	fixRuns bool
}

// worksLinks says whether s's task works the pull requests its issue links: the task that merges
// (record.StoredPlan.MergingTask), on whose scope every fact of a linked pull request that no task
// holds is read (pullRequestScope), and the one task of a run with no plan rows. The round of any
// other task judges its own pull request alone.
func worksLinks(s TaskScope) bool {
	if s.plan == nil {
		return true
	}
	merging, _ := s.plan.MergingTask()
	return s.walk.Task == merging
}

// roundPullsOn reads linked candidates for the task that works the links while
// its review round stands, including holds and joins. Drafts remain candidates
// so withPull can judge a fact against their prior flags.
func (e *Engine) roundPullsOn(ctx context.Context, tx pgx.Tx, s TaskScope, own *record.PullRequest) (roundPulls, error) {
	pulls := roundPulls{own: own, fixRuns: s.issue.RunningFix > 0}
	if !worksLinks(s) || !s.reviewRoundStands() {
		return pulls, nil
	}
	scoped, err := e.issuePullRequests(ctx, tx, s.issue, own)
	if err != nil {
		return roundPulls{}, err
	}
	pulls.others = scoped.scoped
	return pulls, nil
}

// roundPullsAt is roundPullsOn for a fact of pr, a pull request of s's issue as the fact's handler
// read it: pr is the round's own pull request where it is the own pull request of s's task
// (roundsOwn; the same pointer, so a write of the handler's is the round's), and takes the place
// of its row among the others where it is one of them (withPull).
func (e *Engine) roundPullsAt(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (roundPulls, error) {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return roundPulls{}, err
	}
	if e.roundsOwn(own, *pr) {
		own = pr
	}
	pulls, err := e.roundPullsOn(ctx, tx, s, own)
	if err != nil {
		return roundPulls{}, err
	}
	if own == pr {
		return pulls, nil
	}
	return e.withPull(pulls, *pr), nil
}

// roundsOwn says whether pr is the round's own pull request, own being the own pull request of the
// round's task as the record's rule reads it (scopePullRequestRow): pr is, where it is own, and
// where the rule reads no own pull request of the task and the issue does not link pr; a pull
// request the issue links is never the round's own unless it is the task's own.
func (e *Engine) roundsOwn(own *record.PullRequest, pr record.PullRequest) bool {
	if own == nil {
		return !pr.Linked
	}
	return e.samePullRequest(*own, pr)
}

// withPull is pulls with pr in the place of the pull request it is: the issue's own, or one of the
// others, which keep their order; pulls as they are where pr is none of them.
func (e *Engine) withPull(pulls roundPulls, pr record.PullRequest) roundPulls {
	if pulls.own != nil && e.samePullRequest(*pulls.own, pr) {
		pulls.own = &pr
		return pulls
	}
	others := slices.Clone(pulls.others)
	for at := range others {
		if e.samePullRequest(others[at], pr) {
			others[at] = pr
		}
	}
	pulls.others = others
	return pulls
}

// personApprovalUnreadReason is what the architect is told of a round a person's approval
// (record.ReviewDecision.Person) decides once the reviewer has completed it at another head than
// of, or at none (personApprovalRound): that a person approved, that the reviewer has not read the
// code the person approved, and that only the reviewer's own APPROVE of of, the head whose review
// ends the round, or a REQUEST_CHANGES ends it. Where of is not pr's head, it is the commit the
// review step started at beside a fix, and the reason says so.
func personApprovalUnreadReason(row record.PhaseRow, pr record.PullRequest, of string) string {
	completedAt := row.HandoffCommit
	if completedAt == "" {
		completedAt = "no head"
	}
	ends := of
	if of != pr.HeadSHA {
		ends += ", the commit its review step started at beside a fix,"
	}
	return fmt.Sprintf("a person approved head %s on pull request %s, and the reviewer completed its round at %s, so it has not read the approved code: only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round",
		row.Decision.Head, prName(pr.Repo, pr.Number), completedAt, ends)
}

// undecidedReason is what the architect is told of a round its reviewer completed with no review
// that decided it (stuckUndecided): what would end the round, and, when the daemon set a review
// aside that would otherwise have decided it, why it did (record.ReviewDecision.Refused).
func undecidedReason(row record.PhaseRow, pr record.PullRequest) string {
	reason := fmt.Sprintf("the reviewer completed its round on pull request %s with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own session as the review App (its Legion footer naming the session recorded on the reviewer's claim, and naming %s as the head it read: a review-App review whose footer names no head, or another head, is set aside and decides nothing, since GitHub's commit_id for a review moves with the pull request), and a COMMENT decides nothing",
		prName(pr.Repo, pr.Number), pr.HeadSHA, pr.HeadSHA)
	if row.Decision != nil && row.Decision.Refused != "" {
		reason += "; a review that would otherwise have decided this round was set aside - " + row.Decision.Refused
	}
	return reason
}

// weighRound is what s's review round comes to, row being its reviewer's and pulls its pull
// requests: reviewRound, save for an approval of the commit the running review step started at
// beside a fix of its task (ReviewBesideFix) where it does not stand at the open pull request's
// head, which the fix's push moved or is moving. Such an approval ends the own round as approved:
// the review step that started at X ends with the review of X, and what runs after the fix is the
// fix's way (besideFix). A person's approval of X (record.ReviewDecision.Person) is weighed by the
// rule of a person's approval at X (personApprovalRound), as a person's approval of the head is at
// the head: it waits for the reviewer's completion at X, and a completion at another head leaves
// the round stuck, its reason naming X as the head whose review ends it, whether or not more of
// the fix's code is on its way. An approval of the head itself is weighed as every approval is.
// Linked pull requests still need their own decisions at their own heads, a draft among them
// judged by no round (mergesInRound). The round is judged at the task's own round phase
// (TaskScope.roundAt).
//
// It is the one rule settleRound weighs the round by, and every caller of settleRound weighs the
// round its fact found (before) by it as well, so the two never part: while the fix's code is on
// its way reviewRound finds no stuck round, and a before weighed by it alone would have a push of
// the fix tell again the round stuck at a head the architect was told of.
func (e *Engine) weighRound(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pulls roundPulls) (round, error) {
	at, pr := s.roundAt(), pulls.own
	if at != phase.Reviewing || pr == nil || pr.State != record.PullRequestOpen ||
		row.Decision == nil || row.Decision.State != "approved" || classify.ApprovalStands(*pr, row.Decision.Head) {
		return e.reviewRound(at, row, pulls), nil
	}
	beside, err := e.reviewBesideFix(ctx, tx, s)
	if err != nil {
		return round{}, err
	}
	if beside == "" || row.Decision.Head != beside {
		return e.reviewRound(at, row, pulls), nil
	}
	r, approved := personApprovalRound(at, pulls.fixRuns, row, pr, beside, true)
	if approved {
		r = round{outcome: roundApproved}
	}
	for i := range pulls.others {
		other := &pulls.others[i]
		if !mergesInRound(*other, false) {
			continue
		}
		o := e.pullRound(at, pulls.fixRuns, decisionRow(row, other.ReviewDecision), other, false)
		o.other = other
		switch {
		case o.outcome == roundRejected:
			return o, nil
		case o.outcome == roundStuck && r.outcome != roundStuck,
			o.outcome == roundOpen && r.outcome == roundApproved:
			r = o
		}
	}
	return r, nil
}

// implementationReady moves issue from implementing to its task's next step (testing, in the
// default steps) on the implementer's completion of
// the round that row records, once the pull request pr is recorded open or merged
// (TriggerImplementationReady: a record closed without merging, or none, moves nothing). It
// reads no CI result: a settlement that arrived while the implementer worked moved nothing and
// moves nothing now, since the roles were told what it said when it arrived (checks). A pull
// request event moves the issue on a completion recorded before it only through
// heldImplementationReady.
func (e *Engine) implementationReady(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest) error {
	return e.transition(ctx, tx, s, TriggerImplementationReady, record.TaskPlace{}, row, pr, moveWhy{})
}

// heldImplementationReady moves s's task on the completion its implementer's row holds, the row
// read on s (phaseRowOn), once a pull request event leaves pr, the pull request it recorded, whose
// scope s is (pullRequestScope), at that completion's commit (record.PhaseRow.HandoffCommit, the
// head its handoff record names), which the next step's task names. Such a completion was taken
// while the record held no pull request it moves on: none, one closed without merging, or, for a
// completion the route applied with GitHub unread (api's implementationPullRequest), one open at
// another head (handoff). A pull request opened, reopened or moved to another head moves nothing:
// the completion waits for one at its own commit, or for the implementer's next completion. tells
// is whether a pull request open at another head is told to the architect
// (tellPullRequestAtAnotherHead, on the stored issue held by s): for each event that brought pr's head
// to the record, an opened, a reopen or a synchronize that moved the head, so the architect is
// told each time the pull request opens or reopens, or its head moves, at a head other than the
// completion's commit, a head already told among them, while a synchronize that moves nothing
// tells nothing; and not for the opened the completion route applies for its own read
// (intake.PullRequestOpened.ForCompletion), whose completion follows in the same request and
// decides the issue.
func (e *Engine) heldImplementationReady(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, tells bool) error {
	row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleImplementer)
	if err != nil || !row.Completed() {
		return err
	}
	if row.HandoffCommit == pr.HeadSHA {
		return e.implementationReady(ctx, tx, s, row, pr)
	}
	if tells && pr.State == record.PullRequestOpen {
		return e.tellPullRequestAtAnotherHead(ctx, tx, s, row, *pr)
	}
	return nil
}

// settleRound acts on what the review round of s's task comes to (weighRound, with row its
// reviewer's and pulls the pull requests of its round as the fact left them), and says whether it
// moved the issue. An ended round moves on, its request for changes back to the first step of the
// type implementation before the reviewer's; a stuck round is told to the architect, in a notice
// whose summary is by, the fact that wrote it. A technical handoff can defer its notice to a decisive
// read or the deadline (finishDeferredReview). Other undecided or mismatched reviews use the prior
// round for deduplication (stuckAs), weighed by weighRound too.
//
// A round GitHub will not merge from (stuckMergeState) is the one cause the reviewer cannot
// decide, and the whole of its path - its own dedup, its own message to the reviewer, a notice
// with no topic - is tellStuckMergeState's, which this asks for once.
func (e *Engine) settleRound(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pulls roundPulls, before round, by string) (bool, error) {
	return e.settleReview(ctx, tx, s, row, pulls, before, by, false)
}

func (e *Engine) settleReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pulls roundPulls, before round, by string, reviewerAnswered bool) (bool, error) {
	issue, at := s.issue, s.at()
	r, err := e.weighRound(ctx, tx, s, row, pulls)
	if err != nil {
		return false, err
	}
	// At a join (tester+reviewer), the round's end, an approval or a request for changes, is the
	// review step's report, which moves the task once each step of the join has reported
	// (reportJoined).
	joined := s.walk.joinedPlace(claim.RoleReviewer)
	if joined > 0 && r.invalidated {
		task, _ := s.plan.TaskOf(s.walk.Task)
		if slices.Contains(task.JoinReported, joined) {
			// A later fact can invalidate a review after every agent reported. Recheck the
			// barrier on the original join scope, so only its stale reviewer starts again.
			return false, e.settleJoin(ctx, tx, s, pulls.own)
		}
	}
	switch r.outcome {
	case roundRejected:
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return false, err
		}
		if s.plan != nil && s.plan.TaskAttestations && !s.plan.Implements(s.walk.Task) {
			ready, err := e.rejectedAttestation(ctx, tx, s, row)
			if err != nil || !ready {
				return false, err
			}
		}
		if joined > 0 {
			return true, e.reportJoined(ctx, tx, s, joined, 0, pulls.own)
		}
		return true, e.transition(ctx, tx, s, TriggerReviewRejected, record.TaskPlace{}, row, pulls.own, moveWhy{Reason: r.body})
	case roundApproved:
		ready, err := e.approveAttestation(ctx, tx, s, row)
		if err != nil || !ready {
			return false, err
		}
		if joined > 0 {
			return true, e.reportJoined(ctx, tx, s, joined, 0, pulls.own)
		}
		return true, e.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, pulls.own, moveWhy{})
	case roundStuck:
		if r.cause == stuckMergeState {
			return false, e.tellStuckMergeState(ctx, tx, s, row, r, by)
		}
		stuckPR := pulls.own
		if r.other != nil {
			stuckPR = r.other
		}
		if r.cause == stuckUndecided && stuckPR != nil && !reviewerAnswered {
			if row.Decision != nil && row.Decision.DeferredStuck != nil {
				if deferredReviewOf(row, stuckPR) != nil {
					return false, nil
				}
				// A different head cannot carry the earlier head's deadline back into this round.
				if err := e.clearDeferredReview(ctx, tx, row); err != nil {
					return false, err
				}
			}
			if classify.ReviewedConflictingHead(&row, stuckPR) {
				if _, owed := record.OwedMergeForward(*stuckPR, issue, nil, at); owed {
					return false, nil
				}
			}
		}
		if r.stuckAs(before) {
			return false, nil
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return false, err
		}
		return false, e.tellStuckReview(ctx, tx, s, r, by)
	}
	return false, nil
}

// tellStuckMergeState tells the architect and the reviewer of the one stuck cause a review
// cannot decide: an approval of the head's code that GitHub answers for with a merge state it
// would not merge from (stuckMergeState). It is the whole of that cause's path through
// settleRound, which the rest of the function shares nothing with but the notice it ends in -
// the dedup is against another thing, the reviewer is told as well as the architect, and the
// notice names no topic - so settleRound asks which cause this is once and leaves it here.
//
// It is deduped against the findings already told for the head (told, toldFindings), whose rule
// record.ReviewDecision's ToldStuck states, and it appends its own finding to those, so a decision
// an earlier release marked keeps the finding it told. The mark is written with the notice, so a
// notice linger holds (record.TreeLingers) leaves none and the head is told when the tree runs
// again.
//
// The reviewer's own message is a role message (record.RoleMessage, the way the daemon reaches a
// role holder with something to read): the reviewer approved that head and would otherwise watch
// a round it decided go nowhere, and it is the role reading the head's checks on GitHub, which
// is where what the notice names is answered. The architect's notice names no role topic, since
// no decision of the reviewer's would move this round.
// Only an issue with a reviewer claim sends the role message.
func (e *Engine) tellStuckMergeState(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, r round, by string) error {
	issue := s.issue
	d := r.decisionOf(row)
	if told(r, d) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	var reviewer claim.Token
	if recordsSteps(issue) {
		var err error
		reviewer, err = e.taskWorkerOf(ctx, tx, s, claim.RoleReviewer)
		if err != nil {
			return err
		}
	}
	if reviewer != "" {
		if err := e.enqueue(ctx, tx, issue.Key, record.RoleMessage{Role: string(reviewer),
			Body: "The round you approved is stuck: " + r.reason + "."}); err != nil {
			return err
		}
	}
	findings := toldFindings(d, r.head)
	d.ToldStuckHead, d.ToldStuckState = r.head, r.state
	d.ToldStuck = append(findings, toldFinding(r))
	if err := e.markStuckTold(ctx, tx, row, r); err != nil {
		return err
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing,
		Summary: by, Reason: r.reason})
}

// markStuckTold writes the told mark tellStuckMergeState has set on the decision r is stuck on
// (round.decisionOf): on row, the reviewer's row, where r is of the issue's own pull request; on
// the row of the other pull request r is of otherwise (round.other), read whole so the write keeps
// what it remembers of its settled heads, and nothing where the record no longer holds it.
func (e *Engine) markStuckTold(ctx context.Context, tx pgx.Tx, row record.PhaseRow, r round) error {
	if r.other == nil {
		return e.store.PutPhase(ctx, tx, row)
	}
	pr, err := e.pullRequest(ctx, tx, r.other.Repo, r.other.Number)
	if err != nil || pr == nil {
		return err
	}
	pr.ReviewDecision = r.decisionOf(row)
	return e.putPullRequest(ctx, tx, *pr)
}

// told checks only the findings already sent for an approved review that GitHub cannot
// merge (tellStuckMergeState).
func told(r round, d *record.ReviewDecision) bool {
	return slices.Contains(toldFindings(d, r.head), toldFinding(r))
}

// toldFindings is every finding d has told for head, the one rule both told and the writer in
// tellStuckMergeState read (record.ReviewDecision's ToldStuck): none for another head or no
// decision; for a decision an earlier release marked, which holds no list, its ToldStuckState as
// the one finding, so the writer's next append keeps it rather than forgetting it; and the list
// otherwise.
func toldFindings(d *record.ReviewDecision, head string) []record.StuckTold {
	switch {
	case d == nil || d.ToldStuckHead != head:
		return nil
	case len(d.ToldStuck) == 0 && d.ToldStuckState != "":
		return []record.StuckTold{{State: d.ToldStuckState}}
	}
	return d.ToldStuck
}

// toldFinding is the finding a stuck round's notice tells (record.StuckTold): its hold, when one
// holds the head, or else its merge state.
func toldFinding(r round) record.StuckTold {
	if r.hold != "" {
		return record.StuckTold{Hold: r.hold}
	}
	return record.StuckTold{State: r.state}
}

// askMergeState asks the daemon to read GitHub's merge state for the pull request fact is of,
// when the fact owes that read (mergeStateOwed, Config.ReadMergeState): the round the fact has
// just been applied to waits for GitHub's answer, a technical review is recorded at a confirmed
// conflict, the fact moves the head of an active issue's open pull request, a CI settlement
// names another head than the record holds, or a settlement of the recorded head owes a read
// by settlementRedecidesConflict.
// It is the engine's own account of what the round is owed rather than a second reading of
// the record beside it, and it runs on the commit, so the fact's transaction waits for no GitHub
// call.
//
// Every fact that can change GitHub's answer asks, and the list is this function's switch rather
// than calls spread through the handlers: pull request events, a push, a review, a CI settlement,
// a reviewer's completion, and a push to the base.
// It names a head move for an opened or reopened pull request, a synchronize, and a CI settlement
// of a head the record does not hold. A push to the branch leaves its head move to its synchronize
// (its case says why the push is not one). Apply calls it once, after the handler,
// so a handler's own early return cannot drop the read and no handler recomputes the round
// settleRound has just computed (dispatch://INFRA-714 R3). GitHub's own answer does not ask - the
// fact a read applies is mergeability, and a read that asked for another would read the same head
// for as long as GitHub kept answering the same way. What a read answers is the ladder's to decide
// (daemon's mergeStateLadder), and the next fact of the issue asks again.
//
// A base push is the one fact of many pull requests, and the one this leaves alone: its handler
// walks the open pull requests recorded on the base once, and asks for their reads as one batch
// inside that walk (basePush, Config.ReadBaseMergeStates), since the record it overwrites as it
// goes is what tells a redelivered push from a first delivery.
//
// The pull request is read as its row alone, by branch, number or the completed run's StepRef.
func (e *Engine) askMergeState(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	if e.cfg.ReadMergeState == nil {
		return nil
	}
	var prs []record.PullRequest
	var pr *record.PullRequest
	var err error
	cause, settled := causeOther, ""
	switch fact := fact.(type) {
	case intake.PullRequestOpened:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
		cause = causeMove
	case intake.PullRequestBranchReadDone:
		for _, opened := range fact.Open {
			found, readErr := e.pullRequestRow(ctx, tx, opened.Repo, opened.Number)
			if readErr != nil {
				return readErr
			}
			if found != nil {
				prs = append(prs, *found)
			}
		}
		cause = causeMove
	case intake.PullRequestSynchronized:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
		cause = causeMove
	case intake.Push:
		prs, err = e.pullRequestRowsOnBranch(ctx, tx, fact.Repo, fact.Branch)
	case intake.PullRequestChecks:
		// The listener settles a head only once every check it observed there is terminal.
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
		cause = causeChecksSettled
		settled = fact.HeadSHA
	case intake.PullRequestReview:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	case intake.PullRequestReviewRequests:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	case intake.PullRequestDraft:
		pr, err = e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	case intake.HandoffComplete:
		if fact.Role != claim.RoleReviewer {
			return nil
		}
		pr, err = e.completedPullRequestRow(ctx, tx, fact)
	case intake.BasePush:
		return nil
	default:
		return nil
	}
	if err != nil {
		return err
	}
	if pr != nil {
		if settled != "" && settled == pr.HeadSHA {
			cause = causeHeadSettled
		}
		prs = append(prs, *pr)
	}
	for at := range prs {
		owed, issue, err := e.mergeStateOwed(ctx, tx, &prs[at], cause)
		if err != nil {
			return err
		}
		if owed {
			hasFix, err := e.pullRequestHasFix(ctx, tx, issue, prs[at])
			if err != nil {
				return err
			}
			read := keyOf(prs[at])
			store.OnCommit(ctx, func() { e.cfg.ReadMergeState(read, hasFix) })
		}
	}
	return nil
}

// pullRequestHasFix says whether the task pr is read on (pullRequestScopeIn: the task whose branch
// it is on, or the task that merges for a branch no one task holds) has a fix (record.Store.
// LatestFix), which scopes a climb's bounded retries after a failed read of the record (daemon's
// climbMergeState). An issue the record does not hold, a run with no plan rows and a plan with no
// one task that merges have none.
func (e *Engine) pullRequestHasFix(ctx context.Context, tx pgx.Tx, issue *record.Issue, pr record.PullRequest) (bool, error) {
	if issue == nil {
		return false, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return false, err
	}
	s, err := pullRequestScopeIn(*issue, stored, pr)
	if err != nil || !s.walk.Stored {
		return false, nil
	}
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, s.walk.Task)
	return fix != nil, err
}

// completedPullRequestRow is the row alone of the pull request of the run a completion completed:
// the row of the task the completion is read on (completionScope: the task the route named, else the
// task of the run its claim runs), among each task's rows (scopePullRequestRow), the issue's own row
// for an issue with no plan rows; nil for an issue the record does not hold and a completion of no
// step of the plan.
func (e *Engine) completedPullRequestRow(ctx context.Context, tx pgx.Tx, fact intake.HandoffComplete) (*record.PullRequest, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return nil, err
	}
	s, ok, err := e.completionScope(ctx, tx, *issue, fact)
	if err != nil || !ok {
		return nil, err
	}
	return e.scopePullRequestRow(ctx, tx, s)
}

// mergeStateCause is what a fact that can change GitHub's answer did to the pull request it is
// of, which mergeStateOwed weighs whether the fact owes a read of the merge state by:
// askMergeState names it from the fact, and basePush names a move.
type mergeStateCause int

const (
	// causeOther moves neither the head nor the base and settles no checks: a push, a review,
	// a review request or a reviewer's completion. It owes a read where a technical review at
	// a confirmed conflict or the review round waits on GitHub.
	causeOther mergeStateCause = iota
	// causeMove moves the head (an opened, a reopen, a synchronize) or the base (basePush). It
	// owes a read in every workflow phase.
	causeMove
	// causeHeadSettled is a CI settlement of the head the record stands at
	// (intake.PullRequestChecks). It owes what causeOther and settlementRedecidesConflict owe,
	// and commits without a task where no one task merges.
	causeHeadSettled
	// causeChecksSettled is a CI settlement that reports checks settled at a head the record does
	// not hold. It owes what causeMove owes, a read in every workflow phase, but, like
	// causeHeadSettled, commits without a task where no one task merges.
	causeChecksSettled
)

// mergeStateOwed reports whether the pull request needs a read, and returns the issue it read,
// if any. A read is owed only when the issue exists and is in the workflow. It is owed when
// the head or base moves, a CI settlement names a head the record does not hold, a new fact can
// change whether a reviewed conflict needs a merge, a settlement of the recorded head owes one
// (settlementRedecidesConflict), or a review needs an updated merge state to advance. cause is
// what the fact did to the pull request (mergeStateCause).
// A settlement with no resolvable task owes no task's read, but still commits. Other facts keep
// their scope error, and real record reads remain errors for every cause.
func (e *Engine) mergeStateOwed(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, cause mergeStateCause) (bool, *record.Issue, error) {
	if pr.State != record.PullRequestOpen {
		return false, nil, nil
	}
	recorded, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || recorded == nil {
		return false, nil, err
	}
	stored, err := e.store.Plan(ctx, tx, recorded.Key, recorded.Generation)
	if err != nil {
		return false, nil, err
	}
	s, err := pullRequestScopeIn(*recorded, stored, *pr)
	if err != nil {
		// This pure scope lookup fails only where the plan holds no one merging task.
		// No read error is discarded, and a settlement never invents a task to read on.
		if cause == causeHeadSettled || cause == causeChecksSettled {
			return false, recorded, nil
		}
		return false, nil, err
	}
	issue := &s.issue
	if !record.InWorkflow(*issue) {
		return false, issue, nil
	}
	if cause == causeMove || cause == causeChecksSettled {
		return true, issue, nil
	}
	// The round's own answer matters only where the fact and the phase owe no read: every phase
	// a round can wait on GitHub in already owes one on a head move or a base push. A round the
	// fact left ended and unmoved owes one too: a CI settlement moves no issue (checks), so the
	// settlement that concludes the head's last check under a recorded `blocked` leaves in
	// reviewing an approval the round now ends on, and GitHub's answer for the head, given with its
	// checks concluded, is the fact that ends it (mergeability, then settleRound).
	if !s.reviewRoundOpen() {
		return cause == causeHeadSettled && settlementRedecidesConflict(s, nil, *pr), issue, nil
	}
	reviewer, err := e.phaseRowOn(ctx, tx, *issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return false, issue, err
	}
	if e.technicalReviewReadOwed(s, reviewer, pr) {
		return true, issue, nil
	}
	if cause == causeHeadSettled && settlementRedecidesConflict(s, &reviewer, *pr) {
		return true, issue, nil
	}
	own := true
	if pr.Linked {
		ownPR, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return false, issue, err
		}
		own = e.roundsOwn(ownPR, *pr)
		if !mergesInRound(*pr, own) {
			return false, issue, nil
		}
		if !own {
			reviewer = decisionRow(reviewer, pr.ReviewDecision)
		}
	}
	r := e.pullRound(s.roundAt(), s.issue.RunningFix > 0, reviewer, pr, own)
	return r.waitsOnMergeState || r.outcome == roundApproved, issue, nil
}

// MergeStateReadOwed says whether a fact of pr, an open pull request the record holds, that moves
// neither its head nor its base would owe a read of GitHub's merge state as the record stands
// (mergeStateOwed, as a CI settlement of the recorded head weighs it): the round waits on GitHub's
// answer or an approval ends it, a technical review stands at a confirmed conflict, or a
// settlement decides a conflict again. A read such a fact asked for is held in memory
// (Config.ReadMergeState), so a restart ends it, and the daemon's start read reads the pull
// request in its place.
func (e *Engine) MergeStateReadOwed(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (bool, error) {
	owed, _, err := e.mergeStateOwed(ctx, tx, &pr, causeHeadSettled)
	return owed, err
}

// A rollup read can remain in flight while the last CI settlement commits, then record running
// checks after that settlement. Neither an unconfirmed conflict nor the recorded HeadChecks
// can suppress the settlement's read without losing that event.
//
// readMergeStates starts the owed read after the settlement commits. Its newer answer either
// replaces the stale rollup or makes mergeability drop that older fact by StateReadAt. If the
// older read was late enough to confirm the conflict, the newer read can confirm it too.
func settlementRedecidesConflict(s TaskScope, reviewer *record.PhaseRow, pr record.PullRequest) bool {
	at, hold := s.standing()
	if !classify.ConflictRound(pr) && !classify.FirstConflictReadWaits(pr) {
		return false
	}
	if _, owed := record.OwedMergeForward(pr, s.issue, nil, record.StandsAtOf(at, hold)); owed {
		return false
	}
	return classify.ConflictReadsHeadChecks(at, hold, s.reviewerRunsAt(at), s.walk.Line, reviewer, pr)
}

// recordPass counts s's task one more pass through its steps from the one a move back goes to, which
// every move back to an earlier step of the task opens (Walk.MovesBack), counts the move itself
// under its own pair,
// and fires the deployment's hooks that stand on the move (fireWorkBackHooks). The counts are the
// task's (record.Store.ReturnCounts): on its plan_tasks row for an issue with plan rows, and on the
// implementer's phases row for an issue with none, where they lived before plans.
//
// The pass bounds nothing: it is the counter the handoff completion key carries
// (api/handoff.go), and its whole job is to make a completion at a commit an earlier pass
// reported a fact of its own. BackwardMoves is what a hook counts, under the move's own
// "<from>-<to>" pair, spelled as phase.MovePairs() spells the pairs (phase.Pair): a review
// that sends the work back and a test that sends it back are two counts and never one. Both rise
// here, where every backward move passes, rather than beside the review round, which only a
// review requesting changes or the fail of a step of the type review whose agent is not the owner
// opens (recordRound): a hook standing on that count would never see a tester's fail or a
// worker's own move back.
//
// A conflict with an outstanding merge request raises the pass for the completion key alone.
// A recorded conflict without an outstanding request does not suppress a real backward move
// or its hook. The count and hook prompt commit together with the move.
//
// waiting is whether the move's start is held because a Dispatch child of the issue is open, so
// the issue goes to awaiting_children instead (dispatch://INFRA-3320 R10): the pass and the pair
// are counted as for any move back, and no hook fires, since no role of the issue has a phase to
// put its prompt in front of. The count stands, and the next count a hook reaches fires it.
func (e *Engine) recordPass(ctx context.Context, tx pgx.Tx, s TaskScope, from, to phase.Phase, pr *record.PullRequest,
	waiting bool,
) error {
	issue, task := s.issue, s.walk.Task
	counts, err := e.store.ReturnCounts(ctx, tx, issue.Key, issue.Generation, task)
	if err != nil {
		return err
	}
	counts.Pass++
	if openMergeForHead(pr) {
		return e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task, counts)
	}
	if counts.BackwardMoves == nil {
		counts.BackwardMoves = make(map[string]int, 1)
	}
	counts.BackwardMoves[phase.Pair(from, to)]++
	if err := e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task, counts); err != nil {
		return err
	}
	if waiting {
		return nil
	}
	return e.fireWorkBackHooks(ctx, tx, s, from, to, counts.BackwardMoves, pr)
}

// An open, unwithdrawn request at the current head excuses the move from both counters.
func openMergeForHead(pr *record.PullRequest) bool {
	if pr == nil {
		return false
	}
	ask, open := record.OpenMergeForward(*pr)
	return open && !ask.Withdrawn
}

// taskLabel is what a notice or a prompt about the returns of w's task puts before its reason:
// `task <id>: ` for a run with plan rows, which can hold more than one task, so its owner reads
// whose returns they were, and "" for a run with none, which has no task to name.
func taskLabel(w Walk) string {
	if !w.Stored {
		return ""
	}
	return "task " + w.Task + ": "
}

// taskSentence is what a message on the issue about the returns of w's task ends with: ` Task:
// <id>.`, the sentence a step's task names its task by (standingText), for a run with plan rows,
// which can hold more than one task, and "" for a run with none, which has no task to name. The
// message keeps its fixed start, which a reader of a fleet greps the cap's messages and the hooks'
// firings out by, where a notice or a prompt puts the task before its reason (taskLabel).
func taskSentence(w Walk) string {
	if !w.Stored {
		return ""
	}
	return fmt.Sprintf(" %s: %s.", planTaskLabel, w.Task)
}

// recordRound counts the task of w, the walk the move reads, one more review round, which a review
// that requested changes ends, as the fail of a step of the type review whose agent is not the
// owner does. From review_round_cap on it tells the architect at each counted round with a
// pr-blocked notice, which names the task before its reason (taskLabel), and posts the cap's
// message on the issue and prompts the agents of the task once for each value the cap holds. The
// counts are the task's, where recordPass keeps them. The move's own pair and the deployment's
// hooks are counted where every backward move passes (recordPass), so a round and a move are
// counted apart: this one is the cap's, and everything it writes it writes in the move's own
// transaction. The cap's message on the issue keeps its fixed start, which a reader of a fleet
// counts the cap by, and ends naming the task (taskSentence).
//
// The cap excludes rounds with an open, unwithdrawn merge request at the current head, the
// same exception recordPass uses. A conflict without an open request does not excuse a
// request for changes. Rounds still includes both kinds.
//
// A conflict round posts neither the cap's message, nor its notice, nor its prompt, whatever the
// counted rounds stand at: it leaves that number as the round before it left it, and a notice is
// itself a way of counting, waking the architect to decide a round nobody spent.
//
// The pr-blocked notice goes at every counted round at or above the cap, one for each, for every
// project: each such round is work that has not converged, which the architect diagnoses again.
// Its reason ends by naming the diagnosis skill (stalledWorkWords).
//
// The cap's message and its prompts go once for each value the cap holds, and not on every
// counted round at or above it: the round that tells writes the cap it read into
// record.ReturnCounts.CapTold, and a later round compares the two. The comparison is != and never
// <, because a cap lowered under a row that already told a higher value must tell once at the new
// value, which < would never do. A raised cap tells again at its new number, and a new
// generation tells again from its own first crossing, because clearGeneration clears the mark.
// The mark keeps the shape and the meaning it has always had, so a row an earlier release wrote,
// and an earlier release reading a row this one wrote, both read it as the value last told.
//
// The round that tells prompts the agents of the task (capAgents, capPrompt, record.CapPrompt),
// under the same mark and in the same transaction as its notice, so a conflict round prompts
// nobody, and neither does a later round at the same cap. The notice of a round that tells carries
// the message, which names the agents it prompted (capPrompted); the notice of a round that does
// not names no prompt, since it sent none.
//
// Nothing here holds the move back: the transition starts the next role whatever the counts read. A write that fails is still an error of the move's transaction, as
// every other write of that transaction is, and is returned rather than swallowed.
//
// waitingOn is the issue's open Dispatch children where they hold the start this request for
// changes would make, so the issue goes to awaiting_children instead (dispatch://INFRA-3320 R10),
// and empty otherwise. The round counts as any other, and the cap's message names the issue as
// waiting on those children rather than as started. Only the pr-blocked notice, which the
// architect reads, then adds that a child of another project is not the architect's to release or
// end (otherProjectChild); the post on the issue leaves that out. The round that tells prompts the
// agents of the task all the same, since the mark it writes tells that value of the cap once.
func (e *Engine) recordRound(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, pr *record.PullRequest,
	waitingOn []record.OpenChild,
) error {
	task := w.Task
	counts, err := e.store.ReturnCounts(ctx, tx, issue.Key, issue.Generation, task)
	if err != nil {
		return err
	}
	counts.Rounds++
	if openMergeForHead(pr) {
		// A conflict round ends here: it tells nobody, so the write of the two counts is all it
		// has to do.
		counts.ConflictRounds++
		return e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task, counts)
	}
	counted := counts.Rounds - counts.ConflictRounds
	capped := counted >= e.cfg.ReviewRoundCap
	tell := capped && counts.CapTold != e.cfg.ReviewRoundCap
	if tell {
		counts.CapTold = e.cfg.ReviewRoundCap
	}
	if err := e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task, counts); err != nil {
		return err
	}
	if !capped {
		return nil
	}
	message := fmt.Sprintf("Issue reached review_round_cap=%d: %d rounds counted, %d conflict rounds not counted.",
		e.cfg.ReviewRoundCap, counted, counts.ConflictRounds)
	architectOnly := ""
	if len(waitingOn) > 0 {
		message += fmt.Sprintf(" %s waits on its open Dispatch children in awaiting_children, so no implementing round started: %s.",
			issue.Key, openChildNames(waitingOn))
		architectOnly = " " + otherProjectChild
	}
	architectOnly += " " + stalledWorkWords
	var agents []capAgent
	if tell {
		if agents, err = e.capAgents(ctx, tx, issue, w); err != nil {
			return err
		}
		message += capPrompted(w, agents)
		if err := e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: message + taskSentence(w)}); err != nil {
			return err
		}
	}
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: taskLabel(w) + message + architectOnly}); err != nil {
		return err
	}
	if !tell {
		return nil
	}
	prompt := capPrompt(issue.Key, w, e.cfg.ReviewRoundCap, counted, agents)
	for _, to := range agents {
		if err := e.enqueue(ctx, tx, to.issue, record.CapPrompt{Role: to.role, Claim: to.token, Body: prompt}); err != nil {
			return err
		}
	}
	return nil
}

// stalledWorkWords is what a pr-blocked notice adds after its reason: the skill the architect
// follows when work stops converging, which has it
// diagnose before it acts. The cap's message on the issue, which a person reads, does not carry it.
const stalledWorkWords = "The work is not converging: load skill://legion-stalled-work and diagnose why before you act."

// capAgent is one agent the review round cap prompts: its worker claim and the types of the
// task's steps that claim works, which give its part in the cap's procedure (capPrompt).
type capAgent struct {
	addressedRole
	types []plan.Type
}

// capAgents is every agent the review round cap prompts on issue: the agent of each step of the
// task of w whose role has the type planning, implementation, testing or review, including a
// deployment's own role. Each worker is resolved at its step's own place from the latest stored
// run of this generation, or by the start's own claim rule when no run has started.
// Two agents of one role are both prompted; two steps one claim works prompt it once, with
// both types. No step the owner works is prompted: the pr-blocked notice tells the owner.
// Other step types and the merger are not prompted. An agent whose claim cannot be named is
// logged and left out, and the move goes on (logUnnamable).
func (e *Engine) capAgents(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) ([]capAgent, error) {
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	project, projectErr := claim.ProjectToken(issue.Project)
	agents := make([]capAgent, 0, len(w.Steps))
	unnamable := e.logUnnamable(ctx, "workflow: the review round cap's prompt could not name this agent, so it is not prompted", "task", w.Task)
	for _, step := range w.Steps {
		if !slices.Contains(capPromptTypes, step.Type) || step.PlanAgent().Owner() {
			continue
		}
		role := claim.Role(step.Role)
		place := record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}.StepPlace(w.Task)
		var latest record.Run
		ran := false
		if at := slices.IndexFunc(runs, func(run record.Run) bool {
			return run.Ref.Generation() == issue.Generation && run.Ref.Place() == place
		}); at >= 0 && projectErr == nil {
			latest, ran = runs[at], true
		}
		token, err := latestStepWorker(project, issue, role, step, latest, ran)
		if err != nil {
			if err := unnamable(roleRecipient{issue: issue.Key, role: role, row: issue.Key}, err); err != nil {
				return nil, err
			}
			continue
		}
		if i := slices.IndexFunc(agents, func(to capAgent) bool { return to.token == token }); i >= 0 {
			if !slices.Contains(agents[i].types, step.Type) {
				agents[i].types = append(agents[i].types, step.Type)
			}
			continue
		}
		agents = append(agents, capAgent{addressedRole: addressedRole{token: token, role: role, issue: issue.Key}, types: []plan.Type{step.Type}})
	}
	return agents, nil
}

// capPromptTypes are the types of the steps whose agents the review round cap prompts (capAgents):
// the agents of the planning, testing and review steps write the task's new plan, and the agents of
// the implementation, testing and review steps work through it (capPrompt).
var capPromptTypes = []plan.Type{plan.TypePlanning, plan.TypeImplementation, plan.TypeTesting, plan.TypeReview}

// capNamed names each of agents that works a step of one of types, a role of the deployment or of
// the issue's plan included, by its claim's agent (factAgent), the role's own where the token
// names none, so two agents of one role stay distinct: "the planner", in the order of agents.
func capNamed(agents []capAgent, types ...plan.Type) []string {
	var named []string
	for _, to := range agents {
		if slices.ContainsFunc(to.types, func(typ plan.Type) bool { return slices.Contains(types, typ) }) {
			named = append(named, "the "+string(factAgent(to.role, to.token)))
		}
	}
	return named
}

// capReplanners is who the review round cap's prompt has write the task's new plan (capPrompt):
// the agents of the task's planning, testing and review steps, each named once in the order of
// agents (capNamed), so an agent of two of those steps is one name, with a planning step whose
// agent was not prompted named by its type; on a task with no planning step (planned false), whose
// plan the architect writes, the architect first.
func capReplanners(w Walk, agents []capAgent) (replanners []string, planned bool) {
	planned = slices.ContainsFunc(w.Steps, func(step record.PlanStep) bool { return step.Type == plan.TypePlanning })
	replanners = capNamed(agents, plan.TypePlanning, plan.TypeTesting, plan.TypeReview)
	if planned && len(capNamed(agents, plan.TypePlanning)) == 0 {
		replanners = append([]string{"the agent of the task's planning step"}, replanners...)
	}
	if !planned {
		replanners = append([]string{"the architect"}, replanners...)
	}
	return replanners, planned
}

// capPrompt is the prompt the review round cap sends each of agents (capAgents), the agents of the
// task of w: the issue, the task, the cap and the counted rounds, each agent's name (capNamed) and
// role topic, and the work that takes the place of another round. The rounds stop: the agents of
// the task's planning, testing and review steps agree on Envoy one new plan that fixes the root
// cause of all the findings, with the diagnosis of the architect, which the round's pr-blocked
// notice tells; the agents of its implementation, testing and review steps then work through that
// plan together on Envoy in one pass. The architect writes the plan of a task with no planning
// step, so there it writes the new plan with them. A planning step whose agent was not prompted,
// the owner's or one whose claim could not be named, is named by its type, and so are the agents of
// the pass where none could be named. The prompt says that it moves no phase and holds no step:
// the move that reached the cap starts the next role as every request for changes does.
func capPrompt(issue string, w Walk, value, counted int, agents []capAgent) string {
	topics := make([]string, len(agents))
	for i, to := range agents {
		topics[i] = fmt.Sprintf("the %s at `%s%s`", factAgent(to.role, to.token), notify.RoleTopicPrefix, to.token)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Task %s of %s reached review_round_cap=%d with %d counted review rounds. "+
		"Legion prompts each agent of the task's planning, implementation, testing and review steps: %s.",
		w.Task, issue, value, counted, listed(topics, "and"))
	b.WriteString(" The rounds stop here: no further send-back round starts, and no finding is patched on its own.")
	replanners, planned := capReplanners(w, agents)
	if !planned {
		b.WriteString(" The task has no planner step, so the architect, who writes its plan, takes the planner's part.")
	}
	if len(replanners) == 1 {
		fmt.Fprintf(&b, " Now %s writes one new plan that fixes the root cause of all the findings, the architectural problem that they come from.",
			replanners[0])
	} else {
		fmt.Fprintf(&b, " Now %s step back, talk on Envoy and agree one new plan that fixes the root cause of all the findings, the architectural problem that they come from.",
			listed(replanners, "and"))
	}
	if planned {
		b.WriteString(" The architect gives them its diagnosis.")
	}
	switch pass := capNamed(agents, plan.TypeImplementation, plan.TypeTesting, plan.TypeReview); len(pass) {
	case 0:
		b.WriteString(" When that plan is written, the agents of the task's implementation, testing and review steps work through it together on Envoy, in one pass, until the head is right.")
	case 1:
		fmt.Fprintf(&b, " When that plan is written, %s works through it on Envoy, in one pass, until the head is right.", pass[0])
	default:
		fmt.Fprintf(&b, " When that plan is written, %s work through it together on Envoy, in one pass, until the head is right.", listed(pass, "and"))
	}
	b.WriteString(" A defect found in the pass is fixed inside it, with no fail and no request for changes; the pass ends with a pass and an approval on a head whose CI passed." +
		" For a defect found after the implementer's handoff, the tester and the reviewer hold their verdicts and the architect decides; it is never another round.")
	b.WriteString(" This prompt moves no phase and holds no step.")
	return b.String()
}

// capPrompted is the sentence the cap's message adds for agents, the agents of w's task it
// prompted (capPrompt), and "" where it prompted none. It names the task by the one rule the
// message's own task sentence names it by (taskSentence): on a run with plan rows, which can hold
// more than one task, and not on a run with none, which has no task to name. Each agent's prompt
// names the task whatever the run (capPrompt). Each recipient is named as its prompt names it
// (capNamed), so two agents of one role stay distinct.
func capPrompted(w Walk, agents []capAgent) string {
	if len(agents) == 0 {
		return ""
	}
	of := ""
	if taskSentence(w) != "" {
		of = " of task " + w.Task
	}
	return fmt.Sprintf(" Legion prompted %s%s to stop the rounds, agree one new plan at the root cause and work through it together in one pass.",
		listed(capNamed(agents, capPromptTypes...), "and"), of)
}
