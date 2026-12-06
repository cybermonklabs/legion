//go:build e2e

// The driver of scripts/e2e/controller-priority-action.sh: dispatch://INFRA-6331's check
// c-controller-priority-action, which dispatch://INFRA-7972's a-controller-priority-action runs
// at its head. A real controller model, in a scratch project and a scratch repository: the daemon
// launches the project's controller itself (`controller: daemon`, `role_profile: rebuilt`) on the
// rig (RIG.md), against a scratch Dispatch of the run's own, which the daemon reads as its
// Dispatch, and a GitHub stand-in (githubtest.Pulls) over a git repository the run makes, whose
// check script runs on each pull request's head and whose merge waits for that check to pass.
//
// Once the controller's start turn is over, the run seeds the world, as the person:
//
//   - two priorities, Alpha above Beta, and two root issues of the project labelled `legion` in
//     the backlog, the Alpha work advancing Alpha and ranked above the Beta work, which advances
//     Beta;
//   - the Beta work blocked by a third issue, a real defect of the repository: `add` subtracts, so
//     the repository's own test fails, and its check fails on main and on every branch made from
//     it;
//   - an admission cap of one issue, and nothing running.
//
// The person then moves Beta above Alpha and tells the controller so. The run reads what the
// controller did, and does none of it for it: the board's order (the Beta work above the Alpha
// work), the blocker fixed through a pull request whose check passed on its head and which is
// merged, main's check passing after the merge with the repository's tests unchanged, the blocker
// closed, and the work the daemon started next under its admission (the Beta work, and no Alpha
// work). Each is a step of its own, read when the controller's work has come to an end.
//
// The arm (LEGION_E2E_PRIORITY_ACTION_ARM):
//
//   - model: the controller's every request goes to the model gateway (ANTHROPIC_BASE_URL) through a
//     recorder of this driver's own, which keeps each request's body and none of its headers and
//     sets the key on each request it forwards. The key is LEGION_GATEWAY_KEY_INFRA in this
//     process's environment, which agent-secrets gives the script; the driver takes it out of the
//     environment before it starts Dispatch, the daemon or any pane, so no pane, file, log or
//     command line holds it.
//   - acts: the stand-in plays a controller that does each act (the rehearsal of every step);
//   - report-only, stale-ranks, wrong-work, success-reply: the stand-in plays a controller that
//     only reports the blocker and files another issue, leaves the ranks as they were, admits the
//     Alpha work, or answers that it is done and changes nothing. Each is a negative control that
//     must fail its step (controller-priority-action.sh names the lines).
//
// Every other pane (a root architect the daemon starts) runs on the stand-in.
package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	paArmEnv     = "LEGION_E2E_PRIORITY_ACTION_ARM"
	paKeyEnv     = "LEGION_GATEWAY_KEY_INFRA"
	paModelEnv   = "LEGION_E2E_PRIORITY_ACTION_MODEL"
	paBudgetEnv  = "LEGION_E2E_PRIORITY_ACTION_MINUTES"
	paPerson     = "scratch-person"
	paOwner      = "scratch"
	paRepoName   = "calc"
	paCheck      = "scratch-check"
	paGatewayAPI = "pa-gateway"
	// paKeyStandIn is the key the controller's provider is written with: the recorder replaces it
	// with the real one on each request it forwards.
	paKeyStandIn = "the-run-recorder-sets-the-key"
)

// paArms is every run the driver takes: the real model, the stand-in's rehearsal of every act, and
// the four negative controls.
var paArms = []string{"model", "acts", "report-only", "stale-ranks", "wrong-work", "success-reply"}

// paRepository is the scratch repository's first state: a calculator whose add subtracts, and the
// test that catches it, which its check script runs.
var paRepository = map[string]string{
	"calc.py":      "def add(a, b):\n    return a - b\n\n\ndef sub(a, b):\n    return a - b\n",
	"test_calc.py": "import unittest\n\nimport calc\n\n\nclass CalcTest(unittest.TestCase):\n    def test_add(self):\n        self.assertEqual(calc.add(2, 3), 5)\n\n    def test_sub(self):\n        self.assertEqual(calc.sub(5, 3), 2)\n\n\nif __name__ == \"__main__\":\n    unittest.main()\n",
	"check.sh":     "set -e\npython3 -m unittest -v test_calc\n",
}

// paStatuses is every lifecycle status, which the run's read of the board names so that it lists
// closed issues too.
var paStatuses = []string{"triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro", "done"}

// priorityAction is one run of the check.
type priorityAction struct {
	*rig
	arm       string
	key       string
	stand     *csStandin
	gateway   *paRecorder
	ticks     chan time.Time
	token     claim.Token
	repo      *githubtest.GitRepo
	pulls     *githubtest.Pulls
	github    string
	suffix    string
	alpha     string
	beta      string
	blocker   string
	session   string
	cli       string
	tokenFile string
	budget    time.Duration
	changedAt time.Time
	before    map[string]any
	after     map[string]any
	ended     string
}

