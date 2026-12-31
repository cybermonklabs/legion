//go:build testhooks

package apitest

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	SpecResultsProject    = "ACME"
	SpecResultsRepository = "example-org/example-repo"
	SpecResultsCommit     = "0123456789abcdef0123456789abcdef01234567"
	SpecResultsCheckRun   = 97
)

const (
	ProbeCheck = "probe-passes"
	BuildCheck = "build-probe-passes"
)

var SpecResultsFiles = map[string]string{
	"probe.yaml": `---
type: requirement
id: the-probe-holds
kind: behavior
text:
  - The probe test passes on each commit.
---
type: check
id: probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestP
  job: go-checks
claim: The probe test passes.
procedure_text:
  - The program runs the probe test one time.
failing_example:
  - A probe test that fails.
---
type: check
id: second-probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestQ
  job: envoy-go
claim: The second probe test passes.
procedure_text:
  - The program runs the second probe test one time.
failing_example:
  - A second probe test that fails.
---
type: check
id: matrix-probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestM
  job: m
claim: The matrix probe test passes on each leg.
procedure_text:
  - The program runs the matrix probe test on each leg.
failing_example:
  - A matrix probe test that fails on one leg.
---
type: check
id: parenthesized-probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestR
  job: foo (bar)
claim: The parenthesized probe test passes.
procedure_text:
  - The program runs the parenthesized probe test one time.
failing_example:
  - A parenthesized probe test that fails.
---
type: check
id: build-probe-passes
serves: the-probe-holds
subject: code
procedure: program
test:
  runner: go
  selector: example.com/m/p TestB
  job: build
claim: The build probe test passes on each leg.
procedure_text:
  - The program runs the build probe test on each leg.
failing_example:
  - A build probe test that fails on one leg.
`,
}

const SpecResultsWorkflowPath = ".github/workflows/spec-results.yaml"

const SpecResultsWorkflow = `name: spec-results
on: push
jobs:
  go-checks:
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  envoy-go:
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  m:
    strategy:
      matrix:
        leg: [a, b]
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  foo:
    name: foo (bar)
    runs-on: ubuntu-latest
    steps:
      - run: go test ./...
  build:
    strategy:
      matrix:
        os: [linux, "linux (arm)"]
    runs-on: ${{ matrix.os }}
    steps:
      - run: go test ./...
`

type SpecCheckRunAnswer struct {
	Name, HeadSHA string
}

type SpecGitHub struct {
	Mu             sync.Mutex
	CheckRuns      map[int64]SpecCheckRunAnswer
	Files          map[string]map[string]string
	Workflows      map[string]map[string]string
	CheckRunStatus int
	CheckRunAnswer http.HandlerFunc
	TokenAnswer    http.HandlerFunc
	TokenExpires   string
	FilesStatus    int
	WorkflowStatus int
	Truncated      bool
	Padding        int
	ListedSize     int
	CheckRunReads  int
	TreeReads      int
	BlobReads      int
	WorkflowsAsked []string
	GithubWords    string
}

func NewSpecGitHub() *SpecGitHub {
	return &SpecGitHub{
		CheckRuns: map[int64]SpecCheckRunAnswer{SpecResultsCheckRun: {Name: "go-checks", HeadSHA: SpecResultsCommit}},
		Files:     map[string]map[string]string{SpecResultsCommit: SpecResultsFiles},
		Workflows: map[string]map[string]string{SpecResultsCommit: {SpecResultsWorkflowPath: SpecResultsWorkflow}},
	}
}

func (g *SpecGitHub) Serve(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: g.Handler().ServeHTTP})
}

