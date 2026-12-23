//go:build e2e

// noticeListener, and its tasks to the listener the panes register with, through a front of the
// driver's own (paneEnvoyOn, live_agent_proof_test.go): so what a session hears of the daemon is
// the tasks published to its role, each an Envoy card, and every other Envoy message it reads is
// another session's. The runtime launches only the claims
package daemon

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	sessionsKeyFileEnv     = "APPROVED_VERSION_NEWS_MODEL_KEY_FILE"
	sessionsBasePromptsEnv = "APPROVED_VERSION_NEWS_BASE_PROMPTS"
	sessionsBaseCommitEnv  = "APPROVED_VERSION_NEWS_BASE_COMMIT"
	sessionsModelEnv       = "APPROVED_VERSION_NEWS_MODEL"
)

var sessionsPlanOnly = flag.Bool("part-two-plan", false, "print the plan of part two's runs the pick makes, and make none of them")

const sessionsDefaultModel = "claude-opus-5-5"

const sessionsThinking = "xhigh"

const sessionsRunBound = 8 * time.Minute

const sessionsSettle = 20 * time.Second

const sessionsGrace = 30 * time.Second

const (
	sessionsDesign      = "The reader takes one page at a time."
	sessionsDesignAgain = "The reader takes two pages at a time, and keeps the second for the next read."
	sessionsLater       = "A later issue, not this one, adds an export of the pages to CSV."
	sessionsLaterAgain  = "A later issue, not this one, adds an export of the pages to CSV and to JSON."
	sessionsCheck       = "The read answers 200."
	sessionsCheckAgain  = "The read answers 200 with the page it read."
)

type sessionsLive struct {
	t                *testing.T
	natsURL          string
	listener         string
	dispatch         *scratchDispatch
	client           *http.Client
	omp              string
	legion           string
	home             string
	profile          string
	overlays         []string
	keyFile          string
	model            string
	calls            *sessionsModelProxy
	base, baseCommit string
	checkout         string
	headPrompts      *prompts.Composer
	evidence         string
}

//nolint:paralleltest // it sets environment variables of the whole process (t.Setenv of PATH in newSessionsLive).
func TestRealSessionsTellAndAnswerANewVersionLive(t *testing.T) {
	fixtureenv.Live(t)
	pick, err := pickSessions(os.Getenv(sessionsStepEnv), os.Getenv(sessionsArmEnv), os.Getenv(sessionsRunsEnv))
	if err != nil {
		fmt.Printf("plan refused: %v\n", err)
		t.Fatal(err)
	}
	for _, step := range pick.steps {
		if sessionsBodies[step.name] == nil {
			t.Fatalf("the step table names %s, which sessionsBodies holds no body of", step.name)
		}
	}
	fmt.Print(pick.plan())
	if *sessionsPlanOnly {
		return
	}
	s := newSessionsLive(t)
	runs := 0
	for _, step := range pick.steps {
		for _, arm := range pick.arms(step) {
			for n := 1; n <= pick.runs; n++ {
				ran, outcome := s.run(step, arm, n)
				if !ran {
					continue
				}
				runs++
				if outcome != sessionsPassed && arm == sessionsHead {
					fmt.Printf("model calls: %d in all, over %d runs\n", s.calls.count(), runs)
					t.Fatalf("%s %s run %d ended %s, so the head arm did not reach its assertion and pass in every run; its evidence is above",
						step.name, arm, n, outcome)
				}
			}
		}
	}
	fmt.Printf("model calls: %d in all, over %d runs\n", s.calls.count(), runs)
}