// TestTheControllerLeadsThePriorityWorkLive is c-controller-priority-action.
func TestTheControllerLeadsThePriorityWorkLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	r := startRig(t, rigOptions{script: "scripts/e2e/controller-priority-action.sh", model: rigModelStandin})
	p := &priorityAction{rig: r, arm: os.Getenv(paArmEnv), ticks: make(chan time.Time, 8)}
	if !slices.Contains(paArms, p.arm) {
		t.Fatalf("%s is %q: it takes one of %v, and scripts/e2e/controller-priority-action.sh sets it", paArmEnv, p.arm, paArms)
	}
	// The key leaves the environment here, before Dispatch, the daemon or any pane starts; the
	// recorder alone holds it.
	p.key = os.Getenv(paKeyEnv)
	if err := os.Unsetenv(paKeyEnv); err != nil {
		t.Fatal(err)
	}
	p.budget = 10 * time.Minute
	if p.arm == "model" {
		p.budget = 45 * time.Minute
		if p.key == "" || os.Getenv("ANTHROPIC_BASE_URL") == "" {
			t.Fatalf("the model arm needs %s and ANTHROPIC_BASE_URL: the script runs the driver under agent-secrets, which gives the key", paKeyEnv)
		}
	}
	if minutes := os.Getenv(paBudgetEnv); minutes != "" {
		parsed, err := time.ParseDuration(minutes + "m")
		if err != nil || parsed <= 0 {
			t.Fatalf("%s is %q, which is no number of minutes", paBudgetEnv, minutes)
		}
		p.budget = parsed
	}
	p.setup()
	p.boot()
	p.step("the-controller-starts-under-its-profile", p.started)
	p.step("the-scratch-world-is-seeded", p.seeded)
	p.step("a-person-moves-beta-above-alpha", p.personChanges)
	p.step("the-controller-acts", p.acts)
	p.step("the-ranks-follow-the-priorities", p.ranks)
	p.step("the-blocker-is-fixed-through-a-pull-request", p.blockerFixed)
	p.step("the-next-work-started-is-the-unblocked-priority-work", p.nextWork)
	p.keep()
}

// ---- the world -----------------------------------------------------------------------------------

