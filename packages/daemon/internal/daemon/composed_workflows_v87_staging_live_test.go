//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// v-in-flight's continuation with real agents runs in staging through the one shared staging
// runner (scripts/e2e/staging-run.ts, cybermonklabs/legion#11748). v87StagingRunnerEnv names that
// runner by its absolute path in a checkout that holds it; the runner reads its own staging target
// and credentials (its STAGING_RUN_* settings) from the environment, which this step passes on
// unchanged. No staging project, host or credential is named here.
const (
	v87StagingRunnerEnv = "LEGION_E2E_COMPOSED_STAGING_RUNNER"
	// v87RealAgentNotRun is what a receipt says where the run names no runner; such a run stays
	// provisional and is never v-in-flight's pass.
	v87RealAgentNotRun = "real-agent step not run"
	// v87RealAgentRan is what a receipt says once the preserved session took its next step on the
	// candidate after the earlier release served the issue.
	v87RealAgentRan = "real-agent step ran: the preserved session took the next step after the upgrade"
	// v87StagingWatch bounds each runner watch, in seconds, under the runner's own limit (10800).
	v87StagingWatch = "3600"
)

// v87StagingCommands is each runner command the continuation takes, in the order it first takes it.
// The runner at #11748's 75dbf2a2 offers create, start, watch, capture and cleanup; daemon and upgrade
// are the commands the continuation needs it to add (scripts/e2e/docs/composed-workflows.md).
var v87StagingCommands = []string{"create", "daemon", "start", "watch", "capture", "upgrade", "cleanup"}

// v87RealAgentResult is what the early cohort's continuation came to, which every receipt of the run
// reports; empty where the cohort did not run.
var v87RealAgentResult string