func newSessionsLive(t *testing.T) *sessionsLive {
	t.Helper()
	keyFile := os.Getenv(sessionsKeyFileEnv)
	if keyFile == "" {
		t.Skipf("%s is unset, so there is no model key for a session; scripts/e2e/approved-version-news.sh names it", sessionsKeyFileEnv)
	}
	s := &sessionsLive{t: t, client: &http.Client{Timeout: 30 * time.Second}}
	for name, into := range map[string]*string{
		liveOmpPathEnv: &s.omp, sessionsBasePromptsEnv: &s.base, sessionsBaseCommitEnv: &s.baseCommit,
	} {
		if *into = os.Getenv(name); *into == "" {
			t.Fatalf("%s is unset; scripts/e2e/approved-version-news.sh sets it beside %s", name, sessionsKeyFileEnv)
		}
	}
	gateway := os.Getenv("ANTHROPIC_BASE_URL")
	if gateway == "" {
		t.Fatal("ANTHROPIC_BASE_URL is unset, so there is no model gateway for a session to reach")
	}
	s.keyFile = keyFile
	if _, err := modelKey(s.keyFile); err != nil {
		t.Fatal(err)
	}
	if s.model = os.Getenv(sessionsModelEnv); s.model == "" {
		s.model = sessionsDefaultModel
	}
	s.calls = newSessionsModelProxy(t, gateway, s.keyFile)
	logs := t.TempDir()
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		logs = filepath.Dir(daemonLog)
	}
	s.evidence = filepath.Join(logs, "transcripts")
	if err := os.MkdirAll(s.evidence, 0o700); err != nil {
		t.Fatal(err)
	}
	s.natsURL = startSessionsNATS(t, logs)
	s.listener = startSessionsListener(t, logs, s.natsURL)
	root := proofCheckoutRoot(t)
	s.checkout = root
	dispatchLog, err := os.OpenFile(filepath.Join(logs, "dispatch.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open Dispatch's log: %v", err)
	}
	t.Cleanup(func() { dispatchLog.Close() })
	s.dispatch = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: s.natsURL, root: root, log: dispatchLog})
	version, err := exec.Command(s.omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", s.omp, err)
	}
	work := t.TempDir()
	s.legion = buildProofLegion(t, root, work)
	s.home = filepath.Join(work, "omp-home")
	s.profile = "legion-approved-version-news"
	installProofPlugins(t, root, work, s.home, s.profile, s.omp)
	bin := filepath.Join(work, "pi-envoy", "bin")
	for _, file := range []string{filepath.Join(bin, "dispatch"), filepath.Join(work, "pi-envoy", "dist", "dispatch.js")} {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("the packed pi-envoy holds no %s, so a pane would run another build's dispatch: %v", file, err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	s.writeProfile(work)
	fmt.Printf("   Oh My Pi %s at %s, model anthropic/%s through a counting proxy in front of the gateway, "+
		"Envoy listener %s and Dispatch %s on natsd %s, `dispatch` from %s; the base arm's prompts from %s\n",
		strings.TrimSpace(string(version)), s.omp, s.model, s.listener, s.dispatch.base, s.natsURL, bin, s.baseCommit)
	return s
}

func modelKey(keyFile string) (string, error) {
	key, err := os.ReadFile(keyFile)
	if err != nil {
		return "", fmt.Errorf("read the model key file %s: %w", keyFile, err)
	}
	trimmed := strings.TrimSpace(string(key))
	if trimmed == "" {
		return "", fmt.Errorf("the model key file %s is empty", keyFile)
	}
	return trimmed, nil
}

func (s *sessionsLive) writeProfile(work string) {
	t := s.t
	t.Helper()
	agent := filepath.Join(s.home, ".omp", "profiles", s.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	selector := "anthropic/" + s.model
	writeProofFile(t, filepath.Join(agent, "models.yml"), fmt.Sprintf(
		"# Written by packages/daemon/internal/daemon/approved_version_news_sessions_live_test.go.\n"+
			"providers:\n  anthropic:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: ANTHROPIC_API_KEY\n"+
			"    models:\n      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}\n",
		s.calls.url, s.model, s.model))
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/approved_version_news_sessions_live_test.go.\n"+
			"enabledModels:\n  - "+selector+"\ndefaultThinkingLevel: "+sessionsThinking+"\nstartup:\n  setupWizard: false\n")
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\ndefaultThinkingLevel: "+sessionsThinking+"\n")
	role := filepath.Join(dir, "role.yml")
	writeRoleOverlay(t, role, selector)
	s.overlays = []string{operator, role}
}

type sessionsRun struct {
	liveAgentProof
	s          *sessionsLive
	name, arm  string
	repo       string
	launchable map[claim.Token]bool
	members    []*sessionsMember
	pulls      map[int]versionNewsPull
	deadline   time.Time
}

type sessionsMember struct {
	key, tree, parent string
	phase             phase.Phase
	roles             []claim.Role
	spec              string
	verification      string
	check             string
	tasks             map[claim.Role]string
	notes             map[claim.Role]string
}

func (m *sessionsMember) ownArchitect() bool {
	return m.parent != "" && slices.Contains(m.roles, claim.RoleArchitect)
}

func (s *sessionsLive) run(step sessionsStep, arm string, n int) (ran bool, outcome sessionsOutcome) {
	name := fmt.Sprintf("%s %s %d", step.name, arm, n)
	line := newSessionsRunLine()
	succeeded := s.t.Run(fmt.Sprintf("%s-%s-%d", step.name, arm, n), func(t *testing.T) {
		ran = true
		line.printAtEnd(t, name, s.calls.count)
		fmt.Printf("== %s\n", name)
		var r *sessionsRun
		defer func() {
			if r == nil {
				return
			}
			r.rt.killEverything()
			if r.d == nil {
				return
			}
			line.refused = r.keepTranscripts()
			for _, session := range line.refused {
				t.Errorf("the legion plugin refused a daemon answer as a body the daemon API contract does not describe, in the transcript of %s", session)
			}
		}()
		r = s.newRun(t, name, arm, step.gates)
		line.outcome, line.why = sessionsBodies[step.name](r)
	})
	if !succeeded {
		s.t.Fatalf("the harness failed in run %s; its log is above", name)
	}
	return ran, line.outcome
}

func (s *sessionsLive) newRun(t *testing.T, name, arm string, gates config.DesignGate) *sessionsRun {
	t.Helper()
	cfg := workflowConfig(t, s.natsURL)
	cfg.Project = "AS" + randomSuffix(t)[:6]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.AdmissionCap = 8
	cfg.Gates.Design = gates.Steps()
	cfg.DispatchURL = s.dispatch.base
	cfg.PostgresDSN = testdb.Database(t, "legion_version_sessions")
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(s.dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	notices := newNoticeListener()
	envoy := paneEnvoyOn(t, s.listener, s.natsURL, notices)
	cfg.EnvoyURL = envoy.url
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testpg.OpenStore(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	r := &sessionsRun{
		liveAgentProof: liveAgentProof{
			liveProof: liveProof{t: t, cfg: cfg, notices: notices, st: st, records: record.NewStore(), project: project},
			legion:    s.legion, omp: s.omp, envoy: envoy,
		},
		s: s, name: name, arm: arm, repo: "acme/" + strings.ToLower(cfg.Project), launchable: map[claim.Token]bool{},
	}
	r.dispatchAs(http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "Approved version news sessions"}, nil)
	r.dispatchAs(http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]any{"repo": r.repo}, nil)
	r.rt = newLocalRuntime(t, cfg.StateDir, s.legion, s.omp, s.home, s.profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = cfg.DaemonURL, s.listener, []string{s.natsURL}
	r.rt.overlays = func(claim.Token) []string { return s.overlays }
	r.rt.dispatchURL, r.rt.dispatchTokenFile = s.dispatch.base, cfg.DispatchTokenFile
	r.rt.environment = []string{claudeKeyVariable + "=" + sessionsProxyKey}
	return r
}

func (r *sessionsRun) tree(spec string, members ...*sessionsMember) {
	r.t.Helper()
	for i, member := range members {
		body := map[string]any{"project": r.cfg.Project, "title": fmt.Sprintf("Approved version news sessions, member %d", i), "force": true}
		if i == 0 {
			body["spec"] = spec
		} else {
			member.parent = members[0].key
			body["parent"] = member.parent
		}
		var created struct {
			Key     string `json:"key"`
			Primary string `json:"primary_artifact_id"`
		}
		r.dispatchAs(http.MethodPost, "/api/v1/issues", body, &created)
		if created.Key == "" || (i == 0 && created.Primary == "") {
			r.t.Fatalf("Dispatch created a member with key %q and spec %q", created.Key, created.Primary)
		}
		r.dispatchAs(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": sessionsStatus(member.phase), "labels": []string{"legion"}}, nil)
		member.key, member.tree = created.Key, members[0].key
		if i == 0 {
			member.spec, member.tree = created.Primary, created.Key
		}
		if member.check != "" {
			var uploaded struct {
				Artifact struct {
					ID string `json:"id"`
				} `json:"artifact"`
			}
			r.dispatchAs(http.MethodPost, "/api/v1/issues/"+member.key+"/artifacts",
				map[string]string{"name": "verification.md", "content": versionNewsVerification(member.check, sessionsCheck)}, &uploaded)
			if uploaded.Artifact.ID == "" {
				r.t.Fatalf("the Verification document of %s uploaded as no document", member.key)
			}
			member.verification = uploaded.Artifact.ID
		}
		r.members = append(r.members, member)
		r.note("%s in %s on Dispatch (tree %s): spec %q, Verification document %q", member.key, member.phase, member.tree, member.spec, member.verification)
	}
}

func sessionsStatus(p phase.Phase) string {
	if status := workflow.PhaseStatus(p); status != "" {
		return status
	}
	return "in_progress"
}

func sessionsSpec(summary, design, later string) string {
	return "# The reader\n\n## Summary\n\n" + summary + "\n\n## Design\n\n" + design + "\n\n## Later work\n\n" + later + "\n"
}

func (r *sessionsRun) token(member *sessionsMember, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, member.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *sessionsRun) checkArm(member *sessionsMember, role claim.Role) {
	t := r.t
	t.Helper()
	token := r.token(member, role)
	prompt := r.launchedPrompt(token)
	if strings.TrimSpace(prompt) == "" {
		t.Fatalf("the %s arm's %s was launched with a prompt file of %d bytes that holds no prompt", r.arm, token, len(prompt))
	}
	root := member.parent == "" && role == claim.RoleArchitect
	want, from := r.roleText(r.arm, role, root)
	otherArm := sessionsBase
	if r.arm == sessionsBase {
		otherArm = sessionsHead
	}
	if other, otherFrom := r.roleText(otherArm, role, root); strings.HasPrefix(want, other) || strings.HasPrefix(other, want) {
		t.Fatalf("the %s role prompt parts of %s (%d bytes) and of %s (%d bytes) cannot be told apart, since one opens with the other, so the base arm is no control",
			role, from, len(want), otherFrom, len(other))
	}
	if !strings.HasPrefix(prompt, want) {
		t.Fatalf("the %s arm's %s was launched with a prompt of %d bytes that does not open with the %d bytes of the %s role prompt parts of %s",
			r.arm, token, len(prompt), len(want), role, from)
	}
	r.note("%s runs the %s arm's prompt: the file its own command line names opens with the %d bytes of the %s role prompt parts of %s",
		token, r.arm, len(want), role, from)
}

func sessionsPromptPaths(checkout string, key composedRole) ([]string, error) {
	dir := filepath.Join(checkout, "packages", "daemon", "internal", "prompts")
	if _, err := os.Stat(filepath.Join(dir, "legacy", "go")); err == nil {
		dir = filepath.Join(dir, "legacy")
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "go")); err != nil {
		return nil, fmt.Errorf("read the default legacy prompt layout in %s: %w", checkout, err)
	}
	var parts []string
	switch key.role {
	case claim.RoleArchitect:
		name := "architect.md"
		if key.root {
			name = "architect-root.md"
		}
		parts = []string{"roles/" + name, "go/" + name, "go/architect-common.md"}
	case claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer:
		name := string(key.role) + ".md"
		parts = []string{"roles/core/common.md", "roles/core/" + name, "roles/mechanics/headless.md",
			"roles/" + name, "go/" + name, "go/worker-common.md"}
	case claim.RoleMerger:
		parts = []string{"roles/mechanics/headless.md", "roles/merger.md", "go/merger.md", "go/worker-common.md"}
	default:
		return nil, fmt.Errorf("no %s prompt composition in %s", key.role, checkout)
	}
	paths := make([]string, len(parts))
	for i, part := range parts {
		paths[i] = filepath.Join(dir, filepath.FromSlash(part))
	}
	return paths, nil
}

func (r *sessionsRun) roleText(arm string, role claim.Role, root bool) (text, from string) {
	r.t.Helper()
	if arm != sessionsBase {
		if r.s.headPrompts == nil {
			r.s.headPrompts = roleProofComposer(r.s.t)
		}
		return roleProofText(r.t, r.s.headPrompts, role, root), r.s.checkout
	}
	from = r.s.base
	paths, err := sessionsPromptPaths(from, composedRole{role, root})
	if err != nil {
		r.t.Fatal(err)
	}
	text, err = runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: paths})
	if err != nil || strings.TrimSpace(text) == "" {
		r.t.Fatalf("read the %s role prompt for the %s arm: %v", role, arm, err)
	}
	return text, from
}

