package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const inputLimit = 64 << 20

// statusError is a GitHub answer outside 2xx, with the message GitHub sent with it.
type statusError struct {
	method, path, message string
	status                int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("GitHub %s %s: HTTP %d", e.method, e.path, e.status)
}

type apiClient struct {
	http                                         *http.Client
	github, githubToken, dispatch, dispatchToken string
	// budget, when set, holds each GitHub core read while the shared core budget is at its floor,
	// and each search while the shared search budget is spent, until the budget's reset (goal).
	budget *goalBudget
	// tokenCommand, when set, is goal's --github-token-command: it gives githubToken, and gives it
	// again at tokenRenewAt, after a hold for a rate-limit reset and on a 401 (renewToken).
	tokenCommand string
	tokenRenewAt time.Time
}

// request is respond with renewal, and reads the response body, at most inputLimit bytes.
func (c *apiClient) request(ctx context.Context, method, path string, body any) ([]byte, http.Header, error) {
	resp, sent, err := c.respond(ctx, method, path, body, true)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return nil, nil, fmt.Errorf("GitHub %s: response unreadable or exceeds %d bytes", sent, inputLimit)
	}
	return b, resp.Header, nil
}

// respond sends a request and gives GitHub's 2xx response, whose body the caller reads and closes,
// with the path of the request it sent. With a token command, a token past its renewal time, or a
// hold for a rate-limit reset, renews the token before the request is sent, and where renew holds a
// 401 renews it and sends the request once more.
func (c *apiClient) respond(ctx context.Context, method, path string, body any, renew bool) (*http.Response, string, error) {
	held, err := c.budget.pace(ctx, path)
	if err != nil {
		return nil, "", err
	}
	if c.tokenCommand != "" && (held || !time.Now().Before(c.tokenRenewAt)) {
		if err := c.renewToken(ctx); err != nil {
			return nil, "", err
		}
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, "", err
		}
		reader = bytes.NewReader(b)
	}
	u := path
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		u = c.github + path
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, "", fmt.Errorf("GitHub request URL is invalid")
	}
	if c.githubToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.githubToken)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("GitHub %s %s: request failed", method, req.URL.Path)
	}
	c.budget.note(resp.Header)
	if c.budget.refused(resp) {
		_ = resp.Body.Close()
		return c.respond(ctx, method, path, body, renew)
	}
	if resp.StatusCode == http.StatusUnauthorized && renew && c.tokenCommand != "" {
		_ = resp.Body.Close()
		if err := c.renewToken(ctx); err != nil {
			return nil, "", err
		}
		return c.respond(ctx, method, path, body, false)
	}
	if resp.StatusCode == http.StatusUnauthorized && c.tokenCommand != "" {
		_ = resp.Body.Close()
		return nil, "", fmt.Errorf("GitHub %s %s: HTTP 401 again with the new token --github-token-command gave (exit 0)", method, req.URL.Path)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var answer struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&answer)
		_ = resp.Body.Close()
		return nil, "", &statusError{method: method, path: req.URL.Path, status: resp.StatusCode, message: answer.Message}
	}
	return resp, req.URL.Path, nil
}

func (c *apiClient) get(ctx context.Context, path string, dst any) error {
	b, _, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return fmt.Errorf("GitHub %s: invalid JSON", strings.Split(path, "?")[0])
	}
	return nil
}

func (c *apiClient) send(ctx context.Context, method, path string, body, dst any) error {
	b, _, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	if dst != nil {
		if err := json.Unmarshal(b, dst); err != nil {
			return fmt.Errorf("GitHub %s: invalid JSON", path)
		}
	}
	return nil
}

