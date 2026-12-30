package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-github/v93/github"
)

type githubClient struct {
	rest    *github.Client
	token   githubToken
	reserve *rateReserve
	err     error
}

func newGitHubClient(base, token string, transport http.RoundTripper) githubClient {
	return newTokenGitHubClient(base, githubToken{value: token}, 0, transport)
}

const (
	githubRequestTimeout = time.Minute
	maxRedirects         = 10
)

func newTokenGitHubClient(base string, token githubToken, reserve int, transport http.RoundTripper) githubClient {
	if transport == nil {
		transport = http.DefaultTransport
	}
	client := githubClient{token: token, reserve: &rateReserve{reserve: reserve, now: time.Now, sleep: sleepOrDone}}
	origin, err := url.Parse(base)
	if err == nil {
		client.rest, err = github.NewClient(
			github.WithHTTPClient(&http.Client{
				Transport: tokenTransport{origin: origin, token: token, reserve: client.reserve, next: transport},
				CheckRedirect: func(_ *http.Request, via []*http.Request) error {
					if len(via) > maxRedirects {
						return errors.New("GitHub redirect limit reached")
					}
					return nil
				},
			}),
			github.WithURLs(&base, nil),
			github.WithDisableRateLimitCheck(),
		)
	}
	if err != nil {
		client.err = fmt.Errorf("the GitHub API URL %q: %w", base, err)
	}
	return client
}

const defaultGitHubReserve = 5000

func githubReserveSetting() (int, error) {
	value := os.Getenv("EVENT_JOBS_GITHUB_RESERVE")
	if value == "" {
		return defaultGitHubReserve, nil
	}
	reserve, err := strconv.Atoi(value)
	if err != nil || reserve < 0 {
		return 0, fmt.Errorf("EVENT_JOBS_GITHUB_RESERVE is %q, not a whole number of calls, 0 or more", value)
	}
	return reserve, nil
}

const (
	maxRateLimitWait    = time.Hour
	maxRateLimitRetries = 3
	maxRunRateLimitWait = 6 * time.Hour
)

type rateReserve struct {
	reserve int
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) error

	mu        sync.Mutex
	known     bool
	remaining int
	reset     time.Time
	waited    time.Duration
}

func (r *rateReserve) observe(header http.Header) {
	remaining, err := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	if err != nil {
		return
	}
	reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.known, r.remaining, r.reset = true, remaining, time.Unix(reset, 0).UTC()
}

func (r *rateReserve) hold(ctx context.Context) error {
	if r.reserve <= 0 {
		return nil
	}
	r.mu.Lock()
	known, remaining, reset := r.known, r.remaining, r.reset
	r.mu.Unlock()
	now := r.now()
	if !known || remaining >= r.reserve || !now.Before(reset) {
		return nil
	}
	wait := min(reset.Sub(now), maxRateLimitWait-time.Second) + time.Second
	slog.Info("GitHub's rate limit is under the reserve left to its other users; waiting for its reset",
		"remaining", remaining, "reserve", r.reserve, "reset", reset.Format(time.RFC3339), "wait", wait)
	if err := r.sleep(ctx, wait); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reset.Equal(reset) {
		r.known = false
	}
	return nil
}

func sleepOrDone(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type githubToken struct {
	value  string
	file   string
	scoped *boundProofToken
}

func (t githubToken) get() (string, error) {
	if t.scoped != nil {
		return "", errors.New("a scoped GitHub token requires a request path")
	}
	if t.file == "" {
		return t.value, nil
	}
	return readTokenFile(t.file)
}

func (t githubToken) getFor(ctx context.Context, requestPath string) (string, error) {
	if t.scoped != nil {
		return t.scoped.forPath(ctx, requestPath)
	}
	return t.get()
}

type tokenTransport struct {
	origin  *url.URL
	token   githubToken
	reserve *rateReserve
	next    http.RoundTripper
}

func (t tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !sameOrigin(req.URL, t.origin) {
		return nil, fmt.Errorf("refused: the token goes to %s://%s alone", t.origin.Scheme, t.origin.Host)
	}
	if err := t.reserve.hold(req.Context()); err != nil {
		return nil, err
	}
	token, err := t.token.getFor(req.Context(), req.URL.EscapedPath())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(req.Context(), githubRequestTimeout)
	req = req.Clone(ctx)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		cancel()
		return nil, err
	}
	t.reserve.observe(resp.Header)
	resp.Body = cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host
}

func pullOf(p *github.PullRequest) *pull {
	return &pull{number: uint64(p.GetNumber()), headBranch: p.GetHead().GetRef(), login: p.GetUser().GetLogin(), title: p.GetTitle(), body: p.GetBody()}
}

func (g githubClient) mergedPulls(ctx context.Context, repository string, stop time.Time) (map[string]*pull, error) {
	pulls := map[string]*pull{}
	opts := &github.PullRequestListOptions{State: "closed", Sort: "updated", Direction: "desc"}
	err := g.listPulls(ctx, repository, opts, func(page []*github.PullRequest) bool {
		for _, listed := range page {
			if listed.MergedAt != nil && listed.GetMergeCommitSHA() != "" {
				pulls[listed.GetMergeCommitSHA()] = pullOf(listed)
			}
		}
		return len(page) > 0 && !page[len(page)-1].GetUpdatedAt().Before(stop)
	})
	if err != nil {
		return nil, err
	}
	return pulls, nil
}

func (g githubClient) commitPull(ctx context.Context, repository, sha string) (*pull, error) {
	owner, name, err := splitRepository(repository)
	if err != nil {
		return nil, err
	}
	var found *pull
	opts := &github.ListOptions{PerPage: 100}
	err = pages(ctx, g, "/repos/"+repository+"/commits/"+sha+"/pulls", opts, func() ([]*github.PullRequest, *github.Response, error) {
		return g.rest.PullRequests.ListPullRequestsWithCommit(ctx, owner, name, sha, opts)
	}, func(page []*github.PullRequest) bool {
		for _, listed := range page {
			if listed.MergedAt != nil && listed.GetMergeCommitSHA() == sha {
				found = pullOf(listed)
				return false
			}
		}
		return true
	})
	return found, err
}

func (g githubClient) pullBody(ctx context.Context, repository string, number uint64) (string, error) {
	owner, name, err := splitRepository(repository)
	if err != nil {
		return "", err
	}
	p, _, err := read(ctx, g, fmt.Sprintf("/repos/%s/pulls/%d", repository, number), func() (*github.PullRequest, *github.Response, error) {
		return g.rest.PullRequests.Get(ctx, owner, name, int(number))
	})
	if err != nil {
		return "", err
	}
	return p.GetBody(), nil
}

func (g githubClient) listPulls(ctx context.Context, repository string, opts *github.PullRequestListOptions, each func([]*github.PullRequest) bool) error {
	owner, name, err := splitRepository(repository)
	if err != nil {
		return err
	}
	opts.PerPage = 100
	return pages(ctx, g, "/repos/"+repository+"/pulls", &opts.ListOptions, func() ([]*github.PullRequest, *github.Response, error) {
		return g.rest.PullRequests.List(ctx, owner, name, opts)
	}, each)
}

func splitRepository(repository string) (string, string, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("repository %q is not owner/name", repository)
	}
	return owner, name, nil
}
