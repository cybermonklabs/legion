//go:build e2e

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	rerunCheck = "proof"
	rerunCase  = "cancel-last-task"
)

type rerunWorker struct {
	composedWorker
	role     *rigRole
	client   *http.Client
	awaiting *atomic.Bool
}

type rerunResult struct {
	ID, Check, Commit, Verdict, Session, Role, Control, Observed, CarriedFrom string
	Version                                                                   int
	Retracted                                                                 bool
}

type rerunStory struct {
	*composedOutside
	issue    string
	branch   string
	listener *statesListener
	pull     composedPull
	prompts  *returnLifecyclePrompts
	owner    <-chan composedOwnerAcceptance
	team     composedTeam
	git      fixturegit.Runner
	merges   *rerunProtection
}

type rerunProtection struct {
	mu      sync.Mutex
	allow   func(head string) bool
	refused []string
	landed  []string
	runs    []map[string]any
}

func rerunSelected(t *testing.T) {
	t.Helper()
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), rerunCase) {
		t.Skip("select the composed workflow case or run scripts/e2e/composed-workflows.sh")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
}

func newRerunStory(t *testing.T, name string, strict bool) *rerunStory {
	t.Helper()
	rerunSelected(t)
	window := &rankWindow{t: t, server: t.TempDir()}
	remote := filepath.Join(window.server, filepath.FromSlash(composedSourceRepo)+".git")
	if err := os.MkdirAll(filepath.Dir(remote), 0o755); err != nil {
		t.Fatal(err)
	}
	setting := "off"
	if strict {
		setting = "on"
	}
	protection := &rerunProtection{}
	r := &rerunStory{merges: protection}
	f := newComposedOutsideOn(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		return r.serveGitHub(w, req)
	}, true, "DISPATCH_APP_ID=1", "DISPATCH_MERGE_WINDOW_REPOS="+composedSourceRepo,
		"DISPATCH_MERGE_WINDOW_WORKER_URL="+window.startWorker(), "DISPATCH_FORWARD_MERGE_MANUAL_RESULTS="+setting)
	if err := os.Symlink(f.gitHome.Dir(), remote); err != nil {
		t.Fatal(err)
	}
	r.composedOutside = f
	r.git = fixturegit.Isolated(t, t.TempDir())
	issue := f.issue(f.home, "Rerun the manual check: "+name, "backlog", "")
	r.issue = issue.Key
	r.branch = claim.IssueBranch(issue.Key)
	r.listener = f.deliveryListener()
	activateCILaneLongAgo(t, f.board.database)
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(r.issue), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	r.prompts = tapReturnLifecyclePrompts(t, f.streams[f.home])
	r.owner = f.watchOwnerPrompts(r.issue)
	t.Cleanup(func() {
		if t.Failed() {
			r.diagnose("at-failure")
		}
	})
	return r
}

func (r *rerunStory) serveGitHub(w http.ResponseWriter, req *http.Request) bool {
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/repos/"+composedSourceRepo+"/check-runs",
		req.Method == http.MethodPatch && strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/check-runs/"):
		var run map[string]any
		_ = json.NewDecoder(req.Body).Decode(&run)
		if run == nil {
			run = map[string]any{}
		}
		run["path"] = req.URL.Path
		r.merges.mu.Lock()
		r.merges.runs = append(r.merges.runs, run)
		id := len(r.merges.runs)
		r.merges.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id})
		return true
	case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/commits/") &&
		strings.HasSuffix(req.URL.Path, "/check-runs"):
		head := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/commits/"), "/check-runs")
		answer := []any{}
		r.merges.mu.Lock()
		for i, run := range r.merges.runs {
			if run["head_sha"] == head && run["path"] == "/repos/"+composedSourceRepo+"/check-runs" {
				served := maps.Clone(run)
				served["id"], served["app"] = i+1, map[string]any{"id": 1}
				answer = append(answer, served)
			}
		}
		r.merges.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(answer), "check_runs": answer})
		return true
	case req.Method == http.MethodPost && req.URL.Path == "/repos/"+composedSourceRepo+"/merges" && r.merges != nil:
		var merge struct {
			Base string `json:"base"`
			Head string `json:"head"`
		}
		body, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(body, &merge)
		req.Body = io.NopCloser(strings.NewReader(string(body)))
		if merge.Base != "main" || r.composedOutside == nil {
			return false
		}
		head, err := r.gitHome.TryHead(merge.Head)
		if err != nil {
			return false
		}
		r.merges.mu.Lock()
		allow := r.merges.allow
		r.merges.mu.Unlock()
		if allow != nil && !allow(head) {
			r.merges.mu.Lock()
			r.merges.refused = append(r.merges.refused, head)
			r.merges.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, `{"message":"Required status check \"proof\" is expected."}`)
			return true
		}
		r.merges.mu.Lock()
		r.merges.landed = append(r.merges.landed, head)
		r.merges.mu.Unlock()
		return false
	}
	return false
}

