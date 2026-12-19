package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
)

// gitHubCallKinds is the caller kind of each call to GitHub a Counter told it of
// (githubrate.Counter.SetRecorder): how many calls the row that runs made under each kind, and how
// many calls it was told of in all.
type gitHubCallKinds struct {
	mu       sync.Mutex
	row      map[string]int
	recorded int
}

func (k *gitHubCallKinds) record(call githubrate.Call) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.row[call.Caller]++
	k.recorded++
}

// take answers the row's calls by kind, and starts the next row's count.
func (k *gitHubCallKinds) take() map[string]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	row := k.row
	k.row = map[string]int{}
	return row
}

// rowTotal is how many calls the row that runs made so far.
func (k *gitHubCallKinds) rowTotal() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	total := 0
	for _, count := range k.row {
		total += count
	}
	return total
}

// total is how many calls the Counter told of in all.
func (k *gitHubCallKinds) total() int64 {
	k.mu.Lock()
	defer k.mu.Unlock()
	return int64(k.recorded)
}

// censusGrants stands in for the merge bot's session at the secrets broker: each profile's grant
// is a placeholder, which the census's fake GitHub takes as it takes any token.
type censusGrants struct{}

func (censusGrants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	return brokertokens.Grant{Profile: profile, Placeholder: "census-placeholder-" + profile}, nil
}

// The CI-results runs of the rows that drive the reader of CI-results runs (delivery.CIResults):
// ciResultsRepo is the default repository of the seeded project CIR, ciResultsPushRun the completed
// push run of ci-results-push.yaml the GitHub intake reads, ciResultsScheduledRun the completed
// scheduled run of ci-results.yaml, the one run the CI reconcile pass lists, both at ciResultsHead,
// and ciResultsJob and ciResultsArtifact the scheduled run's go-checks job and its report.
const (
	ciResultsRepo         = "acme/ciresults"
	ciResultsHead         = "7100710071007100710071007100710071007100"
	ciResultsPushRun      = 7101
	ciResultsScheduledRun = 7102
	ciResultsJob          = 601
	ciResultsArtifact     = 7102001
)

// The staging the merge_bot_staging_readiness row seeds: one push to stagingRef, whose run
// stagingRun ciResultsGitHub answers completed and red at stagingSHA.
const (
	stagingRepo = "acme/bot-staging"
	stagingID   = "019404f0-0000-7000-8000-000000000098"
	stagingRef  = "automation/merge-bot/" + stagingID + "/1"
	stagingSHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	stagingRun  = 99
)

// ciResultsSpecFiles is .dispatch/spec at ciResultsHead: one requirement and one program check of
// the job go-checks, so a read of the scheduled run looks for go-checks' report.
var ciResultsSpecFiles = map[string]string{"widgets.yaml": `---
type: requirement
id: the-widgets-hold
kind: behavior
text:
  - The widgets hold on each commit.
---
type: check
id: widget-passes
serves: the-widgets-hold
subject: code
procedure: program
test:
  runner: go
  selector: example.com/widgets TestWidget
  job: go-checks
claim: The widget test passes.
procedure_text:
  - The program runs the widget test one time.
failing_example:
  - A widget test that fails.
`}

// ciResultsGitHub answers, on the callers' fake GitHub, what an installation token reads of
// ciResultsRepo: the two runs, the listing of ci-results.yaml (the scheduled run) and of
// ci-results-push.yaml (none), the scheduled run's jobs and its report's listing, and the spec
// files at ciResultsHead. Every other path of the repository is a 404, the push run's caller file
// and the report's download among them, so the GitHub intake's read of the push run ends at the
// caller's file (CIResults.readCaller) and the CI reconcile pass's read of the scheduled run at the
// report's download (delivery.ReadArtifactFile). It also answers stagingRepo's staging run (the
// merge_bot_staging_readiness row): its listing, its first attempt and that attempt's jobs. It
// records each path it is asked for.
type ciResultsGitHub struct {
	mux   *http.ServeMux
	reset func() int64
	mu    sync.Mutex
	asked map[string]bool
}

