//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const rhrBulk = 50

var rhrLiveStates = []string{"registered", "ready", "working", "idle"}

type rhrRun struct {
	liveAgentProof
	gate                 *rhrGatedRuntime
	dispatch             *handoffDispatch
	root                 string
	mode                 string
	github               string
	o                    overrides
	logger               *slog.Logger
	panes                map[claim.Token]*rhrPane
	tester               *paneCall
	t1, u, v, w, x, y, z string
	bulk                 []string
	failed               []string
	faultMu              sync.Mutex
	fault                *rhrFault
	puts                 []rhrPut
}

//nolint:paralleltest // it gives the process back the operator's own environment (fixtureenv.Live).
func TestRoleHoldersRealSessionsLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newRHRRun(t)
	switch r.mode {
	case "":
		r.step("7-a-row-of-an-old-kind-queued-before-the-boot-runs", r.oldKindRow)
		r.step("1-the-try-each-running-role-is-listed", r.try)
		r.step("1b-a-suspended-role-leaves-the-list", r.endBySuspend)
		r.step("1c-a-stopped-role-leaves-the-list", r.endByStop)
		r.step("1d-a-role-the-daemon-starts-is-listed", r.daemonStartedRole)
		r.step("5c-the-enqueue-fails-at-the-boot-ready", r.enqueueFailsAtReady)
		r.step("5a-dispatch-is-down-when-a-claim-starts", r.dispatchDownAtStart)
		r.step("4-a-burst-ready-suspend-resume-ready-on-one-issue", r.burst)
		r.step("5e-the-fleet-readies-at-once", r.bulkReady)
		r.step("5d-the-daemon-stops-between-an-end-and-its-publication-and-5e-the-restart", r.stopBetweenEndAndPublication)
	case "owed":
		r.step("r3-1c-an-end-whose-write-the-daemon-owes-suspend", func() { r.refusedEndOwed(r.bulk[4], "suspend") })
		r.step("r3-1d-an-end-whose-write-the-daemon-owes-stop", func() { r.refusedEndOwed(r.bulk[5], "stop") })
	case "r4":
		r.step("r4-4a-the-daemon-stops-after-the-commit-before-the-put", func() { r.stopBeforePut(r.bulk[0]) })
		r.step("r4-4b-the-store-refuses-the-outbox-insert", func() { r.refusedQueue(r.bulk[1]) })
		r.step("r4-c-a-deleted-row-the-boot-publishes", func() { r.deletedRowBoot(r.bulk[2]) })
	case "landed":
		r.step("r3-1-an-end-whose-first-write-the-store-refused-suspend", func() { r.refusedEnd(r.bulk[0], "suspend") })
		r.step("r3-1b-an-end-whose-first-write-the-store-refused-stop", func() { r.refusedEnd(r.bulk[1], "stop") })
		r.step("r3-2-a-registration-and-a-fresh-session-relaunch", func() { r.freshRelaunch(r.bulk[2]) })
		r.step("r3-2b-a-same-session-relaunch", func() { r.sameSessionRelaunch(r.bulk[3]) })
		r.step("f-a-claim-whose-turn-the-provider-refuses-fails", func() { r.claimFails(r.bulk[6]) })
	case "stale":
		r.step("s-a-restart-after-a-refused-stop-and-a-second-stop", func() { r.restartAfterRefusedStop(r.bulk[1]) })
	}
	if len(r.failed) > 0 {
		t.Fatalf("checks that failed:\n  %s", strings.Join(r.failed, "\n  "))
	}
}

func (r *rhrRun) check(ok bool, format string, args ...any) {
	if ok {
		return
	}
	line := fmt.Sprintf(format, args...)
	r.failed = append(r.failed, line)
	r.note("CHECK FAILED: %s", line)
}

