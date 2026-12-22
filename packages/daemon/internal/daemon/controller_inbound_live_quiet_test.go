//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	quietTreeTask  = "quiet-export"
	quietTreeBound = 2 * time.Minute
	quietTreeKind  = "tree-stalled"
)

func init() {
	controllerInboundScenarios["quiet-tree"] = testQuietTreeLive
}

func testQuietTreeLive(t *testing.T) {
	mode := os.Getenv("CONTROLLER_QUIET_TREE_MODE")
	if mode != "" && mode != "before" && mode != "missing-state" {
		t.Fatalf("unknown quiet-tree mode %q", mode)
	}
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	r := startRig(t, rigOptions{script: controllerInboundScript, model: rigModelStandin,
		supervising: func(_ *supervisor, f func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			apply = f
		},
	})
	w := &archWorld{rig: r, opts: archOptions{
		repos: []archRepoSpec{{name: "quiet-tree", files: map[string]string{"README.md": "# Export fixture\n"}}},
		panes: []string{"controller"},
	}, routes: map[claim.Token]string{}}
	work := filepath.Dir(w.home)
	w.stand = newArchStandin(t, filepath.Join(w.evidence, "model-requests"))
	w.setupRepositories()
	w.setupDispatch(work)
	w.setupModels(work)
	w.cfg.Gates.Design = []record.DesignStep{record.DesignStepSpec}
	w.cfg.Projects = map[string]config.Project{w.cfg.Project: {}}
	w.cfg.StalledTreeNotice = quietTreeBound
	w.cfg.GoalCheckInterval = 3 * time.Minute
	w.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	w.cfg.ControllerP0 = false
	t.Setenv("JJ_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(w.home, ".config"))

	repo := w.repos[0]
	root := w.rootIssue("Keep the export step open", goalLiveSpec(false), repo, nil)
	architect, worker, controller := w.token(root.Key, claim.RoleArchitect), w.token(root.Key, claim.RoleImplementer), claim.ControllerToken(w.project)
	g := &goalLive{archWorld: w, key: root.Key, architect: architect, planVersion: 1,
		client: dispatch.New(w.scratch.base, dispatch.BearerTransport(w.scratch.token, nil))}
	w.person(http.MethodPatch, "/api/v1/issues/"+root.Key, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	w.person(http.MethodPost, "/api/v1/artifacts/"+root.Primary+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	tasks := []goalLiveTask{{id: quietTreeTask, serves: "r-stamp", body: "Write the report timestamp."}}
	g.plan = g.upload(root.Key, "plan.md", goalLivePlanText(root.Key, root.Key, tasks))
	root = w.readIssue(root.Key)
	branch := claim.IssueBranch(root.Key)
	head := repo.git.Commit(t, branch, map[string]string{"timestamp.txt": "Initial export work\n"}, "Start the export")
	var pr struct {
		Number int `json:"number"`
	}
	status, body, err := dispatchExchange(&http.Client{Timeout: 15 * time.Second}, w.github, http.MethodPost,
		"/repos/"+repo.full()+"/pulls", map[string]string{"head": branch, "base": "main", "title": "Start the export"}, func(*http.Request) {})
	if err != nil || status != http.StatusCreated || json.Unmarshal(body, &pr) != nil || pr.Number == 0 {
		t.Fatalf("open the fixture pull request: HTTP %d %s (%v)", status, body, err)
	}
	seedQuietTree(t, g, root, repo.full(), branch, head, pr.Number, tasks, worker)
	w.worker(worker)
	w.route(controller, "controller")
	w.stand.set("worker", func(_ *archRequest) archAnswer { return archSay("I took the export task and made no change.") })
	w.stand.set("controller", func(_ *archRequest) archAnswer { return archSay("Received.") })
	w.stand.set("architect", quietTreeArchitect(root.Key, g.plan))
	if mode == "missing-state" {
		omitQuietTreeWorkerState(t, r, root.Key)
	}
	w.boot()

	inbound := &controllerInboundRig{rig: r, controller: controller}
	session := inbound.controllerSession()
	inbound.inboundRoleSession(architect)
	w.await("the architect to settle its opening turn", paneReady, func() bool {
		c, ok := w.heldClaim(architect)
		return ok && c.State == string(supervise.StateIdle) && c.Pending == nil
	})
	w.await("the implementer to take the open step and end its turn without a handoff", paneReady, func() bool {
		c, ok := w.heldClaim(worker)
		return ok && c.State == string(supervise.StateIdle) && c.Pending == nil && len(w.stand.seenOf("worker")) != 0
	})

	initial := quietTreeIssue(t, w, root.Key)
	if len(initial.Tasks) != 1 || initial.Tasks[0].ID != quietTreeTask || initial.Tasks[0].Claim != worker || initial.Tasks[0].Position != 1 ||
		initial.PullRequest == nil || initial.PullRequest.State != string(record.PullRequestOpen) || initial.PullRequest.Head != head {
		t.Fatalf("fixture did not start the single step and open pull request: %+v", initial)
	}
	workerState := initial.Workers[claim.RoleImplementer].Claim
	if workerState.State == "" || workerState.LastTurnEnd == nil {
		t.Fatalf("state has no settled implementer turn: %+v", workerState)
	}
	if _, err := apply(t.Context(), "e2e", "quiet-tree-open-timer:"+root.Key, intake.ProjectResumed{}); err != nil {
		t.Fatal(err)
	}
	var due time.Time
	testwait.WithinPolling(t, 30*time.Second, 250*time.Millisecond, "the root's goal timer to open", func() bool {
		return w.st.Pool().QueryRow(t.Context(), `select due_at from goal_checks where issue = $1`, root.Key).Scan(&due) == nil
	})
	testwait.WithinPolling(t, quietTreeBound+time.Minute, time.Second, "the worker and tree to exceed the old quiet bound", func() bool {
		state := quietTreeIssue(t, w, root.Key)
		return state.TreeMovedAt != nil && time.Since(*state.TreeMovedAt) > quietTreeBound &&
			time.Since(*workerState.LastTurnEnd) > quietTreeBound
	})
	if time.Now().After(due) {
		t.Fatalf("the goal check became due before the quiet observation: %s", due)
	}
	if _, err := apply(t.Context(), "e2e", "quiet-tree-admission-pass:"+root.Key, intake.ProjectResumed{}); err != nil {
		t.Fatal(err)
	}

	var doc dispatch.Artifact
	testwait.WithinPolling(t, max(45*time.Second, time.Until(due)+90*time.Second), 500*time.Millisecond, "the next goal check to write a Dispatch document", func() bool {
		doc = g.goalArtifact()
		return doc.ID != ""
	})
	ticks := w.roleNotices(architect, goalLiveKind)
	if len(ticks) != 1 || ticks[0].at.Before(due) {
		t.Fatalf("goal check notices = %+v, want one at or after %s", ticks, due)
	}
	text, err := g.client.DocumentVersion(t.Context(), doc.ID, doc.LatestVersion)
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(w.evidence, "quiet-tree-goal-check.md"), text)
	if !strings.Contains(text, fmt.Sprintf("Task %s: claim %s, no progress for ", quietTreeTask, workerState.State)) ||
		!strings.Contains(text, workerState.LastTurnEnd.Format(time.RFC3339Nano)) {
		t.Fatalf("goal-document-missing-stuck-task: %q", text)
	}
	final := quietTreeIssue(t, w, root.Key)
	workerNow := final.Workers[claim.RoleImplementer].Claim
	if workerNow.State != workerState.State || workerNow.LastTurnEnd == nil || !workerNow.LastTurnEnd.Equal(*workerState.LastTurnEnd) ||
		len(final.Tasks) != 1 || final.Tasks[0].Position != initial.Tasks[0].Position || final.Tasks[0].PhaseEntry != initial.Tasks[0].PhaseEntry ||
		final.PullRequest == nil || final.PullRequest.State != initial.PullRequest.State || final.PullRequest.Head != head || repo.git.Head(t, branch) != head {
		t.Fatalf("worker, task, or pull request moved in the fixture: state %s, tasks %+v, pull request %+v", workerNow.State, final.Tasks, final.PullRequest)
	}
	holder, live, err := w.roleHolder(controller)
	if err != nil || holder != session || live != notify.StateLive || len(w.stand.seenOf("controller")) == 0 {
		t.Fatalf("the sampled controller did not hold its role and run a turn: %q %q %v", holder, live, err)
	}
	notices := w.noticesFor(session, quietTreeKind)
	modelSaw := func() bool {
		for _, request := range w.stand.seenOf("controller") {
			if strings.Contains(request.recent, root.Key+" has stopped. The tree has been quiet") {
				return true
			}
		}
		return false
	}
	if mode == "before" {
		if len(notices) != 1 {
			t.Fatalf("the old build posts %d quiet-tree notices, want one", len(notices))
		}
		w.await("the controller's model to see the old quiet-tree notice", paneReady, modelSaw)
	} else if len(notices) != 0 || modelSaw() {
		t.Fatalf("unexpected-quiet-tree-notice: controller received %d notices", len(notices))
	}
	t.Logf("controller quiet-tree notices=%d; %s", len(notices), strings.TrimSpace(text))
}

func seedQuietTree(t *testing.T, g *goalLive, root archIssue, repo, branch, head string, number int, tasks []goalLiveTask, worker claim.Token) {
	t.Helper()
	now := time.Now().UTC()
	ctx := t.Context()
	if err := seedTransact(ctx, g.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: root.Key, Tree: root.Key, Project: g.cfg.Project, Title: root.Title, Repo: repo, GitHubRepo: repo,
			DefaultBranch: "main", Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress", Rank: root.Rank,
			Generation: 1, LastDispatchSeq: root.LastSeq, HandedOver: true}
		if err := g.records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Implementing}); err != nil {
			return err
		}
		if err := g.seedPlan(ctx, tx, root.Key, g.plan, tasks, false, now); err != nil {
			return err
		}
		issue, err := seedIssueAt(ctx, tx, g.records, issue, phase.Implementing)
		if err != nil {
			return err
		}
		if err := g.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: root.Key, Repo: repo, Branch: branch,
			Base: "main", Number: number, HeadSHA: head, State: record.PullRequestOpen, Generation: 1, Failing: []string{}}); err != nil {
			return err
		}
		if err := g.records.RecordWorkStart(ctx, tx, root.Key, 1, record.WorkStart{At: now, Generation: 1, Claim: g.architect, Summary: "The design is complete."}); err != nil {
			return err
		}
		if _, err := g.records.RecordDesignApproval(ctx, tx, root.Key, root.Primary, record.DesignStepSpec, 1, record.EventMark{Seq: root.LastSeq, At: now}); err != nil {
			return err
		}
		if err := g.records.PutGate(ctx, tx, record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: root.Primary,
			LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true}); err != nil {
			return err
		}
		if err := g.records.BaselineTold(ctx, tx, root.Key, root.Key, now); err != nil {
			return err
		}
		return g.admit(ctx, tx, root.Key)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.OpenTreeLifecycle(ctx, g.project, root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		token := g.admitLaunching(root.Key, role)
		writePrompt(t, g.cfg, token)
		task := "The design is approved. Leave the current plan in place."
		if token == worker {
			task = "Start the export task but leave its step and pull request open."
		}
		if err := g.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "quiet-tree-" + string(role), Task: task,
			Generation: 1, Phase: phase.Implementing, QueuedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func quietTreeIssue(t *testing.T, w *archWorld, key string) api.Issue {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), w.legion, "state", "--json", "--operator-token-file", w.cfg.OperatorTokenFile)
	cmd.Env = append(os.Environ(), "HOME="+w.home, "LEGION_DAEMON_URL="+w.d.base)
	var state api.State
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("legion state --json: %v", err)
	}
	if err := json.Unmarshal(out, &state); err != nil {
		t.Fatal(err)
	}
	issue, ok := state.Issues[key]
	if !ok {
		t.Fatalf("legion state --json enumerates no issue %s", key)
	}
	return issue
}

