package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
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
// (dispatch://INFRA-714/spec R1).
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
	told := settledViewOf(*pr)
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
	return intake.Result{}, e.tellChecks(ctx, tx, pr, told, woken, fact.StatusesUnread)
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
	pg.OnCommit(ctx, func() {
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
// Whatever the read decides, it is also the judgement a confirmed conflict is read from
// (record.PullRequest.ConflictingHead): a confirmed conflict holds the pull request's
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
	_, err = e.settleRound(ctx, tx, s, reviewer, pulls, e.reviewRound(s.roundAt(), reviewer, e.withPull(pulls, prior)), byMergeState)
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
	conclusions := make(map[string]record.RunConclusion, len(pr.CheckRuns)+len(pr.Failing)+len(pr.Cancelled))
	for _, run := range pr.CheckRuns {
		conclusions[run.Name] = record.RunSucceeded
		if run.Conclusion == record.RunSkipped {
			conclusions[run.Name] = record.RunSkipped
		}
	}
	for _, name := range pr.Cancelled {
		conclusions[name] = record.RunCancelled
	}
	for _, name := range pr.Failing {
		conclusions[name] = record.RunFailed
	}
	shown := make(map[string]string, len(conclusions))
	for name, conclusion := range conclusions {
		shown[name] = string(conclusion)
	}
	// The fence holds one run per name (classify's mergeAttemptSets), the run that decided it.
	runs := make(map[string]int64, len(pr.CheckRuns))
	for _, run := range pr.CheckRuns {
		shown[run.Name] = shownAs(run, conclusions[run.Name])
		runs[run.Name] = run.ID
	}
	return settledView{head: pr.CheckedHead, shown: shown, runs: runs, statuses: namedStatuses(keptStatuses(pr, pr.CheckedHead))}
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

// settlementUnnamedLine is the line tellChecks writes, on the commit, for each recipient it leaves
// out because the daemon cannot name the claim that would take its message (addressRoles'
// unnamable policy): one with no task, whose role works open runs on several claims. It names the
// recipient left out, not a role that heard nothing: each running step at the phase the issue
// stands in is named by its task, so where the role's workers stand there, each is told.
const settlementUnnamedLine = "workflow: a CI settlement left out a recipient whose claim the daemon cannot name"

// tellChecks tells the roles that work the pull request's task what the settlement now standing for
// the pull request's head says (settledChecks), and moves nothing: the daemon passes the CI result
// on, and the worker that holds the phase decides whether to re-run, wait or fix. The message names
// the head, then the head's CI as a settlement wake's task lists it (ciListed: each check's word,
// its App and a red check's run id, then the commit statuses), with the sentence that a skipped
// check ran nothing where the line names one (skippedClause) between the two parts, and then
// ciMessageEnd. The settlement reaches the task whose branch the pull request is on. Each step's
// stored worker and the task's implementation worker are told, with the owning architect. Another
// task's agent of the same role hears nothing. A pull request no one task holds (a link of the
// issue, or a branch no task holds) reaches the whole issue, as before tasks held branches of their
// own: each running step at the phase the issue stands in is told, by its task, and the
// implementation agent, which names no task, is the role's one worker. A repeated settlement that
// changes no conclusions tells nobody: what is new is the settlement's line, which names no App and
// no run id, so a settlement that changes an App alone tells nobody again. Linger holds a member of
// a closed tree where it stood (record.TreeLingers): every role of the tree is suspended there, so
// the settlement is recorded and nobody is told. A parent waiting in awaiting_children is told
// nothing either, and neither is the architect that owns it: no role works the parent while it
// waits, and its next testing round runs the checks on its head merged with the base's tip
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
// A claim whose released pod this same settlement woke is told nothing: its wake task already
// names the settlement (WakeTask with pods.WakeChecks), and a message about the same settlement
// would reach it as a second wake of one release, described to the worker as something somebody
// published to its role topic. woken is each such claim (wakeOnSettlement), none when the
// settlement woke nobody. The recipients are resolved to claims first (addressRoles) and the woken
// ones left out then, so a woken claim that also works another recipient role's step is told
// nothing either, and every other claim — a live one, and one the wake did not reach — is told as
// before.
//
// A recipient this daemon cannot name is left out, with one line on the commit that names its
// role, the pull request, the head and why (settlementUnnamedLine), and the settlement is recorded
// and told to the rest. Such a refusal is the record's own: the implementation agent of a pull
// request no one task holds names no task, so it is the role's one worker (RoleWorker), and where
// two tasks run steps of that role on claims of their own there is none. Every delivery of the fact
// meets the same record, so a refusal here would fail each one until the intake gives the fact up,
// an hour later, with the head's CI never recorded. Each running step at the phase the issue
// stands in is named by its task, so its worker is told all the same.
//
// The settlement's reach and implementation worker share one read of the issue's plan.
func (e *Engine) tellChecks(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, told settledView, woken []claim.Token, statusesUnread bool) error {
	now := settledViewOf(*pr)
	settled := now.line()
	if settled == "" || settled == told.line() || now.changesOnlySkippedRuns(told) {
		return nil
	}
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
	if at == phase.AwaitingChildren {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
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
		s, err := pullRequestScopeIn(issue, stored, *pr)
		if err != nil {
			return err
		}
		if role, named := implementationAgent(s.walk, s.standsAt()); named {
			if err := tell(task, role); err != nil {
				return err
			}
		}
	}
	unnamable := e.logUnnamable(ctx, settlementUnnamedLine, "repo", pr.Repo, "pullRequest", pr.Number, "head", now.head)
	addressed, err := e.addressRoles(ctx, tx, issue.Project, recipients, unnamable, nil)
	if err != nil {
		return err
	}
	checks, statuses := ciListed(*pr, statusesUnread)
	body := "Pull request " + prName(pr.Repo, pr.Number) + ": CI settled at " + now.head + checks + skippedClause(now.shown) + statuses + ciMessageEnd
	for _, to := range addressed {
		if slices.Contains(woken, to.token) {
			continue
		}
		if err := e.enqueue(ctx, tx, to.issue, record.RoleMessage{Role: string(to.token), Body: body}); err != nil {
			return err
		}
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

// byReviewer says whether review is the reviewer's own, not merely a review the review App
// submitted: the controller holds the review App's token too, so every review-App role's review
// arrives under the same bot login (Config.ReviewAppLogin). What tells the reviewer's review from
// any other is the daemon's record of submitting it (intake.PullRequestReview.Submitted,
// record.SubmittedReview), which names the claim it was submitted for: it is the reviewer's where
// that claim is reviewer, the claim the daemon starts the reviewer under on the pull request's task
// (reviewersClaim), in the reviewer's first round as in every later one. It is the one predicate of
// the reviewer's own review: it says who decides a round (DecidesRound), whose review is the
// reviewer's answer (reviewersAnswer), and whose review moves the commit the reviewer read
// (record.PhaseRow.ReviewedHead). A review-App review with no record is nobody's: the daemon wrote
// no record of it, and nothing it carries says whose it is.
func (e *Engine) byReviewer(review intake.PullRequestReview, reviewer claim.Token) bool {
	return e.byReviewApp(review.Author) && reviewer != "" && submission(review).Claim == reviewer
}

// reviewerDecides says whether review is the reviewer's own (byReviewer) and may decide its round as
// that: never under Config.CommentReviews, where the reviewer submits a COMMENT on GitHub and its
// verdict at its completion decides the round.
func (e *Engine) reviewerDecides(review intake.PullRequestReview, reviewer claim.Token) bool {
	return !e.cfg.CommentReviews && e.byReviewer(review, reviewer)
}

// CommentReviews is Config.CommentReviews, which the workflow core's loader gives every pull request
// it reads (corerun/workflowcore's Engine), so a round the core finds stuck at the reviewer's
// completion names what ends it as this engine's own stuck notices do (undecidedReason,
// verdictEnds).
func (e *Engine) CommentReviews() bool {
	return e.cfg.CommentReviews
}

// DecidesRound says whether review may decide a review round: it is the reviewer's own and may
// decide its round as that (reviewerDecides, with reviewer the claim reviewersClaim reads), or its
// author has write access or higher to the repository, which intake read from GitHub before the
// fact reached this transaction (intake.ResolveAuthorCanWrite). On a public repository any account
// can review a pull request, so anyone else's review decides nothing. GitHub's 404, or a 403 that
// is not its rate limit, reads as no write access; any other failed read is retried before the
// review reaches here. A review-App review that is not the reviewer's own decides nothing either,
// in the reviewer's first round as in every later one, and under Config.CommentReviews no
// review-App review decides at all: it is set aside, not counted as a writer's - the daemon never
// asks GitHub about the review App's own login (daemon's reviewerCanWrite) - or dropped as a
// stranger's. It is the half of the whole judgement (RefusesRound) that answers for who wrote a
// review, and a refusal it leaves stands at every head (RefusedAtEveryHead): an account's standing,
// the claim a review was submitted for and the project's review_on_github are not things the
// record's next head changes.
func (e *Engine) DecidesRound(review intake.PullRequestReview, reviewer claim.Token) bool {
	return e.reviewerDecides(review, reviewer) || review.AuthorCanWrite
}

// RoundRefusal is RefusesRound's answer: why a review must not decide a review round, and how long
// that refusal stands, which says whether the reviewer's row keeps it for the stuck notice
// (review).
type RoundRefusal struct {
	// Reason is the whole of why the review must not decide the round, "" when nothing refuses it.
	Reason string
	// Lasts is how long the refusal stands, read only where Reason is not "".
	Lasts RefusalLasts
}

// RefusalLasts is how long a refusal of a review stands (RoundRefusal.Lasts), one of its two
// values. The zero value is neither of them, so a refusal whose writer names no Lasts stands at no
// head and the reviewer's row keeps nothing of it (review).
type RefusalLasts int

const (
	// RefusedAtThisHead is a refusal at the head the record holds now and no further: the
	// reviewer's own review submitted at a head the pull request has left. It is the one refusal
	// the reviewer's row keeps for the stuck notice (review), as a decision the round could still
	// have had.
	RefusedAtThisHead RefusalLasts = iota + 1
	// RefusedAtEveryHead is a refusal that stands whatever the record comes to hold: who wrote the
	// review (DecidesRound). It is no decision the round lost, so the reviewer's row keeps nothing
	// of it.
	RefusedAtEveryHead
)

// RefusesRound is the whole of why review, one that decides (intake.PullRequestReview.Decides),
// must not decide pr's round, a RoundRefusal with no reason when nothing refuses it: who wrote it
// (DecidesRound, with reviewer the claim reviewersClaim reads), then the head it read
// (refusesRound).
func (e *Engine) RefusesRound(review intake.PullRequestReview, pr record.PullRequest, reviewer claim.Token) RoundRefusal {
	if !e.DecidesRound(review, reviewer) {
		switch {
		case !e.byReviewApp(review.Author):
			return RoundRefusal{Reason: "its author is neither the review App nor an account with write access to the repository", Lasts: RefusedAtEveryHead}
		case e.cfg.CommentReviews:
			return RoundRefusal{Reason: commentReviewsDecideNothing + ", the reviewer's own included", Lasts: RefusedAtEveryHead}
		case review.Submitted == nil:
			return RoundRefusal{Reason: "the review App submitted it and the daemon has no record of submitting it, so it is nobody's", Lasts: RefusedAtEveryHead}
		}
		return RoundRefusal{Reason: fmt.Sprintf("the daemon submitted it for the claim %s, not the reviewer's", review.Submitted.Claim), Lasts: RefusedAtEveryHead}
	}
	return e.refusesRound(review, pr)
}

// refusesRound is the second half of that judgement (RefusesRound): why a review that decides
// (intake.PullRequestReview.Decides) and that DecidesRound counts must still not decide pr's
// round, a RoundRefusal with no reason when nothing refuses it. The reviewer's own review decides
// only when the head the daemon posted it at (record.SubmittedReview.Head) is pr's current head,
// compared exactly, so its refusal stands at the head the record holds now and no further: the
// daemon posted it at the head its record held, and a push that landed before the review was
// judged leaves it a review of code the pull request has left. Every other review - a person's,
// delivered by its webhook - decides on the commit_id the event carried, save that its approval
// ends the round only once the reviewer has completed it (reviewRound).
func (e *Engine) refusesRound(review intake.PullRequestReview, pr record.PullRequest) RoundRefusal {
	if !e.byReviewApp(review.Author) {
		return RoundRefusal{}
	}
	if head := submission(review).Head; head != pr.HeadSHA {
		return RoundRefusal{Reason: fmt.Sprintf("it was submitted at %s, not the head %s", head, pr.HeadSHA), Lasts: RefusedAtThisHead}
	}
	return RoundRefusal{}
}

// reviewersClaim reads this task's stored reviewer claim, "" where the issue records no steps or
// the reviewer's step has no worker.
func (e *Engine) reviewersClaim(ctx context.Context, tx pgx.Tx, s TaskScope) (claim.Token, error) {
	if !recordsSteps(s.issue) {
		return "", nil
	}
	return e.taskWorkerOf(ctx, tx, s, claim.RoleReviewer)
}

// reviewersAnswer says whether fact is the reviewer's answer to a round it completed undecided: a
// review of the reviewer's own that may decide its round (reviewerDecides), more than answerSkew
// after the completion was applied. A review submitted before the completion but delivered after it
// is not, since the completion comes through the API and the review through the submission route;
// nor is one with no submission time, or anyone else's, nor any under Config.CommentReviews, where
// no review of the review App decides.
func (e *Engine) reviewersAnswer(fact intake.PullRequestReview, reviewer record.PhaseRow, reviewerClaim claim.Token) bool {
	return e.reviewerDecides(fact, reviewerClaim) && fact.SubmittedAt.After(reviewer.CompletedAt.Add(answerSkew))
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
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return intake.Result{}, err
	}
	pulls, err := e.roundPullsAt(ctx, tx, s, pr)
	if err != nil {
		return intake.Result{}, err
	}
	dismissal := strings.EqualFold(fact.State, "dismissed")
	if dismissal {
		if err := e.dismissReview(ctx, tx, s, pr, reviewer, pulls, fact); err != nil {
			return intake.Result{}, err
		}
		// If the dismissal arrives first, it still advances its author's submission fence.
		// An older review from that author cannot take its place.
		if fact.ID == 0 || (e.cfg.CommentReviews && e.byReviewApp(fact.Author)) || !reviewFresh(pr, fact) {
			return intake.Result{}, nil
		}
	}
	// The reviewer's entry is its run's, the run of its step where the task stands (entryRunOn).
	entry, err := e.entryRunOn(ctx, tx, *issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.attachSubmittedReview(ctx, tx, &fact); err != nil {
		return intake.Result{}, err
	}
	own := pulls.own == pr
	dismissed := slices.Contains(pr.DismissedReviewIDs, fact.ID)
	// reviewerClaim is the claim the reviewer runs on (reviewersClaim), read only for a review the
	// review App submitted: no other author's review ever reaches the compare.
	var reviewerClaim claim.Token
	byApp := e.byReviewApp(fact.Author)
	if byApp {
		reviewerClaim, err = e.reviewersClaim(ctx, tx, s)
		if err != nil {
			return intake.Result{}, err
		}
	}
	// The reviewer's answer tells whenever it leaves the round stuck; any other review, only when it
	// changes how the round is stuck.
	before, by := e.reviewRound(s.roundAt(), reviewer, pulls), byOtherReview
	reviewerAnswered := !dismissed && e.reviewersAnswer(fact, reviewer, reviewerClaim)
	if reviewerAnswered {
		before, by = round{}, byAnswer
	}
	state := strings.ToLower(fact.State)
	decides := fact.Decides() || dismissal
	// Consuming a review of an earlier round keeps a redelivery from deciding the waiting round.
	if decides {
		if why, seen := earlierRound(fact, entry, byApp, s.walk.Wait, reviewRoundStart(s)); why != "" {
			e.logOnCommit(ctx, "workflow: a review of a round that is over decides nothing: "+why, "issue", issue.Key, "pull_request", pr.Number,
				"author", fact.Author, "state", state, "submitted_at", fact.SubmittedAt, "submitted_entry", submission(fact).Entry,
				"entry", entry.Entry.Entry, "entry_raised_at", entry.StartedAt)
			if seen {
				return intake.Result{}, e.consumeEarlierReview(ctx, tx, s, pr, reviewer, pulls, fact, !byApp && !dismissal)
			}
			return intake.Result{}, nil
		}
		if !reviewFresh(pr, fact) {
			return intake.Result{}, nil
		}
	}
	refused := ""
	if decides {
		if refusal := e.RefusesRound(fact, *pr, reviewerClaim); refusal.Reason != "" {
			args := []any{"issue", issue.Key, "pull_request", pr.Number, "author", fact.Author, "state", state,
				"submitted_claim", string(submission(fact).Claim), "reviewer_claim", string(reviewerClaim),
				"submitted_head", submission(fact).Head, "head", pr.HeadSHA, "body_truncated", fact.BodyTruncated}
			if byApp {
				e.warnOnCommit(ctx, "workflow: a review decides nothing: "+refusal.Reason, args...)
			} else {
				e.logOnCommit(ctx, "workflow: a review decides nothing: "+refusal.Reason, args...)
			}
			decides = false
			if refusal.Lasts == RefusedAtThisHead {
				refused = refusal.Reason
			}
		}
	}
	if !decides {
		if dismissed {
			return intake.Result{}, nil
		}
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
	//
	// A task whose step waits for a verifying (record.StepWaitVerifying, the hold of a rejoin or a
	// return while the issue's merged change verifies) runs no round: nothing re-attests while a task
	// verifies, so a review of its pull request decides nothing, and the next change, after the
	// verifying ends, opens the round again (LEGION's rule and ruling (a)).
	if !s.reviewRoundStands() || s.walk.Wait == record.StepWaitVerifying {
		return intake.Result{}, e.seeReview(ctx, tx, pr, fact)
	}
	head := e.reviewHead(fact)
	order := fact.Order()
	author := reviewerKey(fact.Author)
	var decision *record.ReviewDecision
	if !dismissed {
		decision = &record.ReviewDecision{State: state, Body: fact.Body, Head: head, Person: !byApp, ReviewID: order.ID, Author: author}
	}
	waiting := s.walk.Wait == record.StepWaitAttestation
	ownDecided, err := e.decideEach(ctx, tx, &pulls, pr, author, head, order, decision, waiting)
	if err != nil {
		return intake.Result{}, err
	}
	if ownDecided {
		if decision != nil && e.byReviewer(fact, reviewerClaim) {
			if why := reviewedCommitStays(fact, entry); why != "" {
				e.logOnCommit(ctx, "workflow: the reviewer's own review moves no reviewed commit: "+why,
					"issue", issue.Key, "pull_request", pr.Number, "head", decision.Head, "submitted_entry", submission(fact).Entry, "entry", entry.Entry.Entry)
			} else if err := recordReview(ctx, tx, e.store, *issue, &reviewer, entry, decision.Head); err != nil {
				return intake.Result{}, err
			}
		}
		selected := effectiveReview(pulls.own, reviewer.Decision, waiting)
		reviewer.Decision = nameReviewTarget(pulls.own, selected, reviewer.Decision)
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return intake.Result{}, err
		}
	}
	_, err = e.settleReview(ctx, tx, s, reviewer, pulls, before, by, reviewerAnswered)
	return intake.Result{}, err
}

// A review can reach another member of the round through a shared head. The source and each
// target order those reviews by author, so copying or dismissing one vote cannot fence another.
func (e *Engine) decideEach(ctx context.Context, tx pgx.Tx, pulls *roundPulls, pr *record.PullRequest, author, head string, order record.ReviewOrder, decision *record.ReviewDecision, waiting bool) (bool, error) {
	inRound := mergesInRound(*pr, e.roundsOwn(pulls.own, *pr))
	shares := func(other record.PullRequest) bool {
		return e.samePullRequest(other, *pr) || inRound && head != "" && other.HeadSHA == head
	}
	sourceChanged := order.ID != 0
	if sourceChanged {
		seeReviewerReview(pr, author, order, &record.DirectReview{Order: order, Head: head, Decision: decision})
	}
	apply := func(row *record.PullRequest, own bool) (*record.PullRequest, error) {
		if !shares(*row) || !takesReview(row, reviewBy(row, author), head, order) {
			return nil, nil
		}
		target, copied := pr, ""
		if !e.samePullRequest(*row, *pr) {
			var err error
			target, err = e.pullRequest(ctx, tx, row.Repo, row.Number)
			if err == nil && target == nil && own {
				return nil, fmt.Errorf("review target %s is not recorded", prName(row.Repo, row.Number))
			}
			if err != nil || target == nil {
				return nil, err
			}
			copied = head
		}
		applyReviewerVote(target, author, order, head, copied, decision)
		if !own {
			target.ReviewDecision = effectiveReview(target, target.ReviewDecision, waiting)
		}
		if target == pr {
			sourceChanged = true
		} else if err := e.putPullRequest(ctx, tx, *target); err != nil {
			return nil, err
		}
		return target, nil
	}
	ownDecided := false
	if pulls.own != nil {
		own, err := apply(pulls.own, true)
		if err != nil {
			return false, err
		}
		if own != nil {
			pulls.own, ownDecided = own, true
		}
	}
	for i := range pulls.others {
		target, err := apply(&pulls.others[i], false)
		if err != nil {
			return false, err
		}
		if target != nil {
			pulls.others[i] = *target
		}
	}
	if sourceChanged {
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return false, err
		}
	}
	return ownDecided, nil
}

func (e *Engine) consumeEarlierReview(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, reviewer record.PhaseRow, pulls roundPulls, fact intake.PullRequestReview, mayRetire bool) error {
	if fact.ID == 0 || !reviewFresh(pr, fact) {
		return nil
	}
	author, order := reviewerKey(fact.Author), fact.Order()
	vote := reviewBy(pr, author)
	seeReviewerReview(pr, author, order, nil)
	if d := vote.Decision; mayRetire && s.reviewRoundStands() && s.walk.Wait != record.StepWaitVerifying &&
		d != nil && d.ReviewID != 0 && order.After(vote.Applied) {
		// A rejoin can keep an approval of the task's own pull request. A newer approval of
		// the same head updates that vote without giving an earlier round a new vote or
		// copying it to another pull request.
		if pulls.own == pr && d.Person && d.State == "approved" && !vote.Dismissed &&
			d.Head != "" && d.Head == fact.CommitID && fact.AuthorCanWrite && strings.EqualFold(fact.State, "approved") &&
			!slices.Contains(pr.DismissedReviewIDs, d.ReviewID) && !slices.Contains(pr.DismissedReviewIDs, fact.ID) &&
			takesReview(pr, vote, d.Head, order) {
			next := *d
			next.ReviewID, next.Body = order.ID, fact.Body
			applyReviewerVote(pr, author, order, d.Head, "", &next)
			if current := reviewer.Decision; current != nil && current.ReviewID == d.ReviewID {
				selected := *current
				selected.ReviewID, selected.Body = next.ReviewID, next.Body
				reviewer.Decision = nameReviewTarget(pr, &selected, current)
				if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
					return err
				}
			}
			return e.putPullRequest(ctx, tx, *pr)
		}
		return e.retireRoundReview(ctx, tx, s, pr, reviewer, pulls, d.ReviewID, author, true, "a later review removed its author's vote")
	}
	return e.putPullRequest(ctx, tx, *pr)
}

func (e *Engine) dismissReview(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, reviewer record.PhaseRow, pulls roundPulls, fact intake.PullRequestReview) error {
	if fact.ID == 0 || (e.cfg.CommentReviews && e.byReviewApp(fact.Author)) {
		return nil
	}
	sourceChanged := !slices.Contains(pr.DismissedReviewIDs, fact.ID)
	if sourceChanged {
		pr.DismissedReviewIDs = append(pr.DismissedReviewIDs, fact.ID)
	}
	return e.retireRoundReview(ctx, tx, s, pr, reviewer, pulls, fact.ID, reviewerKey(fact.Author), sourceChanged, "GitHub's review dismissal")
}

func (e *Engine) retireRoundReview(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, reviewer record.PhaseRow, pulls roundPulls, reviewID int64, author string, sourceChanged bool, reason string) error {
	// While the step waits for its attestation the reviewer can still hand off the request for changes
	// that sent the inputs back, so a dismissed request for changes stays until the step leaves that
	// wait (dropDismissedDecisions); a dismissed approval goes at once, so no later move, the merge's
	// gate's included, takes it.
	waiting := s.walk.Wait == record.StepWaitAttestation
	if worksLinks(s) && !s.reviewRoundStands() {
		linked, err := e.issuePullRequests(ctx, tx, s.issue, pulls.own)
		if err != nil {
			return err
		}
		pulls.others = linked.scoped
	}
	before := e.reviewRound(s.roundAt(), reviewer, pulls)
	// A vote need not be the currently displayed decision to be dismissed.
	update := func(row *record.PullRequest, current *record.ReviewDecision) (*record.ReviewDecision, error) {
		selected := current != nil && current.ReviewID == reviewID
		if row != pr {
			vote := reviewBy(row, author)
			if !selected && (vote.Decision == nil || vote.Decision.ReviewID != reviewID || vote.Dismissed) {
				return current, nil
			}
		}
		target := pr
		if !e.samePullRequest(*row, *pr) {
			var err error
			target, err = e.pullRequest(ctx, tx, row.Repo, row.Number)
			if err != nil || target == nil {
				return current, err
			}
		}
		found, retired := retireReview(target, reviewID)
		next := current
		if selected && !(waiting && current.State == "changes_requested") {
			next = nil
			if found {
				next = effectiveReview(target, nil, false)
			}
		}
		if row != pulls.own {
			target.ReviewDecision = next
		}
		if retired || next != current {
			if target == pr {
				sourceChanged = true
			} else if err := e.putPullRequest(ctx, tx, *target); err != nil {
				return current, err
			}
		}
		if row != target {
			*row = *target
		}
		return next, nil
	}
	changed := false
	if pulls.own != nil {
		next, err := update(pulls.own, reviewer.Decision)
		if err != nil {
			return err
		}
		if next != reviewer.Decision {
			reviewer.Decision = nameReviewTarget(pulls.own, next, reviewer.Decision)
			if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
				return err
			}
			changed = true
		}
	} else if d := reviewer.Decision; d != nil && d.ReviewID == reviewID && !(waiting && d.State == "changes_requested") {
		reviewer.Decision = nil
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return err
		}
		changed = true
	}
	sourceIsTarget := pulls.own == pr
	for i := range pulls.others {
		row := &pulls.others[i]
		sourceIsTarget = sourceIsTarget || e.samePullRequest(*row, *pr)
		prior := row.ReviewDecision
		next, err := update(row, prior)
		if err != nil {
			return err
		}
		changed = changed || next != prior
	}
	if !sourceIsTarget {
		prior := pr.ReviewDecision
		next, err := update(pr, prior)
		if err != nil {
			return err
		}
		changed = changed || next != prior
	}
	if sourceChanged {
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
	}
	if !changed {
		return nil
	}
	_, err := e.settleRound(ctx, tx, s, reviewer, pulls, before, reason)
	return err
}