func newRHRRun(t *testing.T) *rhrRun {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/role-holders-real-sessions.sh requires it", liveOmpPathEnv)
	}
	proof := newLiveProof(t, "scripts/e2e/role-holders-real-sessions.sh")
	proof.cfg.Project = "RR" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {}}
	proof.cfg.AdmissionCap = 100
	var err error
	if proof.project, err = claim.ProjectToken(proof.cfg.Project); err != nil {
		t.Fatal(err)
	}
	r := &rhrRun{liveAgentProof: liveAgentProof{liveProof: proof, omp: omp}, mode: os.Getenv("RH_MODE"), panes: map[claim.Token]*rhrPane{}}
	switch r.mode {
	case "", "owed", "r4", "landed", "stale":
	default:
		t.Fatalf("RH_MODE %q is none of \"\", owed, r4, landed, stale", r.mode)
	}
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.note("Oh My Pi %s at %s; every role session of this run is that process under the real legion worker-shim", strings.TrimSpace(string(version)), omp)

	r.root = proofCheckoutRoot(t)
	r.dispatch = startHandoffDispatch(t, r.root)
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.cfg.DispatchURL = r.dispatch.base
	if r.mode != "" {
		r.startProxy()
	}
	r.setUpDispatch()

	work := t.TempDir()
	r.legion = buildProofLegion(t, r.root, work)
	home := filepath.Join(work, "omp-home")
	profile := "legion-rh-real-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, r.root, work, home, profile, omp)
	for i, token := range r.paneTokens() {
		r.panes[token] = newRHRPane(t, fmt.Sprintf("rhr%02d", i))
	}
	overlays := r.writeProfile(work, home, profile)

	rt := newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, home, profile)
	rt.daemonURL, rt.envoyURL, rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	rt.dispatchURL, rt.dispatchTokenFile = r.dispatch.base, r.cfg.DispatchTokenFile
	rt.overlays = func(token claim.Token) []string { return overlays[token] }
	r.rt = rt
	r.gate = &rhrGatedRuntime{localRuntime: rt, gates: map[claim.Token]chan struct{}{}}
	r.gate.hold(r.seededTokens()...)
	r.tester = r.panes[r.token(r.u, claim.RoleTester)].stand.arm("Issue: "+r.u+". Phase: testing.",
		map[string]any{"op": "handoff_complete", "summary": "Tested the change: it passes.", "verdict": "pass",
			"report": "{\"summary\": \"the acceptance tester's pass\", \"proof\": [{\"criterion\": \"live\", \"observed\": \"pass\"}]}"}, true)

	r.seed()
	if r.mode == "" {
		r.exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('dispatch_message', $1::text, jsonb_build_object('body', 'a dispatch_message row in the payload format of main, queued before the boot'), 0, now(), '')`, r.bulk[1])
	}

	socket := takeHeldSocket(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(r.cfg.Port)))
	r.o = rt.daemonOverrides(r.gate)
	r.o.listen = heldSocketListen(socket, r.cfg.Port)
	r.o.workflowTokens = &workflowTokenRecorder{}
	r.o.githubAPI = r.github
	r.daemon = newRecordingLog(r.log())
	r.logger = slog.New(r.daemon)
	r.boot()
	r.note("mode %q; Dispatch %s from %s; project %s; daemon at dispatch_url %s; %d claims seeded, each start held until its step",
		r.mode, r.dispatch.base, r.root, r.cfg.Project, r.cfg.DispatchURL, len(r.seededTokens()))
	return r
}

func (r *rhrRun) boot() time.Time {
	at := time.Now()
	r.d = startDaemonLogging(r.t, r.cfg, r.o, r.logger)
	return at
}

func (r *rhrRun) startProxy() {
	target, err := url.Parse(r.dispatch.base)
	if err != nil {
		r.t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if issue, ok := rhrRolePutIssue(req.URL.Path); req.Method == http.MethodPut && ok {
			body, _ := io.ReadAll(req.Body)
			req.Body = io.NopCloser(strings.NewReader(string(body)))
			f := r.recordPut(issue, body)
			if f != nil && f.hold != nil {
				select {
				case <-f.hold:
				case <-req.Context().Done():
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if f != nil {
				w.WriteHeader(f.status)
				return
			}
		}
		forward.ServeHTTP(w, req)
	}))
	r.t.Cleanup(proxy.Close)
	r.cfg.DispatchURL = proxy.URL
}

func (r *rhrRun) setUpDispatch() {
	t := r.t
	r.dispatch.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Role holders with real sessions"}, http.StatusCreated, nil)
	r.dispatch.user(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, http.StatusOK, nil)
	create := func() string {
		var created struct {
			Key string `json:"key"`
		}
		title := fmt.Sprintf("acceptance %s %s %s", randomSuffix(t), randomSuffix(t), randomSuffix(t))
		r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title}, http.StatusCreated, &created)
		r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
		return created.Key
	}
	r.t1, r.u, r.v, r.w, r.x, r.y, r.z = create(), create(), create(), create(), create(), create(), create()
	for range rhrBulk {
		r.bulk = append(r.bulk, create())
	}
}

type rhrSeeded struct {
	key   string
	phase phase.Phase
	roles []claim.Role
	pr    int
}

func (r *rhrRun) seededIssues() []rhrSeeded {
	issues := []rhrSeeded{
		{r.t1, phase.Testing, []claim.Role{claim.RoleTester, claim.RoleImplementer}, r.prNumber(r.t1)},
		{r.u, phase.Testing, []claim.Role{claim.RoleTester}, r.prNumber(r.u)},
		{r.v, phase.Planning, []claim.Role{claim.RolePlanner}, 0},
		{r.w, phase.Planning, []claim.Role{claim.RolePlanner}, 0},
		{r.x, phase.Planning, []claim.Role{claim.RolePlanner}, 0},
		{r.y, phase.Planning, []claim.Role{claim.RolePlanner}, 0},
		{r.z, phase.Planning, []claim.Role{claim.RolePlanner}, 0},
	}
	for _, key := range r.bulk {
		issues = append(issues, rhrSeeded{key, phase.Planning, []claim.Role{claim.RolePlanner}, 0})
	}
	return issues
}

func (r *rhrRun) prNumber(issue string) int {
	n, err := strconv.ParseInt(strings.TrimPrefix(r.cfg.Project, "RR"), 16, 64)
	if err != nil {
		r.t.Fatal(err)
	}
	if issue == r.u {
		return int(n) + 2
	}
	return int(n) + 1
}

func (r *rhrRun) seededTokens() []claim.Token {
	var tokens []claim.Token
	for _, s := range r.seededIssues() {
		for _, role := range s.roles {
			tokens = append(tokens, r.token(s.key, role))
		}
	}
	return tokens
}

func (r *rhrRun) paneTokens() []claim.Token {
	return append(r.seededTokens(), r.token(r.u, claim.RoleReviewer))
}

func (r *rhrRun) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *rhrRun) seed() {
	t := r.t
	u := handoffRecordsPull{number: r.prNumber(r.u), branch: "legion/" + r.u, head: headCommit(r.u, "test round"), base: headCommit(r.u, "base tip")}
	r.github = handoffRecordsDaemonGitHub(t, u.branch, u.number, &handoffRecordsHead{sha: u.head}, u)
	ctx := context.Background()
	issues := r.seededIssues()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, s := range issues {
			listed := r.dispatch.issue(s.key)
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: s.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: s.key, Project: r.cfg.Project,
				Title: listed.Title, Phase: s.phase, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: listed.Rank,
				LastDispatchSeq: listed.LastSeq,
			}, s.phase); err != nil {
				return err
			}
			if s.pr != 0 {
				if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
					State: record.PullRequestOpen, Issue: s.key, Repo: liveRepo, Number: s.pr, Branch: "legion/" + s.key, HeadSHA: headCommit(s.key, "test round"), Failing: []string{},
				}); err != nil {
					return err
				}
			}
			if err := r.admit(ctx, tx, s.key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, s := range issues {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, s.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", s.key, err)
		}
		for _, role := range s.roles {
			token := r.token(s.key, role)
			if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
				Token: token, Project: r.project, Tree: s.key, Issue: s.key, Role: role, Generation: 1, State: supervise.StateLaunching,
				BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
			}); err != nil {
				t.Fatalf("record the %s's unfinished launch on %s: %v", role, s.key, err)
			}
		}
	}
	tester := r.token(r.u, claim.RoleTester)
	if err := r.st.PutDelivery(ctx, tester, supervise.Delivery{
		ID: "seeded-start-" + randomSuffix(t), Task: fmt.Sprintf("Continue the acceptance. Issue: %s. Phase: testing. Pull request: #%d.", r.u, r.prNumber(r.u)),
		Generation: 1, Phase: phase.Testing, QueuedAt: time.Now(),
	}); err != nil {
		t.Fatalf("record the task the U tester's start left pending: %v", err)
	}
	for _, token := range r.paneTokens() {
		writePrompt(t, r.cfg, token)
	}
}

func (r *rhrRun) writeProfile(work, home, profile string) map[claim.Token][]string {
	t := r.t
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\nretry:\n  enabled: false\n")
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/role_holders_real_sessions_live_test.go.\nproviders:\n")
	overlays := map[claim.Token][]string{}
	for _, token := range r.paneTokens() {
		pane := r.panes[token]
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
			pane.provider, pane.stand.url, pane.provider+standinModelID, pane.provider)
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(pane.provider))
		own := filepath.Join(dir, pane.provider+".yml")
		writeRoleOverlay(t, own, standinModel(pane.provider))
		overlays[token] = []string{operator, own}
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/role_holders_real_sessions_live_test.go.\n"+
			"enabledModels:\n"+enabled.String()+"startup:\n  setupWizard: false\n")
	return overlays
}

type rhrGatedRuntime struct {
	*localRuntime
	mu    sync.Mutex
	gates map[claim.Token]chan struct{}
}

func (g *rhrGatedRuntime) hold(tokens ...claim.Token) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, token := range tokens {
		if _, held := g.gates[token]; !held {
			g.gates[token] = make(chan struct{})
		}
	}
}

func (g *rhrGatedRuntime) open(tokens ...claim.Token) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, token := range tokens {
		if gate, held := g.gates[token]; held {
			close(gate)
			delete(g.gates, token)
		}
	}
}

func (g *rhrGatedRuntime) wait(ctx context.Context, token claim.Token) error {
	g.mu.Lock()
	gate, held := g.gates[token]
	g.mu.Unlock()
	if !held {
		return nil
	}
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("start %s: the proof held it, and its context ended first: %w", token, ctx.Err())
	}
}

func (g *rhrGatedRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := g.wait(ctx, spec.Claim); err != nil {
		return runtime.Locator{}, err
	}
	return g.localRuntime.Spawn(ctx, spec)
}

func (g *rhrGatedRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := g.wait(ctx, spec.Claim); err != nil {
		return runtime.Locator{}, err
	}
	return g.localRuntime.Resume(ctx, prev, spec)
}

type rhrPane struct {
	provider string
	stand    *completionStandin
	mu       sync.Mutex
	asked    []time.Time
	refuse   bool
}

func newRHRPane(t *testing.T, provider string) *rhrPane {
	t.Helper()
	p := &rhrPane{provider: provider, stand: &completionStandin{modelStandin: &modelStandin{name: provider}}}
	p.stand.serve(t, http.HandlerFunc(p.serveHTTP))
	return p
}

func (p *rhrPane) serveHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		p.stand.ServeHTTP(w, req)
		return
	}
	p.mu.Lock()
	p.asked = append(p.asked, time.Now())
	refuse := p.refuse
	p.mu.Unlock()
	if !refuse {
		p.stand.ServeHTTP(w, req)
		return
	}
	body, ok := p.stand.take(w, req)
	if !ok {
		return
	}
	if isSideQuestion(body) {
		streamAnthropicText(w, p.provider, "PROCEEDING")
		return
	}
	writeInvalidRequest(w, anthropicRefusal("messages: unexpected role"))
}

func (p *rhrPane) firstAskedAfter(at time.Time) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, asked := range p.asked {
		if !asked.Before(at) {
			return asked, true
		}
	}
	return time.Time{}, false
}

type rhrPair struct{ Role, Session string }

func (p rhrPair) String() string { return p.Role + "=" + p.Session }

func rhrSort(ps []rhrPair) []rhrPair {
	sort.Slice(ps, func(i, j int) bool {
		if ps[i].Role != ps[j].Role {
			return ps[i].Role < ps[j].Role
		}
		return ps[i].Session < ps[j].Session
	})
	return ps
}

func rhrNames(ps []rhrPair, session string) bool {
	return slices.ContainsFunc(ps, func(p rhrPair) bool { return p.Session == session })
}

func (r *rhrRun) live(issue string) []rhrPair {
	out := []rhrPair{}
	for _, c := range r.d.claims() {
		if c.Issue == issue && c.Session != "" && c.Role != claim.RoleController && slices.Contains(rhrLiveStates, c.State) {
			out = append(out, rhrPair{string(c.Role), c.Session})
		}
	}
	return rhrSort(out)
}

func (r *rhrRun) holders(issue string) (int, []rhrPair, string) {
	request, err := http.NewRequest(http.MethodGet, r.dispatch.base+"/api/v1/issues/"+issue+"/role-holders", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+r.dispatch.token)
	response, err := r.dispatch.client.Do(request)
	if err != nil {
		return 0, nil, err.Error()
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return response.StatusCode, nil, string(body)
	}
	var read struct {
		Holders []struct {
			Role    string `json:"role"`
			Session string `json:"session"`
		} `json:"holders"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		r.t.Fatalf("decode %s: %v", body, err)
	}
	out := []rhrPair{}
	for _, h := range read.Holders {
		out = append(out, rhrPair{h.Role, h.Session})
	}
	return http.StatusOK, rhrSort(out), strings.TrimSpace(string(body))
}

