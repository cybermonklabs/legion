package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
)

const branchPrefix = "refs/heads/"

type repositoryIdentity struct {
	id       uint64
	name     string
	ref      string
	answered time.Time
}

type listedPull struct {
	number       uint64
	repositoryID uint64
	base         string
	head         string
	sha          string
	mergedAt     time.Time
}

func (p listedPull) merged() bool { return !p.mergedAt.IsZero() }

type refEntry struct {
	id            int64
	kind          string
	before, after string
	at            time.Time
}

func (g githubClient) refusedAnswer(err error) (*http.Response, bool) {
	var refused *github.ErrorResponse
	if !errors.As(err, &refused) || refused.Response == nil {
		return nil, false
	}
	if _, limited := rateLimitWait(refused, g.reserve.now()); limited {
		return nil, false
	}
	switch refused.Response.StatusCode {
	case http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusUnavailableForLegalReasons:
		return refused.Response, true
	}
	return nil, false
}

func answeredAt(resp *http.Response) (time.Time, error) {
	at, err := http.ParseTime(resp.Header.Get("Date"))
	if err != nil {
		return time.Time{}, fmt.Errorf("GitHub's answer has no Date to settle merges by: %w", err)
	}
	return at.UTC(), nil
}

func (g githubClient) identity(ctx context.Context, repository string) (repositoryIdentity, bool, error) {
	owner, name, err := splitRepository(repository)
	if err != nil {
		return repositoryIdentity{}, false, err
	}
	found, resp, err := read(ctx, g, "/repos/"+repository, func() (*github.Repository, *github.Response, error) {
		return g.rest.Repositories.Get(ctx, owner, name)
	})
	if refused, ok := g.refusedAnswer(err); ok {
		at, err := answeredAt(refused)
		return repositoryIdentity{answered: at}, false, err
	}
	if err != nil {
		return repositoryIdentity{}, false, err
	}
	at, err := answeredAt(resp.Response)
	if err != nil {
		return repositoryIdentity{}, false, err
	}
	if found.GetID() <= 0 || found.GetFullName() == "" || found.GetDefaultBranch() == "" {
		return repositoryIdentity{}, false, fmt.Errorf("GitHub GET /repos/%s: the answer lacks an ID, a full name or a default branch", repository)
	}
	return repositoryIdentity{id: uint64(found.GetID()), name: strings.ToLower(found.GetFullName()),
		ref: branchPrefix + found.GetDefaultBranch(), answered: at}, true, nil
}

const (
	pullsPerPage  = 100
	maxPullPages  = 50
	maxPullPasses = 3
)

var errPullsPastLimit = errors.New("the list of pull requests is past its page limit")

func listedPullOf(p *github.PullRequest) listedPull {
	pull := listedPull{number: uint64(p.GetNumber()), head: p.GetHead().GetSHA(), sha: p.GetMergeCommitSHA()}
	if id := p.GetBase().GetRepo().GetID(); id > 0 {
		pull.repositoryID = uint64(id)
	}
	if branch := p.GetBase().GetRef(); branch != "" {
		pull.base = branchPrefix + branch
	}
	if p.MergedAt != nil {
		pull.mergedAt = p.MergedAt.UTC()
	}
	return pull
}