func (r *rerunStory) protect() {
	r.merges.mu.Lock()
	defer r.merges.mu.Unlock()
	r.merges.allow = func(head string) bool {
		for _, set := range r.snapshot("protection-" + head[:12]).Checks {
			if set.Repository != composedSourceRepo || set.Head != head || !set.Current {
				continue
			}
			for _, check := range set.Checks {
				if check.State != "yes" {
					return false
				}
			}
			return len(set.Checks) > 0
		}
		return false
	}
}

func (r *rerunStory) verify(words string) string {
	r.t.Helper()
	doc := r.home.uploadDocument(r.issue, "verification.md", ":::check{#"+rerunCheck+
		` negative_control="Revert the delivered change. The check must fail." branches="`+r.branch+`"}`+"\n"+words+"\n:::\n")
	r.home.approve(doc)
	return doc
}

func (r *rerunStory) openPull() composedPull {
	r.t.Helper()
	r.pull = r.openDeliveryPull(r.listener, r.issue, r.branch, "main")
	return r.pull
}

func (r *rerunStory) push(files map[string]string, message string) string {
	r.t.Helper()
	head := r.gitHome.Commit(r.t, r.branch, files, message)
	r.observeHead(head)
	return head
}

func (r *rerunStory) observeHead(head string) {
	r.t.Helper()
	before := r.pull.head
	r.pull.head = head
	r.pull.object = maps.Clone(r.pull.object)
	observed := maps.Clone(r.pull.object["head"].(map[string]any))
	observed["sha"] = head
	r.pull.object["head"] = observed
	base := maps.Clone(r.pull.object["base"].(map[string]any))
	base["sha"] = r.gitHome.Head(r.t, "main")
	r.pull.object["base"] = base
	r.pull.object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	commits, err := r.gitHome.PullCommits(base["sha"].(string), head)
	if err != nil || len(commits) == 0 {
		r.t.Fatalf("read the pull's commits at %s..%s: %v, %v", base["sha"], head, commits, err)
	}
	r.pullObservations.Store(r.pull.path()+"/commits", commits)
	r.pullObservations.Store(r.pull.path(), maps.Clone(r.pull.object))
	r.listener.post("pull_request", map[string]any{
		"action": "synchronize", "number": r.pull.number, "pull_request": r.pull.object, "before": before, "after": head,
		"repository":   map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source", "default_branch": "main", "owner": map[string]string{"login": "example-org"}},
		"installation": map[string]int{"id": 1}, "sender": map[string]string{"login": "composed-worker", "type": "User"},
	})
	testwait.WithinPolling(r.t, 30*time.Second, testwait.Poll, "Dispatch to read the head "+head, func() bool {
		return slices.ContainsFunc(r.snapshot("head-"+head[:12]).PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Number == r.pull.number && p.Head == head
		})
	})
}

func (r *rerunStory) land(label string) (composedFinalization, bool) {
	r.t.Helper()
	status, answer := dispatchAnswerWith(r.t, r.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/merges", map[string]string{
		"head": r.pull.branch, "base": "main",
	}, func(*http.Request) {})
	composedCapture(r.t, r.name+"-"+label+"-merge.json", map[string]any{"status": status, "body": string(answer)})
	if status != http.StatusCreated {
		return composedFinalization{}, false
	}
	var landed struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if json.Unmarshal(answer, &landed) != nil || len(landed.Parents) != 2 || landed.Parents[1].SHA != r.pull.head {
		r.t.Fatalf("%s: GitHub did not land the exact head %s: %s", label, r.pull.head, answer)
	}
	object := maps.Clone(r.pull.object)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, landed.SHA
	object["merged_at"], object["closed_at"], object["updated_at"] = now, now, now
	r.pullObservations.Store(r.pull.path(), maps.Clone(object))
	r.listener.post("pull_request", map[string]any{
		"action": "closed", "number": r.pull.number, "pull_request": object,
		"repository":   map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source", "default_branch": "main", "owner": map[string]string{"login": "example-org"}},
		"installation": map[string]int{"id": 1}, "sender": map[string]string{"login": "composed-worker", "type": "User"},
	})
	var final composedFinalization
	testwait.WithinPolling(r.t, 30*time.Second, testwait.Poll, "Dispatch to finalize the pull at "+r.pull.head, func() bool {
		for _, seen := range scratchEventsOf(r.t, r.board.base, r.issue) {
			if seen.Type != "pull_request.finalized" {
				continue
			}
			if err := json.Unmarshal(seen.Payload, &final); err != nil {
				r.t.Fatal(err)
			}
			if final.Number == r.pull.number {
				return true
			}
		}
		return false
	})
	return final, true
}