func (r *rhrRun) listed(issue string) []rhrPair {
	_, got, _ := r.holders(issue)
	return got
}

func (r *rhrRun) converge(issue string, within time.Duration) time.Duration {
	start := time.Now()
	var got, want []rhrPair
	var status int
	var body string
	for time.Since(start) < within {
		want = r.live(issue)
		status, got, body = r.holders(issue)
		if status == http.StatusOK && slices.Equal(got, want) {
			r.note("%s: Dispatch lists %v = the daemon's live set, after %s; GET body %s", issue, got, time.Since(start).Round(time.Millisecond), body)
			return time.Since(start)
		}
		time.Sleep(250 * time.Millisecond)
	}
	r.check(false, "%s: after %s Dispatch answers %d %v (%s), the daemon's live set is %v", issue, within, status, got, body, want)
	return time.Since(start)
}

func (r *rhrRun) up(role claim.Role, issue string) api.OperatorClaim {
	r.t.Helper()
	token := r.token(issue, role)
	opened := time.Now()
	r.gate.open(token)
	r.awaitReady(token)
	held := r.claim(token)
	r.note("%s's %s: its real pane registered and reported ready as session %s, %s after its start was let go (process %s)",
		issue, role, held.Session, time.Since(opened).Round(time.Millisecond), held.Locator.Label())
	return held
}

func (r *rhrRun) idle(token claim.Token) {
	r.t.Helper()
	r.await(string(token)+" idle", 2*time.Minute, func() bool { return r.claim(token).State == string(supervise.StateIdle) })
}

func (r *rhrRun) settled(token claim.Token) {
	r.t.Helper()
	r.await(string(token)+" idle, or ready with no task", 2*time.Minute, func() bool {
		c := r.claim(token)
		return c.State == string(supervise.StateIdle) || (c.State == string(supervise.StateReady) && c.Pending == nil)
	})
}

func (r *rhrRun) idleUp(issue string) api.OperatorClaim {
	r.t.Helper()
	held := r.up(claim.RolePlanner, issue)
	r.idle(held.Token)
	r.converge(issue, 60*time.Second)
	return held
}

func (r *rhrRun) waitState(token claim.Token, states ...string) string {
	r.t.Helper()
	var state string
	r.await(fmt.Sprintf("%s in %v", token, states), 2*time.Minute, func() bool {
		state = r.claim(token).State
		return slices.Contains(states, state)
	})
	return state
}

func (r *rhrRun) operator(token claim.Token, action string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, nil, true)
	if status/100 != 2 {
		r.t.Fatalf("operator %s %s = %d %s", action, token, status, body)
	}
	r.note("operator %s of %s: %d", action, token, status)
}

func (r *rhrRun) operatorStatus(token claim.Token, action string, body any) (int, string) {
	status, answer := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/"+action, body, true)
	return status, strings.TrimSpace(string(answer))
}

func (r *rhrRun) operatorStatusLong(token claim.Token, action string) (int, string) {
	request, err := http.NewRequest(http.MethodPost, r.d.base+"/legion/v1/operator/claims/"+string(token)+"/"+action, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := (&http.Client{Timeout: 2 * time.Minute}).Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, strings.TrimSpace(string(body))
}

func (r *rhrRun) storedState(token claim.Token) (string, string) {
	var state, session string
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `select state, session from claims where token = $1`, string(token)).Scan(&state, &session)
	}); err != nil {
		r.t.Fatal(err)
	}
	return state, session
}

func (r *rhrRun) exec(statement string, args ...any) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), statement, args...)
		return err
	}); err != nil {
		r.t.Fatalf("exec %q: %v", statement, err)
	}
}

func (r *rhrRun) count(statement string, args ...any) int {
	r.t.Helper()
	var n int
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), statement, args...).Scan(&n)
	}); err != nil {
		r.t.Fatalf("count %q: %v", statement, err)
	}
	return n
}

func (r *rhrRun) refuseRolePublications() {
	r.exec(`create or replace function acc_refuse_role_holders() returns trigger language plpgsql as $$
		begin raise exception 'acceptance: the store refuses this role_holders_publish row'; end $$`)
	r.exec(`create trigger acc_refuse_role_holders before insert on outbox for each row
		when (new.kind = 'role_holders_publish') execute function acc_refuse_role_holders()`)
	r.note("the daemon's store now refuses every role_holders_publish insert (trigger acc_refuse_role_holders)")
}

func (r *rhrRun) allowRolePublications() {
	r.exec(`drop trigger if exists acc_refuse_role_holders on outbox`)
	r.note("the trigger is dropped: the store takes role_holders_publish rows again")
}

type rhrAccess struct {
	at                                  time.Time
	method, route, path, caller, status string
}

var rhrTextField = regexp.MustCompile(`(?:^| )([^ =]+)=("(?:[^"\\]|\\.)*"|[^ ]*)`)

