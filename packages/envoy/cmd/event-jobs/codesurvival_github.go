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
	base string
	// token is the token each request carries; token.get answers its value now, for a git that
	// reaches GitHub too (gitEnvironment).
	token githubToken
	// reserve holds each read back while the rate limit has too few calls left (rateReserve), and
	// its sleeper is the one every wait for the rate limit goes through (doWaiting too).
	reserve *rateReserve
	client  *http.Client
}

func newGitHubClient(base, token string, transport http.RoundTripper) githubClient {
	return newTokenGitHubClient(base, githubToken{value: token}, 0, transport)
}

// newTokenGitHubClient is a client whose every request to base's origin, each attempt and each
// redirect of it, carries token's value at the moment it is sent (tokenTransport), and which
// leaves reserve calls of the rate limit to GitHub's other clients, none where reserve is 0.
func newTokenGitHubClient(base string, token githubToken, reserve int, transport http.RoundTripper) githubClient {
	if transport == nil {
		transport = http.DefaultTransport
	}
	held := &rateReserve{reserve: reserve, now: time.Now, sleep: sleepOrDone}
	return githubClient{base: base, token: token, reserve: held, client: &http.Client{
		Transport: tokenTransport{base: base, token: token, reserve: held, next: transport},
		Timeout:   time.Minute,
		// send follows each redirect itself, after the reserve's wait.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// defaultGitHubReserve is EVENT_JOBS_GITHUB_RESERVE where it is unset: a third of the 15,000
// calls an hour a GitHub App installation has, which its other users share.
const defaultGitHubReserve = 5000

// githubReserveSetting answers EVENT_JOBS_GITHUB_RESERVE: how many calls of the token's hourly
// rate limit the job leaves to the token's other users, defaultGitHubReserve where it is unset,
// and 0 for none.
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

// maxReserveWait caps one wait for the rate limit's reset: GitHub resets it hourly, so a longer
// wait reads a wrong header, and the client reads the count again after it.
const maxReserveWait = time.Hour

// rateReserve keeps the client from spending the last reserve calls of the rate limit, which an
// installation token's other users share: the GitHub App's installation limit is one budget for
// every token minted from it. It takes X-RateLimit-Remaining and X-RateLimit-Reset from each
// answer, and before each read, while the last count is under reserve, waits until the reset.
type rateReserve struct {
	reserve int
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) error

	mu        sync.Mutex
	known     bool
	remaining int
	reset     time.Time
}

// observe takes the rate limit's count and reset from an answer's header. An answer without
// both changes nothing.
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

// hold waits, where the last answer left fewer than reserve calls before a reset still ahead,
// until a second past that reset, at most maxReserveWait, and logs the wait once. The count it
// waited on no longer holds after the wait; the next answer gives the new one.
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

// sleepOrDone sleeps for d or until ctx ends.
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

// githubToken is the GitHub token: value for the whole run where file is "", and otherwise the
// token in file, read at each get, since the file's minter rewrites it before the token it holds
// expires. A read is one small file's, far cheaper than the request it goes with.
type githubToken struct {
	value string
	file  string
}

// get answers the token's value now. Its error names the file and shows nothing it holds.
func (t githubToken) get() (string, error) {
	if t.file == "" {
		return t.value, nil
	}
	return readTokenFile(t.file)
}

// tokenTransport sets the token's current value as the Authorization of each request it sends
// to base's origin, and of no other. It reads the token at each attempt, so a read that waited an
// hour on a rate limit, longer than an installation token lives, goes again with the token the
// file holds then. It gives each answer from base's origin to reserve.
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

// mergedPulls reads the repository's closed pull requests, newest update first, page by page, and
// stops after the page whose last pull request was updated before stop: one merged after stop was
// updated then too. It answers the merged ones by merge commit, whatever their base, since a
// stacked pull request reaches the default branch through another.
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

// commitPull answers the merged pull request whose merge commit is sha, nil where none is: GitHub
// lists each pull request that holds the commit, whatever its state.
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

// get answers the page the answer's Link header names next, "" where none.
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

// maxRedirects is how many redirects one read follows.
const maxRedirects = 10

// send sends a GET of address and follows each redirect GitHub answers, and answers the last
// answer and the path it answers. Each request, a redirected one too, first waits on the reserve,
// outside the client's timeout, which would end the wait. It sends nothing to an address off the
// base's scheme and host, which a Link header or a redirect can name, so the token, which
// tokenTransport sets, goes to the base alone.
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
