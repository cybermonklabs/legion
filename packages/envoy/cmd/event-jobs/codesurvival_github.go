package main

import (
	"context"
	"encoding/json"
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
)

type githubClient struct {
	base    string
	token   githubToken
	reserve *rateReserve
	client  *http.Client
}

func newGitHubClient(base, token string, transport http.RoundTripper) githubClient {
	return newTokenGitHubClient(base, githubToken{value: token}, 0, transport)
}

func newTokenGitHubClient(base string, token githubToken, reserve int, transport http.RoundTripper) githubClient {
	if transport == nil {
		transport = http.DefaultTransport
	}
	held := &rateReserve{reserve: reserve, now: time.Now, sleep: sleepOrDone}
	return githubClient{base: base, token: token, reserve: held, client: &http.Client{
		Transport:     tokenTransport{base: base, token: token, reserve: held, next: transport},
		Timeout:       time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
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

const maxReserveWait = time.Hour

type rateReserve struct {
	reserve int
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) error

	mu        sync.Mutex
	known     bool
	remaining int
	reset     time.Time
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
	wait := min(reset.Sub(now)+time.Second, maxReserveWait)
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
	value string
	file  string
}

func (t githubToken) get() (string, error) {
	if t.file == "" {
		return t.value, nil
	}
	return readTokenFile(t.file)
}

type tokenTransport struct {
	base    string
	token   githubToken
	reserve *rateReserve
	next    http.RoundTripper
}

func (t tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base, err := url.Parse(t.base)
	if err != nil || !sameOrigin(req.URL, base) {
		return t.next.RoundTrip(req)
	}
	token, err := t.token.get()
	if err != nil {
		return nil, err
	}
	if token != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := t.next.RoundTrip(req)
	if err == nil {
		t.reserve.observe(resp.Header)
	}
	return resp, err
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && a.Host == b.Host
}

type listedPull struct {
	Number         uint64 `json:"number"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	Head           struct {
		Ref string `json:"ref"`
	} `json:"head"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	MergedAt  *time.Time `json:"merged_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

func (l listedPull) pull() *pull {
	return &pull{number: l.Number, headBranch: l.Head.Ref, login: l.User.Login, title: l.Title, body: l.Body}
}

func (g githubClient) mergedPulls(ctx context.Context, repository string, stop time.Time) (map[string]*pull, error) {
	path, err := repositoryPath(repository)
	if err != nil {
		return nil, err
	}
	pulls := map[string]*pull{}
	next := g.base + path + "/pulls?state=closed&sort=updated&direction=desc&per_page=100"
	for next != "" {
		var page []listedPull
		link, err := g.get(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		for _, listed := range page {
			if listed.MergedAt != nil && listed.MergeCommitSHA != "" {
				pulls[listed.MergeCommitSHA] = listed.pull()
			}
		}
		if len(page) == 0 || page[len(page)-1].UpdatedAt.Before(stop) {
			break
		}
		next = link
	}
	return pulls, nil
}

func (g githubClient) commitPull(ctx context.Context, repository, sha string) (*pull, error) {
	path, err := repositoryPath(repository)
	if err != nil {
		return nil, err
	}
	next := g.base + path + "/commits/" + url.PathEscape(sha) + "/pulls?per_page=100"
	for next != "" {
		var page []listedPull
		link, err := g.get(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		for _, listed := range page {
			if listed.MergedAt != nil && listed.MergeCommitSHA == sha {
				return listed.pull(), nil
			}
		}
		next = link
	}
	return nil, nil
}

func (g githubClient) pullBody(ctx context.Context, repository string, number uint64) (string, error) {
	path, err := repositoryPath(repository)
	if err != nil {
		return "", err
	}
	var read struct {
		Body string `json:"body"`
	}
	if _, err := g.get(ctx, g.base+path+"/pulls/"+strconv.FormatUint(number, 10), &read); err != nil {
		return "", err
	}
	return read.Body, nil
}

func (g githubClient) get(ctx context.Context, address string, into any) (string, error) {
	resp, path, err := g.send(ctx, address)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("GitHub GET %s: %s: %s", path, resp.Status, detail)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return "", fmt.Errorf("GitHub GET %s: %w", path, err)
	}
	return nextLink(resp.Header.Get("Link")), nil
}

const maxRedirects = 10

func (g githubClient) send(ctx context.Context, address string) (*http.Response, string, error) {
	base, err := url.Parse(g.base)
	if err != nil {
		return nil, "", err
	}
	for redirects := 0; ; redirects++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, "", err
		}
		if !sameOrigin(req.URL, base) {
			if redirects > 0 {
				return nil, "", fmt.Errorf("GitHub redirect refused: token stays on %s://%s", base.Scheme, base.Host)
			}
			return nil, "", fmt.Errorf("GitHub GET %s: refused: the token goes to %s://%s alone", address, base.Scheme, base.Host)
		}
		if err := g.reserve.hold(ctx); err != nil {
			return nil, "", fmt.Errorf("GitHub GET %s: waiting for the rate limit's reset: %w", req.URL.Path, err)
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		resp, err := g.doWaiting(ctx, req)
		if err != nil {
			return nil, "", err
		}
		location := resp.Header.Get("Location")
		if !isRedirect(resp.StatusCode) || location == "" {
			return resp, req.URL.Path, nil
		}
		resp.Body.Close()
		if redirects == maxRedirects {
			return nil, "", fmt.Errorf("GitHub GET %s: redirect limit reached", req.URL.Path)
		}
		next, err := req.URL.Parse(location)
		if err != nil {
			return nil, "", fmt.Errorf("GitHub GET %s: the redirect's Location: %w", req.URL.Path, err)
		}
		address = next.String()
	}
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func nextLink(header string) string {
	for part := range strings.SplitSeq(header, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if ok && strings.Contains(params, `rel="next"`) {
			return strings.Trim(strings.TrimSpace(target), "<>")
		}
	}
	return ""
}

func repositoryPath(repository string) (string, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("repository %q is not owner/name", repository)
	}
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name), nil
}
