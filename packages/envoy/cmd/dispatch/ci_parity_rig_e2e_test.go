//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciParityStill is the settings both servers run with so that no loop of either moves a pull
// request head's row, whose times each answer names as the moment its head was learned at
// (compared_with's learned_at), between the seed and the last read: the delivery reconcile's pull
// request head pass and the CI reconcile each write the rows they read, and each process would
// otherwise run them at a moment of its own. The delivery reconcile runs its first pass as the
// process starts, which the test waits for before it seeds (awaitStill); its next tick comes at a
// random moment of the day after, and one inside the lease period of the first pass, most of a
// day, runs nothing. The CI reconcile's first tick comes a day after the start.
var ciParityStill = map[string]string{
	"DISPATCH_TEST_RECONCILE_AT_START":          "1",
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": (24 * time.Hour).String(),
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       (24 * time.Hour).String(),
}

// awaitStill waits until process's delivery reconcile has run the first pass ciParityStill runs as
// the process starts, after which neither reconcile moves a head the test seeds.
func awaitStill(t *testing.T, process *dispatchProcess) {
	t.Helper()
	process.awaitLog(t, `msg="dispatch duty: leased pass ran"`, "lease=delivery-reconcile")
}

// ciParityProject is the project of the issues the test seeds on each server.
const ciParityProject = "CIP"

// ciParitySession is the agent session the dispatch command reads as (DISPATCH_SESSION_ID).
const ciParitySession = "0195d1a0-c1a0-7000-8000-00000000e2e0"

// ciParityHead is one head of the fixture: its revisions as intake published them, in the file's
// order, and what GitHub lists of it, its check runs and its statuses.
type ciParityHead struct {
	head      cievidence.Head
	revisions []ciParityRecorded
	runs      []githubCheckRun
	statuses  []githubStatus
	// rawStatuses is the statuses file whole, which the fake serves as GitHub answered it.
	rawStatuses []byte
	// names is each name of a run GitHub lists at the head, sorted: names[n] is the ci_check of
	// the check c<n+1> of the head's issue (ciParityVerification).
	names []string
}

// ciParityRecorded is one line of the revisions file: the subject and the payload intake published
// on it, and the revision the contract reads the payload as (cievidence.DecodeRevision).
type ciParityRecorded struct {
	subject  string
	data     []byte
	revision cievidence.Revision
}

// githubCheckRun is one check run as GitHub lists it: the object itself, which the fake serves,
// and the fields the test chooses by, movedAt the later of its start and its completion.
type githubCheckRun struct {
	raw                      json.RawMessage
	id                       int64
	name, status, conclusion string
	movedAt                  time.Time
}

// githubStatus is one commit status as GitHub's list of a commit's statuses writes it, the fields
// the copy keeps of it.
type githubStatus struct {
	ID          int64     `json:"id"`
	Context     string    `json:"context"`
	State       string    `json:"state"`
	TargetURL   string    `json:"target_url"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	Creator     struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"creator"`
}

// newest is the number of the newest revision of the head the fixture carries, the revision the
// copy holds the head at once every one is applied.
func (h *ciParityHead) newest() int64 {
	var newest uint64
	for _, recorded := range h.revisions {
		newest = max(newest, recorded.revision.Seq)
	}
	return int64(newest)
}

// ciParityGitHub stands in for GitHub to both servers: the App's installation on every repository
// and its token, and each head's check runs, a hundred a page as GitHub pages them, and statuses,
// as the fixture holds them. Any other request answers 404, logged.
type ciParityGitHub struct {
	mu       sync.Mutex
	runs     map[string][]json.RawMessage
	statuses map[string][]byte
}

func newCIParityGitHub(heads []*ciParityHead) *ciParityGitHub {
	github := &ciParityGitHub{runs: map[string][]json.RawMessage{}, statuses: map[string][]byte{}}
	for _, head := range heads {
		for _, run := range head.runs {
			github.runs[head.head.SHA] = append(github.runs[head.head.SHA], run.raw)
		}
		github.statuses[head.head.SHA] = head.rawStatuses
	}
	return github
}

func (g *ciParityGitHub) handler(t *testing.T) http.HandlerFunc {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"app_slug":"ci-parity-e2e","permissions":{"checks":"read","contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_ciparity","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", g.checkRuns)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/statuses", g.listStatuses)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	})
	return mux.ServeHTTP
}

// checkRuns answers the page the request names of a head's check runs, a hundred a page.
func (g *ciParityGitHub) checkRuns(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	runs, held := g.runs[r.PathValue("sha")]
	runs = slices.Clone(runs)
	g.mu.Unlock()
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil {
		page = 1
	}
	if !held || page < 1 {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No commit found for SHA"}`)
		return
	}
	from := min((page-1)*100, len(runs))
	body, err := json.Marshal(struct {
		TotalCount int               `json:"total_count"`
		CheckRuns  []json.RawMessage `json:"check_runs"`
	}{len(runs), append([]json.RawMessage{}, runs[from:min(from+100, len(runs))]...)})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

// listStatuses answers a head's statuses, the fixture's file as GitHub answered it.
func (g *ciParityGitHub) listStatuses(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	statuses, held := g.statuses[r.PathValue("sha")]
	g.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No commit found for SHA"}`)
		return
	}
	_, _ = w.Write(statuses)
}

