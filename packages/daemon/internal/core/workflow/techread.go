package workflow

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// A reviewer's technical handoff at a conflict needs GitHub's merge state to tell missing
// checks apart from an undecided review. An outstanding merge forward already answers it.
func technicalReadOwed(s State, t Task, row Row, pr PullRequest) bool {
	return !s.OutOfWorkflow && standing(t) == Reviewing && reviewedConflictingHead(row, pr) &&
		!owedMergeForward(s, pr, Reviewing)
}

// deferredStuck names the pull request, the head and the handoff record the deferred notice is of,
// so a later completion of the round, at another head or with another record, does not inherit the
// wait.
func deferredStuck(pr PullRequest, row Row) DeferredStuck {
	return DeferredStuck{Repo: pr.Repo, Number: pr.Number, Head: pr.Head, Record: row.Record, Version: row.Version}
}

// TechnicalReadSubject identifies the review place independently of the episode that holds it.
func TechnicalReadSubject(issue, task string, place int64) string {
	return issue + "/" + task + "/" + strconv.FormatInt(place, 10) + "/technical-read"
}

func technicalReadRef(issue string, row Row) WorkPoint {
	return WorkPoint{Kind: ObligationTechnicalRead, Subject: TechnicalReadSubject(issue, row.Task, row.Place), Episode: row.Decision.Deferred.Episode}
}

func (st *stepping) openTechnicalRead(row Row) Row {
	row.Decision.Deferred.Episode = int64(st.s.LastEffect + 1)
	ref := technicalReadRef(st.s.Issue, row)
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: ref.Kind, Subject: ref.Subject, Episode: ref.Episode,
		Owner: st.s.Owner, WorkLimit: core.TechnicalReadBound}})
	return row
}

func (st *stepping) closeTechnicalRead(row Row) {
	st.s.Rows = putRow(st.s.Rows, withoutDeferred(row))
	if ref := technicalReadRef(st.s.Issue, row); ref.Episode != 0 {
		st.forgetTechnicalRead(ref)
		st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: ref.Kind, Subject: ref.Subject, Episode: ref.Episode,
			Outcome: core.Answered}})
	}
}

// answerTechnicalRead ends each deferred read of t that GitHub's decisive answer about observed
// answers, a retired place's included, and says whether it ended the one of t's current review
// place (rolePlace): roundAfter's readEnded, which tells that round stuck.
func (st *stepping) answerTechnicalRead(t Task, observed PullRequest) bool {
	if observed.Mergeability != MergeabilityMergeable &&
		!(conflictRound(observed) && observed.Mergeability == MergeabilityConflicting && observed.HeadChecks == HeadChecksConcluded) {
		return false
	}
	place := rolePlace(t, Reviewer)
	ended := false
	for _, row := range st.s.Rows {
		if row.Task == t.ID && row.Role == Reviewer && row.Decision.Deferred != (DeferredStuck{}) && deferredFor(row, observed) {
			st.closeTechnicalRead(row)
			ended = ended || row.Place == place
		}
	}
	return ended
}

func (st *stepping) mootTechnicalRead(ref WorkPoint) {
	st.forgetTechnicalRead(ref)
	st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: ref.Kind, Subject: ref.Subject, Episode: ref.Episode,
		By: core.NoLongerWanted}})
}

func (st *stepping) forgetTechnicalRead(ref WorkPoint) {
	if i := slices.Index(st.s.TechnicalReads, ref); i >= 0 {
		st.s.TechnicalReads = slices.Delete(slices.Clone(st.s.TechnicalReads), i, i+1)
		if len(st.s.TechnicalReads) == 0 {
			st.s.TechnicalReads = nil
		}
	}
}

// TechnicalReadRow selects the handoff that owns this episode, not just the reviewer's current row.
// The loader reads the awaited pull request of the same row (workflowcore's technicalReadSubject).
func TechnicalReadRow(s State, ref WorkPoint) (Row, bool) {
	for _, row := range s.Rows {
		if row.Role == Reviewer && row.Decision.Deferred.Episode == ref.Episode && ref.Episode != 0 &&
			TechnicalReadSubject(s.Issue, row.Task, row.Place) == ref.Subject {
			return row, true
		}
	}
	return Row{}, false
}

// technicalReadTask keeps a wait at its review or during the serial test before that review, even
// while the task is held there. A retired line or a move past the round no longer needs the read.
func technicalReadTask(s State, row Row) (Task, bool) {
	i, found := taskIndex(s.Tasks, row.Task)
	if !found || s.OutOfWorkflow {
		return Task{}, false
	}
	t := s.Tasks[i]
	review, ok := stepAt(t, row.Place)
	if !ok || review.Role != Reviewer || review.Phase != Reviewing ||
		t.State != TaskRunning && t.State != TaskHeld {
		return Task{}, false
	}
	current, ok := stepAt(t, t.At)
	return t, ok && (t.At == row.Place || t.At < row.Place && current.Phase == Testing)
}

