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

type pullRequestRead struct {
	held      record.PullRequest
	updatedAt time.Time
	recovered []recoveredFact
	computing bool
}

type recoveredFact struct {
	field, recorded, read string
}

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

func mergeabilityComputed(m record.Mergeability) bool {
	return m == record.MergeabilityMergeable || m == record.MergeabilityConflicting
}

func mergeAnswerOwed(pr record.PullRequest) bool {
	return pr.MergeState == record.MergeStateUnread || !mergeabilityComputed(pr.Mergeability) || classify.MergeAnswerIncomplete(pr) || pr.BaseMoved != ""
}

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

type startReads struct {
	listed, read, failed, owed, recovered int
	caughtUp                              bool
}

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
