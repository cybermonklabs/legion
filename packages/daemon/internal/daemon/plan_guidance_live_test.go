//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	planGuidancePlanted     = "Plant 4c1e: give each review to an agent of another model family."
	planGuidanceEdited      = "Plant b271: choose a fresh tester after each implementation."
	planGuidanceDeployment = "Plant d80f: put the deployment instructions after the guidance."
)

type planGuidanceLive struct {
	*ownerStepsRig
	root     string
	guidance string
	runtime  *composingRuntime
}

//nolint:paralleltest // fixtureenv.Live restores the operator's explicit live-proof environment.
func TestPlanGuidanceControlLive(t *testing.T) {
	g := newPlanGuidanceLive(t, false)
	g.step("control-owner-has-none", func() {
		g.noGuidance(g.firstOwner())
		if _, err := os.Stat(g.copyPath()); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stat of unset plan guidance copy %q = %v, want file absent", g.copyPath(), err)
		}
		g.note("boot left no plan guidance copy")
	})
	g.step("control-worker-has-none", func() { g.noGuidance(g.launchPlanner()) })
	g.step("control-settings-omit-the-key", func() { g.settings("") })
	g.step("control-check-config-omits-it", g.checkConfig)
}

//nolint:paralleltest // fixtureenv.Live restores the operator's explicit live-proof environment.
func TestPlanGuidanceLive(t *testing.T) {
	g := newPlanGuidanceLive(t, true)
	var first claim.Token
	var firstPrompt string
	g.step("owner-has-guidance", func() {
		first = g.firstOwner()
		firstPrompt = g.ownerGuidance(first, planGuidancePlanted, planGuidanceEdited)
	})
	g.step("owner-after-edit-has-new-guidance", func() {
		writeInstructions(t, g.guidance, planGuidanceEdited+"\n")
		var next createdIssue
		g.person(http.MethodPost, "/api/v1/issues", map[string]string{
			"project": g.cfg.Project, "title": "Read the edited plan guidance",
		}, http.StatusCreated, &next)
		if next.Key == "" {
			t.Fatal("Dispatch returned no issue key for the next owner")
		}
		owner := g.d.spawn(api.SpawnRequest{Tree: next.Key, Issue: next.Key, Role: claim.RoleArchitect})
		g.ownerGuidance(owner, planGuidanceEdited, planGuidancePlanted)
		if got := g.runtime.prompt(first); got != firstPrompt {
			t.Fatalf("the already launched owner %s changed its system prompt", first)
		}
		if count, _ := boots(t, g.cfg); count != 1 {
			t.Fatalf("daemon boots = %d after launching %s, want 1", count, owner)
		}
		g.note("%s kept its original prompt and the daemon recorded one boot", first)
	})
	g.step("worker-has-none", func() { g.noGuidance(g.launchPlanner()) })
	g.step("settings-serve-the-key", func() { g.settings(g.guidance) })
	g.step("check-config-names-it", g.checkConfig)
}

func newPlanGuidanceLive(t *testing.T, guided bool) *planGuidanceLive {
	t.Helper()
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/plan-guidance.sh")
	root := liveCheckout(t)
	source := t.TempDir()
	guidance := filepath.Join(source, "guidance.md")
	if guided {
		writeInstructions(t, guidance, planGuidancePlanted+"\n")
		proof.cfg.PlanGuidancePath = guidance
	}
	proof.cfg.InstructionsPath = filepath.Join(source, "instructions.md")
	writeInstructions(t, proof.cfg.InstructionsPath, planGuidanceDeployment+"\n")
	dispatch := startHandoffDispatch(t, root)
	r := seededOwnerStepsRig(t, proof, dispatch.scratchDispatch, 1, config.Project{}, newStepRecordsGitHub(t))
	rt := newComposingRuntime(t)
	rt.InPod = true
	r.rt, r.built = rt.Runtime, &built{}
	o := fakeRuntime(rt, r.built)
	o.githubAPI = r.github.url
	o.workflowTokens = &workflowTokenRecorder{}
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	r.note("Dispatch %s, daemon project %s, issue %s, configured plan_guidance %q",
		dispatch.base, r.cfg.Project, r.key, r.cfg.PlanGuidancePath)
	return &planGuidanceLive{ownerStepsRig: r, root: root, guidance: guidance, runtime: rt}
}

func (g *planGuidanceLive) firstOwner() claim.Token {
	g.t.Helper()
	token := g.token(claim.RoleArchitect)
	g.awaitLaunch(token)
	return token
}

func (g *planGuidanceLive) launchPlanner() claim.Token {
	g.t.Helper()
	return g.d.spawn(api.SpawnRequest{Tree: g.key, Issue: g.key, Role: claim.RolePlanner})
}

func (g *planGuidanceLive) copyPath() string {
	return filepath.Join(g.cfg.StateDir, "plan-guidance.md")
}

func (g *planGuidanceLive) heading() string {
	return "# Plan guidance of this deployment (" + g.cfg.Project + ")"
}

