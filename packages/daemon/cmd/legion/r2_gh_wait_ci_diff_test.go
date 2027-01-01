package main

// Tester round 2 (INFRA-3663 agent-event-wait): the outcome of `legion gh wait-ci` for each listener answer, printed
// as one table so the same test at the stack base and at the head can be compared. It fails on purpose to print the
// table. Scratch only; not for delivery.

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestR2GhWaitCIOutcomeTable(t *testing.T) {
	const head = "1234567890abcdef1234567890abcdef12345678"
	const settled = `{"kind":"checks","repo":"example/repo","number":"42","sha":"1234567890abcdef1234567890abcdef12345678","check_runs":[{"name":"test","id":12,"conclusion":"failure"}],"failed":{"count":1}}`
	const stopped = `{"kind":"checks","repo":"example/repo","number":"42","sha":"1234567890abcdef1234567890abcdef12345678","check_runs":[{"name":"test","id":12,"conclusion":"cancelled"}],"cancelled":{"count":1}}`
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	rows := []struct {
		name     string
		handler  http.HandlerFunc
		url      func(string) string
		dispatch string
		args     []string
	}{
		{name: "200 settled", handler: answer(200, settled)},
		{name: "200 cancelled", handler: answer(200, stopped)},
		{name: "200 wrong head", handler: answer(200, strings.Replace(settled, head, strings.Repeat("a", 40), 1))},
		{name: "200 empty", handler: answer(200, "")},
		{name: "200 not json", handler: answer(200, "not json")},
		{name: "200 oversized", handler: answer(200, settled+strings.Repeat(" ", 8<<20))},
		{name: "408", handler: answer(408, `{"error":"no matching settlement before the deadline"}`)},
		{name: "401 credential_expired", handler: answer(401, `{"code":"credential_expired","error":"x"}`)},
		{name: "401 other", handler: answer(401, `{"error":"Envoy credential no longer authorizes this wait"}`)},
		{name: "400", handler: answer(400, `{"error":"bad"}`)},
		{name: "403", handler: answer(403, `{"error":"forbidden"}`)},
		{name: "404", handler: answer(404, `{"error":"not found"}`)},
		{name: "410", handler: answer(410, `{"error":"gone"}`)},
		{name: "500", handler: answer(500, "")},
		{name: "503 check_wait_unavailable", handler: answer(503, `{"code":"check_wait_unavailable","error":"check subscription unavailable"}`)},
		{name: "503 listener_stopping", handler: answer(503, `{"code":"listener_stopping","error":"check subscription unavailable"}`)},
		{name: "302", handler: func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound) }},
		{name: "answer after the deadline", args: []string{"--timeout", "1s"}, handler: func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(1300 * time.Millisecond):
				fmt.Fprint(w, settled)
			case <-r.Context().Done():
			}
		}},
		{name: "body stalls past the deadline", args: []string{"--timeout", "1s"}, handler: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(200)
			fmt.Fprint(w, settled[:20])
			w.(http.Flusher).Flush()
			select {
			case <-time.After(5 * time.Second):
				fmt.Fprint(w, settled[20:])
			case <-r.Context().Done():
			}
		}},
		{name: "connection refused", handler: answer(200, settled), url: func(string) string { return "http://127.0.0.1:1" }},
		{name: "ENVOY_URL not http", handler: answer(200, settled), url: func(string) string { return "ftp://example.com" }},
		{name: "ENVOY_URL with user", handler: answer(200, settled), url: func(u string) string { return strings.Replace(u, "http://", "http://u:p@", 1) }},
		{name: "dispatch fails", handler: answer(200, settled), dispatch: "#!/bin/sh\nexit 7\n"},
		{name: "dispatch invalid header", handler: answer(200, settled), dispatch: "#!/bin/sh\nprintf 'Cookie: x\\n'\n"},
		{name: "dispatch no authorization", handler: answer(200, settled), dispatch: "#!/bin/sh\nprintf 'DPoP: x\\n'\n"},
		{name: "bad timeout flag", handler: answer(200, settled), args: []string{"--timeout", "soon"}},
		{name: "timeout beyond a day", handler: answer(200, settled), args: []string{"--timeout", "25h"}},
		{name: "short sha", handler: answer(200, settled), args: []string{"--sha", "1234567"}},
	}
	var table strings.Builder
	for _, row := range rows {
		var seen []string
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			keys := make([]string, 0, len(query))
			for key := range query {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			_, timeoutErr := time.ParseDuration(query.Get("timeout"))
			_, deadlineErr := time.Parse(time.RFC3339Nano, query.Get("deadline"))
			seen = append(seen, fmt.Sprintf("%s %s keys=%v repo=%s pr=%s sha=%s timeout_ok=%t deadline_ok=%t auth=%q dpop=%q",
				r.Method, r.URL.Path, keys, query.Get("repo"), query.Get("pr"), query.Get("sha"), timeoutErr == nil, deadlineErr == nil,
				r.Header.Get("Authorization"), r.Header.Get("DPoP")))
			row.handler(w, r)
		}))
		dir := t.TempDir()
		dispatch := row.dispatch
		if dispatch == "" {
			dispatch = "#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "dispatch"), []byte(dispatch), 0700); err != nil {
			t.Fatal(err)
		}
		gh := filepath.Join(dir, "gh")
		called := filepath.Join(dir, "gh-called")
		if err := os.WriteFile(gh, []byte("#!/bin/sh\ntouch -- \"$R2_WAIT_CI_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
			t.Fatal(err)
		}
		envoyURL := listener.URL
		if row.url != nil {
			envoyURL = row.url(listener.URL)
		}
		t.Setenv("ENVOY_URL", envoyURL)
		t.Setenv("LEGION_GH_PATH", gh)
		t.Setenv("R2_WAIT_CI_GH_CALLED", called)
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		args := []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", head, "--timeout", "3s"}
		args = append(args, row.args...)
		var stdout, stderr bytes.Buffer
		start := time.Now()
		code := runGh(t.Context(), args, &stdout, &stderr)
		took := time.Since(start)
		listener.Close()
		_, ghErr := os.Stat(called)
		out := stdout.String()
		if len(out) > 300 {
			out = fmt.Sprintf("%s...(%d bytes)", out[:300], len(out))
		}
		errText := strings.ReplaceAll(stderr.String(), listener.URL, "LISTENER")
		fmt.Fprintf(&table, "ROW %s | exit=%d | took_bucket=%s | gh_called=%t | stdout=%q | stderr=%q | requests=%q\n",
			row.name, code, (took / (500 * time.Millisecond) * 500 * time.Millisecond).String(), ghErr == nil, out, errText, seen)
	}
	t.Errorf("R2 TABLE BEGIN\n%sR2 TABLE END", table.String())
}
