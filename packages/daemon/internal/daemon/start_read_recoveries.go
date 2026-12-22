package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// pullRequestRead is what one read of an open pull request the record holds found
// (readRecordedPullRequest): held, the record the read started from, the zero record where it read
// nothing; updatedAt, GitHub's updated_at in its answer; recovered, each fact GitHub answered that
// held did not hold; and computing, whether GitHub is still computing the merge of the head. The
// daemon reads no reviews: a review reaches it as the review App's submission it records, or its
// webhook.
type pullRequestRead struct {
	held      record.PullRequest
	updatedAt time.Time
	recovered []recoveredFact
	computing bool
	headErr   error // the read saw a head the record did not take
}

// recoveredFact is one fact of a pull request that GitHub answered and its record did not hold:
// the field the recovered_by_boot_read line names it by, what the record held, and what GitHub
// answered.
type recoveredFact struct {
	field, recorded, read string
}

// recoveredFacts is each fact of pull, GitHub's answer for the pull request pr records, that pr did
// not hold, among those the read applies and an event brings: its state, a close or a merge (the
// pull_request webhook's closed); its head (its synchronize); its base (its edited, which intake
// decodes to no fact, so a read alone records the base); and whether its head merges into that
// base, which only a move of the head or of the base changes. Each of those moves owes a read the
// record keeps the debt of - a head move clears the answer, a push onto the base marks BaseMoved
// (mergeAnswerOwed) - so a changed answer on a record owed none is a push onto the base the daemon
// never got. So is `mergeable` null (UNKNOWN) for the head and base pr holds a computed answer
// for: GitHub recomputes whether a head merges after a push onto its base and starts that only
// once a client asks, so the start's read is often the first request after such a push, and is
// answered null
// (https://docs.github.com/en/rest/guides/using-the-rest-api-to-interact-with-your-git-database#checking-mergeability-of-pull-requests).
// GitHub's merge state is not among them: GitHub recomputes it as
// checks conclude and reviews are asked for, which owe a read only in an open review round
// (workflow's mergeStateOwed), so it differs at a start with no delivery lost.
func recoveredFacts(pr record.PullRequest, pull githubPullRequest) []recoveredFact {
	var facts []recoveredFact
	state := pull.State
	if pull.Merged {
		state = string(record.PullRequestMerged)
	}
	if state != string(pr.State) {
		facts = append(facts, recoveredFact{field: "state", recorded: string(pr.State), read: state})
	}
	head := storetext.Text(pull.Head.SHA)
	headMoved := head != "" && head != pr.HeadSHA
	if headMoved {
		facts = append(facts, recoveredFact{field: "head", recorded: pr.HeadSHA, read: head})
	}
	baseMoved := pr.Base != "" && pull.Base.Ref != "" && pull.Base.Ref != pr.Base
	if baseMoved {
		facts = append(facts, recoveredFact{field: "base", recorded: pr.Base, read: pull.Base.Ref})
	}
	if read := pull.mergeability(); state == string(record.PullRequestOpen) && mergeabilityComputed(pr.Mergeability) && read != pr.Mergeability &&
		(mergeabilityComputed(read) || !headMoved && !baseMoved) {
		facts = append(facts, recoveredFact{field: "mergeable", recorded: string(pr.Mergeability), read: string(read)})
	}
	return facts
}

// mergeabilityComputed says whether m is a verdict GitHub computed, MERGEABLE or CONFLICTING,
// rather than none ("") or `mergeable` null (UNKNOWN).
func mergeabilityComputed(m record.Mergeability) bool {
	return m == record.MergeabilityMergeable || m == record.MergeabilityConflicting
}

// mergeAnswerOwed says whether pr holds no answer about merging its head that the merge-state
// readers stop at: none read for its head (a head move clears it), `mergeable` null, an answer they
// read again (classify.MergeAnswerIncomplete: `unknown`, or `blocked` missing part of what the
// round decides it on), or one read before a push moved its base (BaseMoved).
func mergeAnswerOwed(pr record.PullRequest) bool {
	return pr.MergeState == record.MergeStateUnread || !mergeabilityComputed(pr.Mergeability) || classify.MergeAnswerIncomplete(pr) || pr.BaseMoved != ""
}

