//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchlog"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const rhrBulk = 50

const rhrDoneBound = outboxLease + 15*time.Second

const rhrR4Linger = time.Hour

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
	t1, u, v, w, x, y, z string
	bulk                 []string
	failed               []string
	faultMu              sync.Mutex
	fault                *rhrFault
	puts                 []rhrPut
}

// The check's six negative controls are `-overlay` builds of the daemon package, handed to the script as `DRIVER`.
// A daemon whose boot queues no publication (`queueRoleHoldersPublish` in `internal/daemon/workflow_publications.go` returns at once) must fail mode `r4` on the deleted row, and a daemon whose end never queues a publication must fail mode `owed` at the done that follows the repaired stop.
// The end control cuts both paths that queue an end's publication: `putClaim` in `internal/store/claims.go`, which queues one where a claim leaves its role, and the trigger function `issues_status_moves_claims_over`, which queues one in the store itself when the person's done marks the issue's claims over.
// The trigger's current body is the `create or replace` in `internal/store/migrations/20261228174929_open_check_claims_over.up.sql`, so the overlay replaces that file; an overlay of the first body alone, in `20261225235304_claims_over.up.sql`, leaves the later body in place.
// A control that cuts `putClaim` alone passes mode `owed`, since the trigger still queues the done's publication, so it proves nothing.
// A daemon whose task claim's ready queues no publication, and which queues one 1 s after that ready is written (`readyPublication` and `ready` in `internal/api/claims.go`, for the hashed task claim of the issue whose key ends `-57`), must fail mode `""` at step 1d, which needs the issue's queue between that claim's last move and its ready.
// A daemon that does the same and, inside that ready, readies the issue's planner again through the planner's own machine, which queues the issue's publication there, must also fail step 1d: the step records each whole-row write of the issue's other claims, and needs the queue between the task claim's last move and its ready to come after every such write in that window.
// A daemon whose launch over a kept session holds no role (`roleHolder` in `internal/store/role_holders.go` and `roleHoldingStates` in `internal/record/store.go` leave out `launching`), and which sends each publication of an issue with such a launch 2 s late (`publishRoleHolders` in `internal/daemon/outbox.go`), must fail mode `landed` at the same-session relaunch, on the PUT that drops the kept session.
// A daemon that publishes each holder without its `works_step` (`publishRoleHolders` in `internal/daemon/outbox.go`) must fail mode `""` at its first comparison of the fold, which needs the published `works_step` of each holder to be the daemon's own.
//
//nolint:paralleltest // it gives the process back the operator's own environment (fixtureenv.Live).
func TestRoleHoldersRealSessionsLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newRHRRun(t)
	switch r.mode {
	case "":
		r.step("7-a-row-of-an-old-kind-queued-before-the-boot-runs", r.oldKindRow)
		r.step("1-the-try-each-running-role-is-listed", r.try)
		r.step("1c-a-stopped-role-keeps-its-session-listed", r.endByStop)
		r.step("5c-the-enqueue-fails-at-the-boot-ready", r.enqueueFailsAtReady)
		r.step("5a-dispatch-is-down-when-a-claim-starts", r.dispatchDownAtStart)
		r.step("4-a-burst-ready-stop-retry-ready-on-one-issue", r.burst)
		r.step("5e-the-fleet-readies-at-once", r.bulkReady)
		r.step("5d-the-daemon-stops-between-a-done-and-its-publication-and-5e-the-restart", r.stopBetweenEndAndPublication)
		r.step("1d-a-role-the-daemon-starts-is-listed", r.daemonStartedRole)
	case "owed":
		r.step("r3-1d-a-stop-whose-write-the-daemon-owes-then-the-done", func() { r.refusedEndOwed(r.bulk[5], "stop") })
	case "r4":
		r.step("r4-4a-the-daemon-stops-after-the-done-commits-before-the-put", func() { r.stopBeforePut(r.bulk[0]) })
		r.step("r4-4b-the-store-refuses-the-outbox-insert-of-the-done", func() { r.refusedQueue(r.bulk[1]) })
		r.step("r4-c-a-deleted-row-of-the-done-the-boot-publishes", func() { r.deletedRowBoot(r.bulk[2]) })
	case "landed":
		r.step("r3-1b-a-stop-whose-first-write-the-store-refused-then-the-done", func() { r.refusedEnd(r.bulk[1], "stop") })
		r.step("r3-2-a-registration-and-a-fresh-session-relaunch", func() { r.freshRelaunch(r.bulk[2]) })
		r.step("r3-2b-a-same-session-relaunch", func() { r.sameSessionRelaunch(r.bulk[3]) })
		r.step("f-a-claim-whose-turn-the-provider-refuses-fails", func() { r.claimFails(r.bulk[6]) })
	case "stale":
		r.step("s-a-restart-after-a-refused-done-and-its-redelivery", func() { r.restartAfterRefusedStop(r.bulk[1]) })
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
	if r.mode == "r4" {
		r.cfg.Linger = rhrR4Linger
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
	for i, token := range r.seededTokens() {
		r.panes[token] = newRHRPane(t, fmt.Sprintf("rhr%02d", i))
	}
	overlays := r.writeProfile(work, home, profile)

	rt := newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, home, profile)
	rt.daemonURL, rt.envoyURL, rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	rt.dispatchURL, rt.dispatchTokenFile = r.dispatch.base, r.cfg.DispatchTokenFile
	rt.overlays = func(token claim.Token) []string { return overlays[token] }
	r.rt = rt
	r.gate = newRHRGatedRuntime(rt)
	r.gate.hold(r.seededTokens()...)
	if r.mode == "" {
		r.gate.holdHashedTasks(r.taskPrefix(r.startedIssue()))
	}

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
	r.dispatch.acceptProofsAt(proxy.URL)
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
	for _, token := range r.seededTokens() {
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
	for _, token := range r.seededTokens() {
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
	mu      sync.Mutex
	gates   map[claim.Token]chan struct{}
	hashed  map[string]bool
	passed  map[claim.Token]bool
	waiting map[claim.Token]int
}

func newRHRGatedRuntime(rt *localRuntime) *rhrGatedRuntime {
	return &rhrGatedRuntime{localRuntime: rt, gates: map[claim.Token]chan struct{}{}, hashed: map[string]bool{},
		passed: map[claim.Token]bool{}, waiting: map[claim.Token]int{}}
}

func rhrHashedTask(token claim.Token, prefix string) bool {
	sum, ok := strings.CutPrefix(string(token), prefix)
	if !ok || len(sum) != 24 {
		return false
	}
	return strings.Trim(sum, "0123456789abcdef") == ""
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

func (g *rhrGatedRuntime) holdHashedTasks(prefix string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hashed[prefix] = true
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

func (g *rhrGatedRuntime) let(token claim.Token) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.passed[token] = true
	if gate, held := g.gates[token]; held {
		close(gate)
		delete(g.gates, token)
	}
}

func (g *rhrGatedRuntime) openHashedTasks(prefix string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.hashed, prefix)
	for token, gate := range g.gates {
		if rhrHashedTask(token, prefix) {
			close(gate)
			delete(g.gates, token)
		}
	}
}

func (g *rhrGatedRuntime) waitingAt(token claim.Token) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.waiting[token] > 0
}

func (g *rhrGatedRuntime) wait(ctx context.Context, token claim.Token) error {
	g.mu.Lock()
	gate, held := g.gates[token]
	if !held && !g.passed[token] {
		for prefix := range g.hashed {
			if rhrHashedTask(token, prefix) {
				gate, held = make(chan struct{}), true
				g.gates[token] = gate
				break
			}
		}
	}
	if held {
		g.waiting[token]++
	}
	g.mu.Unlock()
	if !held {
		return nil
	}
	defer func() {
		g.mu.Lock()
		if g.waiting[token]--; g.waiting[token] <= 0 {
			delete(g.waiting, token)
		}
		g.mu.Unlock()
	}()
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
		if c.Issue == issue && c.Session != "" && c.Role != claim.RoleController && r.inLiveState(c) {
			out = append(out, rhrPair{string(c.Role), c.Session})
		}
	}
	return rhrSort(out)
}

func (r *rhrRun) listedClaim(token claim.Token) (api.OperatorClaim, bool) {
	claims := r.d.claims()
	if i := slices.IndexFunc(claims, func(c api.OperatorClaim) bool { return c.Token == token }); i >= 0 {
		return claims[i], true
	}
	return api.OperatorClaim{}, false
}

func (r *rhrRun) inLiveState(c api.OperatorClaim) bool {
	return !claimHeldIn(c, supervise.StateFailed, nil) && !r.over(c.Token)
}

func (r *rhrRun) over(token claim.Token) bool {
	ctx, cancel := context.WithTimeout(context.Background(), rhrReadBound)
	defer cancel()
	var over bool
	if err := r.st.Pool().QueryRow(ctx, `select over from claims where token = $1`, string(token)).Scan(&over); err != nil {
		r.t.Fatalf("read the over mark of %s: %v", token, err)
	}
	return over
}