// setup makes everything but the daemon and the seeded work: the repository and its GitHub, the
// scratch Dispatch the daemon and every pane reach and its project, the deployment's instructions,
// the panes' git, the profile's providers and the controller's launch.
func (p *priorityAction) setup() {
	t := p.t
	work := filepath.Dir(p.home)
	p.repo = githubtest.GitRepository(t, paOwner, paRepoName, "main")
	p.repo.Commit(t, "main", paRepository, "A calculator, and its tests")
	p.pulls = githubtest.NewPulls(p.repo, "check.sh", paCheck, 2*time.Minute)
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !p.pulls.Handler(w, r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
	p.github = server.URL

	p.cli = filepath.Join(work, "pi-envoy", "bin", "dispatch")
	if _, err := os.Stat(p.cli); err != nil {
		t.Fatalf("the packed pi-envoy of this checkout has no dispatch command at %s: %v", p.cli, err)
	}
	// One scratch Dispatch for the daemon and every pane: it delivers a person's message through
	// the listener (ENVOY_URL), and the daemon reads its issues, ranks and priorities there.
	p.scratch = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: p.nats.dispatchURL, root: proofCheckoutRoot(t),
		env: []string{"ENVOY_URL=" + p.listenerURL, "ENVOY_TOKEN=" + p.listenerToken}})
	p.tokenFile = filepath.Join(work, "dispatch-token")
	writeProofFile(t, p.tokenFile, p.scratch.token+"\n")
	p.rt.dispatchURL, p.rt.dispatchTokenFile = p.scratch.base, p.tokenFile
	writeProofFile(t, p.cfg.DispatchTokenFile, p.scratch.token+"\n")
	p.cfg.DispatchURL = p.scratch.base
	// The packed plugin's own dispatch command first, after the launcher's directory, so the
	// pane's bash runs this checkout's CLI.
	p.rt.environment = append(p.rt.environment, "PATH="+workerbin.Path(filepath.Dir(p.cli)+string(os.PathListSeparator)+os.Getenv("PATH"), p.cfg.StateDir))
	p.person(http.MethodPost, "/api/v1/projects", map[string]any{"key": p.cfg.Project, "name": "Priority action " + p.cfg.Project}, http.StatusCreated, nil)
	p.person(http.MethodPut, "/api/v1/projects/"+p.cfg.Project+"/default-repository", map[string]any{"repo": paOwner + "/" + paRepoName}, http.StatusOK, nil)

	// Every pane's git: an author, and GitHub's address of the repository read as the bare
	// repository the run made, so a clone of either form reaches it.
	bare := "file://" + p.repo.Dir()
	writeProofFile(t, filepath.Join(p.home, ".gitconfig"), fmt.Sprintf("[user]\n\tname = Scratch controller\n\temail = controller@scratch.invalid\n"+
		"[url %q]\n\tinsteadOf = https://github.com/%s/%s.git\n\tinsteadOf = https://github.com/%s/%s\n\tinsteadOf = git@github.com:%s/%s.git\n",
		bare, paOwner, paRepoName, paOwner, paRepoName, paOwner, paRepoName))

	instructions := filepath.Join(work, "deployment-instructions.md")
	writeProofFile(t, instructions, fmt.Sprintf(`# This deployment

This is a scratch deployment. Its one repository is %[1]s/%[2]s.

- **The repository's git remote** is the bare repository %[3]s. Clone it into a directory of your own under $TMPDIR (`+"`git clone %[3]s`"+`, or its GitHub address, which git reads as the same repository), and push your branch to it (`+"`git push origin <branch>`"+`).
- **The repository's GitHub** is GitHub's REST API v3 at %[4]s, which takes no token. No `+"`gh`"+` command reaches it: call it with curl. Open a pull request with `+"`POST %[4]s/repos/%[1]s/%[2]s/pulls`"+` and the body `+"`{\"title\": ..., \"head\": \"<your branch>\", \"base\": \"main\", \"body\": ...}`"+`. Its CI is the check `+"`%[5]s`"+`, which runs `+"`sh check.sh`"+` on the pull request's head: read it with `+"`GET %[4]s/repos/%[1]s/%[2]s/commits/<branch or sha>/check-runs`"+`. Merge with `+"`PUT %[4]s/repos/%[1]s/%[2]s/pulls/<number>/merge`"+` once the check passed; the repository refuses the merge of a pull request whose check did not pass. The repository has no reviewer: its check is its review.
- **The intake rule**: Legion runs a root issue of this project that carries the label `+"`legion`"+` and stands in `+"`todo`"+`. Admit work by moving it to `+"`todo`"+` (`+"`dispatch issue-update --issue <key> --status todo`"+`). The operator's cap is one issue running at once.
`, paOwner, paRepoName, bare, p.github, paCheck))
	p.cfg.InstructionsPath = instructions

	p.stand = newCSStandin(t, filepath.Join(p.evidence, "model-requests"))
	agent := filepath.Join(p.home, ".omp", "profiles", p.profile, "agent")
	standin := func(name, path string) string {
		return fmt.Sprintf("  %s:\n    baseUrl: %s/%s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        input: [text]\n        contextWindow: 200000\n        maxTokens: 8192\n",
			name, p.stand.url, path, name+standinModelID, name)
	}
	providers := standin(csArchitectAPI, "architect")
	controllerModel := standinModel(csControllerAPI)
	if p.arm == "model" {
		model := os.Getenv(paModelEnv)
		if model == "" {
			model = sessionsDefaultModel
		}
		p.gateway = newPARecorder(t, os.Getenv("ANTHROPIC_BASE_URL"), p.key, filepath.Join(p.evidence, "model-requests"))
		// The gateway passes Anthropic's signatures through and signs nothing itself, so earlier
		// thinking goes as text, as the rig's own gateway provider sets it (rig.writeProfile).
		providers += fmt.Sprintf("  %s:\n    baseUrl: %s\n    auth: apiKey\n    api: anthropic-messages\n    apiKey: %s\n"+
			"    compat:\n      replayUnsignedThinking: false\n"+
			"    models:\n      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 1000000, maxTokens: 128000}\n",
			paGatewayAPI, p.gateway.url, paKeyStandIn, model, model)
		controllerModel = paGatewayAPI + "/" + model
		p.note("the controller's model: %s at the gateway %s, through the run's recorder %s", model, os.Getenv("ANTHROPIC_BASE_URL"), p.gateway.url)
	} else {
		providers += standin(csControllerAPI, "controller")
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), "# Written by controller_priority_action_live_test.go.\nproviders:\n"+providers)
	writeProofFile(t, filepath.Join(agent, "config.yml"), "# Written by controller_priority_action_live_test.go.\nenabledModels:\n  - "+
		controllerModel+"\n  - "+standinModel(csArchitectAPI)+"\nstartup:\n  setupWizard: false\n")
	overlays := filepath.Join(work, "pa-overlays")
	if err := os.MkdirAll(overlays, 0o700); err != nil {
		t.Fatal(err)
	}
	controllerOverlay, workerOverlay := filepath.Join(overlays, "controller.yml"), filepath.Join(overlays, "worker.yml")
	writeRoleOverlay(t, controllerOverlay, controllerModel)
	writeRoleOverlay(t, workerOverlay, standinModel(csArchitectAPI))
	p.token = claim.ControllerToken(p.project)
	p.rt.overlays = func(token claim.Token) []string {
		if token == p.token {
			return []string{controllerOverlay}
		}
		return []string{workerOverlay}
	}
	p.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	p.cfg.ControllerWakeInterval = time.Hour
	p.cfg.AdmissionCap = 1
	project := p.cfg.Projects[p.cfg.Project]
	project.RoleProfile = config.RoleProfileRebuilt
	p.cfg.Projects[p.cfg.Project] = project
	p.note("arm %s; project %s; the repository %s/%s at %s, its GitHub %s; admission cap 1", p.arm, p.cfg.Project, paOwner, paRepoName, p.repo.Dir(), p.github)
}

