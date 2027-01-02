//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	recoveryInterval    = 1440 * time.Minute
	recoveryContextMark = "Legion runtime: goal context"
	recoveryWorkerAPI   = "recovery-worker"
	recoverySummaryV1   = "Keep one copy of each approved record."
	recoverySummaryV2   = "Keep two copies of each approved record."
	recoveryPlanTask    = "retention"
	recoveryPlanTextV1  = "Store the copies in the same directory."
	recoveryPlanTextV2  = "Store the copies in separate directories."
	recoveryOutcomeV1   = "The copies use their original locations."
	recoveryOutcomeV2   = "The new locations are ready for use."
)

type goalContextRecovery struct {
	liveAgentProof
	board               *scratchDispatch
	stand               *archStandin
	token               claim.Token
	root                string
	spec, plan, outcome string
	planSlug            string
}

func TestGoalContextRecoveryLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newGoalContextRecovery(t)

	var warm *archRequest
	r.step("warm-turn", func() {
		warm = r.firstRequest(0)
		r.turnEnded(warm)
	})
	initial := r.claim(r.token)

	r.step("ordinary-wake", func() {
		mark := r.mark()
		nonce := "Phase completed: " + randomSuffix(t)
		enqueueOutbox(t, r.st.Pool(), r.records, mustOutboxRow(t, r.root, record.Notice{
			Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing,
			Summary: nonce, Verdict: "pass",
		}, time.Now()))
		request := r.findRequest(mark, nonce)
		r.turnEnded(request)
		r.samePane(initial)
		if count := bytes.Count(r.requestBody(request), []byte(recoveryContextMark)); count != 0 {
			t.Fatalf("ordinary-wake: goal context marker count = %d, want 0 (request %d)", count, request.n)
		}
		r.note("ordinary-wake: request %d holds its phase-finished notice and no goal context", request.n)
	})

	r.step("compact", func() {
		r.edit(r.spec, recoverySummaryV1, recoverySummaryV2)
		r.approve(2)
		r.samePane(initial)
		before := len(readCompactionEntries(t, initial.SessionFile))
		mark := r.mark()
		out := r.legionClaims("compact", "--claim", string(r.token))
		if !strings.HasPrefix(out, "compacted;") {
			t.Fatalf("compact: legion did not compact the session: %s", out)
		}
		entries := readCompactionEntries(t, initial.SessionFile)
		if len(entries) != before+1 || entries[before].Method != compactHandoffMethod || entries[before].Summary == "" {
			t.Fatalf("compact: no new handoff in %s: %+v", initial.SessionFile, entries)
		}
		captured := r.stand.seenOf("architect")
		summary := slices.IndexFunc(captured[mark:], func(request *archRequest) bool { return request.kind == "summary" })
		if summary < 0 {
			t.Fatal("compact: the provider did not record the handoff request")
		}
		const prompt = "Read the plan's open tasks after compaction."
		r.deliver(prompt)
		// The design gate notices from the edit and the approval above can
		// wake the architect after the compaction and before the prompt.
		// Whatever wakes it, the first turn after the compaction is the one
		// that must hold the goal context.
		request := r.firstRequest(mark + summary + 1)
		r.turnEnded(r.findRequest(mark+summary+1, prompt))
		r.samePane(initial)
		r.expectContext("compact", request, 2, 1, recoverySummaryV2, recoveryOutcomeV1)
	})

	r.expectContext("warm-architect", warm, 1, 1, recoverySummaryV1, recoveryOutcomeV1)

	r.step("restart", func() {
		r.registerChangedPlan()
		r.samePane(initial)
		mark := r.mark()
		pid := r.rt.killProcessGroup(*initial.Locator)
		r.note("killed architect process group %d, session %s", pid, initial.Session)
		r.await("the architect to relaunch", paneReady, func() bool {
			return r.claim(r.token).Generation > initial.Generation
		})
		request := r.firstRequest(mark)
		current := r.turnEnded(request)
		if current.Session != initial.Session || current.SessionFile != initial.SessionFile ||
			current.Locator == nil || current.Locator.Incarnation == initial.Locator.Incarnation {
			t.Fatalf("restart: want another process in session %s (%s), got session %s (%s), process %+v",
				initial.Session, initial.SessionFile, current.Session, current.SessionFile, current.Locator)
		}
		r.note("restart: session %s resumed in process %s", current.Session, current.Locator.Incarnation)
		r.expectContext("restart", request, 2, 2, recoverySummaryV2, recoveryOutcomeV1)
		r.turnEnded(r.findRequest(mark, "the tree of "+r.root+" at generation 1"))
	})

	r.step("handoff", func() {
		r.edit(r.outcome, recoveryOutcomeV1, recoveryOutcomeV2)
		previous := r.claim(r.token)
		mark := r.mark()
		r.note("legion claims retry --fresh-session:\n%s", indentOutput(r.legionClaims("retry", "--claim", string(r.token), "--fresh-session")))
		request := r.firstRequest(mark)
		current := r.turnEnded(request)
		if current.Session == "" || current.Session == previous.Session || current.SessionFile == "" || current.SessionFile == previous.SessionFile ||
			current.Locator == nil || current.Locator.Incarnation == previous.Locator.Incarnation {
			t.Fatalf("handoff: want a new process and session after %s (%s), got session %s (%s), process %+v",
				previous.Session, previous.SessionFile, current.Session, current.SessionFile, current.Locator)
		}
		r.note("handoff: session %s replaced %s", current.Session, previous.Session)
		r.expectContext("handoff", request, 2, 2, recoverySummaryV2, recoveryOutcomeV2)
	})
}

