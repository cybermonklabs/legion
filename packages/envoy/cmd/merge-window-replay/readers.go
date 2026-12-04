package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/replay"
	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/serverwait"
)

const (
	defaultReadTimeout = 2 * time.Minute
	// childWaitDelay bounds how long exec.Cmd.Wait waits for stdout/stderr pipes to close after
	// a child exits or is killed (for example if a grandchild escaped its process group).
	childWaitDelay = 5 * time.Second
	// rateLimitWaits is how many times one read of the GitHub reader waits out GitHub's rate limit
	// before it answers GitHub's refusal.
	rateLimitWaits = 3
	// rateLimitResetMargin is how long past a spent limit's reset the GitHub reader reads again.
	rateLimitResetMargin = 5 * time.Second
	// rateLimitPause is how long the GitHub reader waits after a refusal for a limit
	// `gh api rate_limit` shows no future reset of: a secondary limit, or a limit already reset.
	rateLimitPause = time.Minute
)

// ghGitHubReader implements replay.GitHubReader by invoking `gh api` so no token is ever read,
// stored, logged, or placed on a command line by merge-window-replay. A read GitHub refuses for its
// rate limit waits for the limit and is sent again (waitOutRateLimit); the read cache, which wraps
// this reader, answers a cached read with no wait.
type ghGitHubReader struct {
	ghBin       string
	repo        string
	configDir   string
	readTimeout time.Duration
	points      atomic.Int64
	// log takes the line the reader logs for each wait for GitHub's rate limit.
	log *slog.Logger
	// clock is what the reader waits for GitHub's rate limit on.
	clock clock.Clock
}

