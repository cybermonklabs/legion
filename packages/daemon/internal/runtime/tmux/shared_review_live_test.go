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

	"github.com/cybermonklabs/legion/packages/envoy/hosttool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/workerbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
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
		first, loc, registration := p.spawn()
		p.observe("fresh", first, registration.SessionID, "local-edit")
		p.verify("round", "fresh")

		moved := p.workflow("advance").stdout
		moved = strings.TrimSpace(moved)
		if err := p.r.rt.Stop(testwait.Context(t), loc); err != nil {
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
			launch, _, registration := p.spawn()
			attribution := "local-edit"
			if control.name == "edited-output-attributed-to-A" {
				attribution = "recorded"
			}
			p.observe("fresh", launch, registration.SessionID, attribution)
			p.verify("control", "fresh", control.diagnostic)
		})
	}

	t.Run("real-omp-resume-directory", func(t *testing.T) {
		omp := testbin.OMP(t)
		for _, recorded := range []string{resumeDirectoryRetiredClone, resumeDirectoryFormerWorkspace} {
			t.Run(recorded, func(t *testing.T) {
				resumeDirectoryProof(t, fixture, filepath.Join(evidence, "resume-directory", recorded), source, omp, recorded)
			})
		}
	})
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
			ordinary := opts.Launchers[runtime.BackendOmp].(ompLauncher)
			opts.Launchers[runtime.BackendOmp] = NewOmpLauncher([]string{"/bin/sh", "-c", `cd "$1" && shift && exec "$@"`, "neutral-reviewer", neutral}, ordinary.invocation)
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

