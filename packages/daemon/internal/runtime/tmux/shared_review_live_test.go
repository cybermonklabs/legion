//go:build e2e

package tmux

// The tmux arm uses the real private server, Spawn and Resume. Every observation command runs
// through sharedReviewCommand with the pane agent's captured cwd/environment. The pod arm runs
// the same fixture and verifier through as_role; neither arm has a separate acceptance rule.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const sharedReviewEvidenceEnv = "LEGION_E2E_REVIEW_EVIDENCE"

func TestSharedReviewerInTmuxLive(t *testing.T) {
	evidence := os.Getenv(sharedReviewEvidenceEnv)
	source := os.Getenv("LEGION_E2E_REVIEW_SOURCE")
	if evidence == "" || len(source) != 40 {
		t.Fatalf("%s and LEGION_E2E_REVIEW_SOURCE must name the durable evidence directory and source commit", sharedReviewEvidenceEnv)
	}
	fixture, err := filepath.Abs("../../../../../scripts/e2e/testdata/shared-review")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("writable-fresh-and-resumed", func(t *testing.T) {
		p := newSharedReviewProof(t, fixture, filepath.Join(evidence, "positive"), source, "")
		first, loc, registration := p.spawn()
		p.observe("fresh", first, registration.SessionID, "local-edit")
		p.verify("round", "fresh")

		// The scratch-worktree observation has already proved the issue edit survived. Only now
		// replace the test-owned program and commit B normally, moving the actual checkout HEAD.
		moved := p.workflow("advance").stdout
		moved = strings.TrimSpace(moved)
		if err := p.r.rt.Suspend(testwait.Context(t), loc); err != nil {
			t.Fatal(err)
		}
		awaitGone(t, p.r.rt, loc, "the reviewer's suspend")
		again := p.spec(moved)
		again.ResumeSessionFile = registration.OmpSessionFile
		loc2, err := p.r.rt.Resume(testwait.Context(t), &loc, again)
		if err != nil {
			t.Fatalf("Resume at B %s: %v", moved, err)
		}
		resumed := p.r.daemon.awaitReady(t, again.BootToken)
		if resumed.SessionID != registration.SessionID {
			t.Fatalf("Resume changed session %s to %s", registration.SessionID, resumed.SessionID)
		}
		p.head = moved
		second := p.capture(loc2, resumed, "resumed")
		p.observe("resumed", second, resumed.SessionID, "local-edit")
		p.verify("relaunch", "resumed", filepath.Join(p.evidence, "fresh"))
	})

	// Isolated, real reviewer launches reproduce the old launch/tool behavior. A control passes
	// only if the identical verifier reports its intended diagnostic and no other failed check.
	for _, control := range []struct{ name, diagnostic string }{
		{"neutral-cwd", "C53_CWD"},
		{"reviewer-git-filter", "C53_EXTERNAL_DIFF"},
		{"actual-B-recorded-A", "C53_HEAD"},
		{"edited-output-attributed-to-A", "C53_PROVENANCE"},
	} {
		t.Run(control.name, func(t *testing.T) {
			p := newSharedReviewProof(t, fixture, filepath.Join(evidence, control.name), source, control.name)
			if control.name == "actual-B-recorded-A" {
				p.workflow("advance") // Keep p.head/task at A; move the real fixture checkout to B.
			}
			launch, _, registration := p.spawn()
			attribution := "local-edit"
			if control.name == "edited-output-attributed-to-A" {
				attribution = "recorded"
			}
			p.observe("fresh", launch, registration.SessionID, attribution)
			p.verify("control", "fresh", control.diagnostic)
		})
	}
}

type sharedReviewProof struct {
	t                       *testing.T
	r                       *rig
	fixture, evidence       string
	source, git, base, head string
	ws                      workspace.Workspace
	f                       fixturegit.Runner
	control                 string
}