// newGHGitHubReader constructs a GitHubReader for repo ("owner/name"). When ownersDir is non-empty
// and <ownersDir>/<owner> is an existing directory, gh runs with GH_CONFIG_DIR set to that
// directory.
func newGHGitHubReader(repo, ownersDir string) *ghGitHubReader {
	r := &ghGitHubReader{repo: repo, log: slog.New(slog.DiscardHandler), clock: clock.Real()}
	if ownersDir != "" {
		owner, _, ok := strings.Cut(repo, "/")
		if ok && owner != "" && owner != "." && owner != ".." && !strings.Contains(owner, `\`) {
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
		cmd.Env = append(cmd.Environ(), "GH_CONFIG_DIR="+r.configDir)
	}
	return cmd
}

// runCLI runs build(callCtx) under timeout (when > 0), placing the child in its own process group
// so a deadline or cancellation kills the whole group (including any child a wrapper script
// started). Returns an error wrapping context.DeadlineExceeded when the read timeout fires.
func runCLI(ctx context.Context, timeout time.Duration, build func(context.Context) *exec.Cmd) error {
	callCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd := build(callCtx)
	procgroup.Prepare(cmd)
	cmd.WaitDelay = childWaitDelay

	// Keep the OS thread from Start until Wait so Linux Pdeathsig follows this thread, not a
	// worker thread that exits early.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	err := cmd.Wait()
	procgroup.KillLeft(pid)
	if timeout > 0 && ctx.Err() == nil && errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("no answer within %s: %w", timeout, context.DeadlineExceeded)
	}
	return err
}

// GraphQL runs `gh api graphql --input -` with {"query":..., "variables":...} on stdin and returns
// the "data" member. A response carrying GraphQL "errors" returns an error naming the first
// message. A read GitHub refuses for a rate limit is sent again after a wait (waitOutRateLimit).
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
	var data json.RawMessage
	err = r.waitOutRateLimit(ctx, "graphql", func() (err error) {
		data, err = r.sendGraphQL(ctx, payload)
		return err
	})
	return data, err
}

// sendGraphQL sends payload once to `gh api graphql --input -` and returns the "data" member.
func (r *ghGitHubReader) sendGraphQL(ctx context.Context, payload []byte) (json.RawMessage, error) {
	var stdout, stderr bytes.Buffer
	runErr := runCLI(ctx, r.readTimeout, func(callCtx context.Context) *exec.Cmd {
		cmd := r.command(callCtx, "api", "graphql", "--input", "-")
		cmd.Stdin = bytes.NewReader(payload)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		return cmd
	})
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

	data := resp.Data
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
	return data, nil
}

// REST runs `gh api -i <path>`, parses the HTTP status line and headers, and returns the JSON body
// and the Link rel="next" path (with scheme, host, and leading slash stripped), or "" for none. A
// read GitHub refuses for a rate limit is sent again after a wait (waitOutRateLimit).
func (r *ghGitHubReader) REST(ctx context.Context, path string) (json.RawMessage, string, error) {
	if path == "" || strings.HasPrefix(path, "-") {
		return nil, "", fmt.Errorf("gh api: invalid REST path %q", path)
	}
	var body json.RawMessage
	var next string
	err := r.waitOutRateLimit(ctx, "core", func() (err error) {
		body, next, err = r.sendREST(ctx, path)
		return err
	})
	return body, next, err
}

// sendREST sends one `gh api -i <path>` and returns the JSON body and the next page's path.
func (r *ghGitHubReader) sendREST(ctx context.Context, path string) (json.RawMessage, string, error) {
	var stdout, stderr bytes.Buffer
	runErr := runCLI(ctx, r.readTimeout, func(callCtx context.Context) *exec.Cmd {
		cmd := r.command(callCtx, "api", "-i", path)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		return cmd
	})
	status, headers, body, parseErr := parseHTTPResponse(stdout.Bytes())
	if parseErr != nil {
		if runErr != nil {
			return nil, "", ghRunError("gh api "+path, runErr, stderr.String())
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
		return nil, "", ghRunError("gh api "+path, runErr, stderr.String())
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

// waitOutRateLimit calls send, and calls it again after each wait for GitHub's rate limit on
// resource (waitForRateLimit) while GitHub refuses the read for a rate limit, rateLimitWaits waits
// at most. A refusal after them, and any other error, is send's error. readTimeout bounds each
// send and never a wait.
func (r *ghGitHubReader) waitOutRateLimit(ctx context.Context, resource string, send func() error) error {
	for waits := 0; ; waits++ {
		err := send()
		if err == nil || waits == rateLimitWaits || !isRateLimitRefusal(err) {
			return err
		}
		if err := r.waitForRateLimit(ctx, resource); err != nil {
			return err
		}
	}
}

// waitForRateLimit waits for GitHub's rate limit on resource ("graphql" or "core") after GitHub
// refused a read for a rate limit. It reads `gh api rate_limit`, which GitHub does not count against
// the limit: where resource has no points remaining and its reset is ahead, it waits until the
// reset, serverwait.MaxWait at most, plus rateLimitResetMargin; otherwise (a secondary limit, a
// limit already reset, or a rate_limit read that failed) it waits rateLimitPause. It logs the wait
// in one line at INFO, and returns ctx's error where ctx ends first.
func (r *ghGitHubReader) waitForRateLimit(ctx context.Context, resource string) error {
	limit, err := r.readRateLimit(ctx, resource)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	now := r.clock.Now()
	wait := rateLimitPause
	attrs := []any{"resource", resource}
	if err != nil {
		attrs = append(attrs, "error", err)
	} else {
		reset := time.Unix(limit.Reset, 0).UTC()
		attrs = append(attrs, "remaining", limit.Remaining, "reset", reset)
		if limit.Remaining == 0 && reset.After(now) {
			// The wait a server names is held to serverwait.MaxWait, the module's one rule for
			// such waits: GitHub's reset is at most an hour ahead, so a later one is a wrong
			// answer, and a wait cut to the bound costs at most one more read, which a limit
			// still in force answers with a fresh reset.
			wait = min(reset.Sub(now), serverwait.MaxWait) + rateLimitResetMargin
		}
	}
	r.log.Info("GitHub refused a read for its rate limit: waiting to send it again",
		append(attrs, "until", now.Add(wait).UTC())...)
	return r.clock.Sleep(ctx, wait)
}

// rateLimitResource is one resource of GitHub's answer to GET /rate_limit.
type rateLimitResource struct {
	Remaining int `json:"remaining"`
	// Reset is when the resource's points come back, in Unix seconds.
	Reset int64 `json:"reset"`
}

// readRateLimit runs `gh api rate_limit` and returns its resource.
func (r *ghGitHubReader) readRateLimit(ctx context.Context, resource string) (rateLimitResource, error) {
	var stdout, stderr bytes.Buffer
	runErr := runCLI(ctx, r.readTimeout, func(callCtx context.Context) *exec.Cmd {
		cmd := r.command(callCtx, "api", "rate_limit")
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		return cmd
	})
	if runErr != nil {
		return rateLimitResource{}, ghRunError("gh api rate_limit", runErr, stderr.String())
	}
	var answer struct {
		Resources map[string]rateLimitResource `json:"resources"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		return rateLimitResource{}, fmt.Errorf("gh api rate_limit: %w", err)
	}
	limit, ok := answer.Resources[resource]
	if !ok {
		return rateLimitResource{}, fmt.Errorf("gh api rate_limit: the answer names no %s resource", resource)
	}
	return limit, nil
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
	readTimeout time.Duration
}

// Get runs `dispatch api --path <path>`, which writes a read's "Left out at" line to stderr and
// none to stdout, and wraps replay.ErrNotFound when Dispatch answers NOT_FOUND.
func (r *dispatchCLIReader) Get(ctx context.Context, path string) (json.RawMessage, error) {
	if path == "" || strings.HasPrefix(path, "-") {
		return nil, fmt.Errorf("dispatch api: invalid path %q", path)
	}
	bin := r.dispatchBin
	if bin == "" {
		bin = "dispatch"
	}
	var stdout, stderr bytes.Buffer
	runErr := runCLI(ctx, r.readTimeout, func(callCtx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(callCtx, bin, "api", "--path", path)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		return cmd
	})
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

	body := bytes.TrimSpace(stdout.Bytes())
	if !json.Valid(body) {
		return nil, fmt.Errorf("dispatch api %s: response is not valid JSON", path)
	}
	return json.RawMessage(body), nil
}

// readCache stores successful GitHub and Dispatch reader answers on disk under a SHA-256 key so a
// failed recording run can be resumed without repeating reads. The directory holds a private
// repository's history: it is created 0700 and every cache file is written atomically 0600.
type readCache struct {
	dir string
	log *slog.Logger
}

func newReadCache(dir string, log *slog.Logger) (*readCache, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create read cache directory %q: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("set permissions on read cache directory %q: %w", dir, err)
	}
	return &readCache{dir: dir, log: log}, nil
}

