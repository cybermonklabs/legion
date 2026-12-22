package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type githubClient struct {
	base   string
	token  string
	client *http.Client
	// wait sleeps for d or until ctx ends, while GitHub's rate limit holds a read back (doWaiting).
	wait func(ctx context.Context, d time.Duration) error
}

func newGitHubClient(base, token string, transport http.RoundTripper) githubClient {
	return githubClient{base: base, token: token, wait: sleepContext, client: &http.Client{
		Transport: transport,
		Timeout:   time.Minute,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if !sameOrigin(next.URL, via[0].URL) {
				return fmt.Errorf("GitHub redirect refused: token stays on %s://%s", via[0].URL.Scheme, via[0].URL.Host)
			}
			if len(via) >= 10 {
				return fmt.Errorf("GitHub redirect limit reached")
			}
			return nil
		},
	}}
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

// get answers the page the answer's Link header names next, "" where none. It sends nothing to an
// address off the base's scheme and host, which a Link header can name, so the token goes to the
// base alone.
func (g githubClient) get(ctx context.Context, address string, into any) (string, error) {
	base, err := url.Parse(g.base)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	if !sameOrigin(req.URL, base) {
		return "", fmt.Errorf("GitHub GET %s: refused: the token goes to %s://%s alone", address, base.Scheme, base.Host)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := g.doWaiting(ctx, req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("GitHub GET %s: %s: %s", req.URL.Path, resp.Status, detail)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return "", fmt.Errorf("GitHub GET %s: %w", req.URL.Path, err)
	}
	return nextLink(resp.Header.Get("Link")), nil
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