func (r *rerunStory) gitRun(args ...string) string {
	r.t.Helper()
	return strings.TrimSpace(r.git.Run(r.gitHome.Dir(), append([]string{"git", "--git-dir=" + r.gitHome.Dir()}, args...)...))
}

func (r *rerunStory) advanceMain(files map[string]string) string {
	r.t.Helper()
	head := r.gitHome.Commit(r.t, "main", files, "An ordinary commit on the destination")
	conn, err := pgx.Connect(r.t.Context(), r.board.database)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(r.t.Context())
	if _, err := conn.Exec(r.t.Context(), `update merge_window_repositories set base_sha = $1 where repo = $2`, head, composedSourceRepo); err != nil {
		r.t.Fatal(err)
	}
	return head
}

func (r *rerunStory) mergeMain(tree string) string {
	r.t.Helper()
	destination := r.gitHome.Head(r.t, "main")
	if tree == "" {
		tree = r.gitRun("merge-tree", "--write-tree", r.pull.head, destination)
	}
	merge := r.gitRun("commit-tree", tree, "-p", r.pull.head, "-p", destination, "-m", "Merge main into the delivery")
	r.gitRun("update-ref", "refs/heads/"+r.branch, merge, r.pull.head)
	r.observeHead(merge)
	return merge
}