func quietTreeArchitect(key, plan string) func(*archRequest) archAnswer {
	return func(req *archRequest) archAnswer {
		if !strings.Contains(req.recent, "Run the goal check of "+key) &&
			!strings.Contains(req.last, "Run the goal check of "+key) && req.called("legion") == 0 {
			return archSay("The design is approved.")
		}
		var read struct {
			Record api.Issue `json:"record"`
		}
		for _, call := range req.calls {
			if strings.Contains(call.result, "Uploaded goal-check.md as version ") {
				return archSay("The goal check is recorded.")
			}
			if call.name == "legion" && call.input["op"] == "read_record" && call.answered {
				if err := json.Unmarshal([]byte(call.result), &read); err != nil {
					return archSay("I could not read the issue record.")
				}
			}
		}
		if read.Record.Key == "" {
			return archTool("legion", map[string]any{"op": "read_record", "issue": key})
		}
		body := "The state does not identify a stuck task."
		worker := read.Record.Workers[claim.RoleImplementer].Claim
		if worker.State != "" && worker.LastTurnEnd != nil && len(read.Record.Tasks) == 1 {
			if since := time.Since(*worker.LastTurnEnd); since > quietTreeBound {
				body = fmt.Sprintf("Task %s: claim %s, no progress for %s (since %s).", read.Record.Tasks[0].ID,
					worker.State, since.Truncate(time.Second), worker.LastTurnEnd.Format(time.RFC3339Nano))
			}
		}
		doc := fmt.Sprintf("# Goal check of %s\n\nSpec version: 1\\\nPlan: %s@v1\n\n## Outcome\n\n%s\n", key, plan, body)
		return archTool("bash", map[string]any{"command": "printf %s " + shellprefix.Word(doc) + " | dispatch artifact --issue " + shellprefix.Word(key) + " --name goal-check.md --content-file -"})
	}
}

func omitQuietTreeWorkerState(t *testing.T, r *rig, key string) {
	t.Helper()
	target, err := url.Parse(r.cfg.DaemonURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.URL.Path != "/legion/v1/issues/"+key+"/record" || response.StatusCode != http.StatusOK {
			return nil
		}
		var issue map[string]json.RawMessage
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&issue); err != nil {
			return err
		}
		var workers map[string]json.RawMessage
		if err := json.Unmarshal(issue["workers"], &workers); err != nil {
			return err
		}
		if _, ok := workers[string(claim.RoleImplementer)]; !ok {
			return fmt.Errorf("quiet-tree control has no implementer record to remove")
		}
		delete(workers, string(claim.RoleImplementer))
		issue["workers"], err = json.Marshal(workers)
		if err != nil {
			return err
		}
		out, err := json.Marshal(issue)
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(out))
		response.ContentLength = int64(len(out))
		response.Header.Set("Content-Length", strconv.Itoa(len(out)))
		return nil
	}
	server := httptest.NewUnstartedServer(proxy)
	_ = server.Listener.Close()
	server.Listener, err = testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	r.cleanupAfterPanes(server.Close)
	r.rt.daemonURL = server.URL
}
