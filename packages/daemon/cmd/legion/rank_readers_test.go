package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testport"
)

//nolint:paralleltest // workflowConfig sets process-wide executable paths.
func TestRankReaders(t *testing.T) {
	const since = "2026-12-01T14:00:00Z"
	const token = "dispatch-token"
	const old = `{"project":"A","admission":{"cap":4},"observed_at":"2026-12-01T14:01:00Z"}`
	const current = `{"project":"B","admission":{"rank":{"order":[],"readAt":null,"unread":null}},"observed_at":"` + since + `"}`
	const omitted = `{"project":"C","admission":null,"observed_at":null}`
	const stale = `{"project":"B2","admission":{"rank":{"order":[]}},"observed_at":"2026-12-01T13:59:59Z"}`
	list := func(blocks ...string) []string { return blocks }
	counts := func(projects, blocks int) string {
		return fmt.Sprintf("listed %d projects with a Legion setting; read %d admission blocks; deploy time %s\n", projects, blocks, since)
	}
	for _, tc := range []struct {
		name   string
		blocks []string
		want   string
		code   int
	}{
		{"mixed", list(old, current), counts(2, 2) + "A: its admission block holds no rank object\nNAMED 1\n", 1},
		{"omitted", list(old, current, omitted), counts(3, 2) + "A: its admission block holds no rank object\nC: no admission block\nNAMED 2\n", 1},
		{"stale", list(current, stale), counts(2, 2) + "B2: its admission block was stored at 2026-12-01T13:59:59Z, before " + since + "\nNAMED 1\n", 1},
		{"clear", list(current), counts(1, 1) + "CLEAR\n", 0},
		{"no_list", list(), counts(0, 0) + "UNKNOWN: Dispatch listed no projects with a Legion setting\n", 3},
		{"refused", nil, "UNKNOWN: Dispatch returned HTTP 403 PROJECT_SCOPE\n", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+token {
					t.Errorf("request = %s %s with %q, want a GET with the fixture bearer", r.Method, r.URL, r.Header.Get("Authorization"))
				}
				switch project, work := strings.CutPrefix(r.URL.Path, "/api/internal/projects/"); {
				case tc.name == "refused":
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `{"code":"PROJECT_SCOPE","error":"private `+token+` at https://dispatch.example"}`)
				case work && r.URL.RawQuery == "include=admission_block":
					key := strings.TrimSuffix(project, "/work")
					_, _ = io.WriteString(w, `{"project":"`+key+`","revision":1,"keys":[]`)
					for _, block := range tc.blocks {
						if strings.Contains(block, `"project":"`+key+`"`) {
							_, _ = io.WriteString(w, `,"admission_block":`+block)
						}
					}
					_, _ = io.WriteString(w, `}`)
				case r.URL.Path == "/api/v2/projects":
					_, _ = io.WriteString(w, `{"items":[{"key":"A"},{"key":"B"},{"key":"B2"},{"key":"C"},{"key":"NONE"}],"total":5}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			}))
			ln, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal(err)
			}
			_ = server.Listener.Close()
			server.Listener = ln
			server.Start()
			t.Cleanup(server.Close)
			args := []string{"legion", "rank-readers", "--since", since}
			if tc.name == "clear" {
				cfg, marker := workflowConfig(t, 13370, "")
				replaceLine(t, cfg, "dispatch_url: ", "dispatch_url: "+server.URL)
				t.Cleanup(func() {
					if _, err := os.Stat(marker); !os.IsNotExist(err) {
						t.Errorf("validation ran the GitHub App key command: stat = %v", err)
					}
				})
				args = append(args, "--config", cfg)
			} else {
				file := writeFile(t, "dispatch-token", token+"\n")
				args = append(args, "--dispatch-url", server.URL, "--dispatch-token-file", file)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), args, &stdout, &stderr)
			if code != tc.code || stdout.String() != tc.want || stderr.Len() != 0 {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, stdout %q and no stderr", code, stdout.String(), stderr.String(), tc.code, tc.want)
			}
			want := int32(6)
			if tc.name == "refused" {
				want = 1
			}
			if got := requests.Load(); got != want {
				t.Errorf("sent %d requests, want %d: the list of the projects and the work of each", got, want)
			}
		})
	}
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
