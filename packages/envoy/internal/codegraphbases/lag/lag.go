// Package lag measures CodeGraph base lag from GitHub branch activity.
package lag

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/sjawhar/envoy/commitid"
)

// Window is the age of the branch tip that a usable base must cover.
const Window = time.Hour

// ErrTokenRequired means a branch-activity client has no GitHub token, so it sends no request.
var ErrTokenRequired = errors.New("a GitHub token is required")

// Client reads branch activity through a GitHub client.
type Client struct {
	GitHub  *github.Client
	token   string
	initErr error
}

// NewClient opens a GitHub client that sends token on every request. A client
// without a token refuses every request with ErrTokenRequired.
func NewClient(token string) *Client {
	return NewClientForURL(token, "https://api.github.com/")
}

// NewClientForURL opens a branch-activity client at the supplied GitHub API URL,
// with the token rule of NewClient.
func NewClientForURL(token, baseURL string) *Client {
	httpClient := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			original := via[0].URL
			if len(via) >= 10 || req.URL.Host != original.Host || req.URL.Scheme != original.Scheme {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	client, err := github.NewClient(github.WithHTTPClient(httpClient), github.WithURLs(&baseURL, nil), github.WithDisableRateLimitCheck())
	return &Client{GitHub: client, token: token, initErr: err}
}

type refUpdate struct {
	Ref       string    `json:"ref"`
	Kind      string    `json:"activity_type"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
}

// Behind measures from the ref update that began the uncovered interval at
// asOf minus Window. If that tip is covered, it measures any more recent
// uncovered interval at asOf. A result greater than or equal to Window means
// the base does not cover the cutoff tip.
func (c *Client) Behind(ctx context.Context, repo string, repositoryID int64, branch, commit string, asOf time.Time) (time.Duration, error) {
	if c != nil && c.initErr != nil {
		return 0, fmt.Errorf("configure GitHub client: %w", c.initErr)
	}
	if c == nil || c.GitHub == nil {
		return 0, errors.New("GitHub client is unavailable")
	}
	if repositoryID <= 0 || branch == "" || !validCommit(commit) || asOf.IsZero() {
		return 0, errors.New("repository ID, branch, commit and as-of time are required for lag")
	}
	prefix, err := c.repositoryEndpoint(ctx, repo, repositoryID)
	if err != nil {
		return 0, err
	}
	covers := func(tip string) (bool, error) {
		if tip == "" || tip == commit {
			return true, nil
		}
		return c.covers(ctx, prefix, tip, commit)
	}
	cutoff := asOf.Add(-Window)
	var recent []refUpdate
	var uncoveredCutoff, observedHead bool
	for update, err := range c.activity(ctx, prefix, "refs/heads/"+branch) {
		if err != nil {
			return 0, err
		}
		if update.Timestamp.After(asOf) {
			continue
		}
		if !observedHead {
			if update.After == "" {
				return 0, errors.New("branch is deleted at the as-of time")
			}
			observedHead = true
		}
		if update.Timestamp.After(cutoff) {
			recent = append(recent, update)
			continue
		}
		if !uncoveredCutoff {
			covered, err := covers(update.After)
			if err != nil {
				return 0, err
			}
			if covered {
				return recentLag(recent, asOf, covers)
			}
			uncoveredCutoff = true
		}
		covered, err := covers(update.Before)
		if err != nil {
			return 0, err
		}
		if covered {
			return asOf.Sub(update.Timestamp), nil
		}
	}
	if !observedHead {
		return 0, errors.New("no branch activity at or before the as-of time")
	}
	if !uncoveredCutoff {
		covered, err := covers(recent[len(recent)-1].Before)
		if err != nil {
			return 0, err
		}
		if covered {
			return recentLag(recent, asOf, covers)
		}
	}
	return 0, errors.New("branch activity does not establish when lag began")
}

func recentLag(recent []refUpdate, asOf time.Time, covers func(string) (bool, error)) (time.Duration, error) {
	var duration time.Duration
	for _, update := range recent {
		covered, err := covers(update.After)
		if err != nil {
			return 0, err
		}
		if covered {
			break
		}
		duration = asOf.Sub(update.Timestamp)
	}
	return duration, nil
}

func (c *Client) repositoryEndpoint(ctx context.Context, repo string, repositoryID int64) (string, error) {
	prefix, err := repoEndpoint(repo)
	if err != nil {
		return "", err
	}
	req, err := c.request(ctx, strings.TrimSuffix(prefix, "/"))
	if err != nil {
		return "", err
	}
	var repository github.Repository
	if _, err := c.GitHub.Do(req, &repository); err != nil {
		return "", fmt.Errorf("resolve GitHub repository %s: %w", repo, err)
	}
	if repository.GetID() != repositoryID {
		return "", fmt.Errorf("GitHub repository %s has ID %d, expected %d", repo, repository.GetID(), repositoryID)
	}
	return "repositories/" + strconv.FormatInt(repositoryID, 10) + "/", nil
}

func repoEndpoint(repo string) (string, error) {
	path, githubRepo := strings.CutPrefix(repo, "github.com/")
	owner, name, split := strings.Cut(path, "/")
	if !githubRepo || !split || !repoSegment(owner) || !repoSegment(name) {
		return "", fmt.Errorf("invalid GitHub repository %q", repo)
	}
	return "repos/" + owner + "/" + name + "/", nil
}

func repoSegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." {
		return false
	}
	for _, r := range segment {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func (c *Client) covers(ctx context.Context, prefix, tip, commit string) (bool, error) {
	path := prefix + "compare/" + tip + "..." + commit + "?per_page=1"
	req, err := c.request(ctx, path)
	if err != nil {
		return false, err
	}
	var comparison struct {
		Status string `json:"status"`
	}
	response, err := c.GitHub.Do(req, &comparison)
	if err != nil {
		return false, fmt.Errorf("compare branch tip %s with base %s: %w", tip, commit, err)
	}
	if response.Request.URL.Path != req.URL.Path {
		return false, errors.New("GitHub comparison redirected to a different path")
	}
	switch comparison.Status {
	case "identical", "ahead":
		return true, nil
	case "diverged", "behind":
		return false, nil
	default:
		return false, fmt.Errorf("compare branch tip %s with base %s: invalid status %q", tip, commit, comparison.Status)
	}
}

func (c *Client) activity(ctx context.Context, prefix, ref string) iter.Seq2[refUpdate, error] {
	return func(yield func(refUpdate, error) bool) {
		query := url.Values{"ref": {ref}, "direction": {"desc"}, "per_page": {"100"}}
		path := prefix + "activity?" + query.Encode()
		seen := map[string]bool{path: true}
		var newer refUpdate
		for path != "" {
			updates, response, err := c.activityPage(ctx, path)
			if err != nil {
				yield(refUpdate{}, err)
				return
			}
			if len(updates) == 0 {
				yield(refUpdate{}, errors.New("branch activity page is empty"))
				return
			}
			for _, update := range updates {
				if err := update.validate(ref, newer); err != nil {
					yield(refUpdate{}, err)
					return
				}
				if !yield(update, nil) {
					return
				}
				newer = update
			}
			path, err = nextActivityPage(prefix, query, response)
			if err != nil || seen[path] {
				if err == nil {
					err = errors.New("branch activity pagination repeated a page")
				}
				yield(refUpdate{}, err)
				return
			}
			seen[path] = true
		}
	}
}

func (u *refUpdate) validate(ref string, newer refUpdate) error {
	if u.Ref != ref || u.Timestamp.IsZero() {
		return errors.New("branch activity has an unexpected ref or missing timestamp")
	}
	if u.Kind == "branch_creation" && (u.Before == "" || commitid.Zero(u.Before)) {
		u.Before = ""
	} else if !validCommit(u.Before) {
		return errors.New("branch activity has an invalid before commit ID")
	}
	if u.Kind == "branch_deletion" && (u.After == "" || commitid.Zero(u.After)) {
		u.After = ""
	} else if !validCommit(u.After) {
		return errors.New("branch activity has an invalid after commit ID")
	}
	if !newer.Timestamp.IsZero() && (u.Timestamp.After(newer.Timestamp) || u.After != newer.Before) {
		return errors.New("branch activity history has a gap or is out of order")
	}
	return nil
}

func validCommit(commit string) bool {
	return commitid.Valid(commit) && !commitid.Zero(commit)
}

func (c *Client) request(ctx context.Context, path string) (*http.Request, error) {
	if c.token == "" {
		return nil, ErrTokenRequired
	}
	req, err := c.GitHub.NewRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	return req, nil
}

func (c *Client) activityPage(ctx context.Context, path string) ([]refUpdate, *http.Response, error) {
	req, err := c.request(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	var updates []refUpdate
	response, err := c.GitHub.Do(req, &updates)
	if err != nil {
		return nil, nil, fmt.Errorf("read branch activity: %w", err)
	}
	if response.Request.URL.Path != req.URL.Path {
		return nil, nil, errors.New("GitHub branch activity redirected to a different path")
	}
	return updates, response.Response, nil
}

func nextActivityPage(prefix string, query url.Values, response *http.Response) (string, error) {
	for _, header := range response.Header.Values("Link") {
		for link := range strings.SplitSeq(header, ",") {
			target, attrs, found := strings.Cut(strings.TrimSpace(link), ">")
			if !found || !strings.HasPrefix(target, "<") {
				return "", errors.New("invalid GitHub activity pagination link")
			}
			if !strings.Contains(attrs, `rel="next"`) && !strings.Contains(attrs, "rel=next") {
				continue
			}
			next, err := response.Request.URL.Parse(strings.TrimPrefix(target, "<"))
			if err != nil || next.Host != response.Request.URL.Host || next.Scheme != response.Request.URL.Scheme || next.Path != response.Request.URL.Path || next.User != nil {
				return "", errors.New("invalid GitHub activity pagination link")
			}
			nextQuery, err := url.ParseQuery(next.RawQuery)
			if err != nil || (nextQuery.Get("after") == "" && nextQuery.Get("page") == "") {
				return "", errors.New("GitHub activity pagination link has no next cursor")
			}
			for key, values := range query {
				nextQuery[key] = values
			}
			return prefix + "activity?" + nextQuery.Encode(), nil
		}
	}
	return "", nil
}
