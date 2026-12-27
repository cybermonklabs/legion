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

// doWaiting sends req, a GET without a body. Where GitHub answers that a rate limit holds the
// read back, it waits as long as the answer says, at most maxReserveWait, and sends it again: a
// git-facts backfill can need more reads than one hour's limit allows. The wait goes through the
// client's rateReserve, the one path every wait for the rate limit takes, so the reserve's next
// hold does not wait for the same reset again.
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

// wait sleeps d through the reserve's sleeper and forgets the count the refused answer gave, as
// hold does after its own wait: the next answer gives the new one.
func (r *rateReserve) wait(ctx context.Context, d time.Duration) error {
	if err := r.sleep(ctx, d); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known = false
	return nil
}

// rateLimitWait answers how long a 403 or 429 answer asks the client to wait before it reads
// again: Retry-After's seconds (a secondary rate limit), else until X-RateLimit-Reset and a second
// more where X-RateLimit-Remaining is 0; at most maxReserveWait. limited is false for any other
// answer.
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

// githubPull is the part of a GitHub pull request the git-facts backfill reads.
type githubPull struct {
	Number    uint64     `json:"number"`
	State     string     `json:"state"`
	MergedAt  *time.Time `json:"merged_at"`
	CreatedAt time.Time  `json:"created_at"`
}

// found is the state GitHub gives the pull request: open, closed or merged.
func (p githubPull) found() string {
	if p.MergedAt != nil {
		return "merged"
	}
	return strings.ToLower(p.State)
}

// githubReview is one of GitHub's reviews of a pull request.
type githubReview struct {
	ID   uint64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	State       string     `json:"state"`
	CommitID    string     `json:"commit_id"`
	SubmittedAt *time.Time `json:"submitted_at"`
}

// pullsCreatedSince reads the repository's pull requests, newest creation first, page by page, and
// stops after the page whose last pull request was created before since. It answers those created
// at or after since.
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

// openPulls reads every open pull request of the repository.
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

// pullReviews reads every review of the pull request.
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
