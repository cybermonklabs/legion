package daemon

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (w *workflowRuntime) recoverTaskCIRef(ctx context.Context, recorded issueRecords) error {
	task, held := recorded.plan.TaskOf(recorded.task)
	if !held || (task.State != record.TaskRunning && task.State != record.TaskPassed) ||
		record.LetsImplementationMove(recorded.pullRequest()) {
		return nil
	}
	return w.recoverBranchCIRef(ctx, task.ID, recorded.issue.GitHubRepo, recorded.branch)
}

// recoverCompletionHead applies the same observations as the regular readers.
// It does not use the commit claimed by the reporting agent to update either ref.
func (w *workflowRuntime) recoverCompletionHead(ctx context.Context, task record.TaskID, repo, branch string, pr *record.PullRequest) error {
	if pr == nil {
		return w.recoverBranchCIRef(ctx, task, repo, branch)
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	github, pull, err := w.readPullRequest(read, *pr)
	if err != nil {
		return err
	}
	if pull.Number != pr.Number || pull.Head.Ref != branch || pull.State != "open" ||
		!commitid.Valid(pull.Head.SHA) || commitid.Zero(pull.Head.SHA) {
		return fmt.Errorf("GitHub did not answer an open head for task branch %s on %s#%d", branch, pr.Repo, pr.Number)
	}
	_, err = w.followHead(read, github, *pr, pull)
	return err
}

func (w *workflowRuntime) recoverBranchCIRef(ctx context.Context, task record.TaskID, repository, branch string) error {
	var prior record.TaskCIRefVersion
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		prior, err = record.TaskCIRef(ctx, tx, task)
		return err
	}); err != nil {
		return err
	}
	repo, err := ghrepo.Parse("the issue's repository", repository)
	if err != nil {
		return err
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	github, _, err := w.servedClient(read, repo)
	if err != nil {
		return err
	}
	head, err := readTaskCIRef(read, github, branch)
	if err != nil || head == prior.Head {
		return err
	}
	activity, err := github.BranchActivity(read, branch)
	if err != nil {
		return err
	}
	if len(activity) == 0 {
		return fmt.Errorf("GitHub had no activity for task branch %s on %s", branch, repo)
	}
	latest := activity[0]
	move := cievidence.RefActivity{Ref: latest.Ref, Before: latest.Before, After: latest.After, Timestamp: latest.Timestamp}
	if !move.Confirms(branch, head) {
		return fmt.Errorf("latest activity for task branch %s on %s did not confirm its current ref", branch, repo)
	}
	// Settling a recovered head can restore admission slots across all trees.
	return store.TransactScoped(ctx, w.pool, "recover task branch CI", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, w.handlers...)
		if err := w.engine.RecoverTaskCIRef(ctx, tx, task, repository, branch, prior, head, move.Timestamp); err != nil {
			return err
		}
		return settle(ctx, tx)
	})
}

func readTaskCIRef(ctx context.Context, github githubrest.Client, branch string) (string, error) {
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"object"`
	}
	err := github.Get(ctx, "/git/ref/heads/"+githubrest.RefPath(branch), &ref)
	if githubAnswered(err, http.StatusNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if ref.Ref != "refs/heads/"+branch || ref.Object.Type != "commit" || !commitid.Valid(ref.Object.SHA) || commitid.Zero(ref.Object.SHA) {
		return "", fmt.Errorf("GitHub did not answer an exact commit ref for task branch %s", branch)
	}
	return ref.Object.SHA, nil
}
