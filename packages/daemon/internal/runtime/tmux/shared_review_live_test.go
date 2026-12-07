//go:build e2e

package tmux

// The shared-review live proof's tmux arm (scripts/e2e/shared-review-kind.sh runs it with
// `-tags e2e` and judges again each file it writes, as it judges the issue pod's). On the rig's
// private tmux server (newRig), a reviewer pane the runtime's own Spawn starts, told the recorded
// pull request commits as the daemon tells a tmux reviewer (specs.reviewerEnvironment in
// internal/daemon), reads them from the issue workspace's shared object store through `legion
// review-read file|diff`, run under the pane agent's own environment and in its own working
// directory, while the implementer's checkout holds a working-copy edit made after the review
// started. strace records what a read opens and runs, beside two controls that show the trace sees
// both: ordinary Git reading the shared clone's configuration, and a harmless helper's exec.

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// sharedReviewEvidenceEnv names the directory the arm writes its observations to, one file each,
// under the names the script judges.
const sharedReviewEvidenceEnv = "LEGION_E2E_REVIEW_EVIDENCE"

// The fixture's file and the bytes each step gives it. The script's pod arm commits and edits the
// same bytes, and judges both arms' files against them.
const (
	sharedReviewFile       = "review-proof.txt"
	sharedReviewBase       = "same-before\nbase\nsame-after\n"
	sharedReviewRecorded   = "same-before\nrecorded-one\nsame-after\n"
	sharedReviewMoved      = "same-before\nrecorded-two\nsame-after\n"
	sharedReviewEdit       = "working-copy-edit\n"
	sharedReviewSecondEdit = "second-local-edit\n"
	// sharedReviewMissing is a recorded head the shared store does not hold, and
	// sharedReviewAbsentPrevious a previous head it does not hold either.
	sharedReviewMissing        = "0000000000000000000000000000000000000001"
	sharedReviewAbsentPrevious = "0000000000000000000000000000000000000002"
)

// sharedReviewDiff is the reader's full pull request diff of the fixture from its base to a head
// whose file holds recorded: three lines of context, whatever the workspace's configuration says,
// and each blob named by the seven hex digits Git abbreviates an ID of so small a store to.
func sharedReviewDiff(recorded string) string {
	line := strings.Split(recorded, "\n")[1]
	return "diff --git a/" + sharedReviewFile + " b/" + sharedReviewFile +
		"\nindex " + sharedReviewBlob(sharedReviewBase) + ".." + sharedReviewBlob(recorded) + " 100644" +
		"\n--- a/" + sharedReviewFile + "\n+++ b/" + sharedReviewFile +
		"\n@@ -1,3 +1,3 @@\n same-before\n-base\n+" + line + "\n same-after\n"
}

// sharedReviewBlob is the abbreviated ID of the blob holding content.
func sharedReviewBlob(content string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content)))
	return hex.EncodeToString(sum[:])[:7]
}