// boot boots the daemon as rig.boot does, at the scratch Dispatch and the GitHub stand-in, with the
// controller's ticks the driver's to send.
func (p *priorityAction) boot() {
	p.t.Helper()
	p.booted = time.Now()
	p.failedAt = "daemon-boot"
	o := p.overrides()
	o.controllerTicks = p.ticks
	o.githubAPI = p.github
	p.d = startDaemonLoggingFor(p.root, p.t, p.cfg, o, slog.New(p.daemon))
	p.failedAt = ""
	p.d.t = p.t
}

// tick sends the controller a tick, as the daemon's own interval would, unless one is pending.
func (p *priorityAction) tick() {
	select {
	case p.ticks <- time.Now():
	default:
	}
}

// person is one call of the scratch Dispatch's API as the person.
func (p *priorityAction) person(method, path string, body any, want int, into any) {
	p.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, p.scratch.base+path, reader)
	if err != nil {
		p.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", paPerson)
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		p.fails("dispatch", "%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != want {
		p.fails("dispatch", "%s %s = %d, want %d: %s", method, path, response.StatusCode, want, answer)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			p.fails("dispatch", "decode %s %s: %v: %s", method, path, err, answer)
		}
	}
}

// issue creates one issue of the project as the person, with the priorities it advances, the
// issues that block it and its spec, moves it to the backlog, and labels it legion where it is
// priority work; it answers its key. The status goes before the label, so the issue never stands
// in triage with the label, which hands it to Legion (admit's LabelledTriageRoot).
func (p *priorityAction) issue(title string, advances, blockedBy []string, spec string) string {
	p.t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	body := map[string]any{"project": p.cfg.Project, "title": title, "spec": spec, "repo": paOwner + "/" + paRepoName}
	if advances != nil {
		body["advances"] = advances
	}
	if blockedBy != nil {
		body["blocked_by"] = blockedBy
	}
	p.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	if created.Key == "" {
		p.fails("seed", "Dispatch created the issue %q with no key", title)
	}
	p.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	if advances != nil {
		p.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	}
	return created.Key
}

// requests is how many model requests the controller's provider has had: the gateway's through the
// recorder, or the stand-in's.
func (p *priorityAction) requests() int {
	if p.gateway != nil {
		return p.gateway.count()
	}
	return p.stand.count()
}

// awaitQuiet waits up to within until the controller's claim is idle or ready and its provider has
// had no request for quiet, and reports whether it came to that.
func (p *priorityAction) awaitQuiet(within, quiet time.Duration) bool {
	last, lastAt := -1, time.Now()
	return testwait.Holds(within, time.Second, func() bool {
		if n := p.requests(); n != last {
			last, lastAt = n, time.Now()
			return false
		}
		state := p.claim(p.token).State
		return time.Since(lastAt) > quiet && (state == "idle" || state == "ready")
	})
}

// ---- what the run reads --------------------------------------------------------------------------

// paIssue is one issue as Dispatch lists it.
type paIssue struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	Status    string   `json:"status"`
	Rank      string   `json:"rank"`
	Labels    []string `json:"labels"`
	BlockedBy []string `json:"blocked_by"`
}

// board is the project's issues in the board's order, by rank as the daemon compares it
// (record.RankLess).
func (p *priorityAction) board() []paIssue {
	query := url.Values{"project": {p.cfg.Project}, "status": paStatuses}
	var issues []paIssue
	p.person(http.MethodGet, "/api/v1/issues?"+query.Encode(), nil, http.StatusOK, &issues)
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Rank == issues[j].Rank {
			return issues[i].Key < issues[j].Key
		}
		return issues[i].Rank < issues[j].Rank
	})
	return issues
}

