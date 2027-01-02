//go:build e2e

package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/config/configtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const planGuidancePlanted = "Plant 4c1e: give each review to an agent of another model family."

type planGuidanceLive struct {
	*stepRecordsRig
	root     string
	guidance string
}

type planGuidanceCheck struct {
	name string
	run  func() (string, error)
}

func (g *planGuidanceLive) checks() []planGuidanceCheck {
	return []planGuidanceCheck{
		{"owner-has-guidance", g.ownerHasGuidance},
		{"worker-has-none", g.workerHasNone},
		{"settings-serve-the-key", g.settingsServeTheKey},
		{"check-config-names-it", g.checkConfigNamesIt},
	}
}

func (g *planGuidanceLive) composed(role claim.Role) (runtime.SpawnSpec, string, error) {
	spec := lastLaunch(g.t, g.rt, g.token(role))
	text, err := runtime.ComposePrompt(spec.Prompt)
	return spec, text, err
}

func (g *planGuidanceLive) ownerHasGuidance() (string, error) {
	spec, text, err := g.composed(claim.RoleArchitect)
	if err != nil {
		return "", fmt.Errorf("compose the architect's prompt: %w", err)
	}
	addressing := spec.Prompt.Addressing
	observed := fmt.Sprintf("the architect's launch reads guidance from %q and its composed prompt holds the planted text %d times and the addressing %d times",
		spec.Prompt.PlanGuidancePath, strings.Count(text, planGuidancePlanted), strings.Count(text, addressing))
	if want := filepath.Join(g.cfg.StateDir, config.PlanGuidanceFile); spec.Prompt.PlanGuidancePath != want {
		return observed, fmt.Errorf("the architect's launch reads the plan guidance from %q, want boot's copy %q", spec.Prompt.PlanGuidancePath, want)
	}
	data, err := os.ReadFile(spec.Prompt.PlanGuidancePath)
	if err != nil {
		return observed, err
	}
	guidance := strings.TrimRight(string(data), "\n")
	if strings.Count(text, guidance) != 1 || strings.Count(text, planGuidancePlanted) != 1 {
		return observed, errors.New("the architect's prompt does not hold the complete copy and the planted text once")
	}
	if addressing == "" || strings.Count(text, addressing) != 1 || strings.Index(text, guidance) < strings.Index(text, addressing)+len(addressing) {
		return observed, errors.New("the guidance does not stand after the launch's addressing")
	}
	return observed, nil
}

func (g *planGuidanceLive) workerHasNone() (string, error) {
	g.worker(claim.RolePlanner)
	spec, text, err := g.composed(claim.RolePlanner)
	if err != nil {
		return "", fmt.Errorf("compose the planner's prompt: %w", err)
	}
	observed := fmt.Sprintf("the planner's launch reads guidance from %q and its composed prompt holds the planted text %d times",
		spec.Prompt.PlanGuidancePath, strings.Count(text, planGuidancePlanted))
	if spec.Prompt.PlanGuidancePath != "" || strings.Contains(text, planGuidancePlanted) {
		return observed, errors.New("the planner's launch carries the plan guidance")
	}
	return observed, nil
}

func (g *planGuidanceLive) settingsServeTheKey() (string, error) {
	got := g.d.state().Settings.PlanGuidance
	observed := fmt.Sprintf("GET /legion/v1/state serves settings.plan_guidance %q", got)
	if got != g.guidance {
		return observed, fmt.Errorf("settings.plan_guidance is %q, want the guidance file %q", got, g.guidance)
	}
	return observed, nil
}

func (g *planGuidanceLive) checkConfigNamesIt() (string, error) {
	t := g.t
	t.Helper()
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	legion := buildProofLegion(t, g.root, dir)
	body := fmt.Sprintf(`project: DEMO
port: 13370
postgres_dsn: postgres://legion@127.0.0.1:1/legion
state_dir: %s
operator_token_file: ./operator-token
github_apps:
  implement: { app_id: "1", private_key: implement-test-key }
  review: { app_id: "2", private_key: review-test-key }
projects:
  DEMO: {}
dispatch_token_broker: true
nats_daemon_service_token_file: %s
%s`, stateDir, g.cfg.NatsDaemonServiceTokenFile, strings.Replace(configtest.Daemon, "/var/run/legion/DISPATCH_TOKEN", g.cfg.DispatchTokenFile, 1))
	if g.cfg.PlanGuidancePath != "" {
		body += "plan_guidance: " + g.cfg.PlanGuidancePath + "\n"
	}
	file := filepath.Join(dir, "legion.yaml")
	for name, contents := range map[string]string{file: body, filepath.Join(dir, "operator-token"): "operator-token\n"} {
		if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	running := testwait.Context(t)
	check := exec.CommandContext(running, legion, "config", "check", "--config", file)
	check.Env = append(os.Environ(), tmuxBootEnviron(stateDir, "XDG_STATE_HOME="+t.TempDir())...)
	var stdout, stderr bytes.Buffer
	check.Stdout, check.Stderr = &stdout, &stderr
	code := 0
	if err := check.Run(); err != nil {
		if running.Err() != nil {
			t.Fatalf("`legion config check` had not exited by the end of testwait's span and was killed: %v\n%s", err, strings.TrimSpace(stderr.String()))
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("run `legion config check`: %v", err)
		}
		code = exit.ExitCode()
	}
	want := "plan_guidance: " + g.guidance + " — each owner's system prompt carries this guidance after its addressing; Legion requires none of it"
	printed := slices.ContainsFunc(strings.Split(stdout.String(), "\n"), func(line string) bool { return strings.HasPrefix(line, "plan_guidance: ") })
	observed := fmt.Sprintf("`legion config check` exited %d and printed a plan_guidance line: %t", code, printed)
	if code != 0 {
		t.Fatalf("`legion config check` exited %d: %s", code, strings.TrimSpace(stderr.String()))
	}
	if !slices.Contains(strings.Split(stdout.String(), "\n"), want) {
		return observed, fmt.Errorf("`legion config check` printed no line %q:\n%s", want, stdout.String())
	}
	return observed + ": " + want, nil
}
