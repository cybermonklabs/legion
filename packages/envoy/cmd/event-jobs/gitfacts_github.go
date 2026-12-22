package main

import (
	"context"
	"strconv"
	"strings"
	"time"
)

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