// dropDismissedDecisions clears each decision of the round whose review GitHub dismissed while the
// step waited for its attestation (dismissReview keeps a request for changes for that wait), once
// the step leaves that wait: at its join's end (taskJoined), at a stop (stopTask), and at any move
// of the core's out of it (workflowcore's Save, through DropDismissedDecisions).
func (e *Engine) dropDismissedDecisions(ctx context.Context, tx pgx.Tx, s TaskScope) error {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || own == nil {
		return err
	}
	pulls, err := e.roundPullsOn(ctx, tx, s, own)
	if err != nil {
		return err
	}
	dismissed := slices.Clone(own.DismissedReviewIDs)
	for _, other := range pulls.others {
		dismissed = append(dismissed, other.DismissedReviewIDs...)
	}
	gone := func(d *record.ReviewDecision) bool {
		return d != nil && d.ReviewID != 0 && slices.Contains(dismissed, d.ReviewID)
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	if gone(reviewer.Decision) {
		found, _ := retireReview(own, reviewer.Decision.ReviewID)
		var next *record.ReviewDecision
		if found {
			next = effectiveReview(own, nil, false)
		}
		reviewer.Decision = nameReviewTarget(own, next, reviewer.Decision)
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return err
		}
	}
	for _, other := range pulls.others {
		if gone(other.ReviewDecision) {
			found, _ := retireReview(&other, other.ReviewDecision.ReviewID)
			var next *record.ReviewDecision
			if found {
				next = effectiveReview(&other, nil, false)
			}
			if err := e.PutLinkedDecision(ctx, tx, other.Repo, other.Number, next); err != nil {
				return err
			}
		}
	}
	return nil
}