func (g githubClient) pullPass(ctx context.Context, repository string) (pulls []listedPull, pageCount int, whole bool, err error) {
	owner, name, err := splitRepository(repository)
	if err != nil {
		return nil, 0, false, err
	}
	opts := &github.PullRequestListOptions{State: "all", Sort: "created", Direction: "asc", ListOptions: github.ListOptions{PerPage: pullsPerPage}}
	seen := map[uint64]bool{}
	var newest time.Time
	last := 1
	whole = true
	for number := 1; ; number++ {
		if number > maxPullPages || last > maxPullPages {
			return nil, number, false, errPullsPastLimit
		}
		opts.Page = number
		page, resp, err := read(ctx, g, "/repos/"+repository+"/pulls", func() ([]*github.PullRequest, *github.Response, error) {
			return g.rest.PullRequests.List(ctx, owner, name, opts)
		})
		if err != nil {
			return nil, number, false, err
		}
		if number == 1 && resp.LastPage > 0 {
			last = resp.LastPage
		}
		for _, p := range page {
			pull := listedPullOf(p)
			created := p.GetCreatedAt().Time
			if seen[pull.number] || created.Before(newest) {
				whole = false
			}
			seen[pull.number], newest = true, created
			pulls = append(pulls, pull)
		}
		if resp.NextPage == 0 {
			return pulls, number, whole && number == last, nil
		}
		if resp.NextPage != number+1 {
			return pulls, number, false, nil
		}
	}
}

func settledMerges(pulls []listedPull, settled time.Time) map[uint64]listedPull {
	merges := map[uint64]listedPull{}
	for _, p := range pulls {
		if p.merged() && p.mergedAt.Before(settled) {
			merges[p.number] = p
		}
	}
	return merges
}

func passesAgree(first, second []listedPull, settled time.Time) bool {
	listed := make(map[uint64]bool, len(second))
	for _, p := range second {
		listed[p.number] = true
	}
	if slices.ContainsFunc(first, func(p listedPull) bool { return !listed[p.number] }) {
		return false
	}
	before, after := settledMerges(first, settled), settledMerges(second, settled)
	if len(before) != len(after) {
		return false
	}
	for number, p := range before {
		if after[number] != p {
			return false
		}
	}
	return true
}

func (g githubClient) allPulls(ctx context.Context, repository string, settled time.Time) ([]listedPull, verdict, error) {
	var before []listedPull
	for pass := range maxPullPasses {
		pulls, pageCount, whole, err := g.pullPass(ctx, repository)
		if _, refused := g.refusedAnswer(err); refused {
			return nil, pullsUnreadable, nil
		}
		if errors.Is(err, errPullsPastLimit) {
			return nil, pullsPastLimit, nil
		}
		if err != nil {
			return nil, verdict{}, err
		}
		if whole && (pass == 0 && pageCount == 1 || before != nil && passesAgree(before, pulls, settled)) {
			return pulls, verdict{}, nil
		}
		before = nil
		if whole {
			before = pulls
		}
	}
	return nil, pullsUnstable, nil
}

func (g githubClient) refLog(ctx context.Context, repository, ref string, enough func([]refEntry) bool) ([]refEntry, verdict, error) {
	owner, name, err := splitRepository(repository)
	if err != nil {
		return nil, verdict{}, err
	}
	opts := &github.ListRepositoryActivityOptions{Direction: "desc", PerPage: 100, Ref: ref}
	var entries []refEntry
	seen := map[int64]bool{}
	for {
		page, resp, err := read(ctx, g, "/repos/"+repository+"/activity", func() ([]*github.RepositoryActivity, *github.Response, error) {
			return g.rest.Repositories.ListRepositoryActivities(ctx, owner, name, opts)
		})
		if _, refused := g.refusedAnswer(err); refused {
			return nil, refLogUnreadable, nil
		}
		if err != nil {
			return nil, verdict{}, err
		}
		for _, a := range page {
			if a.Ref != ref || a.ID == 0 || seen[a.ID] || a.Timestamp == nil || a.Before == "" || a.After == "" {
				return nil, refLogUnsupported, nil
			}
			seen[a.ID] = true
			entries = append(entries, refEntry{id: a.ID, kind: a.ActivityType, before: a.Before, after: a.After, at: a.Timestamp.UTC()})
		}
		if enough(entries) {
			return entries, verdict{}, nil
		}
		if resp.After == "" {
			if strings.Contains(resp.Header.Get("Link"), `rel="next"`) {
				return nil, refLogUnsupported, nil
			}
			return entries, verdict{}, nil
		}
		opts.After = resp.After
	}
}
