//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	slow := filepath.Join(configDir, "slow-claude")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 4\nexec "+r.rt.claude.Binary+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	argv := claudelaunch.Argv(claudelaunch.Paths{Legion: r.rt.legion, Claude: slow, PluginDir: r.rt.claude.PluginDir},
		claudelaunch.Args{Role: claim.RoleImplementer, MCPConfig: mcpConfig, Session: session, PromptFile: prompt})
	cmd := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
	cmd.Dir = r.workspace
	cmd.Env = append(r.rt.paneEnvironment(token, claudelaunch.Environment(configDir), r.key),
		"LEGION_ROLE="+string(claim.RoleImplementer), "LEGION_ISSUE="+r.key, "LEGION_CLAIM="+string(token))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out, failed bytes.Buffer
	cmd.Stderr = &failed
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the turn the release before left in Claude Code session %s: %v", session, err)
	}
	const turn = "release-before"
	if err := json.NewEncoder(in).Encode(shimwire.Prompt{ID: turn, DeliveryID: turn, Message: lateRetainedTurn}); err != nil {
		t.Fatalf("send the turn the release before left to Claude Code session %s: %v", session, err)
	}
	var result shimwire.PromptResult
	frames := bufio.NewScanner(stdout)
	frames.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for result.ID == "" && frames.Scan() {
		out.Write(frames.Bytes())
		out.WriteByte('\n')
		if frame, err := shimwire.Decode(frames.Bytes()); err == nil {
			if got, ok := frame.(shimwire.PromptResult); ok && got.ID == turn {
				result = got
			}
		}
	}
	_ = in.Close()
	for frames.Scan() {
		out.Write(frames.Bytes())
		out.WriteByte('\n')
	}
	if err := cmd.Wait(); err != nil || result.Status != shimwire.PromptStatusCompleted {
		t.Fatalf("the turn the release before left in Claude Code session %s ended with prompt result %+v: %v\nstdout: %s\nstderr: %s",
			session, result, err, out.String(), failed.String())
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

func (r *lateCompletionLive) retainedClaimStanding(token claim.Token) string {
	t := r.t
	t.Helper()
	var state, deliveries, launches string
	var given, served int64
	if err := r.st.Pool().QueryRow(context.Background(), `select c.state, c.given_entry, c.served_entry,
		coalesce((select count(*)::text || ' queued, entries ' || coalesce(string_agg(d.entry::text, ','), '-') ||
			', confirmed ' || coalesce(string_agg(case when d.confirmed_at is null then 'no' else 'yes' end, ','), '-')
			from pending_task_deliveries d where d.claim_token = c.token), '0 queued'),
		coalesce((select string_agg('launch ' || l.launch || ' generation ' || l.process_generation ||
			' ended ' || coalesce(l.ended_at::text, 'no'), '; ')
			from task_agent_launches l where l.claim_token = c.token), 'none')
		from claims c where c.token = $1`, string(token)).Scan(&state, &given, &served, &deliveries, &launches); err != nil {
		t.Fatalf("read the claim %s of %s: %v", token, r.key, err)
	}
	return fmt.Sprintf("state %s, given entry %d, served entry %d, deliveries %s, launches %s",
		state, given, served, deliveries, launches)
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

func (r *lateCompletionLive) arrivalsSince(mark time.Time) []lateArrival {
	r.arrivalsMu.Lock()
	defer r.arrivalsMu.Unlock()
	var since []lateArrival
	for _, arrival := range r.arrivals {
		if arrival.at.After(mark) {
			since = append(since, arrival)
		}
	}
	return since
}

func (r *lateCompletionLive) everyArrivalWasAnswered(what string, mark time.Time, answered []loggedRecord) {
	r.t.Helper()
	testwait.Holds(lateArrivalSettle, 100*time.Millisecond, func() bool {
		return len(r.completionsSince(mark)) >= len(r.arrivalsSince(mark))
	})
	arrived, carried := r.arrivalsSince(mark), r.completionsSince(mark)
	if len(arrived) == len(answered) && len(carried) == len(answered) {
		r.note("read back: %d completion requests reached the daemon's address in %s, counted where they arrive, and the daemon answered the same %d, so no attempt it never answered went unread",
			len(arrived), what, len(carried))
		return
	}
	reached := make([]string, 0, len(arrived))
	for _, arrival := range arrived {
		reached = append(reached, fmt.Sprintf("from %s at %s", arrival.from, arrival.at.Format(time.RFC3339Nano)))
	}
	lines := make([]string, 0, len(carried))
	for _, line := range carried {
		lines = append(lines, answeredLine(line))
	}
	r.t.Fatalf("%d completion requests reached the daemon's address in %s and the daemon answered %d of them, of which %d belong to the claim this step reads; want one request for each of the %d answers this step wants, so that an attempt the daemon never answered, such as one a proxy or the tool itself repeated, is read here:\nrequests:\n%s\nanswers:\n%s",
		len(arrived), what, len(carried), len(answered), len(answered), strings.Join(reached, "\n"), strings.Join(lines, "\n"))
}

func (r *lateCompletionLive) noOperatorDeliveryReached(token claim.Token) {
	r.t.Helper()
	delivered := r.logs(func(l loggedRecord) bool {
		return l.Message == lateOperatorRequest && l.Attrs["claim"] == string(token) &&
			strings.Contains(fmt.Sprint(l.Attrs["route"]), lateDeliverRoute)
	})
	if len(delivered) != 0 {
		r.t.Fatalf("the proof sent %d operator deliveries to %s, the first of them %v at %s; want the work the engine itself gave the claim the upgrade imported",
			len(delivered), token, delivered[0].Attrs["route"], delivered[0].at.Format(time.RFC3339Nano))
	}
	r.note("the proof delivered nothing to %s: the completion was made in the turn the engine's own task began", token)
}

func (r *lateCompletionLive) turnReaches(token claim.Token, call *paneCall, bound time.Duration) {
	t := r.t
	t.Helper()
	select {
	case <-call.reached:
		return
	case <-time.After(bound):
		request := r.panes[token].lastRequest()
		if len(request) > 1500 {
			request = request[:1500]
		}
		t.Fatalf("the turn of %s did not reach the stand-in's armed call %q in %s: the claim stands %s; its last model request was %s; every request it answered:%s",
			token, call.marker, bound, r.retainedClaimStanding(token), request, r.turnsSeen(token))
	}
}

func (r *lateCompletionLive) turnsSeen(token claim.Token) string {
	stand := r.panes[token]
	stand.modelStandin.mu.Lock()
	defer stand.modelStandin.mu.Unlock()
	var read strings.Builder
	for i, raw := range stand.requests {
		var request messagesRequest
		if err := json.Unmarshal([]byte(raw), &request); err != nil {
			fmt.Fprintf(&read, "\n  request %d: no Messages request (%v)", i+1, err)
			continue
		}
		text := blocksText(turnOf(request))
		if len(text) > 400 {
			text = text[:400]
		}
		fmt.Fprintf(&read, "\n  request %d: %d messages, legion at %d, deferred %q, turn %q",
			i+1, len(request.Messages), stand.legionAt(request), deferredLegion(request), text)
	}
	return read.String()
}

func (r *lateCompletionLive) retainedLaunchOf(held api.OperatorClaim) retainedLaunch {
	t := r.t
	t.Helper()
	ctx := context.Background()
	var stage store.TaskWorkflowImportStage
	r.await("the boot to import the launch the release before left", 2*time.Minute, func() bool {
		var err error
		stage, err = store.ReadTaskWorkflowImport(ctx, r.st.Pool(), r.key)
		return err == nil && stage.Imported && len(stage.Payload) > 0
	})
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &input); err != nil {
		t.Fatalf("decode the import payload of %s: %v", r.key, err)
	}
	token := r.token(claim.RoleImplementer)
	var served *dispatch.TaskImportAttempt
	for i := range input.Attempts {
		if slices.ContainsFunc(input.Attempts[i].Launches, func(l dispatch.TaskImportLaunch) bool {
			return !l.Retired && l.Session == held.Session && l.Number == held.Generation && l.Agent == string(token)
		}) {
			served = &input.Attempts[i]
			break
		}
	}
	if served == nil || !served.Current {
		t.Fatalf("the import of %s gave no current attempt a launch of %s in its registered session %q at process generation %d: %+v",
			r.key, token, held.Session, held.Generation, input.Attempts)
	}
	var launched, process int64
	var ended *time.Time
	if err := r.st.Pool().QueryRow(ctx, `select launch, process_generation, ended_at from task_agent_launches
		where issue = $1 and attempt = $2::uuid and claim_token = $3 and session = $4`,
		r.key, served.ID, string(token), held.Session).Scan(&launched, &process, &ended); err != nil {
		t.Fatalf("read the launch the import wrote for %s on attempt %s: %v", token, served.ID, err)
	}
	if launched != int64(held.Generation) || process != int64(held.Generation) || ended != nil {
		t.Fatalf("the import wrote launch %d of process generation %d (ended %v) for %s, want the live process generation %d",
			launched, process, ended, token, held.Generation)
	}
	view := r.workflowView()
	attempt, found := taskAttemptOf(view, served.ID)
	if !found || !attempt.Current || !slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Session == held.Session && l.Number == held.Generation && l.Agent == string(token) && !l.Retired
	}) {
		t.Fatalf("Dispatch holds %+v for attempt %s of %s, want the current attempt whose launch is the implementer's registered session %q at process generation %d",
			attempt, served.ID, r.key, held.Session, held.Generation)
	}
	if view.Plan == nil || len(view.Plan.Tasks) != len(lateRetainedSteps) {
		t.Fatalf("Dispatch holds plan %+v for %s, want the %d steps the release before left", view.Plan, r.key, len(lateRetainedSteps))
	}
	r.note("Dispatch received the import of %s: plan %s of %d tasks, attempt %s current on task %s, its launch %d in session %s, agent %s; the daemon wrote that launch with no end",
		r.key, view.Plan.ID, len(view.Plan.Tasks), attempt.ID, attempt.Task, held.Generation, held.Session, token)
	return retainedLaunch{attempt: served.ID, task: served.Task, session: held.Session, launch: held.Generation}
}

