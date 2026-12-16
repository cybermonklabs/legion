// Package ghanswer holds GitHub's answers to the reads intake makes of the facts a GitHub delivery
// names (intake's github_readback.go), apart from intake so the stand-in of GitHub every test
// shares (ghanswertest) needs no import of intake.
package ghanswer

import "time"

// PullRequest is GitHub's answer to GET /repos/{repo}/pulls/{number}, the part a merge reads.
type PullRequest struct {
	State          string
	Merged         bool
	MergeCommitSHA string
	HeadSHA        string
	Base           string
	MergedAt       time.Time
}

// Review is GitHub's answer to GET /repos/{repo}/pulls/{number}/reviews/{id}. State is GitHub's
// spelling (APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED).
type Review struct {
	State       string
	CommitID    string
	Author      string
	Body        string
	SubmittedAt time.Time
}

// CheckRun is one check run GitHub lists for a commit, older runs of a name among them.
type CheckRun struct {
	Name       string
	ID         int64
	Status     string
	Conclusion string
}

// CommitStatus is one commit status GitHub lists for a commit, in any state.
type CommitStatus struct {
	Context   string
	State     string
	CreatedAt time.Time
}

// CheckSuite is one check suite GitHub lists for a commit: its id, the id of the App it is of, its
// status and conclusion, and how many pull requests GitHub lists on it.
type CheckSuite struct {
	ID           int64
	AppID        int64
	Status       string
	Conclusion   string
	PullRequests int
}

// Checks is GitHub's answer for a commit's checks: every check run of the commit
// (GET /repos/{repo}/commits/{sha}/check-runs?filter=all), every check suite of it
// (GET /repos/{repo}/commits/{sha}/check-suites) and every commit status of it
// (GET /repos/{repo}/commits/{sha}/statuses).
type Checks struct {
	Runs     []CheckRun
	Suites   []CheckSuite
	Statuses []CommitStatus
}

// WorkflowRun is GitHub's answer for one attempt of a workflow run
// (GET /repos/{repo}/actions/runs/{id}/attempts/{attempt}), with the default branch of the
// repository the run is of, which a watched run must have run on.
type WorkflowRun struct {
	Repository     string
	HeadRepository string
	Path           string
	Event          string
	Status         string
	Conclusion     string
	HeadBranch     string
	DefaultBranch  string
	Attempt        int
	UpdatedAt      time.Time
}