// pages follows GitHub's pagination rather than treating the first 100 as the population.
func (c *apiClient) pages(ctx context.Context, path, key string, visit func(json.RawMessage) error) error {
	for page := 1; ; page++ {
		u, err := url.Parse(path)
		if err != nil {
			return err
		}
		q := u.Query()
		q.Set("per_page", "100")
		q.Set("page", strconv.Itoa(page))
		u.RawQuery = q.Encode()
		b, headers, err := c.request(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return err
		}
		var rows []json.RawMessage
		if key == "" {
			err = json.Unmarshal(b, &rows)
		} else {
			var envelope map[string]json.RawMessage
			err = json.Unmarshal(b, &envelope)
			if err == nil {
				if raw, ok := envelope[key]; ok {
					err = json.Unmarshal(raw, &rows)
				} else {
					return fmt.Errorf("GitHub %s: missing %s", path, key)
				}
			}
		}
		if err != nil || rows == nil {
			return fmt.Errorf("GitHub %s: invalid page", path)
		}
		for _, row := range rows {
			if err := visit(row); err != nil {
				return err
			}
		}
		if !strings.Contains(headers.Get("Link"), `rel="next"`) {
			return nil
		}
		if len(rows) == 0 {
			return fmt.Errorf("GitHub %s: empty page claims a next page", path)
		}
	}
}

// nextLink is the rel="next" target of a GitHub Link header, "" where there is none. A target on
// another host than base, the GitHub API the reading was given, is refused: the token goes only
// there.
func nextLink(header, base string) (string, error) {
	for part := range strings.SplitSeq(header, ",") {
		target, params, found := strings.Cut(strings.TrimSpace(part), ";")
		if !found || !strings.Contains(params, `rel="next"`) {
			continue
		}
		link := strings.Trim(strings.TrimSpace(target), "<>")
		next, err := url.Parse(link)
		api, apiErr := url.Parse(base)
		if err != nil || apiErr != nil || next.Scheme != api.Scheme || next.Host != api.Host {
			return "", fmt.Errorf("GitHub's next page link %s leaves %s", link, base)
		}
		return link, nil
	}
	return "", nil
}

// pageList decodes every row of a paginated listing, under key when GitHub wraps the page.
func pageList[T any](ctx context.Context, c *apiClient, path, key string) ([]T, error) {
	var list []T
	err := c.pages(ctx, path, key, func(raw json.RawMessage) error {
		var row T
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		list = append(list, row)
		return nil
	})
	return list, err
}

// searchPRs checks GitHub's search cap, since a truncated population cannot pass. Each page carries
// total_count, so no separate count request spends GitHub's search budget, 30 calls a minute.
func (c *apiClient) searchPRs(ctx context.Context, repo, qualifiers string) ([]pullRequest, error) {
	query := "repo:" + repo + " is:pr " + qualifiers
	path := "/search/issues?q=" + url.QueryEscape(query)
	var prs []pullRequest
	for page := 1; ; page++ {
		var result struct {
			Total      int           `json:"total_count"`
			Incomplete bool          `json:"incomplete_results"`
			Items      []pullRequest `json:"items"`
		}
		if err := c.get(ctx, fmt.Sprintf("%s&per_page=100&page=%d", path, page), &result); err != nil {
			return nil, err
		}
		if result.Incomplete || result.Total > 1000 {
			return nil, fmt.Errorf("pull-request search is incomplete (%d results)", result.Total)
		}
		if result.Items == nil {
			return nil, fmt.Errorf("pull-request search page %d has no items", page)
		}
		prs = append(prs, result.Items...)
		if len(prs) >= result.Total || len(result.Items) == 0 {
			if len(prs) != result.Total {
				return nil, fmt.Errorf("pull-request search enumerated %d of %d", len(prs), result.Total)
			}
			return prs, nil
		}
	}
}

func (c *apiClient) jobs(ctx context.Context, repo string, run int64) ([]job, error) {
	return pageList[job](ctx, c, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", repo, run), "jobs")
}

type artifact struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Expired     bool   `json:"expired"`
	CreatedAt   string `json:"created_at"`
	WorkflowRun struct {
		ID      int64  `json:"id"`
		HeadSHA string `json:"head_sha"`
	} `json:"workflow_run"`
}