func (r *lateCompletionLive) taskDispatch() *dispatch.HTTPClient {
	r.t.Helper()
	if r.taskClient == nil {
		r.taskClient = typedPlanDispatchClient(r.t, r.cfg)
	}
	return r.taskClient
}

func (r *lateCompletionLive) workflowView() dispatch.WorkflowSnapshot {
	r.t.Helper()
	return readTypedPlan(r.t, r.taskDispatch(), r.key)
}

func (r *lateCompletionLive) stagedReports() []store.StagedTaskWorkflowReport {
	r.t.Helper()
	pending, err := store.ReadTaskWorkflowReports(context.Background(), r.st.Pool(), r.key)
	if err != nil {
		r.t.Fatalf("read the reports of %s that still owe a Dispatch receipt: %v", r.key, err)
	}
	return pending
}

func lateControlBoot(token claim.Token) string {
	return "the-release-before-left-no-import-for-" + string(token)
}

func (r *lateCompletionLive) launchesOfClaim(token claim.Token) int {
	r.t.Helper()
	var served int
	if err := r.st.Pool().QueryRow(context.Background(),
		`select count(*) from task_agent_launches where issue = $1 and claim_token = $2`, r.key, string(token)).
		Scan(&served); err != nil {
		r.t.Fatalf("count the launches of %s that %s serves: %v", r.key, token, err)
	}
	return served
}