func (p *sharedReviewProof) spawn() (sharedReviewLaunch, runtime.Locator, claim.RegisterRequest) {
	p.t.Helper()
	spec := p.spec(p.head)
	if err := workerbin.Install(p.r.stateDir, p.r.legion, p.r.rt.paneLaunchPath(), paneuser.Modes{}); err != nil {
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

const (
	resumeDirectoryRetiredClone    = "retired-review-clone"
	resumeDirectoryFormerWorkspace = "former-workspace"
)

var resumeDirectoryFormer = ghrepo.MustParse("acme-former/gadgets")

var dropResumeInCWD = []string{"/bin/sh", "-c", `for word do shift; [ "$word" = --resume-in-cwd ] || set -- "$@" "$word"; done; exec "$@"`, "drop-resume-in-cwd"}

func recordSession(dir, id string) []string {
	return []string{"/bin/sh", "-c", `cd "$1" && id=$2 && shift 2 && agent=$1 && shift && exec "$agent" --session-id "$id" "$@"`, "record-session", dir, id}
}

func newSessionID(t *testing.T) string {
	t.Helper()
	h := randomHex(t, 16)
	return h[0:8] + "-" + h[8:12] + "-4" + h[13:16] + "-8" + h[17:20] + "-" + h[20:32]
}

func realOmp(omp string, prefix []string) func(*Options) {
	return func(opts *Options) {
		opts.Launchers[runtime.BackendOmp] = NewOmpLauncher(prefix, shellprefix.Word(omp))
		opts.Environ = append(slices.DeleteFunc(slices.Clone(opts.Environ), func(entry string) bool {
			return strings.HasPrefix(entry, "OMP_PROFILE=") || strings.HasPrefix(entry, "PI_PROFILE=")
		}), "OMP_PROFILE=legion")
	}
}

func resumeDirectoryProof(t *testing.T, fixture, evidence, source, omp, recorded string) {
	p := newSharedReviewProof(t, fixture, evidence, source, "", realOmp(omp, nil))
	home := ""
	for _, entry := range p.r.environ {
		if value, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = value
		}
	}
	testbin.OMPHome(t, omp, home)
	testbin.WriteOMPProfile(t, home,
		"providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n"+
			"    apiKey: unused\n    models:\n      - id: resume-test\n        name: Resume test\n",
		"modelRoles:\n  default: operator/resume-test\n")
	spec := p.realOmpSpec()
	var x string
	switch recorded {
	case resumeDirectoryRetiredClone:
		dir, err := workspace.ReviewLocation(p.r.stateDir, ghrepo.MustParse("acme/widgets"), "LEGION-15")
		if err != nil {
			t.Fatal(err)
		}
		x = dir
	case resumeDirectoryFormerWorkspace:
		former, err := workspace.Location(p.r.stateDir, resumeDirectoryFormer, "LEGION-15")
		if err != nil {
			t.Fatal(err)
		}
		x, spec.Repository = former.Dir, resumeDirectoryFormer
	default:
		t.Fatalf("no recorded directory %q", recorded)
	}
	if err := os.MkdirAll(filepath.Dir(x), 0o755); err != nil {
		t.Fatal(err)
	}
	p.f.Run(p.ws.Clone, p.git, "worktree", "add", "--quiet", "--detach", x, p.head)
	x, w := physicalDir(t, x), physicalDir(t, p.ws.Dir)
	id := newSessionID(t)
	recorder := p.r.newRuntime(realOmp(omp, recordSession(x, id)))
	if err := workerbin.Install(p.r.stateDir, p.r.legion, recorder.paneLaunchPath(), paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	loc, err := recorder.Spawn(testwait.Context(t), spec)
	if err != nil {
		t.Fatalf("Spawn the reviewer that records its session in %s: %v", x, err)
	}
	saved := p.askOmp(loc, 0, "recorded", x, omp)
	if saved.WorkingDir != x || saved.Pwd != x || saved.Head != p.head || saved.SessionID != id || saved.SessionFile == "" {
		t.Fatalf("the recording reviewer answered %+v; want session %s in %s at %s", saved, id, x, p.head)
	}
	p.suspend(recorder, loc, "the recording reviewer")
	if header := sessionHeaderCwd(t, saved.SessionFile); header != x {
		t.Fatalf("the recorded session %s names the directory %q; want %s", saved.SessionFile, header, x)
	}
	prev, after := loc, saved.sequence
	control := p.r.newRuntime(realOmp(omp, dropResumeInCWD))
	for _, tc := range []struct {
		stage   string
		rt      *Runtime
		byID    bool
		flagged bool
	}{
		{"control-without-resume-in-cwd", control, false, false},
		{"resumed-by-file", p.r.rt, false, true},
		{"resumed-by-id", p.r.rt, true, true},
	} {
		spec := p.realOmpSpec()
		if tc.byID {
			spec.ResumeSession = saved.SessionID
		} else {
			spec.ResumeSessionFile = saved.SessionFile
		}
		loc, err := tc.rt.Resume(testwait.Context(t), &prev, spec)
		if err != nil {
			t.Fatalf("%s: Resume from %s: %v", tc.stage, w, err)
		}
		got := p.askOmp(loc, after, tc.stage, x, omp)
		want := w
		if !tc.flagged {
			want = x
		}
		resume := "--resume=" + saved.SessionFile
		at := slices.Index(got.Cmdline, resume)
		switch {
		case got.WorkingDir != want || got.Pwd != want || got.ProcCwd != want:
			t.Fatalf("%s: the resumed agent's bash ran in %q (pwd %q) and /proc gives %q; want %s", tc.stage, got.WorkingDir, got.Pwd, got.ProcCwd, want)
		case got.Workspace != p.ws.Dir || got.Head != p.head:
			t.Fatalf("%s: the resumed agent is told LEGION_WORKSPACE %q and reads HEAD %q; want %s at the recorded %s", tc.stage, got.Workspace, got.Head, p.ws.Dir, p.head)
		case got.SessionID != saved.SessionID:
			t.Fatalf("%s: the resumed agent runs session %q; want the recorded %s", tc.stage, got.SessionID, saved.SessionID)
		case !got.RecordedPresent:
			t.Fatalf("%s: the recorded directory %s is gone, so the resume proves nothing of a directory that exists", tc.stage, x)
		case at < 0:
			t.Fatalf("%s: the agent's command line %q names no %s", tc.stage, got.Cmdline, resume)
		case tc.flagged && (at+1 >= len(got.Cmdline) || got.Cmdline[at+1] != "--resume-in-cwd"):
			t.Fatalf("%s: the agent's command line %q does not follow %s with --resume-in-cwd", tc.stage, got.Cmdline, resume)
		case !tc.flagged && (slices.Contains(got.Cmdline, "--resume-in-cwd") || !strings.Contains(strings.Join(got.PaneCommand, " "), "--resume-in-cwd")):
			t.Fatalf("%s: the agent's command line is %q and its pane's %q; want the runtime's --resume-in-cwd in the pane's and the prefix to have taken it out of the agent's", tc.stage, got.Cmdline, got.PaneCommand)
		}
		p.suspend(tc.rt, loc, tc.stage)
		prev, after = loc, got.sequence
		t.Logf("PASS resume-directory %s %s: session %s recorded in %s ran in %s at %s", recorded, tc.stage, saved.SessionID, x, got.WorkingDir, got.Head)
	}
}

func (p *sharedReviewProof) realOmpSpec() runtime.SpawnSpec {
	p.t.Helper()
	spec := p.spec(p.head)
	spec.Env["AWS_EC2_METADATA_DISABLED"] = "true"
	return spec
}

type resumeDirectoryAnswer struct {
	Stage           string   `json:"stage"`
	Recorded        string   `json:"recordedDirectory"`
	RecordedPresent bool     `json:"recordedDirectoryPresent"`
	Workspace       string   `json:"legionWorkspace"`
	WorkingDir      string   `json:"bashWorkingDir"`
	Pwd             string   `json:"pwd"`
	Head            string   `json:"head"`
	Output          string   `json:"bashOutput"`
	SessionID       string   `json:"sessionId"`
	SessionFile     string   `json:"sessionFile"`
	Pid             int      `json:"pid"`
	ProcCwd         string   `json:"procCwd"`
	Cmdline         []string `json:"procCmdline"`
	PaneCommand     []string `json:"paneCommand"`
	sequence        uint64
}

func (p *sharedReviewProof) askOmp(loc runtime.Locator, after uint64, stage, recorded, omp string) resumeDirectoryAnswer {
	t := p.t
	t.Helper()
	var conn *stubConn
	testwait.Eventually(t, "the shim of the "+stage+" pane to connect", func() bool {
		p.r.stream.mu.Lock()
		defer p.r.stream.mu.Unlock()
		c, ok := p.r.stream.conns[loc.Claim]
		if !ok || c.seq <= after {
			return false
		}
		select {
		case <-c.done:
			return false
		default:
			conn = c
			return true
		}
	})
	ctx := testwait.Context(t)
	bash, err := conn.request(ctx, func(id string) shimwire.Frame {
		frame, _ := json.Marshal(map[string]string{"type": "bash", "id": id, "command": "pwd -P; git rev-parse HEAD"})
		return shimwire.Raw{Type: "bash", JSON: frame}
	})
	if err != nil {
		t.Fatalf("%s: the agent's bash command: %v", stage, err)
	}
	var ran struct {
		WorkingDir string `json:"workingDir"`
		Output     string `json:"output"`
		ExitCode   int    `json:"exitCode"`
	}
	if err := json.Unmarshal(bash.Data, &ran); err != nil || ran.ExitCode != 0 {
		t.Fatalf("%s: the agent's bash command answered %s (%v)", stage, bash.Data, err)
	}
	state, err := conn.request(ctx, func(id string) shimwire.Frame { return shimwire.GetState{ID: id} })
	if err != nil {
		t.Fatalf("%s: the agent's get_state: %v", stage, err)
	}
	var held struct {
		SessionFile string `json:"sessionFile"`
		SessionID   string `json:"sessionId"`
	}
	if err := json.Unmarshal(state.Data, &held); err != nil {
		t.Fatalf("%s: the agent's get_state answered %s: %v", stage, state.Data, err)
	}
	answer := resumeDirectoryAnswer{Stage: stage, Recorded: recorded, WorkingDir: ran.WorkingDir, Output: ran.Output,
		SessionID: held.SessionID, SessionFile: held.SessionFile, sequence: conn.seq}
	if lines := strings.Split(strings.TrimSpace(ran.Output), "\n"); len(lines) == 2 {
		answer.Pwd, answer.Head = strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])
	}
	answer.Pid = descendant(t, panePid(t, loc), filepath.Base(omp))
	if answer.ProcCwd, err = os.Readlink(fmt.Sprintf("/proc/%d/cwd", answer.Pid)); err != nil {
		t.Fatal(err)
	}
	answer.Cmdline, answer.PaneCommand = procCmdline(answer.Pid), procCmdline(panePid(t, loc))
	answer.Workspace = procEnviron(t, answer.Pid)["LEGION_WORKSPACE"]
	if info, err := os.Stat(recorded); err == nil && info.IsDir() {
		answer.RecordedPresent = true
	}
	raw, err := json.MarshalIndent(answer, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.evidence, stage+".json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return answer
}

func (p *sharedReviewProof) suspend(rt *Runtime, loc runtime.Locator, what string) {
	p.t.Helper()
	if err := rt.Stop(testwait.Context(p.t), loc); err != nil {
		p.t.Fatalf("Stop %s: %v", what, err)
	}
	awaitGone(p.t, rt, loc, what+"'s suspend")
}

func sessionHeaderCwd(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		var entry struct {
			Type string `json:"type"`
			Cwd  string `json:"cwd"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Type == "session" {
			return entry.Cwd
		}
	}
	t.Fatalf("the session file %s holds no session header", file)
	return ""
}

func physicalDir(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