const rhrReadBound = 10 * time.Second

const rhrMalformedAnswer = -1

func (r *rhrRun) holders(issue string) (int, []rhrPair, string) {
	return r.readHolders(context.Background(), "/api/v2/issues/"+issue+"/role-holder-session-set")
}

func (r *rhrRun) fold(ctx context.Context, issue string) (int, []rhrPair, string) {
	return r.readHolders(ctx, "/api/v1/issues/"+issue+"/role-holders")
}

func (r *rhrRun) readHolders(ctx context.Context, path string) (int, []rhrPair, string) {
	status, read, body := r.readSet(ctx, path)
	if status != http.StatusOK {
		return status, nil, body
	}
	out := []rhrPair{}
	for _, h := range read {
		out = append(out, rhrPair{h.Role, h.Session})
	}
	return http.StatusOK, rhrSort(out), body
}

func (r *rhrRun) readSet(ctx context.Context, path string) (int, []rhrHolder, string) {
	ctx, cancel := context.WithTimeout(ctx, rhrReadBound)
	defer cancel()
	status, body := rhrGet(ctx, r.dispatch.client, r.dispatch.base+path, r.dispatch.token)
	if status != http.StatusOK {
		return status, nil, body
	}
	read, err := rhrDecodeHolders(body)
	if err != nil {
		return rhrMalformedAnswer, nil, fmt.Sprintf("%v: %s", err, body)
	}
	return http.StatusOK, read, body
}

func rhrDecodeHolders(body string) ([]rhrHolder, error) {
	var read struct {
		Holders *[]rhrHolder `json:"holders"`
	}
	if err := json.Unmarshal([]byte(body), &read); err != nil {
		return nil, fmt.Errorf("the answer is no JSON object: %w", err)
	}
	if read.Holders == nil {
		return nil, fmt.Errorf("the answer has no holders list")
	}
	return *read.Holders, nil
}

func rhrGet(ctx context.Context, client *http.Client, url, bearer string) (int, string) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err.Error()
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	response, err := client.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, err.Error()
	}
	return response.StatusCode, strings.TrimSpace(string(body))
}

type rhrHolder struct {
	Role       string    `json:"role"`
	Session    string    `json:"session"`
	Claim      string    `json:"claim"`
	WorksStep  bool      `json:"works_step"`
	RecordedAt time.Time `json:"recorded_at"`
}

func (r *rhrRun) wholeSet(ctx context.Context, issue string) (int, []rhrHolder) {
	status, read, _ := r.readSet(ctx, "/api/v2/issues/"+issue+"/role-holder-session-set")
	return status, read
}

func (r *rhrRun) storedHolders(ctx context.Context, issue string) ([]rhrHolder, error) {
	ctx, cancel := context.WithTimeout(ctx, rhrReadBound)
	defer cancel()
	var held []record.RoleHolder
	err := store.TransactWith(ctx, r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		held, err = r.records.RoleHolders(ctx, tx, issue)
		return err
	})
	out := make([]rhrHolder, 0, len(held))
	for _, h := range held {
		out = append(out, rhrHolder{Role: string(h.Role), Session: h.Session, Claim: string(h.Claim), WorksStep: h.WorksStep})
	}
	return out, err
}

func rhrSteps(holders []rhrHolder) []string {
	out := make([]string, 0, len(holders))
	for _, h := range holders {
		out = append(out, fmt.Sprintf("%s=%s claim %s works_step %t", h.Role, h.Session, h.Claim, h.WorksStep))
	}
	slices.Sort(out)
	return out
}

func rhrFoldWins(a, b rhrHolder) bool {
	if a.WorksStep != b.WorksStep {
		return a.WorksStep
	}
	if !a.RecordedAt.Equal(b.RecordedAt) {
		return a.RecordedAt.After(b.RecordedAt)
	}
	return a.Session > b.Session
}

func rhrFold(whole []rhrHolder) []rhrPair {
	best := map[string]rhrHolder{}
	for _, h := range whole {
		if b, named := best[h.Role]; !named || rhrFoldWins(h, b) {
			best[h.Role] = h
		}
	}
	out := []rhrPair{}
	for _, h := range best {
		out = append(out, rhrPair{h.Role, h.Session})
	}
	return rhrSort(out)
}

func (r *rhrRun) listed(issue string) []rhrPair {
	status, got, body := r.holders(issue)
	r.check(status == http.StatusOK, "%s: Dispatch answered %d (%s) to the read of the issue's set", issue, status, body)
	return got
}

func (r *rhrRun) converge(issue string, within time.Duration) time.Duration {
	start := time.Now()
	var got, want []rhrPair
	var status int
	var body string
	if rhrHoldsBy(within, 250*time.Millisecond, func() bool {
		want = r.live(issue)
		status, got, body = r.holders(issue)
		return status == http.StatusOK && slices.Equal(got, want)
	}) {
		r.note("%s: Dispatch lists %v = the daemon's live set, after %s; GET body %s", issue, got, time.Since(start).Round(time.Millisecond), body)
		r.foldsTheSet(issue)
		return time.Since(start)
	}
	r.check(false, "%s: after %s Dispatch answers %d %v (%s), the daemon's live set is %v", issue, within, status, got, body, want)
	return time.Since(start)
}

const rhrFoldBound = 5 * time.Second

func (r *rhrRun) foldsTheSet(issue string) {
	var status int
	var folded, want []rhrPair
	var published, second, stored []string
	var body string
	var storedErr error
	readings := 0
	ctx, cancel := context.WithTimeout(context.Background(), rhrFoldBound)
	defer cancel()
	ok := rhrHoldsBy(rhrFoldBound, 100*time.Millisecond, func() bool {
		before, whole := r.wholeSet(ctx, issue)
		foldStatus, foldPairs, foldBody := r.fold(ctx, issue)
		after, again := r.wholeSet(ctx, issue)
		held, err := r.storedHolders(ctx, issue)
		if ctx.Err() != nil {
			return false
		}
		readings++
		status, folded, body, storedErr = foldStatus, foldPairs, foldBody, err
		published, second, stored = rhrSteps(whole), rhrSteps(again), rhrSteps(held)
		want = rhrFold(whole)
		return storedErr == nil && before == http.StatusOK && after == http.StatusOK && status == http.StatusOK &&
			rhrSameRead(whole, again) && slices.Equal(published, stored) && slices.Equal(folded, want)
	})
	r.check(ok, "%s: within %s, in the last of %d complete readings, the fold of the published set answers %d %v (%s), want %v: for each role the holder the published works_step names, else the one recorded last, else the greater session; the published holders %v, read again after the fold %v, the daemon's own %v (store read error %v)",
		issue, rhrFoldBound, readings, status, folded, body, want, published, second, stored, storedErr)
}

func rhrSameRead(a, b []rhrHolder) bool {
	return slices.EqualFunc(a, b, func(x, y rhrHolder) bool {
		return x.Role == y.Role && x.Session == y.Session && x.Claim == y.Claim && x.WorksStep == y.WorksStep && x.RecordedAt.Equal(y.RecordedAt)
	})
}

func rhrHoldsBy(bound, poll time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(bound)
	return testwait.Holds(bound, poll, func() bool { return condition() && !time.Now().After(deadline) })
}

