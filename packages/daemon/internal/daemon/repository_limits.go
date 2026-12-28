package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type limitedRead struct {
	repo   ghrepo.Repository
	answer *githubrest.Answer
	err    error
	wait   time.Duration
	until  time.Time
}

const primaryLimitMessage = "api rate limit exceeded"

const unnamedLimitWait = time.Minute

func answerLimit(answer *githubrest.Answer) (time.Duration, bool) {
	switch {
	case answer.RateLimited:
		return answer.RetryAfter, true
	case answer.Status == http.StatusForbidden && strings.Contains(strings.ToLower(answer.Body), primaryLimitMessage):
		return unnamedLimitWait, true
	}
	return 0, false
}

func defaultBranchLimit(err error) (*githubrest.Answer, time.Duration, bool) {
	var answer *githubrest.Answer
	if !errors.As(err, &answer) {
		return nil, 0, false
	}
	wait, limited := answerLimit(answer)
	if !limited {
		return nil, 0, false
	}
	return answer, wait, true
}

func (w *workflowRuntime) heldThroughLimit(read limitedRead, held ghbranch.Repository) {
	w.heldMu.Lock()
	if w.heldReads == nil {
		w.heldReads = map[string]limitedRead{}
	}
	w.heldReads[strings.ToLower(read.repo.String())] = read
	w.heldMu.Unlock()
	wake(w.heldWake)
	w.log.Warn("workflow: GitHub's rate limit refused the read of a repository's default branch, so the daemon serves it on the default branch it holds and reads it again after the limit's reset",
		append([]any{"repo", read.repo.String(), "defaultBranch", held.DefaultBranch, "readAgainAt", read.until.UTC().Format(time.RFC3339)}, limitAttributes(read)...)...)
}

func (w *workflowRuntime) holdLimited(read limitedRead, recorded recordBranches) (ghbranch.Repository, bool, error) {
	branches, err := recorded()
	if err != nil {
		return ghbranch.Repository{}, false, err
	}
	branch, ok := branches[strings.ToLower(read.repo.String())]
	if !ok {
		return ghbranch.Repository{}, false, nil
	}
	w.defaultBranches.hold(read.repo, branch, read.until)
	w.heldThroughLimit(read, branch)
	return branch, true, nil
}

type recordBranches func() (map[string]ghbranch.Repository, error)

func (w *workflowRuntime) onceRecordedBranches(ctx context.Context) recordBranches {
	return sync.OnceValues(func() (map[string]ghbranch.Repository, error) { return w.recordedBranches(ctx) })
}

func (w *workflowRuntime) recordedBranches(ctx context.Context) (map[string]ghbranch.Repository, error) {
	read, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	var issues []record.Issue
	if err := store.TransactWith(read, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = w.records.Issues(ctx, tx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the default branches the project's records hold: %w", err)
	}
	recorded := map[string]ghbranch.Repository{}
	for _, issue := range issues {
		if issue.GitHubRepo == "" || issue.DefaultBranch == "" {
			continue
		}
		name, err := ghrepo.Parse("GitHub's spelling of the repository of "+issue.Key, issue.GitHubRepo)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(name.String())
		if _, taken := recorded[key]; !taken {
			recorded[key] = ghbranch.Repository{Name: name, DefaultBranch: issue.DefaultBranch}
		}
	}
	return recorded, nil
}

func limitAttributes(read limitedRead) []any {
	limit := read.answer.Limit
	return []any{"wait", read.wait.String(), "budget", string(read.answer.Budget), "rateLimit", limit.Limit, "rateLimitRemaining", limit.Remaining,
		"rateLimitReset", limit.Reset, "rateLimitResource", limit.Resource, "retryAfter", limit.RetryAfter, "error", read.err}
}

func backfillRead(ctx context.Context, named *defaultBranches, repo ghrepo.Repository, attempt time.Duration) (ghbranch.Repository, error) {
	read, cancel := context.WithTimeout(ctx, attempt)
	defer cancel()
	branch, err := named.Named(read, repo)
	if err != nil {
		return ghbranch.Repository{}, fmt.Errorf("the read of %s from GitHub failed: %w", repo, err)
	}
	return branch, nil
}
