package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const inputLimit = 64 << 20

// archiveLimit bounds one artifact archive that download writes to disk. A test leg's
// bazel-bep-<job>-<leg> holds its build events, its runs' compact execution logs and its test
// logs; the largest measured before the logs joined it was 58 MB, near inputLimit, which still
// bounds every answer read into memory and the one member of an archive that is read. 1 GiB is 16
// times inputLimit, so an archive the logs double or treble is checked, and it stops a runaway
// answer before it fills the disk of the runner or pod the checker runs on. It is a variable so
// that a test of the command can pass it without sending a gibibyte.
var archiveLimit int64 = 1 << 30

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
}

// open sends one GitHub request and returns its 2xx answer, which the caller closes, and the
// request's path; an answer outside 2xx is a statusError.
func (c *apiClient) open(ctx context.Context, method, path string, body any) (*http.Response, string, error) {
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
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		var answer struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&answer)
		return nil, "", &statusError{method: method, path: req.URL.Path, status: resp.StatusCode, message: answer.Message}
	}
	return resp, req.URL.Path, nil
}

func (c *apiClient) request(ctx context.Context, method, path string, body any) ([]byte, http.Header, error) {
	resp, urlPath, err := c.open(ctx, method, path, body)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return nil, nil, fmt.Errorf("GitHub %s: response unreadable or exceeds %d bytes", urlPath, inputLimit)
	}
	return b, resp.Header, nil
}

// download writes the answer of GET path, at most limit bytes, to a temporary file and returns
// it, read from its start, and its size. The caller closes and removes it; download removes it
// itself on every error.
func (c *apiClient) download(ctx context.Context, path string, limit int64) (*os.File, int64, error) {
	resp, urlPath, err := c.open(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	f, err := os.CreateTemp("", "merge-bot-check-*.zip")
	if err != nil {
		return nil, 0, err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("GitHub %s: the archive is larger than %d bytes, the most the checker reads of one archive", urlPath, limit)
	} else if err != nil {
		err = fmt.Errorf("GitHub %s: response unreadable: %w", urlPath, err)
	} else if _, seekErr := f.Seek(0, io.SeekStart); seekErr != nil {
		err = seekErr
	}
	if err != nil {
		return nil, 0, errors.Join(err, f.Close(), os.Remove(f.Name()))
	}
	return f, n, nil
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
func (c *apiClient) artifactFile(ctx context.Context, repo string, a artifact, name string) ([]byte, error) {
	if a.Expired {
		return nil, fmt.Errorf("artifact %s (%d) expired", a.Name, a.ID)
	}
	b, _, err := c.request(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", repo, a.ID), nil)
	if err != nil {
		return nil, err
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, fmt.Errorf("artifact %s: invalid zip", a.Name)
	}
	// The bot reads either archive only when it holds that one file (delivery.ReadArtifactFile).
	if (name == "main-record.json" || name == "failed-targets.json") && len(z.File) != 1 {
		return nil, fmt.Errorf("%s archive must contain only %s", a.Name, name)
	}
	var found *zip.File
	for _, f := range z.File {
		if f.Name == name {
			if found != nil {
				return nil, fmt.Errorf("artifact %s has duplicate %s", a.Name, name)
			}
			found = f
		}
	}
	if found == nil {
		return nil, fmt.Errorf("artifact %s lacks %s", a.Name, name)
	}
	f, err := found.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err = io.ReadAll(io.LimitReader(f, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return nil, fmt.Errorf("artifact %s: unreadable %s", a.Name, name)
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
