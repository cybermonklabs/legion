package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/replay"
)

// ghGitHubReader implements replay.GitHubReader by invoking `gh api` so no token is ever read,
// stored, logged, or placed on a command line by merge-window-replay.
type ghGitHubReader struct {
	ghBin     string
	repo      string
	configDir string
	points    atomic.Int64
}

// newGHGitHubReader constructs a GitHubReader for repo ("owner/name"). When ownersDir is non-empty
// and <ownersDir>/<owner> is an existing directory, gh runs with GH_CONFIG_DIR set to that
// directory.
func newGHGitHubReader(repo, ownersDir string) *ghGitHubReader {
	r := &ghGitHubReader{repo: repo}
	if ownersDir != "" {
		owner, _, ok := strings.Cut(repo, "/")
		if ok && owner != "" && owner != "." && owner != ".." && !strings.ContainsAny(owner, `/\`) {
			candidate := filepath.Join(ownersDir, owner)
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				r.configDir = candidate
			}
		}
	}
	return r
}

// Points returns the total GraphQL rateLimit.cost points reported by GitHub across all GraphQL
// queries answered by this reader.
func (r *ghGitHubReader) Points() int64 {
	return r.points.Load()
}

func (r *ghGitHubReader) command(ctx context.Context, args ...string) *exec.Cmd {
	bin := r.ghBin
	if bin == "" {
		bin = "gh"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if r.configDir != "" {
		cmd.Env = withEnvVar(cmd.Environ(), "GH_CONFIG_DIR", r.configDir)
	}
	return cmd
}

// GraphQL runs `gh api graphql --input -` with {"query":..., "variables":...} on stdin and returns
// the "data" member. A response carrying GraphQL "errors" returns an error naming the first
// message.
func (r *ghGitHubReader) GraphQL(ctx context.Context, query string, variables map[string]any) (json.RawMessage, error) {
	payload, err := json.Marshal(struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables,omitempty"`
	}{
		Query:     query,
		Variables: variables,
	})
	if err != nil {
		return nil, fmt.Errorf("encode GraphQL request: %w", err)
	}

	cmd := r.command(ctx, "api", "graphql", "--input", "-")
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	trimmedOut := bytes.TrimSpace(stdout.Bytes())
	if len(trimmedOut) > 0 && json.Unmarshal(trimmedOut, &resp) == nil {
		if len(resp.Errors) > 0 {
			msg := strings.TrimSpace(resp.Errors[0].Message)
			if msg == "" {
				msg = "unknown GraphQL error"
			}
			if len(resp.Errors) > 1 {
				return nil, fmt.Errorf("gh api graphql: %s (+%d more)", msg, len(resp.Errors)-1)
			}
			return nil, fmt.Errorf("gh api graphql: %s", msg)
		}
	} else if runErr == nil {
		return nil, errors.New("gh api graphql: response is not valid JSON")
	}

	if runErr != nil {
		detail := firstLine(stderr.String())
		if detail == "" {
			detail = firstLine(stdout.String())
		}
		if detail != "" {
			return nil, fmt.Errorf("gh api graphql: %w: %s", runErr, detail)
		}
		return nil, fmt.Errorf("gh api graphql: %w", runErr)
	}

	data := bytes.TrimSpace(resp.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil, errors.New("gh api graphql: response holds no data")
	}

	var rl struct {
		RateLimit *struct {
			Cost int `json:"cost"`
		} `json:"rateLimit"`
	}
	if json.Unmarshal(data, &rl) == nil && rl.RateLimit != nil && rl.RateLimit.Cost > 0 {
		r.points.Add(int64(rl.RateLimit.Cost))
	}
	return json.RawMessage(data), nil
}