// A linked pull request loses approvals of other code when its head changes, not requests for changes.
// Select again after retiring those approvals so a previously hidden vote can count.
func takeBackPushedDecision(pr *record.PullRequest) {
	if !pr.Linked {
		return
	}
	var votes map[string]record.ReviewerReview
	stale := func(d *record.ReviewDecision) bool {
		return d != nil && d.State != "changes_requested" && !classify.ApprovalStands(*pr, d.Head)
	}
	for author, vote := range pr.ReviewerReviews {
		if stale(vote.Decision) {
			if votes == nil {
				votes = maps.Clone(pr.ReviewerReviews)
			}
			vote.Decision, vote.Dismissed = nil, false
			votes[author] = vote
		}
	}
	if votes != nil {
		pr.ReviewerReviews = votes
	}
	if stale(pr.ReviewDecision) {
		pr.ReviewDecision = nil
	}
	if len(pr.ReviewerReviews) != 0 {
		pr.ReviewDecision = effectiveReview(pr, pr.ReviewDecision, false)
	}
}

// A head change can uncover a direct review fenced by a copied review, or change which approval
// applies. Reapply each kept submission independently, then select the round's decision again.
func (e *Engine) applyDirectReview(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest) (bool, error) {
	if !s.reviewRoundStands() || s.walk.Wait == record.StepWaitVerifying || (len(pr.ReviewerReviews) == 0 && !keptReviewAt(pr)) {
		return false, nil
	}
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return false, err
	}
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return false, err
	}
	isOwn := e.roundsOwn(own, *pr)
	if !isOwn && !(worksLinks(s) && pr.Linked) {
		return false, nil
	}
	applied := false
	roundStart := reviewRoundStart(s)
	apply := func(author string, vote record.ReviewerReview) {
		if !keptReviewerAt(pr.HeadSHA, vote) {
			return
		}
		kept := vote.Direct
		decision := kept.Decision
		raised := entry.StartedAt
		if decision != nil && decision.Person && !roundStart.IsZero() {
			raised = roundStart
		}
		if reviewPredatesRound(kept.Order.SubmittedAt, raised) {
			return
		}
		if slices.Contains(pr.DismissedReviewIDs, kept.Order.ID) {
			decision = nil
		}
		applyReviewerVote(pr, author, kept.Order, kept.Head, "", decision)
		applied = true
	}
	legacy := pr.ReviewerReviews == nil
	if legacy {
		apply("", legacyReview(pr))
	} else {
		for author, vote := range pr.ReviewerReviews {
			apply(author, vote)
		}
	}
	waiting := s.walk.Wait == record.StepWaitAttestation
	if isOwn {
		reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return false, err
		}
		next := effectiveReview(pr, reviewer.Decision, waiting)
		if next != reviewer.Decision && (next != nil || applied) {
			reviewer.Decision = nameReviewTarget(pr, next, reviewer.Decision)
			if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
				return false, err
			}
			if !applied {
				return true, nil
			}
		}
	} else {
		next := effectiveReview(pr, pr.ReviewDecision, waiting)
		if next != pr.ReviewDecision && (next != nil || applied) {
			pr.ReviewDecision = next
			applied = true
		}
	}
	if !applied {
		return false, nil
	}
	if legacy {
		// A kept review written by an older daemon cannot be assigned to a GitHub login.
		pr.ReviewerReviews = nil
	}
	return true, e.putPullRequest(ctx, tx, *pr)
}

