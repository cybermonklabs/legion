//go:build e2e

package tmux

// The tmux arm uses the real private server, Spawn and Resume. Every observation command runs
// through sharedReviewCommand with the pane agent's captured cwd/environment. The pod arm runs
// the same fixture and verifier through as_role; neither arm has a separate acceptance rule.
// The resume-directory arm runs the pinned Oh My Pi in its panes instead of the stand-in, and
// reads where each resumed session runs from that agent's own bash command and from /proc
// (resumeDirectoryProof).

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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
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

	// The pinned Oh My Pi itself, in real worker-shim panes and with no stand-in agent: a reviewer
	// session recorded in a directory that still exists, resumed from the issue workspace through
	// the runtime's Resume, runs in LEGION_WORKSPACE at the recorded commit, and the control whose
	// launch prefix takes --resume-in-cwd out of the same launch runs in the recorded directory.
	// Each recorded directory has a rig of its own (resumeDirectoryProof).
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
	// proof.sh starts python3 by name in the agent's environment, whose HOME is the rig's, and a
	// mise shim of python3 refuses to run under another HOME. So every pane's PATH holds, where an
	// operator puts a directory of their own (the `runtime.tmux.pane_env` PATH), a directory whose
	// one entry is python3, a link to the program hosttool.Path names in this process's environment.
	python, err := hosttool.Path("python3")
	if err != nil {
		t.Fatalf("the reviewer's observations and the shared evidence verifier run python3: %v", err)
	}
	hostPython := t.TempDir()
	if err := os.Symlink(python, filepath.Join(hostPython, "python3")); err != nil {
		t.Fatal(err)
	}
	paneDirs := []string{hostPython, rigPathMarker}
	// The reviewer-git-filter control puts the old reviewer's git filter there too, right behind
	// the launcher directory, so the pane's git wrapper runs the filter as the first git it finds
	// after itself.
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
	// The launcher directory's wrappers are installed over the PATH the reviewer's pane gets, so
	// the git wrapper runs the first git that PATH holds after them, as the pane's own does.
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

// The two directories a reviewer session is recorded in before its resume (resumeDirectoryProof):
// the retired review clone an earlier build kept for the issue (workspace.ReviewLocation), and the
// ordinary workspace of the same issue under another owner and repository (workspace.Location on
// resumeDirectoryFormer), which a launch of the issue on that repository works in.
const (
	resumeDirectoryRetiredClone    = "retired-review-clone"
	resumeDirectoryFormerWorkspace = "former-workspace"
)

// resumeDirectoryFormer is the other owner and repository of the former workspace.
var resumeDirectoryFormer = ghrepo.MustParse("acme-former/gadgets")

// dropResumeInCWD is the control's launch prefix: it takes every --resume-in-cwd word out of the
// command the runtime builds and runs the rest in its place, so the pane runs the Oh My Pi the
// runtime launched, less that option.
var dropResumeInCWD = []string{"/bin/sh", "-c", `for word do shift; [ "$word" = --resume-in-cwd ] || set -- "$@" "$word"; done; exec "$@"`, "drop-resume-in-cwd"}

// recordSession is the recording launch's prefix, setup and no evidence: it starts the pane's Oh
// My Pi in dir, under `--session-id id` before the runtime's own arguments. The runtime's fresh
// launch names no session, and an Oh My Pi started so writes no session file before its session
// holds a message, which this arm never sends, having no prompt for it; one started under
// --session-id writes the file, its header naming its directory, as it starts. So the resumes
// after it have a recorded file to resume, by the file and by the id.
func recordSession(dir, id string) []string {
	return []string{"/bin/sh", "-c", `cd "$1" && id=$2 && shift 2 && agent=$1 && shift && exec "$agent" --session-id "$id" "$@"`, "record-session", dir, id}
}

// newSessionID is a fresh session id in the form --session-id takes: a lowercase UUID, here a
// random one of version 4.
func newSessionID(t *testing.T) string {
	t.Helper()
	h := randomHex(t, 16)
	return h[0:8] + "-" + h[8:12] + "-4" + h[13:16] + "-8" + h[17:20] + "-" + h[20:32]
}