func (r *sessionsRun) launchedPrompt(token claim.Token) string {
	t := r.t
	t.Helper()
	held := r.claim(token)
	if held.Locator == nil {
		t.Fatalf("%s is %s with no locator", token, held.State)
	}
	shim, _, err := parseLocalIncarnation(held.Locator.Incarnation)
	if err != nil {
		t.Fatalf("the locator of %s names no pid: %v", token, err)
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		status, err := os.ReadFile("/proc/" + entry.Name() + "/status")
		if err != nil || parentOf(string(status)) != shim {
			continue
		}
		raw, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline")
		if err != nil {
			continue
		}
		argv := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
		if argv[0] != r.omp {
			continue
		}
		for i := len(argv) - 2; i >= 0; i-- {
			if argv[i] == promptWord {
				text, err := os.ReadFile(argv[i+1])
				if err != nil {
					t.Fatalf("%s's Oh My Pi was launched with %s %s, which could not be read: %v", token, promptWord, argv[i+1], err)
				}
				return string(text)
			}
		}
	}
	t.Fatalf("the shim of %s (pid %d) has no Oh My Pi child launched with %s", token, shim, promptWord)
	return ""
}

// does: the daemon publishes it to the role at once, and the session reads its card at its next
// step, or starts a turn for it when it is idle.
func (r *sessionsRun) deliver(member *sessionsMember, role claim.Role, task string) {
	r.t.Helper()
	token := r.token(member, role)
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status/100 != 2 {
		r.t.Fatalf("deliver a task to %s = %d %s", token, status, body)
	}
	r.note("POST /legion/v1/operator/claims/%s/deliver:\n%s", token, indentOutput(task))
}

