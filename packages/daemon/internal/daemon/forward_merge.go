package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The read runs outside the fact transaction. The same observation fence applies before the
// GitHub call and before recording the answer, since the pull request can move during the read.
func (r *outbox) forwardMergeRead(ctx context.Context, row record.OutboxRow, payload record.ForwardMergeRead) error {
	var current bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := workflow.ForwardMergeReadAt(ctx, r.records, tx, row.Issue, payload)
		current = pr != nil
		return err
	}); err != nil {
		return fmt.Errorf("read the forward-merge observation of %s: %w", row.Issue, err)
	}
	if !current {
		r.log.Info("outbox forward-merge read is no longer owed; the row finishes", "row", row.ID, "issue", row.Issue,
			"pullRequest", payload.Number, "read", payload.ID, "head", payload.Head)
		return nil
	}
	answer := dispatch.ForwardMergeAnswer{From: payload.From, To: payload.Head}
	if payload.Carry {
		read, cancel := context.WithTimeout(githubrate.WithCaller(ctx, callerHeadCommits), issueRead)
		defer cancel()
		repo, err := ghrepo.Parse("the pull request's repository", payload.Repo)
		if err != nil {
			return err
		}
		served := r.repositories.serving(repo)
		github, err := implementClient(read, r.tokens, r.githubAPI, served)
		if err != nil {
			return fmt.Errorf("read the forward-merge graph of %s#%d: %w", repo, payload.Number, err)
		}
		graph, base, err := readForwardGraph(read, github, served, payload.From, payload.Head)
		if err != nil {
			return fmt.Errorf("read the forward-merge graph of %s#%d from %s to %s: %w", repo, payload.Number, payload.From, payload.Head, err)
		}
		carries := !graph.NewWork
		answer.Read, answer.Base, answer.BaseMergesOnly = true, base, &carries
	} else {
		// Earlier daemons queued observations that no task waited on.
		answer.Reason = "the legacy merge observation is no longer used"
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("forward-merge-read:%s:%d", row.Issue, row.ID),
		intake.ForwardMergeComputed{Issue: row.Issue, Read: payload, Answer: answer}, r.handlers...); err != nil {
		return fmt.Errorf("apply the forward-merge read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
	}
	return nil
}
