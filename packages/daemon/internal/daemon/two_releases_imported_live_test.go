//go:build e2e

package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func twoReleasesImported(r *twoReleasesRun) {
	t := r.t
	fixtureenv.Live(t)
	h := startOnDispatch(t, "scripts/e2e/two-releases.sh", "TI", "Two releases imported handoff")
	key := h.createIssue("the earlier tool completes a planner the daemon imported", "in_progress", []string{})
	kept := h.createIssue("the earlier tool completes again a planner whose completion the earlier daemon kept", "in_progress", []string{})
	r.importedGitHub(h, key)
	h.seedLegacyWorker(key, phase.Planning, claim.RolePlanner)
	h.seedLegacyWorker(kept, phase.Planning, claim.RolePlanner)
	r.bootImported(h)

	planner := r.earlierPlanner(h, key, "ses_earlier_planner")
	imported := h.importPlanner(planner)
	r.earlierContract()
	launched := importedLaunch(imported)
	facts := h.plannerFacts(key, "planned through the earlier tool")
	bare := r.earlierCall(h, planner, "complete", map[string]any{"summary": facts.Summary}, nil)
	h.assertNoPlannerReport(key, imported.Attempt)
	r.record(twoReleasesOp{ID: "legion-handoff-complete-report-required", Daemon: "B", Outcome: earlierOutcome(bare), Launch: launched,
		Detail: "the earlier client's complete with a summary and no report"})
	done := r.earlierTool(h, planner, "handoff_complete", map[string]any{"summary": facts.Summary, "report": facts.Body})
	if !done.OK {
		t.Fatalf("the earlier tool's handoff_complete of the imported planner %s, want the daemon to take it", done)
	}
	receipt := h.awaitImportedReport(imported, facts, "plan", 1)
	r.record(twoReleasesOp{ID: "legion-handoff-complete", Daemon: "B", Outcome: earlierOutcome(done), Launch: launched,
		Detail: "Dispatch receipt " + receipt.ID + " of handoff " + receipt.HandoffID})
	r.readImportedHandoff(h, planner, receipt)
	r.retryImported(h, planner, imported, facts, receipt)
	changed := facts
	changed.Body = string(h.smallBody(key, "plan", "the same completion with another report"))
	other := r.earlierCall(h, planner, "complete", map[string]any{"summary": changed.Summary}, map[string]any{"report": changed.Body})
	r.record(twoReleasesOp{ID: "legion-handoff-complete-changed", Daemon: "B", Outcome: earlierOutcome(other), Launch: launched,
		Detail: "the earlier client's complete with the summary of receipt " + receipt.ID + " and another report"})
	if got := h.awaitImportedReport(imported, facts, "plan", 1); !sameAcceptedHandoff(got, receipt) {
		t.Fatalf("after the earlier client's changed completion, Dispatch holds %+v, want the original %+v", got, receipt)
	}
	r.completeKeptReport(h, kept)
}

func (r *twoReleasesRun) importedGitHub(h *handoffRecordsLive, key string) {
	t := r.t
	t.Helper()
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	pull := handoffRecordsPull{number: int(number) + 1, branch: claim.IssueBranch(key),
		head: headCommit(key, "plan"), base: headCommit(key, "base tip")}
	h.github = handoffRecordsDaemonGitHub(t, "", 0, nil, pull)
}

