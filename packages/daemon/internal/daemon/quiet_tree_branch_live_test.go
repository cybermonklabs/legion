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
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	quietTreeTask  = "quiet-export"
	quietTreeBound = 2 * time.Minute
	quietTreeKind  = "tree-stalled"
)

func TestQuietTreeBranchLive(t *testing.T) {
	mode := os.Getenv("QUIET_TREE_BRANCH_ARM")
	switch mode {
	case "missing-state", "current", "before", "design-off", "design-off-before":
	default:
		t.Fatalf("unknown QUIET_TREE_BRANCH_ARM %q", mode)
	}
	// design-off: the project's design gate is off, so no goal opens and the daemon's tree-stalled
	// notice alone carries the fact (reading (A)); the other modes keep the spec design step on (B).
	designOff := strings.HasPrefix(mode, "design-off")
	var apply func(context.Context, string, string, intake.Fact) (intake.Result, error)
	issuer, identity := firstMessageIdentity(t)
	r := startRig(t, rigOptions{script: controllerInboundScript, model: rigModelStandin,
		dispatch: true, dispatchTokenFile: identity,
		dispatchEnv: []string{"DISPATCH_IDENTITY=cookie", "DISPATCH_DEV_SIGNIN=1", "DISPATCH_INSECURE_COOKIE=1"},
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal},
		supervising: func(_ *supervisor, f func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			apply = f
		},
	})
	w := &archWorld{rig: r, opts: archOptions{
		repos: []archRepoSpec{{name: "quiet-tree", files: map[string]string{"README.md": "# Export fixture\n"}}},
		panes: []string{"controller"},
	}, routes: map[claim.Token]string{}}
	w.stand = newArchStandin(t, filepath.Join(w.evidence, "model-requests"))
	w.setupRepositories()
	w.setupModels(filepath.Dir(w.home))
	dispatchBin := filepath.Join(filepath.Dir(w.home), "pi-envoy", "bin")
	if _, err := os.Stat(filepath.Join(dispatchBin, "dispatch")); err != nil {
		t.Fatalf("find the checkout's packed Dispatch CLI: %v", err)
	}
	w.rt.environment = append(w.rt.environment, "PATH="+workerbin.Path(dispatchBin+string(os.PathListSeparator)+os.Getenv("PATH"), w.cfg.StateDir))
	w.cfg.Gates.Design = []record.DesignStep{record.DesignStepSpec}
	if designOff {
		w.cfg.Gates.Design = []record.DesignStep{}
	}
	t.Logf("quiet-tree mode=%s design steps=%v", mode, w.cfg.Gates.Design)
	w.cfg.GoalCheckInterval = 3 * time.Minute
	w.cfg.ControllerLaunch, w.cfg.ControllerP0 = config.ControllerLaunchDaemon, false
	setQuietTreeBound(t, &w.cfg, quietTreeBound)
	// The project exists before the task client authorizes the daemon for it (PROJECT_NOT_FOUND).
	controllerInboundSignIn(t, w.scratch.base).request(t, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": w.cfg.Project, "name": "Quiet tree proof"}, http.StatusCreated, nil)
	// firstMessageTaskClient moves the daemon to the broker identity and clears the token file, but
	// with a tmux runtime whose backends are not Codex alone the daemon's boot still reads
	// dispatch_token_file (bootreads.go), so the daemon keeps the rig's file, as the controller
	// inbound proof does (controller_inbound_live_test.go: DispatchTokenFile and the broker together).
	daemonTokenFile := w.rt.dispatchTokenFile
	if daemonTokenFile == "" {
		t.Fatal("the rig wrote no Dispatch token file for the daemon (startRig without scratch Dispatch?)")
	}
	taskClient := firstMessageTaskClient(t, r, w.scratch.base)
	w.cfg.DispatchTokenFile = daemonTokenFile
	// firstMessageTaskClient restarts scratch Dispatch (acceptProofsAt), which ends a sign-in made
	// before it (401 NO_IDENTITY), so the person signs in after it.
	person := controllerInboundSignIn(t, w.scratch.base)
	repo := w.repos[0]
	person.request(t, http.MethodPut, "/api/v1/projects/"+w.cfg.Project+"/default-repository", map[string]string{"repo": repo.full()}, http.StatusOK, nil)
	var root archIssue
	const spec = "# Report exports\n\n:::requirement{#r-stamp}\nInclude the UTC creation timestamp.\n:::\n"
	person.request(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": w.cfg.Project, "title": "Keep the export step open", "spec": spec, "repo": repo.full(), "force": true}, http.StatusCreated, &root)
	if root.Key == "" || root.Primary == "" {
		t.Fatalf("issue lacks its key or primary spec: %+v", root)
	}
	issueURL := "/api/v1/issues/" + root.Key
	person.request(t, http.MethodPatch, issueURL, map[string]string{"status": "todo"}, http.StatusOK, nil)
	person.request(t, http.MethodPatch, issueURL, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	person.request(t, http.MethodPatch, issueURL, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
	person.request(t, http.MethodPost, "/api/v1/artifacts/"+root.Primary+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	var plan struct{ Artifact struct{ ID string } }
	planBody := fmt.Sprintf("# Export work\n\n:::plan_task{#%s steps=\"implementer tester reviewer\" serves=\"dispatch://%s/spec#b-r-stamp\"}\nWrite the report timestamp.\n:::\n", quietTreeTask, root.Key)
	person.request(t, http.MethodPost, issueURL+"/artifacts", map[string]string{"name": "plan.md", "content": planBody}, http.StatusCreated, &plan)
	person.request(t, http.MethodGet, issueURL, nil, http.StatusOK, &root)
	if plan.Artifact.ID == "" {
		t.Fatal("Dispatch created the plan without an artifact id")
	}
	w.clone(repo, w.rt.workDir(repo.full(), root.Key))
	architect, controller := w.token(root.Key, claim.RoleArchitect), claim.ControllerToken(w.project)
	branch := claim.IssueBranch(root.Key)
	head := repo.git.Commit(t, branch, map[string]string{"timestamp.txt": "Initial export work\n"}, "Start the export")
	var pr struct {
		Number int `json:"number"`
	}
	status, body, err := dispatchExchange(&http.Client{Timeout: 15 * time.Second}, w.github, http.MethodPost,
		"/repos/"+repo.full()+"/pulls", map[string]string{"head": branch, "base": "main", "title": "Start the export"}, func(*http.Request) {})
	if err != nil || status != http.StatusCreated || json.Unmarshal(body, &pr) != nil || pr.Number == 0 {
		t.Fatalf("open fixture pull request: HTTP %d %s (%v)", status, body, err)
	}
	selected, err := taskClient.PutTaskPlan(t.Context(), root.Key, workflow.PlanID(root.Key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner",
		Tasks: []dispatch.WorkflowTask{{ID: quietTreeTask, Role: "implementer", Type: "implementation",
			Agent: "implementer", Needs: []string{}, Merges: new(false), Text: "Write the report timestamp."}},
	})
	if err != nil || len(selected.Tasks) != 1 || selected.Tasks[0].ID != quietTreeTask {
		t.Fatalf("select the quiet export task in Dispatch: plan=%+v err=%v", selected, err)
	}
	seedQuietTreeBranch(t, w, root, repo.full(), branch, head, pr.Number, architect, !designOff)
	workerModel := w.token(root.Key, claim.RoleImplementer)
	w.worker(workerModel)
	w.route(controller, "controller")
	overlays := w.rt.overlays
	w.rt.overlays = func(token claim.Token) []string {
		if token == architect || token == controller {
			return overlays(token)
		}
		return overlays(workerModel)
	}
	w.stand.set("worker", func(*archRequest) archAnswer { return archSay("I took the export task and made no change.") })
	w.stand.set("controller", func(*archRequest) archAnswer { return archSay("Received.") })
	w.stand.set("architect", quietTreeBranchArchitect(root.Key, plan.Artifact.ID))
	var workerClaim atomic.Pointer[claim.Token]
	var omitted *atomic.Int32
	if mode == "missing-state" {
		omitted = omitQuietTreeBranchState(t, r, root.Key, &workerClaim)
	}
	w.boot()
	t.Cleanup(func() { saveQuietTreeEvidence(t, w, root.Key) })

	inbound := &controllerInboundRig{rig: r, person: person, controller: controller, architect: architect, rootIssue: root.Key}
	session := inbound.controllerSession()
	architectSession := inbound.inboundRoleSession(architect)
	inbound.awaitInboundIdle(architect)
	attempt, launch := firstMessageTaskAttempt(t, r, taskClient, root.Key, claim.RoleImplementer)
	saved, found, err := w.st.LatestTaskLaunch(t.Context(), root.Key, attempt.TaskKey, attempt.ID)
	if err != nil || !found || saved.Claim == "" || saved.Session != launch.Session || saved.Launch != launch.Number {
		t.Fatalf("the native task launch did not identify the real worker: claim=%s session=%s launch=%d found=%t err=%v",
			saved.Claim, saved.Session, saved.Launch, found, err)
	}
	worker := saved.Claim
	workerClaim.Store(&worker)
	w.await("the implementer to leave the first real turn idle", paneReady, func() bool {
		c, ok := w.heldClaim(worker)
		return ok && c.Session == launch.Session && c.LastTurnEnd != nil && !c.InTurn && len(w.stand.seenOf("worker")) != 0
	})
	assertQuietTreeBranchAttempt(t, taskClient, root.Key, attempt.ID, launch)
	assertQuietTreeBranchPull(t, w, repo, branch, head, pr.Number)
	initial := w.d.state().Issues[root.Key]
	if initial.Key != root.Key {
		t.Fatalf("operator state holds no %s", root.Key)
	}
	workerState := initial.Claims[worker].Claim
	if workerState.State == "" || workerState.LastTurnEnd == nil || initial.TreeMovedAt == nil {
		t.Fatalf("settled implementer or last movement absent: claim=%+v tree=%v", workerState, initial.TreeMovedAt)
	}
	applyQuietTreeBranch(t, apply, "quiet-tree-open:"+root.Key)
	var due time.Time
	if !designOff {
		w.await("the root's goal timer to open", 30*time.Second, func() bool {
			return w.st.Pool().QueryRow(t.Context(), `select due_at from goal_checks where issue = $1`, root.Key).Scan(&due) == nil
		})
	}
	w.await("the worker and tree to exceed the old quiet bound", quietTreeBound+time.Minute, func() bool {
		state := w.d.state().Issues[root.Key]
		return state.TreeMovedAt != nil && time.Since(*state.TreeMovedAt) > quietTreeBound && time.Since(*workerState.LastTurnEnd) > quietTreeBound
	})
	elapsed := time.Since(*workerState.LastTurnEnd)
	if !designOff && !time.Now().Before(due) {
		t.Fatalf("goal check came due before the quiet observation: %s", due)
	}
	t.Logf("quiet-tree bound=%s claim-elapsed=%s tree-elapsed=%s claim=%s task=%s attempt=%s launch=%d open-pr=%d head=%s", quietTreeBound,
		elapsed, time.Since(*initial.TreeMovedAt), workerState.State, attempt.Task, attempt.ID, launch.Number, pr.Number, head)
	// The controller's stored entries up to here; design-off reads every later one that names the root.
	var windowSeq uint64
	for _, stored := range w.storedFor(session) {
		windowSeq = max(windowSeq, stored.seq)
	}
	// For the reader (check 4): what reached the controller session and the architect session, as JetStream
	// stored it, saved when the test ends, with the stream's metadata when the window opens (here, before the
	// after-bound pass) and when it is read; the reader judges coverage from the metadata alone.
	windowMeta := quietTreeStreamMeta(w)
	t.Cleanup(func() { saveQuietTreeStream(t, w, root.Key, session, architectSession, windowSeq, windowMeta) })
	applyQuietTreeBranch(t, apply, "quiet-tree-after-bound:"+root.Key)
	oldReason := root.Key + " has stopped. The tree has been quiet"

	ordinary := "quiet-tree-ordinary-" + randomSuffix(t)
	person.request(t, http.MethodPost, "/api/v2/agents/"+session+"/messages", map[string]string{"body": ordinary, "delivery": "steer"}, http.StatusCreated, nil)
	w.await("one ordinary controller receipt and model input in the sampled session", paneReady, func() bool {
		return quietTreeOrdinaryReceipts(w, session, ordinary) == 1 && quietTreeModelInputs(w.stand, "controller", ordinary) > 0
	})
	t.Logf("ordinary receipt=1 same-session=%s model input=%d marker=%s", session, quietTreeModelInputs(w.stand, "controller", ordinary), ordinary)
	if designOff {
		quietTreeDesignOff(t, w, mode, apply, root.Key, session, architect, ordinary, windowSeq)
		// The quiet root stayed as it was: the one open task and attempt, the open pull request at
		// its head, and the worker's claim with the same state, session and last turn end.
		assertQuietTreeBranchAttempt(t, taskClient, root.Key, attempt.ID, launch)
		assertQuietTreeBranchPull(t, w, repo, branch, head, pr.Number)
		if now := w.d.state().Issues[root.Key].Claims[worker].Claim; now.State != workerState.State || now.Session != workerState.Session ||
			now.LastTurnEnd == nil || !now.LastTurnEnd.Equal(*workerState.LastTurnEnd) {
			t.Fatalf("worker moved: claim=%+v", now)
		}
		return
	}
	client := dispatch.New(w.scratch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(w.scratch.token, nil))
	var doc dispatch.Artifact
	w.await("the architect's goal check to write a Dispatch document", max(45*time.Second, time.Until(due)+90*time.Second), func() bool {
		docs, err := client.Artifacts(t.Context(), root.Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range docs {
			if candidate.Slug == "goal-check-md" {
				doc = candidate
				return true
			}
		}
		return false
	})
	ticks := w.roleNotices(architect, string(record.GoalCheckNotice))
	if len(ticks) != 1 || ticks[0].at.Before(due) {
		t.Fatalf("goal check receipts = %+v, want one at or after %s", ticks, due)
	}
	var goalVersion struct {
		Markdown string           `json:"markdown"`
		Authors  []dispatch.Actor `json:"authors"`
	}
	person.request(t, http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", doc.ID, doc.LatestVersion), nil, http.StatusOK, &goalVersion)
	// For the goal-link reader (check 9): the version as Dispatch returns it (authors, time) and the goal-check receipts.
	var goalRaw json.RawMessage
	person.request(t, http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", doc.ID, doc.LatestVersion), nil, http.StatusOK, &goalRaw)
	saveQuietTreeGoalLink(t, w, root.Key, architectSession, ticks, doc.ID, doc.LatestVersion, goalRaw)
	if len(goalVersion.Authors) != 1 || goalVersion.Authors[0].Kind != "session" || goalVersion.Authors[0].ID != architectSession {
		t.Fatalf("Dispatch goal-document author = %+v, want architect session %s", goalVersion.Authors, architectSession)
	}
	text := goalVersion.Markdown
	writeProofFile(t, filepath.Join(w.evidence, "quiet-tree-goal-check.md"), text)
	if quietTreeModelInputs(w.stand, "architect", "Run the goal check of "+root.Key) < 1 {
		t.Fatal("goal check did not start a model turn in the architect role")
	}
	if mode == "missing-state" && omitted.Load() != 1 {
		t.Fatalf("missing state proxy changed %d responses, want one real role read", omitted.Load())
	}
	t.Logf("architect=%s artifact=%s version=%d goal receipt at=%s due=%s document=%q", architectSession,
		doc.ID, doc.LatestVersion, ticks[0].at, due, strings.TrimSpace(text))
	final := w.d.state().Issues[root.Key]
	assertQuietTreeBranchAttempt(t, taskClient, root.Key, attempt.ID, launch)
	assertQuietTreeBranchPull(t, w, repo, branch, head, pr.Number)
	workerNow := final.Claims[worker].Claim
	if workerNow.State != workerState.State || workerNow.Session != workerState.Session || workerNow.LastTurnEnd == nil || !workerNow.LastTurnEnd.Equal(*workerState.LastTurnEnd) {
		t.Fatalf("worker moved: claim=%+v", workerNow)
	}
	holder, live, err := w.roleHolder(controller)
	if err != nil || holder != session || live != notify.StateLive || quietTreeOrdinaryReceipts(w, session, ordinary) != 1 {
		t.Fatalf("sampled controller changed or ordinary receipt became ambiguous: holder=%s state=%s err=%v", holder, live, err)
	}
	prefix := fmt.Sprintf("Task %s: claim %s, no progress for ", attempt.Task, workerState.State)
	_, outcome, hasOutcome := strings.Cut(text, "## Outcome")
	from, found := strings.CutPrefix(strings.TrimSpace(outcome), prefix)
	durationText, _, _ := strings.Cut(from, " (since ")
	duration, durationErr := time.ParseDuration(durationText)
	if !hasOutcome || !found || durationErr != nil || duration < quietTreeBound || !strings.Contains(text, workerState.LastTurnEnd.Format(time.RFC3339Nano)) {
		t.Fatalf("goal-document-missing-stuck-task: %q", text)
	}
	// The quiet bound passed minutes ago; give a notice already queued one more minute to arrive,
	// and stop waiting as soon as the controller session holds one and its model saw it.
	for wait := time.Now().Add(time.Minute); time.Now().Before(wait); time.Sleep(2 * time.Second) {
		if len(w.noticesFor(session, quietTreeKind)) > 0 && quietTreeModelInputs(w.stand, "controller", oldReason) > 0 {
			break
		}
	}
	old := w.noticesFor(session, quietTreeKind)
	oldModel := quietTreeModelInputs(w.stand, "controller", oldReason)
	for _, receipt := range old {
		t.Logf("old receipt session=%s seq=%d event=%s %s", session, receipt.seq, rigEventID(receipt.data), receipt.reason)
	}
	architectNotices := w.roleNotices(architect, quietTreeKind)
	t.Logf("architect %s tree-stalled receipts=%d", architect, len(architectNotices))
	for _, notice := range architectNotices {
		t.Logf("architect receipt %s seq=%d at=%s event=%s reason=%q", architect, notice.seq, notice.at.Format(time.RFC3339Nano), rigEventID(notice.data), notice.reason)
	}
	if mode == "before" {
		if len(old) != 1 || oldModel == 0 {
			t.Fatalf("before-build-missing-quiet-tree-notice: controller received %d old receipts and %d model inputs, want 1 and at least 1", len(old), oldModel)
		}
		t.Logf("controller ordinary receipt=1 old receipts=1 old model inputs=%d; same session=%s; document elapsed=%s", oldModel, session, duration)
		return
	}
	if len(old) != 0 || oldModel != 0 {
		t.Fatalf("unexpected-quiet-tree-notice: controller received %d old receipts and %d model inputs", len(old), oldModel)
	}
	t.Logf("controller ordinary receipt=1 old receipts=0 old model inputs=0; same session=%s; document elapsed=%s", session, duration)
}

// seedQuietTreeBranch stores the approved, handed-over root with its open pull request and admits it.
// gate stores the spec design gate opened and approved (design on); with the design gate off there is none.
func seedQuietTreeBranch(t *testing.T, w *archWorld, root archIssue, repo, branch, head string, number int, architect claim.Token, gate bool) {
	t.Helper()
	now, ctx := time.Now().UTC(), t.Context()
	if err := seedTransact(ctx, w.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: root.Key, Tree: root.Key, Project: w.cfg.Project, Title: root.Title, Repo: repo, GitHubRepo: repo,
			DefaultBranch: "main", Phase: phase.Implementing, Status: "in_progress", DispatchStatus: "in_progress", Rank: root.Rank,
			Generation: 1, LastDispatchSeq: root.LastSeq, HandedOver: true}
		if err := w.records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Admitted}); err != nil {
			return err
		}
		if err := w.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: root.Key, Repo: repo, Branch: branch,
			Base: "main", Number: number, HeadSHA: head, State: record.PullRequestOpen, Generation: 1, Failing: []string{}}); err != nil {
			return err
		}
		if gate {
			if err := w.records.PutGate(ctx, tx, record.DesignGate{Issue: root.Key, Step: record.DesignStepSpec, ArtifactID: root.Primary,
				LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: record.EventMark{Seq: root.LastSeq, At: now}, EverOpened: true}); err != nil {
				return err
			}
		}
		if err := w.records.BaselineTold(ctx, tx, root.Key, root.Key, now); err != nil {
			return err
		}
		return w.admit(ctx, tx, root.Key)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.OpenTreeLifecycle(ctx, w.project, root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	token := w.admitLaunching(root.Key, claim.RoleArchitect)
	if token != architect {
		t.Fatalf("architect launch token = %s, want %s", token, architect)
	}
	writePrompt(t, w.cfg, token)
	if err := w.st.PutDelivery(ctx, token, supervise.Delivery{ID: "quiet-tree-architect",
		Task:       "The design is approved. Leave the current plan in place.",
		Generation: 1, Phase: phase.Admitted, QueuedAt: now}); err != nil {
		t.Fatal(err)
	}
}

func assertQuietTreeBranchAttempt(t *testing.T, client *dispatch.HTTPClient, issue, id string, launch dispatch.WorkflowLaunch) {
	t.Helper()
	state, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Tasks) != 1 || state.Tasks[0].ID != quietTreeTask || state.Tasks[0].Attempt != id ||
		state.Tasks[0].ClosedAt != nil || state.Tasks[0].Cancelled || len(state.Attempts) != 1 {
		t.Fatalf("Dispatch does not hold the single open task and unchanged attempt: tasks=%+v attempts=%+v", state.Tasks, state.Attempts)
	}
	attempt := state.Attempts[0]
	if attempt.ID != id || !attempt.Current || attempt.Report != nil || len(attempt.Launches) != 1 ||
		attempt.Launches[0].Session != launch.Session || attempt.Launches[0].Number != launch.Number ||
		attempt.Launches[0].Retired || attempt.Launches[0].EndedAt != nil {
		t.Fatalf("Dispatch task launch moved: %+v", attempt)
	}
}

func assertQuietTreeBranchPull(t *testing.T, w *archWorld, repo *archRepo, branch, head string, number int) {
	t.Helper()
	var pull struct {
		State string `json:"state"`
		Head  struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	status, body, err := dispatchExchange(&http.Client{Timeout: 15 * time.Second}, w.github, http.MethodGet,
		fmt.Sprintf("/repos/%s/pulls/%d", repo.full(), number), nil, func(*http.Request) {})
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &pull) != nil || pull.State != "open" ||
		pull.Head.SHA != head || repo.git.Head(t, branch) != head {
		t.Fatalf("open pull request or Git branch changed: HTTP %d %s (%v), want head %s", status, body, err, head)
	}
}

func applyQuietTreeBranch(t *testing.T, apply func(context.Context, string, string, intake.Fact) (intake.Result, error), id string) {
	t.Helper()
	if apply == nil {
		t.Fatal("rig did not furnish the real daemon intake")
	}
	result, err := apply(t.Context(), "e2e", id, intake.ProjectResumed{})
	if err != nil || result.Refusal != nil || result.Duplicate {
		t.Fatalf("apply %s: %+v, %v", id, result, err)
	}
}

func quietTreeModelInputs(stand *archStandin, pane, text string) int {
	count := 0
	for _, request := range stand.seenOf(pane) {
		if request.kind == "turn" && strings.Contains(request.recent, text) {
			count++
		}
	}
	return count
}

func quietTreeOrdinaryReceipts(w *archWorld, session, text string) int {
	count := 0
	for _, stored := range w.storedFor(session) {
		if bytes.Contains(stored.data, []byte(text)) {
			count++
		}
	}
	return count
}

func quietTreeBranchArchitect(key, plan string) func(*archRequest) archAnswer {
	return func(req *archRequest) archAnswer {
		if !strings.Contains(req.recent, "Run the goal check of "+key) && !strings.Contains(req.last, "Run the goal check of "+key) && req.called("legion") == 0 {
			return archSay("The design is approved.")
		}
		var read struct {
			Record api.Issue `json:"record"`
		}
		var workflow dispatch.WorkflowSnapshot
		workflowRead := "dispatch api --path " + shellprefix.Word("/api/v2/issues/"+key+"/workflow")
		for _, call := range req.calls {
			if !call.answered {
				continue
			}
			switch {
			case call.name == "legion" && call.input["op"] == "read_record":
				if err := json.Unmarshal([]byte(call.result), &read); err != nil {
					return archSay("I could not read the issue record.")
				}
			case call.name == "bash" && call.input["command"] == workflowRead:
				if err := json.Unmarshal([]byte(call.result), &workflow); err != nil {
					return archSay("I could not read the task workflow.")
				}
			case call.name == "bash":
				return archSay("The goal check is recorded.")
			}
		}
		if read.Record.Key == "" {
			return archTool("legion", map[string]any{"op": "read_record", "issue": key})
		}
		if workflow.Issue == "" {
			return archTool("bash", map[string]any{"command": workflowRead})
		}
		body := "The state does not identify a stuck task."
		if workflow.Issue == read.Record.Key && len(workflow.Tasks) == 1 && len(workflow.Attempts) == 1 {
			task, attempt := workflow.Tasks[0], workflow.Attempts[0]
			if task.Attempt == attempt.ID && attempt.Current && attempt.Report == nil && len(attempt.Launches) == 1 {
				session := attempt.Launches[0].Session
				for _, worker := range read.Record.Claims {
					c := worker.Claim
					if session != "" && c.Session == session && c.State != "" && c.LastTurnEnd != nil && time.Since(*c.LastTurnEnd) > quietTreeBound {
						body = fmt.Sprintf("Task %s: claim %s, no progress for %s (since %s).", task.ID,
							c.State, time.Since(*c.LastTurnEnd).Truncate(time.Second), c.LastTurnEnd.Format(time.RFC3339Nano))
					}
				}
			}
		}
		doc := fmt.Sprintf("# Goal check of %s\n\nSpec version: 1\\\nPlan: %s@v1\n\n## Outcome\n\n%s\n", read.Record.Key, plan, body)
		return archTool("bash", map[string]any{"command": "printf %s " + shellprefix.Word(doc) + " | dispatch artifact --issue " + shellprefix.Word(read.Record.Key) + " --name goal-check.md --content-file -"})
	}
}

func omitQuietTreeBranchState(t *testing.T, r *rig, key string, workerClaim *atomic.Pointer[claim.Token]) *atomic.Int32 {
	t.Helper()
	target, err := url.Parse(r.cfg.DaemonURL)
	if err != nil {
		t.Fatal(err)
	}
	var removed atomic.Int32
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.URL.Path != "/legion/v1/issues/"+key+"/record" || response.StatusCode != http.StatusOK {
			return nil
		}
		token := workerClaim.Load()
		if token == nil {
			return nil
		}
		worker := *token
		var issue map[string]json.RawMessage
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&issue); err != nil {
			return err
		}
		var claims map[claim.Token]api.IssueClaimView
		if err := json.Unmarshal(issue["claims"], &claims); err != nil {
			return err
		}
		view, exists := claims[worker]
		if !exists || view.Claim.State == "" || view.Claim.LastTurnEnd == nil {
			return fmt.Errorf("quiet-tree control found no existing claim state and last movement for %s", worker)
		}
		delete(claims, worker)
		issue["claims"], err = json.Marshal(claims)
		if err != nil {
			return err
		}
		var workers map[claim.Role]json.RawMessage
		if err := json.Unmarshal(issue["workers"], &workers); err != nil {
			return err
		}
		delete(workers, claim.RoleImplementer)
		issue["workers"], err = json.Marshal(workers)
		if err != nil {
			return err
		}
		delete(issue, "treeMovedAt")
		delete(issue, "quietHours")
		out, err := json.Marshal(issue)
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(out))
		response.ContentLength = int64(len(out))
		response.Header.Set("Content-Length", strconv.Itoa(len(out)))
		removed.Add(1)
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
	return &removed
}

const (
	quietTreeToldArchitect  = "admission: told the root's architect its tree has stopped"
	quietTreeToldController = "admission: told the controller a tree has stopped"
)

// quietTreeDesignOff is reading (A), the route with the design gate off: after the quiet bound the
// daemon's admission pass tells the root's architect, once, and the same live controller session,
// which took the ordinary message, gets nothing about the tree. In design-off-before (the build before
// the retirement) the same observer must instead see the old controller notice.
func quietTreeDesignOff(t *testing.T, w *archWorld, mode string, apply func(context.Context, string, string, intake.Fact) (intake.Result, error),
	root, session string, architect claim.Token, ordinary string, windowSeq uint64) {
	t.Helper()
	oldReason := root + " has stopped. The tree has been quiet"
	for wait := time.Now().Add(2 * time.Minute); time.Now().Before(wait); time.Sleep(2 * time.Second) {
		controllerSeen := len(w.noticesFor(session, quietTreeKind)) > 0 && quietTreeModelInputs(w.stand, "controller", oldReason) > 0
		architectSeen := len(w.roleNotices(architect, quietTreeKind)) > 0 && quietTreeModelInputs(w.stand, "architect", oldReason) > 0
		if controllerSeen || architectSeen {
			break
		}
	}
	// One more admission pass over the still-quiet tree: a second notice of the same stall would come from it.
	applyQuietTreeBranch(t, apply, "quiet-tree-recheck:"+root)
	time.Sleep(30 * time.Second)

	old := w.noticesFor(session, quietTreeKind)
	oldModel := quietTreeModelInputs(w.stand, "controller", oldReason)
	for _, receipt := range old {
		t.Logf("old receipt session=%s seq=%d event=%s %s", session, receipt.seq, rigEventID(receipt.data), receipt.reason)
	}
	naming := 0
	for _, stored := range w.storedFor(session) {
		if stored.seq > windowSeq && !bytes.Contains(stored.data, []byte(ordinary)) && bytes.Contains(stored.data, []byte(root)) {
			naming++
			t.Logf("controller entry naming %s after the quiet bound: session=%s seq=%d %s", root, session, stored.seq, archHead(string(stored.data), 600))
		}
	}
	notices := w.roleNotices(architect, quietTreeKind)
	architectModel := quietTreeModelInputs(w.stand, "architect", oldReason)
	for _, notice := range notices {
		t.Logf("architect receipt %s seq=%d at=%s event=%s reason=%q", architect, notice.seq, notice.at.Format(time.RFC3339Nano), rigEventID(notice.data), notice.reason)
	}
	told := map[string]int{}
	for _, line := range w.daemon.matching(func(kept loggedRecord) bool {
		return (kept.Message == quietTreeToldArchitect || kept.Message == quietTreeToldController) && fmt.Sprint(kept.Attrs["issue"]) == root
	}) {
		told[line.Message]++
		t.Logf("daemon log %q %v", line.Message, line.Attrs)
	}
	published := w.daemon.matching(func(kept loggedRecord) bool {
		return kept.Message == "outbox notice published" && fmt.Sprint(kept.Attrs["kind"]) == quietTreeKind && fmt.Sprint(kept.Attrs["issue"]) == root
	})
	for _, line := range published {
		t.Logf("daemon log %q %v", line.Message, line.Attrs)
	}
	var goals int
	if err := w.st.Pool().QueryRow(t.Context(), `select count(*) from goal_checks where issue = $1`, root).Scan(&goals); err != nil {
		t.Fatal(err)
	}
	if goals != 0 {
		t.Fatalf("design-off-goal-check-opened: %d goal timers of %s with the design gate off", goals, root)
	}
	if mode == "design-off-before" {
		if len(old) != 1 || oldModel == 0 {
			t.Fatalf("before-build-missing-quiet-tree-notice: controller received %d old receipts and %d model inputs, want 1 and at least 1", len(old), oldModel)
		}
		t.Logf("design-off controller ordinary receipt=1 old receipts=1 old model inputs=%d; same session=%s; architect tree-stalled receipts=%d; told-controller lines=%d",
			oldModel, session, len(notices), told[quietTreeToldController])
		return
	}
	if len(old) != 0 || oldModel != 0 || naming != 0 {
		t.Fatalf("unexpected-quiet-tree-notice: controller received %d old receipts and %d model inputs; %d later entries of session %s name %s",
			len(old), oldModel, naming, session, root)
	}
	if len(notices) != 1 || architectModel == 0 {
		t.Fatalf("design-off-missing-architect-notice: architect received %d tree-stalled receipts and %d model inputs, want 1 and at least 1", len(notices), architectModel)
	}
	reason := notices[0].reason
	if !strings.HasPrefix(reason, oldReason+" for ") || !strings.Contains(reason, " hours.") {
		t.Fatalf("design-off-notice-text: the architect's notice does not name %s and its quiet hours: %q", root, reason)
	}
	architectPublished := 0
	for _, line := range published {
		if fmt.Sprint(line.Attrs["architect"]) == string(architect) {
			architectPublished++
		}
	}
	if told[quietTreeToldArchitect] != 1 || told[quietTreeToldController] != 0 || len(published) != 1 || architectPublished != 1 {
		t.Fatalf("design-off-log-lines: told-architect=%d told-controller=%d published tree-stalled=%d (to %s: %d), want 1, 0, 1 and 1",
			told[quietTreeToldArchitect], told[quietTreeToldController], len(published), architect, architectPublished)
	}
	t.Logf("design-off architect tree-stalled receipts=1 model inputs=%d published=1 told=1; controller ordinary receipt=1 old receipts=0 old model inputs=0 later entries naming the root=0; same session=%s; reason=%q",
		architectModel, session, reason)
}

// saveQuietTreeEvidence keeps, for kit/controller-record-reader.py, the daemon's whole log and the
// store's record of root's notices: outbox rows of kind tree-stalled and the retained controller
// notices (published_controller_notices). A query that fails is written as <name>_error.
func saveQuietTreeEvidence(t *testing.T, w *archWorld, root string) {
	var logLines bytes.Buffer
	for _, kept := range w.daemon.matching(func(loggedRecord) bool { return true }) {
		attrs := map[string]string{}
		for key, value := range kept.Attrs {
			attrs[key] = fmt.Sprint(value)
		}
		line, _ := json.Marshal(map[string]any{"msg": kept.Message, "attrs": attrs})
		logLines.Write(append(line, '\n'))
	}
	writeProofFile(t, filepath.Join(w.evidence, "quiet-tree-daemon-log.jsonl"), logLines.String())
	dump := map[string]any{"root": root}
	read := func(name, query string) {
		rows, err := w.st.Pool().Query(context.Background(), query, root)
		if err != nil {
			dump[name+"_error"] = err.Error()
			return
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				dump[name+"_error"] = err.Error()
				return
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			dump[name+"_error"] = err.Error()
			return
		}
		dump[name] = out
	}
	read("outbox", `select row_to_json(o)::text from outbox o where issue = $1 and payload->>'kind' = 'tree-stalled'`)
	read("published_controller_notices", `select row_to_json(p)::text from published_controller_notices p where issue = $1`)
	body, _ := json.Marshal(dump)
	writeProofFile(t, filepath.Join(w.evidence, "quiet-tree-store.json"), string(body))
}

type quietTreeStreamEntry struct {
	Seq       uint64 `json:"seq"`
	At        string `json:"at"`
	Kind      string `json:"kind"`
	NamesRoot bool   `json:"names_root"`
	Reason    string `json:"reason,omitempty"`
}

func quietTreeStreamOf(w *archWorld, session, root string) []quietTreeStreamEntry {
	entries := []quietTreeStreamEntry{}
	for _, stored := range w.storedFor(session) {
		entry := quietTreeStreamEntry{Seq: stored.seq, At: stored.at.Format(time.RFC3339Nano), NamesRoot: bytes.Contains(stored.data, []byte(root))}
		if notice, ok := noticeIn(stored.data); ok {
			entry.Kind, entry.Reason = notice.kind, notice.reason
		}
		entries = append(entries, entry)
	}
	return entries
}

// saveQuietTreeStream writes quiet-tree-stream.json: every JetStream entry stored for the controller session
// and for the architect session (subjects notifications.agent.<session> and notifications.agent.*.<session>),
// read when the test ends, with the controller's last sequence before the quiet bound.
func saveQuietTreeStream(t *testing.T, w *archWorld, root, controller, architect string, windowSeq uint64, windowMeta map[string]any) {
	subjects := []string{"notifications.agent." + controller, "notifications.agent.*." + controller,
		"notifications.agent." + architect, "notifications.agent.*." + architect}
	dump := map[string]any{"root": root, "window_seq": windowSeq, "read_at": time.Now().UTC().Format(time.RFC3339Nano),
		"subjects":           subjects,
		"controller_session": controller, "architect_session": architect,
		"stream_at_window_open": windowMeta, "stream_at_read": quietTreeStreamMeta(w, subjects...),
		"controller": quietTreeStreamOf(w, controller, root), "architect": quietTreeStreamOf(w, architect, root)}
	body, _ := json.Marshal(dump)
	writeProofFile(t, filepath.Join(w.evidence, "quiet-tree-stream.json"), string(body))
}

// quietTreeStreamMeta is the notification stream's metadata: its first and last sequence and their times,
// interior deletions, retention limits, and the count stored on each subject given. A failed read is "error".
func quietTreeStreamMeta(w *archWorld, subjects ...string) map[string]any {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := w.nats.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	meta := map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "stream": info.Config.Name,
		"first_seq": info.State.FirstSeq, "first_time": info.State.FirstTime.UTC().Format(time.RFC3339Nano),
		"last_seq": info.State.LastSeq, "last_time": info.State.LastTime.UTC().Format(time.RFC3339Nano),
		"num_deleted": info.State.NumDeleted, "retention": fmt.Sprint(info.Config.Retention), "max_age": info.Config.MaxAge.String(),
		"max_msgs": info.Config.MaxMsgs, "max_msgs_per_subject": info.Config.MaxMsgsPerSubject, "discard": fmt.Sprint(info.Config.Discard)}
	counts := map[string]uint64{}
	for _, subject := range subjects {
		filtered, err := stream.Info(ctx, jetstream.WithSubjectFilter(subject))
		if err != nil {
			meta["error"] = err.Error()
			return meta
		}
		for _, count := range filtered.State.Subjects {
			counts[subject] += count
		}
	}
	meta["subject_counts"] = counts
	return meta
}

// saveQuietTreeGoalLink writes quiet-tree-goal-link.json: the architect session, its goal-check receipts and
// the goal document's version as Dispatch returned it.
func saveQuietTreeGoalLink(t *testing.T, w *archWorld, root, architect string, ticks []rigNotice, artifact string, version int, raw json.RawMessage) {
	receipts := []map[string]any{}
	for _, tick := range ticks {
		receipts = append(receipts, map[string]any{"seq": tick.seq, "at": tick.at.Format(time.RFC3339Nano)})
	}
	body, _ := json.Marshal(map[string]any{"root": root, "architect_session": architect, "receipts": receipts,
		"artifact": artifact, "version": version, "version_json": raw})
	writeProofFile(t, filepath.Join(w.evidence, "quiet-tree-goal-link.json"), string(body))
}