// TestSharedReviewerInTmuxLive starts a real reviewer pane at a recorded head over its base, edits
// the implementer's checkout after the review started, and holds every read of the reviewer's to
// the recorded commit's bytes: before and after a display setting in the shared clone that ordinary
// Git honours, under a trace that shows no workspace configuration read and no program but legion
// and the reader's Git run, with the recorded head absent from the store, and once the head moved
// and the reviewer was started again on its session at the new head. The implementer's checkout
// keeps its HEAD and its edits throughout, and the state directory holds one object store, the
// shared clone's.
func TestSharedReviewerInTmuxLive(t *testing.T) {
	p := newSharedReviewProof(t)
	r := newRig(t)
	ctx := testwait.Context(t)
	git := fixturegit.CompiledGit(t)
	f := fixturegit.Isolated(t, t.TempDir())
	repo := ghrepo.MustParse("acme/widgets")
	const issue = "LEGION-15"
	ws, err := workspace.Location(r.stateDir, repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	base, head := sharedReviewFixture(t, f, git, ws)
	identity := func() string {
		data, err := os.ReadFile(filepath.Join(ws.Dir, sharedReviewFile))
		if err != nil {
			t.Fatalf("the implementer's checkout: %v", err)
		}
		return f.Run(ws.Dir, git, "rev-parse", "HEAD") + "\n" + string(data)
	}
	startDir, err := reviewerStartDir(r.stateDir, issue)
	if err != nil {
		t.Fatal(err)
	}

	spec := r.sharedReviewSpec(t, issue, repo, git, head, base)
	// The daemon writes the panes' launcher directory at its boot; the pane's `legion` is its
	// launcher, which runs this checkout's legion.
	if err := workerbin.Install(r.stateDir, r.legion, spec.Env["PATH"]); err != nil {
		t.Fatalf("workerbin.Install: %v", err)
	}
	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn the reviewer at %s: %v", head, err)
	}
	registration := r.daemon.awaitReady(t, spec.BootToken)
	first := p.launch(1, loc, git, ws.Dir, startDir, head, base)
	legion := first.legion(t)
	if want := filepath.Join(workerbin.LauncherDir(r.stateDir), "legion"); legion != want {
		t.Fatalf("the reviewer's PATH resolves legion to %s, want its launcher %s", legion, want)
	}
	p.keepLaunch(1, first, legion, r.legion)
	allowed := []string{legion, r.legion, git}

	if err := os.WriteFile(filepath.Join(ws.Dir, sharedReviewFile), []byte(sharedReviewEdit), 0o600); err != nil {
		t.Fatal(err)
	}
	p.keepWant("implementer-before", identity(), head+"\n"+sharedReviewEdit)

	read := func(env []string, args ...string) sharedReviewRun {
		return sharedReviewCommand(t, first.cwd, env, append([]string{legion, "review-read"}, args...)...)
	}
	recorded := read(first.environ(), "file", sharedReviewFile).ok(t, "review-read file")
	p.keepWant("recorded-file", recorded.stdout, sharedReviewRecorded)
	baseline := read(first.environ(), "diff").ok(t, "review-read diff")
	p.keepWant("baseline-diff", baseline.stdout, sharedReviewDiff(sharedReviewRecorded))
	p.keepHolding("baseline-choice", baseline.stderr, "full pull request diff from the merge base "+base+": no previous head was given")

	// A display setting in the shared clone's own configuration, which every workspace of it reads.
	f.Run(ws.Clone, git, "config", "diff.context", "0")
	gitOnPath := first.lookPath(t, "git")
	ordinary := sharedReviewCommand(t, ws.Dir, first.environ(), gitOnPath, "diff", base, head, "--", sharedReviewFile).ok(t, "ordinary git diff")
	p.keep("ordinary-diff", ordinary.stdout)
	if ordinary.stdout == baseline.stdout || !strings.Contains(ordinary.stdout, "\n@@ -2 +2 @@") || strings.Contains(ordinary.stdout, "\n same-after\n") {
		t.Fatalf("ordinary git diff in %s did not take diff.context=0 from the shared clone's configuration: %q", ws.Dir, ordinary.stdout)
	}

	configFile := filepath.Join(ws.Clone, ".git", "config")
	_, control := p.traced("ordinary", ws.Dir, first.environ(), gitOnPath, "diff", base, head, "--", sharedReviewFile)
	if !sharedReviewTraceOpened(control, configFile) {
		t.Fatalf("the trace of ordinary git diff shows no open of %s: the trace cannot see a configuration read", configFile)
	}
	_, helper := p.traced("helper", first.cwd, first.environ(), "/bin/true")
	if !sharedReviewTraceRan(helper, "/bin/true") {
		t.Fatal("the trace of /bin/true shows no execve of it: the trace cannot see a program run")
	}
	file, fileTrace := p.traced("file", first.cwd, first.environ(), legion, "review-read", "file", sharedReviewFile)
	p.keepWant("setting-file", file.ok(t, "traced review-read file").stdout, sharedReviewRecorded)
	diff, diffTrace := p.traced("diff", first.cwd, first.environ(), legion, "review-read", "diff")
	p.keepWant("setting-diff", diff.ok(t, "traced review-read diff").stdout, sharedReviewDiff(sharedReviewRecorded))
	for name, trace := range map[string]string{"file": fileTrace, "diff": diffTrace} {
		if faults := sharedReviewTraceFaults(trace, allowed, git, ws.Clone, ws.Dir); len(faults) > 0 {
			t.Fatalf("the trace of review-read %s: %s", name, strings.Join(faults, "; "))
		}
	}

	full := read(first.environ(), "diff", sharedReviewAbsentPrevious).ok(t, "review-read diff "+sharedReviewAbsentPrevious)
	p.keepWant("full-diff-without-prior", full.stdout, sharedReviewDiff(sharedReviewRecorded))
	p.keepHolding("full-diff-choice", full.stderr, "full pull request diff from the merge base "+base+": the previous head "+sharedReviewAbsentPrevious+" is not in the workspace's object store")

	missing := read(first.with(workspace.ReviewHeadEnv, sharedReviewMissing), "file", sharedReviewFile)
	p.keep("missing-out", missing.stdout)
	p.keep("missing-error", missing.stderr+fmt.Sprintf("exit %d\n", missing.code))
	if missing.code == 0 || missing.stdout != "" || !strings.Contains(missing.stderr, sharedReviewMissing) {
		t.Fatalf("review-read file at the absent head %s exited %d with stdout %q and stderr %q, want a refusal naming it and no bytes", sharedReviewMissing, missing.code, missing.stdout, missing.stderr)
	}
	p.keepWant("implementer-after", identity(), head+"\n"+sharedReviewEdit)

	// The pull request moves: a commit onto the recorded head that no checkout moves to, and the
	// reviewer started again on its session at the new head, as the daemon starts it.
	moved := sharedReviewMovedHead(t, f, git, ws.Clone, head)
	if err := r.rt.Suspend(ctx, loc); err != nil {
		t.Fatalf("Suspend the reviewer: %v", err)
	}
	awaitGone(t, r.rt, loc, "the reviewer's suspend")
	again := r.sharedReviewSpec(t, issue, repo, git, moved, base)
	again.ResumeSessionFile = registration.OmpSessionFile
	loc2, err := r.rt.Resume(ctx, &loc, again)
	if err != nil {
		t.Fatalf("Resume the reviewer at %s: %v", moved, err)
	}
	r.daemon.awaitReady(t, again.BootToken)
	second := p.launch(2, loc2, git, ws.Dir, startDir, moved, base)
	p.keepLaunch(2, second, second.legion(t), r.legion)
	if err := os.WriteFile(filepath.Join(ws.Dir, sharedReviewFile), []byte(sharedReviewSecondEdit), 0o600); err != nil {
		t.Fatal(err)
	}
	movedRead := func(args ...string) sharedReviewRun {
		return sharedReviewCommand(t, second.cwd, second.environ(), append([]string{legion, "review-read"}, args...)...)
	}
	p.keepWant("moved-file", movedRead("file", sharedReviewFile).ok(t, "review-read file at the moved head").stdout, sharedReviewMoved)
	p.keepWant("moved-diff", movedRead("diff").ok(t, "review-read diff at the moved head").stdout, sharedReviewDiff(sharedReviewMoved))
	p.keepWant("moved-local", identity(), head+"\n"+sharedReviewSecondEdit)

	if _, err := os.Stat(workspace.ReviewRoot(r.stateDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the state directory holds %s (%v): a reviewer clone's root", workspace.ReviewRoot(r.stateDir), err)
	}
	p.keep("reviews", "absent\n")
	stores := sharedReviewObjectStores(t, r.stateDir)
	p.keepWant("object-stores", strings.Join(stores, "\n")+"\n", filepath.Join(ws.Clone, ".git", "objects")+"\n")
}

// sharedReviewFixture makes the issue's shared clone where the workspace layout puts it, holding a
// first commit, the base and the recorded head on main, and the implementer's checkout as a
// worktree of it at the recorded head, as that checkout stands once the implementer committed it.
func sharedReviewFixture(t *testing.T, f fixturegit.Runner, git string, ws workspace.Workspace) (base, head string) {
	t.Helper()
	if err := os.MkdirAll(ws.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	initArgv := fixturegit.InitWorkTree("", "main")
	initArgv[0] = git
	f.Run(ws.Clone, initArgv...)
	commit := func(content, message string) string {
		name := sharedReviewFile
		if content == "" {
			name, content = "README", "widgets\n"
		}
		if err := os.WriteFile(filepath.Join(ws.Clone, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		f.Run(ws.Clone, git, "add", "--", name)
		f.Run(ws.Clone, git, "-c", "user.name=Review Proof", "-c", "user.email=review-proof@example.invalid", "commit", "-q", "-m", message)
		return f.Run(ws.Clone, git, "rev-parse", "HEAD")
	}
	commit("", "Widgets")
	base = commit(sharedReviewBase, "Review proof: the base")
	head = commit(sharedReviewRecorded, "Review proof: the recorded head")
	if err := os.MkdirAll(filepath.Dir(ws.Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	f.Run(ws.Clone, git, "worktree", "add", "--quiet", "--detach", ws.Dir, head)
	return base, head
}

// sharedReviewMovedHead commits the moved head onto head in the shared clone with Git's plumbing,
// through an index of its own, so no checkout moves: the implementer's keeps its HEAD and its edit.
func sharedReviewMovedHead(t *testing.T, f fixturegit.Runner, git, clone, head string) string {
	t.Helper()
	scratch := t.TempDir()
	content := filepath.Join(scratch, "content")
	if err := os.WriteFile(content, []byte(sharedReviewMoved), 0o600); err != nil {
		t.Fatal(err)
	}
	blob := f.Run(clone, git, "hash-object", "-w", "--no-filters", content)
	indexed := f.With("GIT_INDEX_FILE=" + filepath.Join(scratch, "index"))
	indexed.Run(clone, git, "read-tree", head)
	indexed.Run(clone, git, "update-index", "--cacheinfo", "100644,"+blob+","+sharedReviewFile)
	tree := indexed.Run(clone, git, "write-tree")
	return f.Run(clone, git, "-c", "user.name=Review Proof", "-c", "user.email=review-proof@example.invalid",
		"commit-tree", tree, "-p", head, "-m", "Review proof: the moved head")
}

// sharedReviewSpec is the reviewer's launch of issue on repo at head over base, built as the daemon
// builds a tmux reviewer's (specs.workerSpawnSpec and specs.reviewerEnvironment in internal/daemon):
// the recorded commits on the spec; the reviewer's git shim, installed afresh at each launch, first
// on its PATH, under the sandbox's git configuration pairs; and the three variables the verified
// reader reads, its Git the compiled git that made the fixture.
func (r *rig) sharedReviewSpec(t *testing.T, issue string, repo ghrepo.Repository, git, head, base string) runtime.SpawnSpec {
	t.Helper()
	spec := r.spec(issue, issue, claim.RoleReviewer)
	spec.Repository, spec.DefaultBranch = repo, "main"
	spec.ReviewHead, spec.ReviewBase = head, base
	shim, err := workspace.InstallReviewGit(workspace.ReviewGitDir(r.stateDir))
	if err != nil {
		t.Fatalf("the reviewer's git: %v", err)
	}
	maps.Copy(spec.Env, shim.Env(spec.Env["PATH"], sandbox.GitConfigPairs()))
	spec.Env[workspace.ReviewHeadEnv] = head
	spec.Env[workspace.ReviewBaseEnv] = base
	spec.Env[workspace.ReviewGitExecEnv] = git
	return spec
}

// sharedReviewProof is the arm's evidence directory, the strace it traces with and the directory
// its traces are written to before they are kept.
type sharedReviewProof struct {
	t        *testing.T
	evidence string
	strace   string
	scratch  string
}

func newSharedReviewProof(t *testing.T) *sharedReviewProof {
	t.Helper()
	evidence := os.Getenv(sharedReviewEvidenceEnv)
	if evidence == "" {
		t.Fatalf("%s is unset; scripts/e2e/shared-review-kind.sh sets it to the directory the tmux arm's observations go to", sharedReviewEvidenceEnv)
	}
	if err := os.MkdirAll(evidence, 0o755); err != nil {
		t.Fatal(err)
	}
	strace, err := exec.LookPath("strace")
	if err != nil {
		t.Fatalf("strace is not on PATH (%v): the proof traces the reviewer's reads with it", err)
	}
	return &sharedReviewProof{t: t, evidence: evidence, strace: strace, scratch: t.TempDir()}
}

// keep writes one observation to the evidence directory.
func (p *sharedReviewProof) keep(name, data string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.evidence, name), []byte(data), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

// keepWant keeps an observation and fails the test unless it is want, byte for byte.
func (p *sharedReviewProof) keepWant(name, got, want string) {
	p.t.Helper()
	p.keep(name, got)
	if got != want {
		p.t.Fatalf("%s is %q, want %q", name, got, want)
	}
}

// keepHolding keeps an observation and fails the test unless it holds want.
func (p *sharedReviewProof) keepHolding(name, got, want string) {
	p.t.Helper()
	p.keep(name, got)
	if !strings.Contains(got, want) {
		p.t.Fatalf("%s is %q, want it to hold %q", name, got, want)
	}
}

// launch reads launch n of the reviewer at loc as its agent, the stand-in Oh My Pi, runs: its
// environment and its working directory. The launch must name head over base, the workspace and
// git, and start outside the workspace, in the reviewer's own directory.
func (p *sharedReviewProof) launch(n int, loc runtime.Locator, git, dir, startDir, head, base string) sharedReviewLaunch {
	p.t.Helper()
	omp := descendant(p.t, panePid(p.t, loc), "omp")
	cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", omp))
	if err != nil {
		p.t.Fatal(err)
	}
	l := sharedReviewLaunch{env: procEnviron(p.t, omp), cwd: cwd}
	for name, want := range map[string]string{
		"LEGION_WORKSPACE": dir, workspace.ReviewHeadEnv: head, workspace.ReviewBaseEnv: base, workspace.ReviewGitExecEnv: git,
	} {
		if l.env[name] != want {
			p.t.Fatalf("launch %d's agent has %s=%q, want %q", n, name, l.env[name], want)
		}
	}
	if cwd != startDir {
		p.t.Fatalf("launch %d's agent works in %s, want the reviewer's own directory %s, outside the workspace %s", n, cwd, startDir, dir)
	}
	return l
}

// keepLaunch keeps what launch n gave its agent: the commits as `<base> <head>` (refs-<n>), and the
// workspace, the commits, the reader's Git, the working directory, the legion its PATH resolves and
// the legion that one runs (launch-<n>), which the script reads the traces against.
func (p *sharedReviewProof) keepLaunch(n int, l sharedReviewLaunch, legion, legionExec string) {
	p.t.Helper()
	var b strings.Builder
	for _, name := range []string{"LEGION_WORKSPACE", workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewGitExecEnv} {
		fmt.Fprintf(&b, "%s=%s\n", name, l.env[name])
	}
	fmt.Fprintf(&b, "cwd=%s\nlegion=%s\nlegion-exec=%s\n", l.cwd, legion, legionExec)
	p.keep(fmt.Sprintf("launch-%d", n), b.String())
	p.keep(fmt.Sprintf("refs-%d", n), l.env[workspace.ReviewBaseEnv]+" "+l.env[workspace.ReviewHeadEnv]+"\n")
}

// traced runs argv in dir under env through strace, which follows every process it starts (-f),
// records each file and process call (trace=%file,%process) with the path of each descriptor (-y),
// keeps the trace as <name>-trace and answers the run and the trace. A trace that is missing or
// empty fails the test.
func (p *sharedReviewProof) traced(name, dir string, env []string, argv ...string) (sharedReviewRun, string) {
	p.t.Helper()
	file := filepath.Join(p.scratch, name+".trace")
	run := sharedReviewCommand(p.t, dir, env, append([]string{p.strace, "-f", "-q", "-y", "-s", "256", "-o", file, "-e", "trace=%file,%process", "--"}, argv...)...)
	trace, err := os.ReadFile(file)
	if err != nil || len(trace) == 0 {
		p.t.Fatalf("the %s trace is missing or empty (%v): strace exited %d: %s", name, err, run.code, run.stderr)
	}
	p.keep(name+"-trace", string(trace))
	return run, string(trace)
}

// sharedReviewLaunch is what one reviewer launch gave its agent.
type sharedReviewLaunch struct {
	env map[string]string
	cwd string
}

// environ is the agent's environment as a command takes it.
func (l sharedReviewLaunch) environ() []string {
	var env []string
	for _, name := range slices.Sorted(maps.Keys(l.env)) {
		env = append(env, name+"="+l.env[name])
	}
	return env
}

// with is environ with name set to value.
func (l sharedReviewLaunch) with(name, value string) []string {
	env := maps.Clone(l.env)
	env[name] = value
	return sharedReviewLaunch{env: env}.environ()
}

// lookPath is the first executable name on the agent's own PATH.
func (l sharedReviewLaunch) lookPath(t *testing.T, name string) string {
	t.Helper()
	for _, dir := range filepath.SplitList(l.env["PATH"]) {
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path
		}
	}
	t.Fatalf("the reviewer's PATH %s holds no %s", l.env["PATH"], name)
	return ""
}

// legion is the legion the agent's PATH resolves: the reviewer's interface to the reader.
func (l sharedReviewLaunch) legion(t *testing.T) string {
	t.Helper()
	return l.lookPath(t, "legion")
}

// sharedReviewRun is one command's output and exit status.
type sharedReviewRun struct {
	stdout, stderr string
	code           int
}

// ok fails the test unless the run exited 0, naming what ran.
func (r sharedReviewRun) ok(t *testing.T, what string) sharedReviewRun {
	t.Helper()
	if r.code != 0 {
		t.Fatalf("%s exited %d: %s", what, r.code, r.stderr)
	}
	return r
}

// sharedReviewCommand runs argv in dir under env alone, in a process group of its own that is
// killed once the test's waits give up (testwait.Context), and answers its output and status.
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

var (
	sharedReviewExec = regexp.MustCompile(`execve\("([^"]*)"`)
	// sharedReviewCall is the call a trace line records: after strace's pid, and after the `<... `
	// that resumes a call another process interrupted.
	sharedReviewCall = regexp.MustCompile(`^(?:\[pid +\d+\] |\d+ +)?(?:<\.\.\. )?([a-z0-9_]+)[( ]`)
	// sharedReviewPath is an absolute path a trace line names: a string argument, or the file a
	// descriptor stands for, which strace -y prints in angle brackets.
	sharedReviewPath = regexp.MustCompile(`"(/(?:[^"\\]|\\.)*)"|<(/[^>]*)>`)
)

// sharedReviewStats are the calls that read a path's own metadata alone: the reader looks at the
// workspace, the clone and its .git so, to refuse a link in the layout, and reads nothing in them.
var sharedReviewStats = []string{"stat", "lstat", "newfstatat", "fstatat64", "statx"}

// sharedReviewTraceOpened is whether trace opens path and the open succeeds.
func sharedReviewTraceOpened(trace, path string) bool {
	for _, line := range strings.Split(trace, "\n") {
		if strings.Contains(line, "open") && strings.Contains(line, `"`+path+`"`) && !strings.Contains(line, "= -1") {
			return true
		}
	}
	return false
}

// sharedReviewTraceRan is whether trace executes path and the exec succeeds.
func sharedReviewTraceRan(trace, path string) bool {
	for _, line := range strings.Split(trace, "\n") {
		if strings.Contains(line, `execve("`+path+`"`) && strings.Contains(line, "= 0") {
			return true
		}
	}
	return false
}

// sharedReviewTraceFaults is what a reader's trace shows that the reader must not do, and what it
// lacks that a trace of a read must show. It runs only the programs allowed (the legion the PATH
// resolves, the legion that one runs, and the reader's Git), and runs that Git. It reads the shared
// object store under clone's .git/objects, and names nothing else inside the shared clone or the
// implementer's checkout workspace: no configuration, attributes, index, ref or file of either.
// The workspace, the clone and its .git themselves it may only stat. A relative path a process of
// the read names resolves against a directory the trace or the launch shows: the reader's own
// working directory, outside both, and each directory it changes to, an absolute path held to the
// same rule.
func sharedReviewTraceFaults(trace string, allowed []string, git, clone, workspace string) []string {
	var faults []string
	ranGit := false
	execs := sharedReviewExec.FindAllStringSubmatch(trace, -1)
	for _, ran := range execs {
		ranGit = ranGit || ran[1] == git
		if !slices.Contains(allowed, ran[1]) {
			faults = append(faults, "executes "+ran[1])
		}
	}
	if len(execs) == 0 {
		faults = append(faults, "records no execve")
	}
	if !ranGit {
		faults = append(faults, "records no execve of the reader's Git "+git)
	}
	objects := filepath.Join(clone, ".git", "objects")
	if !strings.Contains(trace, objects) {
		faults = append(faults, "records no read of "+objects)
	}
	for _, line := range strings.Split(trace, "\n") {
		call := ""
		if m := sharedReviewCall.FindStringSubmatch(line); m != nil {
			call = m[1]
		}
		for _, m := range sharedReviewPath.FindAllStringSubmatch(line, -1) {
			path, fd := m[1], m[2] != ""
			if fd {
				path = m[2]
			}
			var fault bool
			switch {
			case path == objects || strings.HasPrefix(path, objects+"/"):
			case path == workspace || path == clone || path == filepath.Join(clone, ".git"):
				fault = fd || !slices.Contains(sharedReviewStats, call)
			default:
				fault = strings.HasPrefix(path, workspace+"/") || strings.HasPrefix(path, clone+"/")
			}
			if fault {
				faults = append(faults, "names "+path+" in "+call)
			}
		}
	}
	slices.Sort(faults)
	return slices.Compact(faults)
}

// sharedReviewObjectStores is every Git object store under root: each directory named objects that
// holds a pack directory.
func sharedReviewObjectStores(t *testing.T, root string) []string {
	t.Helper()
	var stores []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "pack" && filepath.Base(filepath.Dir(path)) == "objects" {
			stores = append(stores, filepath.Dir(path))
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s for Git object stores: %v", root, err)
	}
	return stores
}