func newGoalContextRecovery(t *testing.T) *goalContextRecovery {
	t.Helper()
	omp, nats := os.Getenv(liveOmpPathEnv), os.Getenv(liveNATSURLEnv)
	if omp == "" || nats == "" {
		t.Skip("scripts/e2e/goal-context-recovery.sh supplies the broker and the Oh My Pi path")
	}
	checkout, work := proofCheckoutRoot(t), t.TempDir()
	evidence := work
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		evidence = filepath.Dir(log)
	}
	listener := startSessionsListener(t, evidence, nats)
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: checkout, natsURL: nats, log: evidenceFile(t, filepath.Join(evidence, "dispatch.log")),
		// This daemon registers a task-form plan only with each task's role, so the deployment it
		// runs in must create a plan task's role, agent, model, fixes_defect and attests. The run
		// shows that deployment, so this Dispatch gets the setting that creates the five.
		env: []string{"ENVOY_URL=" + listener, "DISPATCH_CREATE_HELD_PLAN_FIELDS=on"},
	})
	cfg := workflowConfigOn(t, nats, func(*testing.T, string) string { return board.base })
	cfg.PostgresDSN = testdb.Database(t, "legion_goal_recovery")
	cfg.GoalCheckInterval = recoveryInterval
	cfg.Gates.Design = []record.DesignStep{record.DesignStepSpec}
	proof := newLiveProofWithConfig(t, cfg, false, true)
	proof.cfg.DispatchURL, proof.cfg.EnvoyURL = board.base, listener
	writeProofFile(t, cfg.DispatchTokenFile, board.token+"\n")

	r := &goalContextRecovery{
		liveAgentProof: liveAgentProof{liveProof: proof, legion: buildProofLegion(t, checkout, work), omp: omp},
		board:          board,
		stand:          newArchStandin(t, filepath.Join(evidence, "model-requests")),
	}
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read Oh My Pi version: %v", err)
	}
	r.note("Oh My Pi %s; evidence %s", strings.TrimSpace(string(version)), evidence)
	home, profile := filepath.Join(work, "omp-home"), "goal-context-recovery"
	packRoot := recoveryPluginRoot(t, checkout)
	installProofPlugins(t, packRoot, work, home, profile, omp)
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	model, workerModel := standinModel(archArchitectAPI), standinModel(recoveryWorkerAPI)
	writeProofFile(t, filepath.Join(agent, "models.yml"), "providers:\n"+r.stand.provider(archArchitectAPI, "architect")+
		r.stand.provider(recoveryWorkerAPI, "worker"))
	writeProofFile(t, filepath.Join(agent, "config.yml"), "enabledModels:\n  - "+model+"\n  - "+workerModel+
		"\nstartup:\n  setupWizard: false\n")
	operator, role, worker := filepath.Join(work, "operator.yml"), filepath.Join(work, "architect.yml"), filepath.Join(work, "worker.yml")
	writeProofFile(t, operator, fmt.Sprintf("retry:\n  enabled: false\ncompaction:\n  keepRecentTokens: %d\n", compactKeepRecentTokens))
	writeRoleOverlay(t, role, model)
	writeRoleOverlay(t, worker, workerModel)
	r.rt = newLocalRuntime(t, cfg.StateDir, r.legion, omp, home, profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = cfg.DaemonURL, listener, cfg.NatsURLs
	r.rt.dispatchURL, r.rt.dispatchTokenFile = board.base, cfg.DispatchTokenFile
	r.rt.overlays = func(token claim.Token) []string {
		if token == r.token {
			return []string{operator, role}
		}
		return []string{operator, worker}
	}
	r.seed()
	options := r.rt.daemonOverrides(r.rt)
	options.workflowTokens = &workflowTokenRecorder{}
	r.d = startDaemonLogging(t, r.cfg, options, r.log())
	state := testwait.Until(t, "a recovery state read that no boot write interrupted", func() (api.State, bool) {
		status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
		if status == http.StatusServiceUnavailable && strings.TrimSpace(string(body)) == stateChangedWhileReading {
			return api.State{}, false
		}
		if status != http.StatusOK {
			t.Fatalf("GET the recovery state = %d; body %s", status, body)
		}
		var state api.State
		if err := json.Unmarshal(body, &state); err != nil {
			t.Fatalf("decode the recovery state %s: %v", body, err)
		}
		return state, true
	})
	goal := state.Issues[r.root].Goal
	if goal == nil || goal.OpenedAt.IsZero() || goal.NextCheckAt.Sub(goal.OpenedAt) != recoveryInterval ||
		state.Settings.GoalCheckIntervalMinutes != 1440 {
		t.Fatalf("seeded root must have an open goal with a 1440-minute interval, got goal %+v and interval %v", goal, state.Settings.GoalCheckIntervalMinutes)
	}
	return r
}