func (c *apiClient) artifacts(ctx context.Context, repo string, run int64) ([]artifact, error) {
	return pageList[artifact](ctx, c, fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts", repo, run), "artifacts")
}

// artifactLimit bounds an artifact archive, which artifactArchive keeps on disk while it is read.
// A staging leg's bazel-bep- archive can hold the leg's test logs beside the BEP: run
// 50909085889's bazel-bep-test-arm64-1 (artifact 17486897523) was 158,258,774 bytes, its
// ordinary/bep.json 1,607,441. 2 GiB is thirteen times that, and still refuses a runaway download
// before it fills a box's disk. It is a variable only so a test can stream past a smaller bound.
var artifactLimit int64 = 2 << 30

// artifactArchive downloads artifact a's zip archive to a temporary file, at most artifactLimit
// bytes, and calls read with the archive. The file is unlinked as soon as it is created, so its
// blocks are freed when it is closed, however the process ends; read must not keep the archive or
// its entries.
func (c *apiClient) artifactArchive(ctx context.Context, repo string, a artifact, read func(*zip.Reader) error) error {
	resp, sent, err := c.respond(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", repo, a.ID), nil, true)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ContentLength > artifactLimit {
		return fmt.Errorf("artifact %s (%d) is %d bytes, exceeds %d-byte limit", a.Name, a.ID, resp.ContentLength, artifactLimit)
	}
	file, err := os.CreateTemp("", "merge-bot-check-artifact-*.zip")
	if err != nil {
		return fmt.Errorf("artifact %s (%d): no temporary file: %w", a.Name, a.ID, err)
	}
	defer func() { _ = file.Close() }()
	if err := os.Remove(file.Name()); err != nil {
		return fmt.Errorf("artifact %s (%d): temporary file not removable: %w", a.Name, a.ID, err)
	}
	size, err := io.Copy(file, io.LimitReader(resp.Body, artifactLimit+1))
	if err != nil {
		return fmt.Errorf("GitHub %s: download to a temporary file stopped after %d bytes", sent, size)
	}
	if size > artifactLimit {
		return fmt.Errorf("artifact %s (%d) is more than %d bytes, exceeds the limit", a.Name, a.ID, artifactLimit)
	}
	z, err := zip.NewReader(file, size)
	if err != nil {
		return fmt.Errorf("artifact %s: invalid zip", a.Name)
	}
	return read(z)
}

func (c *apiClient) artifactFile(ctx context.Context, repo string, a artifact, name string) ([]byte, error) {
	if a.Expired {
		return nil, fmt.Errorf("artifact %s (%d) expired", a.Name, a.ID)
	}
	var b []byte
	err := c.artifactArchive(ctx, repo, a, func(z *zip.Reader) error {
		// The bot reads either archive only when it holds that one file (delivery.ReadArtifactFile).
		if (name == "main-record.json" || name == "failed-targets.json") && len(z.File) != 1 {
			return fmt.Errorf("%s archive must contain only %s", a.Name, name)
		}
		var found *zip.File
		for _, f := range z.File {
			if f.Name == name {
				if found != nil {
					return fmt.Errorf("artifact %s has duplicate %s", a.Name, name)
				}
				found = f
			}
		}
		if found == nil {
			return fmt.Errorf("artifact %s lacks %s", a.Name, name)
		}
		f, err := found.Open()
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		b, err = io.ReadAll(io.LimitReader(f, inputLimit+1))
		if err != nil || len(b) > inputLimit {
			return fmt.Errorf("artifact %s: unreadable %s", a.Name, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (c *apiClient) tree(ctx context.Context, repo, sha string) (string, error) {
	var commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/commits/"+url.PathEscape(sha), &commit); err != nil {
		return "", err
	}
	if commit.Tree.SHA == "" {
		return "", fmt.Errorf("commit %s has no readable tree", sha)
	}
	return commit.Tree.SHA, nil
}

func (c *apiClient) graphql(ctx context.Context, query string, variables any, dst any) error {
	var response struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := c.send(ctx, http.MethodPost, "/graphql", map[string]any{"query": query, "variables": variables}, &response); err != nil {
		return err
	}
	if len(response.Errors) > 0 || len(response.Data) == 0 || string(response.Data) == "null" {
		return fmt.Errorf("GitHub GraphQL: incomplete response")
	}
	if err := json.Unmarshal(response.Data, dst); err != nil {
		return fmt.Errorf("GitHub GraphQL: invalid data")
	}
	return nil
}