// REST runs `gh api -i <path>`, parses the HTTP status line and headers, and returns the JSON body
// and the Link rel="next" path (with scheme, host, and leading slash stripped), or "" for none.
func (r *ghGitHubReader) REST(ctx context.Context, path string) (json.RawMessage, string, error) {
	if path == "" || strings.HasPrefix(path, "-") {
		return nil, "", fmt.Errorf("gh api: invalid REST path %q", path)
	}
	cmd := r.command(ctx, "api", "-i", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()

	status, headers, body, parseErr := parseHTTPResponse(stdout.Bytes())
	if parseErr != nil {
		if runErr != nil {
			detail := firstLine(stderr.String())
			if detail != "" {
				return nil, "", fmt.Errorf("gh api %s: %w: %s", path, runErr, detail)
			}
			return nil, "", fmt.Errorf("gh api %s: %w", path, runErr)
		}
		return nil, "", fmt.Errorf("gh api %s: %w", path, parseErr)
	}
	if status < 200 || status >= 300 {
		detail := firstLine(stderr.String())
		if detail != "" {
			return nil, "", fmt.Errorf("gh api %s: HTTP %d: %s", path, status, detail)
		}
		return nil, "", fmt.Errorf("gh api %s: HTTP %d", path, status)
	}
	if runErr != nil {
		detail := firstLine(stderr.String())
		if detail != "" {
			return nil, "", fmt.Errorf("gh api %s: %w: %s", path, runErr, detail)
		}
		return nil, "", fmt.Errorf("gh api %s: %w", path, runErr)
	}

	next, err := parseNextLink(headers.Values("Link"))
	if err != nil {
		return nil, "", fmt.Errorf("gh api %s: %w", path, err)
	}
	next = r.byName(next)
	trimmedBody := bytes.TrimSpace(body)
	if !json.Valid(trimmedBody) {
		return nil, "", fmt.Errorf("gh api %s: body is not valid JSON", path)
	}
	return json.RawMessage(trimmedBody), next, nil
}

// byName is path with a leading repositories/<id>/, the spelling of GitHub's next links, written
// as repos/<owner>/<name>/ of the reader's repository: the same resource, in the spelling a pod's
// gh wrapper reads its repository from (it sends no token to a path that names a repository by its
// id). The recorder follows the next links of its own repository's reads alone.
func (r *ghGitHubReader) byName(path string) string {
	rest, ok := strings.CutPrefix(path, "repositories/")
	if !ok || r.repo == "" {
		return path
	}
	id, tail, ok := strings.Cut(rest, "/")
	if !ok || id == "" || strings.Trim(id, "0123456789") != "" {
		return path
	}
	return "repos/" + r.repo + "/" + tail
}

// dispatchCLIReader implements replay.DispatchReader by invoking `dispatch api --path <path>`.
type dispatchCLIReader struct {
	dispatchBin string
}

// Get runs `dispatch api --path <path>`, drops a leading "Left out at ..." line if present, and
// wraps replay.ErrNotFound when Dispatch answers NOT_FOUND.
func (r *dispatchCLIReader) Get(ctx context.Context, path string) (json.RawMessage, error) {
	if path == "" || strings.HasPrefix(path, "-") {
		return nil, fmt.Errorf("dispatch api: invalid path %q", path)
	}
	bin := r.dispatchBin
	if bin == "" {
		bin = "dispatch"
	}
	cmd := exec.CommandContext(ctx, bin, "api", "--path", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if isNotFoundError(msg) {
			return nil, fmt.Errorf("dispatch api %s: %w: %s", path, replay.ErrNotFound, firstLine(msg))
		}
		if msg != "" {
			return nil, fmt.Errorf("dispatch api %s: %w: %s", path, runErr, firstLine(msg))
		}
		return nil, fmt.Errorf("dispatch api %s: %w", path, runErr)
	}

	body := bytes.TrimSpace(stripLeftOutLine(stdout.Bytes()))
	if !json.Valid(body) {
		return nil, fmt.Errorf("dispatch api %s: response is not valid JSON", path)
	}
	return json.RawMessage(body), nil
}

// parseHTTPResponse parses the status line, headers, and body emitted by `gh api -i`, skipping any
// interim 1xx header blocks.
func parseHTTPResponse(raw []byte) (int, http.Header, []byte, error) {
	rem := raw
	for {
		head, body, ok := splitHeaderBody(rem)
		if !ok {
			return 0, nil, nil, errors.New("missing HTTP header separator")
		}
		lines := splitLines(head)
		if len(lines) == 0 {
			return 0, nil, nil, errors.New("empty HTTP status line")
		}
		status, err := parseStatusLine(lines[0])
		if err != nil {
			return 0, nil, nil, err
		}
		if status >= 100 && status < 200 {
			rem = body
			continue
		}
		headers := make(http.Header, len(lines)-1)
		for _, line := range lines[1:] {
			if line == "" {
				continue
			}
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			headers.Add(strings.TrimSpace(k), strings.TrimSpace(v))
		}
		return status, headers, body, nil
	}
}

func splitHeaderBody(raw []byte) (head, body []byte, ok bool) {
	crlf := bytes.Index(raw, []byte("\r\n\r\n"))
	lf := bytes.Index(raw, []byte("\n\n"))
	switch {
	case crlf >= 0 && (lf < 0 || crlf < lf):
		return raw[:crlf], raw[crlf+4:], true
	case lf >= 0:
		return raw[:lf], raw[lf+2:], true
	default:
		return nil, nil, false
	}
}

func splitLines(raw []byte) []string {
	s := strings.ReplaceAll(string(raw), "\r\n", "\n")
	return strings.Split(s, "\n")
}

func parseStatusLine(line string) (int, error) {
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return 0, fmt.Errorf("malformed HTTP status line %q", line)
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil || code < 100 || code > 999 {
		return 0, fmt.Errorf("malformed HTTP status code in %q", line)
	}
	return code, nil
}

// parseNextLink extracts the rel="next" target from RFC 8288 Link header values and returns its
// path and query with scheme, host, and leading slash stripped.
func parseNextLink(values []string) (string, error) {
	for _, value := range values {
		rem := value
		for {
			start := strings.IndexByte(rem, '<')
			if start < 0 {
				break
			}
			rem = rem[start+1:]
			end := strings.IndexByte(rem, '>')
			if end < 0 {
				break
			}
			target := strings.TrimSpace(rem[:end])
			rem = rem[end+1:]
			// Parameters run up to the next comma outside quotes, or end of header.
			params, rest := cutLinkParams(rem)
			rem = rest
			if linkHasRelNext(params) {
				u, err := url.Parse(target)
				if err != nil {
					return "", fmt.Errorf("parse Link next URL: %w", err)
				}
				return strings.TrimPrefix(u.RequestURI(), "/"), nil
			}
		}
	}
	return "", nil
}

func cutLinkParams(s string) (params, rest string) {
	inQuote := false
	for i := range len(s) {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case ',':
			if !inQuote {
				return s[:i], s[i+1:]
			}
		}
	}
	return s, ""
}

func linkHasRelNext(params string) bool {
	for part := range strings.SplitSeq(params, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "rel") {
			continue
		}
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"`)
		for rel := range strings.FieldsSeq(v) {
			if strings.EqualFold(rel, "next") {
				return true
			}
		}
	}
	return false
}

// stripLeftOutLine drops a leading line starting with "Left out at " that historical `dispatch`
// reads emit before their JSON body.
func stripLeftOutLine(raw []byte) []byte {
	const prefix = "Left out at "
	if !bytes.HasPrefix(raw, []byte(prefix)) {
		return raw
	}
	if idx := bytes.IndexByte(raw, '\n'); idx >= 0 {
		return raw[idx+1:]
	}
	return nil
}

func isNotFoundError(msg string) bool {
	for line := range strings.SplitSeq(msg, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "NOT_FOUND:") {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if line, _, ok := strings.Cut(s, "\n"); ok {
		return strings.TrimSpace(line)
	}
	return s
}

// withEnvVar returns a copy of env with key=value set, replacing any existing entry for key.
func withEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, prefix+value)
}