func (r *rerunStory) treeWith(tree, path, content string) string {
	r.t.Helper()
	index := filepath.Join(r.t.TempDir(), "index")
	run := func(input string, args ...string) string {
		command := exec.CommandContext(r.t.Context(), "git", append([]string{"--git-dir=" + r.gitHome.Dir()}, args...)...)
		command.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
		command.Stdin = strings.NewReader(input)
		out, err := command.Output()
		if err != nil {
			r.t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("", "read-tree", tree)
	blob := run(content, "hash-object", "-w", "--stdin")
	run("", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
	return run("", "write-tree")
}

func (r *rerunStory) selectPlan(tasks ...map[string]any) {
	t := r.t
	t.Helper()
	var markdown strings.Builder
	for _, task := range tasks {
		fmt.Fprintf(&markdown, ":::plan_task{#%s}\nPerform %s.\n:::\n\n", task["id"], task["id"])
	}
	r.team = r.planTeam(r.home, r.issue)
	doc := r.publishPlan("plan-document", r.team, r.issue, markdown.String())
	r.selectAs("selected-plan", r.team, r.issue, uuid.NewString(), composedPlanBody("owner", doc, 1, tasks...), http.StatusOK)
}

func (r *rerunStory) deliveryPlan() []map[string]any {
	join := composedOutsideTask("join")
	join["repository"], join["pull_request"], join["merges"] = composedSourceRepo, r.pull.number, true
	accept := returnLifecycleAttester(composedReviewOwner, "acceptance", "test")
	accept["agent"], accept["needs"] = "owner", []string{"test", "review"}
	accept["attests"] = []string{"test", "review"}
	return []map[string]any{join, returnLifecycleAttester("test", "tester", "join"), returnLifecycleAttester("review", "reviewer", "join"), accept}
}

func (r *rerunStory) snapshot(label string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	answer := r.call(label, http.MethodGet, "/api/v2/issues/"+r.issue+"/workflow", nil, http.StatusOK)
	var view dispatch.WorkflowSnapshot
	if err := json.Unmarshal(answer, &view); err != nil || view.Issue != r.issue {
		r.t.Fatalf("read the workflow of %s: %s (%v)", r.issue, answer, err)
	}
	return view
}

func (r *rerunStory) attempts(view dispatch.WorkflowSnapshot, task string) []dispatch.WorkflowAttempt {
	slot := typedPlanSlot(r.t, view, task)
	var found []dispatch.WorkflowAttempt
	for _, a := range view.Attempts {
		if a.TaskKey == slot.Key {
			found = append(found, a)
		}
	}
	return found
}

func (r *rerunStory) launches(role claim.Role, task string) []composedLaunch {
	key := ""
	if task != "" {
		key = typedPlanSlot(r.t, r.snapshot("launches-"+task), task).Key
	}
	var found []composedLaunch
	for _, launch := range r.workerRuntimes[r.home].launchesFor(r.issue) {
		if launch.spec.Role == role && (key == "" || launch.task == key) {
			found = append(found, launch)
		}
	}
	return found
}

func (r *rerunStory) published(head string) (string, string) {
	return r.publishedCheck(rerunCheck, head)
}

func (r *rerunStory) publishedCheck(id, head string) (string, string) {
	for _, set := range r.snapshot("published-" + id + "-" + head[:12]).Checks {
		if set.Repository != composedSourceRepo || set.Head != head || !set.Current {
			continue
		}
		for _, check := range set.Checks {
			if check.ID == id {
				return check.State, check.Reason
			}
		}
	}
	return "", ""
}

func (r *rerunStory) publishedAs(id, head, state, reason string) (bool, string) {
	var got, why string
	held := testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		got, why = r.publishedCheck(id, head)
		return got == state && (reason == "*" || why == reason)
	})
	return held, got + "/" + why
}

func (r *rerunStory) results(head string) []rerunResult {
	r.t.Helper()
	conn, err := pgx.Connect(r.t.Context(), r.board.database)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(r.t.Context())
	rows, err := conn.Query(r.t.Context(), `select c.id::text, c.check_block_id, c.commit_sha, c.verdict, coalesce(c.session, ''), coalesce(c.role, ''),
			coalesce(c.negative_control, ''), coalesce(c.observed, ''), coalesce(c.carried_from, ''), c.check_version,
			exists (select 1 from check_result_retractions x where x.result_id = c.id)
		from check_results c where c.issue_key = $1 and c.commit_sha = $2 order by c.created_at, c.id`,
		r.issue, head)
	if err != nil {
		r.t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rerunResult, error) {
		var got rerunResult
		err := row.Scan(&got.ID, &got.Check, &got.Commit, &got.Verdict, &got.Session, &got.Role, &got.Control, &got.Observed, &got.CarriedFrom, &got.Version, &got.Retracted)
		return got, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return found
}

func (r *rerunStory) merger(view dispatch.WorkflowSnapshot) (dispatch.WorkflowTaskSlot, bool) {
	for _, slot := range view.Tasks {
		if slot.Role == "merger" && !slot.Cancelled {
			return slot, true
		}
	}
	return dispatch.WorkflowTaskSlot{}, false
}

func (r *rerunStory) requireNoMerger(stage string, started int) {
	r.t.Helper()
	view := r.snapshot("no-merger-" + strings.ReplaceAll(stage, " ", "-"))
	if slot, ok := r.merger(view); ok && (slot.Ready || slot.LaunchReady) {
		r.t.Fatalf("%s: the merger can start: %+v", stage, slot)
	}
	if got := len(r.launches(claim.RoleMerger, "")); got != started {
		r.t.Fatalf("%s: the daemon started %d mergers; want %d", stage, got, started)
	}
}

func (r *rerunStory) worker(role claim.Role, task string, after ...rerunWorker) rerunWorker {
	r.t.Helper()
	key := ""
	if task != "" {
		key = typedPlanSlot(r.t, r.snapshot("start-"+task), task).Key
	}
	return r.rerunWorkerFor(r.home, r.issue, role, key, func(launch composedLaunch) bool {
		return slices.ContainsFunc(after, func(w rerunWorker) bool {
			return w.start.Attempt == launch.attempt && w.start.Claim == launch.spec.Claim && w.start.Generation == launch.spec.Generation
		})
	})
}

func (r *rerunStory) next(w rerunWorker) rerunWorker {
	r.t.Helper()
	w.composedWorker = r.nextWorkerDelivery(w.composedWorker)
	w.awaiting.Store(false)
	return w
}

func (r *rerunStory) report(w rerunWorker, facts report.Facts, next bool) report.Receipt {
	r.t.Helper()
	receipt := r.submitWorkerReport(w.composedWorker, composedWorkerReportInput{Facts: facts, AwaitNextTask: next})
	w.awaiting.Store(next)
	return receipt
}

func (r *rerunStory) record(w rerunWorker, verdict, head, control string) (int, rerunResult, []byte) {
	r.t.Helper()
	return r.recordCheck(w, rerunCheck, verdict, head, control)
}

func (r *rerunStory) recordCheck(w rerunWorker, check, verdict, head, control string) (int, rerunResult, []byte) {
	r.t.Helper()
	body := map[string]any{
		"check": check, "verdict": verdict, "commit": head, "surface": "cli", "run": "run " + check + " against " + head[:12],
		"observed":         check + " returned " + verdict + " at " + head,
		"negative_control": control, "actor": map[string]string{"kind": "session", "id": w.start.Session},
	}
	status, answer := r.send(w.client, "result-"+check+"-"+verdict+"-"+head[:12], http.MethodPost, "/api/v1/issues/"+r.issue+"/results", "", body)
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(answer, &recorded)
	var stored rerunResult
	for _, result := range r.results(head) {
		if result.ID == recorded.Result.ID {
			stored = result
		}
	}
	return status, stored, answer
}

func (r *rerunStory) carry(w rerunWorker, from, head, reason string) (int, rerunResult, []byte) {
	r.t.Helper()
	return r.carryCheck(w, rerunCheck, from, head, reason)
}

func (r *rerunStory) carryCheck(w rerunWorker, check, from, head, reason string) (int, rerunResult, []byte) {
	r.t.Helper()
	status, answer := r.send(w.client, "carry-"+check+"-"+from[:12]+"-"+head[:12], http.MethodPost, "/api/v2/issues/"+r.issue+"/result-carries", "", map[string]any{
		"actor": map[string]string{"kind": "session", "id": w.start.Session},
		"check": check, "commit": head, "carried_from": from, "reason": reason,
	})
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(answer, &recorded)
	var stored rerunResult
	for _, result := range r.results(head) {
		if result.ID == recorded.Result.ID {
			stored = result
		}
	}
	return status, stored, answer
}

func (r *rerunStory) retract(w rerunWorker, result, reason string) (int, []byte) {
	r.t.Helper()
	return r.send(w.client, "retract-"+result, http.MethodPost, "/api/v1/results/"+result+"/retract", "", map[string]any{
		"actor": map[string]string{"kind": "session", "id": w.start.Session}, "reason": reason,
	})
}

func (r *rerunStory) send(client *http.Client, label, method, path, key string, input any) (int, []byte) {
	r.t.Helper()
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			r.t.Fatal(err)
		}
		body = strings.NewReader(string(encoded))
	}
	request, err := http.NewRequestWithContext(r.t.Context(), method, r.origin+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set(dispatch.IdempotencyKeyHeader, key)
	}
	response, err := client.Do(request)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	composedCapture(r.t, r.name+"-"+label+".json", map[string]any{"method": method, "path": path, "status": response.StatusCode, "body": string(answer)})
	return response.StatusCode, answer
}

