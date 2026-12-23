package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (g githubClient) doWaiting(ctx context.Context, req *http.Request) (*http.Response, error) {
	for {
		resp, err := g.client.Do(req)
		if err != nil {
			return nil, err
		}
		d, limited := rateLimitWait(resp, g.reserve.now())
		if !limited {
			return resp, nil
		}
		resp.Body.Close()
		slog.Warn("GitHub's rate limit holds a read back; waiting", "path", req.URL.Path, "wait", d)
		if err := g.reserve.wait(ctx, d); err != nil {
			return nil, fmt.Errorf("GitHub GET %s: waiting out the rate limit: %w", req.URL.Path, err)
		}
	}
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

func rateLimitWait(resp *http.Response, now time.Time) (d time.Duration, limited bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}
	if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds >= 0 {
		return min(time.Duration(seconds)*time.Second, maxReserveWait), true
	}
	reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
	if resp.Header.Get("X-RateLimit-Remaining") != "0" || err != nil {
		return 0, false
	}
	return min(max(time.Unix(reset, 0).Sub(now), 0)+time.Second, maxReserveWait), true
}

type githubPull struct {
	Number    uint64     `json:"number"`
	State     string     `json:"state"`
	MergedAt  *time.Time `json:"merged_at"`
	CreatedAt time.Time  `json:"created_at"`
}

func (p githubPull) found() string {
	if p.MergedAt != nil {
		return "merged"
	}
	return strings.ToLower(p.State)
}

type githubReview struct {
	ID   uint64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	State       string     `json:"state"`
	CommitID    string     `json:"commit_id"`
	SubmittedAt *time.Time `json:"submitted_at"`
}

func (g githubClient) pullsCreatedSince(ctx context.Context, repository string, since time.Time) ([]githubPull, error) {
	path, err := repositoryPath(repository)
	if err != nil {
		return nil, err
	}
	var pulls []githubPull
	next := g.base + path + "/pulls?state=all&sort=created&direction=desc&per_page=100"
	for next != "" {
		var page []githubPull
		link, err := g.get(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		for _, p := range page {
			if !p.CreatedAt.Before(since) {
				pulls = append(pulls, p)
			}
		}
		if len(page) == 0 || page[len(page)-1].CreatedAt.Before(since) {
			break
		}
		next = link
	}
	return pulls, nil
}

func (g githubClient) openPulls(ctx context.Context, repository string) ([]githubPull, error) {
	path, err := repositoryPath(repository)
	if err != nil {
		return nil, err
	}
	var pulls []githubPull
	for next := g.base + path + "/pulls?state=open&per_page=100"; next != ""; {
		var page []githubPull
		if next, err = g.get(ctx, next, &page); err != nil {
			return nil, err
		}
		pulls = append(pulls, page...)
	}
	return pulls, nil
}

func (g githubClient) pullRequest(ctx context.Context, repository string, number uint64) (githubPull, error) {
	path, err := repositoryPath(repository)
	if err != nil {
		return githubPull{}, err
	}
	var p githubPull
	_, err = g.get(ctx, g.base+path+"/pulls/"+strconv.FormatUint(number, 10), &p)
	return p, err
}

func (g githubClient) pullReviews(ctx context.Context, repository string, number uint64) ([]githubReview, error) {
	path, err := repositoryPath(repository)
	if err != nil {
		return nil, err
	}
	var reviews []githubReview
	for next := g.base + path + "/pulls/" + strconv.FormatUint(number, 10) + "/reviews?per_page=100"; next != ""; {
		var page []githubReview
		if next, err = g.get(ctx, next, &page); err != nil {
			return nil, err
		}
		reviews = append(reviews, page...)
	}
	return reviews, nil
}