func (r *lateCompletionLive) seedEndedRunOfClaim(token claim.Token, place int) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), `insert into step_starts
		(issue, generation, task, kind, attempt, claim, role, entry, entry_task, branch, run, started_at)
		values ($1, 1, $2, 'step', row($3, 0)::retained_attempt, $4, $5, 1, $2, $6, 'ended', now() - interval '40 minutes')`,
		r.key, stepplan.DefaultTask, place, string(token), string(claim.RoleTester), claim.IssueBranch(r.key)); err != nil {
		r.t.Fatalf("write the ended run the release before left for %s: %v", token, err)
	}
	r.note("the release before left %s an ended run at place %d of task %s, which no import carries", token, place, stepplan.DefaultTask)
}

func (r *lateCompletionLive) recordMapsTheClaim(token claim.Token) phase.Phase {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/issues/"+r.key+"/record?claim="+string(token), nil, true)
	var read struct {
		Key             string      `json:"key"`
		CompletionPhase phase.Phase `json:"completionPhase"`
	}
	if err := json.Unmarshal(body, &read); err != nil || status != http.StatusOK || read.Key != r.key || read.CompletionPhase != phase.Testing {
		t.Fatalf("the record route answered %d %s (%v) for %s; want 200 and completionPhase %s, the phase of the ended run it last ran",
			status, body, err, token, phase.Testing)
	}
	r.note("read back: the shipped record route maps %s to completionPhase %s, so the plugin would send its completion", token, read.CompletionPhase)
	return read.CompletionPhase
}