func rerunCode(answer []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer, &refusal)
	return refusal.Code
}

func (f *composedOutside) rerunWorkerFor(r *personHandoverRig, issue string, role claim.Role, task string, skip func(composedLaunch) bool) rerunWorker {
	f.t.Helper()
	ctx := f.t.Context()
	built := f.streams[r]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	var launch composedLaunch
	var bound store.SavedTaskLaunch
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the daemon's "+string(role)+" process start for "+issue, func() bool {
		for _, candidate := range f.workerRuntimes[r].launchesFor(issue) {
			if candidate.spec.Role != role || (task != "" && task != candidate.task) || skip(candidate) ||
				candidate.locator.Incarnation == "" || candidate.task == "" || candidate.attempt == "" {
				continue
			}
			saved, found, err := launchStore.LatestTaskLaunch(ctx, issue, candidate.task, candidate.attempt)
			if err != nil {
				f.t.Fatal(err)
			}
			if found && saved.EndedAt == nil && saved.TeamRun == candidate.teamRun &&
				saved.Claim == candidate.spec.Claim && saved.ProcessGeneration == candidate.spec.Generation &&
				saved.ProcessLocator != nil && composedProcessOf(*saved.ProcessLocator) == composedProcessOf(candidate.locator) {
				launch, bound = candidate, saved
				return true
			}
		}
		return false
	})
	return f.connectRerunWorker(r, launch.spec, bound)
}

