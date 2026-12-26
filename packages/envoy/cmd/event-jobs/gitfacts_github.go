package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
)

func read[T any](ctx context.Context, g githubClient, path string, call func() (T, *github.Response, error)) (T, *github.Response, error) {
	var none T
	if g.err != nil {
		return none, nil, g.err
	}
	for retries := 0; ; retries++ {
		got, resp, err := call()
		if err == nil {
			return got, resp, nil
		}
		d, limited := rateLimitWait(err, g.reserve.now())
		if !limited {
			return none, nil, fmt.Errorf("GitHub GET %s: %w", path, err)
		}
		if retries == maxRateLimitRetries {
			return none, nil, fmt.Errorf("GitHub GET %s: still rate limited after %d waits: %w", path, retries, err)
		}
		if spent := g.reserve.spend(d); spent != nil {
			return none, nil, fmt.Errorf("GitHub GET %s: %w: %w", path, spent, err)
		}
		slog.Warn("GitHub's rate limit holds a read back; waiting", "path", path, "wait", d, "retry", retries+1)
		if err := g.reserve.wait(ctx, d); err != nil {
			return none, nil, fmt.Errorf("GitHub GET %s: waiting out the rate limit: %w", path, err)
		}
	}
}

func pages[T any](ctx context.Context, g githubClient, path string, opts *github.ListOptions, list func() ([]T, *github.Response, error), each func([]T) bool) error {
	for {
		page, resp, err := read(ctx, g, path, list)
		if err != nil {
			return err
		}
		if !each(page) || resp.NextPage == 0 {
			return nil
		}
		opts.Page = resp.NextPage
	}
}

func (r *rateReserve) spend(d time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waited+d > maxRunRateLimitWait {
		return fmt.Errorf("the run has waited %v for GitHub's rate limits, and %v more would pass its cap of %v", r.waited, d, maxRunRateLimitWait)
	}
	r.waited += d
	return nil
}

func (r *rateReserve) wait(ctx context.Context, d time.Duration) error {
	if err := r.sleep(ctx, d); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known = false
	return nil
}

func rateLimitWait(err error, now time.Time) (d time.Duration, limited bool) {
	var primary *github.RateLimitError
	var secondary *github.AbuseRateLimitError
	var refused *github.ErrorResponse
	var resp *http.Response
	switch {
	case errors.As(err, &primary):
		resp = primary.Response
	case errors.As(err, &secondary):
		resp = secondary.Response
	case errors.As(err, &refused):
		resp = refused.Response
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}
	if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds >= 0 {
		return time.Duration(min(seconds, int(maxRateLimitWait/time.Second))) * time.Second, true
	}
	reset, unread := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
	if primary == nil && secondary == nil || unread != nil {
		return 0, false
	}
	return min(max(time.Unix(reset, 0).Sub(now), 0), maxRateLimitWait-time.Second) + time.Second, true
}

type githubPull struct {
	Number    uint64
	State     string
	MergedAt  *time.Time
	CreatedAt time.Time
}

func githubPullOf(p *github.PullRequest) githubPull {
	pull := githubPull{Number: uint64(p.GetNumber()), State: p.GetState(), CreatedAt: p.GetCreatedAt().Time}
	if p.MergedAt != nil {
		merged := p.MergedAt.Time
		pull.MergedAt = &merged
	}
	return pull
}

func (p githubPull) found() string {
	if p.MergedAt != nil {
		return "merged"
	}
	return strings.ToLower(p.State)
}

type githubReview struct {
	ID   uint64
	User struct {
		Login string
	}
	State       string
	CommitID    string
	SubmittedAt *time.Time
}

func githubReviewOf(r *github.PullRequestReview) githubReview {
	review := githubReview{ID: uint64(r.GetID()), State: r.GetState(), CommitID: r.GetCommitID()}
	review.User.Login = r.GetUser().GetLogin()
	if r.SubmittedAt != nil {
		submitted := r.SubmittedAt.Time
		review.SubmittedAt = &submitted
	}
	return review
}

func (g githubClient) pullsCreatedSince(ctx context.Context, repository string, since time.Time) ([]githubPull, error) {
	var pulls []githubPull
	opts := &github.PullRequestListOptions{State: "all", Sort: "created", Direction: "desc"}
	err := g.listPulls(ctx, repository, opts, func(page []*github.PullRequest) bool {
		for _, p := range page {
			if !p.GetCreatedAt().Before(since) {
				pulls = append(pulls, githubPullOf(p))
			}
		}
		return len(page) > 0 && !page[len(page)-1].GetCreatedAt().Before(since)
	})
	if err != nil {
		return nil, err
	}
	return pulls, nil
}

func (g githubClient) openPulls(ctx context.Context, repository string) ([]githubPull, error) {
	var pulls []githubPull
	err := g.listPulls(ctx, repository, &github.PullRequestListOptions{State: "open"}, func(page []*github.PullRequest) bool {
		for _, p := range page {
			pulls = append(pulls, githubPullOf(p))
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return pulls, nil
}

func (g githubClient) pullRequest(ctx context.Context, repository string, number uint64) (githubPull, error) {
	owner, name, err := splitRepository(repository)
	if err != nil {
		return githubPull{}, err
	}
	p, _, err := read(ctx, g, fmt.Sprintf("/repos/%s/pulls/%d", repository, number), func() (*github.PullRequest, *github.Response, error) {
		return g.rest.PullRequests.Get(ctx, owner, name, int(number))
	})
	if err != nil {
		return githubPull{}, err
	}
	return githubPullOf(p), nil
}

func (g githubClient) pullReviews(ctx context.Context, repository string, number uint64) ([]githubReview, error) {
	owner, name, err := splitRepository(repository)
	if err != nil {
		return nil, err
	}
	var reviews []githubReview
	opts := &github.ListOptions{PerPage: 100}
	err = pages(ctx, g, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repository, number), opts, func() ([]*github.PullRequestReview, *github.Response, error) {
		return g.rest.PullRequests.ListReviews(ctx, owner, name, int(number), opts)
	}, func(page []*github.PullRequestReview) bool {
		for _, r := range page {
			reviews = append(reviews, githubReviewOf(r))
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return reviews, nil
}
