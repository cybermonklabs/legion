package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// resultWriteWriter names the result write in the rows it stores unread, in its bound log line and
// in its count of delivery.ResultsWriterBound.
const resultWriteWriter = "result_write"

// resultFactRetryAfter is the wait, in whole seconds, a record refused for a failed read of a fact
// its answer rests on asks for, where GitHub named no wait of its own.
const resultFactRetryAfter = 5

// settleResultWrite stores every fact the answer of the check's issue rests on before the record's
// transaction opens, with the result the request carries read as one the check already holds. It
// reads at most delivery.WriterFactReads facts and stores those past the bound unread
// (delivery.UnreadReadBound) under the request's log id. The first read that fails refuses the
// result. A failed shared default-branch read still stores its cause. Each round leaves the
// commit's own pull requests to readThroughPullRequests, which reads that key once after the
// record; settleRecordedResult stores the facts that answer exposes within the remaining reads.
// A carried result and a deployment with no GitHub App settle nothing and return no reads.
func (s *server) settleResultWrite(ctx context.Context, request *resultRequest) (*delivery.ReadCap, error) {
	if request.input.CarriedFrom != nil || s.deps.resultsGitHub() == nil {
		return nil, nil
	}
	issue := request.check.IssueKey
	if err := refuseHiddenResultCheck(ctx, s.deps.Store.Pool, request.callerProject, issue, request.input.Check); err != nil {
		return nil, err
	}
	pending := displaymodel.CheckResult{
		IssueKey: request.issueKey, CheckIssueKey: issue, CheckArtifactID: request.check.ArtifactID,
		CheckBlockID: request.check.BlockID, CommitSHA: request.input.Commit, Verdict: request.input.Verdict,
		CommitRepo: request.check.commitRepo, CreatedAt: s.clock().Now(),
	}
	reads := delivery.NewReadCap(delivery.WriterFactReads)
	_, err := (&ResultsFacts{s: s}).settleWith(ctx, issue, &pending, skipOwnCommitPulls(request),
		delivery.SettlePolicy{RefuseOnFailure: true, FailedBy: accesslog.LogID(ctx), Writer: resultWriteWriter}, reads)
	if err != nil {
		if accessErr := refuseHiddenResultCheck(ctx, s.deps.Store.Pool, request.callerProject, issue, request.input.Check); accessErr != nil {
			return reads, accessErr
		}
		return reads, factReadRefusal(err)
	}
	return reads, nil
}

// settleRecordedResult stores the facts the recorded result's answer still rests on, which the one
// read of its commit's pull requests exposes, within the reads the write has left. The result is
// recorded, so no read refuses it: a read that fails is stored unread under the request's log id.
// A write that reached its bound logs delivery.ResultsWriterBoundMessage with the facts it left
// unread and counts one under writer=result_write.
func (s *server) settleRecordedResult(ctx context.Context, request *resultRequest, reads *delivery.ReadCap) {
	if reads == nil {
		return
	}
	issue := request.check.IssueKey
	logID := accesslog.LogID(ctx)
	outcome, err := (&ResultsFacts{s: s}).Settle(ctx, issue,
		delivery.SettlePolicy{FailedBy: logID, Writer: resultWriteWriter}, reads)
	if err != nil {
		slog.Info("dispatch: a recorded result's writer could not store every fact its answer rests on",
			"issue", issue, "log_id", logID, "error", err)
	}
	if reads.Reached() {
		s.log().Info(delivery.ResultsWriterBoundMessage,
			"writer", resultWriteWriter, "issue", issue, "log_id", logID, "unread", outcome.Unread)
		delivery.ResultsWriterBound(s.deps.Metrics).Inc([2]string{"writer", resultWriteWriter})
	}
}

func (s *server) settleResultDefaultBranch(ctx context.Context, reader *delivery.FactReads, fact delivery.MissingFact, failedBy string) (storedUnread bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	answer := s.resultDefaultBranches.DoChan(strings.ToLower(fact.Repo), func() (any, error) {
		return s.readResultDefaultBranch(ctx, reader, fact, failedBy)
	})
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case result := <-answer:
		return result.Val.(bool), result.Err
	}
}