func rhrAccessLine(line string) (rhrAccess, bool) {
	line = strings.TrimSpace(line)
	members := map[string]string{}
	var message string
	if strings.HasPrefix(line, "{") {
		var decoded map[string]any
		if json.Unmarshal([]byte(line), &decoded) != nil {
			return rhrAccess{}, false
		}
		for key, value := range decoded {
			switch value := value.(type) {
			case string:
				members[key] = value
			case float64:
				members[key] = strconv.FormatFloat(value, 'f', -1, 64)
			}
		}
		message = members["message"]
	} else {
		for _, field := range rhrTextField.FindAllStringSubmatch(line, -1) {
			value := field[2]
			if unquoted, err := strconv.Unquote(value); err == nil && strings.HasPrefix(value, `"`) {
				value = unquoted
			}
			members[field[1]] = value
		}
		message = members["msg"]
	}
	if message != "dispatch: request" {
		return rhrAccess{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, members["time"])
	if err != nil {
		return rhrAccess{}, false
	}
	return rhrAccess{at: at, method: members["method"], route: members["route"], path: members["path"],
		caller: members["caller"], status: members["status"]}, true
}

// Dispatch writes its access line as one JSON object, and a build before it, which a rollback
// runs, as slog's text line: rhrAccessLine reads either by its members' names, and no other line.
func TestRHRAccessLineReadsEitherForm(t *testing.T) {
	t.Parallel()
	want := rhrAccess{
		at:     time.Date(2026, 12, 18, 10, 0, 1, 250_000_000, time.UTC),
		method: "PUT",
		route:  "/api/v2/issues/{key}/role-holder-session-set",
		path:   "/api/v2/issues/ACME-1/role-holder-session-set",
		caller: "legion-daemon:ACME",
		status: "200",
	}
	for _, row := range []struct{ name, line string }{
		{"the JSON line", `{"time":"2026-12-18T10:00:01.25Z","severity":"INFO","message":"dispatch: request","method":"PUT","route":"/api/v2/issues/{key}/role-holder-session-set","path":"/api/v2/issues/ACME-1/role-holder-session-set","caller_kind":"session","caller":"legion-daemon:ACME","host":"127.0.0.1:8777","user_agent":"x status=500","status":200,"elapsed_ms":4}` + "\n"},
		{"the text line", `time=2026-12-18T10:00:01.250Z level=INFO msg="dispatch: request" method=PUT route=/api/v2/issues/{key}/role-holder-session-set path=/api/v2/issues/ACME-1/role-holder-session-set caller_kind=session caller=legion-daemon:ACME user_agent="x status=500 path=/x" status=200 elapsed_ms=4` + "\n"},
	} {
		got, ok := rhrAccessLine(row.line)
		if !ok || !got.at.Equal(want.at) || got.method != want.method || got.route != want.route ||
			got.path != want.path || got.caller != want.caller || got.status != want.status {
			t.Errorf("%s read as %+v (an access line: %t), want %+v", row.name, got, ok, want)
		}
	}
	for _, line := range []string{
		`{"time":"2026-12-18T10:00:02Z","severity":"WARNING","message":"dispatch: request authenticated with a previous shared agent token","method":"PUT"}`,
		`time=2026-12-18T10:00:02.000Z level=WARN msg="dispatch: request authenticated with a previous shared agent token" method=PUT`,
		`time=2026-12-18T10:00:02.000Z level=INFO msg="dispatch: listening" user_agent="msg=\"dispatch: request\""`,
		`{"message":"dispatch: request","time":"yesterday"}`,
		"not a log line",
	} {
		if got, ok := rhrAccessLine(line); ok {
			t.Errorf("%q read as the access line %+v, want no access line", line, got)
		}
	}
}

func (r *rhrRun) accessLog(since time.Time) []rhrAccess {
	var out []rhrAccess
	for line := range strings.Lines(r.dispatch.output.String()) {
		access, ok := rhrAccessLine(line)
		if !ok || access.at.Before(since) {
			continue
		}
		out = append(out, access)
	}
	return out
}

func rhrRolePutIssue(path string) (string, bool) {
	key, ok := strings.CutPrefix(path, "/api/v2/issues/")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(key, "/role-holder-session-set")
}

func rhrRolePuts(lines []rhrAccess) []rhrAccess {
	var out []rhrAccess
	for _, l := range lines {
		if _, ok := rhrRolePutIssue(l.path); l.method == "PUT" && ok {
			out = append(out, l)
		}
	}
	return out
}

func (r *rhrRun) daemonLog() string {
	path := os.Getenv(liveDaemonLogEnv)
	if path == "" {
		return ""
	}
	body, _ := os.ReadFile(path)
	return string(body)
}

func (r *rhrRun) paneLogs(token claim.Token) string {
	paths, _ := filepath.Glob(filepath.Join(r.rt.paneLogs, string(token)+".*.log"))
	var all strings.Builder
	for _, path := range paths {
		body, _ := os.ReadFile(path)
		all.Write(body)
	}
	return all.String()
}

func (r *rhrRun) launchedFrom(token claim.Token, generation uint64, within time.Duration) (uint64, bool) {
	var newest uint64
	ok := false
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		for _, spec := range r.rt.LaunchesOf(token) {
			if spec.Generation >= generation {
				newest, ok = spec.Generation, true
			}
		}
		if ok {
			return newest, true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0, false
}

func (r *rhrRun) newestGeneration(token claim.Token) uint64 {
	var newest uint64
	for _, spec := range r.rt.LaunchesOf(token) {
		newest = max(newest, spec.Generation)
	}
	return newest
}

func (r *rhrRun) registeredAfter(token claim.Token, mark int, within time.Duration) *loggedRecord {
	return r.awaitLogFrom("the registration of "+string(token), mark, within, func(l loggedRecord) bool {
		return l.Message == "api: claim registered" && l.Attrs["claim"] == string(token)
	})
}

type rhrPut struct {
	at      time.Time
	issue   string
	holders []rhrPair
	fault   *rhrFault
}

type rhrFault struct {
	name   string
	status int
	hold   chan struct{}
}

func (r *rhrRun) setFault(f *rhrFault) {
	r.faultMu.Lock()
	r.fault = f
	r.faultMu.Unlock()
	if f == nil {
		r.note("the proxy passes every role-holder PUT to Dispatch again")
	} else {
		r.note("the proxy now answers every role-holder PUT itself: %s", f.name)
	}
}

func (r *rhrRun) recordPut(issue string, body []byte) *rhrFault {
	var sent struct {
		Holders []struct {
			Role    string `json:"role"`
			Session string `json:"session"`
		} `json:"holders"`
	}
	_ = json.Unmarshal(body, &sent)
	p := rhrPut{at: time.Now(), issue: issue, holders: []rhrPair{}}
	for _, h := range sent.Holders {
		p.holders = append(p.holders, rhrPair{h.Role, h.Session})
	}
	rhrSort(p.holders)
	r.faultMu.Lock()
	defer r.faultMu.Unlock()
	p.fault = r.fault
	r.puts = append(r.puts, p)
	return p.fault
}

func (r *rhrRun) putsOf(issue string, since time.Time) []rhrPut {
	r.faultMu.Lock()
	defer r.faultMu.Unlock()
	var out []rhrPut
	for _, p := range r.puts {
		if p.issue == issue && !p.at.Before(since) {
			out = append(out, p)
		}
	}
	return out
}

func (r *rhrRun) notePuts(issue string, since time.Time, label string) []rhrPut {
	puts := r.putsOf(issue, since)
	var lines []string
	for _, p := range puts {
		line := fmt.Sprintf("+%s %v", p.at.Sub(since).Round(time.Millisecond), p.holders)
		if p.fault != nil {
			line += " (answered by the proxy: " + p.fault.name + ")"
		}
		lines = append(lines, line)
	}
	r.note("%s: %d PUT(s) of %s: %s", label, len(puts), issue, strings.Join(lines, "; "))
	return puts
}

func (r *rhrRun) gone(issue, session string, within time.Duration) (time.Duration, bool) {
	start := time.Now()
	deadline := start.Add(within)
	for time.Now().Before(deadline) {
		if status, got, _ := r.holders(issue); status == http.StatusOK && !rhrNames(got, session) {
			return time.Since(start), true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return time.Since(start), false
}

func (r *rhrRun) rowLease(issue string) string {
	var out string
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), `select coalesce(extract(epoch from lease_until - clock_timestamp())::text, 'none'),
				lease_token <> '', attempts, extract(epoch from next_at - clock_timestamp())::text
			from outbox where kind = 'role_holders_publish' and issue = $1`, issue)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var lease, due string
			var leased bool
			var attempts int
			if err := rows.Scan(&lease, &leased, &attempts, &due); err != nil {
				return err
			}
			out += fmt.Sprintf("row: lease ends in %ss, leased %v, attempts %d, due in %ss", lease, leased, attempts, due)
		}
		return rows.Err()
	}); err != nil {
		r.t.Fatal(err)
	}
	if out == "" {
		return "no row"
	}
	return out
}

