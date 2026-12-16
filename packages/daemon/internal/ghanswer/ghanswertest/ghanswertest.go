// Package ghanswertest is the stand-in of GitHub the module's tests give intake to read GitHub
// deliveries back from (intake.ConsumerSpec.WithGitHub).
package ghanswertest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghanswer"
)

// The kinds of read GitHub counts (Reads).
const (
	PullRequestRead = "pull_request"
	ReviewRead      = "review"
	ChecksRead      = "checks"
	WorkflowRunRead = "workflow_run"
)

// GitHub holds what a test says GitHub holds, which the test fills before it publishes the
// delivery that names it, as GitHub holds a fact before it sends its webhook. Each read answers
// what it holds and found, or not found for what it does not hold; a GitHub that Fail was given
// answers every read with that error. A GitHub made by NoReads refuses every read, failing its test
// where it was given one. The zero GitHub holds nothing, and its methods may be called from any
// goroutine.
type GitHub struct {
	t       testing.TB
	standIn string
	refuse  bool

	mu      sync.Mutex
	pulls   map[string]ghanswer.PullRequest
	reviews map[string]ghanswer.Review
	checks  map[string]ghanswer.Checks
	runs    map[string]ghanswer.WorkflowRun
	fail    error
	reads   map[string]int
}

// NoReads is a GitHub for standIn, consumers or a spec that hears no GitHub fact to read back: each
// read fails t where t is not nil and answers an error that names standIn, so the consumer that
// asked naks the message and applies nothing. A path that must make no read proves it by passing.
func NoReads(t testing.TB, standIn string) *GitHub {
	return &GitHub{t: t, standIn: standIn, refuse: true}
}

// SetPullRequest has g hold pull request number of repo as pull.
func (g *GitHub) SetPullRequest(repo string, number int, pull ghanswer.PullRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pulls == nil {
		g.pulls = map[string]ghanswer.PullRequest{}
	}
	g.pulls[key(repo, number)] = pull
}

// SetReview has g hold review id of pull request number of repo as review.
func (g *GitHub) SetReview(repo string, number int, id int64, review ghanswer.Review) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reviews == nil {
		g.reviews = map[string]ghanswer.Review{}
	}
	g.reviews[key(repo, number, id)] = review
}

// SetChecks has g hold commit sha of repo with checks.
func (g *GitHub) SetChecks(repo, sha string, checks ghanswer.Checks) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.checks == nil {
		g.checks = map[string]ghanswer.Checks{}
	}
	g.checks[key(repo, sha)] = checks
}

// SetWorkflowRun has g hold attempt of workflow run id of repo as run.
func (g *GitHub) SetWorkflowRun(repo string, id, attempt int, run ghanswer.WorkflowRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runs == nil {
		g.runs = map[string]ghanswer.WorkflowRun{}
	}
	g.runs[key(repo, id, attempt)] = run
}

// Fail has every later read of g answer err, and nil answer again what g holds.
func (g *GitHub) Fail(err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fail = err
}

// Reads is how many reads of kind g was asked (PullRequestRead, ReviewRead, ChecksRead,
// WorkflowRunRead), answered or not.
func (g *GitHub) Reads(kind string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads[kind]
}