func keptReviewAt(pr *record.PullRequest) bool {
	if pr.ReviewerReviews == nil {
		return keptReviewerAt(pr.HeadSHA, legacyReview(pr))
	}
	for _, vote := range pr.ReviewerReviews {
		if keptReviewerAt(pr.HeadSHA, vote) {
			return true
		}
	}
	return false
}

func keptReviewerAt(head string, vote record.ReviewerReview) bool {
	kept := vote.Direct
	if kept == nil || kept.Head != head || kept.Order.ID != vote.Seen.ID || vote.CopiedHead == "" || vote.CopiedHead == head {
		return false
	}
	fence, fenced := vote.Fences[kept.Head]
	return !fenced || kept.Order.After(fence)
}

// reviewedCommitStays is why review, a deciding review of the reviewer's own (byReviewer) that its
// round has just taken, leaves the commit the reviewer read where it stands
// (record.PhaseRow.ReviewedHead), entry being the run of the reviewer's entry where the task stands
// (entryRunOn), and "" where the review moves it to the head the daemon posted it at
// (record.SubmittedReview.Head).
//
// A review moves the commit only when it is of the entry that stands. The reviewer's run holds the
// task of an entry (record.RunEntry.Task), which a new generation's clear empties until the next
// entry is raised (record.Store.ClearTreeGeneration, StartPromotedWorker), and the daemon recorded
// the entry the reviewer's claim served when it submitted the review (record.SubmittedReview.Entry,
// supervise.Claim.ServingAt). The number is never reset and each entry raises it, so a review of
// an earlier entry - submitted before a re-admission and applied after it, however late, or before
// a carried hand-over's promotion and applied after it - names a number the run has left and moves
// nothing, and the first review of a new generation reads the whole change. No time is compared
// here: a review's submission time is GitHub's clock and an entry's is the daemon's, so the entry
// recorded with the review is what says whether the review read the round that stands. A run the
// store's upgrade filled from a row the entry upgrade filled (20261111225552_phase_entry) can hold
// no task, and a review of that round moves nothing. Where the commit stays, the cost is a next
// round that reads more: from an older commit, or the whole change. Who decides the round is not
// changed by any of this; a review of an earlier round decides nothing by a rule of its own
// (earlierRound), which compares those two clocks within answerSkew, and which review applies
// before this.
func reviewedCommitStays(review intake.PullRequestReview, entry record.Run) string {
	switch submitted := submission(review).Entry; {
	case entry.Entry.Task == "":
		return "the reviewer's run holds no entry's task"
	case submitted == 0:
		return "its claim served no entry when it submitted it"
	case submitted != entry.Entry.Entry:
		return fmt.Sprintf("it was submitted at entry %d and the reviewer's run stands at entry %d", submitted, entry.Entry.Entry)
	}
	return ""
}

