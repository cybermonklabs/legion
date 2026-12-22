package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type MergedPullRequestReport struct {
	Repo        string `json:"repo"`
	Number      int    `json:"number"`
	MergeCommit string `json:"mergeCommit"`
}

// takeReportedMerge does not use the caller's commits to advance the workflow. The normal
// GitHub merge path supplies the merge fact and decides which task, if any, the merge completes.
func (s *server) takeReportedMerge(w http.ResponseWriter, r *http.Request, position completionPosition, head string, report MergedPullRequestReport) (complete, recorded bool) {
	if _, err := ghrepo.Parse("reported pull request repository", report.Repo); err != nil || report.Number <= 0 ||
		!commitid.Valid(head) || !commitid.Valid(report.MergeCommit) {
		s.writeFailure(w, r, http.StatusBadRequest, "MERGE_REPORT_INVALID", "name the pull request's repository and number, its full head, and its full merge commit")
		return false, false
	}
	pr := position.pullRequest
	own := pr != nil && pr.Number == report.Number && s.renames.Same(pr.Repo, report.Repo)
	if !own {
		var linked *record.PullRequest
		err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			linked, err = ghrepo.Under(s.renames, report.Repo, func(name string) (*record.PullRequest, error) {
				return s.records.PullRequestRowByNumber(ctx, tx, name, report.Number)
			})
			return err
		})
		if err != nil {
			s.logRequestFailure(r, err, "api: read the pull request named in a merge report", "issue", position.issue.Key)
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the pull request record")
			return false, false
		}
		if linked == nil || linked.Issue != position.issue.Key || !linked.Linked {
			s.writeFailure(w, r, http.StatusConflict, "MERGE_REPORT_PULL_REQUEST", "the reported pull request is not the task's own or a pull request the issue links")
			return false, false
		}
		pr = linked
	}
	if s.confirmReportedMerge == nil {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "MERGE_REPORT_UNAVAILABLE", "cannot verify the merge with GitHub")
		return false, false
	}
	confirmed, err := s.confirmReportedMerge(r.Context(), *pr, head, report.MergeCommit)
	if err != nil {
		s.logRequestFailure(r, err, "api: confirm a reported merge with GitHub", "issue", position.issue.Key, "repo", pr.Repo, "pullRequest", pr.Number)
		s.writeFailure(w, r, http.StatusBadGateway, "MERGE_REPORT_UNAVAILABLE", "could not confirm the merge with GitHub; send the report again")
		return false, false
	}
	if !confirmed {
		s.writeFailure(w, r, http.StatusConflict, "MERGE_REPORT_NOT_CONFIRMED", "GitHub did not confirm this pull request merged at the reported head and merge commit")
		return false, false
	}
	// A linked pull request can merge while the task's own pull request still needs the merger.
	return own || position.pullRequest == nil, true
}