func (r *rhrRun) await(what string, within time.Duration, want func() bool) {
	r.t.Helper()
	if !rhrHoldsBy(within, 50*time.Millisecond, want) {
		r.t.Fatalf("timed out after %s waiting for %s", within, what)
	}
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

func (r *rhrRun) settled(token claim.Token) {
	r.t.Helper()
	r.await(string(token)+" idle, or ready with no task", 2*time.Minute, func() bool {
		c := r.claim(token)
		stored := func() supervise.ClaimState { return storedClaimState(r.t, r.st.Pool(), token) }
		return claimHeldIn(c, supervise.StateIdle, stored) || (claimHeldIn(c, supervise.StateReady, stored) && c.Pending == nil)
	})
}

func (r *rhrRun) idleUp(issue string) api.OperatorClaim {
	r.t.Helper()
	held := r.up(claim.RolePlanner, issue)
	r.settled(held.Token)
	r.converge(issue, 60*time.Second)
	return held
}

func (r *rhrRun) waitState(token claim.Token, states ...supervise.ClaimState) supervise.ClaimState {
	r.t.Helper()
	var held supervise.ClaimState
	r.await(fmt.Sprintf("%s in %v", token, states), 2*time.Minute, func() bool {
		served := r.claim(token)
		stored := func() supervise.ClaimState { return storedClaimState(r.t, r.st.Pool(), token) }
		i := slices.IndexFunc(states, func(state supervise.ClaimState) bool { return claimHeldIn(served, state, stored) })
		if i < 0 {
			return false
		}
		held = states[i]
		return true
	})
	return held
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
	r.transact("read the stored state of "+string(token), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select state, session from claims where token = $1`, string(token)).Scan(&state, &session)
	})
	return state, session
}

func (r *rhrRun) transact(what string, do func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), rhrReadBound)
	defer cancel()
	if err := store.Transact(ctx, r.st.Pool(), do); err != nil {
		r.t.Fatalf("%s within %s: %v", what, rhrReadBound, err)
	}
}

func (r *rhrRun) exec(statement string, args ...any) {
	r.t.Helper()
	r.transact(fmt.Sprintf("exec %q", statement), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	})
}

func (r *rhrRun) count(statement string, args ...any) int {
	r.t.Helper()
	var n int
	r.transact(fmt.Sprintf("count %q", statement), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, statement, args...).Scan(&n)
	})
	return n
}

const rhrRefusedPublication = "acceptance: the store refuses this role_holders_publish row"

func (r *rhrRun) refuseRolePublications() {
	r.exec(`create or replace function acc_refuse_role_holders() returns trigger language plpgsql as $$
		begin raise exception '` + rhrRefusedPublication + `'; end $$`)
	r.exec(`create trigger acc_refuse_role_holders before insert on outbox for each row
		when (new.kind = 'role_holders_publish') execute function acc_refuse_role_holders()`)
	r.note("the daemon's store now refuses every role_holders_publish insert (trigger acc_refuse_role_holders)")
}

func (r *rhrRun) allowRolePublications() {
	r.exec(`drop trigger if exists acc_refuse_role_holders on outbox`)
	r.note("the trigger is dropped: the store takes role_holders_publish rows again")
}

type rhrAccess struct {
	at                          time.Time
	method, route, path, caller string
	status                      int
}

func (r *rhrRun) accessLog(since time.Time) []rhrAccess {
	return rhrAccessLines(r.dispatch.output.String(), since)
}

func rhrAccessLines(output string, since time.Time) []rhrAccess {
	var out []rhrAccess
lines:
	for _, line := range dispatchlog.ServerLines(output) {
		if line.Level != "INFO" || line.Message != "dispatch: request" {
			continue
		}
		fields := map[string]string{}
		for _, name := range []string{"time", "method", "route", "path", "caller_kind", "caller", "status"} {
			value, ok := line.Field(name)
			if !ok || value == "" && name != "caller" {
				continue lines
			}
			fields[name] = value
		}
		at, err := time.Parse(time.RFC3339Nano, fields["time"])
		if err != nil || at.Before(since) {
			continue
		}
		status, err := strconv.ParseUint(fields["status"], 10, 16)
		if err != nil {
			continue
		}
		out = append(out, rhrAccess{at: at, method: fields["method"], route: fields["route"], path: fields["path"], caller: fields["caller"], status: int(status)})
	}
	return out
}

func TestTheRoleHolderProofReadsTheHeadsRequestLine(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		fixture          string
		at               time.Time
		status, message  string
		badStatus, other string
		breaks           [][2]string
	}{
		{"text.stderr", time.Date(2026, 12, 18, 17, 50, 21, 603000000, time.UTC),
			`status=200`, `msg="dispatch: request"`, `status=notastatus`, `msg="dispatch: requested"`,
			[][2]string{
				{`level=INFO`, `level=WARN`},
				{` route=`, ` other_route=`},
				{` caller=`, ` other_caller=`},
				{` method=`, ` other_method=`},
				{` path=`, ` other_path=`},
				{` caller_kind=`, ` other_kind=`},
			}},
		{"slog-json.stderr", time.Date(2026, 12, 18, 17, 50, 21, 603000000, time.UTC),
			`"status":200`, `"msg":"dispatch: request"`, `"status":"not a status"`, `"msg":"dispatch: requested"`,
			[][2]string{
				{`"level":"INFO"`, `"level":"WARN"`},
				{`"route":"/api/v1/whoami"`, `"other_route":"/api/v1/whoami"`},
				{`"caller":""`, `"other_caller":""`},
				{`"method":"GET"`, `"other_method":"GET"`},
				{`"path":"/api/v1/whoami"`, `"other_path":"/api/v1/whoami"`},
				{`"caller_kind":"shared-token"`, `"other_kind":"shared-token"`},
			}},
		{"json.stderr", time.Date(2026, 12, 18, 23, 34, 38, 894189908, time.UTC),
			`"status":200`, `"message":"dispatch: request"`, `"status":"not a status"`, `"message":"dispatch: requested"`,
			[][2]string{
				{`"severity":"INFO"`, `"severity":"WARNING"`},
				{`"route":"/api/v1/whoami"`, `"other_route":"/api/v1/whoami"`},
				{`"caller":""`, `"other_caller":""`},
				{`"method":"GET"`, `"other_method":"GET"`},
				{`"path":"/api/v1/whoami"`, `"other_path":"/api/v1/whoami"`},
				{`"caller_kind":"shared-token"`, `"other_kind":"shared-token"`},
			}},
	} {
		t.Run(form.fixture, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(filepath.Join("testdata", "scratch-dispatch-lines", form.fixture))
			if err != nil {
				t.Fatal(err)
			}
			want := rhrAccess{at: form.at, method: http.MethodGet, route: "/api/v1/whoami", path: "/api/v1/whoami", caller: "", status: http.StatusOK}
			got := rhrAccessLines(string(raw), form.at.Add(-time.Second))
			if len(got) != 1 || !got[0].at.Equal(want.at) || got[0].method != want.method || got[0].route != want.route ||
				got[0].path != want.path || got[0].caller != want.caller || got[0].status != want.status {
				t.Errorf("read %+v from the captured lines, want the one request line %+v:\n%s", got, want, raw)
			}
			if later := rhrAccessLines(string(raw), form.at.Add(time.Nanosecond)); len(later) != 0 {
				t.Errorf("a read since just after the request line read %+v, want none", later)
			}
			changes := append([][2]string{{form.status, form.badStatus}, {form.message, form.other}}, form.breaks...)
			for _, change := range changes {
				broken := strings.ReplaceAll(string(raw), change[0], change[1])
				if broken == string(raw) {
					t.Fatalf("the captured lines hold no %s", change[0])
				}
				if got := rhrAccessLines(broken, form.at.Add(-time.Second)); len(got) != 0 {
					t.Errorf("read access lines %+v from malformed or unrelated output (%s -> %s): %s", got, change[0], change[1], broken)
				}
			}
		})
	}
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
	launched := rhrHoldsBy(within, 100*time.Millisecond, func() bool {
		found := false
		for _, spec := range r.rt.LaunchesOf(token) {
			if spec.Generation >= generation {
				newest, found = spec.Generation, true
			}
		}
		return found
	})
	return newest, launched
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
	dropped := rhrHoldsBy(within, 100*time.Millisecond, func() bool {
		want := r.live(issue)
		status, got, _ := r.holders(issue)
		return status == http.StatusOK && !rhrNames(got, session) && slices.Equal(got, want)
	})
	return time.Since(start), dropped
}

func (r *rhrRun) kept(issue, session string, dwell time.Duration, after string) {
	r.t.Helper()
	var status int
	var got []rhrPair
	var body string
	dropped := testwait.Holds(dwell, 250*time.Millisecond, func() bool {
		status, got, body = r.holders(issue)
		return status != http.StatusOK || !rhrNames(got, session)
	})
	if dropped {
		r.check(false, "%s: %s, Dispatch lists %v (%d %s), want the kept session %s still listed: a queued claim holds its role",
			issue, after, got, status, body, session)
		return
	}
	r.note("%s: %s, Dispatch named the kept session %s at every read for %s", issue, after, session, dwell)
}

func (r *rhrRun) refusedDone(d rhrDone, mark int, within time.Duration) {
	r.t.Helper()
	var refused *loggedRecord
	seen := rhrHoldsBy(within, 100*time.Millisecond, func() bool {
		refused = r.daemon.firstAfter(mark, func(l loggedRecord) bool {
			return d.names(l) && strings.Contains(fmt.Sprint(l.Attrs["error"]), rhrRefusedPublication)
		})
		return refused != nil
	})
	r.check(seen, "%s: within %s of its delivery no attempt to apply the done %s failed on the store's refusal", d.issue, within, d.id)
	if seen {
		r.note("%s: the intake's attempt to apply %s failed on the refusal: %s (error %v)", d.issue, d.id, refused.Message, refused.Attrs["error"])
	}
}

func (r *rhrRun) unreadDone(d rhrDone, mark int, within time.Duration) {
	r.t.Helper()
	var unread *loggedRecord
	seen := rhrHoldsBy(within, 100*time.Millisecond, func() bool {
		unread = r.daemon.firstAfter(mark, func(l loggedRecord) bool {
			return d.names(l) && strings.Contains(fmt.Sprint(l.Attrs["error"]), "call Dispatch GET")
		})
		return unread != nil
	})
	r.check(seen, "%s: within %s of its delivery no attempt to settle the done %s against the stopped Dispatch failed", d.issue, within, d.id)
	if seen {
		r.note("%s: the intake's attempt to settle %s failed on the stopped Dispatch: %s (error %v)", d.issue, d.id, unread.Message, unread.Attrs["error"])
	}
}

type rhrDone struct {
	issue, subject, id, payload string
	event                       int64
}

func (d rhrDone) names(l loggedRecord) bool {
	if l.Attrs["event_id"] == d.id {
		return true
	}
	event, ok := l.Attrs["event"].(float64)
	return ok && int64(event) == d.event
}

func (r *rhrRun) personDone(issue, session string) rhrDone {
	r.t.Helper()
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, http.StatusOK, nil)
	type logged struct {
		ID   int64  `json:"id"`
		Seq  int64  `json:"seq"`
		Type string `json:"type"`
	}
	const page = 200
	var closed logged
	for after := int64(0); ; {
		var events []logged
		r.dispatch.agentGet(fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=%d", issue, after, page), &events)
		for _, e := range events {
			after = e.Seq
			if e.Type == "issue.closed" {
				closed = e
			}
		}
		if len(events) < page {
			break
		}
	}
	if closed.ID == 0 {
		r.t.Fatalf("%s: Dispatch's log holds no issue.closed event after the person's done", issue)
	}
	var stored []json.RawMessage
	r.dispatch.agentGet(fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", issue, closed.ID), &stored)
	if len(stored) != 1 {
		r.t.Fatalf("%s: Dispatch answered %d events for id %d, want its one issue.closed", issue, len(stored), closed.ID)
	}
	_, got, body := r.holders(issue)
	r.note("%s: the person wrote done on Dispatch (event %d, seq %d); before the daemon is told, Dispatch lists %v (%s)", issue, closed.ID, closed.Seq, got, body)
	r.check(rhrNames(got, session), "%s: once done is written on Dispatch and before the daemon is told, Dispatch lists %v (%s), want %s still listed: a drop then would be Dispatch's own and prove nothing of the daemon's publication",
		issue, got, body, session)
	return rhrDone{issue: issue, subject: "notifications.dispatch.issue." + issue + "." + closed.Type,
		id: intake.DispatchEventID(closed.ID), event: closed.ID, payload: string(stored[0])}
}

func (r *rhrRun) deliver(d rhrDone) {
	r.t.Helper()
	r.publishEnvelope(d.subject, "dispatch", d.id, d.payload)
	r.note("%s: its done is delivered to the daemon's intake as %s (%s)", d.issue, d.id, d.subject)
}

func (r *rhrRun) applied(d rhrDone) bool {
	return r.count(`select count(*) from processed_events where source = 'dispatch' and event_id = $1`, d.id) > 0
}

func (r *rhrRun) doneApplied(d rhrDone, token claim.Token, within time.Duration) {
	r.t.Helper()
	start := time.Now()
	ok := r.holdsWithin(within, func() bool { return r.applied(d) && r.over(token) })
	applied, over := r.applied(d), r.over(token)
	r.note("%s: %s after its done was delivered the daemon has applied it: %t; %s is over: %t", d.issue, time.Since(start).Round(time.Millisecond), applied, token, over)
	r.check(ok, "%s: %s after its done was delivered, applied %t and %s over %t, want both", d.issue, within, applied, token, over)
}

func (r *rhrRun) rowLease(issue string) string {
	var out string
	r.transact("read the role_holders_publish row of "+issue, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select coalesce(extract(epoch from lease_until - clock_timestamp())::text, 'none'),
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
	})
	if out == "" {
		return "no row"
	}
	return out
}

func (r *rhrRun) oldKindRow() {
	var posted []rhrAccess
	ran := rhrHoldsBy(90*time.Second, 250*time.Millisecond, func() bool {
		posted = nil
		for _, l := range r.accessLog(time.Time{}) {
			if l.method == "POST" && l.path == "/api/v2/issues/"+r.bulk[1]+"/notice-comments" && strings.HasPrefix(l.caller, "legion-daemon:") {
				posted = append(posted, l)
			}
		}
		return len(posted) > 0 && r.count(`select count(*) from outbox where kind = 'dispatch_message' and issue = $1`, r.bulk[1]) == 0
	})
	left := r.count(`select count(*) from outbox where kind = 'dispatch_message' and issue = $1`, r.bulk[1])
	r.check(ran, "the dispatch_message row of %s did not run: %d Dispatch posts by the daemon, %d rows left", r.bulk[1], len(posted), left)
	for _, l := range posted {
		r.note("Dispatch logged %s %s by %s: %d at %s; dispatch_message rows of %s left: %d", l.method, l.path, l.caller, l.status, l.at.Format(time.RFC3339Nano), r.bulk[1], left)
	}
}

func (r *rhrRun) try() {
	tester := r.up(claim.RoleTester, r.t1)
	implementer := r.up(claim.RoleImplementer, r.t1)
	r.converge(r.t1, 90*time.Second)
	_, got, body := r.holders(r.t1)
	r.check(rhrNames(got, tester.Session) && rhrNames(got, implementer.Session),
		"%s lists %v after its two claims readied, want the session of each: %s", r.t1, got, body)
	r.note("curl-equivalent: GET %s/api/v2/issues/%s/role-holder-session-set -> %s", r.dispatch.base, r.t1, body)
	_, _, folded := r.fold(context.Background(), r.t1)
	r.note("   its fold: GET %s/api/v1/issues/%s/role-holders -> %s", r.dispatch.base, r.t1, folded)
}

func (r *rhrRun) endByStop() {
	token := r.token(r.t1, claim.RoleTester)
	r.settled(token)
	session := r.claim(token).Session
	r.operator(token, "stop")
	state := r.waitState(token, supervise.StateQueued, supervise.StateFailed)
	r.note("the tester's claim is now %s", state)
	r.converge(r.t1, 90*time.Second)
	if state == supervise.StateFailed {
		r.check(!rhrNames(r.listed(r.t1), session), "the failed tester's session %s is still listed on %s", session, r.t1)
		return
	}
	r.kept(r.t1, session, 5*time.Second, "after the tester's stop")
}

func (r *rhrRun) startedIssue() string {
	return r.bulk[len(r.bulk)-1]
}

func (r *rhrRun) taskPrefix(issue string) string {
	token, err := claim.AgentToken(r.project, issue, claim.Agent("task-0"))
	if err != nil {
		r.t.Fatalf("the token of a task claim on %s: %v", issue, err)
	}
	return strings.TrimSuffix(string(token), "0")
}

func (r *rhrRun) daemonStartedRole() {
	issue := r.startedIssue()
	prefix := r.taskPrefix(issue)
	var held api.OperatorClaim
	r.await("the task roster's start of a task claim on "+issue+", held at the runtime since the proof began", 3*time.Minute, func() bool {
		for _, c := range r.d.claims() {
			if rhrHashedTask(c.Token, prefix) && r.gate.waitingAt(c.Token) {
				held = c
				return true
			}
		}
		return false
	})
	r.note("the daemon started %s of %s by itself, the proof seeded no claim of that token; its start is held at the runtime: %s, session %q",
		held.Token, issue, held.State, held.Session)
	r.check(held.Session == "", "%s: the held task claim %s holds session %q before its start was let go", issue, held.Token, held.Session)
	r.recordIssueWrites(issue, held.Token)
	r.await("no role-holder publication of "+issue+" left in the outbox", 2*time.Minute, func() bool {
		return r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, issue) == 0
	})
	r.converge(issue, 60*time.Second)
	_, before, body := r.holders(issue)
	r.note("%s before the start is let go: no publication of it is queued, and Dispatch lists %v (%s)", issue, before, body)
	r.check(len(before) == 1 && before[0].Role == string(held.Role),
		"%s: before the task claim's start is let go Dispatch lists %v, want the one session of the issue's seeded %s", issue, before, held.Role)
	panes := r.reReadies(issue)
	opened := time.Now()
	r.gate.let(held.Token)
	r.awaitReady(held.Token)
	started := r.claim(held.Token)
	want := rhrSort(append(slices.Clone(before), rhrPair{string(started.Role), started.Session}))
	r.converge(issue, 90*time.Second)
	whole := r.listed(issue)
	r.quietIssueWrites(held.Token, 3*time.Second, 30*time.Second)
	r.check(slices.Equal(whole, want),
		"%s: after the task claim it started readied, Dispatch lists %v, want %v: the set before its start and its session %s beside the other session of its role", issue, whole, want, started.Session)
	events := r.issueWrites()
	queued, window, later := rhrReadyQueued(events, held.Token)
	again := r.reReadies(issue)
	r.note("%s: from the claim's last move before its ready to its ready: %v; moves of other claims of the issue from then until %s passed with no write of another claim of the issue: %v; re-readies by the issue's seeded panes before the start was let go %v, after that %v",
		issue, window, 3*time.Second, later, panes, again)
	r.check(queued && len(later) == 0 && maps.Equal(panes, again),
		"%s: the role_holders_publish queue of the issue is not the ready of %s: between its last move before the ready and the ready the store saw %v, which needs a queue after every write of another claim of the issue in it; other claims of the issue moved %v from then until the writes stopped, and the issue's seeded panes re-readied %v, then %v",
		issue, held.Token, window, later, panes, again)
	r.exec(`drop trigger if exists acc_rhr_1d_queue on outbox`)
	r.exec(`drop trigger if exists acc_rhr_1d_claim on claims`)
	r.exec(`drop trigger if exists acc_rhr_1d_write on claims`)
	var puts []string
	for _, l := range rhrRolePuts(r.accessLog(opened)) {
		if put, _ := rhrRolePutIssue(l.path); put == issue {
			puts = append(puts, fmt.Sprintf("+%s %d", l.at.Sub(opened).Round(time.Millisecond), l.status))
		}
	}
	r.note("%s: role-holder PUTs of the issue since its start was let go: %s", issue, strings.Join(puts, "; "))
}

func rhrNoTaskDecision(l loggedRecord, issue string, launch uint64) bool {
	return l.Message == workflow.ReadyNoTaskLine && l.Attrs["issue"] == issue && l.Attrs["launch"] == float64(launch) &&
		l.Attrs["role"] == string(claim.RolePlanner) && l.Attrs["reason"] == workflow.ReadyNoTaskTaskSynchronized
}

type rhrWrite struct {
	what, token, state, session string
}

func (w rhrWrite) String() string {
	if w.what == "queue" {
		return "queue"
	}
	return fmt.Sprintf("%s %s %s %q", w.what, w.token, w.state, w.session)
}

func (r *rhrRun) recordIssueWrites(issue string, held claim.Token) {
	r.exec(`create table if not exists acc_rhr_1d_events (seq bigserial primary key, what text not null,
		token text not null default '', state text not null default '', session text not null default '')`)
	r.exec(fmt.Sprintf(`create or replace function acc_rhr_1d_queue() returns trigger language plpgsql as $$
		begin
			if new.kind = 'role_holders_publish' and new.issue = '%s' then
				insert into acc_rhr_1d_events (what) values ('queue');
			end if;
			return new;
		end $$`, issue))
	r.exec(`create trigger acc_rhr_1d_queue before insert on outbox for each row execute function acc_rhr_1d_queue()`)
	r.exec(fmt.Sprintf(`create or replace function acc_rhr_1d_claim() returns trigger language plpgsql as $$
		declare
			moved boolean := true;
		begin
			if new.issue is distinct from '%s' then
				return new;
			end if;
			if tg_op = 'UPDATE' then
				moved := old.state is distinct from new.state or old.session is distinct from new.session or old.over is distinct from new.over;
			end if;
			if moved then
				insert into acc_rhr_1d_events (what, token, state, session)
					values ('claim', new.token::text, new.state::text, coalesce(new.session::text, ''));
			end if;
			return new;
		end $$`, issue))
	r.exec(`create trigger acc_rhr_1d_claim after insert or update on claims for each row execute function acc_rhr_1d_claim()`)
	r.exec(fmt.Sprintf(`create or replace function acc_rhr_1d_write() returns trigger language plpgsql as $$
		begin
			if new.issue = '%s' and new.token::text <> '%s' then
				insert into acc_rhr_1d_events (what, token, state, session)
					values ('write', new.token::text, new.state::text, coalesce(new.session::text, ''));
			end if;
			return new;
		end $$`, issue, held))
	r.exec(`create trigger acc_rhr_1d_write before insert on claims for each row execute function acc_rhr_1d_write()`)
	r.note("%s: the store now records each role_holders_publish queue of the issue, each claim write of it that moves a state, a session or an over mark, and each whole-row write of a claim of it other than %s, in order", issue, held)
}

func (r *rhrRun) quietIssueWrites(held claim.Token, quiet, within time.Duration) {
	r.t.Helper()
	last, since := -1, time.Now()
	r.await(fmt.Sprintf("%s with no write of a claim of the issue other than %s", quiet, held), within, func() bool {
		n := r.count(`select count(*) from acc_rhr_1d_events where what <> 'queue' and token <> $1`, string(held))
		if n != last {
			last, since = n, time.Now()
		}
		return time.Since(since) >= quiet
	})
}

const rhrReReady = "claims/ready after role"

func (r *rhrRun) reReadies(issue string) map[claim.Token]int {
	out := map[claim.Token]int{}
	for _, s := range r.seededIssues() {
		if s.key != issue {
			continue
		}
		for _, role := range s.roles {
			token := r.token(issue, role)
			out[token] = strings.Count(r.paneLogs(token), rhrReReady)
		}
	}
	return out
}

func (r *rhrRun) issueWrites() []rhrWrite {
	var out []rhrWrite
	r.transact("read the recorded queues and claim writes", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select what, token, state, session from acc_rhr_1d_events order by seq`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var w rhrWrite
			if err := rows.Scan(&w.what, &w.token, &w.state, &w.session); err != nil {
				return err
			}
			out = append(out, w)
		}
		return rows.Err()
	})
	return out
}