func (r *twoReleasesRun) bootImported(h *handoffRecordsLive) {
	t := r.t
	t.Helper()
	h.dispatch.env = append(h.dispatch.env, "DISPATCH_GITHUB_API_BASE="+h.github,
		"DISPATCH_APP_CLIENT_ID=Iv1.scratch", "DISPATCH_APP_PEM_B64="+scratchAppKey(t))
	h.dispatch.natsURL = h.cfg.NatsURLs[0]
	if _, err := testnatsstream.Provision([]string{h.dispatch.natsURL}, testnatsstream.Settings{Environment: environLookup(h.dispatch.env)}); err != nil {
		t.Fatalf("provision the scratch Dispatch event stream: %v", err)
	}
	h.dispatch.acceptProofsAt(h.dispatch.base)
	h.cfg.ControllerWakeInterval = time.Second
	h.taskClient = typedPlanDispatchClient(t, h.cfg)
	o := fakeRuntime(h.rt, h.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = h.github
	relaunchable := false
	o.pluginRelaunchable = &relaunchable
	h.d = startDaemonLogging(t, h.cfg, o, h.log())
	h.note("Dispatch %s, project %s; daemon B at %s with no plugin source to relaunch onto, as part b's, so a process on plugin contract %d keeps its registration",
		h.dispatch.base, h.cfg.Project, h.cfg.DispatchURL, twoReleasesContract)
}

func (r *twoReleasesRun) earlierPlanner(h *handoffRecordsLive, key, session string) *handoffClaimant {
	t := r.t
	t.Helper()
	planner := r.registerEarlierClaimant(h, h.awaitClaimantLaunch(h.token(key, claim.RolePlanner), 0), session)
	if got := h.d.claim(planner.token).PluginContract; got != twoReleasesContract {
		t.Fatalf("the planner's claim of %s records plugin contract %d, want the earlier plugin's %d", key, got, twoReleasesContract)
	}
	return planner
}

func importedLaunch(imported store.SavedTaskLaunch) *twoReleasesLaunch {
	return &twoReleasesLaunch{Daemon: "B", Issue: imported.Issue, Task: imported.Task, Attempt: imported.Attempt,
		Launch: int(imported.Launch), Session: imported.Session, Confirmed: true}
}

func (r *twoReleasesRun) readImportedHandoff(h *handoffRecordsLive, c *handoffClaimant, receipt report.Receipt) {
	t := r.t
	t.Helper()
	head := receipt.Issue + " plan handoff, version " + strconv.Itoa(receipt.HandoffVersion) + " (id " + receipt.HandoffID + "), written by "
	for _, read := range []struct {
		id   string
		args []string
	}{
		{"dispatch-handoff-read", nil},
		{"dispatch-handoff-read-version", []string{"--version", strconv.Itoa(receipt.HandoffVersion)}},
	} {
		out, err := r.earlierHandoffCLI(h, c, slices.Concat([]string{"handoff-read", "--issue", receipt.Issue, "--phase", "plan"}, read.args)...)
		if err != nil {
			t.Fatalf("%s: %v; stdout %q", read.id, err, out)
		}
		first, body, _ := strings.Cut(out, "\n")
		if !strings.HasPrefix(first, head) || !strings.Contains(first, " for session "+receipt.Session+" at ") ||
			strings.TrimSpace(body) != strings.TrimSpace(receipt.Body) {
			t.Fatalf("the earlier CLI's %s printed %q, want handoff %s version %d of session %s with the body of receipt %s",
				strings.Join(read.args, " "), out, receipt.HandoffID, receipt.HandoffVersion, receipt.Session, receipt.ID)
		}
		r.record(twoReleasesOp{ID: read.id, Daemon: "B", Outcome: "ok",
			Detail: "handoff " + receipt.HandoffID + " version " + strconv.Itoa(receipt.HandoffVersion) + " of session " + receipt.Session})
		h.note("the earlier CLI's handoff-read %s printed %s", strings.Join(read.args, " "), first)
	}
}

func (r *twoReleasesRun) retryImported(h *handoffRecordsLive, c *handoffClaimant, imported store.SavedTaskLaunch, facts report.Facts, receipt report.Receipt) {
	t := r.t
	t.Helper()
	key := imported.Issue
	handoffs, known := handoffVersions(h.dispatch.handoffs(key)), r.issueEvents(h, key)
	retry := r.earlierCall(h, c, "complete", map[string]any{"summary": facts.Summary}, map[string]any{"report": facts.Body})
	r.record(twoReleasesOp{ID: "legion-handoff-complete-retry", Daemon: "B", Outcome: earlierOutcome(retry), Launch: importedLaunch(imported),
		Detail: "the earlier client's complete with the facts of receipt " + receipt.ID + " while launch " + strconv.FormatUint(imported.Launch, 10) + " is live"})
	var added []twoReleasesEvent
	testwait.Holds(twoReleasesSettle, 100*time.Millisecond, func() bool {
		if got := handoffVersions(h.dispatch.handoffs(key)); !slices.Equal(got, handoffs) {
			t.Fatalf("the earlier client's identical completion changed the handoffs of %s from %v to %v", key, handoffs, got)
		}
		added = nil
		for _, event := range r.issueEvents(h, key) {
			if slices.Contains(known, event) {
				continue
			}
			if event.Type == "handoff.recorded" || strings.Contains(event.Type, "report") {
				t.Fatalf("the earlier client's identical completion added event %d %s to %s", event.ID, event.Type, key)
			}
			added = append(added, event)
		}
		return false
	})
	if got := h.awaitImportedReport(imported, facts, "plan", 1); !sameAcceptedHandoff(got, receipt) {
		t.Fatalf("after the earlier client's identical completion, Dispatch holds %+v, want the original %+v", got, receipt)
	}
	h.note("the identical completion kept the handoffs %v of %s; it added the events %+v to its %d, none a handoff or a report",
		handoffs, key, added, len(known))
}

func handoffVersions(records []handoffRecord) []string {
	versions := make([]string, len(records))
	for i, got := range records {
		versions[i] = got.Phase + " " + strconv.Itoa(got.Version) + " " + got.ID
	}
	return versions
}

const twoReleasesSettle = 1500 * time.Millisecond

type twoReleasesEvent struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

func (r *twoReleasesRun) issueEvents(h *handoffRecordsLive, key string) []twoReleasesEvent {
	r.t.Helper()
	var events []twoReleasesEvent
	h.dispatch.user(http.MethodGet, "/api/v1/issues/"+key+"/events?limit=200", nil, http.StatusOK, &events)
	if len(events) == 200 {
		r.t.Fatalf("%s holds 200 or more events, more than one page of Dispatch's event list", key)
	}
	return events
}

func (r *twoReleasesRun) completeKeptReport(h *handoffRecordsLive, key string) {
	t := r.t
	t.Helper()
	planner := r.earlierPlanner(h, key, "ses_earlier_kept")
	facts := h.plannerFacts(key, "planned before the upgrade")
	out, err := r.earlierHandoffCLI(h, planner, "handoff-write", "--issue", key, "--phase", "plan", "--body", facts.Body)
	if err != nil {
		t.Fatalf("the earlier CLI's handoff-write of %s: %v; stdout %q", key, err, out)
	}
	written := parseWritten(t, out, 0)
	completed := time.Now().UTC()
	imported := h.importPlanner(planner, func(run store.LegacyTaskRun) store.LegacyTaskPhaseReport {
		return store.LegacyTaskPhaseReport{Task: run.Task, Place: run.Place, Entry: run.Entry, Role: run.Role, Claim: run.Claim,
			Session: planner.session, Summary: facts.Summary, Body: facts.Body, Handoff: written.id, Version: written.version,
			CompletedAt: &completed}
	})
	again := r.earlierCall(h, planner, "complete", map[string]any{"summary": facts.Summary}, map[string]any{"report": facts.Body})
	r.record(twoReleasesOp{ID: "legion-handoff-complete-again", Daemon: "B", Outcome: earlierOutcome(again), Launch: importedLaunch(imported),
		Detail: "the earlier client's complete with the facts of handoff " + written.id + " version " + strconv.Itoa(written.version) +
			", which the earlier daemon kept as the phase report of this launch before the import"})
	var staged int
	if err := h.st.Pool().QueryRow(t.Context(), `select count(*) from task_workflow_import_reports where issue = $1 and attempt = $2::uuid`,
		key, imported.Attempt).Scan(&staged); err != nil || staged != 0 || len(h.pendingPlannerReports(key)) != 0 {
		t.Fatalf("the completion the earlier daemon kept staged %d reports of %s attempt %s (%v), want none", staged, key, imported.Attempt, err)
	}
	h.note("the earlier client's completion of %s again after the import: %s", key, again)
}

func (r *twoReleasesRun) earlierContract() {
	t := r.t
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), "bash", "scripts/daemon-contract.sh")
	cmd.Dir = r.client()
	out, err := cmd.Output()
	contract, parsed := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || parsed != nil || contract != twoReleasesContract {
		t.Fatalf("the earlier tree %s reports plugin contract %q (%v), want %d (commit %s)", r.client(), out, err, twoReleasesContract, twoReleasesCommit)
	}
	if floor, current := api.DaemonAPIFloor(), api.DaemonAPIVersion(); contract < floor || contract >= current {
		t.Fatalf("the earlier plugin's contract %d is outside the daemon's window [%d, %d)", contract, floor, current)
	}
}