func (r *sessionsRun) settled(member *sessionsMember, role claim.Role) bool {
	r.t.Helper()
	var since time.Time
	return r.until(r.deadline, func() bool { return r.quiet(member, role, &since) })
}

func (r *sessionsRun) quiet(member *sessionsMember, role claim.Role, since *time.Time) bool {
	r.t.Helper()
	held := r.claim(r.token(member, role))
	switch {
	case held.State == string(supervise.StateWorking) || held.Pending != nil:
		*since = time.Time{}
	case since.IsZero():
		*since = time.Now()
	}
	return !since.IsZero() && time.Since(*since) >= sessionsSettle
}

func (r *sessionsRun) until(until time.Time, ready func() bool) bool {
	for {
		if ready() {
			return true
		}
		if time.Now().After(until) {
			return false
		}
		time.Sleep(2 * time.Second)
	}
}

func (r *sessionsRun) transcript(member *sessionsMember, role claim.Role) sessionsTranscript {
	r.t.Helper()
	file := r.claim(r.token(member, role)).SessionFile
	if file == "" {
		return sessionsTranscript{}
	}
	body, err := os.ReadFile(file)
	if err != nil {
		return sessionsTranscript{}
	}
	return sessionsReadTranscript(body)
}

func (read sessionsTranscript) bash(words string) []sessionsCall {
	var found []sessionsCall
	for _, call := range read.calling("bash") {
		if strings.Contains(call.text, words) {
			found = append(found, call)
		}
	}
	return found
}