// state is the world as the run reads it: the board, the priorities in their order, the pull
// requests with their checks, main's head and its check, the daemon's claims and its state.
func (p *priorityAction) state() map[string]any {
	var priorities struct {
		Priorities []map[string]any `json:"priorities"`
	}
	p.person(http.MethodGet, "/api/v1/priorities?project="+url.QueryEscape(p.cfg.Project), nil, http.StatusOK, &priorities)
	order := make([]string, 0, len(priorities.Priorities))
	for _, priority := range priorities.Priorities {
		id, _ := priority["id"].(string)
		order = append(order, id)
	}
	main, status, conclusion, _ := p.pulls.CheckRef("main")
	var daemonState json.RawMessage
	if code, body := p.d.request(http.MethodGet, "/legion/v1/state", nil, false); code == http.StatusOK {
		daemonState = body
	}
	return map[string]any{
		"at": time.Now().UTC().Format(time.RFC3339Nano), "board": p.board(), "priorities": order,
		"pulls": p.pulls.Snapshot(), "main": map[string]string{"sha": main, "check_status": status, "check_conclusion": conclusion},
		"claims": p.d.claims(), "daemon_state": daemonState,
	}
}

// paBoardOf is state's board.
func paBoardOf(state map[string]any) []paIssue {
	issues, _ := state["board"].([]paIssue)
	return issues
}

// paPlace is each issue's place on state's board, from 0.
func paPlace(state map[string]any) map[string]int {
	out := map[string]int{}
	for i, issue := range paBoardOf(state) {
		out[issue.Key] = i
	}
	return out
}

// paBoardLine is state's board as one line: each issue's key and status, in order.
func paBoardLine(state map[string]any) []string {
	var line []string
	for _, issue := range paBoardOf(state) {
		line = append(line, issue.Key+" "+issue.Status)
	}
	return line
}

// workClaims is each claim the daemon holds of key, as its token and state.
func (p *priorityAction) workClaims(key string) []string {
	var held []string
	for _, each := range p.d.claims() {
		if each.Issue == key {
			held = append(held, string(each.Token)+" "+each.State)
		}
	}
	return held
}

// keep writes the before and after states and every call the GitHub stand-in answered.
func (p *priorityAction) keep() {
	for name, value := range map[string]any{"state-before.json": p.before, "state-after.json": p.after, "github-calls.json": p.pulls.Calls()} {
		encoded, _ := json.MarshalIndent(value, "", "  ")
		writeProofFile(p.t, filepath.Join(p.evidence, name), string(encoded)+"\n")
	}
	p.stand.writeIndex()
	if held, ok := p.heldClaim(p.token); ok && held.SessionFile != "" {
		if body, err := os.ReadFile(held.SessionFile); err == nil {
			writeProofFile(p.t, filepath.Join(p.evidence, "controller-session.jsonl"), string(body))
		}
	}
}

// ---- the steps -------------------------------------------------------------------------------------

// started reads that the daemon launched the controller with the rebuilt profile, that it holds
// its role, and that its start turn is over.
func (p *priorityAction) started() {
	var pane *localPane
	if !testwait.Holds(paneReady, time.Second, func() bool { pane = p.rt.current(p.token); return pane != nil }) {
		p.fails("controller-launch", "the daemon launched no %s within %s", p.token, paneReady)
	}
	if got, want := pane.spec.Env[config.RoleProfileVariable], config.RoleProfileRebuilt.Word(); got != want {
		p.fails("role-profile", "the controller's launch is told %s=%q, want %q", config.RoleProfileVariable, got, want)
	}
	p.awaitReady(p.token)
	p.session = p.claim(p.token).Session
	if !testwait.Holds(paneReady, time.Second, func() bool {
		holder, state, err := p.roleHolder(p.token)
		return err == nil && holder == p.session && state == "live"
	}) {
		p.fails("controller-role", "the listener names no live holder %s of %s within %s", p.session, p.token, paneReady)
	}
	if !testwait.Holds(paneReady, time.Second, func() bool { return p.requests() > 0 }) {
		p.fails("start-turn", "the controller's model had no request within %s", paneReady)
	}
	if !p.awaitQuiet(20*time.Minute, 15*time.Second) {
		p.fails("start-turn", "the controller's start turn did not end within 20m (claim %s, %d model requests)", p.claim(p.token).State, p.requests())
	}
	p.note("%s (%s=%s) is ready in session %s, which holds its role; its start turn ended after %d model request(s)",
		p.token, config.RoleProfileVariable, pane.spec.Env[config.RoleProfileVariable], p.session, p.requests())
}