func rhrReadyQueued(events []rhrWrite, token claim.Token) (bool, []rhrWrite, []rhrWrite) {
	own := func(w rhrWrite) bool { return w.what == "claim" && w.token == string(token) }
	ready := slices.IndexFunc(events, func(w rhrWrite) bool {
		return own(w) && w.session != "" && (w.state == string(supervise.StateReady) || w.state == string(supervise.StateIdle))
	})
	if ready < 0 {
		return false, events, nil
	}
	from := ready - 1
	for from >= 0 && !own(events[from]) {
		from--
	}
	window := events[from+1 : ready+1]
	other := func(w rhrWrite) bool { return w.what != "queue" && !own(w) }
	last := -1
	for i, w := range window {
		if other(w) {
			last = i
		}
	}
	var later []rhrWrite
	for _, w := range events[from+1:] {
		if w.what == "claim" && !own(w) {
			later = append(later, w)
		}
	}
	return slices.ContainsFunc(window[last+1:], func(w rhrWrite) bool { return w.what == "queue" }), window, later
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
	mark := r.daemon.count()
	r.dispatch.stop()
	down := time.Now()
	r.note("Dispatch stopped at %s", down.UTC().Format(time.RFC3339Nano))
	r.gate.open(token)
	r.awaitReady(token)
	readyAt := time.Now()
	held := r.claim(token)
	r.note("the planner of %s is %s as session %s while Dispatch is down, %s after the stop", r.w, held.State, held.Session, readyAt.Sub(down).Round(time.Millisecond))
	var decided *loggedRecord
	ok := rhrHoldsBy(30*time.Second, 250*time.Millisecond, func() bool {
		decided = r.daemon.firstAfter(mark, func(l loggedRecord) bool { return rhrNoTaskDecision(l, r.w, held.Generation) })
		return decided != nil
	})
	r.check(ok, "%s: the daemon decided no step of the planner it readied within 30 s, with Dispatch down", r.w)
	if ok {
		r.note("with Dispatch down the daemon decided the planner's step by itself: %s (%v, %v)", decided.Message, decided.Attrs["role"], decided.Attrs["reason"])
	}
	tried := rhrHoldsBy(60*time.Second, 250*time.Millisecond, func() bool {
		return r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1 and attempts > 0`, r.w) > 0
	})
	r.check(tried, "%s: with Dispatch down, no role_holders_publish row of it was tried within 60 s", r.w)
	dropped := testwait.Holds(5*time.Second, 250*time.Millisecond, func() bool {
		return r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, r.w) == 0
	})
	r.check(!dropped, "%s: with Dispatch still down, the daemon holds no role_holders_publish row of it, so it owes Dispatch no publication", r.w)
	rows := r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, r.w)
	r.note("role_holders_publish rows of %s while Dispatch is down: %d", r.w, rows)
	r.dispatch.start()
	back := time.Now()
	r.note("Dispatch started again at %s, %s after its stop", back.UTC().Format(time.RFC3339Nano), back.Sub(down).Round(time.Millisecond))
	took := r.converge(r.w, 150*time.Second)
	r.note("the publication of %s landed %s after Dispatch was back", r.w, took.Round(time.Millisecond))
	r.check(rhrNames(r.listed(r.w), held.Session), "%s: after Dispatch was back it lists %v, not the session %s the planner readied in while Dispatch was down", r.w, r.listed(r.w), held.Session)
	for _, l := range rhrRolePuts(r.accessLog(back.Add(-time.Second))) {
		if strings.Contains(l.path, r.w) {
			r.note("   Dispatch logged PUT %s status %d at %s", l.path, l.status, l.at.Format(time.RFC3339Nano))
		}
	}
}

func (r *rhrRun) burst() {
	held := r.up(claim.RolePlanner, r.x)
	r.settled(held.Token)
	r.converge(r.x, 90*time.Second)
	pid := held.Locator.Label()
	r.operator(held.Token, "stop")
	r.waitState(held.Token, supervise.StateQueued)
	r.note("stopped; the process %s is gone: %v", pid, r.claim(held.Token).Locator == nil || r.claim(held.Token).Locator.Label() != pid)
	r.converge(r.x, 90*time.Second)
	before := r.newestGeneration(held.Token)
	mark := r.daemon.count()
	r.operator(held.Token, "retry")
	if _, ok := r.launchedFrom(held.Token, before+1, 2*time.Minute); !ok {
		r.t.Fatalf("the retry started no generation %d of %s's planner", before+1, r.x)
	}
	registered := r.registeredAfter(held.Token, mark, paneReady)
	r.note("the retried pane registered as session %v (the session before the stop: %s)", registered.Attrs["session"], held.Session)
	r.check(registered.Attrs["session"] == held.Session, "the retried planner of %s registered as %v, not the session it kept, %s", r.x, registered.Attrs["session"], held.Session)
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
	r.settled(y.Token)
	r.settled(z.Token)
	r.converge(r.y, 90*time.Second)
	r.converge(r.z, 90*time.Second)

	r.operator(y.Token, "stop")
	r.waitState(y.Token, supervise.StateQueued)
	r.kept(r.y, y.Session, 3*time.Second, "after Y's stop")
	yDone := r.personDone(r.y, y.Session)
	r.refuseRolePublications()
	yMark := r.daemon.count()
	r.deliver(yDone)
	yDelivered := time.Now()
	r.refusedDone(yDone, yMark, 60*time.Second)
	var yApplied, yOver bool
	var got []rhrPair
	testwait.Holds(3*time.Second, 250*time.Millisecond, func() bool {
		yApplied, yOver = r.applied(yDone), r.over(y.Token)
		got = r.listed(r.y)
		return yApplied || yOver || !rhrNames(got, y.Session)
	})
	for line := range strings.Lines(r.daemonLog()) {
		if strings.Contains(line, yDone.id) && strings.Contains(line, "level=WARN") {
			r.note("daemon log: %.300s", strings.TrimSpace(line))
		}
	}
	r.note("%s after Y's done was delivered with the store refusing the queue: applied %t; %s over %t; Dispatch lists %v; the daemon's live set is %v", time.Since(yDelivered).Round(time.Second), yApplied, y.Token, yOver, got, r.live(r.y))
	r.check(!yApplied && !yOver, "%s: the store refused the outbox insert of its done, yet the daemon applied it (%t) or marked %s over (%t): the change stands with no publication owed",
		r.y, yApplied, y.Token, yOver)
	r.check(rhrNames(got, y.Session), "%s: with its done refused, Dispatch lists %v, want the kept session %s", r.y, got, y.Session)
	oldToken := r.token(r.bulk[0], claim.RolePlanner)
	r.settled(oldToken)
	status, answer := r.operatorStatus(oldToken, "stop", nil)
	r.note("operator stop of %s: %d %.160s", oldToken, status, answer)
	var gaveUp bool
	settled := testwait.Holds(3*time.Second, 250*time.Millisecond, func() bool {
		yApplied, yOver = r.applied(yDone), r.over(y.Token)
		gaveUp = r.daemon.firstAfter(yMark, func(l loggedRecord) bool {
			return l.Message == "intake: a message was given up" && l.Attrs["event_id"] == yDone.id
		}) != nil
		return yApplied || yOver || gaveUp
	})
	r.check(!settled, "%s: while the store still refused the outbox insert of its done, the daemon applied it (%t), marked %s over (%t) or gave it up (%t)",
		r.y, yApplied, y.Token, yOver, gaveUp)
	r.allowRolePublications()

	r.operator(z.Token, "stop")
	r.waitState(z.Token, supervise.StateQueued)
	r.kept(r.z, z.Session, 3*time.Second, "after Z's stop")
	zDone := r.personDone(r.z, z.Session)
	r.dispatch.stop()
	zMark := r.daemon.count()
	r.deliver(zDone)
	zDelivered := time.Now()
	r.unreadDone(zDone, zMark, 60*time.Second)
	var zApplied, zOver bool
	testwait.Holds(3*time.Second, 250*time.Millisecond, func() bool {
		zApplied, zOver = r.applied(zDone), r.over(z.Token)
		return zApplied || zOver
	})
	r.note("with Dispatch down, %s after Z's done was delivered: applied %t; %s over %t", time.Since(zDelivered).Round(time.Second), zApplied, z.Token, zOver)
	r.check(!zApplied && !zOver, "%s: with Dispatch down the daemon applied its done (%t) or marked %s over (%t), though it cannot read the event back", r.z, zApplied, z.Token, zOver)

	r.d.stop()
	r.note("daemon stopped with %s's done refused once and %s's done unread; the real panes still run", r.y, r.z)
	r.exec(`update claims set updated_at = now() - interval '8 days' where token = $1`, string(oldToken))
	r.note("%s's claim now reads as last changed eight days ago (claims.updated_at)", r.bulk[0])
	r.dispatch.start()
	queuedBefore := r.count(`select count(*) from outbox where kind = 'role_holders_publish'`)
	booted := r.boot()
	r.note("daemon booted again at %s on the same port; %d role_holders_publish rows were in the outbox before the boot", booted.UTC().Format(time.RFC3339Nano), queuedBefore)
	r.doneApplied(yDone, y.Token, 150*time.Second)
	r.doneApplied(zDone, z.Token, 150*time.Second)
	r.converge(r.y, 150*time.Second)
	r.converge(r.z, 150*time.Second)
	gotY, gotZ := r.listed(r.y), r.listed(r.z)
	r.check(len(gotY) == 0 && len(gotZ) == 0 && len(r.live(r.y)) == 0 && len(r.live(r.z)) == 0,
		"after the restart Dispatch lists %v on %s and %v on %s (the daemon's live sets %v and %v), want [] for both: each is done, and its stopped claim over", gotY, r.y, gotZ, r.z, r.live(r.y), r.live(r.z))
	ys, _ := r.storedState(y.Token)
	r.note("after the restart the store holds %s for %s and Dispatch lists %v", ys, r.y, gotY)

	var puts []rhrAccess
	quiet := rhrHoldsBy(3*time.Minute, time.Second, func() bool {
		puts = rhrRolePuts(r.accessLog(booted))
		return len(puts) > 0 && time.Since(puts[len(puts)-1].at) > 10*time.Second
	})
	issues, statuses := map[string]int{}, map[int]int{}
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
	agree := rhrHoldsBy(within, 250*time.Millisecond, func() bool {
		apart = apart[:0]
		for _, key := range all {
			want := r.live(key)
			status, got, _ := r.holders(key)
			if status != http.StatusOK || !slices.Equal(got, want) {
				apart = append(apart, fmt.Sprintf("   after the restart %s: Dispatch %d %v, daemon %v", key, status, got, want))
			}
		}
		return len(apart) == 0
	})
	for _, line := range apart {
		r.note("%s", line)
	}
	r.check(agree, "%d issues disagree with the daemon %s after the restart's PUTs settled", len(apart), within)
	r.note("after the restart %d of %d issues agree with the daemon's live set, after %s (the eight-day probe %s left out)", len(all)-len(apart), len(all), time.Since(start).Round(time.Millisecond), r.bulk[0])
	_, gotOld, body := r.holders(r.bulk[0])
	r.note("after the boot's PUTs settled, %s: Dispatch lists %v (%s); the daemon's live set is %v", r.bulk[0], gotOld, body, r.live(r.bulk[0]))
}

func (r *rhrRun) refusedEndOwed(issue, action string) {
	c := r.idleUp(issue)
	session := c.Session
	ended := supervise.StateQueued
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
	served := r.claim(c.Token)
	r.note("with the row still held, operator %s answered %d in %s: %.300s; the store holds %s; the daemon's machine shows %s (inTurn %t); the pane's process %s",
		action, first.status, first.took.Round(time.Millisecond), first.body, stored, served.State, served.InTurn, r.processOf(c.Token))
	r.check(first.status == http.StatusInternalServerError && strings.Contains(first.body, "deadline exceeded"),
		"%s: the %s with the row held answered %d %.200s, want the 500 of a write that ran out its deadline, which is owed", issue, action, first.status, first.body)
	r.check(stored != string(ended), "%s: with the row held the store already holds %s, so no write of the %s was owed", issue, stored, action)
	r.check(claimHeldIn(served, ended, nil), "%s: after the %s's write was owed the daemon's machine shows %s (inTurn %t), want %s: memory that holds the row's state is a refusal, which no decision writes again",
		issue, action, served.State, served.InTurn, api.ClaimWordOf(ended))
	close(release)
	if err := testwait.Receive(r.t, "the row lock's transaction to end", done); err != nil {
		r.t.Fatalf("the row lock's transaction: %v", err)
	}
	released := time.Now()
	r.note("the lock is released; no request is made from here on")
	if !r.holdsWithin(30*time.Second, func() bool { s, _ := r.storedState(c.Token); return s == string(ended) }) {
		s, _ := r.storedState(c.Token)
		r.check(false, "%s: 30 s after the row was released, with no new request, the store holds %s, want %s: the owed write was not made", issue, s, ended)
	}
	stored, _ = r.storedState(c.Token)
	served = r.claim(c.Token)
	r.note("%s after the lock was released, with no new request: the store holds %s; the daemon's machine shows %s (inTurn %t)",
		time.Since(released).Round(time.Millisecond), stored, served.State, served.InTurn)
	r.kept(issue, session, 5*time.Second, "after the owed "+action+" write landed")
	d := r.personDone(issue, session)
	r.deliver(d)
	r.doneApplied(d, c.Token, 60*time.Second)
	took, ok := r.gone(issue, session, rhrDoneBound)
	_, after, gb := r.holders(issue)
	r.note("after the done was applied, within %s Dispatch lists %v (%s); the daemon's live set is %v",
		took.Round(time.Millisecond), after, gb, r.live(issue))
	r.check(ok, "%s: %s after its done was applied, Dispatch still lists the session %s of its over claim", issue, rhrDoneBound, session)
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
	return rhrHoldsBy(within, 200*time.Millisecond, want)
}

func (r *rhrRun) stopKept(issue string, c api.OperatorClaim) {
	r.t.Helper()
	status, body := r.operatorStatus(c.Token, "stop", nil)
	r.note("operator stop: %d %.160s", status, body)
	r.waitState(c.Token, supervise.StateQueued)
	_, session := r.storedState(c.Token)
	r.check(session == c.Session, "%s: after the stop the store holds session %q, want the kept session %s", issue, session, c.Session)
	r.kept(issue, c.Session, 3*time.Second, "after the stop")
}

func (r *rhrRun) stopBeforePut(issue string) {
	c := r.idleUp(issue)
	r.stopKept(issue, c)
	d := r.personDone(issue, c.Session)
	hold := make(chan struct{})
	r.setFault(&rhrFault{name: "hold", hold: hold})
	start := time.Now()
	r.deliver(d)
	r.doneApplied(d, c.Token, 60*time.Second)
	inFlight := r.holdsWithin(rhrDoneBound, func() bool { return len(r.putsOf(issue, start)) > 0 })
	r.note("%s after the done was delivered: %s; PUTs that reached the proxy since: %d (held, never forwarded); Dispatch lists %v; the pane's process %s",
		time.Since(start).Round(time.Millisecond), r.rowLease(issue), len(r.putsOf(issue, start)), r.listed(issue), r.processOf(c.Token))
	r.check(inFlight, "%s: no role-holder PUT of the done reached the proxy within %s, so the daemon would stop with nothing in flight", issue, rhrDoneBound)
	r.d.stop()
	r.note("the daemon stopped with the PUT in flight; then: %s; Dispatch lists %v", r.rowLease(issue), r.listed(issue))
	r.setFault(nil)
	close(hold)
	booted := r.boot()
	took, ok := r.gone(issue, c.Session, 90*time.Second)
	r.note("booted again; %s after the boot Dispatch lists %v", took.Round(time.Millisecond), r.listed(issue))
	r.notePuts(issue, booted, "PUTs after the boot")
	r.check(ok, "%s: 90 s after the restart Dispatch still lists the session %s of the over claim", issue, c.Session)
}

func (r *rhrRun) refusedQueue(issue string) {
	c := r.idleUp(issue)
	r.stopKept(issue, c)
	d := r.personDone(issue, c.Session)
	before := r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, issue)
	r.refuseRolePublications()
	mark := r.daemon.count()
	r.deliver(d)
	r.refusedDone(d, mark, 60*time.Second)
	applied, over := r.applied(d), r.over(c.Token)
	rows := r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, issue)
	var status string
	r.transact("read the stored status of "+issue, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select status from issues where key = $1`, issue).Scan(&status)
	})
	listed := r.listed(issue)
	r.note("once the store refused the done's outbox insert: applied %t; the store holds the issue %s and the claim over %t; role_holders_publish rows of the issue %d (before %d); Dispatch lists %v",
		applied, status, over, rows, before, listed)
	for line := range strings.Lines(r.daemonLog()) {
		if strings.Contains(line, d.id) && strings.Contains(line, "level=WARN") {
			r.note("   daemon log: %.300s", strings.TrimSpace(line))
		}
	}
	r.check(!applied && !over && status != "done", "%s: the store took the done (applied %t, status %s, claim over %t) though it refused its outbox row", issue, applied, status, over)
	r.check(rhrNames(listed, c.Session), "%s: with the done refused, Dispatch lists %v, want the kept session %s", issue, listed, c.Session)
	r.allowRolePublications()
	r.doneApplied(d, c.Token, 90*time.Second)
	took, ok := r.gone(issue, c.Session, rhrDoneBound)
	r.note("with the insert allowed, the redelivered done is applied; Dispatch drops the session in %s (%v)", took.Round(time.Millisecond), ok)
	r.check(ok, "%s: %s after the redelivered done was applied Dispatch still lists %s", issue, rhrDoneBound, c.Session)
}