// startReadOwed says whether pr, an open pull request the record holds, is owed a read of GitHub
// that only the start read can make: its record holds no merge answer the readers stop at
// (mergeAnswerOwed), or a fact of it would owe the workflow a read of GitHub's merge state as it
// stands (workflow.Engine.MergeStateReadOwed). The reads such a record is owed - a ladder, a base's
// batch, a read a fact of the round asked for - are held in memory (queueMergeState,
// queueBaseMergeStates), so a restart ends them and the start read takes their place. A read of
// any other record repeats what the events brought, unless one was lost (readIssuesAtStart).
// A record whose debt the workflow's reads fail to work out is logged and owed one, so one record
// costs the start none of its reads; those reads run under a savepoint, which a statement the
// database refuses aborts in place of tx, the listing's transaction. It answers an error only
// where tx can be read no further: the savepoint could not be opened, released or rolled back.
func (w *workflowRuntime) startReadOwed(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (bool, error) {
	if mergeAnswerOwed(pr) {
		return true, nil
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("open the savepoint the start's debt of pull request %s#%d is read under: %w", pr.Repo, pr.Number, err)
	}
	owed, err := w.engine.MergeStateReadOwed(ctx, savepoint, pr)
	if err == nil {
		return owed, savepoint.Commit(ctx)
	}
	if ended := savepoint.Rollback(ctx); ended != nil {
		return false, errors.Join(err, fmt.Errorf("roll back the savepoint of the start's debt of pull request %s#%d: %w", pr.Repo, pr.Number, ended))
	}
	if ctx.Err() == nil {
		w.log.Warn("work out whether an open pull request's record owes the start a read; the start counts it owed and compares nothing of it",
			"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "error", err)
	}
	return true, nil
}

// startReads is what the start read's boot_read_summary line counts of its reads of the open pull
// requests the record holds (readIssuesAtStart): listed, those the listing named; read, those
// GitHub answered; failed, those whose read failed or that a rate limit left unread; owed, those
// of read whose
// record owed the start a read when it was listed, or owed one when it was read and lacked no
// other fact (startReadOwed, countStartRead); and recovered, those of read that lacked a fact
// GitHub answered and no debt explains. A read the daemon's stop cut short counts in none but
// listed. A reader sums recovered over the starts of a stretch of days, and read and failed against
// listed say how much of the record those starts read. caughtUp is whether the start read after the
// GitHub consumer applied what the stream held at the start (awaitGitHubBacklog), which each of its
// lines carries as backlog_caught_up.
type startReads struct {
	listed, read, failed, owed, recovered int
	caughtUp                              bool
}

// countStartRead counts answer, the start's read of one open pull request, in counted, read.owed
// saying whether its record owed the start a read as the listing read it, and logs its
// recovered_by_boot_read line where it lacked a fact GitHub answered and no debt explains. A record
// that comes to hold no merge answer the readers stop at only by the time it is read
// (mergeAnswerOwed of answer.held) - a push onto its base or a head move the stream's replay,
// running beside the start read, applied after the listing - has its mergeable left out, which
// that event owes a read of, and its other facts compared, and the cut decides at the listing. It
// counts as owed where no other fact differs. A read of a pull request its issue left on another
// repository (read.left) owes nothing: no merge answer is read of it again, so none is owed. A read
// of a task's pull request, which looks the pull request up by its branch, is no read of a record
// (answer.held is the zero record), and counts nothing.
func (w *workflowRuntime) countStartRead(counted *startReads, read startRead, answer pullRequestRead) {
	held := answer.held
	if held.Number == 0 {
		return
	}
	counted.read++
	recovered, owed := answer.recovered, read.owed
	lateDebt := !owed && !read.left && mergeAnswerOwed(held)
	if lateDebt {
		recovered = slices.DeleteFunc(recovered, func(fact recoveredFact) bool { return fact.field == "mergeable" })
	}
	switch {
	case owed || lateDebt && len(recovered) == 0:
		counted.owed++
		return
	case len(recovered) == 0:
		return
	}
	counted.recovered++
	fields := make([]string, 0, len(recovered))
	facts := make([]any, 0, len(recovered))
	for _, fact := range recovered {
		fields = append(fields, fact.field)
		facts = append(facts, slog.Group(fact.field, "recorded", fact.recorded, "read", fact.read))
	}
	w.log.Warn("recovered_by_boot_read", append([]any{"repo", held.Repo, "pullRequest", held.Number, "issue", held.Issue, "fields", fields,
		"head_updated_at", held.HeadUpdatedAt.UTC(), "state_read_at", held.StateReadAt.UTC(), "updated_at", answer.updatedAt.UTC(),
		"backlog_caught_up", counted.caughtUp}, facts...)...)
}
