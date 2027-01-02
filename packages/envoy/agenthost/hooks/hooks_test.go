package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
)

type fixture struct {
	Name     string               `json:"name"`
	Host     agentsession.Harness `json:"host"`
	Args     []string             `json:"args"`
	Input    json.RawMessage      `json:"input"`
	Env      map[string]string    `json:"env"`
	Files    map[string]string    `json:"files"`
	Output   string               `json:"stdout"`
	EnvFile  string               `json:"env_file"`
	Exit     int                  `json:"exit"`
	Repeats  int                  `json:"repeats"`
	Response json.RawMessage      `json:"response"`
	Updates  map[string]*string   `json:"updates"`
}

func TestMain(m *testing.M) {
	if len(os.Args) >= 4 && os.Args[1] == "hook" {
		end := len(os.Args) - 2
		if os.Args[end] != "--host" {
			os.Exit(2)
		}
		if err := Run(context.Background(), os.Args[2:end], agentsession.Harness(os.Args[end+1]), os.LookupEnv, os.Stdin, os.Stdout, os.Stderr, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fixtureRows(t *testing.T, name string) []fixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []fixture
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no fixture rows")
	}
	return rows
}

type rig struct {
	root       string
	row        fixture
	base       string
	pid        string
	started    string
	executable string
	now        time.Time
}

func hookRig(t *testing.T, row fixture, base string) rig {
	t.Helper()
	r := rig{root: t.TempDir(), row: row, base: base, pid: fmt.Sprint(os.Getpid()), now: time.Now()}
	r.started = processStarted(t.Context(), os.Getpid())
	r.executable, _ = os.Executable()
	for _, name := range []string{"home", "project", "claude", "codex"} {
		if err := os.MkdirAll(r.path(name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range row.Files {
		path := r.path(name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(r.expand(body)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r rig) expand(s string) string {
	return strings.NewReplacer("@ROOT@", r.root, "@DISPATCH@", r.base, "@PID@", r.pid, "@AT@", jsTime(r.now.Add(-5*time.Minute)), "@READ_AT@", jsTime(r.now), "@STARTED@", r.started, "@EXECUTABLE@", r.executable).Replace(s)
}

func (r rig) path(s string) string { return filepath.Join(r.root, r.expand(s)) }

func (r rig) call(t *testing.T, input []byte) (stdout, stderr string, exit int, elapsed time.Duration) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"hook"}, r.row.Args...)
	args = append(args, "--host", string(r.row.Host))
	command := exec.Command(bin, args...)
	command.Dir = r.path("project")
	command.Env = []string{"HOME=" + r.path("home"), "DISPATCH_STATE_DIR=" + r.path("state"), "PATH=" + os.Getenv("PATH")}
	for key, value := range r.row.Env {
		command.Env = append(command.Env, key+"="+r.expand(value))
	}
	command.Stdin = bytes.NewBufferString(r.expand(string(input)))
	var out, diag bytes.Buffer
	command.Stdout, command.Stderr = &out, &diag
	began := time.Now()
	if err := command.Run(); err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			exit = e.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	return out.String(), diag.String(), exit, time.Since(began)
}

func (r rig) check(t *testing.T) (string, time.Duration) {
	t.Helper()
	out, diag, exit, elapsed := r.call(t, r.row.Input)
	if exit != r.row.Exit || out != r.expand(r.row.Output) {
		t.Errorf("stdout = %q, exit = %d\nwant %q, exit %d\nstderr = %s", out, exit, r.expand(r.row.Output), r.row.Exit, diag)
	}
	if !strings.Contains(diag, "elapsed_ms=") {
		t.Errorf("hook timing missing from stderr: %q", diag)
	}
	return diag, elapsed
}

func TestHookParity(t *testing.T) {
	for _, row := range fixtureRows(t, "parity") {
		t.Run(row.Name, func(t *testing.T) {
			base := ""
			if row.Response != nil {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(row.Response)
				}))
				t.Cleanup(server.Close)
				base = server.URL
			}
			r := hookRig(t, row, base)
			for range max(1, row.Repeats) {
				r.check(t)
			}
			if envFile := row.Env["CLAUDE_ENV_FILE"]; envFile != "" {
				data, err := os.ReadFile(r.expand(envFile))
				if err != nil || string(data) != r.expand(row.EnvFile) {
					t.Errorf("CLAUDE_ENV_FILE = %q (%v), want %q", data, err, r.expand(row.EnvFile))
				}
			}
			for path, want := range row.Updates {
				data, err := os.ReadFile(r.path(path))
				if want == nil {
					if !os.IsNotExist(err) {
						t.Errorf("%s still exists (%v)", path, err)
					}
				} else if err != nil || string(data) != r.expand(*want) {
					t.Errorf("%s = %q (%v), want %q", path, data, err, r.expand(*want))
				}
			}
		})
	}
}

func TestAnswersInTime(t *testing.T)  { checkAnswers(t, "answers-in-time", false) }
func TestAnswersTimeout(t *testing.T) { checkAnswers(t, "answers-timeout", true) }

func checkAnswers(t *testing.T, name string, slow bool) {
	t.Helper()
	rows := fixtureRows(t, name)
	if len(rows) != 1 {
		t.Fatal("expected one answers row")
	}
	row := rows[0]
	var wanted struct {
		Session string `json:"session_id"`
	}
	if err := json.Unmarshal(row.Input, &wanted); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	var response []byte
	var state string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		target := "/api/v1/agents/" + wanted.Session + "/answers"
		if req.Method != "GET" || req.URL.Path != target || req.Header.Get("Authorization") != "Bearer hook-fixture" {
			t.Errorf("Dispatch request = %s %s with configured bearer %t", req.Method, req.URL.Path, req.Header.Get("Authorization") == "Bearer hook-fixture")
		}
		n := requests.Add(1)
		if slow && n == 1 {
			select {
			case <-time.After(2 * time.Second):
			case <-req.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if slow && n == 2 {
			held, err := os.ReadFile(filepath.Join(state, "answers-refresh.lock"))
			pid, parseErr := strconv.Atoi(strings.TrimSpace(string(held)))
			if err != nil || parseErr != nil || pid == os.Getpid() || !processExists(pid) {
				t.Errorf("detached reader requested Dispatch without its own lock: %q (%v)", held, err)
			}
		}
		_, _ = w.Write(response)
	}))
	t.Cleanup(server.Close)
	r := hookRig(t, row, server.URL)
	state = r.path(filepath.Join("state", "sessions", wanted.Session))
	response = []byte(r.expand(string(row.Response)))
	_, elapsed := r.check(t)
	t.Logf("start-to-exit %s", elapsed)
	if elapsed > 800*time.Millisecond {
		t.Errorf("answers hook took %s", elapsed)
	}
	if !slow {
		if n := requests.Load(); n != 1 {
			t.Fatalf("made %d requests, want one", n)
		}
		return
	}
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		_, ended := os.Stat(filepath.Join(state, "answers-refresh.json"))
		_, locked := os.Stat(filepath.Join(state, "answers-refresh.lock"))
		if ended == nil && os.IsNotExist(locked) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := requests.Load(); n != 2 {
		t.Fatalf("made %d requests, want the original and the detached refresh", n)
	}
	if _, err := os.Stat(filepath.Join(state, "answers-refresh.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "answers-refresh.lock")); !os.IsNotExist(err) {
		t.Fatalf("refresh lock remained: %v", err)
	}
	cache, err := os.ReadFile(filepath.Join(state, "answers.json"))
	if err != nil || !strings.Contains(string(cache), "Use the second option.") {
		t.Fatalf("refreshed answers cache lacks the live answer (%v)", err)
	}
}

func TestHookTiming(t *testing.T) {
	if os.Getenv("AGENT_HOST_HOOK_TIMING") != "1" {
		t.Skip("set AGENT_HOST_HOOK_TIMING=1 to time 200 processes per hook")
	}
	fixtureByHook := map[string]string{
		"session-hook":       "claude-open-asks-with-exports",
		"session-title-hook": "claude-title-chosen",
		"prompt-notice-hook": "claude-prompt-notice",
		"codex-hook":         "codex-start-dispatch",
		"codex-prompt-hook":  "codex-prompt-status-only",
		"codex-tool-hook":    "codex-post-tool-byte-bound",
	}
	seen := make(map[string]bool)
	rows := append(fixtureRows(t, "parity"), fixtureRows(t, "answers-in-time")...)
	for _, row := range rows {
		name := row.Args[0]
		if row.Name == "answers-in-time" {
			name = "session-hook-answers"
		} else if fixtureByHook[name] != row.Name {
			continue
		}
		seen[name] = true
		t.Run(name, func(t *testing.T) {
			base := ""
			if row.Response != nil {
				response := row.Response
				if row.Name == "answers-in-time" {
					now := time.Now()
					response = []byte(strings.NewReplacer("@AT@", jsTime(now.Add(-5*time.Minute)), "@READ_AT@", jsTime(now)).Replace(string(response)))
					row.Output = strings.ReplaceAll(row.Output, "@AT@", jsTime(now.Add(-5*time.Minute)))
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(response)
				}))
				t.Cleanup(server.Close)
				base = server.URL
			}
			times := make([]time.Duration, 200)
			for i := range times {
				r := hookRig(t, row, base)
				_, times[i] = r.check(t)
			}
			slices.Sort(times)
			p99 := times[197]
			t.Logf("fixture=%s n=%d p99=%s max=%s", row.Name, len(times), p99, times[199])
			if p99 > 800*time.Millisecond {
				t.Errorf("p99 %s exceeds 800 ms", p99)
			}
		})
	}
	if len(seen) != len(fixtureByHook)+1 {
		t.Fatalf("timed %d cases, want the six bundles and the separate answers mode", len(seen))
	}
}

func TestHookRejectsMalformedInput(t *testing.T) {
	for _, row := range fixtureRows(t, "parity") {
		t.Run(row.Name, func(t *testing.T) {
			r := hookRig(t, row, "")
			out, diag, code, _ := r.call(t, []byte(`{"session_id":37} {}`))
			if out != "" || !strings.Contains(diag, "input") || code == 2 {
				t.Fatalf("undecodable input yielded stdout %q, stderr %q, exit %d", out, diag, code)
			}
		})
	}
}