// realOmp has a rig's runtime launch the pinned Oh My Pi at omp behind prefix, its panes under the
// `legion` profile of the rig's HOME: the runtime's own Oh My Pi launch, with no stand-in.
func realOmp(omp string, prefix []string) func(*Options) {
	return func(opts *Options) {
		opts.Launchers[runtime.BackendOmp] = NewOmpLauncher(prefix, shellprefix.Word(omp))
		opts.Environ = append(slices.DeleteFunc(slices.Clone(opts.Environ), func(entry string) bool {
			return strings.HasPrefix(entry, "OMP_PROFILE=") || strings.HasPrefix(entry, "PI_PROFILE=")
		}), "OMP_PROFILE=legion")
	}
}

// resumeDirectoryProof is one recorded directory's arm of real-omp-resume-directory. The issue
// workspace W, LEGION_WORKSPACE, is at the recorded commit A, and the recorded directory, a
// detached worktree of the same clone at A, stays for the whole arm. A real reviewer pane records
// its session there, through a test-owned launch prefix (recordSession), which is setup and no
// evidence: it starts the pane's Oh My Pi in the recorded directory, as an earlier build's
// reviewer ran in the retired review clone, and names a session id the test made. The former
// workspace's pane is also a launch on the other repository, whose workspace it is, so the
// runtime starts that pane there itself. Its directory and its session come from the agent's own
// answers over the stream, a bash command and get_state, never from a registration, which a real
// Oh My Pi with no plugin makes none of; then its pane is suspended and gone, and the session file
// must name the recorded directory. Three resumes from W follow, each of the pane before it, with
// no recording prefix: the control, through a runtime whose launch prefix drops --resume-in-cwd
// (dropResumeInCWD), by the recorded file, which must run in the recorded directory; then the
// runtime's own Resume by the recorded file and by the session's id, which must run in W at A in
// the same session, with the recorded directory still there and the agent's /proc command line
// holding the resume and --resume-in-cwd after it. The control runs first, so it reads the
// session as it was recorded. Each launch's answers are an evidence file under evidence, and each
// passed resume logs its PASS line for the script.
func resumeDirectoryProof(t *testing.T, fixture, evidence, source, omp, recorded string) {
	p := newSharedReviewProof(t, fixture, evidence, source, "", realOmp(omp, nil))
	home := ""
	for _, entry := range p.r.environ {
		if value, ok := strings.CutPrefix(entry, "HOME="); ok {
			home = value
		}
	}
	testbin.OMPHome(t, omp, home)
	// A provider nothing listens on: the arm sends no prompt, so no model is asked anything.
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

// realOmpSpec is the reviewer's launch at the recorded commit as spec builds it, also told
// AWS_EC2_METADATA_DISABLED, as testbin.OMPEnviron tells every real-binary run: a pane holds it
// only where the daemon's environment does, which here is this test process's own, and without it
// a real Oh My Pi may ask an instance metadata service for a credential.
func (p *sharedReviewProof) realOmpSpec() runtime.SpawnSpec {
	p.t.Helper()
	spec := p.spec(p.head)
	spec.Env["AWS_EC2_METADATA_DISABLED"] = "true"
	return spec
}

// resumeDirectoryAnswer is what one real pane's Oh My Pi answered over the stream, and what /proc
// says of it, as the arm's evidence file records it.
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

// askOmp asks the Oh My Pi of loc's pane, once its shim has connected after the connection
// numbered after, to run `pwd -P; git rev-parse HEAD` with its own bash command, and then for its
// state, and reads its process's cwd, command line and LEGION_WORKSPACE from /proc and those of its
// pane's command. It writes the answer to <stage>.json under the proof's evidence directory.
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

// suspend stops loc's pane through rt, the runtime that launched it, and waits until it is gone.
func (p *sharedReviewProof) suspend(rt *Runtime, loc runtime.Locator, what string) {
	p.t.Helper()
	if err := rt.Suspend(testwait.Context(p.t), loc); err != nil {
		p.t.Fatalf("Suspend %s: %v", what, err)
	}
	awaitGone(p.t, rt, loc, what+"'s suspend")
}

// sessionHeaderCwd is the directory the session header of an Oh My Pi session file names.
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

// physicalDir is dir with every link resolved, as `pwd -P` and /proc name a working directory.
func physicalDir(t *testing.T, dir string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