func newSharedReviewProof(t *testing.T, fixture, evidence, source, control string) *sharedReviewProof {
	t.Helper()
	var adjust []func(*Options)
	if control == "neutral-cwd" {
		neutral := t.TempDir()
		adjust = append(adjust, func(opts *Options) {
			ordinary := opts.Launchers[runtime.BackendOmp].(ompLauncher)
			opts.Launchers[runtime.BackendOmp] = NewOmpLauncher([]string{"/bin/sh", "-c", `cd "$1" && shift && exec "$@"`, "neutral-reviewer", neutral}, ordinary.invocation)
		})
	}
	r := newRig(t, adjust...)
	p := &sharedReviewProof{t: t, r: r, fixture: fixture, evidence: evidence, source: source,
		git: fixturegit.CompiledGit(t), f: fixturegit.Isolated(t, t.TempDir()), control: control}
	var err error
	p.ws, err = workspace.Location(r.stateDir, ghrepo.MustParse("acme/widgets"), "LEGION-15")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{p.ws.Clone, filepath.Dir(p.ws.Dir), evidence} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	initArgv := fixturegit.InitWorkTree("", "main")
	initArgv[0] = p.git
	p.f.Run(p.ws.Clone, initArgv...)
	sharedReviewCommand(t, p.ws.Clone, p.f.Env, "bash", filepath.Join(fixture, "proof.sh"), "init", evidence).ok(t, "fixture base/A commits")
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(evidence, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	p.base, p.head = read("base"), read("head")
	p.f.Run(p.ws.Clone, p.git, "worktree", "add", "--quiet", "--detach", p.ws.Dir, p.head)
	return p
}

func (p *sharedReviewProof) spec(head string) runtime.SpawnSpec {
	p.t.Helper()
	spec := p.r.spec("LEGION-15", "LEGION-15", claim.RoleReviewer)
	spec.Repository, spec.DefaultBranch = ghrepo.MustParse("acme/widgets"), "main"
	spec.ReviewHead, spec.ReviewBase = head, p.base
	spec.Env[workspace.ReviewHeadEnv], spec.Env[workspace.ReviewBaseEnv] = head, p.base
	spec.Env[workspace.ReviewGitExecEnv] = p.git
	spec.Env["TMPDIR"] = p.r.dir
	if p.control == "reviewer-git-filter" {
		bin := filepath.Join(p.evidence, "restored-reviewer-filter")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			p.t.Fatal(err)
		}
		body := "#!/bin/sh\nfor arg do\n  if [ \"$arg\" = --ext-diff ]; then\n    echo 'reviewer git: --ext-diff is not permitted' >&2\n    exit 97\n  fi\ndone\nexec " + shellprefix.Word(p.git) + " \"$@\"\n"
		if err := execfile.Write(filepath.Join(bin, "git"), []byte(body), 0o755); err != nil {
			p.t.Fatal(err)
		}
		spec.Env["PATH"] = bin + ":" + spec.Env["PATH"]
	}
	return spec
}

func (p *sharedReviewProof) spawn() (sharedReviewLaunch, runtime.Locator, claim.RegisterRequest) {
	p.t.Helper()
	spec := p.spec(p.head)
	if err := workerbin.Install(p.r.stateDir, p.r.legion, spec.Env["PATH"]); err != nil {
		p.t.Fatal(err)
	}
	loc, err := p.r.rt.Spawn(testwait.Context(p.t), spec)
	if err != nil {
		p.t.Fatalf("Spawn reviewer: %v", err)
	}
	registration := p.r.daemon.awaitReady(p.t, spec.BootToken)
	return p.capture(loc, registration, "fresh"), loc, registration
}