// The worker's entry can start after the round, which already accepts a person's reviews.
func reviewRoundStart(s TaskScope) time.Time {
	if s.plan == nil {
		return time.Time{}
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	if task.ReviewRoundStartedAt != nil {
		return *task.ReviewRoundStartedAt
	}
	// A wait begun by an older daemon may not have a round clock yet.
	if (s.walk.Wait == record.StepWaitAgent || s.walk.Wait == record.StepWaitJoin) && task.StepWaitSince != nil {
		return *task.StepWaitSince
	}
	return time.Time{}
}

func reviewPredatesRound(submitted, start time.Time) bool {
	return !submitted.IsZero() && !start.IsZero() && submitted.Before(start.Add(-answerSkew))
}

func earlierRound(review intake.PullRequestReview, entry record.Run, byApp bool, wait record.StepWait, roundStart time.Time) (why string, seen bool) {
	if byApp && (wait == record.StepWaitAgent || wait == record.StepWaitJoin) {
		return fmt.Sprintf("the round is waiting for its start at reviewer entry %d", entry.Entry.Entry), true
	}
	if !byApp && !roundStart.IsZero() {
		if reviewPredatesRound(review.SubmittedAt, roundStart) {
			return fmt.Sprintf("it was submitted at %s before the review round began at %s", review.SubmittedAt, roundStart), true
		}
		return "", false
	}
	raised := entry.StartedAt
	if !reviewPredatesRound(review.SubmittedAt, raised) {
		return "", false
	}
	if !byApp {
		return fmt.Sprintf("it was submitted at %s, before entry %d was raised at %s", review.SubmittedAt, entry.Entry.Entry, raised), false
	}
	if submitted := submission(review).Entry; submitted != 0 && submitted != entry.Entry.Entry {
		return fmt.Sprintf("it was submitted at entry %d, at %s, before entry %d was raised at %s",
			submitted, review.SubmittedAt, entry.Entry.Entry, raised), false
	}
	return "", false
}

// reviewFresh compares the submission only with that author's fence.
func reviewFresh(pr *record.PullRequest, review intake.PullRequestReview) bool {
	seen := reviewBy(pr, reviewerKey(review.Author)).Seen
	return review.ID == 0 || (review.ID != pr.ReviewSeen.ID && review.ID != seen.ID && review.Order().After(seen))
}

// seeReview advances ReviewSeen without changing the round's decision.
func (e *Engine) seeReview(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, review intake.PullRequestReview) error {
	if review.ID == 0 || !reviewFresh(pr, review) {
		return nil
	}
	seeReviewerReview(pr, reviewerKey(review.Author), review.Order(), nil)
	return e.putPullRequest(ctx, tx, *pr)
}

// reviewHead is the head review read, which is the head its decision is recorded against and the
// head an approval of it is weighed at when the round ends (classify.ApprovalStands). The two
// sources differ because only one of them is the review's own. A review the review App submitted
// was posted by the daemon at the head the daemon's record holds (record.SubmittedReview.Head),
// which is why it decides the round at all (refusesRound); GitHub's commit_id for that same review
// is the pull request's head as GitHub holds it, and GitHub moves it onto each later head
// as well. Recorded from commit_id, an approval of the head it was posted at would
// stand for the head after it the moment that head arrived, approving code the reviewer never
// read. A person's review is recorded on the commit_id its webhook was delivered with, the head it
// decides on and the one GitHub had not yet moved.
func (e *Engine) reviewHead(review intake.PullRequestReview) string {
	if e.byReviewApp(review.Author) {
		return submission(review).Head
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
	byReopen           = "the pull request's reopen"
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
	r := e.pullRound(at, row, pulls.own, true)
	if r.outcome == roundRejected {
		return r
	}
	invalidated, onItsWay := r.invalidatesReport(), r.codeOnItsWay
	for i := range pulls.others {
		other := &pulls.others[i]
		if !mergesInRound(*other, false) {
			continue
		}
		o := e.pullRound(at, decisionRow(row, other.ReviewDecision), other, false)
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
// is the task's own (reviewRound). It judges nothing outside an open round.
func (e *Engine) pullRound(at phase.Phase, row record.PhaseRow, pr *record.PullRequest, own bool) round {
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
		if row.Decision.Person {
			if !completed {
				return round{waitsOnMergeState: classify.RoundWaitsOnMergeState(at, false, row, pr)}
			}
			if own && row.HandoffCommit != row.Decision.Head {
				return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.HeadSHA, reason: e.personApprovalUnreadReason(row, *pr)}
			}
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
		if !classify.RoundWaitsOnMergeState(at, false, row, pr) {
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
		return round{outcome: roundStuck, cause: stuckUndecided, head: pr.HeadSHA, reason: e.undecidedReason(row, *pr)}
	case classify.ApprovalSetAside(*pr, row.Decision.Head):
		ends := fmt.Sprintf("only an APPROVE of %s or a REQUEST_CHANGES ends the round", pr.HeadSHA)
		if e.cfg.CommentReviews {
			ends = verdictEnds(pr.HeadSHA)
		}
		return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.HeadSHA,
			reason: fmt.Sprintf("the reviewer approved %s on pull request %s, which does not approve head %s: a push since may have changed code, so %s",
				row.Decision.Head, prName(pr.Repo, pr.Number), pr.HeadSHA, ends)}
	}
	return round{}
}

// roundPulls keeps the task's own pull request (scopePullRequestRow), nil for none, and each open
// linked pull request for the task that works the links (worksLinks). Drafts stay among others:
// reviewRound skips them, but withPull needs their place to restore the flag before a fact.
type roundPulls struct {
	own    *record.PullRequest
	others []record.PullRequest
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
	pulls := roundPulls{own: own}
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

// personApprovalUnreadReason is what the architect is told of a round a person's approval of the
// head decides (record.ReviewDecision.Person) once the reviewer has completed at another head, or
// at none: the reviewer has not read the code the person approved, so the completion does not end
// the round on that approval (reviewRound).
func (e *Engine) personApprovalUnreadReason(row record.PhaseRow, pr record.PullRequest) string {
	completedAt := row.HandoffCommit
	if completedAt == "" {
		completedAt = "no head"
	}
	ends := fmt.Sprintf("only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round", pr.HeadSHA)
	if e.cfg.CommentReviews {
		ends = verdictEnds(pr.HeadSHA)
	}
	return fmt.Sprintf("a person approved head %s on pull request %s, and the reviewer completed its round at %s, so it has not read the approved code: %s",
		row.Decision.Head, prName(pr.Repo, pr.Number), completedAt, ends)
}

// verdictEnds is what ends a round stuck on another head's approval under Config.CommentReviews,
// where the reviewer decides by the verdict of its completion and not on GitHub.
func verdictEnds(head string) string {
	return fmt.Sprintf("only the reviewer's verdict at its completion at %s or a REQUEST_CHANGES ends the round", head)
}

// commentReviewsDecideNothing is what a stuck round's reason says of the review App's reviews
// under Config.CommentReviews, where the reviewer's verdict at its completion decides its round.
const commentReviewsDecideNothing = "under review_on_github comment no review of the review App decides a round"

// undecidedReason is what the architect is told of a round its reviewer completed with no review
// that decided it (stuckUndecided): what would end the round, and, when the daemon set a review
// aside that would otherwise have decided it, why it did (record.ReviewDecision.Refused).
func (e *Engine) undecidedReason(row record.PhaseRow, pr record.PullRequest) string {
	var reason string
	if e.cfg.CommentReviews {
		reason = fmt.Sprintf("the reviewer completed its round on pull request %s with no verdict that decides it: %s, so only the reviewer's verdict approve or changes at its completion at head %s, or an APPROVE of that head or a REQUEST_CHANGES from an account with write access to the repository, ends the round",
			prName(pr.Repo, pr.Number), commentReviewsDecideNothing, pr.HeadSHA)
	} else {
		reason = fmt.Sprintf("the reviewer completed its round on pull request %s with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing",
			prName(pr.Repo, pr.Number), pr.HeadSHA)
	}
	if row.Decision != nil && row.Decision.Refused != "" {
		reason += "; a review that would otherwise have decided this round was set aside - " + row.Decision.Refused
	}
	return reason
}

// settleRound acts on what the review round of s's task comes to (reviewRound, with row its
// reviewer's and pulls the pull requests of its round as the fact left them), and says whether it
// moved the issue. An ended round moves on, its request for changes back to the first step of the
// type implementation before the reviewer's; a stuck round is told to the architect, in a notice
// whose summary is by, the fact that wrote it. A technical handoff can defer its notice to a decisive
// read or the deadline (finishDeferredReview). Other undecided or mismatched reviews use the prior
// round for deduplication (stuckAs).
//
// A round GitHub will not merge from (stuckMergeState) is the one cause the reviewer cannot
// decide, and the whole of its path - its own dedup, its own message to the reviewer, a notice
// with no topic - is tellStuckMergeState's, which this asks for once.
func (e *Engine) settleRound(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pulls roundPulls, before round, by string) (bool, error) {
	return e.settleReview(ctx, tx, s, row, pulls, before, by, false)
}

func (e *Engine) settleReview(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pulls roundPulls, before round, by string, reviewerAnswered bool) (bool, error) {
	// A task whose step waits for a verifying runs no round (review, above): no fact settles one.
	if s.walk.Wait == record.StepWaitVerifying {
		return false, nil
	}
	issue, at := s.issue, s.at()
	r := e.reviewRound(s.roundAt(), row, pulls)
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
		if s.plan != nil && s.plan.TaskAttestations || record.IssueMerged(pulls.own) {
			ready, err := e.rejectedAttestation(ctx, tx, s, row, pulls.own, r.other)
			if err != nil || !ready {
				return false, err
			}
		}
		if joined > 0 {
			return true, e.reportJoined(ctx, tx, s, joined, 0, pulls.own)
		}
		return true, e.transition(ctx, tx, s, TriggerReviewRejected, record.TaskPlace{}, row, pulls.own, r.body)
	case roundApproved:
		ready, err := e.approveAttestation(ctx, tx, s, row)
		if err != nil || !ready {
			return false, err
		}
		if joined > 0 {
			return true, e.reportJoined(ctx, tx, s, joined, 0, pulls.own)
		}
		return true, e.transition(ctx, tx, s, TriggerReviewApproved, record.TaskPlace{}, row, pulls.own, "")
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
		cause = causeCompletion
	case intake.BasePush:
		return nil
	default:
		return nil
	}
	if err != nil {
		return err
	}
	if pr != nil {
		if settled != "" {
			cause = causeMove
			if settled == pr.HeadSHA {
				cause = causeHeadSettled
			}
		}
		prs = append(prs, *pr)
	}
	for at := range prs {
		owed, _, err := e.mergeStateOwed(ctx, tx, &prs[at], cause)
		if err != nil {
			return err
		}
		if owed {
			read := keyOf(prs[at])
			pg.OnCommit(ctx, func() { e.cfg.ReadMergeState(read) })
		}
	}
	return nil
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
	// causeOther moves neither the head nor the base and settles no checks of the head the record
	// stands at: a push, a review or a review request. It owes a read where a technical review at a
	// confirmed conflict or the review round waits on GitHub.
	causeOther mergeStateCause = iota
	// causeMove moves the head (an opened, a reopen, a synchronize), reports checks settled at
	// an unrecorded head, or moves the base (basePush). It owes a read in every workflow phase.
	causeMove
	// causeHeadSettled is a CI settlement of the head the record stands at
	// (intake.PullRequestChecks). It owes what causeOther owes, and the read
	// settlementRedecidesConflict owes.
	causeHeadSettled
	// causeCompletion is a reviewer's completion. It owes a read where the review round waits on
	// GitHub: the deferred technical review's read is the workflow core's (read_merge_state).
	causeCompletion
)

// mergeStateOwed reports whether the pull request needs a read, and returns the issue it read,
// if any. A read is owed only when the issue exists and is in the workflow. It is owed when
// the head or base moves, a CI settlement names a head the record does not hold, a new fact can
// change whether a reviewed conflict needs a merge, a settlement of the recorded head owes one
// (settlementRedecidesConflict), or a review needs an updated merge state to advance. cause is
// what the fact did to the pull request (mergeStateCause).
func (e *Engine) mergeStateOwed(ctx context.Context, tx pgx.Tx, pr *record.PullRequest, cause mergeStateCause) (bool, *record.Issue, error) {
	if pr.State != record.PullRequestOpen {
		return false, nil, nil
	}
	s, ok, err := e.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return false, nil, err
	}
	issue := &s.issue
	if !record.InWorkflow(*issue) {
		return false, issue, nil
	}
	if cause == causeMove {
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
	if cause != causeCompletion && e.technicalReviewReadOwed(s, reviewer, pr) {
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
	r := e.pullRound(s.roundAt(), reviewer, pr, own)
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
// here, where every backward move passes, so a hook sees a tester's fail and a worker's own move
// back as well as a review's.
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
	// A return into the phase it leaves, where no hook can name that move (phase.IsMovePair), such as
	// a task's one implementation step sent back to itself, counts the pass alone. Every other pair
	// is counted as it stands.
	if openMergeForHead(pr) || from == to && !phase.IsMovePair(from, to) {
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

// An open, unwithdrawn request at the current head excuses the move from the pair's count and its
// hooks.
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
// message keeps its fixed start, which a reader of a fleet greps the hooks' firings out by, where
// a notice or a prompt puts the task before its reason (taskLabel).
func taskSentence(w Walk) string {
	if !w.Stored {
		return ""
	}
	return fmt.Sprintf(" %s: %s.", planTaskLabel, w.Task)
}
