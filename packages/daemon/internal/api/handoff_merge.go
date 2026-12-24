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

const mergeReportNotCurrent = "only the merger on its current merge run can report a merge"

func (s *server) takeReportedMerge(w http.ResponseWriter, r *http.Request, position completionPosition, head string, report MergedPullRequestReport) (complete, recorded bool) {
	pr, own, ok := s.reportedPullRequest(w, r, position, head, report)
	if !ok {
		return false, false
	}
	if s.confirmReportedMerge == nil {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "MERGE_REPORT_UNAVAILABLE", "cannot verify the merge with GitHub")
		return false, false
	}
	confirmed, err := s.confirmReportedMerge(r.Context(), pr, head, report.MergeCommit)
	if err != nil {
		s.logRequestFailure(r, err, "api: verify and record a reported merge", "issue", position.issue.Key, "repo", pr.Repo, "pullRequest", pr.Number)
		s.writeFailure(w, r, http.StatusBadGateway, "MERGE_REPORT_UNAVAILABLE", "could not verify and record the merge; send the report again")
		return false, false
	}
	if !confirmed {
		s.writeFailure(w, r, http.StatusConflict, "MERGE_REPORT_NOT_CONFIRMED", "GitHub did not confirm this pull request merged at the reported head and merge commit")
		return false, false
	}
	return completesTheMerge(position, own), true
}

func (s *server) repeatsRecordedMerge(w http.ResponseWriter, r *http.Request, position completionPosition, head string, report MergedPullRequestReport) bool {
	pr, own, ok := s.reportedPullRequest(w, r, position, head, report)
	if !ok {
		return false
	}
	if !completesTheMerge(position, own) || pr.State != record.PullRequestMerged || pr.HeadSHA != head || pr.MergeSHA != report.MergeCommit {
		s.writeFailure(w, r, http.StatusConflict, "MERGE_REPORT_NOT_CURRENT", mergeReportNotCurrent)
		return false
	}
	return true
}

func completesTheMerge(position completionPosition, own bool) bool {
	return own || position.pullRequest == nil
}

func (s *server) reportedPullRequest(w http.ResponseWriter, r *http.Request, position completionPosition, head string, report MergedPullRequestReport) (pr record.PullRequest, own, ok bool) {
	if _, err := ghrepo.Parse("reported pull request repository", report.Repo); err != nil || report.Number <= 0 ||
		!commitid.Valid(head) || !commitid.Valid(report.MergeCommit) {
		s.writeFailure(w, r, http.StatusBadRequest, "MERGE_REPORT_INVALID", "name the pull request's repository and number, its full head, and its full merge commit")
		return record.PullRequest{}, false, false
	}
	if held := position.pullRequest; held != nil && held.Number == report.Number && s.renames.Same(held.Repo, report.Repo) {
		return *held, true, true
	}
	if !worksLinks(position) {
		s.writeFailure(w, r, http.StatusConflict, "MERGE_REPORT_PULL_REQUEST", "the reported pull request is not the task's own")
		return record.PullRequest{}, false, false
	}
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
		return record.PullRequest{}, false, false
	}
	if linked == nil || linked.Issue != position.issue.Key || !linked.Linked {
		s.writeFailure(w, r, http.StatusConflict, "MERGE_REPORT_PULL_REQUEST", "the reported pull request is not the task's own or a pull request the issue links")
		return record.PullRequest{}, false, false
	}
	return *linked, false, true
}