type cacheKeyInput struct {
	Reader    string         `json:"reader"`
	Method    string         `json:"method"`
	Target    string         `json:"target"`
	Variables map[string]any `json:"variables,omitempty"`
}

// cacheEntry is one stored answer in the read cache.
// For GitHub GraphQL: Data is the raw "data" member (including rateLimit).
// For GitHub REST: Data is the body and Next is the rel="next" path.
// For Dispatch Get: Data is the JSON body, or NotFound is true with NotFoundMessage carrying the
// error text so replay.ErrNotFound answers are cached too.
type cacheEntry struct {
	Data            json.RawMessage `json:"data,omitempty"`
	Next            string          `json:"next,omitempty"`
	NotFound        bool            `json:"not_found,omitempty"`
	NotFoundMessage string          `json:"not_found_message,omitempty"`
}

func (c *readCache) pathFor(reader, method, target string, variables map[string]any) (string, error) {
	raw, err := json.Marshal(cacheKeyInput{
		Reader:    reader,
		Method:    method,
		Target:    target,
		Variables: variables,
	})
	if err != nil {
		return "", fmt.Errorf("encode cache key: %w", err)
	}
	sum := sha256.Sum256(raw)
	name := hex.EncodeToString(sum[:]) + ".json"
	return filepath.Join(c.dir, name), nil
}

func (c *readCache) load(path string) (cacheEntry, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return cacheEntry{}, false
	}
	var entry cacheEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return cacheEntry{}, false
	}
	if !entry.NotFound && !json.Valid(entry.Data) {
		return cacheEntry{}, false
	}
	return entry, true
}

func (c *readCache) store(path string, entry cacheEntry) error {
	raw, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode cache entry: %w", err)
	}
	tmp, err := os.CreateTemp(c.dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp cache file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod temp cache file: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp cache file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp cache file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("rename temp cache file: %w", err)
	}
	return nil
}

func (c *readCache) warnStore(err error) {
	c.log.Warn("failed to store read cache entry", "error", err)
}

// cachedGitHubReader wraps a replay.GitHubReader with a disk readCache. Only successful answers
// are stored; a GraphQL answer's rateLimit member is preserved intact.
type cachedGitHubReader struct {
	inner replay.GitHubReader
	cache *readCache
}

