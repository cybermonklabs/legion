package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

const (
	listingPageSize = 100
	listingCap      = 1000
)

type githubReader struct {
	base      string
	token     string
	client    *http.Client
	requests  int
	remaining string
}

func (g *githubReader) get(ctx context.Context, route string, query url.Values, into any) error {
	address := strings.TrimRight(g.base, "/") + route
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		request.Header.Set("Authorization", "Bearer "+g.token)
	}
	g.requests++
	response, err := g.client.Do(request)
	if err != nil {
		return fmt.Errorf("GET %s: %w", route, err)
	}
	defer func() { _ = response.Body.Close() }()
	if remaining := response.Header.Get("X-RateLimit-Remaining"); remaining != "" {
		g.remaining = remaining
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return fmt.Errorf("GET %s: read the answer: %w", route, err)
	}
	if response.StatusCode != http.StatusOK {
		detail := strings.TrimSpace(string(body))
		if len(detail) > 512 {
			detail = detail[:512]
		}
		return fmt.Errorf("GET %s: GitHub answered %d (X-RateLimit-Remaining %q): %s", route, response.StatusCode, response.Header.Get("X-RateLimit-Remaining"), detail)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("GET %s: decode the answer: %w", route, err)
	}
	return nil
}

type githubRepository struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
}

func (g *githubReader) repository(ctx context.Context, repoFull string) (githubRepository, error) {
	owner, name, found := strings.Cut(repoFull, "/")
	if !found || owner == "" || name == "" {
		return githubRepository{}, fmt.Errorf("deploy repository %q is not owner/name", repoFull)
	}
	var repository githubRepository
	if err := g.get(ctx, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil, &repository); err != nil {
		return githubRepository{}, err
	}
	if repository.FullName == "" {
		return githubRepository{}, fmt.Errorf("GitHub's read of %s names no full_name", repoFull)
	}
	return repository, nil
}

func (g *githubReader) completedRuns(ctx context.Context, repository githubRepository, workflowPath string, from, to time.Time, maxPages int) listing {
	var out listing
	owner, name, _ := strings.Cut(repository.FullName, "/")
	route := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/actions/workflows/" + url.PathEscape(path.Base(workflowPath)) + "/runs"
	query := url.Values{
		"created":  {stamp(from) + ".." + stamp(to)},
		"status":   {"completed"},
		"per_page": {fmt.Sprint(listingPageSize)},
	}
	total, seen := -1, map[int64]bool{}
	for page := 1; ; page++ {
		if page > maxPages {
			out.problems = append(out.problems, fmt.Sprintf("GitHub's listing counts %d completed runs and the check read %d pages of %d, its cap (-max-pages): the listing is incomplete", total, maxPages, listingPageSize))
			return out
		}
		query.Set("page", fmt.Sprint(page))
		var answer struct {
			TotalCount   int               `json:"total_count"`
			WorkflowRuns []json.RawMessage `json:"workflow_runs"`
		}
		if err := g.get(ctx, route, query, &answer); err != nil {
			out.problems = append(out.problems, fmt.Sprintf("GitHub's listing of %s is incomplete: %v", workflowPath, err))
			return out
		}
		out.pages++
		switch {
		case total < 0:
			total = answer.TotalCount
			if total > listingCap {
				out.problems = append(out.problems, fmt.Sprintf("GitHub counts %d completed runs created from %s to %s, and a filtered listing answers at most %d: shorten -listing-lead or the window", total, stamp(from), stamp(to), listingCap))
				return out
			}
		case answer.TotalCount != total:
			out.problems = append(out.problems, fmt.Sprintf("GitHub's count of the listing changed from %d to %d while the check paged it: run the check again", total, answer.TotalCount))
			return out
		}
		for _, raw := range answer.WorkflowRuns {
			run, err := listedRunOf(raw, repository)
			if err != nil {
				out.problems = append(out.problems, fmt.Sprintf("GitHub's listing of %s holds a run the check cannot read: %v", workflowPath, err))
				return out
			}
			if seen[run.key.runID] {
				out.problems = append(out.problems, fmt.Sprintf("GitHub's listing names run %d twice: run the check again", run.key.runID))
				return out
			}
			seen[run.key.runID] = true
			out.runs = append(out.runs, run)
		}
		if len(out.runs) >= total {
			return out
		}
		if len(answer.WorkflowRuns) == 0 {
			out.problems = append(out.problems, fmt.Sprintf("GitHub's listing counts %d completed runs and its page %d is empty after %d: the listing is incomplete", total, page, len(out.runs)))
			return out
		}
	}
}

func listedRunOf(raw json.RawMessage, repository githubRepository) (listedRun, error) {
	var item map[string]any
	if err := json.Unmarshal(raw, &item); err != nil {
		return listedRun{}, err
	}
	var facts struct {
		ID         int64     `json:"id"`
		RunAttempt int64     `json:"run_attempt"`
		UpdatedAt  time.Time `json:"updated_at"`
	}
	if err := json.Unmarshal(raw, &facts); err != nil {
		return listedRun{}, err
	}
	if facts.ID == 0 || facts.RunAttempt == 0 {
		return listedRun{}, fmt.Errorf("a run names no id or no run_attempt: %s", raw)
	}
	body := map[string]any{
		"action":       "completed",
		"workflow_run": item,
		"repository":   map[string]any{"full_name": repository.FullName, "default_branch": repository.DefaultBranch},
	}
	return listedRun{key: keyOf(repository.FullName, facts.ID, facts.RunAttempt), updatedAt: facts.UpdatedAt, body: body}, nil
}
