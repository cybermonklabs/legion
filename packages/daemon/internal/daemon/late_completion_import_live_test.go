//go:build e2e

package daemon

import (
	"bufio"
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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type retainedLaunch struct {
	attempt string
	task    string
	session string
	launch  uint64
}

const lateRetainedProvider = "retainedpane"

const lateRetainedTurn = "Say ok."

var lateRetainedSteps = []string{"implementer", "tester", "reviewer"}

func (r *lateCompletionLive) retainedEntryTask() string {
	places := make([]string, 0, len(lateRetainedSteps))
	for i, role := range lateRetainedSteps {
		places = append(places, fmt.Sprintf("%d %s", i+1, role))
	}
	return fmt.Sprintf("Working copy: branch %s, directory %s.\nContinue %s. Issue: %s. Phase: %s. Task: %s. Step 1 of %d: implementer. Steps: %s then Legion's retro and merge. Resume the existing phase work.",
		claim.IssueBranch(r.key), r.workspace, r.title, r.key, phase.Implementing, stepplan.DefaultTask, len(lateRetainedSteps), strings.Join(places, ", "))
}

func (r *lateCompletionLive) seedTheReleaseBeforeLeft() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	pool := r.st.Pool()
	write := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s in the columns of the release before: %v", what, err)
		}
	}
	if _, err := pool.Exec(ctx, "select branch from plan_tasks"); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a read of plan_tasks.branch before the migration = %v, want the column unknown: the store is not the release before's", err)
	}
	key, listed := r.key, r.dispatch.issue(r.key)
	write("the root "+key, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		handed_over, dispatch_status, repo, default_branch, github_repo)
		values ($1, $1, $2, $3, $4, 1, $5, $6, $7, true, $5, $8, 'main', $8)`,
		key, r.cfg.Project, listed.Title, string(phase.Implementing), "in_progress", listed.Rank, listed.LastSeq, liveRepo)
	write("the tree of "+key, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, r.project, key)
	if record.MainRule.PhaseKeepsSlot(phase.Implementing) {
		write("the slot of "+key, `insert into slots (issue, index, admitted_at) values ($1, 1, now() - interval '1 day')`, key)
	}
	write("the plan of "+key, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 0, $2, '', '', now() - interval '1 day')`, key, record.PlanSourceDefault)
	write("task "+stepplan.DefaultTask+" of "+key, `insert into plan_tasks (issue, generation, task, plan_version, block_text,
		steps_by_default, state, running_kind, position) values ($1, 1, $2, 0, '', true, 'running', 'step', 1)`, key, stepplan.DefaultTask)
	for i, role := range lateRetainedSteps {
		write(fmt.Sprintf("step %d of %s", i+1, key), `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 1, $2, $3, $4, $5, '', $4)`, key, stepplan.DefaultTask, i+1, role, string(stepTypes[role]))
	}
	write("the pull request of "+key, `insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
		failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state, mergeability, merge_sha)
		values ($1, $2, $3, $4, $5, now() - interval '3 hours', '[]', 0, 0, '[]', 1, '', '', 'open', 'MERGEABLE', '')`,
		key, liveRepo, r.number, claim.IssueBranch(key), r.head)

	implementer := r.token(claim.RoleImplementer)
	session, file := r.sessionTheReleaseBeforeLeft(implementer)
	locator, boot := r.paneTheReleaseBeforeLeft(implementer, session, file)
	held, err := json.Marshal(locator)
	if err != nil {
		t.Fatal(err)
	}
	write("the implementer's row of "+key, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, summary,
		last_handoff, entry, entry_task, entry_raised_at, step_task, step_place)
		values ($1, $2, $3, '', 0, '', '', '', 1, $4, now() - interval '1 hour', $5, 1)`,
		key, string(claim.RoleImplementer), string(implementer), r.retainedEntryTask(), stepplan.DefaultTask)
	contract := releaseBeforeContract(t)
	write("the architect's claim on "+key, `insert into claims (token, project, tree, issue, role, generation, session,
		session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash,
		serving_generation, tree_epoch, plugin_contract, failure)
		values ($1, $2, $3, $3, 'architect', 1, '', '', $4, 0, 0, 0, 0, $5, 1, 1, $6, '')`,
		string(r.token(claim.RoleArchitect)), r.project, key, string(supervise.StateLaunching),
		supervise.HashBootToken("interrupted-"+string(r.token(claim.RoleArchitect))), contract)
	write("the implementer's claim on "+key, `insert into claims (token, project, tree, issue, role, generation, session,
		session_file, state, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash,
		serving_generation, tree_epoch, plugin_contract, failure)
		values ($1, $2, $3, $3, 'implementer', 1, $4, $5, $6, $7::jsonb, 0, 0, 0, 0, $8, 1, 1, $9, '')`,
		string(implementer), r.project, key, session, file, string(supervise.StateLaunching), string(held),
		supervise.HashBootToken(boot), api.DaemonAPIVersion())
	control := r.token(claim.RoleTester)
	standingLocator := locator
	standingLocator.Claim = control
	standingLocator.Incarnation = "0:" + string(control)
	if standingLocator.Tmux != nil {
		own := *standingLocator.Tmux
		own.Pane = own.Pane + ".tester"
		standingLocator.Tmux = &own
	}
	standing, err := json.Marshal(standingLocator)
	if err != nil {
		t.Fatal(err)
	}
	write("the tester's own claim on "+key, `insert into claims (token, project, tree, issue, role, generation, session,
		session_file, state, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak, boot_token_hash,
		serving_generation, tree_epoch, plugin_contract, failure)
		values ($1, $2, $3, $3, 'tester', 1, '', '', $4, $5::jsonb, 0, 0, 0, 0, $6, 1, 1, $7, '')`,
		string(control), r.project, key, string(supervise.StateLaunching), string(standing),
		supervise.HashBootToken(lateControlBoot(control)), api.DaemonAPIVersion())
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger, claim.RoleArchitect} {
		writePrompt(t, r.cfg, r.token(role))
	}
	r.note("the release before left %s in %s at step 1 of %d of task %s, its implementer's claim serving generation 1 in session %s, with the pull request #%d at head %s and no counted start of the step",
		key, phase.Implementing, len(lateRetainedSteps), stepplan.DefaultTask, session, r.number, r.head)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store the release before left to this release's schema: %v", err)
	}
	r.retainedImportStands(implementer, session)
}

func (r *lateCompletionLive) retainedImportStands(token claim.Token, session string) {
	t := r.t
	t.Helper()
	stage, err := store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
	if err != nil || stage.ID == "" || stage.Imported || len(stage.Tasks) == 0 {
		t.Fatalf("the upgrade staged %+v (%v) for %s, want the import it has not run yet", stage, err, r.key)
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatalf("decode what the upgrade retained of %s: %v", r.key, err)
	}
	if !slices.ContainsFunc(source.Claims, func(c store.LegacyTaskClaim) bool {
		return c.Token == string(token) && c.Session == session && c.Generation == 1 && c.ServingGeneration == 1
	}) {
		t.Fatalf("the upgrade retained the claims %+v of %s, want the implementer's claim serving generation 1 in session %s",
			source.Claims, r.key, session)
	}
	gaps, err := source.UncountedRunGaps(r.key, stage.Generation, stage.Tasks)
	if err != nil || len(gaps) != 0 {
		t.Fatalf("the steps the release before left running with no counted start are %+v (%v), want every one of them a run the import can open", gaps, err)
	}
	var steps []struct {
		Role  string `json:"role"`
		Place int    `json:"legacy_place"`
	}
	if err := json.Unmarshal(stage.Tasks, &steps); err != nil {
		t.Fatalf("decode the staged steps of %s: %v", r.key, err)
	}
	if len(steps) != len(lateRetainedSteps) {
		t.Fatalf("the upgrade staged %d steps of %s, want the %d the release before left", len(steps), r.key, len(lateRetainedSteps))
	}
	r.note("the upgrade's own capture staged the import %s of %s: %d steps, the implementer's claim live in session %s, and no step it left running lacks a run",
		stage.ID, r.key, len(steps), session)
}

func (r *lateCompletionLive) releaseBeforePrompt(token claim.Token) string {
	path := filepath.Join(r.cfg.StateDir, "release-before-"+string(token)+".md")
	writeProofFile(r.t, path, "The role prompt the release before gave this pane.\n")
	return path
}

func (r *lateCompletionLive) paneTheReleaseBeforeLeft(token claim.Token, session, file string) (runtime.Locator, string) {
	t := r.t
	t.Helper()
	repo, err := ghrepo.Parse("the proof's repository", liveRepo)
	if err != nil {
		t.Fatal(err)
	}
	prompt := r.releaseBeforePrompt(token)
	boot := "release-before-" + randomSuffix(t)
	backend := runtime.BackendOmp
	if pane := r.panes[token]; pane != nil {
		backend = pane.harness
	}
	if r.rt.stream == "" {
		r.rt.stream = "unix://" + filepath.Join(r.cfg.StateDir, streamSocket)
	}
	locator, err := r.rt.Resume(context.Background(), nil, runtime.SpawnSpec{
		Claim: token, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleImplementer,
		Generation: 1, BootToken: boot, Backend: backend, Repository: repo, DefaultBranch: "main",
		ResumeSessionFile: file, ResumeSessionID: session,
		Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}},
	})
	if err != nil {
		t.Fatalf("start the pane the release before left running for %s in session %s: %v", token, session, err)
	}
	r.note("the release before left %s running as %s, resuming the session %s it recorded; the pane outlives the upgrade, as a pane does when its daemon restarts",
		token, locator.Incarnation, session)
	return locator, boot
}

func (r *lateCompletionLive) sessionTheReleaseBeforeLeft(token claim.Token) (string, string) {
	r.t.Helper()
	if pane := r.panes[token]; pane != nil && pane.harness == runtime.BackendClaude {
		return r.claudeSessionLeft(token)
	}
	return r.ompSessionLeft(token)
}

func (r *lateCompletionLive) claudeSessionLeft(token claim.Token) (string, string) {
	t := r.t
	t.Helper()
	configDir := tmux.ClaudeConfigDir(r.cfg.StateDir, token)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatalf("make the claim's Claude Code configuration directory %s: %v", configDir, err)
	}
	raw, err := claudelaunch.MCPConfig(r.rt.claude.Bun, r.rt.claude.PluginDir, configDir)
	if err != nil {
		t.Fatalf("write the MCP configuration of %s: %v", token, err)
	}
	mcpConfig := filepath.Join(configDir, "mcp.json")
	writeProofFile(t, mcpConfig, string(raw))
	prompt := r.releaseBeforePrompt(token)
	session := claudelaunch.NewSessionID()
	argv := claudelaunch.Argv(claudelaunch.Paths{Legion: r.rt.legion, Claude: r.rt.claude.Binary, PluginDir: r.rt.claude.PluginDir},
		claudelaunch.Args{Role: claim.RoleImplementer, MCPConfig: mcpConfig, Session: session, PromptFile: prompt})
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = r.workspace
	cmd.Env = append(r.rt.paneEnvironment(token, claudelaunch.Environment(configDir), r.key),
		"LEGION_ROLE="+string(claim.RoleImplementer), "LEGION_ISSUE="+r.key, "LEGION_CLAIM="+string(token))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	logs, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out, failed bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the turn the release before left in Claude Code session %s: %v", session, err)
	}
	stopReading := context.AfterFunc(ctx, func() { _ = logs.Close() })
	defer stopReading()
	seeded, failedSeed := []byte("seeded session "+session), []byte("the session's seed failed")
	lines := bufio.NewReader(logs)
	ended, stopped := false, false
	var readErr error
	for !ended && !stopped && readErr == nil {
		var line []byte
		line, readErr = lines.ReadBytes('\n')
		failed.Write(line)
		ended, stopped = bytes.Contains(line, seeded), bytes.Contains(line, failedSeed)
	}
	_ = in.Close()
	if readErr == nil {
		_, readErr = io.Copy(&failed, lines)
	}
	if readErr == io.EOF {
		readErr = nil
	}
	if err := cmd.Wait(); err != nil || !ended || readErr != nil {
		t.Fatalf("the turn the release before left in Claude Code session %s (seeded %t, read %v): %v\nstdout: %s\nstderr: %s", session, ended, readErr, err, out.String(), failed.String())
	}
	found, err := filepath.Glob(filepath.Join(configDir, "projects", "*", session+".jsonl"))
	if err != nil || len(found) != 1 {
		t.Fatalf("Claude Code wrote the transcripts %q under %s (%v), want the one of session %s its turn in %s left",
			found, configDir, err, session, r.workspace)
	}
	body, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatalf("read the transcript of session %s: %v", session, err)
	}
	r.note("the release before left %s in Claude Code session %s under its own MCP configuration, the transcript Claude Code itself wrote at %s; it names the legion tool %t and lists deferred tools %t",
		token, session, found[0], strings.Contains(string(body), claudeTools[2][0]), strings.Contains(string(body), claudeDeferredTools))
	return session, found[0]
}

func (r *lateCompletionLive) ompSessionLeft(token claim.Token) (string, string) {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	before := ompSessionsUnder(t, agent)
	cmd := exec.CommandContext(testwait.Context(t), r.omp, "-p", lateRetainedTurn)
	cmd.Dir = r.workspace
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "OMP_PROFILE=" + r.profile,
		"PI_CONFIG_FILES=" + strings.Join(r.spareOverlays, ":"), "TMPDIR=" + os.Getenv("TMPDIR"), "LANG=C.UTF-8"}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("the turn the release before left in an Oh My Pi session: %v\n%s", err, out.String())
	}
	var written []string
	for _, file := range ompSessionsUnder(t, agent) {
		if !slices.Contains(before, file) {
			written = append(written, file)
		}
	}
	if len(written) != 1 {
		t.Fatalf("the turn in %s wrote the session files %q, want the one the release before left", r.workspace, written)
	}
	name := strings.TrimSuffix(filepath.Base(written[0]), ".jsonl")
	session := name[strings.LastIndex(name, "_")+1:]
	if session == "" {
		t.Fatalf("the session file %s names no session", written[0])
	}
	r.note("the release before left %s in Oh My Pi session %s, the session file Oh My Pi itself wrote at %s", token, session, written[0])
	return session, written[0]
}

func ompSessionsUnder(t *testing.T, agent string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(agent, "sessions", "*", "*.jsonl"))
	if err != nil {
		t.Fatalf("read the session files under %s: %v", agent, err)
	}
	slices.Sort(found)
	return found
}

const (
	lateCompletionRoute = "/legion/v1/handoff/complete"
	lateOperatorRequest = "api: operator request"
	lateDeliverRoute    = "/deliver"
)

type lateArrival struct {
	at   time.Time
	from string
}

func (r *lateCompletionLive) countCompletionArrivals(base string) string {
	t := r.t
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatalf("read the daemon's address %q: %v", base, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == lateCompletionRoute {
			r.arrivalsMu.Lock()
			r.arrivals = append(r.arrivals, lateArrival{at: time.Now(), from: request.RemoteAddr})
			r.arrivalsMu.Unlock()
		}
		proxy.ServeHTTP(w, request)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func lateControlBoot(token claim.Token) string {
	return "the-release-before-left-no-import-for-" + string(token)
}

func (r *lateCompletionLive) answerInTurn(what string, mark time.Time, token claim.Token) loggedRecord {
	t := r.t
	t.Helper()
	r.await("the daemon's line for "+what, time.Minute, func() bool { return len(r.answersSince(mark, token)) > 0 })
	lines := r.answersSince(mark, token)
	if len(lines) != 1 {
		described := make([]string, 0, len(lines))
		for _, line := range lines {
			described = append(described, answeredLine(line))
		}
		t.Fatalf("the daemon answered %d requests for %s, want one:\n%s", len(lines), what, strings.Join(described, "\n"))
	}
	return lines[0]
}