func (r *rhrRun) deletedRowBoot(issue string) {
	c := r.idleUp(issue)
	r.stopKept(issue, c)
	d := r.personDone(issue, c.Session)
	refusal := &rhrFault{name: "503", status: http.StatusServiceUnavailable}
	r.setFault(refusal)
	start := time.Now()
	r.deliver(d)
	r.doneApplied(d, c.Token, 60*time.Second)
	refused := r.holdsWithin(rhrDoneBound, func() bool {
		return slices.ContainsFunc(r.putsOf(issue, start), func(p rhrPut) bool { return p.fault == refusal })
	})
	r.note("the done applied while Dispatch answers 503: %s; the pane's process %s", r.rowLease(issue), r.processOf(c.Token))
	r.notePuts(issue, start, "PUTs from the done on, before the daemon stops")
	r.check(refused, "%s: no role-holder PUT reached the proxy and was answered by this step's 503 fault within %s of the done, so the daemon would stop with no publication refused", issue, rhrDoneBound)
	r.d.stop()
	r.exec(`delete from outbox where kind = 'role_holders_publish'`)
	r.note("the daemon stopped; delete from outbox where kind = 'role_holders_publish' (the rollback section's statement); rows of the issue now %d",
		r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, issue))
	r.setFault(nil)
	booted := r.boot()
	took, ok := r.gone(issue, c.Session, 90*time.Second)
	r.note("booted again; %s after the boot Dispatch lists %v; the daemon's live set %v", took.Round(time.Millisecond), r.listed(issue), r.live(issue))
	r.notePuts(issue, booted, "PUTs after the boot")
	r.check(ok, "%s: 90 s after the restart Dispatch still lists the session %s of the over claim, whose row was deleted", issue, c.Session)
}

