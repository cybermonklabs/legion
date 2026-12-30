package api

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// resultWriteWriter names the result write in the rows it stores unread, in its bound log line and
// in its count of delivery.ResultsWriterBound.
const resultWriteWriter = core.ResultWriteWriter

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
	if request.input.CarriedFrom != nil || s.Deps.ResultsGitHubForAPI() == nil {
		return nil, nil
	}
	issue := request.check.IssueKey
	if err := refuseHiddenResultCheck(ctx, s.Deps.Store.Pool, request.callerProject, issue, request.input.Check); err != nil {
		return nil, err
	}
	pending := displaymodel.CheckResult{
		IssueKey: request.issueKey, CheckIssueKey: issue, CheckArtifactID: request.check.ArtifactID,
		CheckBlockID: request.check.BlockID, CommitSHA: request.input.Commit, Verdict: request.input.Verdict,
		CommitRepo: request.check.commitRepo, RunBranch: request.input.RunBranch, CIAbsent: request.check.ciAbsent, CreatedAt: s.Clock().Now(),
	}
	reads := delivery.NewReadCap(delivery.WriterFactReads)
	_, err := s.SettleResultsWith(ctx, issue, &pending, skipOwnCommitPulls(pending.CommitSHA, resultPullRepository(pending.CommitRepo, request.repo)),
		delivery.SettlePolicy{RefuseOnFailure: true, FailedBy: accesslog.LogID(ctx), Writer: resultWriteWriter}, reads)
	if err != nil {
		if accessErr := refuseHiddenResultCheck(ctx, s.Deps.Store.Pool, request.callerProject, issue, request.input.Check); accessErr != nil {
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
func (s *server) settleRecordedResult(ctx context.Context, issue, commit string, repo *string, reads *delivery.ReadCap) {
	if reads == nil {
		return
	}
	logID := accesslog.LogID(ctx)
	outcome, err := s.SettleResultsWith(ctx, issue, nil, skipOwnCommitPulls(commit, repo),
		delivery.SettlePolicy{FailedBy: logID, Writer: resultWriteWriter}, reads)
	if err != nil {
		slog.Info("dispatch: a recorded result's writer could not store every fact its answer rests on",
			"issue", issue, "log_id", logID, "error", err)
	}
	if reads.Reached() {
		s.Log().Info(delivery.ResultsWriterBoundMessage,
			"writer", resultWriteWriter, "issue", issue, "log_id", logID, "unread", outcome.Unread)
		delivery.ResultsWriterBound(s.Deps.Metrics).Inc([2]string{"writer", resultWriteWriter})
	}
}

func resultPullRepository(recorded, issue *string) *string {
	if recorded != nil {
		return recorded
	}
	return issue
}

func skipOwnCommitPulls(commit string, repo *string) func(delivery.MissingFact) bool {
	return func(fact delivery.MissingFact) bool {
		return repo != nil && fact.Kind == delivery.FactCommitPulls && fact.Commit == commit &&
			strings.EqualFold(fact.Repo, *repo)
	}
}

func factReadRefusal(err error) error {
	again := fmt.Sprintf("record the result again in %s", time.Duration(resultFactRetryAfter)*time.Second)
	retryAfter := resultFactRetryAfter
	if limited, rateLimited := githubapp.AsRateLimit(err); rateLimited && limited.Wait > 0 {
		retryAfter = ratelimit.RetryAfterSeconds(limited.Wait)
		again = fmt.Sprintf("record the result again in %s, the wait GitHub named", time.Duration(retryAfter)*time.Second)
	}
	refusal := core.Errorf(apicode.GitHubUnreadable,
		"GitHub could not be read for a fact this check's answer rests on: %s. Nothing was recorded: %s",
		githubapp.Reason(err), again)
	refusal.RetryAfter = retryAfter
	return refusal
}

func (s *server) recordCommitPullCoverage(ctx context.Context, repo, sha, source string, at time.Time) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return
	}
	if err := delivery.RecordCommitPullCoverage(ctx, s.Deps.Store.Pool, repo, sha, source, at); err != nil {
		slog.Warn("dispatch: store that a recorded result's commit has its pull requests covered",
			"repo", repo, "commit", sha, "source", source, "error", err)
	}
}

func (s *server) storeCommitPullsUnread(ctx context.Context, repo, sha string, cause error) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return
	}
	fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: repo, Commit: sha}
	if err := delivery.StoreUnread(ctx, s.Deps.Store.Pool, fact, delivery.UnreadReadFailed, accesslog.LogID(ctx), cause); err != nil {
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
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return
	}
	if err := delivery.RecordRepositoryRefused(ctx, s.Deps.Store.Pool, repo, githubapp.Reason(cause), resultWriteWriter); err != nil {
		slog.Warn("dispatch: store that the App cannot read a repository a result write asked about",
			"repo", repo, "error", err)
	}
}