func (r *goalContextRecovery) seed() {
	t := r.t
	t.Helper()
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Goal context recovery"}, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	var issue scratchIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": r.cfg.Project, "title": "Recover the goal context", "force": true, "repo": liveRepo,
		"spec": "# Retain approved records\n\n## Summary\n\n" + recoverySummaryV1 +
			"\n\n:::requirement{#r-retention}\n**Retain the approved records.**\n:::\n",
	}, &issue)
	if issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch returned no root or spec: %+v", issue)
	}
	r.root, r.spec = issue.Key, issue.PrimaryArtifactID
	status := sessionsStatus(phase.Admitted)
	r.person(http.MethodPatch, "/api/v1/issues/"+r.root, map[string]any{"status": status, "labels": []string{"legion"}}, &issue)
	planBlock := fmt.Sprintf(":::plan_task{#%s role=\"implementer\" merges=\"false\" serves=\"dispatch://%s/spec#b-r-retention\"}\n%s\n:::\n",
		recoveryPlanTask, r.root, recoveryPlanTextV1)
	r.plan = r.upload("plan.md", planBlock)
	var identity struct {
		Slug string `json:"slug"`
	}
	r.person(http.MethodGet, "/api/v1/artifacts/"+r.plan, nil, &identity)
	if identity.Slug == "" {
		t.Fatal("Dispatch did not return the plan's slug")
	}
	r.planSlug = identity.Slug
	r.approve(1)
	r.upload("verification.md", versionNewsVerification("c-retention", "Both copies can be read."))
	r.outcome = r.upload("goal-check.md", "# Goal check\n\n## Outcome\n\n"+recoveryOutcomeV1+"\n")
	var err error
	r.token, err = claim.NewToken(r.project, r.root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	client := typedPlanDispatchClient(t, r.cfg)
	selected, err := client.PutTaskPlan(ctx, r.root, workflow.PlanID(r.root, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: record.PlanSourceOwner, Group: "owner",
		Tasks: []dispatch.WorkflowTask{{
			ID: recoveryPlanTask, Role: string(claim.RoleImplementer), Type: "implementation",
			Agent: string(claim.RoleImplementer), Needs: []string{}, Merges: new(false),
		}},
		PlanDocument: &dispatch.PlanDocument{ArtifactID: r.plan, Version: 1},
	})
	if err != nil || selected.ArtifactID == nil || *selected.ArtifactID != r.plan || selected.Version == nil || *selected.Version != 1 {
		t.Fatalf("select the initial authored task plan: %+v, %v", selected, err)
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.root, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.root,
			Project: r.cfg.Project, Title: "Recover the goal context", Generation: 1, Status: status,
			DispatchStatus: status, Rank: "U", LastDispatchSeq: issue.LastSeq, HandedOver: true,
		}, phase.Admitted); err != nil {
			return err
		}
		approved := 1
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: r.root, Step: record.DesignStepSpec, ArtifactID: r.spec,
			LatestVersion: 1, ApprovedVersion: &approved, ApprovedMark: record.EventMark{At: now}, EverOpened: true}); err != nil {
			return err
		}
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: r.root, Role: claim.RoleArchitect,
			Claim: r.token, Entry: 1, EntryTask: "Coordinate the root.", EntryRaisedAt: now}); err != nil {
			return err
		}
		if err := r.records.RaiseTold(ctx, tx, r.root, record.AudienceArchitect, "",
			[]record.NewsItem{{Step: record.DesignStep("spec:" + r.spec), To: 1}}, now); err != nil {
			return err
		}
		engine := workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
		if err := (workflow.GoalReconciler{Engine: engine}).SettleFact(engine.OpenFact(ctx), tx); err != nil {
			return err
		}
		return r.admit(ctx, tx, r.root)
	}); err != nil {
		t.Fatalf("seed the root, selected plan and open goal: %v", err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: r.token, Project: r.project, Tree: r.root, Issue: r.root, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1, GivenEntry: 1, ServedEntry: 1,
		Handshake: supervise.EntryHandshake{Entry: 1, Generation: 1, QueuedAt: now, ConfirmedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *goalContextRecovery) person(method, path string, body, into any) {
	r.t.Helper()
	dispatchCallAs(r.t, r.board.base, method, path, body, into, asPerson)
}

func (r *goalContextRecovery) upload(name, markdown string) string {
	r.t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.root+"/artifacts",
		map[string]string{"name": name, "content": markdown}, &uploaded)
	if uploaded.Artifact.ID == "" || uploaded.Version.Number != 1 {
		r.t.Fatalf("Dispatch did not create %s at version 1: %+v", name, uploaded)
	}
	return uploaded.Artifact.ID
}

func (r *goalContextRecovery) edit(artifact, before, after string) {
	r.t.Helper()
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": before, "with": after}},
	}, &edited)
	if edited.Version == nil || edited.Version.Number != 2 {
		r.t.Fatalf("edit %s: got version %+v, want 2", artifact, edited.Version)
	}
}

