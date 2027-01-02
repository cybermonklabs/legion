package workflow

import (
	"cmp"
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) keepUncertainPriorMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, request Request) error {
	seq := issue.LastDispatchSeq
	if !intake.TaskRootReopened(ctx, issue.Key, seq) {
		return nil
	}
	history, err := e.store.MergeHistoryOf(ctx, tx, issue.Key)
	if err != nil || !history.MissingMetadata {
		return err
	}
	confirmed, err := e.store.ConsumeNeverMergedConfirmation(ctx, tx, issue.Key)
	if err != nil || confirmed {
		return err
	}
	first, err := e.store.MarkProcessed(ctx, tx, "merge-uncertain-reopen", fmt.Sprintf("%s:%d", issue.Key, seq))
	if err != nil || !first {
		return err
	}
	merge := history.Evidence.Merge
	var missing []string
	if merge.Head == "" {
		missing = append(missing, "head")
	}
	if merge.Base == "" {
		missing = append(missing, "base")
	}
	return e.enqueue(ctx, tx, issue.Key, record.MergeUncertain{
		ReopenSeq: seq, Requester: request.Requester, Person: request.Person, Request: request.Text,
		Repo: cmp.Or(merge.Repo, history.Repo), Missing: missing, Evidence: history.Evidence,
	})
}