func (r *twoReleasesRun) registerEarlierClaimant(h *handoffRecordsLive, launch runtime.SpawnSpec, session string) *handoffClaimant {
	t := r.t
	t.Helper()
	token := launch.Claim
	h.built.mu.Lock()
	address := h.built.address
	h.built.mu.Unlock()
	c := &handoffClaimant{
		r: h, token: token, issue: launch.Issue, session: session, generation: launch.Generation,
		boot: launch.BootToken,
		sh:   dialShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8),
	}
	testwait.Eventually(t, "the shim of "+string(token)+" connected", func() bool {
		return claimHeldIn(h.d.claim(token), supervise.StateShimConnected, func() supervise.ClaimState {
			return storedClaimState(t, h.st.Pool(), token)
		})
	})
	status, body := h.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: handoffSessionFile(session),
		AgentID: session, PluginContract: twoReleasesContract,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s with the earlier plugin's contract = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	c.secret = registered.Secret
	c.sh.serve(c.serve)
	if status, body := h.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	h.claimants[token] = c
	h.note("%s's %s is registered with plugin contract %d as session %s", launch.Issue, launch.Role, twoReleasesContract, session)
	return c
}

func (r *twoReleasesRun) earlierTool(h *handoffRecordsLive, c *handoffClaimant, call string, args map[string]any) clientOutcome {
	r.t.Helper()
	return r.earlierCall(h, c, call, args, nil)
}

