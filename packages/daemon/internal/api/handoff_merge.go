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

// mergeReportNotCurrent is the refusal of a merge report from a claim that is not the merger on its
// current merge run (MERGE_REPORT_NOT_CURRENT).
const mergeReportNotCurrent = "only the merger on its current merge run can report a merge"

// takeReportedMerge does not use the caller's commits to advance the workflow. The normal
// GitHub merge path supplies the merge fact and decides which task, if any, the merge completes.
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

// repeatsRecordedMerge says whether report, sent by a merger whose claim serves no run, names the
// merge the record holds as GitHub reported it: the pull request whose report completes the
// merger's step (completesTheMerge), merged at head with the reported merge commit. Only such a
// report goes on, to the workflow core, which answers it from the merger's receipt of the
// completion at head in this generation or refuses it. GitHub is not asked, so a claim that serves
// no run records no merge; and the receipt names the claim and the commit alone, so it never
// vouches for another pull request or merge commit. Any other report is refused.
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

// completesTheMerge says whether a merge of the reported pull request completes the merger's step:
// the task's own pull request, or a linked one when the task has none. A linked pull request can
// merge while the task's own pull request still needs the merger.
func completesTheMerge(position completionPosition, own bool) bool {
	return own || position.pullRequest == nil
}

// reportedPullRequest is the record of the pull request report names, the task's own or one the
// issue links, and whether it is the task's own. It refuses a report of the wrong form, and one of
// any other pull request.
func (s *server) reportedPullRequest(w http.ResponseWriter, r *http.Request, position completionPosition, head string, report MergedPullRequestReport) (pr record.PullRequest, own, ok bool) {
	if _, err := ghrepo.Parse("reported pull request repository", report.Repo); err != nil || report.Number <= 0 ||
		!commitid.Valid(head) || !commitid.Valid(report.MergeCommit) {
		s.writeFailure(w, r, http.StatusBadRequest, "MERGE_REPORT_INVALID", "name the pull request's repository and number, its full head, and its full merge commit")
		return record.PullRequest{}, false, false
	}
	if held := position.pullRequest; held != nil && held.Number == report.Number && s.renames.Same(held.Repo, report.Repo) {
		return *held, true, true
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