func (r *goalContextRecovery) approve(want int) {
	r.t.Helper()
	var review struct {
		Version int    `json:"version"`
		State   string `json:"state"`
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.spec+"/reviews", map[string]string{"state": "approved"}, &review)
	if review.Version != want || review.State != "approved" {
		r.t.Fatalf("spec approval = %+v, want approved version %d", review, want)
	}
}

func (r *goalContextRecovery) registerChangedPlan() {
	t := r.t
	t.Helper()
	r.edit(r.plan, recoveryPlanTextV1, recoveryPlanTextV2)
	prompt := "Register plan version 2: " + randomSuffix(t)
	r.stand.set("architect", func(request *archRequest) archAnswer {
		if strings.Contains(request.recent, prompt) && request.called("legion") == 0 {
			return archAnswer{tool: "legion", input: map[string]any{
				"op": "register_plan", "issue": r.root, "artifactId": r.plan, "version": 2,
			}}
		}
		return archSay("DONE")
	})
	defer r.stand.set("architect", nil)
	mark := r.mark()
	r.deliver(prompt)
	// A design gate notice can still wake the architect first: wait for the
	// turn that reads this prompt, not the first turn.
	request := r.findRequest(mark, prompt)
	r.turnEnded(request)
	plan := readTypedPlan(t, typedPlanDispatchClient(t, r.cfg), r.root).Plan
	if plan == nil || plan.ArtifactID == nil || *plan.ArtifactID != r.plan || plan.Version == nil || *plan.Version != 2 {
		t.Fatalf("register_plan did not select version 2: %+v", plan)
	}
	r.note("registered plan version 2 on %s", r.root)
}