func (r *rhrRun) refusedEnd(issue, action string) {
	c := r.idleUp(issue)
	ended := supervise.StateQueued
	r.exec(`create or replace function acc_refuse_claim_end() returns trigger language plpgsql as $$
		begin raise exception 'acceptance: the store refuses this claim write'; end $$`)
	r.exec(fmt.Sprintf(`create trigger acc_refuse_claim_end before insert or update on claims for each row
		when (new.token = '%s' and new.state = '%s') execute function acc_refuse_claim_end()`, string(c.Token), ended))
	r.note("the daemon's store now refuses every write of %s that sets state %s", c.Token, ended)
	mark := r.daemon.count()
	start := time.Now()
	status, body := r.operatorStatus(c.Token, action, nil)
	r.note("operator %s with the store refusing the write: %d %.300s", action, status, body)
	if !testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool {
		return r.daemon.firstAfter(mark, func(l loggedRecord) bool {
			return l.Message == supervise.RereadLine && l.Attrs["claim"] == string(c.Token)
		}) != nil
	}) {
		r.note("within 3 s the daemon did not log that it read %s again after the refused write", c.Token)
	}
	var storedSession string
	var answered int
	var listed []rhrPair
	var over bool
	lost := testwait.Holds(3*time.Second, 250*time.Millisecond, func() bool {
		_, storedSession = r.storedState(c.Token)
		answered, listed, _ = r.holders(issue)
		over = r.over(c.Token)
		return storedSession != c.Session || answered != http.StatusOK || !rhrNames(listed, c.Session) || over
	})
	r.check(!lost, "%s: while the store refused the %s's write, the store holds session %q, Dispatch lists %v (%d) and %s is over %t; want the kept session %s in both and the claim not over",
		issue, action, storedSession, listed, answered, c.Token, over, c.Session)
	stored, _ := r.storedState(c.Token)
	served := r.claim(c.Token)
	r.note("%s after the operator's %s: the store holds %s; the daemon's machine shows %s (inTurn %t); Dispatch lists %v; the daemon's live set is %v; the pane's process %s",
		time.Since(start).Round(time.Second), action, stored, served.State, served.InTurn, r.listed(issue), r.live(issue), r.processOf(c.Token))
	r.exec(`drop trigger if exists acc_refuse_claim_end on claims`)
	r.note("the trigger is dropped: the store takes the write again")
	status, body = r.operatorStatus(c.Token, action, nil)
	r.note("a second operator %s, the claim's next request: %d %.300s", action, status, body)
	held := status == http.StatusAccepted && claimHeldIn(r.claim(c.Token), supervise.StateLaunching, nil)
	if !held && !r.holdsWithin(10*time.Second, func() bool { s, _ := r.storedState(c.Token); return s == string(ended) }) {
		s, _ := r.storedState(c.Token)
		r.check(false, "%s: after the second %s the store holds %s, want %s", issue, action, s, ended)
	}
	if held {
		r.note("the second %s is held for the launch the rebuild started; the row takes the end when that launch ends", action)
	}
	if !r.holdsWithin(60*time.Second, func() bool { s, _ := r.storedState(c.Token); return s == string(ended) }) {
		s, _ := r.storedState(c.Token)
		r.check(false, "%s: 60 s after the second %s the store holds %s, want %s", issue, action, s, ended)
	}
	stored, session := r.storedState(c.Token)
	r.note("after the repair the store holds %s with session %q; Dispatch lists %v; the daemon's live set is %v", stored, session, r.listed(issue), r.live(issue))
	r.check(stored == string(ended) && session == c.Session, "%s: after the %s was repaired the store holds %s with session %q, want %s with the kept session %s", issue, action, stored, session, ended, c.Session)
	r.kept(issue, c.Session, 5*time.Second, "after the repaired "+action)
	d := r.personDone(issue, c.Session)
	r.deliver(d)
	r.doneApplied(d, c.Token, 60*time.Second)
	took, ok := r.gone(issue, c.Session, rhrDoneBound)
	r.note("after the done was applied, within %s Dispatch lists %v; the daemon's live set is %v", took.Round(time.Millisecond), r.listed(issue), r.live(issue))
	r.check(ok, "%s: %s after its done was applied, Dispatch still lists the session %s of its over claim", issue, rhrDoneBound, c.Session)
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
	testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool {
		return slices.ContainsFunc(r.putsOf(issue, relaunchAt), func(p rhrPut) bool { return rhrNames(p.holders, c.Session) })
	})
	for _, p := range r.notePuts(issue, relaunchAt, "the fresh-session relaunch") {
		r.check(!rhrNames(p.holders, c.Session), "%s: a PUT at +%s after the relaunch began names the old session: %v", issue, p.at.Sub(relaunchAt).Round(time.Millisecond), p.holders)
	}
}

