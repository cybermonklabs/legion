package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testport"
)

//nolint:paralleltest // workflowConfig sets process-wide executable paths.
func TestRankReaders(t *testing.T) {
	const since = "2026-12-01T14:00:00Z"
	const token = "dispatch-token"
	const old = `{"project":"A","admission":{"cap":4},"observed_at":"2026-12-01T14:01:00Z"}`
	const current = `{"project":"B","admission":{"rank":{"order":[],"readAt":null,"unread":null}},"observed_at":"` + since + `"}`
	const stale = `{"project":"B2","admission":{"rank":{"order":[]}},"observed_at":"2026-12-01T13:59:59Z"}`
	const noBlock = `{"code":"ADMISSION_BLOCK_NOT_FOUND","error":"no admission block"}`
	refusal := func(status int, code string) rankAnswer {
		return rankAnswer{status: status, body: `{"code":"` + code + `","error":"private ` + token + ` at https://dispatch.example"}`}
	}
	block := func(body string) rankAnswer { return rankAnswer{status: http.StatusOK, body: body} }
	none := rankAnswer{status: http.StatusNotFound, body: noBlock}
	set := func(project string) rankAnswer {
		return block(`{"project":"` + project + `","state_url":"https://legion.example"}`)
	}
	unset := block(`null`)
	counts := func(projects, blocks int) string {
		return fmt.Sprintf("listed %d projects with a Legion setting; read %d admission blocks; deploy time %s\n", projects, blocks, since)
	}
	for _, tc := range []struct {
		name     string
		projects []string
		answers  map[string]rankAnswer
		want     string
		code     int
	}{
		{"mixed", []string{"A", "B"}, map[string]rankAnswer{"A": block(old), "B": block(current)},
			counts(2, 2) + "A: its admission block holds no rank object\nNAMED 1\n", 1},
		{"omitted", []string{"A", "B", "C"}, map[string]rankAnswer{"A": block(old), "B": block(current), "C": none, "C daemon": set("C")},
			counts(3, 2) + "A: its admission block holds no rank object\nC: no admission block\nNAMED 2\n", 1},
		{"stale", []string{"B", "B2"}, map[string]rankAnswer{"B": block(current), "B2": block(stale)},
			counts(2, 2) + "B2: its admission block was stored at 2026-12-01T13:59:59Z, before " + since + "\nNAMED 1\n", 1},
		{"clear", []string{"B"}, map[string]rankAnswer{"B": block(current)}, counts(1, 1) + "CLEAR\n", 0},
		{"clear beside a project with no Legion setting", []string{"B", "NONE"}, map[string]rankAnswer{"B": block(current), "NONE": none, "NONE daemon": unset},
			counts(1, 1) + "CLEAR\n", 0},
		{"no_list", nil, nil, counts(0, 0) + "UNKNOWN: Dispatch listed no projects with a Legion setting\n", 3},
		{"no project has a Legion setting", []string{"NONE"}, map[string]rankAnswer{"NONE": none, "NONE daemon": unset},
			counts(0, 0) + "UNKNOWN: Dispatch listed no projects with a Legion setting\n", 3},
		{"refused", []string{"B"}, map[string]rankAnswer{"list": refusal(http.StatusForbidden, "PROJECT_SCOPE")}, "UNKNOWN: Dispatch returned HTTP 403 PROJECT_SCOPE\n", 3},
		{"the block is refused", []string{"B"}, map[string]rankAnswer{"B": refusal(http.StatusForbidden, "PROJECT_SCOPE")}, "UNKNOWN: Dispatch returned HTTP 403 PROJECT_SCOPE\n", 3},
		{"a Dispatch without the read", []string{"B"}, map[string]rankAnswer{"B": refusal(http.StatusNotFound, "NO_ROUTE")}, "UNKNOWN: Dispatch returned HTTP 404 NO_ROUTE\n", 3},
		{"the project is gone", []string{"B"}, map[string]rankAnswer{"B": refusal(http.StatusNotFound, "PROJECT_NOT_FOUND")}, "UNKNOWN: Dispatch returned HTTP 404 PROJECT_NOT_FOUND\n", 3},
		{"a 404 with no code", []string{"B"}, map[string]rankAnswer{"B": {status: http.StatusNotFound, body: "404 page not found"}}, "UNKNOWN: Dispatch returned HTTP 404\n", 3},
		{"the code of another status", []string{"B"}, map[string]rankAnswer{"B": {status: http.StatusBadGateway, body: noBlock}}, "UNKNOWN: Dispatch returned HTTP 502 ADMISSION_BLOCK_NOT_FOUND\n", 3},
		{"a redirect of the list", []string{"B"}, map[string]rankAnswer{"list": {status: http.StatusFound, location: "/sign-in"}}, "UNKNOWN: Dispatch returned HTTP 302\n", 3},
		{"a redirect of a block", []string{"B"}, map[string]rankAnswer{"B": {status: http.StatusFound, location: "/sign-in"}}, "UNKNOWN: Dispatch returned HTTP 302\n", 3},
		{"Dispatch is out after one block", []string{"B", "B2"}, map[string]rankAnswer{"B": block(current), "B2": {status: http.StatusServiceUnavailable, body: "out"}},
			"UNKNOWN: Dispatch returned HTTP 503\n", 3},
		{"the connection closes", []string{"B"}, map[string]rankAnswer{"B": {closes: true}}, "UNKNOWN: Dispatch did not answer the admission block read\n", 3},
		{"an unreadable list", []string{"B"}, map[string]rankAnswer{"list": block("sign in")}, "UNKNOWN: Dispatch returned an unreadable admission block list\n", 3},
		{"an unreadable block", []string{"B"}, map[string]rankAnswer{"B": block("sign in")}, "UNKNOWN: Dispatch returned an unreadable admission block list\n", 3},
		{"the block of another project", []string{"C"}, map[string]rankAnswer{"C": block(current)}, "UNKNOWN: Dispatch returned an unreadable admission block list\n", 3},
		{"no storage time", []string{"B"}, map[string]rankAnswer{"B": block(`{"project":"B","admission":{"rank":{"order":[]}},"observed_at":null}`)},
			counts(1, 1) + "UNKNOWN: Dispatch did not give the storage time of an admission block\n", 3},
		{"the setting cannot be read", []string{"C"}, map[string]rankAnswer{"C": none, "C daemon": {status: http.StatusServiceUnavailable, body: "out"}},
			"UNKNOWN: Dispatch returned HTTP 503\n", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := rankReadersDispatch(t, token, tc.projects, tc.answers)
			args := []string{"legion", "rank-readers", "--since", since}
			if tc.name == "clear" {
				cfg, marker := workflowConfig(t, 13370, "")
				replaceLine(t, cfg, "dispatch_url: ", "dispatch_url: "+server)
				t.Cleanup(func() {
					if _, err := os.Stat(marker); !os.IsNotExist(err) {
						t.Errorf("validation ran the GitHub App key command: stat = %v", err)
					}
				})
				args = append(args, "--config", cfg)
			} else {
				file := writeFile(t, "dispatch-token", token+"\n")
				args = append(args, "--dispatch-url", server, "--dispatch-token-file", file)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), args, &stdout, &stderr)
			if code != tc.code || stdout.String() != tc.want || stderr.Len() != 0 {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, stdout %q and no stderr", code, stdout.String(), stderr.String(), tc.code, tc.want)
			}
			if strings.Contains(stdout.String()+stderr.String(), token) {
				t.Errorf("the command printed its token: %q %q", stdout.String(), stderr.String())
			}
		})
	}
}