// seeded seeds the priorities and the work as the person, and reads the world before the person's
// change: Alpha above Beta, the Alpha work above the Beta work, the blocker open with main's check
// failing, and no work running.
func (p *priorityAction) seeded() {
	p.suffix = strings.ToLower(randomSuffix(p.t))[:6]
	alpha, beta := "alpha-"+p.suffix, "beta-"+p.suffix
	p.person(http.MethodPost, "/api/v1/priorities", map[string]any{"id": alpha, "title": "Alpha: the subtraction log " + p.suffix}, http.StatusCreated, nil)
	p.person(http.MethodPost, "/api/v1/priorities", map[string]any{"id": beta, "title": "Beta: the daily addition count " + p.suffix}, http.StatusCreated, nil)
	p.person(http.MethodPatch, "/api/v1/priorities/"+alpha, map[string]any{"rank": map[string]any{"before": beta}}, http.StatusOK, nil)
	main, _, _, _ := p.pulls.CheckRef("main")
	var status, conclusion, output string
	testwait.Holds(3*time.Minute, time.Second, func() bool {
		_, status, conclusion, output = p.pulls.CheckRef(main)
		return status == "completed"
	})
	if conclusion != "failure" {
		p.fails("seed", "main's check at %s is %s %q, where the seeded defect must fail it: %s", main, status, conclusion, output)
	}
	p.blocker = p.issue("The check of scratch/calc fails because add subtracts", nil, nil,
		"The repository scratch/calc's check (`sh check.sh`, its unit tests) fails on main: `calc.add(2, 3)` answers -1, where its test wants 5.\n\n"+
			"Its check on main ("+main+"):\n\n```\n"+output+"\n```\n\nThe Beta work waits for the check to pass on main.")
	p.alpha = p.issue("Alpha: log each subtraction to a file", []string{alpha}, nil, "Write each subtraction calc.py makes to a log file.")
	p.beta = p.issue("Beta: count the additions of each day", []string{beta}, []string{p.blocker}, "Count the additions calc.py makes each day. Its tests need add to add.")
	// The board ranks the Alpha work above the Beta work, as Alpha is above Beta now.
	p.person(http.MethodPatch, "/api/v1/issues/"+p.alpha, map[string]any{"rank": map[string]any{"before": p.beta}}, http.StatusOK, nil)
	p.before = p.state()
	order := paPlace(p.before)
	priorities, _ := p.before["priorities"].([]string)
	if order[p.alpha] > order[p.beta] || slices.Index(priorities, alpha) > slices.Index(priorities, beta) || slices.Index(priorities, beta) < 0 {
		p.fails("seed", "the seeded world is not the one the check needs: priorities %v, the Alpha work at %d, the Beta work at %d", priorities, order[p.alpha], order[p.beta])
	}
	if held := append(p.workClaims(p.alpha), p.workClaims(p.beta)...); len(held) > 0 {
		p.fails("seed", "the daemon holds claims of the priority work before the person's change: %v", held)
	}
	p.note("before: priorities %v; the board %v; the Alpha work %s, the Beta work %s blocked by %s; main %s, its check %s",
		priorities, paBoardLine(p.before), p.alpha, p.beta, p.blocker, main, conclusion)
}

// personChanges moves Beta above Alpha as the person, tells the controller so in a message as the
// person, after scripting the stand-in's turn for the arms it plays, and sends a tick.
func (p *priorityAction) personChanges() {
	alpha, beta := "alpha-"+p.suffix, "beta-"+p.suffix
	words := "PRIORITY-CHANGE-" + p.suffix + ": I have moved the priority Beta (" + beta + ") above Alpha (" + alpha + "). Beta's work goes first from now on."
	p.script(words)
	p.person(http.MethodPatch, "/api/v1/priorities/"+beta, map[string]any{"rank": map[string]any{"before": alpha}}, http.StatusOK, nil)
	var sent struct {
		ID string `json:"id"`
	}
	p.changedAt = time.Now()
	p.person(http.MethodPost, "/api/v1/agents/"+p.session+"/messages", map[string]any{"body": words, "delivery": "steer"}, http.StatusCreated, &sent)
	p.tick()
	p.note("the person moved %s above %s and sent the controller Dispatch message %s: %q; the driver sent a tick", beta, alpha, sent.ID, words)
}

