//go:build e2e

package tmux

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

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const sharedReviewEvidenceEnv = "LEGION_E2E_REVIEW_EVIDENCE"

func TestSharedReviewerInTmuxLive(t *testing.T) {
	t.Parallel()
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
		first, loc, conversation := p.spawn()
		p.observe("fresh", first, conversation, "local-edit")
		p.verify("round", "fresh")

		moved := p.workflow("advance").stdout
		moved = strings.TrimSpace(moved)
		if err := p.r.rt.Stop(testwait.Context(t), loc); err != nil {
			t.Fatal(err)
		}
		awaitGone(t, p.r.rt, loc, "the reviewer's suspend")
		p.r.runs.forget()
		again := p.r.ofGeneration(p.spec(moved), 2)
		again.ResumeSession = conversation
		loc2, err := p.r.rt.Resume(testwait.Context(t), &loc, again)
		if err != nil {
			t.Fatalf("Resume at B %s: %v", moved, err)
		}
		if resumed := p.r.awaitAgent(t, again.Claim); resumed != conversation {
			t.Fatalf("Resume changed the conversation %s to %s", conversation, resumed)
		}
		p.head = moved
		second := p.capture(loc2, conversation, "resumed")
		p.observe("resumed", second, conversation, "local-edit")
		p.verify("relaunch", "resumed", filepath.Join(p.evidence, "fresh"))
	})

	for _, control := range []struct{ name, diagnostic string }{
		{"neutral-cwd", "C53_CWD"},
		{"reviewer-git-filter", "C53_EXTERNAL_DIFF"},
		{"actual-B-recorded-A", "C53_HEAD"},
		{"edited-output-attributed-to-A", "C53_PROVENANCE"},
	} {
		t.Run(control.name, func(t *testing.T) {
			p := newSharedReviewProof(t, fixture, filepath.Join(evidence, control.name), source, control.name)
			if control.name == "actual-B-recorded-A" {
				p.workflow("advance")
			}
			launch, _, conversation := p.spawn()
			attribution := "local-edit"
			if control.name == "edited-output-attributed-to-A" {
				attribution = "recorded"
			}
			p.observe("fresh", launch, conversation, attribution)
			p.verify("control", "fresh", control.diagnostic)
		})
	}
}

type sharedReviewProof struct {
	t                       *testing.T
	r                       *rig
	fixture, evidence       string
	python                  string
	source, git, base, head string
	ws                      workspace.Workspace
	f                       fixturegit.Runner
	control                 string
}

func newSharedReviewProof(t *testing.T, fixture, evidence, source, control string, options ...func(*Options)) *sharedReviewProof {
	t.Helper()
	adjust := slices.Clone(options)
	if control == "neutral-cwd" {
		neutral := t.TempDir()
		adjust = append(adjust, func(opts *Options) {
			opts.Launchers[runtime.BackendClaude] = scriptedClaude(t, opts.StateDir, "/bin/sh", "-c", `cd "$1" && shift && exec "$@"`, "neutral-reviewer", neutral)
		})
	}
	pythonLinkDir, python := hosttool.LinkDir(t, "python3")
	paneDirs := []string{pythonLinkDir, rigPathMarker}
	filter := ""
	if control == "reviewer-git-filter" {
		filter = filepath.Join(evidence, "fixture-reviewer-filter")
		paneDirs = slices.Insert(paneDirs, 0, filter)
	}
	adjust = append(adjust, func(opts *Options) {
		opts.PaneEnv = map[string]string{"PATH": rigPaneEnvPath(opts.StateDir, paneDirs...)}
	})
	r := newRig(t, adjust...)
	p := &sharedReviewProof{t: t, r: r, fixture: fixture, evidence: evidence, python: python, source: source,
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
	if filter != "" {
		if err := os.MkdirAll(filter, 0o755); err != nil {
			t.Fatal(err)
		}
		body := "#!/bin/sh\nfor arg do\n  if [ \"$arg\" = --ext-diff ]; then\n    echo 'reviewer git: --ext-diff is not permitted' >&2\n    exit 97\n  fi\ndone\nexec " + shellprefix.Word(p.git) + " \"$@\"\n"
		if err := execfile.Write(filepath.Join(filter, "git"), []byte(body), 0o755); err != nil {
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
	return spec
}

func (p *sharedReviewProof) spawn() (sharedReviewLaunch, runtime.Locator, string) {
	p.t.Helper()
	spec := p.spec(p.head)
	if err := workerbin.Install(p.r.stateDir, p.r.legion, p.r.rt.paneLaunchPath(), paneuser.Modes{}); err != nil {
		p.t.Fatal(err)
	}
	loc, err := p.r.rt.Spawn(testwait.Context(p.t), spec)
	if err != nil {
		p.t.Fatalf("Spawn reviewer: %v", err)
	}
	conversation := p.r.awaitAgent(p.t, spec.Claim)
	(&agentruntest.Agent{ConfigDir: ClaudeConfigDir(p.r.stateDir, spec.Claim)}).Put(conversation, "a message")
	return p.capture(loc, conversation, "fresh"), loc, conversation
}

func (p *sharedReviewProof) capture(loc runtime.Locator, conversation, stage string) sharedReviewLaunch {
	p.t.Helper()
	pid := agentPid(p.t, loc)
	cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	if err != nil {
		p.t.Fatal(err)
	}
	report, err := json.Marshal(map[string]any{"sessionId": conversation, "resumed": stage == "resumed"})
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.evidence, stage+"-agent.json"), report, 0o644); err != nil {
		p.t.Fatal(err)
	}
	return sharedReviewLaunch{cwd: cwd, env: procEnviron(p.t, pid), sessionID: conversation, resumed: stage == "resumed"}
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
	argv := append([]string{p.python, filepath.Join(p.fixture, "verify.py"), mode, filepath.Join(p.evidence, stage)}, args...)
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
		t.Fatalf("%q in %s did not return before its testwait bound expired: %s", argv, dir, stderr.String())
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