func (r *twoReleasesRun) earlierCall(h *handoffRecordsLive, c *handoffClaimant, call string, args, reported map[string]any) clientOutcome {
	t := r.t
	t.Helper()
	fields := map[string]any{
		"daemon": h.d.base,
		"claim": map[string]any{"sessionID": c.session, "tree": c.issue, "issue": c.issue, "role": string(claimRoleOf(h, c)),
			"secret": c.secret, "claimToken": string(c.token), "generation": c.generation},
		"call":  call,
		"args":  args,
		"state": filepath.Join(h.cliHome, "earlier", "hosts", c.session),
	}
	if reported != nil {
		fields["report"] = reported
	}
	request, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	cmd := r.earlierCommand(h, c, "scripts/e2e/owner-steps-client.ts")
	cmd.Env = append(cmd.Env, "LEGION_ISSUE="+c.issue, "LEGION_WORKSPACE="+cmd.Dir, "LEGION_PROJECT="+h.cfg.Project,
		"OWNER_STEPS_CLIENT_REQUEST="+string(request), "OWNER_STEPS_CLIENT_ROOT="+r.client())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the earlier client's %s: %v; stdout %q; stderr %q", call, err, out, stderr.String())
	}
	var last string
	for scanner := bufio.NewScanner(bytes.NewReader(out)); scanner.Scan(); {
		if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "{") {
			last = line
		}
	}
	var outcome clientOutcome
	if err := json.Unmarshal([]byte(last), &outcome); err != nil {
		t.Fatalf("decode what the earlier client's %s printed, %q: %v (stderr %q)", call, out, err, stderr.String())
	}
	return outcome
}

func (r *twoReleasesRun) earlierCommand(h *handoffRecordsLive, c *handoffClaimant, script string, args ...string) *exec.Cmd {
	t := r.t
	t.Helper()
	home := filepath.Join(h.cliHome, "earlier")
	owner, repository, _ := strings.Cut(liveRepo, "/")
	workspace := filepath.Join(home, "workspaces", owner, repository, strings.ToLower(c.issue))
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), r.bun, slices.Concat([]string{filepath.Join(r.client(), script)}, args)...)
	cmd.WaitDelay = time.Second
	cmd.Dir = workspace
	cmd.Env = append(slices.Clone(fixturegit.Isolated(t, home).Env),
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID="+c.session, "DISPATCH_URL="+h.dispatch.base, "DISPATCH_TOKEN="+h.dispatch.token,
		"DISPATCH_STATE_DIR="+filepath.Join(home, "dispatch-state"), "ENVOY_CONFIG_FILE="+filepath.Join(home, "envoy.json"))
	return cmd
}

func (r *twoReleasesRun) earlierHandoffCLI(h *handoffRecordsLive, c *handoffClaimant, args ...string) (string, error) {
	r.t.Helper()
	cmd := r.earlierCommand(h, c, "packages/envoy-client/bin/dispatch.ts", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		return out, fmt.Errorf("the earlier CLI %s: %v; stderr %q", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

func claimRoleOf(h *handoffRecordsLive, c *handoffClaimant) claim.Role {
	return h.d.claim(c.token).Role
}