func (f *composedOutside) connectRerunWorker(r *personHandoverRig, launch runtime.SpawnSpec, bound store.SavedTaskLaunch) rerunWorker {
	f.t.Helper()
	session := "composed-" + uuid.NewString()
	role := f.registerRole(r, session, launch.Generation)
	binary, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestComposedWorkflowWorkerProcess$")
	command.Dir = role.home
	command.Env = append(os.Environ(), "LEGION_E2E_COMPOSED_WORKER=1", "HOME="+role.home,
		cipherclient.BrokerURLVar+"="+f.broker.URL, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+role.subject, cipherclient.KeyDirVar+"="+role.keyDir)
	logPath := filepath.Join(composedEvidence(f.t), f.name+"-worker-"+session+".log")
	log := evidenceFile(f.t, logPath)
	command.Stdout, command.Stderr = log, log
	observationsPath := filepath.Join(composedEvidence(f.t), f.name+"-worker-"+session+".observations")
	rawObservations := evidenceFile(f.t, observationsPath)
	stdin, err := command.StdinPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	observations, workerOutput, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		f.t.Fatal(err)
	}
	command.ExtraFiles = []*os.File{workerOutput}
	child, err := f.workerRuntimes[r].startWorker(f.t.Context(), launch, command)
	_ = workerOutput.Close()
	if err != nil {
		_ = observations.Close()
		_ = stdin.Close()
		f.t.Fatal(err)
	}
	output := &composedWorkerOutput{reader: io.TeeReader(observations, rawObservations)}
	awaiting := new(atomic.Bool)
	f.t.Cleanup(func() {
		defer observations.Close()
		drained := make(chan error, 1)
		go func() {
			_, err := io.Copy(io.Discard, output)
			drained <- err
		}()
		_ = stdin.Close()
		select {
		case <-child.done:
			if child.waitErr != nil && !child.killed.Load() && !f.t.Failed() {
				f.t.Errorf("worker %s (%d) failed: %v", session, command.Process.Pid, child.waitErr)
			}
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			<-child.done
			f.t.Errorf("worker %s (%d) did not exit after its input closed", session, command.Process.Pid)
		}
		if err := <-drained; err != nil && !f.t.Failed() {
			f.t.Errorf("could not finish recording the worker's observations to %s: %v", observationsPath, err)
		}
	})
	f.t.Cleanup(func() {
		if awaiting.Load() {
			child.killed.Store(true)
			_ = command.Process.Kill()
		}
	})
	f.streams[r].mu.Lock()
	address := f.streams[r].address
	launchStore := f.streams[r].store
	f.streams[r].mu.Unlock()
	worker := composedWorker{input: json.NewEncoder(stdin), output: json.NewDecoder(output), logPath: logPath}
	if err := worker.input.Encode(composedWorkerInput{
		Stream: address, Daemon: r.d.base, Dispatch: f.origin, Broker: f.broker.URL, Boot: launch.BootToken,
		Session: session, SessionFile: filepath.Join(role.home, session+".jsonl"), Claim: launch.Claim, Generation: launch.Generation,
	}); err != nil {
		f.t.Fatal(err)
	}
	message := worker.read(f.t)
	if start := message.Start; start == nil || start.PID != command.Process.Pid || start.Session != session ||
		start.Claim != launch.Claim || start.Generation != launch.Generation || start.TeamIssue != launch.Issue ||
		start.Issue != bound.Issue || start.Task != bound.Task || start.Attempt != bound.Attempt || start.Launch != bound.Launch ||
		start.BindingID != bound.BindingID || start.Delivery == "" {
		f.t.Fatalf("process %d for %s received %+v, want %s/%s attempt %s launch %d under session %s",
			command.Process.Pid, launch.Claim, start, bound.Issue, bound.Task, bound.Attempt, bound.Launch, session)
	}
	registered, err := launchStore.ReadTaskLaunch(f.t.Context(), bound.TaskLaunch, bound.TeamRun)
	if err != nil || registered.Session != session || registered.BindingID != bound.BindingID || registered.ProcessGeneration != launch.Generation {
		f.t.Fatalf("the original launch did not record worker session %s: %+v (%v)", session, registered, err)
	}
	worker.start = *message.Start
	ticks, _, err := startTicks(command.Process.Pid)
	if err != nil || ticks == 0 {
		f.t.Fatalf("UNKNOWN: worker PID %d disappeared before its process observation: %v", command.Process.Pid, err)
	}
	worker.start.StartTicks = ticks
	composedCapture(f.t, f.name+"-start-"+session+".json", worker.start)
	transport, err := composedRoleTransport(f.broker.URL, session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: role.subject, cipherclient.KeyDirVar: role.keyDir,
	}))
	if err != nil {
		f.t.Fatal(err)
	}
	return rerunWorker{composedWorker: worker, role: role, client: &http.Client{Transport: transport, Timeout: 30 * time.Second}, awaiting: awaiting}
}