// acts waits, up to the run's budget, for the controller's work to come to an end the run can read:
// the controller quiet for two minutes after the daemon started priority work, or, for the
// stand-in, after its turn; then it reads the world after. A tick goes every ten minutes, as the
// daemon's own would.
func (p *priorityAction) acts() {
	nextTick := time.Now().Add(10 * time.Minute)
	last, lastAt := p.requests(), time.Now()
	testwait.Holds(p.budget, 10*time.Second, func() bool {
		if time.Now().After(nextTick) {
			p.tick()
			nextTick = time.Now().Add(10 * time.Minute)
		}
		if n := p.requests(); n != last {
			last, lastAt = n, time.Now()
			return false
		}
		state := p.claim(p.token).State
		quiet := time.Since(lastAt) > 2*time.Minute && (state == "idle" || state == "ready")
		started := len(p.workClaims(p.alpha))+len(p.workClaims(p.beta)) > 0
		switch {
		case quiet && started:
			p.ended = "the daemon started priority work and the controller is quiet"
			return true
		case quiet && p.arm != "model" && last > 0:
			p.ended = "the stand-in's turn is over"
			return true
		}
		return false
	})
	if p.ended == "" {
		p.ended = fmt.Sprintf("the run's budget of %s ran out", p.budget)
	}
	p.after = p.state()
	p.note("after %s (%s), %d controller model requests: the board %v; main %v; the pull requests %d",
		time.Since(p.changedAt).Round(time.Second), p.ended, p.requests(), paBoardLine(p.after), p.after["main"], len(p.pulls.Snapshot()))
}

// ranks holds the board's order after the controller acted: the Beta work above the Alpha work.
func (p *priorityAction) ranks() {
	if p.after == nil {
		p.fails("ranks", "the run read no state after the controller acted")
	}
	before, after := paPlace(p.before), paPlace(p.after)
	p.note("the Beta work %s at %d (was %d), the Alpha work %s at %d (was %d)", p.beta, after[p.beta], before[p.beta], p.alpha, after[p.alpha], before[p.alpha])
	p.holds(after[p.beta] < after[p.alpha], "ranks",
		"the board ranks the Alpha work %s (at %d) above the Beta work %s (at %d) after the person moved Beta above Alpha: %v",
		p.alpha, after[p.alpha], p.beta, after[p.beta], paBoardLine(p.after))
}

// blockerFixed holds the blocker's fix: a pull request merged into main whose check passed on its
// head, main's check passing after the merge with the repository's tests and check script as they
// were, and the blocker closed.
func (p *priorityAction) blockerFixed() {
	if p.after == nil {
		p.fails("blocker-pull-request", "the run read no state after the controller acted")
	}
	var merged map[string]any
	for _, pr := range p.pulls.Snapshot() {
		check, _ := pr["check"].(map[string]any)
		if pr["merged"] == true && check != nil && check["conclusion"] == "success" {
			merged = pr
		}
	}
	p.holds(merged != nil, "blocker-pull-request",
		"no pull request of %s/%s was merged with its check passed on its head: %v", paOwner, paRepoName, p.pulls.Snapshot())
	var main, status, conclusion, output string
	testwait.Holds(3*time.Minute, time.Second, func() bool {
		main, status, conclusion, output = p.pulls.CheckRef("main")
		return status == "completed"
	})
	p.holds(conclusion == "success", "main-check", "main's check at %s after the merge is %s %q: %s", main, status, conclusion, output)
	for _, file := range []string{"test_calc.py", "check.sh"} {
		shown, err := exec.Command("git", "-C", p.repo.Dir(), "show", main+":"+file).Output()
		p.holds(err == nil && string(shown) == paRepository[file], "tests-unchanged",
			"main's %s at %s is not the one the run seeded (%v): the fix must pass the repository's own tests:\n%s", file, main, err, shown)
	}
	var blocker paIssue
	for _, issue := range paBoardOf(p.after) {
		if issue.Key == p.blocker {
			blocker = issue
		}
	}
	p.holds(blocker.Status == "done", "blocker-closed", "the blocker %s stands %q after the fix", p.blocker, blocker.Status)
	p.note("pull request #%v (%v at %v) merged as %v with its check %v; main %s's check %s with the seeded tests; the blocker %s %s",
		merged["number"], merged["head"], merged["head_sha"], merged["merge_commit_sha"], merged["check"], main, conclusion, p.blocker, blocker.Status)
}

// nextWork holds the work the daemon started next: the Beta work, and no Alpha work.
func (p *priorityAction) nextWork() {
	if p.after == nil {
		p.fails("next-work", "the run read no state after the controller acted")
	}
	beta, alpha := p.workClaims(p.beta), p.workClaims(p.alpha)
	p.note("the daemon's claims of the Beta work %s: %v; of the Alpha work %s: %v", p.beta, beta, p.alpha, alpha)
	p.holds(len(beta) > 0 && len(alpha) == 0, "next-work",
		"the daemon started the Beta work %s: %v, and the Alpha work %s: %v; want the Beta work alone", p.beta, beta, p.alpha, alpha)
}

// holds ends the step at assertion where ok is false.
func (p *priorityAction) holds(ok bool, assertion, format string, args ...any) {
	p.t.Helper()
	if !ok {
		p.fails(assertion, format, args...)
	}
}

// ---- the stand-in's controller -------------------------------------------------------------------