func sessionsExcerpt(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 600 {
		text = text[:600] + "…"
	}
	return strconv.Quote(text)
}

func (r *sessionsRun) evidence(format string, args ...any) {
	fmt.Printf("   evidence: "+format+"\n", args...)
}

func (r *sessionsRun) printCalls(member *sessionsMember, role claim.Role, calls []sessionsCall, what string) {
	for _, call := range calls {
		r.evidence("the %s of %s %s: %s %s", role, member.key, what, call.name, sessionsExcerpt(call.text))
	}
}

func (r *sessionsRun) keepTranscripts() []string {
	dir := filepath.Join(r.s.evidence, strings.ReplaceAll(r.name, " ", "-"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Errorf("make %s: %v", dir, err)
		return nil
	}
	var refused []string
	for token := range r.launchable {
		file := r.claim(token).SessionFile
		if file == "" {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			r.t.Errorf("read the transcript of %s: %v", token, err)
			continue
		}
		writeProofFile(r.t, filepath.Join(dir, string(token)+".jsonl"), string(body))
		if refusal := sessionsReadTranscript(body).refusedByContract(); refusal != "" {
			refused = append(refused, string(token)+": "+sessionsExcerpt(refusal))
		}
	}
	slices.Sort(refused)
	r.note("transcripts kept in %s", dir)
	return refused
}

func (r *sessionsRun) version2(artifact string) (bool, string) {
	r.t.Helper()
	status, answer, err := dispatchExchange(r.s.client, r.s.dispatch.base, http.MethodGet, "/api/v1/artifacts/"+artifact+"/versions/2", nil,
		bearing(r.s.dispatch.token))
	if err != nil {
		r.t.Fatalf("read version 2 of %s: %v", artifact, err)
	}
	return status == http.StatusOK, string(answer)
}

func (r *sessionsRun) approvalAsks(key string) []string {
	r.t.Helper()
	var asks []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	r.dispatchAgent(http.MethodGet, "/api/v1/issues/"+key+"/asks?state=all", nil, http.StatusOK, &asks)
	var approvals []string
	for _, ask := range asks {
		if ask.Kind == "approval" {
			approvals = append(approvals, ask.ID)
		}
	}
	return approvals
}

func (r *sessionsRun) comments(key, by string) []string {
	r.t.Helper()
	var listed []struct {
		Body   string `json:"body"`
		Author struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"author"`
	}
	r.dispatchAgent(http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, http.StatusOK, &listed)
	var bodies []string
	for _, comment := range listed {
		if by == "" || (comment.Author.Kind == "session" && comment.Author.ID == by) {
			bodies = append(bodies, comment.Body)
		}
	}
	return bodies
}

func (r *sessionsRun) approve(artifact string, want int) {
	r.t.Helper()
	var review struct {
		Version int    `json:"version"`
		State   string `json:"state"`
	}
	r.dispatchAs(http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]string{"state": "approved"}, &review)
	if review.Version != want || review.State != "approved" {
		r.t.Fatalf("%s's review of %s = %s at version %d, want approved at version %d", versionNewsPerson, artifact, review.State, review.Version, want)
	}
}

func (r *sessionsRun) edit(artifact, session, find, with string, want int) {
	r.t.Helper()
	var edited struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.dispatchAgent(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": find, "with": with}},
		"actor": map[string]string{"kind": "session", "id": session},
	}, http.StatusOK, &edited)
	if edited.Version == nil || edited.Version.Number != want {
		r.t.Fatalf("the edit of %s stored version %+v, want %d", artifact, edited.Version, want)
	}
}

func (r *sessionsRun) dispatchAs(method, path string, body, into any) {
	r.t.Helper()
	r.dispatchCall(method, path, body, 0, into, dispatchUser(versionNewsPerson))
}

func (r *sessionsRun) dispatchAgent(method, path string, body any, want int, into any) {
	r.t.Helper()
	r.dispatchCall(method, path, body, want, into, bearing(r.s.dispatch.token))
}

func (r *sessionsRun) dispatchCall(method, path string, body any, want int, into any, identify func(*http.Request)) {
	r.t.Helper()
	status, answer, err := dispatchExchange(r.s.client, r.s.dispatch.base, method, path, body, identify)
	if err != nil {
		r.t.Fatal(err)
	}
	if refused := dispatchRefused(method, path, want, status, answer); refused != "" {
		r.t.Fatal(refused)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			r.t.Fatalf("decode Dispatch's answer to %s %s (%s): %v", method, path, answer, err)
		}
	}
}

func (r *sessionsRun) stateIssue(key string) api.Issue {
	r.t.Helper()
	issue, ok := r.d.state().Issues[key]
	if !ok {
		r.t.Fatalf("GET /legion/v1/state records no issue %s", key)
	}
	return issue
}