type rankAnswer struct {
	status         int
	body, location string
	closes         bool
}

func rankReadersDispatch(t *testing.T, token string, projects []string, answers map[string]rankAnswer) string {
	t.Helper()
	var listed []string
	for _, project := range projects {
		listed = append(listed, `{"key":"`+project+`"}`)
	}
	list, given := answers["list"]
	if !given {
		list = rankAnswer{status: http.StatusOK, body: fmt.Sprintf(`{"items":[%s],"total":%d}`, strings.Join(listed, ","), len(listed))}
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("request = %s %s, want a GET with the fixture bearer", r.Method, r.URL)
		}
		answer, known := list, r.URL.Path == "/api/v2/projects"
		for _, project := range projects {
			switch r.URL.RequestURI() {
			case "/api/internal/projects/" + project + "/admission-block":
				answer, known = answers[project]
			case "/api/v2/projects/" + project + "/legion/daemon":
				answer, known = answers[project+" daemon"]
			}
		}
		switch {
		case !known:
			t.Errorf("unexpected request %s", r.URL)
		case answer.closes:
			panic(http.ErrAbortHandler)
		case answer.location != "":
			w.Header().Set("Location", answer.location)
		}
		w.WriteHeader(max(answer.status, http.StatusOK))
		_, _ = io.WriteString(w, answer.body)
	}))
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	_ = server.Listener.Close()
	server.Listener = ln
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

func TestRankReadersRequiresDeployTime(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "2026-12-01"} {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{"legion", "rank-readers", "--since", value}, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--since must give the deploy time in RFC3339") {
			t.Errorf("--since %q: exit %d, stdout %q, stderr %q; want usage error", value, code, stdout.String(), stderr.String())
		}
	}
}