func (r *rhrRun) oldKindRow() {
	var posted []rhrAccess
	ran := false
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		posted = nil
		for _, l := range r.accessLog(time.Time{}) {
			if l.method == "POST" && l.path == "/api/v1/issues/"+r.bulk[1]+"/comments" && strings.HasPrefix(l.caller, "legion-daemon:") {
				posted = append(posted, l)
			}
		}
		if len(posted) > 0 && r.count(`select count(*) from outbox where kind = 'dispatch_message' and issue = $1`, r.bulk[1]) == 0 {
			ran = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	left := r.count(`select count(*) from outbox where kind = 'dispatch_message' and issue = $1`, r.bulk[1])
	r.check(ran, "the dispatch_message row of %s did not run: %d Dispatch posts by the daemon, %d rows left", r.bulk[1], len(posted), left)
	for _, l := range posted {
		r.note("Dispatch logged %s %s by %s: %s at %s; dispatch_message rows of %s left: %d", l.method, l.path, l.caller, l.status, l.at.Format(time.RFC3339Nano), r.bulk[1], left)
	}
}

func (r *rhrRun) try() {
	r.up(claim.RoleTester, r.t1)
	r.up(claim.RoleImplementer, r.t1)
	r.converge(r.t1, 90*time.Second)
	_, got, body := r.holders(r.t1)
	r.check(len(got) == 2, "%s lists %d holders after its two claims readied, want 2: %s", r.t1, len(got), body)
	r.note("curl-equivalent: GET %s/api/v1/issues/%s/role-holders -> %s", r.dispatch.base, r.t1, body)
}

func (r *rhrRun) endBySuspend() {
	token := r.token(r.t1, claim.RoleImplementer)
	r.settled(token)
	session := r.claim(token).Session
	r.operator(token, "suspend")
	r.waitState(token, "suspended")
	r.converge(r.t1, 90*time.Second)
	r.check(!rhrNames(r.listed(r.t1), session), "the suspended session %s is still listed on %s", session, r.t1)
}

func (r *rhrRun) endByStop() {
	token := r.token(r.t1, claim.RoleTester)
	r.settled(token)
	session := r.claim(token).Session
	r.operator(token, "stop")
	state := r.waitState(token, "retired", "failed", "suspended")
	r.note("the tester's claim is now %s", state)
	r.converge(r.t1, 90*time.Second)
	r.check(!rhrNames(r.listed(r.t1), session), "the stopped tester's session %s is still listed on %s", session, r.t1)
}

func (r *rhrRun) daemonStartedRole() {
	r.up(claim.RoleTester, r.u)
	r.converge(r.u, 90*time.Second)
	task := r.tester.awaitReached(r.t, paneReady)
	r.note("the U tester's pane is in the turn its testing task began, held at its model endpoint: %q", task)
	r.tester.release()
	result := r.tester.awaitResult(r.t, 2*time.Minute)
	r.note("the tester's turn called legion handoff_complete; the tool answered (error %t): %s", result.isError, result.text)
	r.await(r.u+" in reviewing", 2*time.Minute, func() bool { return r.d.state().Issues[r.u].Phase == phase.Reviewing })
	r.note("%s moved to reviewing", r.u)
	reviewer := r.token(r.u, claim.RoleReviewer)
	r.await("the daemon to start the reviewer of "+r.u, 2*time.Minute, func() bool {
		return slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == reviewer })
	})
	r.awaitReady(reviewer)
	r.note("the reviewer the daemon started is ready as session %s", r.claim(reviewer).Session)
	r.converge(r.u, 90*time.Second)
}

func (r *rhrRun) enqueueFailsAtReady() {
	token := r.token(r.v, claim.RolePlanner)
	r.exec(`create sequence if not exists acc_rhr_ready_refusals`)
	r.exec(fmt.Sprintf(`create or replace function acc_rhr_refuse_ready() returns trigger language plpgsql as $$
		begin
			if new.kind = 'role_holders_publish' and new.issue = '%s'
				and not exists (select 1 from claims c where c.issue = new.issue
					and c.xmin = (pg_current_xact_id()::text::bigint %% 4294967296)::text::xid)
				and nextval('acc_rhr_ready_refusals') = 1 then
				raise exception 'acceptance: the store refuses the queue of this ready';
			end if;
			return new;
		end $$`, r.v))
	r.exec(`create trigger acc_rhr_refuse_ready before insert on outbox for each row execute function acc_rhr_refuse_ready()`)
	r.note("the store now refuses the first queue of %s made by no claim write: the queue of its planner's first ready", r.v)
	mark := r.daemon.count()
	opened := time.Now()
	r.gate.open(token)
	refused := r.awaitLogFrom("the refused ready of "+string(token), mark, paneReady, func(l loggedRecord) bool {
		return strings.HasPrefix(l.Message, "api: refused a ready") && l.Attrs["claim"] == string(token)
	})
	r.note("daemon at +%s: %s (claim %v, error %v)", refused.at.Sub(opened).Round(time.Millisecond), refused.Message, refused.Attrs["claim"], refused.Attrs["error"])
	r.awaitReady(token)
	held := r.claim(token)
	r.note("then the claim is %s as session %s, %s after its start was let go", held.State, held.Session, time.Since(opened).Round(time.Millisecond))
	r.check(r.count(`select last_value::int from acc_rhr_ready_refusals`) >= 1, "the store refused no queue of %s's ready", r.v)
	retries := strings.Count(r.paneLogs(token), "claims/ready failed (attempt")
	r.note("the pane's own log says claims/ready failed and was retried %d time(s)", retries)
	r.check(retries >= 1, "the planner's own plugin logged no retried ready after the 503")
	first, asked := r.panes[token].firstAskedAfter(opened)
	r.check(!asked || first.After(refused.at), "a task reached %s's model at %s, before the refused ready at %s", token, first.Format(time.RFC3339Nano), refused.at.Format(time.RFC3339Nano))
	if asked {
		r.note("the first task reached the planner's model %s after the refused ready", first.Sub(refused.at).Round(time.Millisecond))
	}
	r.exec(`drop trigger if exists acc_rhr_refuse_ready on outbox`)
	r.converge(r.v, 90*time.Second)
}

func (r *rhrRun) dispatchDownAtStart() {
	token := r.token(r.w, claim.RolePlanner)
	r.dispatch.stop()
	down := time.Now()
	r.note("Dispatch stopped at %s", down.UTC().Format(time.RFC3339Nano))
	r.gate.open(token)
	r.awaitReady(token)
	readyAt := time.Now()
	r.note("the planner of %s is %s as session %s while Dispatch is down, %s after the stop", r.w, r.claim(token).State, r.claim(token).Session, readyAt.Sub(down).Round(time.Millisecond))
	asked, ok := r.panes[token].firstAskedAfter(down)
	deadline := time.Now().Add(30 * time.Second)
	for !ok && time.Now().Before(deadline) {
		time.Sleep(250 * time.Millisecond)
		asked, ok = r.panes[token].firstAskedAfter(down)
	}
	r.check(ok, "no task reached the planner's model within 30 s of its ready with Dispatch down (the task is held for Dispatch)")
	if ok {
		r.note("its task reached its model with Dispatch down, %s after the stop", asked.Sub(down).Round(time.Millisecond))
	}
	time.Sleep(5 * time.Second)
	rows := r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, r.w)
	r.note("role_holders_publish rows of %s while Dispatch is down: %d", r.w, rows)
	r.dispatch.start()
	back := time.Now()
	r.note("Dispatch started again at %s, %s after its stop", back.UTC().Format(time.RFC3339Nano), back.Sub(down).Round(time.Millisecond))
	took := r.converge(r.w, 150*time.Second)
	r.note("the publication of %s landed %s after Dispatch was back", r.w, took.Round(time.Millisecond))
	for _, l := range rhrRolePuts(r.accessLog(back.Add(-time.Second))) {
		if strings.Contains(l.path, r.w) {
			r.note("   Dispatch logged PUT %s status %s at %s", l.path, l.status, l.at.Format(time.RFC3339Nano))
		}
	}
}

func (r *rhrRun) burst() {
	held := r.up(claim.RolePlanner, r.x)
	r.idle(held.Token)
	r.converge(r.x, 90*time.Second)
	pid := held.Locator.Label()
	r.operator(held.Token, "suspend")
	r.waitState(held.Token, "suspended")
	r.note("suspended; the process %s is gone: %v", pid, r.claim(held.Token).Locator == nil || r.claim(held.Token).Locator.Label() != pid)
	r.converge(r.x, 90*time.Second)
	before := r.newestGeneration(held.Token)
	mark := r.daemon.count()
	r.operator(held.Token, "resume")
	if _, ok := r.launchedFrom(held.Token, before+1, 2*time.Minute); !ok {
		r.t.Fatalf("the resume started no generation %d of %s's planner", before+1, r.x)
	}
	registered := r.registeredAfter(held.Token, mark, paneReady)
	r.note("the resumed pane registered as session %v (the session before the suspension: %s)", registered.Attrs["session"], held.Session)
	r.check(registered.Attrs["session"] == held.Session, "the resumed planner of %s registered as %v, not the session it kept, %s", r.x, registered.Attrs["session"], held.Session)
	r.awaitReady(held.Token)
	r.converge(r.x, 90*time.Second)
}