func (g *SpecGitHub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","checks":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if g.TokenAnswer != nil {
			g.TokenAnswer(w, r)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, cmp.Or(g.TokenExpires, "2099-01-01T00:00:00Z"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/check-runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		g.Mu.Lock()
		defer g.Mu.Unlock()
		g.CheckRunReads++
		if g.CheckRunAnswer != nil {
			g.CheckRunAnswer(w, r)
			return
		}
		if g.CheckRunStatus != 0 {
			w.WriteHeader(g.CheckRunStatus)
			fmt.Fprintf(w, `{"message":%q}`, "Server Error"+g.GithubWords)
			return
		}
		var id int64
		fmt.Sscan(r.PathValue("id"), &id)
		run, ok := g.CheckRuns[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"name":%q,"head_sha":%q,"status":"in_progress"}`, id, run.Name, run.HeadSHA)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		g.Mu.Lock()
		defer g.Mu.Unlock()
		g.TreeReads++
		if g.FilesStatus != 0 {
			w.WriteHeader(g.FilesStatus)
			fmt.Fprintf(w, `{"message":%q}`, "Server Error"+g.GithubWords)
			return
		}
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		files, ok := g.Files[commit]
		if dir != ".dispatch/spec" || !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		var entries []map[string]any
		for _, name := range slices.Sorted(maps.Keys(files)) {
			entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + commit + "-" + name, "size": cmp.Or(g.ListedSize, len(files[name]))})
		}
		for i := range g.Padding {
			entries = append(entries, map[string]any{"path": fmt.Sprintf("nested-%04d-%s", i, strings.Repeat("d", 200)), "mode": "040000", "type": "tree", "sha": fmt.Sprintf("%040d", i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": "tree-" + commit, "truncated": g.Truncated, "tree": entries})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		g.Mu.Lock()
		defer g.Mu.Unlock()
		g.BlobReads++
		commit, name, _ := strings.Cut(strings.TrimPrefix(r.PathValue("sha"), "blob-"), "-")
		content, ok := g.Files[commit][name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		g.Mu.Lock()
		defer g.Mu.Unlock()
		commit, path := r.URL.Query().Get("ref"), r.PathValue("path")
		g.WorkflowsAsked = append(g.WorkflowsAsked, commit+" "+path)
		if g.WorkflowStatus != 0 {
			w.WriteHeader(g.WorkflowStatus)
			fmt.Fprintf(w, `{"message":%q}`, "Server Error"+g.GithubWords)
			return
		}
		content, ok := g.Workflows[commit][path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		answer := map[string]any{"type": "file", "path": path, "size": len(content), "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}
		if len(content) > 1<<20 {
			answer["encoding"], answer["content"] = "none", ""
		}
		_ = json.NewEncoder(w).Encode(answer)
	})
	return mux
}

func PassOf(check string) map[string]any {
	return map[string]any{"commit": SpecResultsCommit, "check": check, "verdict": "pass", "observed": "ok  \texample.com/m/p\t0.01s"}
}

func Stored201(t *testing.T, response *httptest.ResponseRecorder) model.SpecCheckResult {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	return DecodeBody[model.SpecCheckResult](t, response)
}

type WireRunRead struct {
	Repository   string `json:"repository"`
	RunID        string `json:"run_id"`
	Attempt      int    `json:"attempt"`
	WorkflowPath string `json:"workflow_path"`
	Event        string `json:"event"`
	Outcome      string `json:"outcome"`
	ReasonCode   string `json:"reason_code"`
	Reason       string `json:"reason"`
	Results      int    `json:"results"`
	ReadAt       string `json:"read_at"`
}

type SpecRunRead struct {
	Project, Repository, Commit string
	Run, Attempt                int64
	Code, Reason                string
	Results                     int
}

func (r SpecRunRead) Outcome() string {
	if r.Code == "" {
		return "recorded"
	}
	return "refused"
}

func StoreSpecRunRead(t testing.TB, database *store.Store, read SpecRunRead) {
	t.Helper()
	SeedExec(t, database, fmt.Sprintf("the read of run %d attempt %d", read.Run, read.Attempt), `
		insert into spec_check_run_reads (repository, run_id, attempt, project_key, workflow_path, event, head_sha,
			outcome, reason_code, reason, results)
		values ($1, $2, $3, $4, '.github/workflows/ci-results-push.yaml', 'push', $5, $6, nullif($7, ''), nullif($8, ''), $9)`,
		read.Repository, read.Run, read.Attempt, read.Project, read.Commit, read.Outcome(), read.Code, read.Reason, read.Results)
}