func (r *lateCompletionLive) daemonRefusesAnUnimportedClaim() {
	t := r.t
	token := r.token(claim.RoleTester)
	session := "ses-late-control-" + strings.ToLower(string(r.project))
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: lateControlBoot(token), SessionID: session, OmpSessionFile: filepath.Join(r.cfg.StateDir, session+".jsonl"),
		AgentID: "agent-" + session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("the registration of %s, the claim the release before left with no import, = %d %s; want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: session, Secret: registered.Secret, Tree: r.key, Issue: r.key}, false)
	if status != http.StatusOK {
		t.Fatalf("the grant of %s = %d %s; want 200", token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		t.Fatalf("decode the grant of %s: %v", token, err)
	}
	r.seedEndedRunOfClaim(token, 2)
	mapped := r.recordMapsTheClaim(token)
	if served := r.launchesOfClaim(token); served != 0 {
		t.Fatalf("the import gave %s %d launches of %s, want none: the control claim serves no imported launch", token, served, r.key)
	}
	held := r.reportInventory()
	mark := time.Now()
	status, body = r.d.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: granted.GrantID, Summary: lateTestSummary, Verdict: "pass", Report: r.report("test"),
	}, false)
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); err != nil {
		t.Fatalf("decode the daemon's answer to %s: %v", token, err)
	}
	for _, line := range r.answersSince(mark, token) {
		r.note("daemon: %s", answeredLine(line))
	}
	if status != http.StatusConflict || refusal.Code != "HANDOFF_NO_RUN" || !strings.Contains(refusal.Error, lateNoImportedLaunch) {
		t.Fatalf("the daemon answered the completion of %s, a claim no imported launch serves, %d %s: %s; want 409 HANDOFF_NO_RUN naming %q",
			token, status, refusal.Code, refusal.Error, lateNoImportedLaunch)
	}
	if kept := r.keptReports(); kept != 1 {
		t.Fatalf("the daemon's refusal of %s left %d staged reports of %s, want only the implementer's", token, kept, r.key)
	}
	if under := r.reportsOfSession(session); under != 0 {
		t.Fatalf("the daemon's refusal of %s left %d staged reports under its own session %s, want none: the route staged nothing for a claim no imported launch serves",
			token, under, session)
	}
	r.sameInventory("the daemon's refusal of "+string(token), held)
	r.note("read back: the daemon answered %s, the claim the record route maps to %s and no import serves, 409 %s at its own route, and wrote nothing: %s",
		token, mapped, refusal.Code, refusal.Error)
	r.sameReport("the implementer's", r.retained, r.implementReceipt)
}