// HoldDelivered has g hold what envelope, an Envoy envelope of a GitHub event as the listener
// publishes it, says GitHub holds: a merged pull request's merge, a submitted review, the check
// runs and commit statuses a checks settlement names, or a completed workflow run attempt on its
// repository's default branch. It is the stand-in of a GitHub that agrees with its own webhook,
// for a test whose subject is not the read-back. An envelope of any other kind holds nothing.
func (g *GitHub) HoldDelivered(envelope []byte) error {
	var outer struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(envelope, &outer); err != nil {
		return fmt.Errorf("decode the envelope: %w", err)
	}
	var p payload
	if err := json.Unmarshal([]byte(outer.Payload), &p); err != nil {
		return fmt.Errorf("decode the envelope's payload: %w", err)
	}
	number, _ := strconv.Atoi(strings.Trim(string(p.Number), `"`))
	switch p.Kind {
	case "pr":
		if p.Merged == "true" {
			g.SetPullRequest(p.Repo, number, ghanswer.PullRequest{State: "closed", Merged: true, MergeCommitSHA: p.MergeCommitSHA,
				HeadSHA: p.HeadSHA, Base: p.BaseRef, MergedAt: timeOf(p.MergedAt)})
		}
	case "review":
		id, err := strconv.ParseInt(p.ReviewID, 10, 64)
		if err != nil {
			return fmt.Errorf("the review names no review id: %w", err)
		}
		g.SetReview(p.Repo, number, id, ghanswer.Review{State: strings.ToUpper(p.State), CommitID: p.CommitID, Author: p.Author,
			Body: p.Body, SubmittedAt: timeOf(p.SubmittedAt)})
	case "checks":
		g.SetChecks(p.Repo, p.SHA, p.checks())
	case "workflow":
		id, _ := strconv.Atoi(p.RunID)
		attempt, _ := strconv.Atoi(p.RunAttempt)
		if attempt == 0 {
			attempt = 1
		}
		g.SetWorkflowRun(p.Repo, id, attempt, ghanswer.WorkflowRun{Repository: p.Repo, HeadRepository: p.Repo, Path: p.Path, Event: p.Event,
			Status: p.Status, Conclusion: p.Conclusion, HeadBranch: p.HeadBranch, DefaultBranch: p.HeadBranch, Attempt: attempt,
			UpdatedAt: timeOf(p.UpdatedAt)})
	}
	return nil
}