func (r *rhrRun) bulkReady() {
	start := time.Now()
	var tokens []claim.Token
	for _, key := range r.bulk {
		tokens = append(tokens, r.token(key, claim.RolePlanner))
	}
	r.gate.open(tokens...)
	r.note("opened the starts of %d planners at once", len(tokens))
	for _, token := range tokens {
		r.awaitReady(token)
	}
	r.note("%d real panes registered and readied in %s", len(tokens), time.Since(start).Round(time.Millisecond))
	for _, key := range r.bulk {
		r.converge(key, 120*time.Second)
	}
	puts := rhrRolePuts(r.accessLog(start))
	if len(puts) > 0 {
		r.note("Dispatch logged %d role-holder PUTs while the fleet readied, last at +%s", len(puts), puts[len(puts)-1].at.Sub(start).Round(time.Millisecond))
	}
}

func (r *rhrRun) stopBetweenEndAndPublication() {
	y := r.up(claim.RolePlanner, r.y)
	z := r.up(claim.RolePlanner, r.z)
	r.idle(y.Token)
	r.idle(z.Token)
	r.converge(r.y, 90*time.Second)
	r.converge(r.z, 90*time.Second)

	r.refuseRolePublications()
	status, answer := r.operatorStatus(y.Token, "suspend", nil)
	r.note("operator suspend of %s with the store refusing the queue: %d %.220s", y.Token, status, answer)
	time.Sleep(3 * time.Second)
	ys, _ := r.storedState(y.Token)
	r.note("3 s later the store holds %s for %s; the daemon's machine shows %s", ys, y.Token, r.claim(y.Token).State)
	for line := range strings.Lines(r.daemonLog()) {
		if strings.Contains(line, "queue the role-holder publication of ") && strings.Contains(line, "issue="+r.y+" ") {
			r.note("daemon log: %.260s", strings.TrimSpace(line))
		}
	}
	_, got, _ := r.holders(r.y)
	r.note("Dispatch lists %v on %s; the daemon's live set is %v", got, r.y, r.live(r.y))
	oldToken := r.token(r.bulk[0], claim.RolePlanner)
	r.idle(oldToken)
	status, answer = r.operatorStatus(oldToken, "suspend", nil)
	r.note("operator suspend of %s with the store refusing the queue: %d %.160s", oldToken, status, answer)
	time.Sleep(3 * time.Second)
	r.allowRolePublications()

	r.dispatch.stop()
	r.operator(z.Token, "suspend")
	r.waitState(z.Token, "suspended")
	time.Sleep(3 * time.Second)
	rows := r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, r.z)
	r.note("with Dispatch down, %s's publication row is queued: %d row(s)", r.z, rows)
	r.check(rows == 1, "%d role_holders_publish rows of %s, want 1 queued", rows, r.z)

	r.d.stop()
	r.note("daemon stopped with %s's end unpublished and %s's row unrun; the real panes still run", r.y, r.z)
	r.exec(`update claims set updated_at = now() - interval '8 days' where token = $1`, string(oldToken))
	r.note("%s's claim now reads as last changed eight days ago (claims.updated_at)", r.bulk[0])
	r.dispatch.start()
	queuedBefore := r.count(`select count(*) from outbox where kind = 'role_holders_publish'`)
	booted := r.boot()
	r.note("daemon booted again at %s on the same port; %d role_holders_publish rows were in the outbox before the boot", booted.UTC().Format(time.RFC3339Nano), queuedBefore)
	r.converge(r.y, 150*time.Second)
	r.converge(r.z, 150*time.Second)
	gotY, gotZ := r.listed(r.y), r.listed(r.z)
	r.check(slices.Equal(gotY, r.live(r.y)) && len(gotZ) == 0, "after the restart Dispatch lists %v on %s (the daemon's live set %v) and %v on %s, want the live set and []", gotY, r.y, r.live(r.y), gotZ, r.z)
	ys, _ = r.storedState(y.Token)
	r.note("after the restart the store holds %s for %s and Dispatch lists %v", ys, r.y, gotY)

	var puts []rhrAccess
	quiet := false
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		puts = rhrRolePuts(r.accessLog(booted))
		if len(puts) > 0 && time.Since(puts[len(puts)-1].at) > 10*time.Second {
			quiet = true
			break
		}
		time.Sleep(time.Second)
	}
	issues, statuses := map[string]int{}, map[string]int{}
	for _, l := range puts {
		issues[l.path]++
		statuses[l.status]++
	}
	r.check(len(puts) > 0, "the restart: Dispatch logged no role-holder PUT since the boot in the 3 m this step waits for the boot's PUTs")
	if len(puts) > 0 {
		r.note("the restart: %d role-holder PUTs for %d issues (statuses %v); the first at +%s and the last at +%s after the boot began",
			len(puts), len(issues), statuses, puts[0].at.Sub(booted).Round(time.Millisecond), puts[len(puts)-1].at.Sub(booted).Round(time.Millisecond))
		r.check(quiet, "the restart: Dispatch logged %d role-holder PUTs since the boot, the last at +%s after it, and never 10 s with no other in the 3 m this step waits",
			len(puts), puts[len(puts)-1].at.Sub(booted).Round(time.Millisecond))
	}
	all := append([]string{r.t1, r.u, r.v, r.w, r.x, r.y, r.z}, r.bulk[1:]...)
	within := 150 * time.Second
	start := time.Now()
	var apart []string
	for time.Since(start) < within {
		apart = apart[:0]
		for _, key := range all {
			want := r.live(key)
			got := r.listed(key)
			if !slices.Equal(got, want) {
				apart = append(apart, fmt.Sprintf("   after the restart %s: Dispatch %v, daemon %v", key, got, want))
			}
		}
		if len(apart) == 0 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	for _, line := range apart {
		r.note("%s", line)
	}
	r.check(len(apart) == 0, "%d issues disagree with the daemon %s after the restart's PUTs settled", len(apart), within)
	r.note("after the restart %d of %d issues agree with the daemon's live set, after %s (the eight-day probe %s left out)", len(all)-len(apart), len(all), time.Since(start).Round(time.Millisecond), r.bulk[0])
	_, gotOld, body := r.holders(r.bulk[0])
	r.note("after the boot's PUTs settled, %s: Dispatch lists %v (%s); the daemon's live set is %v", r.bulk[0], gotOld, body, r.live(r.bulk[0]))
}

func (r *rhrRun) refusedEndOwed(issue, action string) {
	c := r.idleUp(issue)
	session := c.Session
	ended := map[string]string{"suspend": "suspended", "stop": "retired"}[action]
	locked, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(context.Background(), `select 1 from claims where token = $1 for update`, string(c.Token)); err != nil {
				return err
			}
			close(locked)
			<-release
			return nil
		})
	}()
	testwait.Receive(r.t, "the row lock of "+string(c.Token), locked)
	r.note("another transaction now holds the row of %s (select … for update)", c.Token)
	start := time.Now()
	type answer struct {
		status int
		body   string
		took   time.Duration
	}
	answered := make(chan answer, 1)
	go func() {
		status, body := r.operatorStatusLong(c.Token, action)
		answered <- answer{status, body, time.Since(start)}
	}()
	var first answer
	select {
	case first = <-answered:
	case <-time.After(60 * time.Second):
		r.check(false, "%s: the %s with the row held did not answer within 60 s", issue, action)
	}
	stored, _ := r.storedState(c.Token)
	memory := string(r.claim(c.Token).State)
	r.note("with the row still held, operator %s answered %d in %s: %.300s; the store holds %s; the daemon's machine shows %s; the pane's process %s",
		action, first.status, first.took.Round(time.Millisecond), first.body, stored, memory, r.processOf(c.Token))
	r.check(first.status == http.StatusInternalServerError && strings.Contains(first.body, "deadline exceeded"),
		"%s: the %s with the row held answered %d %.200s, want the 500 of a write that ran out its deadline, which is owed", issue, action, first.status, first.body)
	r.check(stored != ended, "%s: with the row held the store already holds %s, so no write of the %s was owed", issue, stored, action)
	r.check(memory == ended, "%s: after the %s's write was owed the daemon's machine shows %s, want %s: memory that holds the row's state is a refusal, which no decision writes again", issue, action, memory, ended)
	close(release)
	if err := testwait.Receive(r.t, "the row lock's transaction to end", done); err != nil {
		r.t.Fatalf("the row lock's transaction: %v", err)
	}
	released := time.Now()
	r.note("the lock is released; no request is made from here on")
	if !r.holdsWithin(30*time.Second, func() bool { s, _ := r.storedState(c.Token); return s == ended }) {
		s, _ := r.storedState(c.Token)
		r.check(false, "%s: 30 s after the row was released, with no new request, the store holds %s, want %s: the owed write was not made", issue, s, ended)
	}
	stored, _ = r.storedState(c.Token)
	r.note("%s after the lock was released, with no new request: the store holds %s; the daemon's machine shows %s",
		time.Since(released).Round(time.Millisecond), stored, r.claim(c.Token).State)
	took, ok := r.gone(issue, session, 30*time.Second)
	_, after, gb := r.holders(issue)
	r.note("after the owed write landed, within %s Dispatch lists %v (%s); the daemon's live set is %v",
		took.Round(time.Millisecond), after, gb, r.live(issue))
	r.check(ok, "%s: 30 s after the owed %s write landed, Dispatch still lists the ended session %s", issue, action, session)
	r.notePuts(issue, start, "PUTs from the owed "+action+" on")
	for line := range strings.Lines(r.daemonLog()) {
		if strings.Contains(line, string(c.Token)) && strings.Contains(line, "level=WARN") {
			r.note("   daemon log: %.300s", strings.TrimSpace(line))
		}
	}
}