func (r *cachedGitHubReader) GraphQL(ctx context.Context, query string, variables map[string]any) (json.RawMessage, error) {
	keyPath, err := r.cache.pathFor("github", "graphql", query, variables)
	if err == nil {
		if entry, ok := r.cache.load(keyPath); ok && !entry.NotFound {
			return entry.Data, nil
		}
	}
	data, err := r.inner.GraphQL(ctx, query, variables)
	if err != nil {
		return nil, err
	}
	if keyPath != "" {
		if storeErr := r.cache.store(keyPath, cacheEntry{Data: data}); storeErr != nil {
			r.cache.warnStore(storeErr)
		}
	}
	return data, nil
}

func (r *cachedGitHubReader) REST(ctx context.Context, path string) (json.RawMessage, string, error) {
	keyPath, err := r.cache.pathFor("github", "rest", path, nil)
	if err == nil {
		if entry, ok := r.cache.load(keyPath); ok && !entry.NotFound {
			return entry.Data, entry.Next, nil
		}
	}
	body, next, err := r.inner.REST(ctx, path)
	if err != nil {
		return nil, "", err
	}
	if keyPath != "" {
		if storeErr := r.cache.store(keyPath, cacheEntry{Data: body, Next: next}); storeErr != nil {
			r.cache.warnStore(storeErr)
		}
	}
	return body, next, nil
}

// cachedDispatchReader wraps a replay.DispatchReader with a disk readCache. Successful answers and
// replay.ErrNotFound answers (stored as a not-found marker) are cached; other failures are not.
type cachedDispatchReader struct {
	inner replay.DispatchReader
	cache *readCache
}

func (r *cachedDispatchReader) Get(ctx context.Context, path string) (json.RawMessage, error) {
	keyPath, err := r.cache.pathFor("dispatch", "get", path, nil)
	if err == nil {
		if entry, ok := r.cache.load(keyPath); ok {
			if entry.NotFound {
				if entry.NotFoundMessage != "" {
					return nil, cachedNotFound(entry.NotFoundMessage)
				}
				return nil, fmt.Errorf("dispatch api %s: %w", path, replay.ErrNotFound)
			}
			return entry.Data, nil
		}
	}
	body, err := r.inner.Get(ctx, path)
	if err != nil {
		if errors.Is(err, replay.ErrNotFound) && keyPath != "" {
			if storeErr := r.cache.store(keyPath, cacheEntry{NotFound: true, NotFoundMessage: err.Error()}); storeErr != nil {
				r.cache.warnStore(storeErr)
			}
		}
		return nil, err
	}
	if keyPath != "" {
		if storeErr := r.cache.store(keyPath, cacheEntry{Data: body}); storeErr != nil {
			r.cache.warnStore(storeErr)
		}
	}
	return body, nil
}

// cachedNotFound is a not-found answer the read cache kept: its text is the error the reader
// answered, which already names replay.ErrNotFound, and it wraps replay.ErrNotFound.
type cachedNotFound string

func (e cachedNotFound) Error() string { return string(e) }
func (e cachedNotFound) Unwrap() error { return replay.ErrNotFound }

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
		status, err := parseStatusLine(lines[0])
		if err != nil {
			return 0, nil, nil, err
		}
		if status < 200 {
			rem = body
			continue
		}
		headers := make(http.Header, len(lines)-1)
		for _, line := range lines[1:] {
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

func isNotFoundError(msg string) bool {
	for line := range strings.SplitSeq(msg, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "NOT_FOUND:") {
			return true
		}
	}
	return false
}

// isRateLimitRefusal is whether err is GitHub's refusal of a read for a rate limit, whose words
// name one in any case: "API rate limit exceeded", "API rate limit already exceeded", "You have
// exceeded a secondary rate limit".
func isRateLimitRefusal(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "rate limit")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if line, _, ok := strings.Cut(s, "\n"); ok {
		return strings.TrimSpace(line)
	}
	return s
}

// ghRunError is the error of a gh run named what that failed with runErr: runErr, and the first
// line of stderr where it holds one.
func ghRunError(what string, runErr error, stderr string) error {
	if detail := firstLine(stderr); detail != "" {
		return fmt.Errorf("%s: %w: %s", what, runErr, detail)
	}
	return fmt.Errorf("%s: %w", what, runErr)
}