func (r *goalContextRecovery) deliver(text string) {
	r.t.Helper()
	// The daemon sends the architect tasks of its own, such as a design gate's news, and holds one
	// while it compacts the session; the deliver route refuses while that task is pending. Wait, as
	// the live proofs do before an operator task, and send again if the daemon's task came first.
	var status int
	var body []byte
	r.await(fmt.Sprintf("the daemon to take the task %q", text), paneReady, func() bool {
		if !freeForAnOperatorTask(r.claim(r.token)) {
			return false
		}
		status, body = r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/deliver", api.DeliverRequest{Task: text}, true)
		return status != http.StatusConflict || !strings.Contains(string(body), "a delivery is already pending")
	})
	if status != http.StatusOK {
		r.t.Fatalf("deliver to %s = %d %s", r.token, status, body)
	}
}

func recoveryIdle(held api.OperatorClaim) bool {
	return held.Session != "" && held.SessionFile != "" && held.Locator != nil && held.Pending == nil &&
		claimHeldIn(held, supervise.StateIdle, nil)
}

func (r *goalContextRecovery) turnEnded(request *archRequest) api.OperatorClaim {
	r.t.Helper()
	var held api.OperatorClaim
	r.await(fmt.Sprintf("the turn of provider request %d to finish", request.n), paneReady, func() bool {
		held = r.claim(r.token)
		return recoveryIdle(held) && held.LastTurnEnd != nil && held.LastTurnEnd.After(request.at)
	})
	return held
}

func (r *goalContextRecovery) samePane(want api.OperatorClaim) {
	r.t.Helper()
	got := r.claim(r.token)
	if got.Session != want.Session || got.SessionFile != want.SessionFile ||
		got.Locator == nil || got.Locator.Incarnation != want.Locator.Incarnation {
		r.t.Fatalf("want the original session %s and process %s, got session %s and process %+v", want.Session, want.Locator.Incarnation, got.Session, got.Locator)
	}
}

func (r *goalContextRecovery) mark() int { return len(r.stand.seenOf("architect")) }

func (r *goalContextRecovery) firstRequest(mark int) *archRequest {
	r.t.Helper()
	return r.findRequest(mark, "")
}

func (r *goalContextRecovery) findRequest(mark int, prompt string) *archRequest {
	r.t.Helper()
	var picked *archRequest
	r.await(fmt.Sprintf("a direct provider request after capture %d with prompt %q", mark, prompt), paneReady, func() bool {
		for _, request := range r.stand.seenOf("architect")[mark:] {
			if request.kind == "turn" && strings.Contains(request.recent, prompt) {
				picked = request
				return true
			}
		}
		return false
	})
	return picked
}

func (r *goalContextRecovery) requestBody(request *archRequest) []byte {
	r.t.Helper()
	path := filepath.Join(r.stand.dir, fmt.Sprintf("%04d-architect-turn.json", request.n))
	body, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatalf("read direct provider request %d: %v", request.n, err)
	}
	return body
}

