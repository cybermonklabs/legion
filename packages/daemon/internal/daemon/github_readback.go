package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghanswer"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// githubReader reads from GitHub the pull request, review, commit checks and workflow run attempt
// a GitHub delivery names (intake.GitHubReader), so intake applies a delivered fact only as GitHub
// answers it (intake's github_readback.go). Every read is made as the implement App, of the
// repository GitHub serves the delivery's repository under (readBack), and each of the four counts
// under a caller kind of its own.
type githubReader struct{ w *workflowRuntime }

// githubReadBack is the runtime's githubReader: the consumers' four GitHub readers
// (intake.ConsumerSpec.WithGitHub), and the reads of a kept merge, review or checks settlement
// (resolveKeptMerge, resolveKeptReview, resolveKeptChecks).
func (w *workflowRuntime) githubReadBack() intake.GitHubReader {
	return githubReader{w: w}
}

// absentStatuses are GitHub's answers that it holds no such thing: 404, and 410 for one it held
// and deleted. absentCommitStatuses adds the 422 GitHub answers a read of a commit the repository
// does not hold.
var (
	absentStatuses       = []int{http.StatusNotFound, http.StatusGone}
	absentCommitStatuses = []int{http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity}
)

// PullRequest reads pull request number of repo (GET /pulls/{number}), whose merge a delivery
// says happened (intake.ReadMergeBack). Its URL is readPullRequest's, so the two share what the
// etags keep of it.
func (r githubReader) PullRequest(ctx context.Context, repo string, number int) (ghanswer.PullRequest, bool, error) {
	ctx = githubrate.WithCaller(ctx, callerMergeReadBack)
	repository, err := ghrepo.Parse("the delivery's repository", repo)
	if err != nil {
		return ghanswer.PullRequest{}, false, err
	}
	var pull struct {
		State          string    `json:"state"`
		Merged         bool      `json:"merged"`
		MergeCommitSHA string    `json:"merge_commit_sha"`
		MergedAt       time.Time `json:"merged_at"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	found, err := r.w.readBack(ctx, repository, fmt.Sprintf("read pull request %s#%d", repository, number), absentStatuses,
		func(ctx context.Context, github githubrest.Client) error {
			return github.Get(ctx, "/pulls/"+strconv.Itoa(number), &pull)
		})
	if !found || err != nil {
		return ghanswer.PullRequest{}, false, err
	}
	return ghanswer.PullRequest{State: pull.State, Merged: pull.Merged, MergeCommitSHA: pull.MergeCommitSHA,
		HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt}, true, nil
}

// Review reads review id of pull request number of repo (GET /pulls/{number}/reviews/{id}): its
// state, commit, author, whole body and submission time (intake.ReadReviewBack). A review whose
// pull_request_url names another pull request than number is one GitHub holds on no such pull
// request: the review a delivery names by id decides only on the pull request the delivery names.
func (r githubReader) Review(ctx context.Context, repo string, number int, id int64) (ghanswer.Review, bool, error) {
	ctx = githubrate.WithCaller(ctx, callerReviewReadBack)
	repository, err := ghrepo.Parse("the delivery's repository", repo)
	if err != nil {
		return ghanswer.Review{}, false, err
	}
	var review struct {
		State          string    `json:"state"`
		CommitID       string    `json:"commit_id"`
		Body           string    `json:"body"`
		SubmittedAt    time.Time `json:"submitted_at"`
		PullRequestURL string    `json:"pull_request_url"`
		User           struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	found, err := r.w.readBack(ctx, repository, fmt.Sprintf("read review %d of %s#%d", id, repository, number), absentStatuses,
		func(ctx context.Context, github githubrest.Client) error {
			return github.Get(ctx, "/pulls/"+strconv.Itoa(number)+"/reviews/"+strconv.FormatInt(id, 10), &review)
		})
	if !found || err != nil {
		return ghanswer.Review{}, false, err
	}
	if !strings.HasSuffix(review.PullRequestURL, "/pulls/"+strconv.Itoa(number)) {
		r.w.log.Warn("workflow: GitHub answers the review a delivery names on another pull request, so it is read as no review of the delivery's",
			"repo", repository.String(), "pullRequest", number, "review", id, "pull_request_url", review.PullRequestURL)
		return ghanswer.Review{}, false, nil
	}
	return ghanswer.Review{State: review.State, CommitID: review.CommitID, Author: review.User.Login, Body: review.Body,
		SubmittedAt: review.SubmittedAt}, true, nil
}

// checkRunAnswer is one check run of GitHub's list of a commit's check runs.
type checkRunAnswer struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// checkSuiteAnswer is one check suite of GitHub's list of a commit's check suites.
type checkSuiteAnswer struct {
	ID  int64 `json:"id"`
	App struct {
		ID int64 `json:"id"`
	} `json:"app"`
	Status       string     `json:"status"`
	Conclusion   string     `json:"conclusion"`
	PullRequests []struct{} `json:"pull_requests"`
}

// commitStatusAnswer is one commit status of GitHub's list of a commit's statuses.
type commitStatusAnswer struct {
	Context   string    `json:"context"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
}

// Checks reads every check run of commit sha of repo, older runs of a name among them
// (GET /commits/{sha}/check-runs?filter=all), every check suite of it
// (GET /commits/{sha}/check-suites) and every commit status of it (GET /commits/{sha}/statuses),
// each through all its pages (intake.ReadChecksBack).
func (r githubReader) Checks(ctx context.Context, repo, sha string) (ghanswer.Checks, bool, error) {
	ctx = githubrate.WithCaller(ctx, callerChecksReadBack)
	repository, err := ghrepo.Parse("the delivery's repository", repo)
	if err != nil {
		return ghanswer.Checks{}, false, err
	}
	commit := "/commits/" + url.PathEscape(sha)
	var runs []checkRunAnswer
	var suites []checkSuiteAnswer
	var statuses []commitStatusAnswer
	found, err := r.w.readBack(ctx, repository, fmt.Sprintf("read the checks of %s at %s", repository, sha), absentCommitStatuses,
		func(ctx context.Context, github githubrest.Client) error {
			var err error
			if runs, err = githubrest.GetListPages[checkRunAnswer](ctx, github, commit+"/check-runs?filter=all", "check_runs"); err != nil {
				return err
			}
			if suites, err = githubrest.GetListPages[checkSuiteAnswer](ctx, github, commit+"/check-suites", "check_suites"); err != nil {
				return err
			}
			statuses, err = githubrest.GetPages[commitStatusAnswer](ctx, github, commit+"/statuses")
			return err
		})
	if !found || err != nil {
		return ghanswer.Checks{}, false, err
	}
	checks := ghanswer.Checks{Runs: make([]ghanswer.CheckRun, 0, len(runs)), Suites: make([]ghanswer.CheckSuite, 0, len(suites)),
		Statuses: make([]ghanswer.CommitStatus, 0, len(statuses))}
	for _, run := range runs {
		checks.Runs = append(checks.Runs, ghanswer.CheckRun{Name: run.Name, ID: run.ID, Status: run.Status, Conclusion: run.Conclusion})
	}
	for _, suite := range suites {
		checks.Suites = append(checks.Suites, ghanswer.CheckSuite{ID: suite.ID, AppID: suite.App.ID, Status: suite.Status,
			Conclusion: suite.Conclusion, PullRequests: len(suite.PullRequests)})
	}
	for _, status := range statuses {
		checks.Statuses = append(checks.Statuses, ghanswer.CommitStatus{Context: status.Context, State: status.State, CreatedAt: status.CreatedAt})
	}
	return checks, true, nil
}

// WorkflowRun reads attempt of workflow run id of repo (GET /actions/runs/{id}/attempts/{attempt},
// or GET /actions/runs/{id} for a delivery that names no attempt), with repo's default branch, the
// branch a watched run must have run on (intake's readWatchedRunBack). The default branch is read
// only for a run GitHub holds: the kept read (defaultBranches.Named), and GitHub's answer now
// (defaultBranches.Fresh) where the kept one is not the run's branch or GitHub refused the token
// it was read with, since a kept branch from before a rename would turn a real failure away and
// its message is acknowledged.
func (r githubReader) WorkflowRun(ctx context.Context, repo string, id, attempt int) (ghanswer.WorkflowRun, bool, error) {
	ctx = githubrate.WithCaller(ctx, callerWatchedRunReadBack)
	repository, err := ghrepo.Parse("the delivery's repository", repo)
	if err != nil {
		return ghanswer.WorkflowRun{}, false, err
	}
	path := "/actions/runs/" + strconv.Itoa(id)
	if attempt > 0 {
		path += "/attempts/" + strconv.Itoa(attempt)
	}
	var run struct {
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		HeadRepository struct {
			FullName string `json:"full_name"`
		} `json:"head_repository"`
		Path       string    `json:"path"`
		Event      string    `json:"event"`
		Status     string    `json:"status"`
		Conclusion string    `json:"conclusion"`
		HeadBranch string    `json:"head_branch"`
		RunAttempt int       `json:"run_attempt"`
		UpdatedAt  time.Time `json:"updated_at"`
	}
	what := fmt.Sprintf("read attempt %d of run %d of %s", attempt, id, repository)
	found, err := r.w.readBack(ctx, repository, what, absentStatuses,
		func(ctx context.Context, github githubrest.Client) error {
			return github.Get(ctx, path, &run)
		})
	if !found || err != nil {
		return ghanswer.WorkflowRun{}, false, err
	}
	owner := r.w.repositories.serving(repository).Owner()
	named, err := r.w.defaultBranches.Named(ctx, repository)
	if githubAnswered(err, http.StatusUnauthorized) {
		r.w.forget.Forget(appauth.Implement, owner)
		named, err = r.w.defaultBranches.Fresh(ctx, repository)
	} else if err == nil && named.DefaultBranch != run.HeadBranch {
		named, err = r.w.defaultBranches.Fresh(ctx, repository)
	}
	if err != nil {
		if later, limited := r.w.readBackLimited(owner, what, err); limited {
			return ghanswer.WorkflowRun{}, false, later
		}
		return ghanswer.WorkflowRun{}, false, fmt.Errorf("%s: %w", what, err)
	}
	return ghanswer.WorkflowRun{Repository: run.Repository.FullName, HeadRepository: run.HeadRepository.FullName, Path: run.Path,
		Event: run.Event, Status: run.Status, Conclusion: run.Conclusion, HeadBranch: run.HeadBranch, DefaultBranch: named.DefaultBranch,
		Attempt: run.RunAttempt, UpdatedAt: run.UpdatedAt}, true, nil
}

// readBack makes read, the read of what on repository, with the implement App's client of the
// repository GitHub serves repository under (servedClient), each GET of it conditional on what the
// runtime's etags keep, so GitHub's 304 for an unchanged answer costs the installation none of its
// rate limit. It answers whether GitHub holds what was read: an answer whose status is one of
// absent is GitHub's word that it holds no such thing, found false with no error. Every other
// failure is returned, so intake leaves the fact unapplied and delivers its message again:
//
//   - GitHub's rate limit (answerLimit, which reads a 403 that names the primary limit in its body
//     alone as one too) is an intake.RetryLater of the wait GitHub asks for (rateLimitWait), held
//     for the owner's installation (holdReadBackLimit): while it stands, each read-back on that
//     owner is answered with the wait left and no call is made, since GitHub warns that calling on
//     through a limit can get an integration banned.
//   - A mint that failed as GitHub's trouble (appauth.TransientError) is a minute's RetryLater,
//     held for the owner as reviewAppClient holds the review App's; a token_command grant that
//     waits (appauth.Pending) is the same RetryLater with no hold, since GitHub refused nothing.
//   - A 401 says nothing of what was read: GitHub refuses a token whose installation was removed
//     or changed, and the token source would serve the refused one until it expires. So the
//     owner's implement App lease is dropped (appauth.Forgetter), a fresh token minted and the read
//     made once more; a second 401 is returned, as any other failure is.
//
// The hold is the implement App installation's on one owner, apart from the review App's
// (rateLimitLeft): GitHub budgets each installation, so one App's limit on one owner says nothing
// of another installation's, and a review App spent by the reviewers' panes holds no merge's read.
func (w *workflowRuntime) readBack(ctx context.Context, repository ghrepo.Repository, what string, absent []int,
	read func(context.Context, githubrest.Client) error) (bool, error) {
	owner := w.repositories.serving(repository).Owner()
	if left := w.readBackLimitLeft(owner); left > 0 {
		return false, rateLimitRefusal(left, what)
	}
	github, err := w.readBackClient(ctx, repository, owner, what)
	if err != nil {
		return false, err
	}
	err = read(ctx, github)
	if githubAnswered(err, http.StatusUnauthorized) {
		w.forget.Forget(appauth.Implement, owner)
		if github, err = w.readBackClient(ctx, repository, owner, what); err != nil {
			return false, err
		}
		err = read(ctx, github)
	}
	if err == nil {
		return true, nil
	}
	if later, limited := w.readBackLimited(owner, what, err); limited {
		return false, later
	}
	var answer *githubrest.Answer
	if errors.As(err, &answer) && slices.Contains(absent, answer.Status) {
		return false, nil
	}
	return false, fmt.Errorf("%s: %w", what, err)
}

// readBackClient is the implement App's client of the repository GitHub serves repository under
// (servedClient), whose owner is owner, with its GETs conditional on what the runtime's etags
// keep, or the failure of its mint for the read of what, as readBack says.
func (w *workflowRuntime) readBackClient(ctx context.Context, repository ghrepo.Repository, owner, what string) (githubrest.Client, error) {
	github, _, err := w.servedClient(ctx, repository)
	switch {
	case err != nil && appauth.Pending(err):
		return githubrest.Client{}, &intake.RetryLater{After: time.Minute,
			Err: fmt.Errorf("%s: its token_command's grant waits, retry in %s: %w", what, time.Minute, err)}
	case err != nil && appTransient(err):
		w.holdReadBackLimit(owner, time.Minute)
		return githubrest.Client{}, &intake.RetryLater{After: time.Minute,
			Err: fmt.Errorf("%s: a transient failure minting its token, retry in %s: %w", what, time.Minute, err)}
	case err != nil:
		return githubrest.Client{}, fmt.Errorf("%s: %w", what, err)
	}
	return github.WithETags(w.etags), nil
}

// readBackLimited is err, a failed read-back of what on owner's installation, as the
// intake.RetryLater of the wait GitHub's rate limit asks for, and true, when GitHub's answer in err
// is that limit (answerLimit); the wait is held for owner (holdReadBackLimit).
func (w *workflowRuntime) readBackLimited(owner, what string, err error) (*intake.RetryLater, bool) {
	var answer *githubrest.Answer
	if !errors.As(err, &answer) {
		return nil, false
	}
	if _, limited := answerLimit(answer); !limited {
		return nil, false
	}
	wait := w.rateLimitWait(answer)
	w.holdReadBackLimit(owner, wait)
	return &intake.RetryLater{After: wait,
		Err: fmt.Errorf("%s: GitHub's rate limit, retry in %s: %w", what, wait, err)}, true
}

// readBackLimitLeft is how long GitHub's last rate limit on the implement App's installation on
// owner still asks to be left alone, zero or less when none stands.
func (w *workflowRuntime) readBackLimitLeft(owner string) time.Duration {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	return time.Until(w.readBackLimitedUntil[strings.ToLower(owner)])
}

// holdReadBackLimit records that GitHub's rate limit on the implement App's installation on owner
// stands for another after, keeping the later of this limit and one already held.
func (w *workflowRuntime) holdReadBackLimit(owner string, after time.Duration) {
	until := time.Now().Add(after)
	key := strings.ToLower(owner)
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	if w.readBackLimitedUntil == nil {
		w.readBackLimitedUntil = map[string]time.Time{}
	}
	if until.After(w.readBackLimitedUntil[key]) {
		w.readBackLimitedUntil[key] = until
	}
}