func (r *rerunStory) accept(label, head string, review report.Receipt) report.Receipt {
	r.t.Helper()
	pull := r.pull
	pull.head = head
	frame := r.observeOwnerAcceptance(label, pull, review, r.owner)
	launch := frame.TaskLaunch
	client, session := r.architectClient(composedTeam{rig: r.home, issue: r.issue})
	binding, err := composedReportBinding(frame.Message, composedWorkerStart{Attempt: launch.Attempt, Launch: launch.Launch})
	if err != nil {
		r.t.Fatal(err)
	}
	write := report.Submission{Launch: launch.Launch, BindingID: binding,
		Facts: report.Facts{Summary: "Accept the delivery at " + head[:12], Commit: head, Verdict: "pass"}}
	key, err := dispatch.ForwardReportKey(r.issue, launch.Attempt, write)
	if err != nil {
		r.t.Fatal(err)
	}
	body := r.callKeyedWith(client, label+"-report", http.MethodPut, "/api/v2/issues/"+r.issue+"/runs/"+launch.Attempt+"/reports", key, write, http.StatusOK)
	var receipt report.Receipt
	if err := json.Unmarshal(body, &receipt); err != nil || receipt.ID == "" || !receipt.ForLaunch(r.issue, launch.Attempt, launch.Launch, session) ||
		receipt.Commit != head || receipt.Verdict != "pass" {
		r.t.Fatalf("%s: the architect's acceptance at %s was not recorded: %s (%v)", label, head, body, err)
	}
	frame.stream.send(shimwire.AgentEnd{})
	frame.stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})
	return receipt
}

func (r *rerunStory) prompt(w rerunWorker) string {
	r.t.Helper()
	var frame shimwire.Prompt
	testwait.WithinPolling(r.t, 10*time.Second, testwait.Poll, "the prompt of delivery "+w.start.Delivery, func() bool {
		r.prompts.mu.Lock()
		frame = r.prompts.frames[w.start.Delivery]
		r.prompts.mu.Unlock()
		return frame.TaskLaunch != nil
	})
	if frame.TaskLaunch.Attempt != w.start.Attempt || frame.TaskLaunch.Launch != w.start.Launch || frame.Message == "" {
		r.t.Fatalf("the prompt of delivery %s names %+v; want attempt %s launch %d", w.start.Delivery, frame.TaskLaunch, w.start.Attempt, w.start.Launch)
	}
	composedCapture(r.t, r.name+"-prompt-"+w.start.Attempt+"-"+w.start.Delivery+".json", frame)
	return frame.Message
}