func technicalReadPoint(s State, at core.Time, ref WorkPoint) (State, []Effect) {
	st := &stepping{s: s, at: at}
	row, found := TechnicalReadRow(s, ref)
	if !found {
		// A record write may have already removed the row but left its table entry.
		if slices.Contains(s.TechnicalReads, ref) {
			st.mootTechnicalRead(ref)
		}
		return st.s, st.effects
	}
	t, wanted := technicalReadTask(s, row)
	pr := s.TechnicalReadPull
	tells := false
	if wanted && deferredFor(row, pr) {
		if t.State == TaskHeld || t.At != row.Place {
			return s, nil
		}
		tells = !owedMergeForward(s, pr, Reviewing)
		if tells && s.Lingers {
			return s, nil
		}
	}
	row = withoutDeferred(row)
	st.s.Rows = putRow(st.s.Rows, row)
	st.mootTechnicalRead(ref)
	if tells {
		r := reviewRound(st.s, t, row, at)
		var fresh bool
		if r.outcome == roundStuck {
			if r.cause == stuckMergeState {
				fresh = st.markStuckMergeState(row, r)
			} else {
				fresh = st.markStuckRound(row, r, false)
			}
		}
		if fresh {
			st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: s.Owner, Kind: NoticeReviewStuck,
				Task: t.ID, Place: row.Place, Role: Reviewer, Phase: Reviewing, Summary: "the wait for a merge-state answer expired",
				Why: r.reason, Topic: stuckReviewerTopic(s, t, row.Place)}})
		}
	}
	return st.s, st.effects
}

// reconcileTechnicalReads ends waits whose facts no longer hold. Only the targeted work point
// expires a valid wait. The table also names waits whose phase row the engine already removed.
func (st *stepping) reconcileTechnicalReads(before State, observed *PullRequestEvent) {
	var pr PullRequest
	if observed != nil {
		pr = observed.PullRequest
		if observed.Cause == CauseChecks {
			// A CI settlement's observed head is not necessarily the head the record still holds.
			pr.Head, pr.State = before.PullRequestBefore.Head, before.PullRequestBefore.State
		}
	}
	for _, old := range before.Rows {
		deferred := old.Decision.Deferred
		if deferred.Episode == 0 {
			continue
		}
		ref := technicalReadRef(before.Issue, old)
		row := rowAt(st.s.Rows, old.Task, old.Place, Reviewer)
		if row.Decision.Deferred.Episode == ref.Episode {
			_, wanted := technicalReadTask(st.s, row)
			moved := pr.State != "" && pr.Repo == deferred.Repo && pr.Number == deferred.Number && !deferredFor(row, pr)
			if wanted && !moved && deferred.Record == row.Record && deferred.Version == row.Version {
				continue
			}
			st.s.Rows = putRow(st.s.Rows, withoutDeferred(row))
		}
		if !slices.ContainsFunc(st.effects, func(f Effect) bool {
			return f.Kind == EffectClose && f.Close.Kind == ref.Kind && f.Close.Subject == ref.Subject && f.Close.Episode == ref.Episode
		}) {
			st.mootTechnicalRead(ref)
		}
	}
	for _, ref := range before.TechnicalReads {
		if _, found := TechnicalReadRow(before, ref); !found {
			st.mootTechnicalRead(ref)
		}
	}
}

// reviewedHead is row keeping the commit a review step's completion read, as the engine's
// recordStepReview keeps it before the move can raise another agent's entry: the step's next task
// names it as the last reviewed commit. Only a step's run keeps a type, so a run that kept the type
// review is a step's. Only the entry that stands moves it, from a run whose given task no generation
// clear emptied. A role the deployment defines keeps one commit; a role of the issue's plan keeps
// each agent's newest review under the run's claim and entry, and only a commit spelled as a head,
// since the task names it as one.
func reviewedHead(s State, row Row, entry Run, r Report) Row {
	if entry.Role != r.Role || !entry.ReviewType || !entry.Given || r.Entry != entry.Entry {
		return row
	}
	if keepsOneCommit(s, r.Role) {
		if r.Commit != "" {
			row.ReviewedHead = r.Commit
		}
		return row
	}
	if !isHead(r.Commit) {
		return row
	}
	row.Reviews = putReviewRead(row.Reviews, ReviewRead{Claim: entry.Claim, Head: r.Commit, Entry: entry.Entry})
	row.ReviewedHead = r.Commit
	return row
}

// isHead is reviewround.IsHead, the one spelling of a head GitHub reports, which
// TestIsHeadIsReviewroundsSpelling holds the two to.
func isHead(commit string) bool {
	if len(commit) != 40 {
		return false
	}
	for _, c := range []byte(commit) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func putReviewRead(reviews []ReviewRead, read ReviewRead) []ReviewRead {
	return put(reviews, read, func(x, y ReviewRead) int { return cmp.Compare(x.Claim, y.Claim) })
}