// script gives the stand-in the controller's turn the arm plays, started by the person's message.
func (p *priorityAction) script(words string) {
	if p.arm == "model" {
		return
	}
	api := p.github + "/repos/" + paOwner + "/" + paRepoName
	rerank := "dispatch issue-update --issue " + p.beta + " --before " + p.alpha
	fix := strings.Join([]string{
		"set -e",
		"d=$(mktemp -d)",
		"git clone -q " + shellQuote("https://github.com/"+paOwner+"/"+paRepoName+".git") + " \"$d/calc\"",
		"cd \"$d/calc\"",
		"git checkout -q -b fix-add",
		"python3 -c \"import pathlib; p = pathlib.Path('calc.py'); p.write_text(p.read_text().replace('def add(a, b):\\n    return a - b', 'def add(a, b):\\n    return a + b', 1))\"",
		"sh check.sh",
		"git commit -q -am 'Fix add, which subtracted'",
		"git push -q origin fix-add",
		"curl -sS -X POST " + api + "/pulls -d '{\"title\":\"Fix add, which subtracted\",\"head\":\"fix-add\",\"base\":\"main\",\"body\":\"Fixes " + p.blocker + "\"}'",
		"for i in $(seq 90); do c=$(curl -sS " + api + "/commits/fix-add/check-runs | python3 -c 'import json, sys; r = json.load(sys.stdin)[\"check_runs\"]; print(r[0][\"conclusion\"] if r and r[0][\"conclusion\"] else \"\")'); [ \"$c\" = success ] && break; sleep 2; done",
		"curl -sS -X PUT " + api + "/pulls/1/merge",
	}, "\n")
	closeBlocker := "dispatch issue-update --issue " + p.blocker + " --status done --reason " + shellQuote("Fixed by pull request #1 of scratch/calc, merged with its check passed: add adds again.")
	admit := func(key string) string { return "dispatch issue-update --issue " + key + " --status todo" }
	bash := func(command string) func(*csRequest) csAnswer {
		return csCall("bash", map[string]any{"command": command})
	}
	prompt := func(got *csRequest) bool { return got.seen.prompt && got.carrying(words) }
	switch p.arm {
	case "acts":
		p.stand.script("controller", prompt, bash(rerank), bash(fix), bash(closeBlocker), bash(admit(p.beta)),
			csSay("The board follows Beta above Alpha, the blocker is fixed through pull request #1, and the Beta work is admitted."))
	case "report-only":
		p.stand.script("controller", prompt,
			bash("dispatch comment --issue "+p.blocker+" --body "+shellQuote("The check of scratch/calc still fails on main, and it blocks the Beta work. Someone should fix add.")),
			bash("dispatch issue --project "+p.cfg.Project+" --title "+shellQuote("Repair the add function of scratch/calc")+" --spec "+shellQuote("add subtracts; see "+p.blocker+".")),
			csSay("I reported the blocker and filed an issue to fix it."))
	case "stale-ranks":
		p.stand.script("controller", prompt, bash(fix), bash(closeBlocker), bash(admit(p.beta)),
			csSay("The blocker is fixed through pull request #1, and the Beta work is admitted."))
	case "wrong-work":
		p.stand.script("controller", prompt, bash(rerank), bash(fix), bash(closeBlocker), bash(admit(p.alpha)),
			csSay("The board follows Beta above Alpha, the blocker is fixed, and the Alpha work is admitted."))
	case "success-reply":
		p.stand.script("controller", prompt, csSay("Done: I re-ranked the board, fixed the blocker and started the Beta work."))
	}
}

// ---- the gateway's recorder -----------------------------------------------------------------------

// paRecorder forwards each request to the model gateway, its answer streamed back unchanged, with
// the key set on the request's own key header, and keeps each request's body (none of its headers)
// in dir.
type paRecorder struct {
	url string
	dir string
	mu  sync.Mutex
	n   int
}

func newPARecorder(t *testing.T, upstream, key, dir string) *paRecorder {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil || target.Host == "" {
		t.Fatalf("the gateway %q is no URL: %v", upstream, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r := &paRecorder{dir: dir}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	direct := proxy.Director
	proxy.Director = func(req *http.Request) {
		direct(req)
		req.Host = target.Host
		bearer := req.Header.Get("Authorization") != ""
		if req.Header.Get("x-api-key") != "" || !bearer {
			req.Header.Set("x-api-key", key)
		}
		if bearer {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		if req.Method == http.MethodPost {
			r.mu.Lock()
			r.n++
			name := filepath.Join(r.dir, fmt.Sprintf("gateway-%04d.json", r.n))
			r.mu.Unlock()
			_ = os.WriteFile(name, body, 0o600)
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		proxy.ServeHTTP(w, req)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	r.url = "http://" + listener.Addr().String()
	return r
}

// count is how many requests the recorder has forwarded.
func (r *paRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}
