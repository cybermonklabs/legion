package busy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeJob struct {
	Name       string `json:"name"`
	RunnerName string `json:"runner_name"`
	CreatedAt  string `json:"created_at"`
	StartedAt  string `json:"started_at"`
}

// fakeAPI answers the jobs route of run 77, attempt 2, with pages of jobs, and records each path
// it was asked.
func fakeAPI(t *testing.T, pages [][]fakeJob, asked *[]string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked = append(*asked, r.URL.RequestURI())
		if r.URL.Path != "/repos/acme/repo/actions/runs/77/attempts/2/jobs" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		page := 1
		if value := r.URL.Query().Get("page"); value != "" {
			if _, err := fmt.Sscan(value, &page); err != nil {
				t.Errorf("read page %q: %v", value, err)
				http.Error(w, "invalid page", http.StatusBadRequest)
				return
			}
		}
		if page < len(pages) {
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?per_page=100&page=%d>; rel="next"`, srv.URL, r.URL.Path, page+1))
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"jobs": pages[page-1]}); err != nil {
			t.Errorf("write jobs response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func query(srv *httptest.Server, runner string) Query {
	return Query{API: srv.URL, Token: "secret", Repo: "acme/repo", RunID: "77", Attempt: "2", Runner: runner}
}

func TestBusyReadsThisRunnersJobWait(t *testing.T) {
	var asked []string
	srv := fakeAPI(t, [][]fakeJob{
		{{Name: "changes", RunnerName: "GitHub Actions 1", CreatedAt: "2026-11-29T10:00:00Z", StartedAt: "2026-11-29T10:00:05Z"}},
		{{Name: "lint / lint", RunnerName: "GitHub Actions 9", CreatedAt: "2026-11-29T10:01:00Z", StartedAt: "2026-11-29T10:08:12Z"}},
	}, &asked)
	job, err := Read(context.Background(), srv.Client(), query(srv, "GitHub Actions 9"))
	if err != nil {
		t.Fatal(err)
	}
	if job.Wait() != 7*time.Minute+12*time.Second {
		t.Fatalf("Wait = %v, want 7m12s", job.Wait())
	}
	if want := time.Date(2026, 11, 29, 10, 8, 12, 0, time.UTC); !job.Started.Equal(want) {
		t.Fatalf("Started = %v, want %v", job.Started, want)
	}
	if len(asked) != 2 || !strings.Contains(asked[0], "per_page=100") {
		t.Fatalf("asked %v, want two pages of per_page=100", asked)
	}
}

func TestBusyReadOfARefusedCallIsAnError(t *testing.T) {
	var asked []string
	srv := fakeAPI(t, [][]fakeJob{{}}, &asked)
	q := query(srv, "GitHub Actions 9")
	q.Token = "wrong"
	_, err := Read(context.Background(), srv.Client(), q)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want one naming the status 401", err)
	}
}

func TestBusyReadWithNoJobOfThisRunnerIsAnError(t *testing.T) {
	var asked []string
	srv := fakeAPI(t, [][]fakeJob{{{Name: "changes", RunnerName: "GitHub Actions 1", CreatedAt: "2026-11-29T10:00:00Z", StartedAt: "2026-11-29T10:00:05Z"}}}, &asked)
	_, err := Read(context.Background(), srv.Client(), query(srv, "GitHub Actions 9"))
	if err == nil || !strings.Contains(err.Error(), "GitHub Actions 9") {
		t.Fatalf("err = %v, want one naming the runner", err)
	}
}

func TestFromEnvNeedsEveryValue(t *testing.T) {
	env := map[string]string{
		"GITHUB_API_URL": "https://api.example", "GH_TOKEN": "t", "GITHUB_REPOSITORY": "acme/repo",
		"GITHUB_RUN_ID": "77", "GITHUB_RUN_ATTEMPT": "2", "RUNNER_NAME": "GitHub Actions 9",
	}
	q, ok := FromEnv(func(k string) string { return env[k] })
	if !ok || q != (Query{API: "https://api.example", Token: "t", Repo: "acme/repo", RunID: "77", Attempt: "2", Runner: "GitHub Actions 9"}) {
		t.Fatalf("FromEnv = %+v, %v", q, ok)
	}
	delete(env, "RUNNER_NAME")
	if _, ok := FromEnv(func(k string) string { return env[k] }); ok {
		t.Fatal("FromEnv without RUNNER_NAME says it can read the wait")
	}
	env["RUNNER_NAME"] = "r"
	delete(env, "GITHUB_API_URL")
	if q, ok := FromEnv(func(k string) string { return env[k] }); !ok || q.API != "https://api.github.com" {
		t.Fatalf("FromEnv without GITHUB_API_URL = %+v, %v; want api.github.com", q, ok)
	}
}

// fakeProcess is one process of a fake /proc: its comm, its parent and its start in clock ticks
// since boot.
type fakeProcess struct {
	comm  string
	ppid  int
	start int64
}

// fakeProc writes a /proc tree: the boot time in stat, and each process's stat line, whose start
// is the 20th field after the comm, as Linux writes it.
func fakeProc(t *testing.T, btime int64, procs map[int]fakeProcess) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte(fmt.Sprintf("cpu  1 2 3\nbtime %d\nprocesses 9\n", btime)), 0o644); err != nil {
		t.Fatal(err)
	}
	for pid, p := range procs {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf("%d (%s) S %d 0 0 0 0 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, p.comm, p.ppid, p.start)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestWorkerStartIsTheRunnerWorkersStartAmongTheParents: the job started when its Runner.Worker
// did, read as gh-read.sh's _gh_read_deadline reads it, past a comm that holds spaces and a ")".
func TestWorkerStartIsTheRunnerWorkersStartAmongTheParents(t *testing.T) {
	root := fakeProc(t, 1_764_400_000, map[int]fakeProcess{
		10: {comm: "quality", ppid: 9, start: 50_000},
		9:  {comm: "bash) a (b", ppid: 8, start: 40_000},
		8:  {comm: "Runner.Worker", ppid: 1, start: 30_000},
	})
	got, err := WorkerStart(root, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Unix(1_764_400_000+300, 0); !got.Equal(want) {
		t.Fatalf("WorkerStart = %v, want %v: boot time plus 30,000 ticks of 1/100 s", got, want)
	}
}

func TestWorkerStartWithNoRunnerWorkerIsAnError(t *testing.T) {
	root := fakeProc(t, 1_764_400_000, map[int]fakeProcess{
		10: {comm: "quality", ppid: 9, start: 50_000},
		9:  {comm: "bash", ppid: 1, start: 40_000},
	})
	if _, err := WorkerStart(root, 10); err == nil || !strings.Contains(err.Error(), "Runner.Worker") {
		t.Fatalf("err = %v, want one naming Runner.Worker", err)
	}
}