// conclude moves the conclusion of run id at sha to conclusion in every read after it.
func (g *ciParityGitHub) conclude(t *testing.T, sha string, id int64, conclusion string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	for index, raw := range g.runs[sha] {
		var run map[string]json.RawMessage
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatalf("read a check run at %s: %v", sha, err)
		}
		if string(run["id"]) != strconv.FormatInt(id, 10) {
			continue
		}
		run["conclusion"] = json.RawMessage(strconv.Quote(conclusion))
		changed, err := json.Marshal(run)
		if err != nil {
			t.Fatalf("write run %d at %s: %v", id, sha, err)
		}
		g.runs[sha][index] = changed
		return
	}
	t.Fatalf("GitHub's stand-in lists no run %d at %s", id, sha)
}

// seedCIParity seeds process, on its database, with the test's issues, the same on both servers:
// through the process's own routes the project ciParityProject, whose default repository is the
// first head's, and for each head an issue whose Verification document holds one check CI proves
// for each name of a run GitHub lists there (ciParityVerification); and each issue's pull request,
// written as the results read's own tests write one (internal/dispatch/api's writeHeadOnBase): open
// at its head, or for the head of index merged, merged at mergedAt, each learned at seededAt, so
// both servers serve a basis of the same times. It answers the issues' keys, in the heads' order.
func seedCIParity(t *testing.T, process *dispatchProcess, database *store.Store, heads []*ciParityHead, merged int, seededAt, mergedAt time.Time) []string {
	t.Helper()
	process.createProject(t, ciParityProject, "CI parity")
	process.call(t, http.MethodPut, "/api/v1/projects/"+ciParityProject+"/default-repository",
		fmt.Sprintf(`{"repo":%q}`, heads[0].head.Owner+"/"+heads[0].head.Repo), http.StatusOK)
	keys := make([]string, len(heads))
	for index, head := range heads {
		key, _ := process.createIssueIn(t, ciParityProject, "CI parity at "+head.head.String(), "A spec\n")
		// The document's first version, which replaces nothing and so names no precondition.
		upload, err := json.Marshal(map[string]string{"name": "verification.md", "content": ciParityVerification(head.names)})
		if err != nil {
			t.Fatalf("encode the Verification document of %s: %v", key, err)
		}
		process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(upload), http.StatusCreated)
		state, at, rule := "open", (*time.Time)(nil), 0
		if index == merged {
			state, at, rule = "merged", &mergedAt, delivery.AttributionRuleVersion
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
				merged_at, attribution_rule)
			values ($1, $2, $3, 'legion/work', 'main', $4, $5, $6, $6, $7, $8)`,
			strings.ToLower(head.head.Owner+"/"+head.head.Repo), 100+index, head.head.SHA, state, key, seededAt, at, rule); err != nil {
			t.Fatalf("store the pull request of %s at %s: %v", key, head.head, err)
		}
		keys[index] = key
	}
	return keys
}

// ciParityVerification is a Verification document holding, for each of names, a check CI proves
// whose ci_check names it, c1 for names[0] and on, each opener's attributes written as the
// document's own writer writes them (pmdoc.RenderTypedDirectiveAttributes), so a name holding a
// quote or an ampersand, as a job a GitHub expression names does, reads back as GitHub names the run.
func ciParityVerification(names []string) string {
	var document strings.Builder
	for index, name := range names {
		fmt.Fprintf(&document, ":::check{%s}\nThe run of check %d passes at the head.\n:::\n\n",
			pmdoc.RenderTypedDirectiveAttributes("check", pmdoc.BlockValues{
				pmdoc.BlockIDAttr: fmt.Sprintf("c%d", index+1), "ci_check": name,
				"negative_control": "A head whose run fails fails the check.",
			}), index+1)
	}
	return document.String()
}

// ciParityResults runs `dispatch results --issue <issue> --json`, the dispatch command of this
// checkout (packages/envoy-client/bin/dispatch.ts) run with bun, against process as the agent
// session ciParitySession, and answers the JSON it printed, each number as written.
func ciParityResults(t *testing.T, process *dispatchProcess, issue string) any {
	t.Helper()
	cli, err := filepath.Abs("../../../envoy-client/bin/dispatch.ts")
	if err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun runs the dispatch command: %v", err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bun, cli, "results", "--issue", issue, "--json")
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + ciParitySession,
		"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("dispatch results --issue %s --json: %v\n%s%s", issue, err, stdout.String(), stderr.String())
	}
	decoder := json.NewDecoder(&stdout)
	decoder.UseNumber()
	var answer any
	if err := decoder.Decode(&answer); err != nil {
		t.Fatalf("decode dispatch results --issue %s --json: %v\n%s", issue, err, stdout.String())
	}
	return answer
}

// ciParitySeries is one series of envoy_dispatch_ci_parity_total as /metrics serves it.
var ciParitySeries = regexp.MustCompile(`(?m)^envoy_dispatch_ci_parity_total\{outcome="([a-z_]+)"\} (\d+)$`)

// ciParityCounts is what process's counter of comparisons holds, by outcome (GET /metrics).
func ciParityCounts(t *testing.T, process *dispatchProcess) map[string]int64 {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/metrics", "", nil)
	if answer.status != http.StatusOK {
		t.Fatalf("GET /metrics: %s", answer)
	}
	counts := map[string]int64{}
	for _, series := range ciParitySeries.FindAllStringSubmatch(string(answer.body), -1) {
		count, err := strconv.ParseInt(series[2], 10, 64)
		if err != nil {
			t.Fatalf("read the count of %s: %v", series[1], err)
		}
		counts[series[1]] = count
	}
	return counts
}