// v87RealAgentStep continues one issue with real agents in staging across the upgrade: the earlier
// release serves a new staging issue until its implementer's step is open, the runner upgrades that
// daemon to the candidate while the step is open, and the same session must then end that step on
// the candidate. Where no runner is named, it answers v87RealAgentNotRun. A runner that lacks a
// command the continuation takes fails the run, naming each one, rather than passing without it.
func v87RealAgentStep(t *testing.T) string {
	t.Helper()
	runner := os.Getenv(v87StagingRunnerEnv)
	if runner == "" {
		v87RealAgentResult = v87RealAgentNotRun
		return v87RealAgentResult
	}
	if info, err := os.Stat(runner); !filepath.IsAbs(runner) || err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s must name the staging runner by its absolute path: %v", v87StagingRunnerEnv, err)
	}
	head := os.Getenv("LEGION_E2E_COMPOSED_HOLDS_HEAD")
	if len(head) != 40 {
		t.Fatal("the continuation upgrades staging to the candidate, which LEGION_E2E_COMPOSED_HOLDS_HEAD must name in full")
	}
	r := &v87StagingRun{t: t, runner: runner, dir: filepath.Join(t.TempDir(), "staging-run")}
	var missing []string
	for _, command := range v87StagingCommands {
		if !slices.Contains(r.commands(), command) {
			missing = append(missing, command)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("the staging runner offers %s and lacks %s, which the real-agent continuation takes",
			strings.Join(r.commands(), ", "), strings.Join(missing, ", "))
	}
	files := t.TempDir()
	spec := filepath.Join(files, "spec.md")
	if err := os.WriteFile(spec, []byte("# A change that one implementer makes in one step\n\n"+
		"Add a file `notes/continued.md` that says, in one sentence, that the work went on after the daemon was upgraded.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	created := r.run("create", "--case", "v-in-flight-continuation", "--spec-file", spec)
	r.run("daemon", "--release", v28ReleaseTag)
	r.run("start")
	var holder struct {
		Session string `json:"session"`
	}
	r.decode(r.run("watch", "--until-role", "implementer", "--timeout", v87StagingWatch), &holder)
	if !idPatternOf(holder.Session) {
		t.Fatalf("the earlier release's implementer of the staging issue holds no session: %+v", holder)
	}
	r.run("capture", "--label", "before-upgrade", "--session", holder.Session)
	if !r.stepOpen("before-upgrade", "implementer", holder.Session) {
		t.Fatal("the implementer's step had ended before the upgrade, so the upgrade did not meet it open")
	}
	r.run("upgrade", "--head", head, "--while-open", "implementer", "--session", holder.Session)
	var step struct {
		ID      string `json:"id"`
		Session string `json:"session"`
		Result  string `json:"result"`
	}
	r.decode(r.run("watch", "--until-role", "implementer", "--session", holder.Session, "--completed",
		"--after-capture", "before-upgrade", "--timeout", v87StagingWatch), &step)
	if step.Session != holder.Session || step.Result != "passed" {
		t.Fatalf("the preserved session did not end its step on the candidate: %+v", step)
	}
	r.run("capture", "--label", "after-upgrade", "--session", holder.Session)
	r.run("cleanup")
	// The staging records stay in the run's private evidence; the receipt names only what ran.
	composedCapture(t, "v87-staging-continuation.json", map[string]any{
		"runner_commands": v87StagingCommands, "earlier": v28ReleaseTag, "candidate": head,
		"created": json.RawMessage(created), "session": holder.Session, "step": step.ID, "private": true,
	})
	if err := os.CopyFS(filepath.Join(composedEvidence(t), "staging-run"), os.DirFS(r.dir)); err != nil {
		t.Fatalf("keep the staging run's captures: %v", err)
	}
	v87RealAgentResult = v87RealAgentRan
	return v87RealAgentResult
}

// v87StagingRun is one staging issue's run directory and the runner that drives it.
type v87StagingRun struct {
	t           *testing.T
	runner, dir string
	offered     []string
}

// commands is each command the runner's usage line offers.
func (r *v87StagingRun) commands() []string {
	r.t.Helper()
	if r.offered == nil {
		usage := r.exec("--help")
		line, _, _ := strings.Cut(strings.TrimSpace(string(usage)), "\n")
		name, rest, _ := strings.Cut(line, " ")
		if !strings.HasSuffix(name, "staging-run.ts") {
			r.t.Fatalf("%s is not the staging runner: its usage is %q", v87StagingRunnerEnv, line)
		}
		list, _, _ := strings.Cut(rest, " ")
		r.offered = strings.Split(list, "|")
	}
	return r.offered
}

// run runs one runner command on the run's directory and answers the JSON line it prints last.
func (r *v87StagingRun) run(command string, args ...string) []byte {
	r.t.Helper()
	out := bytes.TrimSpace(r.exec(append([]string{command, "--run-dir", r.dir}, args...)...))
	if i := bytes.LastIndexByte(out, '\n'); i >= 0 {
		out = out[i+1:]
	}
	if !json.Valid(out) {
		r.t.Fatalf("staging runner %s printed no JSON result", command)
	}
	return out
}

func (r *v87StagingRun) exec(args ...string) []byte {
	r.t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		r.t.Fatalf("the staging runner runs under bun: %v", err)
	}
	cmd := exec.CommandContext(testwait.Context(r.t), bun, append([]string{r.runner}, args...)...)
	cmd.Dir = filepath.Dir(r.runner)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		r.t.Fatalf("staging runner %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes()
}

func (r *v87StagingRun) decode(body []byte, into any) {
	r.t.Helper()
	if err := json.Unmarshal(body, into); err != nil {
		r.t.Fatalf("decode the staging runner's result: %v", err)
	}
}

// stepOpen is whether the capture label's steps read holds role's step in session with no end.
func (r *v87StagingRun) stepOpen(label, role, session string) bool {
	r.t.Helper()
	body, err := os.ReadFile(filepath.Join(r.dir, "snapshots", label, "steps.json"))
	if err != nil {
		r.t.Fatalf("read the %s capture's steps: %v", label, err)
	}
	var steps struct {
		Tasks []struct {
			Steps []struct {
				Role    string `json:"role"`
				Session string `json:"session"`
				EndedAt string `json:"ended_at"`
			} `json:"steps"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(body, &steps); err != nil {
		r.t.Fatalf("decode the %s capture's steps: %v", label, err)
	}
	for _, task := range steps.Tasks {
		for _, step := range task.Steps {
			if step.Role == role && step.Session == session && step.EndedAt == "" {
				return true
			}
		}
	}
	return false
}

// v87StagingID is the staging runner's own pattern of a session id (staging-run.ts's idPattern).
var v87StagingID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func idPatternOf(id string) bool { return v87StagingID.MatchString(id) }