func (r *goalContextRecovery) expectContext(step string, request *archRequest, spec, plan int, summary, outcome string) {
	t := r.t
	t.Helper()
	body := r.requestBody(request)
	if count := bytes.Count(body, []byte(recoveryContextMark)); count != 1 {
		t.Fatalf("%s: goal context marker count = %d, want 1 (request %d)", step, count, request.n)
	}
	var wire struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("%s: decode provider request %d: %v", step, request.n, err)
	}
	var contextText string
	for _, message := range wire.Messages {
		if message.Role != "user" {
			continue
		}
		text, _ := contentText(message.Content)
		if _, context, ok := strings.Cut(text, recoveryContextMark); ok {
			contextText = context
			break
		}
	}
	lines := strings.Split(contextText, "\n")
	for _, want := range []string{
		fmt.Sprintf("Approved spec version: %d", spec), summary,
		fmt.Sprintf("Plan: dispatch://%s/artifact/%s@v%d", r.root, r.planSlug, plan),
		outcome,
	} {
		if !slices.Contains(lines, want) {
			t.Fatalf("%s: goal context lacks %q (request %d):\n%s", step, want, request.n, contextText)
		}
	}
	r.note("%s: request %d holds one context with approved spec %d and registered plan %d", step, request.n, spec, plan)
}

func recoveryPluginRoot(t *testing.T, checkout string) string {
	t.Helper()
	const hook = "packages/pi-legion/src/goal-context-hook.ts"
	control := os.Getenv("GOAL_CONTEXT_CONTROL")
	if control != "" && control != "off" && control != "memo" && control != "every-wake" {
		t.Fatalf("unknown GOAL_CONTEXT_CONTROL %q", control)
	}
	original, err := os.ReadFile(filepath.Join(checkout, hook))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("baseline goal hook sha256: %x", sha256.Sum256(original))
	if control == "" {
		return checkout
	}

	stage := t.TempDir()
	packages := filepath.Join(stage, "packages")
	plugin := filepath.Join(packages, "pi-legion")
	if err := os.MkdirAll(plugin, 0o700); err != nil {
		t.Fatal(err)
	}
	linkOthers := func(source, dest, except string) {
		entries, err := os.ReadDir(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Name() != except {
				if err := os.Symlink(filepath.Join(source, entry.Name()), filepath.Join(dest, entry.Name())); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	linkOthers(checkout, stage, "packages")
	linkOthers(filepath.Join(checkout, "packages"), packages, "pi-legion")
	from := filepath.Join(checkout, "packages", "pi-legion")
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	copyArgs := []string{"-a", "--"}
	for _, entry := range entries {
		switch entry.Name() {
		case "dist":
		case "node_modules":
			if err := os.Symlink(filepath.Join(from, entry.Name()), filepath.Join(plugin, entry.Name())); err != nil {
				t.Fatal(err)
			}
		default:
			copyArgs = append(copyArgs, filepath.Join(from, entry.Name()))
		}
	}
	if out, err := exec.Command("cp", append(copyArgs, plugin)...).CombinedOutput(); err != nil {
		t.Fatalf("stage the goal hook control: %v\n%s", err, out)
	}
	path := filepath.Join(stage, hook)
	if info, err := os.Lstat(filepath.Dir(path)); err != nil || !info.IsDir() {
		t.Fatalf("control %s: expected a private source directory at %s (stat error: %v)", control, filepath.Dir(path), err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	patched := string(original)
	patch := func(before, after string) {
		if n := strings.Count(patched, before); n != 1 {
			t.Fatalf("control %s: found %d anchors for %q in %s, want 1", control, n, before, hook)
		}
		patched = strings.Replace(patched, before, after, 1)
	}
	const read = `const result = await request.read();`
	switch control {
	case "off":
		patch(read, `const result = await Promise.resolve<GoalContextRead>({ kind: "closed" });`)
	case "memo":
		patch("  let lastRead:", "  let memo: ReturnType<GoalContextRequest[\"read\"]> | undefined;\n  let lastRead:")
		patch(read, `const result = await (memo ??= request.read());`)
	case "every-wake":
		patch("    if (!due) return undefined;\n", "")
	}
	writeProofFile(t, path, patched)
	t.Logf("control %s stages %s (goal hook sha256: %x)", control, stage, sha256.Sum256([]byte(patched)))
	return stage
}