func (r *lateCompletionLive) dispatchReports() []string {
	r.t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		r.t.Fatalf("connect to Dispatch's database to read the reports of %s: %v", r.key, err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `select run_id::text || ' launch ' || launch || ' ' || state || ' ' || id::text
		from workflow_run_reports where issue_key = $1 order by seq`, r.key)
	if err != nil {
		r.t.Fatalf("read the reports Dispatch holds of %s: %v", r.key, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the reports Dispatch holds of %s: %v", r.key, err)
	}
	return held
}

func (r *lateCompletionLive) reportsOfSession(session string) int {
	r.t.Helper()
	var held int
	if err := r.st.Pool().QueryRow(context.Background(),
		`select count(*) from task_workflow_import_reports where issue = $1 and session = $2`, r.key, session).
		Scan(&held); err != nil {
		r.t.Fatalf("count the staged reports of %s under session %s: %v", r.key, session, err)
	}
	return held
}

func (r *lateCompletionLive) keptReports() int {
	r.t.Helper()
	var kept int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from task_workflow_import_reports where issue = $1`, r.key).
		Scan(&kept); err != nil {
		r.t.Fatalf("count the staged reports of %s: %v", r.key, err)
	}
	return kept
}

func (r *lateCompletionLive) reportOfAttempt(attempt string) *report.Receipt {
	r.t.Helper()
	held, found := taskAttemptOf(r.workflowView(), attempt)
	if !found {
		return nil
	}
	return held.Report
}

func (r *lateCompletionLive) awaitReport(what string, l retainedLaunch, facts report.Facts) report.Receipt {
	t := r.t
	t.Helper()
	var receipt *report.Receipt
	r.await("Dispatch to hold "+what, 2*time.Minute, func() bool {
		receipt = r.reportOfAttempt(l.attempt)
		return receipt != nil && len(r.stagedReports()) == 0
	})
	if !receipt.ForLaunch(r.key, l.attempt, l.launch, l.session) || !receipt.Facts.SameAs(facts) {
		t.Fatalf("Dispatch holds %+v as %s, want the report of launch %d of attempt %s in session %s, with the facts the completion carried: %+v",
			*receipt, what, l.launch, l.attempt, l.session, facts)
	}
	r.note("read back %s from Dispatch: receipt %s (%s) of launch %d in session %s, at commit %s, its body the report the completion carried",
		what, receipt.ID, receipt.Status, receipt.Launch, receipt.Session, receipt.Commit)
	return *receipt
}

func (r *lateCompletionLive) sameReport(whose string, l retainedLaunch, want report.Receipt) {
	t := r.t
	t.Helper()
	got := r.reportOfAttempt(l.attempt)
	if got == nil || got.ID != want.ID || got.Launch != want.Launch || got.Session != want.Session || !got.Facts.SameAs(want.Facts) {
		t.Fatalf("Dispatch holds %+v as the %s report of attempt %s, want receipt %s of launch %d in session %s unchanged: a refused completion writes no report",
			got, whose, l.attempt, want.ID, want.Launch, want.Session)
	}
	if kept := r.keptReports(); kept != 1 {
		t.Fatalf("%s repeat left %d staged reports of %s, want the one its imported launch wrote", whose, kept, r.key)
	}
	r.note("read back: the %s report of %s is still receipt %s of launch %d, and one staged report stands", whose, r.key, want.ID, want.Launch)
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

func (r *lateCompletionLive) legacyTesterCompletes(held api.OperatorClaim) {
	t := r.t
	t.Helper()
	tester := r.token(claim.RoleTester)
	mark := time.Now()
	r.testerCall.release()
	result := r.testerCall.awaitResult(t, 2*time.Minute)
	r.note("the stand-in's turn called legion %s; the tool answered (error %t): %s", inputOf(r.testerCall), result.isError, result.text)
	line := r.settledAnswer("the tester's completion", mark, tester)
	r.note("daemon: %s", answeredLine(line))
	if result.isError || line.Attrs["status"] != float64(http.StatusOK) {
		t.Fatalf("the tester's completion of testing was answered %v %v, and its tool answered %q; want 200",
			line.Attrs["status"], line.Attrs["code"], result.text)
	}
	r.testRecord = r.recorded(held.Session, "test", line)
	got := r.waitPhase(phase.Reviewing)
	r.note("read back: %s is in %s; the tester's phases row holds record %s", r.key, got.Phase, heldRecord(got, claim.RoleTester))
}