func newCIResultsGitHub(reset func() int64) *ciResultsGitHub {
	g := &ciResultsGitHub{mux: http.NewServeMux(), reset: reset, asked: map[string]bool{}}
	encode := func(w http.ResponseWriter, value any) { _ = json.NewEncoder(w).Encode(value) }
	notFound := func(w http.ResponseWriter) { http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound) }
	firstPage := func(r *http.Request) bool { page := r.URL.Query().Get("page"); return page == "" || page == "1" }
	created := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	run := func(id int, path, event, branch string, referenced []any) map[string]any {
		return map[string]any{"id": id, "run_attempt": 1, "path": path, "event": event, "status": "completed", "conclusion": "success",
			"head_branch": branch, "head_sha": ciResultsHead, "created_at": created, "updated_at": created,
			"repository": map[string]any{"full_name": ciResultsRepo}, "referenced_workflows": referenced}
	}
	runs := map[string]map[string]any{
		strconv.Itoa(ciResultsPushRun): run(ciResultsPushRun, contracts.CIResultsPushPath, "push", "topic", []any{map[string]any{
			"path": ciResultsRepo + "/" + contracts.CIResultsPath + "@refs/heads/main", "ref": "refs/heads/main", "sha": ciResultsHead,
		}}),
		strconv.Itoa(ciResultsScheduledRun): run(ciResultsScheduledRun, contracts.CIResultsPath, "schedule", "main", []any{}),
	}
	repo := "/repos/" + ciResultsRepo
	g.mux.HandleFunc("GET "+repo+"/actions/workflows/{file}/runs", func(w http.ResponseWriter, r *http.Request) {
		listed, total := []any{}, 0
		if r.PathValue("file") == contracts.CIResultsPath {
			total = 1
			if firstPage(r) {
				listed = append(listed, runs[strconv.Itoa(ciResultsScheduledRun)])
			}
		}
		encode(w, map[string]any{"total_count": total, "workflow_runs": listed})
	})
	g.mux.HandleFunc("GET "+repo+"/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		held, ok := runs[r.PathValue("id")]
		if !ok {
			notFound(w)
			return
		}
		encode(w, held)
	})
	g.mux.HandleFunc("GET "+repo+"/actions/runs/{id}/attempts/{attempt}/jobs", func(w http.ResponseWriter, r *http.Request) {
		jobs := []any{}
		if firstPage(r) {
			jobs = append(jobs, map[string]any{"id": ciResultsJob, "name": "go-checks", "status": "completed", "conclusion": "success", "run_attempt": 1,
				"head_sha": ciResultsHead, "check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", ciResultsRepo, ciResultsJob)})
		}
		encode(w, map[string]any{"total_count": 1, "jobs": jobs})
	})
	g.mux.HandleFunc("GET "+repo+"/actions/runs/{id}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		artifacts := []any{}
		if firstPage(r) {
			artifacts = append(artifacts, map[string]any{"id": ciResultsArtifact, "name": "spec-report--go-checks--1", "size_in_bytes": 1024,
				"digest": "sha256:" + strings.Repeat("0", 64), "expired": false,
				"workflow_run": map[string]any{"id": ciResultsScheduledRun, "head_sha": ciResultsHead}})
		}
		encode(w, map[string]any{"total_count": 1, "artifacts": artifacts})
	})
	g.mux.HandleFunc("GET "+repo+"/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("ref") != ciResultsHead+":"+specresults.Dir {
			notFound(w)
			return
		}
		entries := []any{}
		for name, content := range ciResultsSpecFiles {
			entries = append(entries, map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(content)})
		}
		encode(w, map[string]any{"sha": "tree-" + ciResultsHead, "truncated": false, "tree": entries})
	})
	g.mux.HandleFunc("GET "+repo+"/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		content, ok := ciResultsSpecFiles[strings.TrimPrefix(r.PathValue("sha"), "blob-")]
		if !ok {
			notFound(w)
			return
		}
		encode(w, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	})
	staging := "/repos/" + stagingRepo
	stagingAttempt := map[string]any{"id": stagingRun, "run_attempt": 1, "head_sha": stagingSHA, "head_branch": stagingRef, "event": "push",
		"path": ".github/workflows/ci.yaml", "status": "completed", "conclusion": "failure", "created_at": created, "run_started_at": created, "updated_at": created,
		"actor": map[string]any{"login": "example-app[bot]"}}
	g.mux.HandleFunc("GET "+staging+"/actions/workflows/ci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		listed := []any{}
		if firstPage(r) {
			listed = append(listed, stagingAttempt)
		}
		encode(w, map[string]any{"total_count": 1, "workflow_runs": listed})
	})
	g.mux.HandleFunc(fmt.Sprintf("GET %s/actions/runs/%d/attempts/1", staging, stagingRun), func(w http.ResponseWriter, _ *http.Request) {
		encode(w, stagingAttempt)
	})
	g.mux.HandleFunc(fmt.Sprintf("GET %s/actions/runs/%d/attempts/1/jobs", staging, stagingRun), func(w http.ResponseWriter, r *http.Request) {
		jobs := []any{}
		if firstPage(r) {
			jobs = append(jobs,
				map[string]any{"name": "test-arm64 (1)", "check_run_url": "https://api.github.com/repos/" + stagingRepo + "/check-runs/501", "status": "completed",
					"conclusion": "failure", "completed_at": created, "steps": []any{map[string]any{"name": mergebot.FailedTargetsStep, "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": mergebot.CIOKCheck, "status": "completed", "conclusion": "failure",
					"steps": []any{map[string]any{"name": "Check every job", "status": "completed", "conclusion": "failure"}}},
				map[string]any{"name": mergebot.PrivateNamesCheck, "status": "completed", "conclusion": "success"})
		}
		encode(w, map[string]any{"total_count": 3, "jobs": jobs})
	})
	return g
}

// serve answers r where an installation token asks for a path of ciResultsRepo or stagingRepo,
// with the core budget's headers the fake GitHub's other answers carry, and reports whether it
// answered.
func (g *ciResultsGitHub) serve(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_") ||
		!strings.HasPrefix(r.URL.Path, "/repos/"+ciResultsRepo+"/") && !strings.HasPrefix(r.URL.Path, "/repos/"+stagingRepo+"/") {
		return false
	}
	g.mu.Lock()
	g.asked[r.URL.Path] = true
	g.mu.Unlock()
	header := w.Header()
	header.Set("X-RateLimit-Resource", githubrate.Core)
	header.Set("X-RateLimit-Limit", "5000")
	header.Set("X-RateLimit-Used", "250")
	header.Set("X-RateLimit-Remaining", "4750")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(g.reset(), 10))
	g.mux.ServeHTTP(w, r)
	return true
}

// saw reports whether an installation token asked for path.
func (g *ciResultsGitHub) saw(path string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[path]
}