func (g *planGuidanceLive) ownerGuidance(token claim.Token, want, absent string) string {
	t := g.t
	t.Helper()
	spec := lastLaunch(t, g.rt, token)
	if spec.Prompt.PlanGuidancePath != g.copyPath() {
		t.Fatalf("owner %s launched with guidance path %q, want state copy %q", token, spec.Prompt.PlanGuidancePath, g.copyPath())
	}
	text := g.runtime.prompt(token)
	if strings.Count(text, want) != 1 || strings.Contains(text, absent) || strings.Count(text, g.heading()) != 1 {
		t.Fatalf("owner %s's delivered system prompt holds wanted guidance %q %d times, unwanted guidance %q %d times, and the guidance heading %d times",
			token, want, strings.Count(text, want), absent, strings.Count(text, absent), strings.Count(text, g.heading()))
	}
	copyBytes, err := os.ReadFile(g.copyPath())
	if err != nil {
		t.Fatalf("read %s's state copy: %v", token, err)
	}
	guidance := strings.TrimRight(string(copyBytes), "\n")
	if !strings.HasPrefix(guidance, g.heading()+"\n\n") || !strings.HasSuffix(guidance, "\n\n"+want) || strings.Count(text, guidance) != 1 {
		t.Fatalf("owner %s's state copy %q holds %q, want the complete headed copy with %q in the delivered prompt once",
			token, g.copyPath(), guidance, want)
	}
	addressing := spec.Prompt.Addressing
	start := strings.Index(text, guidance)
	if addressing == "" || strings.Count(text, addressing) != 1 || strings.Index(text, addressing)+len(addressing) > start ||
		strings.Count(text, planGuidanceDeployment) != 1 || start+len(guidance) > strings.Index(text, planGuidanceDeployment) {
		t.Fatalf("owner %s's system prompt needs the copy between the launch addressing and deployment instructions", token)
	}
	g.note("%s received the state copy once between its addressing and deployment instructions, with %q", token, want)
	return text
}

func (g *planGuidanceLive) noGuidance(token claim.Token) {
	t := g.t
	t.Helper()
	spec := lastLaunch(t, g.rt, token)
	text := g.runtime.prompt(token)
	if spec.Prompt.Addressing == "" || strings.Count(text, spec.Prompt.Addressing) != 1 || strings.Count(text, planGuidanceDeployment) != 1 {
		t.Fatalf("%s's delivered system prompt needs its launch addressing and deployment instructions", token)
	}
	if spec.Prompt.PlanGuidancePath != "" || strings.Contains(text, g.heading()) ||
		strings.Contains(text, planGuidancePlanted) || strings.Contains(text, planGuidanceEdited) {
		t.Fatalf("%s's delivered system prompt carries plan guidance (launch path %q)", token, spec.Prompt.PlanGuidancePath)
	}
	g.note("%s received its system prompt without plan guidance", token)
}

func (g *planGuidanceLive) settings(want string) {
	t := g.t
	t.Helper()
	status, body := g.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET /legion/v1/state = %d: %s", status, body)
	}
	var state struct {
		Settings struct {
			Project      string          `json:"project"`
			PlanGuidance json.RawMessage `json:"plan_guidance"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the daemon state: %v", err)
	}
	if state.Settings.Project != g.cfg.Project {
		t.Fatalf("state settings serve project %q, want %q", state.Settings.Project, g.cfg.Project)
	}
	guidance := state.Settings.PlanGuidance
	if want == "" {
		if guidance != nil {
			t.Fatalf("state settings include plan_guidance %s, want the key absent", guidance)
		}
		g.note("GET /legion/v1/state omits settings.plan_guidance")
		return
	}
	var got string
	if err := json.Unmarshal(guidance, &got); err != nil || got != want {
		t.Fatalf("state settings plan_guidance = %s (%v), want configured source %q", guidance, err, want)
	}
	g.note("GET /legion/v1/state serves settings.plan_guidance %q", got)
}

func (g *planGuidanceLive) checkConfig() {
	t := g.t
	t.Helper()
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	legion := buildProofLegion(t, g.root, dir)
	body := fmt.Sprintf(`project: %s
port: 13370
postgres_dsn: postgres://legion@127.0.0.1:1/legion
state_dir: %q
operator_token_file: ./operator-token
github_apps:
  implement: { app_id: "1", private_key: implement-test-key }
  review: { app_id: "2", private_key: review-test-key }
projects:
  %s: {}
`, g.cfg.Project, stateDir, g.cfg.Project)
	if g.cfg.PlanGuidancePath != "" {
		body += fmt.Sprintf("plan_guidance: %q\n", g.guidance)
	}
	file := filepath.Join(dir, "legion.yaml")
	writeInstructions(t, file, body)
	writeInstructions(t, filepath.Join(dir, "operator-token"), "operator-token\n")
	check := exec.CommandContext(testwait.Context(t), legion, "config", "check", "--config", file)
	check.Env = append(os.Environ(), tmuxBootEnviron(stateDir, "XDG_STATE_HOME="+t.TempDir())...)
	var stderr bytes.Buffer
	check.Stderr = &stderr
	out, err := check.Output()
	if err != nil {
		t.Fatalf("legion config check: %v\n%s%s", err, out, stderr.String())
	}
	if !strings.HasPrefix(string(out), "Config OK: project="+g.cfg.Project+" ") {
		t.Fatalf("legion config check did not confirm the test project %s:\n%s", g.cfg.Project, out)
	}
	var lines []string
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, "plan_guidance:") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	var want []string
	if g.cfg.PlanGuidancePath != "" {
		want = []string{"plan_guidance: " + g.guidance + " — each owner's system prompt carries this guidance after its addressing; Legion requires none of it"}
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("legion config check plan_guidance lines = %q, want %q\n%s", lines, want, out)
	}
	g.note("legion config check exited 0 with plan_guidance lines %q", lines)
}