func (r *rerunStory) diagnose(label string) {
	r.t.Helper()
	ctx := context.WithoutCancel(r.t.Context())
	conn, err := pgx.Connect(ctx, r.board.database)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(ctx)
	dump := func(query string, args ...any) {
		rows, err := conn.Query(ctx, query, args...)
		if err != nil {
			r.t.Logf("%s: %s: %v", label, query, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			values, _ := rows.Values()
			r.t.Logf("%s: %v", label, values)
		}
	}
	dump(`select 'head', repo, number, head_sha, base_sha, base_sha_head, state, issue_key, attribution_complete from pull_request_heads where number = $1`, r.pull.number)
	dump(`select 'former', repo, number, head_sha from pull_request_former_heads where number = $1`, r.pull.number)
	for _, launch := range r.workerRuntimes[r.home].launchesFor(r.issue) {
		r.t.Logf("%s: launch %s role=%s task=%s attempt=%s claim=%s gen=%d", label, launch.method, launch.spec.Role, launch.task, launch.attempt, launch.spec.Claim, launch.spec.Generation)
	}
	for _, call := range r.workerRuntimes[r.home].Calls() {
		if call.Method != "Spawn" && call.Method != "Resume" && call.Method != "Probe" {
			r.t.Logf("%s: runtime %s claim=%s incarnation=%s", label, call.Method, call.Locator.Claim, call.Locator.Incarnation)
		}
	}
	view := r.snapshot("diagnose-" + label)
	for _, set := range view.Checks {
		r.t.Logf("%s: check set %s %s serial=%d current=%t %+v", label, set.Repository, set.Head, set.Serial, set.Current, set.Checks)
	}
	for _, slot := range view.Tasks {
		r.t.Logf("%s: slot %s role=%s ready=%t launch_ready=%t attempt=%s release=%t", label, slot.ID, slot.Role, slot.Ready, slot.LaunchReady, slot.Attempt, slot.ReleaseRequired)
	}
	for _, a := range view.Attempts {
		commit, decision := "", a.Decision
		if a.Report != nil {
			commit = a.Report.Commit
		}
		r.t.Logf("%s: attempt %s task=%s commit=%s decision=%s stands=%t current=%t tested=%s not_passed=%v", label, a.ID, a.TaskKey, commit, decision, a.PassStands, a.Current, a.TestedCommit, a.ChecksNotPassed)
	}
}

func (r *rerunStory) checkRuns() []map[string]any {
	r.merges.mu.Lock()
	defer r.merges.mu.Unlock()
	return slices.Clone(r.merges.runs)
}

func (r *rerunStory) attemptsOf(view dispatch.WorkflowSnapshot, task string) []dispatch.WorkflowAttempt {
	return r.attempts(view, task)
}

func launchedAt(attempt dispatch.WorkflowAttempt) (string, string) {
	if len(attempt.Launches) == 0 {
		return "", ""
	}
	latest := attempt.Launches[len(attempt.Launches)-1]
	if latest.Placement == nil {
		return "", latest.Session
	}
	return latest.Placement.Revision, latest.Session
}

func (r *rerunStory) attemptOf(view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowAttempt {
	r.t.Helper()
	for _, a := range view.Attempts {
		if a.ID == id {
			return a
		}
	}
	r.t.Fatalf("the workflow of %s holds no attempt %s", r.issue, id)
	return dispatch.WorkflowAttempt{}
}

func (r *rerunStory) settled(id, decision string, stands bool) (dispatch.WorkflowSnapshot, bool) {
	var view dispatch.WorkflowSnapshot
	held := testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		view = r.snapshot("settled-" + id)
		for _, a := range view.Attempts {
			if a.ID == id {
				return a.Decision == decision && a.PassStands == stands
			}
		}
		return false
	})
	return view, held
}

func (r *rerunStory) currentAttempt(view dispatch.WorkflowSnapshot, task string) (dispatch.WorkflowAttempt, bool) {
	found := r.attempts(view, task)
	for i := len(found) - 1; i >= 0; i-- {
		if found[i].Current {
			return found[i], true
		}
	}
	return dispatch.WorkflowAttempt{}, false
}

func (r *rerunStory) setStrict(on bool) {
	r.t.Helper()
	setting := "off"
	if on {
		setting = "on"
	}
	r.board.env = append(r.board.env, "DISPATCH_FORWARD_MERGE_MANUAL_RESULTS="+setting)
	r.board.stop()
	r.board.start()
}

func (r *rerunStory) requireMergeWindow() {
	r.t.Helper()
	conn, err := pgx.Connect(r.t.Context(), r.board.database)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(r.t.Context())
	if _, err := conn.Exec(r.t.Context(), `update merge_window_repositories set required_checks = array['merge-window'] where repo = $1`, composedSourceRepo); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rerunStory) identity() map[string]string {
	r.t.Helper()
	setting := ""
	for _, kv := range r.board.env {
		if value, ok := strings.CutPrefix(kv, "DISPATCH_FORWARD_MERGE_MANUAL_RESULTS="); ok {
			setting = value
		}
	}
	sum, err := fileSHA256(r.board.binary)
	if err != nil {
		r.t.Fatal(err)
	}
	var database string
	conn, err := pgx.Connect(r.t.Context(), r.board.database)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(r.t.Context())
	if err := conn.QueryRow(r.t.Context(), `select current_database() || ':' || (select oid::text from pg_database where datname = current_database())`).Scan(&database); err != nil {
		r.t.Fatal(err)
	}
	return map[string]string{"binary": r.board.binary, "binary_sha256": sum, "database": database, "setting": setting}
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
