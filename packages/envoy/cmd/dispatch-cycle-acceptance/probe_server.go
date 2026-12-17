package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// probeUser is the person the probe acts as, through the server's test header identity.
const probeUser = "probe@example.test"

// serverProcess is one envoy-dispatch the probe started: its address, its log, and its stop.
type serverProcess struct {
	url     string
	logPath string
	stop    func() error
}

// startServer starts binary as a scratch Dispatch server on dsn with the test hooks and env, on a
// port the kernel chose and held until the server serves on it (scripts/e2e/lib/held-port.py), and
// waits for its /healthz. Its environment is only what it names: no production Dispatch, NATS or
// cloud identity reaches it.
func startServer(ctx context.Context, binary, root, dir, dsn string, env map[string]string) (*serverProcess, error) {
	home := filepath.Join(dir, "server-home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	logPath := filepath.Join(dir, "server.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	portFile := filepath.Join(dir, "server.port")
	cmd := exec.Command("python3", filepath.Join(root, "scripts/e2e/lib/held-port.py"), "exec", "--port-file", portFile,
		"--fd-env", "DISPATCH_LISTEN_FD", "--env", "DISPATCH_PORT={port}", "--", binary)
	settings := map[string]string{"PATH": os.Getenv("PATH"), "TMPDIR": os.Getenv("TMPDIR"), "HOME": home, "XDG_CONFIG_HOME": home,
		"XDG_DATA_HOME": home, "DATABASE_URL": dsn, "DISPATCH_AGENT_TOKEN": "cycle-acceptance-probe-local-agent",
		"DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1",
		"DISPATCH_WEB_DIST": home, "DISPATCH_TEST_HOOKS": "1", "DISPATCH_NATS_DISABLED": "1"}
	for key, value := range env {
		settings[key] = value
	}
	for key, value := range settings {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Dir = home
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		return nil, err
	}
	done := make(chan struct{})
	var exit error
	go func() { exit = cmd.Wait(); _ = log.Close(); close(done) }()
	var once sync.Once
	var stopped error
	stop := func() error {
		once.Do(func() {
			select {
			case <-done:
				stopped = exit
				return
			default:
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				stopped = err
				return
			}
			select {
			case <-done:
			case <-time.After(time.Minute):
				_ = cmd.Process.Kill()
				<-done
				stopped = errors.New("the probe's server did not stop within a minute")
			}
		})
		return stopped
	}
	server := &serverProcess{logPath: logPath, stop: stop}
	err = await(ctx, 3*time.Minute, "the server's /healthz", func() (bool, error) {
		select {
		case <-done:
			return false, fmt.Errorf("the server exited: %v (see %s)", exit, logPath)
		default:
		}
		if server.url == "" {
			raw, err := os.ReadFile(portFile)
			if err != nil {
				return false, nil
			}
			port, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				return false, err
			}
			server.url = "http://127.0.0.1:" + strconv.Itoa(port)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.url+"/healthz", nil)
		if err != nil {
			return false, err
		}
		response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
		if err != nil {
			return false, nil
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK, nil
	})
	if err != nil {
		_ = stop()
		return nil, err
	}
	return server, nil
}

// await calls ready every half second until it answers true, answers an error, or within passes.
func await(ctx context.Context, within time.Duration, what string, ready func() (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for {
		ok, err := ready()
		if err != nil {
			return fmt.Errorf("wait for %s: %w", what, err)
		}
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s: not within %s", what, within)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// apiClient calls a Dispatch server's API as one person, through the header identity of a test
// server, or with a bearer token.
type apiClient struct {
	base   string
	user   string
	token  string
	client *http.Client
}

// call sends method path with query and body, JSON, and decodes a 2xx answer into out. Any other
// status is an error that names the call, its status and the answer's first bytes.
func (a apiClient) call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	target := a.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if a.user != "" {
		request.Header.Set("X-Dispatch-User", a.user)
	}
	if a.token != "" {
		request.Header.Set("Authorization", "Bearer "+a.token)
	}
	client := a.client
	if client == nil {
		client = &http.Client{Timeout: time.Minute}
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("%s %s: read the answer: %w", method, path, err)
	}
	if response.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s answered %d: %.300s", method, path, response.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: decode the answer: %w", method, path, err)
	}
	return nil
}

// searchAnswer is what the check reads of a search's answer: the id of its record.
type searchAnswer struct {
	SearchID string `json:"search_id"`
	Total    *int   `json:"total"`
}

// search runs one search of the present through GET /api/v2/search-results.
func (a apiClient) search(ctx context.Context, words, kind string, keywordsOnly bool) (searchAnswer, time.Time, error) {
	query := url.Values{"q": {words}}
	if kind != "" {
		query.Set("kind", kind)
	}
	if keywordsOnly {
		query.Set("keywords_only", "true")
	}
	at := time.Now().UTC()
	var answer searchAnswer
	err := a.call(ctx, http.MethodGet, "/api/v2/search-results", query, nil, &answer)
	if err == nil && answer.SearchID == "" {
		err = errors.New("the search's answer names no search_id")
	}
	return answer, at, err
}

// searchRecord is the part of a search record (GET /api/v1/search-records) the check reads.
type searchRecord struct {
	ID             string    `json:"id"`
	SearchedAt     time.Time `json:"searched_at"`
	Shape          string    `json:"shape"`
	Status         string    `json:"status"`
	FallbackReason *string   `json:"fallback_reason"`
	Embedder       *string   `json:"embedder"`
	KeywordsOnly   bool      `json:"keywords_only"`
	TotalUS        int64     `json:"total_us"`
	Steps          []struct {
		Name    string `json:"name"`
		US      int64  `json:"us"`
		Outcome string `json:"outcome"`
	} `json:"steps"`
}

// searchRecordsPage is one page of GET /api/v1/search-records.
type searchRecordsPage struct {
	Items []searchRecord `json:"items"`
	Total int            `json:"total"`
}

// searchRecords reads every search record from from to to, at most 24 hours apart, page by page.
func (a apiClient) searchRecords(ctx context.Context, from, to time.Time) ([]searchRecord, error) {
	var records []searchRecord
	for offset := 0; ; {
		var page searchRecordsPage
		query := url.Values{"from": {from.UTC().Format(time.RFC3339Nano)}, "to": {to.UTC().Format(time.RFC3339Nano)},
			"limit": {"500"}, "offset": {strconv.Itoa(offset)}}
		if err := a.call(ctx, http.MethodGet, "/api/v1/search-records", query, nil, &page); err != nil {
			return nil, err
		}
		records = append(records, page.Items...)
		offset += len(page.Items)
		if len(page.Items) == 0 || offset >= page.Total {
			return records, nil
		}
	}
}

// recordOf waits for the record of the search id, searched at at, which the server stores once it
// has answered.
func (a apiClient) recordOf(ctx context.Context, id string, at time.Time) (searchRecord, error) {
	var found searchRecord
	err := await(ctx, 30*time.Second, "the record of search "+id, func() (bool, error) {
		records, err := a.searchRecords(ctx, at.Add(-time.Minute), at.Add(time.Minute))
		if err != nil {
			return false, err
		}
		for _, record := range records {
			if record.ID == id {
				found = record
				return true, nil
			}
		}
		return false, nil
	})
	return found, err
}