func (p *sharedReviewProof) capture(loc runtime.Locator, registration claim.RegisterRequest, stage string) sharedReviewLaunch {
	p.t.Helper()
	pid := descendant(p.t, panePid(p.t, loc), "omp")
	cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	if err != nil {
		p.t.Fatal(err)
	}
	// Keep the stand-in's actual session/argv, including --resume, beside the role observations.
	report, err := os.ReadFile(filepath.Join(cwd, fmt.Sprintf("standin-%d.json", pid)))
	if err != nil {
		p.t.Fatal(err)
	}
	var agent struct {
		SessionID string `json:"sessionId"`
		Resumed   bool   `json:"resumed"`
	}
	if err := json.Unmarshal(report, &agent); err != nil {
		p.t.Fatal(err)
	}
	if agent.SessionID != registration.SessionID || agent.Resumed != (stage == "resumed") {
		p.t.Fatalf("%s agent session=%s resumed=%v; registration=%s", stage, agent.SessionID, agent.Resumed, registration.SessionID)
	}
	if err := os.WriteFile(filepath.Join(p.evidence, stage+"-agent.json"), report, 0o644); err != nil {
		p.t.Fatal(err)
	}
	return sharedReviewLaunch{cwd: cwd, env: procEnviron(p.t, pid), sessionID: agent.SessionID, resumed: agent.Resumed}
}

func (p *sharedReviewProof) workflow(action string) sharedReviewRun {
	p.t.Helper()
	return sharedReviewCommand(p.t, p.ws.Dir, p.f.Env, "bash", filepath.Join(p.fixture, "proof.sh"), action).ok(p.t, "test-owned fixture "+action)
}

func (p *sharedReviewProof) observe(stage string, launch sharedReviewLaunch, session, attribution string) {
	p.t.Helper()
	result := sharedReviewCommand(p.t, launch.cwd, launch.environ(), "bash", filepath.Join(p.fixture, "proof.sh"), "observe",
		filepath.Join(p.evidence, stage), p.ws.Dir, p.head, p.base, p.source, "runner-host", "tmux/"+p.control, stage, session, attribution)
	result.ok(p.t, "reviewer observations (a setup failure is not negative-control evidence)")
	mode := "fresh"
	if launch.resumed {
		mode = "resumed"
	}
	for name, value := range map[string]string{"agent-session": launch.sessionID, "agent-mode": mode} {
		if err := os.WriteFile(filepath.Join(p.evidence, stage, name), []byte(value+"\n"), 0o644); err != nil {
			p.t.Fatal(err)
		}
	}
}

func (p *sharedReviewProof) verify(mode, stage string, args ...string) {
	p.t.Helper()
	argv := append([]string{"python3", filepath.Join(p.fixture, "verify.py"), mode, filepath.Join(p.evidence, stage)}, args...)
	result := sharedReviewCommand(p.t, p.ws.Dir, p.f.Env, argv...)
	if err := os.WriteFile(filepath.Join(p.evidence, stage+"-verifier.log"), []byte(result.stdout+result.stderr), 0o644); err != nil {
		p.t.Fatal(err)
	}
	p.t.Log(result.stdout)
	result.ok(p.t, "shared evidence verifier: "+result.stdout)
}

type sharedReviewLaunch struct {
	env       map[string]string
	cwd       string
	sessionID string
	resumed   bool
}

func (l sharedReviewLaunch) environ() []string {
	var env []string
	for _, name := range slices.Sorted(maps.Keys(l.env)) {
		env = append(env, name+"="+l.env[name])
	}
	return env
}

type sharedReviewRun struct {
	stdout, stderr string
	code           int
}

func (r sharedReviewRun) ok(t *testing.T, what string) sharedReviewRun {
	t.Helper()
	if r.code != 0 {
		t.Fatalf("%s exited %d: %s", what, r.code, r.stderr)
	}
	return r
}

// sharedReviewCommand runs argv in dir under env alone, in a process group killed at the test's
// deadline. In particular, it never substitutes the test harness environment for the agent's.
func sharedReviewCommand(t *testing.T, dir string, env []string, argv ...string) sharedReviewRun {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("%q in %s did not return before the test's deadline: %s", argv, dir, stderr.String())
	}
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("%q in %s: %v", argv, dir, err)
		}
		code = exit.ExitCode()
	}
	return sharedReviewRun{stdout: stdout.String(), stderr: stderr.String(), code: code}
}