func (r *rhrRun) processOf(token claim.Token) string {
	r.rt.mu.Lock()
	pane, ok := r.rt.panes[token]
	r.rt.mu.Unlock()
	if !ok {
		return "none recorded"
	}
	select {
	case <-pane.done:
		return fmt.Sprintf("pid %d has ended", pane.pid)
	default:
		return fmt.Sprintf("pid %d still runs", pane.pid)
	}
}

func (r *rhrRun) holdsWithin(within time.Duration, want func() bool) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if want() {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return want()
}

func (r *rhrRun) stopBeforePut(issue string) {
	c := r.idleUp(issue)
	hold := make(chan struct{})
	r.setFault(&rhrFault{name: "hold", hold: hold})
	start := time.Now()
	status, body := r.operatorStatus(c.Token, "stop", nil)
	r.note("operator stop with every role-holder PUT held at the proxy: %d %.120s", status, body)
	inFlight := r.holdsWithin(10*time.Second, func() bool { return len(r.putsOf(issue, start)) > 0 })
	stored, _ := r.storedState(c.Token)
	r.note("%s after the stop: the store holds %s; %s; PUTs that reached the proxy since the stop: %d (held, never forwarded); Dispatch lists %v; the pane's process %s",
		time.Since(start).Round(time.Millisecond), stored, r.rowLease(issue), len(r.putsOf(issue, start)), r.listed(issue), r.processOf(c.Token))
	r.check(inFlight, "%s: no role-holder PUT of the stop reached the proxy within 10 s, so the daemon would stop with nothing in flight", issue)
	r.check(stored == "retired", "%s: the stop's claim write did not commit: the store holds %s", issue, stored)
	r.d.stop()
	r.note("the daemon stopped with the PUT in flight; then: %s; Dispatch lists %v", r.rowLease(issue), r.listed(issue))
	r.setFault(nil)
	close(hold)
	booted := r.boot()
	took, ok := r.gone(issue, c.Session, 90*time.Second)
	r.note("booted again; %s after the boot Dispatch lists %v", took.Round(time.Millisecond), r.listed(issue))
	r.notePuts(issue, booted, "PUTs after the boot")
	r.check(ok, "%s: 90 s after the restart Dispatch still lists the stopped session %s", issue, c.Session)
}

func (r *rhrRun) refusedQueue(issue string) {
	c := r.idleUp(issue)
	before := r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, issue)
	r.refuseRolePublications()
	status, body := r.operatorStatus(c.Token, "stop", nil)
	r.note("operator stop with the store refusing the outbox insert: %d %.260s", status, body)
	time.Sleep(2 * time.Second)
	stored, storedSession := r.storedState(c.Token)
	rows := r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, issue)
	listed := r.listed(issue)
	r.note("then: the store holds %s with session %q; role_holders_publish rows of the issue %d (before the stop %d); Dispatch lists %v; the daemon's machine shows %s; the pane's process %s",
		stored, storedSession, rows, before, listed, r.claim(c.Token).State, r.processOf(c.Token))
	r.check(stored != "retired", "%s: the store took the stop's claim write though it refused its outbox row", issue)
	r.check(rhrNames(listed, c.Session) == (stored != "retired"), "%s: Dispatch lists %v while the store holds %s", issue, listed, stored)
	r.allowRolePublications()
	status, _ = r.operatorStatus(c.Token, "stop", nil)
	stored, _ = r.storedState(c.Token)
	took, ok := r.gone(issue, c.Session, 60*time.Second)
	r.note("a second stop with the insert allowed: %d; the store holds %s; Dispatch drops the session in %s (%v)", status, stored, took.Round(time.Millisecond), ok)
	r.check(ok, "%s: 60 s after the second stop Dispatch still lists %s", issue, c.Session)
}

func (r *rhrRun) deletedRowBoot(issue string) {
	c := r.idleUp(issue)
	refusal := &rhrFault{name: "503", status: http.StatusServiceUnavailable}
	r.setFault(refusal)
	start := time.Now()
	status, _ := r.operatorStatus(c.Token, "suspend", nil)
	r.waitState(c.Token, "suspended")
	time.Sleep(2 * time.Second)
	refused := r.holdsWithin(10*time.Second, func() bool {
		return slices.ContainsFunc(r.putsOf(issue, start), func(p rhrPut) bool { return p.fault == refusal })
	})
	stored, _ := r.storedState(c.Token)
	r.note("operator suspend while Dispatch answers 503: %d; the store holds %s; %s; the pane's process %s", status, stored, r.rowLease(issue), r.processOf(c.Token))
	r.notePuts(issue, start, "PUTs from the suspend on, before the daemon stops")
	r.check(refused, "%s: no role-holder PUT reached the proxy and was answered by this step's 503 fault in the 12 s after the suspension, so the daemon would stop with no publication refused", issue)
	r.d.stop()
	r.exec(`delete from outbox where kind = 'role_holders_publish'`)
	r.note("the daemon stopped; delete from outbox where kind = 'role_holders_publish' (the rollback section's statement); rows of the issue now %d",
		r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, issue))
	r.setFault(nil)
	booted := r.boot()
	took, ok := r.gone(issue, c.Session, 90*time.Second)
	r.note("booted again; %s after the boot Dispatch lists %v; the daemon's live set %v", took.Round(time.Millisecond), r.listed(issue), r.live(issue))
	r.notePuts(issue, booted, "PUTs after the boot")
	r.check(ok, "%s: 90 s after the restart Dispatch still lists the suspended session %s, whose row was deleted", issue, c.Session)
}