func (r *rhrRun) sameSessionRelaunch(issue string) {
	c := r.idleUp(issue)
	start := time.Now()
	r.operator(c.Token, "stop")
	r.waitState(c.Token, supervise.StateQueued)
	r.converge(issue, 30*time.Second)
	r.kept(issue, c.Session, 3*time.Second, "after the stop")
	before := r.newestGeneration(c.Token)
	r.gate.hold(c.Token)
	answered := make(chan string, 1)
	retryAt := time.Now()
	go func() {
		status, body := r.operatorStatusLong(c.Token, "retry")
		answered <- fmt.Sprintf("%d %.200s", status, body)
	}()
	r.await("the retry's start of "+string(c.Token)+" held at the runtime", 2*time.Minute, func() bool { return r.gate.waitingAt(c.Token) })
	want := []rhrPair{{string(claim.RolePlanner), c.Session}}
	listed := r.holdsWithin(15*time.Second, func() bool {
		status, got, _ := r.holders(issue)
		return status == http.StatusOK && slices.Equal(got, want)
	})
	stored, storedSession := r.storedState(c.Token)
	_, held, body := r.holders(issue)
	r.note("the retry's start held at the runtime: the store holds %s with session %q; Dispatch lists %v (%s)", stored, storedSession, held, body)
	r.check(storedSession == c.Session && listed && slices.Equal(held, want), "%s: while the retried process's start is held, the store holds %s with session %q and Dispatch lists %v; want the kept session %s listed, as a launch over a kept session holds its role", issue, stored, storedSession, held, c.Session)
	mark := r.daemon.count()
	r.gate.open(c.Token)
	r.note("the start is let go; operator retry answered %s", <-answered)
	if _, ok := r.launchedFrom(c.Token, before+1, 2*time.Minute); !ok {
		r.t.Fatalf("the retry started no generation %d of %s", before+1, issue)
	}
	registered := r.registeredAfter(c.Token, mark, paneReady)
	r.note("the retried pane registered as session %v (the session it kept: %s)", registered.Attrs["session"], c.Session)
	r.awaitReady(c.Token)
	r.converge(issue, 60*time.Second)
	r.await("no role-holder publication of "+issue+" left in the outbox after the retried claim readied", 2*time.Minute, func() bool {
		return r.count(`select count(*) from outbox where kind = 'role_holders_publish' and issue = $1`, issue) == 0
	})
	puts := r.notePuts(issue, retryAt, "the retry, registration and ready")
	r.check(len(puts) > 0, "%s: the proxy recorded no role-holder PUT of the issue from the retry until the outbox held no publication of it", issue)
	for _, p := range puts {
		r.check(rhrNames(p.holders, c.Session), "%s: a PUT at +%s after the retry began does not name the kept session %s: %v", issue, p.at.Sub(retryAt).Round(time.Millisecond), c.Session, p.holders)
	}
	r.notePuts(issue, start, "the stop, retry, registration and ready")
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
	state := r.waitState(c.Token, supervise.StateFailed)
	r.note("the claim is %s", state)
	r.converge(issue, 60*time.Second)
	r.check(!rhrNames(r.listed(issue), c.Session), "%s: the failed planner's session %s is still listed", issue, c.Session)
}