func (s *server) readResultDefaultBranch(ctx context.Context, reader *delivery.FactReads, fact delivery.MissingFact, failedBy string) (storedUnread bool, err error) {
	ctx = context.WithoutCancel(ctx)
	readCtx, cancel := s.clock().WithTimeout(ctx, s.gitHubDeadline())
	defer cancel()
	stored, _, err := delivery.StoredDefaultBranch(readCtx, reader.Pool, fact.Repo)
	if err != nil || stored.Branch != "" || stored.RefusedCause != "" {
		return false, err
	}
	err = reader.Resolve(readCtx, fact)
	if err == nil || errors.Is(err, delivery.ErrFactRefused) || errors.Is(err, delivery.ErrSendAllowanceSpent) {
		return false, err
	}
	storeCtx, done := s.clock().WithTimeout(ctx, s.gitHubDeadline())
	defer done()
	if storeErr := delivery.StoreUnread(storeCtx, reader.Pool, fact, delivery.UnreadReadFailed, failedBy, err); storeErr != nil {
		return false, errors.Join(err, storeErr)
	}
	return true, err
}

func skipOwnCommitPulls(request *resultRequest) func(delivery.MissingFact) bool {
	repo := ""
	switch {
	case request.check.commitRepo != nil:
		repo = *request.check.commitRepo
	case request.repo != nil:
		repo = *request.repo
	}
	return func(fact delivery.MissingFact) bool {
		return fact.Kind == delivery.FactCommitPulls && fact.Commit == request.input.Commit &&
			strings.EqualFold(fact.Repo, repo)
	}
}

func factReadRefusal(err error) error {
	again := fmt.Sprintf("record the result again in %s", time.Duration(resultFactRetryAfter)*time.Second)
	retryAfter := resultFactRetryAfter
	if limited, rateLimited := githubapp.AsRateLimit(err); rateLimited && limited.Wait > 0 {
		retryAfter = ratelimit.RetryAfterSeconds(limited.Wait)
		again = fmt.Sprintf("record the result again in %s, the wait GitHub named", time.Duration(retryAfter)*time.Second)
	}
	refusal := errorf(apicode.GitHubUnreadable,
		"GitHub could not be read for a fact this check's answer rests on: %s. Nothing was recorded: %s",
		gitHubReason(err), again)
	refusal.retryAfter = retryAfter
	return refusal
}

func (s *server) recordCommitPullCoverage(ctx context.Context, repo, sha, source string, at time.Time) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	if err := delivery.RecordCommitPullCoverage(ctx, s.deps.Store.Pool, repo, sha, source, at); err != nil {
		slog.Warn("dispatch: store that a recorded result's commit has its pull requests covered",
			"repo", repo, "commit", sha, "source", source, "error", err)
	}
}

func (s *server) storeCommitPullsUnread(ctx context.Context, repo, sha string, cause error) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: repo, Commit: sha}
	if err := delivery.StoreUnread(ctx, s.deps.Store.Pool, fact, delivery.UnreadReadFailed, accesslog.LogID(ctx), cause); err != nil {
		slog.Warn("dispatch: store a recorded result's commit's pull requests unread",
			"repo", repo, "commit", sha, "error", err)
	}
}

// recordRepositoryRefusal stores GitHub's refusal to let the App read repo, so that a later
// results read answers repository_unreadable from the store and reads GitHub for nothing. A 404
// of a commit is not such a refusal: GitHub answers it both for a repository the App cannot read
// and for a commit a readable repository does not hold, so only an answer that names the
// repository itself is stored.
func (s *server) recordRepositoryRefusal(ctx context.Context, repo string, cause error) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	if err := delivery.RecordRepositoryRefused(ctx, s.deps.Store.Pool, repo, gitHubReason(cause), resultWriteWriter); err != nil {
		slog.Warn("dispatch: store that the App cannot read a repository a result write asked about",
			"repo", repo, "error", err)
	}
}