// payload is what HoldDelivered reads of a GitHub envelope's payload.
type payload struct {
	Kind           string          `json:"kind"`
	Repo           string          `json:"repo"`
	Number         json.RawMessage `json:"number"`
	Merged         string          `json:"merged"`
	MergeCommitSHA string          `json:"merge_commit_sha"`
	HeadSHA        string          `json:"head_sha"`
	BaseRef        string          `json:"base_ref"`
	MergedAt       string          `json:"merged_at"`
	ReviewID       string          `json:"review_id"`
	State          string          `json:"state"`
	CommitID       string          `json:"commit_id"`
	Author         string          `json:"author"`
	Body           string          `json:"body"`
	SubmittedAt    string          `json:"submitted_at"`
	SHA            string          `json:"sha"`
	CheckRuns      []struct {
		Name       string `json:"name"`
		ID         int64  `json:"id"`
		Conclusion string `json:"conclusion"`
	} `json:"check_runs"`
	Failed        group `json:"failed"`
	Cancelled     group `json:"cancelled"`
	Skipped       group `json:"skipped"`
	ConcludedRuns []struct {
		Name       string `json:"name"`
		ID         int64  `json:"id"`
		Conclusion string `json:"conclusion"`
		Group      string `json:"group"`
	} `json:"concluded_runs"`
	Statuses []struct {
		Context   string `json:"context"`
		State     string `json:"state"`
		CreatedAt string `json:"created_at"`
	} `json:"statuses"`
	RunID      string `json:"run_id"`
	RunAttempt string `json:"run_attempt"`
	Path       string `json:"path"`
	Event      string `json:"event"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	HeadBranch string `json:"head_branch"`
	UpdatedAt  string `json:"updated_at"`
}

// group is a settlement's group of check names.
type group struct {
	Checks []string `json:"checks"`
}

// checks is the check runs and statuses a settlement names: each run completed with GitHub's word
// for it where the settlement carries one, else the word its group comes to, and each concluded
// run an older run of its name.
func (p payload) checks() ghanswer.Checks {
	var checks ghanswer.Checks
	for _, run := range p.CheckRuns {
		conclusion := run.Conclusion
		if conclusion == "" {
			switch {
			case slices.Contains(p.Failed.Checks, run.Name):
				conclusion = "failure"
			case slices.Contains(p.Cancelled.Checks, run.Name):
				conclusion = "cancelled"
			case slices.Contains(p.Skipped.Checks, run.Name):
				conclusion = "skipped"
			default:
				conclusion = "success"
			}
		}
		checks.Runs = append(checks.Runs, ghanswer.CheckRun{Name: run.Name, ID: run.ID, Status: "completed", Conclusion: conclusion})
	}
	groupWords := map[string]string{"passed": "success", "failed": "failure", "cancelled": "cancelled", "skipped": "neutral"}
	for _, run := range p.ConcludedRuns {
		conclusion := run.Conclusion
		if conclusion == "" {
			conclusion = groupWords[run.Group]
		}
		checks.Runs = append(checks.Runs, ghanswer.CheckRun{Name: run.Name, ID: run.ID, Status: "completed", Conclusion: conclusion})
	}
	for _, status := range p.Statuses {
		checks.Statuses = append(checks.Statuses, ghanswer.CommitStatus{Context: status.Context, State: status.State, CreatedAt: timeOf(status.CreatedAt)})
	}
	return checks
}

// timeOf is GitHub's RFC 3339 text as a time, the zero time for none.
func timeOf(text string) time.Time {
	at, _ := time.Parse(time.RFC3339, text)
	return at
}

// PullRequest is intake's ReadPullRequestFunc of g.
func (g *GitHub) PullRequest(_ context.Context, repo string, number int) (ghanswer.PullRequest, bool, error) {
	return answer(g, PullRequestRead, fmt.Sprintf("pull request %s#%d", repo, number), func() (ghanswer.PullRequest, bool) {
		pull, found := g.pulls[key(repo, number)]
		return pull, found
	})
}

// Review is intake's ReadReviewFunc of g.
func (g *GitHub) Review(_ context.Context, repo string, number int, id int64) (ghanswer.Review, bool, error) {
	return answer(g, ReviewRead, fmt.Sprintf("review %d of %s#%d", id, repo, number), func() (ghanswer.Review, bool) {
		review, found := g.reviews[key(repo, number, id)]
		return review, found
	})
}

// Checks is intake's ReadChecksFunc of g.
func (g *GitHub) Checks(_ context.Context, repo, sha string) (ghanswer.Checks, bool, error) {
	return answer(g, ChecksRead, fmt.Sprintf("the checks of %s at %s", repo, sha), func() (ghanswer.Checks, bool) {
		checks, found := g.checks[key(repo, sha)]
		return checks, found
	})
}

// WorkflowRun is intake's ReadWorkflowRunFunc of g.
func (g *GitHub) WorkflowRun(_ context.Context, repo string, id, attempt int) (ghanswer.WorkflowRun, bool, error) {
	return answer(g, WorkflowRunRead, fmt.Sprintf("attempt %d of run %d of %s", attempt, id, repo), func() (ghanswer.WorkflowRun, bool) {
		run, found := g.runs[key(repo, id, attempt)]
		return run, found
	})
}

// answer counts one read of kind, of what, under g's lock, and answers NoReads's refusal, g's
// failure, or what held finds g holding.
func answer[A any](g *GitHub, kind, what string, held func() (A, bool)) (A, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reads == nil {
		g.reads = map[string]int{}
	}
	g.reads[kind]++
	var zero A
	if g.refuse {
		err := fmt.Errorf("%s reads nothing back from GitHub: it cannot read %s", g.standIn, what)
		if g.t != nil {
			g.t.Helper()
			g.t.Errorf("%v", err)
		}
		return zero, false, err
	}
	if g.fail != nil {
		return zero, false, g.fail
	}
	found, ok := held()
	return found, ok, nil
}

// key is the key g holds an answer under: its parts, the repository without case, as GitHub
// compares a repository's name.
func key(parts ...any) string {
	return strings.ToLower(fmt.Sprintln(parts...))
}