func (r *rhrRun) restartAfterRefusedStop(issue string) {
	c := r.idleUp(issue)
	r.stopKept(issue, c)
	d := r.personDone(issue, c.Session)
	r.refuseRolePublications()
	mark := r.daemon.count()
	r.deliver(d)
	r.refusedDone(d, mark, 60*time.Second)
	applied, over := r.applied(d), r.over(c.Token)
	r.note("once the store refused the done's outbox insert: applied %t; the claim over %t; Dispatch lists %v", applied, over, r.listed(issue))
	r.check(!applied && !over, "%s: the store took the done (applied %t, claim over %t) though it refused its outbox row", issue, applied, over)
	r.allowRolePublications()
	r.doneApplied(d, c.Token, 90*time.Second)
	stored, storedSession := r.storedState(c.Token)
	_, listedAfterDone := r.listedClaim(c.Token)
	before := r.newestGeneration(c.Token)
	r.note("the redelivered done is applied: the store holds %s with session %q; the daemon's listing holds the claim: %t; the pane's process %s; newest launch generation %d; Dispatch lists %v",
		stored, storedSession, listedAfterDone, r.processOf(c.Token), before, r.listed(issue))
	r.check(stored == "queued", "%s: after the done the store holds %s, not queued", issue, stored)

	r.d.stop()
	stored, _ = r.storedState(c.Token)
	r.note("the daemon stopped; the store holds %s for %s", stored, c.Token)
	booted := r.boot()
	generation, relaunched := r.launchedFrom(c.Token, before+1, 90*time.Second)
	if relaunched {
		testwait.Holds(20*time.Second, 200*time.Millisecond, func() bool {
			held, listed := r.listedClaim(c.Token)
			return listed && (claimHeldIn(held, supervise.StateReady, nil) || claimHeldIn(held, supervise.StateIdle, nil))
		})
	}
	after, listed := r.listedClaim(c.Token)
	stored, storedSession = r.storedState(c.Token)
	r.note("90 s after the boot: relaunched %v (generation %d); the daemon's listing holds the claim: %t (%s in session %q); the store holds %s with session %q; the pane's process %s; Dispatch lists %v",
		relaunched, generation, listed, after.State, after.Session, stored, storedSession, r.processOf(c.Token), r.listed(issue))
	for _, l := range r.logs(func(l loggedRecord) bool { return l.Attrs["claim"] == string(c.Token) && l.at.After(booted) }) {
		r.note("   daemon after the boot: %s %v", l.Message, l.Attrs)
	}
	r.check(!relaunched, "%s: the restart started the over claim again (generation %d), from its stored row %s", issue, generation, stored)
	r.check(!listed || !r.inLiveState(after), "%s: after the restart the over claim reads %s (inTurn %t) in session %q, and holds its role", issue, after.State, after.InTurn, after.Session)
	r.converge(issue, 60*time.Second)
	r.check(!rhrNames(r.listed(issue), c.Session), "%s: after the restart Dispatch still lists the session %s of the over claim", issue, c.Session)
}