func (r *rhrRun) refusedEnd(issue, action string) {
	c := r.idleUp(issue)
	ended := map[string]string{"suspend": "suspended", "stop": "retired"}[action]
	r.exec(`create or replace function acc_refuse_claim_end() returns trigger language plpgsql as $$
		begin raise exception 'acceptance: the store refuses this claim write'; end $$`)
	r.exec(fmt.Sprintf(`create trigger acc_refuse_claim_end before insert or update on claims for each row
		when (new.token = '%s' and new.state = '%s') execute function acc_refuse_claim_end()`, string(c.Token), ended))
	r.note("the daemon's store now refuses every write of %s that sets state %s", c.Token, ended)
	start := time.Now()
	status, body := r.operatorStatus(c.Token, action, nil)
	r.note("operator %s with the store refusing the write: %d %.300s", action, status, body)
	time.Sleep(3 * time.Second)
	stored, _ := r.storedState(c.Token)
	r.note("3 s later: the store holds %s; the daemon's machine shows %s; Dispatch lists %v; the daemon's live set is %v; the pane's process %s",
		stored, r.claim(c.Token).State, r.listed(issue), r.live(issue), r.processOf(c.Token))
	r.exec(`drop trigger if exists acc_refuse_claim_end on claims`)
	r.note("the trigger is dropped: the store takes the write again")
	status, body = r.operatorStatus(c.Token, action, nil)
	r.note("a second operator %s, the claim's next request: %d %.300s", action, status, body)
	held := status == http.StatusAccepted && r.claim(c.Token).State == "launching"
	if !held && !r.holdsWithin(10*time.Second, func() bool { s, _ := r.storedState(c.Token); return s == ended }) {
		s, _ := r.storedState(c.Token)
		r.check(false, "%s: after the second %s the store holds %s, want %s", issue, action, s, ended)
	}
	if held {
		r.note("the second %s is held for the launch the rebuild started; the row takes the end when that launch ends", action)
	}
	took, ok := r.gone(issue, c.Session, 30*time.Second)
	stored, _ = r.storedState(c.Token)
	r.note("after the repair the store holds %s; within %s Dispatch lists %v; the daemon's live set is %v", stored, took.Round(time.Millisecond), r.listed(issue), r.live(issue))
	r.check(stored == ended, "%s: after the %s was repaired the store holds %s, want %s", issue, action, stored, ended)
	r.check(ok, "%s: 30 s after the repair of the %s's write, Dispatch still lists the ended session %s", issue, action, c.Session)
	r.notePuts(issue, start, "PUTs from the refused "+action+" on")
}

func (r *rhrRun) freshRelaunch(issue string) {
	start := time.Now()
	c := r.idleUp(issue)
	r.notePuts(issue, start, "the registration and ready")
	before := r.newestGeneration(c.Token)
	mark := r.daemon.count()
	relaunchAt := time.Now()
	status, answer := r.operatorStatus(c.Token, "retry", map[string]bool{"freshSession": true})
	r.note("operator retry --fresh-session: %d %.300s", status, answer)
	if _, ok := r.launchedFrom(c.Token, before+1, 2*time.Minute); !ok {
		r.t.Fatalf("the fresh-session retry started no generation %d of %s", before+1, issue)
	}
	registered := r.registeredAfter(c.Token, mark, paneReady)
	r.note("the relaunched pane registered as session %v (the old session %s)", registered.Attrs["session"], c.Session)
	r.check(registered.Attrs["session"] != c.Session, "%s: the fresh-session relaunch registered the old session %s", issue, c.Session)
	r.awaitReady(c.Token)
	r.converge(issue, 60*time.Second)
	time.Sleep(3 * time.Second)
	for _, p := range r.notePuts(issue, relaunchAt, "the fresh-session relaunch") {
		r.check(!rhrNames(p.holders, c.Session), "%s: a PUT at +%s after the relaunch began names the old session: %v", issue, p.at.Sub(relaunchAt).Round(time.Millisecond), p.holders)
	}
}

func (r *rhrRun) sameSessionRelaunch(issue string) {
	c := r.idleUp(issue)
	start := time.Now()
	r.operator(c.Token, "suspend")
	r.waitState(c.Token, "suspended")
	r.converge(issue, 30*time.Second)
	r.check(!rhrNames(r.listed(issue), c.Session), "%s: after the suspension Dispatch still lists the session %s", issue, c.Session)
	before := r.newestGeneration(c.Token)
	r.gate.hold(c.Token)
	answered := make(chan string, 1)
	go func() {
		status, body := r.operatorStatusLong(c.Token, "resume")
		answered <- fmt.Sprintf("%d %.200s", status, body)
	}()
	want := []rhrPair{{string(claim.RolePlanner), c.Session}}
	listed := r.holdsWithin(15*time.Second, func() bool { return slices.Equal(r.listed(issue), want) })
	stored, storedSession := r.storedState(c.Token)
	_, held, body := r.holders(issue)
	r.note("the resume's start held at the runtime: the store holds %s with session %q; Dispatch lists %v (%s)", stored, storedSession, held, body)
	r.check(storedSession == c.Session && listed, "%s: while the resumed process's start is held, the store holds %s with session %q and Dispatch lists %v; want the kept session %s listed, as a launch over a kept session holds its role", issue, stored, storedSession, held, c.Session)
	mark := r.daemon.count()
	r.gate.open(c.Token)
	r.note("the start is let go; operator resume answered %s", <-answered)
	if _, ok := r.launchedFrom(c.Token, before+1, 2*time.Minute); !ok {
		r.t.Fatalf("the resume started no generation %d of %s", before+1, issue)
	}
	registered := r.registeredAfter(c.Token, mark, paneReady)
	r.note("the resumed pane registered as session %v (the session it kept: %s)", registered.Attrs["session"], c.Session)
	r.awaitReady(c.Token)
	r.converge(issue, 60*time.Second)
	r.notePuts(issue, start, "the suspend, resume, registration and ready")
}

func (r *rhrRun) claimFails(issue string) {
	c := r.idleUp(issue)
	pane := r.panes[c.Token]
	pane.mu.Lock()
	pane.refuse = true
	pane.mu.Unlock()
	r.note("the planner's model endpoint now refuses every turn 400 invalid_request_error")
	task := "FAIL-PROBE: answer this task."
	r.note("legion claims deliver --claim %s --task %q:\n%s", c.Token, task, indentOutput(r.legionClaims("deliver", "--claim", string(c.Token), "--task", task)))
	state := r.waitState(c.Token, "failed")
	r.note("the claim is %s", state)
	r.converge(issue, 60*time.Second)
	r.check(!rhrNames(r.listed(issue), c.Session), "%s: the failed planner's session %s is still listed", issue, c.Session)
}

func (r *rhrRun) restartAfterRefusedStop(issue string) {
	c := r.idleUp(issue)
	r.refuseRolePublications()
	status, body := r.operatorStatus(c.Token, "stop", nil)
	r.note("operator stop with the store refusing the outbox insert: %d %.200s", status, body)
	r.allowRolePublications()
	status, body = r.operatorStatus(c.Token, "stop", nil)
	r.note("a second operator stop with the insert allowed: %d %.120s", status, body)
	time.Sleep(2 * time.Second)
	stored, storedSession := r.storedState(c.Token)
	held := r.claim(c.Token)
	before := r.newestGeneration(c.Token)
	r.note("2 s later: the store holds %s with session %q; the daemon's listing shows %s; the pane's process %s; newest launch generation %d; Dispatch lists %v",
		stored, storedSession, held.State, r.processOf(c.Token), before, r.listed(issue))
	r.check(stored == "retired", "%s: after the second stop answered %d the store holds %s, not retired", issue, status, stored)

	r.d.stop()
	stored, _ = r.storedState(c.Token)
	r.note("the daemon stopped; the store holds %s for %s", stored, c.Token)
	booted := r.boot()
	generation, relaunched := r.launchedFrom(c.Token, before+1, 90*time.Second)
	if relaunched {
		time.Sleep(20 * time.Second)
	}
	after := r.claim(c.Token)
	stored, storedSession = r.storedState(c.Token)
	r.note("90 s after the boot: relaunched %v (generation %d); the daemon's listing shows %s in session %q; the store holds %s with session %q; the pane's process %s; Dispatch lists %v",
		relaunched, generation, after.State, after.Session, stored, storedSession, r.processOf(c.Token), r.listed(issue))
	for _, l := range r.logs(func(l loggedRecord) bool { return l.Attrs["claim"] == string(c.Token) && l.at.After(booted) }) {
		r.note("   daemon after the boot: %s %v", l.Message, l.Attrs)
	}
	r.check(!relaunched, "%s: the restart started the claim the operator stopped twice again (generation %d), from its stored row %s", issue, generation, stored)
	r.check(!slices.Contains(rhrLiveStates, after.State), "%s: after the restart the claim the operator stopped reads %s in session %q", issue, after.State, after.Session)
	r.converge(issue, 60*time.Second)
	r.check(!rhrNames(r.listed(issue), c.Session), "%s: after the restart Dispatch still lists the stopped session %s", issue, c.Session)
}
