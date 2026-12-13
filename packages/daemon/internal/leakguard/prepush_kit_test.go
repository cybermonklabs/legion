package leakguard_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The variables a push carries for the harness: the stand-in's log directory, the wrappers and the
// local bare repository of its nested push and the client it pushes with, the file whose being
// there lets a held stand-in run end (check.sh); the file the shared check appends git's update
// lines to (prepushCheck); the push's own mark, which every process the push starts inherits, so a
// process of it that is left is found by it; what gitKit's git and hook and the stand-in timeout
// of TestPushStepGoesOnWhenTheWorkEndsBeforeItsVerdicts do for the push; and the fixture's
// system-trust git directory.
const (
	prepushStandInLog          = "PREPUSH_STANDIN_LOG"
	prepushStandInWrappers     = "PREPUSH_STANDIN_WRAPPERS"
	prepushStandInLocal        = "PREPUSH_STANDIN_LOCAL"
	prepushStandInClient       = "PREPUSH_STANDIN_CLIENT"
	prepushStandInRelease      = "PREPUSH_STANDIN_RELEASE"
	prepushCheckLog            = "PREPUSH_HARNESS_CHECK_LOG"
	prepushPushMark            = "PREPUSH_PUSH_MARK"
	prepushHarnessGit          = "PREPUSH_HARNESS_GIT"
	prepushHarnessGitLog       = "PREPUSH_HARNESS_GIT_LOG"
	prepushHarnessHookStatus   = "PREPUSH_HARNESS_HOOK_STATUS"
	prepushHarnessTimeoutAfter = "PREPUSH_HARNESS_TIMEOUT_AFTER"
	prepushTrustPath           = "PREPUSH_HARNESS_TRUST_PATH"
)

// prepushGitContext is the eight Git context variables that the push step takes out of the
// environment it starts bazel/prepush.sh with: a check that inherited one would read the caller's
// repository, index or objects in place of its own worktree's. It is the one table of them that
// the harness exports (TestPushStepGivesTheChecksNoCallerGitContext) and that every stand-in run
// is held to, so a script that leaves out any one fails.
var prepushGitContext = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_CONFIG_PARAMETERS",
}

// prepushAdded is every name a stand-in run may see that its push did not carry, and who adds it:
// git puts its exec path in a hook's environment; jj runs its git with LC_MESSAGES=C, so that git
// prints what jj reads in the words jj knows; legion jj marks the jj it runs (cmd/legion's
// wrappedJJAt); the push step names the commit's scratch parent and failure marker; the stand-in
// bazel/prepush.sh hands its checks its two arguments and their merge base; and the shells set
// their own. A name outside this list, or a value of the push's own that changed other than PATH,
// is a variable the step gave a check, which checkRuns refuses: the step gives a check no secret.
var prepushAdded = []string{
	"GIT_EXEC_PATH",
	"LC_MESSAGES",
	"WRAPPED_JJ_AT",
	"PREPUSH_SCRATCH_PARENT", "PREPUSH_FAILURE_MARKER",
	"PREPUSH_STANDIN_COMMIT", "PREPUSH_STANDIN_REF", "PREPUSH_STANDIN_BASE",
	"PWD", "OLDPWD", "SHLVL", "_",
}

// prepushCheck is the body of the shared public leak check of every push (PUBLIC_LEAK_CHECK,
// written by leakguardtest.Write): the guard runs it with git's update lines on its standard
// input, as the leak check read them, and it appends them to the file prepushCheckLog names and
// clears the push. That file is the leak check's log of the update lines it read, which
// TestPushStepSkipsADeletion and TestPushStepRunsNothingWhenTheLeakCheckRefuses read back.
const prepushCheck = "cat >>\"$" + prepushCheckLog + "\"\n"

// prepushZero is the object id git writes for a ref that is not there.
var prepushZero = strings.Repeat("0", 40)

// prepushKit is a legion built from the head for the harness, and the files its link names and the
// pushes run: the trusted list it reads (prepushRepositoriesFile), the hooks directory whose
// prepush-check it runs (prepushCheckPath), with prepush-work beside it, beside a copy of the
// pod's pre-push hook pointed at that legion, and copies of the pod's git and jj wrappers in bin,
// pointed at that legion, that hooks directory and the real git and jj. bound is the bound its
// copy of prepush-check holds.
type prepushKit struct {
	dir, legion, hooks, list, bin, git, jj string
	bound                                  prepushBound

	mu     sync.Mutex
	listed map[string]int
}

// prepushBound is the push step's bound and its parts, as prepush-check names them on one line
// (line): every process of the step has ended bound seconds after its start; the work gets SIGTERM
// work seconds after it starts and timeout's SIGKILL grace seconds after that; and the cleanup gives
// each command at most each seconds and timeout's SIGKILL kill seconds after its SIGTERM.
type prepushBound struct{ bound, work, grace, each, kill int }

// prepushProductionBound is the bound the head's prepush-check holds, which buildKit finds on its
// line exactly once in every kit's copy, so a kit whose copy holds another bound (prepushScaledBound)
// still holds the head's script to this one.
var prepushProductionBound = prepushBound{bound: 240, work: 215, grace: 10, each: 3, kill: 1}

// prepushScaledBound is the bound of the kits whose cases wait for the bound (boundKit, gitKit), so
// that each such case takes seconds and not four minutes. Its parts keep the script's own order of
// events: work 16 s, past the 10-second merge-base timeout of the stand-in bazel/prepush.sh
// (testdata/prepush-standin/prepush.sh) with room for its start, so a git that hangs in its merge
// base still leaves the commit incomplete inside the work (TestPushStepBoundsItsOwnGit); grace 3 s,
// time enough to see the work alive between the bound's SIGTERM and timeout's SIGKILL
// (workLivesAtBound); each 3 s and kill 1 s, the cleanup's own; and bound 34 s, which leaves the
// cleanup the production bound's window: its deadline (deadline, 32 s) comes 13 s after timeout's
// SIGKILL at work + grace (19 s), as 238 s comes after 225 s, room for the wait of up to each
// seconds after the session's SIGTERM, a worktree command that runs to its kill and the removal of
// the registrations and the directory after it (TestPushStepEndsEveryProcessOfTheSession).
var prepushScaledBound = prepushBound{bound: 34, work: 16, grace: 3, each: 3, kill: 1}

// line is the line of prepush-check that names b.
func (b prepushBound) line() string {
	return fmt.Sprintf("bound=%d work=%d grace=%d each=%d kill=%d", b.bound, b.work, b.grace, b.each, b.kill)
}

// deadline is the cleanup's deadline, in seconds after the start, as prepush-check derives it: the
// second from which the cleanup starts no command.
func (b prepushBound) deadline() int {
	return b.bound - b.kill - 1
}

// kitOnce is a kit the whole test binary shares, built once, by the first test that asks for it,
// in a directory of the one TestMain makes and removes (leakguard.PrepushHarnessDir). Its legion
// takes its bounds from the test binary's deadline (programbound's linkedDeadline), as
// cmd/legion's builds do, where the binary has one.
type kitOnce struct {
	once sync.Once
	kit  *prepushKit
}

// The four kits the harness shares: the step as the head builds it, the same on the scaled bound,
// the same with the step taken out of the hook, and the step on the scaled bound with gitKit's git
// first on its PATH.
var sharedKits struct{ step, bound, stepless, git kitOnce }

// get is the kit, built in sub of leakguard.PrepushHarnessDir as how says on the first call.
func (k *kitOnce) get(t *testing.T, sub string, how func(t *testing.T, dir string) kitBuild) *prepushKit {
	t.Helper()
	k.once.Do(func() {
		dir := filepath.Join(leakguard.PrepushHarnessDir, sub)
		b := how(t, dir)
		if end, ok := t.Deadline(); ok {
			b.deadline = end.Format(time.RFC3339Nano)
		}
		k.kit = buildKit(t, dir, b)
	})
	if k.kit == nil {
		t.Fatal("the harness's legion was not built: the test that first asked for it says why")
	}
	return k.kit
}

// prepushTrustPrefix puts the fixture's system-trust git first only inside the hook, after jj
// has checked that the push's PATH names the kit's git wrapper.
const prepushTrustPrefix = "if [ -n \"${" + prepushTrustPath + ":-}\" ]; then\n" +
	"  PATH=\"$" + prepushTrustPath + ":$PATH\"\n" +
	"fi\n"

// harnessKit is the kit of the step as the head builds it, prepush-check copied byte for byte, in
// leakguard.PrepushHarnessDir itself: every push through it starts with the line of the production
// bound (push), and no case of it waits for that bound.
func harnessKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.step.get(t, "", func(*testing.T, string) kitBuild { return kitBuild{prefix: prepushTrustPrefix} })
}

// boundKit is harnessKit on the scaled bound (prepushScaledBound), the kit of every case that waits
// for the bound, for the work's SIGTERM or timeout's SIGKILL after it, or for the cleanup's budget.
func boundKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.bound.get(t, "scaled", func(*testing.T, string) kitBuild {
		return kitBuild{prefix: prepushTrustPrefix, bound: prepushScaledBound}
	})
}

// prepushNoList is the trusted list steplessKit's legion links (prepushRepositoriesFile): a path
// with no file, which trusts no repository.
const prepushNoList = "/nonexistent/legion-prepush-harness-no-list"

// steplessKit is the kit of the hook with the step taken out: its legion is the head's, built with
// a trusted list that names no file (prepushNoList), which the decision reads as a list that
// trusts no repository before it reads or starts anything more (prepushStepOf), so the hook runs
// the leak check alone and nothing of the step's runs for any push. It is what a push to a
// destination off the list is compared with (TestPushStepTrustsNoUnlistedDestination): such a
// destination still reaches the step's decision, so taking it off the list takes nothing out.
func steplessKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.stepless.get(t, "stepless", func(*testing.T, string) kitBuild {
		return kitBuild{prefix: prepushTrustPrefix, list: prepushNoList}
	})
}

// gitKit is the kit on the scaled bound (prepushScaledBound) whose hook's copy puts gitKit's git
// first on the PATH of the leak check and the step (gitStandIn), and, for a push that names a file
// in PREPUSH_HARNESS_HOOK_STATUS, runs legion as its child under a trap of SIGINT, SIGTERM and
// SIGHUP and writes its exit status to that file: git dies of a signal it shares with its hook and
// reads no status of the hook's, and a trapped signal comes back to its default in legion and the
// script after it, so the hook is as the pod's in all but that it outlives git to say how it ended.
func gitKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.git.get(t, "git-stand-in", func(t *testing.T, dir string) kitBuild {
		bin := standInBin(t, filepath.Join(dir, "stand-in"), map[string]func(string) string{"git": gitStandIn})
		legion := shellprefix.Literal(filepath.Join(dir, "legion"))
		return kitBuild{bound: prepushScaledBound, prefix: "PATH=" + shellprefix.Literal(bin) + ":$PATH\n" +
			"if [ -n \"${" + prepushHarnessHookStatus + ":-}\" ]; then\n" +
			"  trap : INT TERM HUP\n" +
			"  " + legion + " leak-check pre-push \"$@\"\n" +
			"  status=$?\n" +
			"  echo \"$status\" >\"$" + prepushHarnessHookStatus + "\"\n" +
			"  exit \"$status\"\n" +
			"fi"}
	})
}

// gitStandIn is gitKit's git, first on the PATH of the leak check, the step and the bazel/prepush.sh
// the step runs: it runs real, the real git, for every call but those of the step and of the
// consumer it starts (a process whose environment holds PREPUSH_DIR, which prepush-check exports
// and prepush-work takes out of the consumer's, or PREPUSH_SCRATCH_PARENT, which prepush-work sets
// for the consumer) that PREPUSH_HARNESS_GIT names. With `merge-base` it hangs in the consumer's
// git merge-base, and with `rev-parse` in the step's git rev-parse that peels a pushed object
// (TestPushStepBoundsItsOwnGit); with `worktree-remove` it ignores SIGTERM and hangs in any git
// worktree remove of the step's cleanup or the consumer's (TestPushStepEndsEveryProcessOfTheSession
// and TestPushStepBoundsItsOwnGit), after it appends the command of its parent and its own
// arguments to the file PREPUSH_HARNESS_GIT_LOG names. A hang is a sleep that ends at the first
// signal it does not ignore, as a git that waits on its network or disk does.
func gitStandIn(real string) string {
	return "#!/bin/sh\n" +
		"if [ -n \"${PREPUSH_DIR:-}${PREPUSH_SCRATCH_PARENT:-}\" ]; then\n" +
		"  case ${" + prepushHarnessGit + ":-} in\n" +
		"  merge-base)\n" +
		"    [ \"$1\" = merge-base ] && exec sleep 300\n" +
		"    ;;\n" +
		"  rev-parse)\n" +
		"    for arg; do\n" +
		"      case $arg in *'^{commit}') exec sleep 300 ;; esac\n" +
		"    done\n" +
		"    ;;\n" +
		"  worktree-remove)\n" +
		"    case \" $* \" in\n" +
		"    *' worktree remove '*)\n" +
		"      echo \"$(cat /proc/$PPID/comm) $*\" >>\"$" + prepushHarnessGitLog + "\"\n" +
		"      trap '' TERM\n" +
		"      exec sleep 300\n" +
		"      ;;\n" +
		"    esac\n" +
		"    ;;\n" +
		"  esac\n" +
		"fi\n" +
		"exec " + shellprefix.Literal(real) + " \"$@\"\n"
}

// kitBuild is what a kit's legion and hook are built with beyond what every kit has: the deadline
// its legion links (programbound's linkedDeadline, none where empty), lines the hook's copy runs
// before it execs legion (prefix), the trusted list its legion links (list), the kit's own list
// file where empty, and the bound its copy of prepush-check holds (bound), the production bound
// where zero.
type kitBuild struct {
	deadline, prefix, list string
	bound                  prepushBound
	callerDiagnostic       *prepushCallerDiagnostic
}

// buildKit builds a kit in dir: legion, in the checkout (testcheckout), with the link flags
// cmd/legion's tests link into the `legion` they build (leakguardtest.LegionLinkFlags): a role
// state and a TLS stamps directory of dir's, and the list's and the script's paths files of dir,
// so the built legion runs no curl of the machine's and reaches no state of the pod's; and the
// rest as b says. Its hooks directory holds the head's prepush-check and prepush-work, since
// prepush-check runs the prepush-work beside it, each copied byte for byte but for the line of
// prepush-check that names its bound, which must be the production bound's line exactly once
// (prepushProductionBound) and which a kit on another bound rewrites to that bound's. Its copy of
// the jj wrapper names the kit's git wrapper in the wrapper's force word as well (prepushJJForce).
func buildKit(t *testing.T, dir string, b kitBuild) *prepushKit {
	t.Helper()
	k := &prepushKit{
		dir: dir, legion: filepath.Join(dir, "legion"), hooks: filepath.Join(dir, "hooks"),
		list: filepath.Join(dir, "prepush-repositories.txt"), bin: filepath.Join(dir, "bin"),
		git: fixturegit.CompiledGit(t), jj: fixturegit.CompiledJJ(t), listed: map[string]int{},
	}
	for _, sub := range []string{k.hooks, k.bin, filepath.Join(dir, "role-state"), filepath.Join(dir, "tls-stamps")} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(k.list, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	list := k.list
	if b.list != "" {
		list = b.list
	}
	checkPath := filepath.Join(k.hooks, "prepush-check")
	if b.callerDiagnostic != nil {
		checkPath = b.callerDiagnostic.install(t, k)
	}
	ldflags := leakguardtest.LegionLinkFlags(filepath.Join(dir, "role-state"), filepath.Join(dir, "tls-stamps"), list, checkPath, b.deadline)
	build := exec.Command("go", "build", "-ldflags", ldflags, "-o", k.legion, "github.com/sjawhar/legion/daemon/cmd/legion")
	build.Dir = testcheckout.Dir(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build legion: %v\n%s", err, out)
	}
	bound := b.bound
	if bound == (prepushBound{}) {
		bound = prepushProductionBound
	}
	k.bound = bound
	check := prepushFile(t, "../../docker/githooks/prepush-check")
	if n := strings.Count(check, "\n"+prepushProductionBound.line()+"\n"); n != 1 {
		t.Fatalf("prepush-check holds the line %q %d times, want once: the harness reads the step's bound from it", prepushProductionBound.line(), n)
	}
	check = strings.Replace(check, "\n"+prepushProductionBound.line()+"\n", "\n"+bound.line()+"\n", 1)
	writeExecutable(t, filepath.Join(k.hooks, "prepush-check"), []byte(check))
	writeExecutable(t, filepath.Join(k.hooks, "prepush-work"), []byte(prepushFile(t, "../../docker/githooks/prepush-work")))
	execs := "exec " + shellprefix.Literal(k.legion)
	if b.prefix != "" {
		execs = b.prefix + "\n" + execs
	}
	leakguard.RepointedCopy(t, "githooks/pre-push", filepath.Join(k.hooks, "pre-push"), 0o755, [2]string{"exec '/opt/legion/bin/legion'", execs})
	gitRepoints := [][2]string{
		{"real=/usr/bin/git", "real=" + shellprefix.Literal(k.git)},
		{"hooks=/opt/legion/githooks", "hooks=" + shellprefix.Literal(k.hooks)},
		{"legion=/opt/legion/bin/legion", "legion=" + shellprefix.Literal(k.legion)},
	}
	if b.callerDiagnostic != nil {
		gitRepoints = append(gitRepoints, [2]string{
			"\nexec \"$real\" \"$@\"\n",
			"\nexec " + shellprefix.Literal(filepath.Join(filepath.Dir(b.callerDiagnostic.program), "native-git")) + " \"$real\" \"$@\"\n",
		})
	}
	leakguard.RepointedCopy(t, "git", filepath.Join(k.bin, "git"), 0o755, gitRepoints...)
	gitWrapper := filepath.Join(k.bin, "git")
	if n := strings.Count(prepushFile(t, "../../docker/jj"), prepushJJForce); n != 1 {
		t.Fatalf("docker/jj holds %q %d times, want once: the harness repoints that one assignment", prepushJJForce, n)
	}
	leakguard.RepointedCopy(t, "jj", filepath.Join(k.bin, "jj"), 0o755,
		[2]string{"real=/usr/local/bin/jj", "real=" + shellprefix.Literal(k.jj)},
		[2]string{"wrapper=/opt/legion/bin/git", "wrapper=" + shellprefix.Literal(gitWrapper)},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + shellprefix.Literal(k.legion)},
		[2]string{prepushJJForce, "force=" + shellprefix.Literal("--config=git.executable-path="+workspace.TOMLString(gitWrapper))},
	)
	return k
}

// prepushJJForce is docker/jj's assignment of its force word, the `--config=git.executable-path=`
// layer it gives every jj it runs. The pod's script writes $wrapper between two quotes, which is
// the TOML string of its own /opt/legion/bin/git but of no path that holds a `"` or a `\`, as a
// kit's git wrapper under the test's TMPDIR may: jj then refuses the value before the push. So
// buildKit's copy assigns the word as one single-quoted shell word whose value is the kit's git
// wrapper as one TOML basic string (workspace.TOMLString), which jj reads back byte for byte.
const prepushJJForce = `force="--config=git.executable-path=\"$wrapper\""`

// writeExecutable writes body to path as a program under the fork lock (testexec.WriteFile), since
// the harness's tests run beside each other (docs/testing.md, "A file a test runs").
func writeExecutable(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := testexec.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
}

// standInBin makes the directory dir and writes in it, for each name of programs, a program in
// front of the real one, the body programs[name] makes of the real one's path: the harness's git
// (fixturegit.CompiledGit) for git, and the one the test's PATH finds for any other name. It
// answers dir, for a PATH that holds it first.
func standInBin(t *testing.T, dir string, programs map[string]func(real string) string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range programs {
		real, err := exec.LookPath(name)
		if name == "git" {
			real, err = fixturegit.CompiledGit(t), nil
		}
		if err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(dir, name), []byte(body(real)))
	}
	return dir
}

// trust puts each of urls on the kit's trusted list until the test ends. Tests that share the kit
// each list their own destinations, and the list is rewritten whole and renamed into place, so a
// hook reading it meanwhile reads one list or the other.
func (k *prepushKit) trust(t *testing.T, urls ...string) {
	t.Helper()
	k.setTrusted(t, true, urls...)
	t.Cleanup(func() { k.setTrusted(t, false, urls...) })
}

// setTrusted adds each of urls to the list (on) or takes it off.
func (k *prepushKit) setTrusted(t *testing.T, on bool, urls ...string) {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, url := range urls {
		if on {
			k.listed[url]++
		} else if k.listed[url]--; k.listed[url] <= 0 {
			delete(k.listed, url)
		}
	}
	lines := make([]string, 0, len(k.listed))
	for url := range k.listed {
		lines = append(lines, url+"\n")
	}
	slices.Sort(lines)
	next := k.list + ".next"
	if err := os.WriteFile(next, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, k.list); err != nil {
		t.Fatal(err)
	}
}

// prepushStandInFiles is what every fixture commit holds beside a case's own files: each path in
// the commit to its file of testdata/prepush-standin, the stand-in bazel/prepush.sh, its list of
// checks and the stand-in check.
var prepushStandInFiles = map[string]string{
	"bazel/prepush.sh": "prepush.sh",
	"standin/checks":   "checks",
	"check.sh":         "check.sh",
}

// prepushFile is the file at path, read.
func prepushFile(t *testing.T, path string) string {
	t.Helper()
	read, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(read)
}

func (d *prepushCallerDiagnostic) install(t *testing.T, kit *prepushKit) string {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	python, err = filepath.Abs(python)
	if err != nil || strings.ContainsAny(python, " \t\r\n") {
		t.Fatalf("caller observer needs an absolute Python shebang path without whitespace: %q (%v)", python, err)
	}
	dir := filepath.Dir(d.program)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(map[string]any{
		"directory": d.dir, "git": kit.git, "jj": kit.jj,
		"step": filepath.Join(kit.hooks, "prepush-check"), "git_context": prepushGitContext,
	})
	if err != nil {
		t.Fatal(err)
	}
	observer := filepath.Join(dir, "observer.py")
	writeExecutable(t, observer, []byte("#!"+python+"\nsettings_json = "+strconv.Quote(string(settings))+"\n"+prepushCallerObserver))
	for _, name := range []string{"capture", "step", "native-git"} {
		if err := os.Symlink(observer, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "step")
}

const prepushCallerObserver = `
import base64
import hashlib
import json
import os
import selectors
import signal
import subprocess
import sys
import time

settings = json.loads(settings_json)
directory = settings["directory"]
# Python may coerce LC_CTYPE at startup; native payloads must inherit the original exec environment.
with open("/proc/self/environ", "rb") as source:
    environment = dict(
        (os.fsdecode(name), os.fsdecode(value))
        for name, value in (
            entry.split(b"=", 1) for entry in source.read().split(b"\0") if b"=" in entry
        )
    )
git_environment = {
    name: value for name, value in environment.items()
    if name not in settings["git_context"]
}

def write_json(name, value):
    with open(os.path.join(directory, name), "x", encoding="utf-8") as target:
        json.dump(value, target, indent=2, ensure_ascii=True)
        target.write("\n")

def record_error(boundary, error):
    with open(os.path.join(directory, "observer-errors.jsonl"), "a", encoding="utf-8") as target:
        json.dump({"boundary": boundary, "error": str(error)}, target, ensure_ascii=True)
        target.write("\n")

def command(argv):
    result = subprocess.run(
        argv, env=git_environment, stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False,
    )
    return {
        "argv": argv, "returncode": result.returncode,
        "stdout_base64": base64.b64encode(result.stdout).decode("ascii"),
        "stderr_base64": base64.b64encode(result.stderr).decode("ascii"),
    }

def git(*args):
    return command([settings["git"], *args])

def capture(boundary, payload):
    try:
        head = git("rev-parse", "--verify", "HEAD")
        if boundary == "baseline":
            if head["returncode"] != 0:
                raise RuntimeError("cannot fix original caller HEAD: " + json.dumps(head))
            original = base64.b64decode(head["stdout_base64"]).decode("ascii").strip()
            with open(os.path.join(directory, "original-head"), "x", encoding="ascii") as target:
                target.write(original + "\n")
            path = os.path.abspath(settings["jj"])
            resolved = os.path.realpath(path)
            digest = hashlib.sha256()
            with open(resolved, "rb") as native:
                for block in iter(lambda: native.read(1024 * 1024), b""):
                    digest.update(block)
            write_json("jj-identity.json", {
                "schema": 1, "path": path, "target": resolved,
                "sha256": digest.hexdigest(), "version": command([path, "--version"]),
                "cwd": os.getcwd(), "environment_names": sorted(environment),
            })
        else:
            with open(os.path.join(directory, "original-head"), encoding="ascii") as source:
                original = source.read().strip()
        state = {
            "schema": 1, "boundary": boundary, "time_ns": time.time_ns(),
            "pid": os.getpid(), "cwd": os.getcwd(), "original_head": original,
            "environment_names": sorted(environment),
            "git_environment_names": sorted(git_environment),
            "cleared_git_context": settings["git_context"], "payload": payload,
            "head": head, "symbolic_ref": git("symbolic-ref", "-q", "HEAD"),
            "index_tree": git("write-tree"),
            "staged_entries": git("ls-files", "--stage", "-z"),
            "staged_diff": git("diff", "--cached", "--binary", original),
            "tracked_diff": git("diff", "--binary", original),
        }
        suffix = "" if boundary in ("baseline", "whole-command-return") else "-" + str(os.getpid())
        write_json(boundary + suffix + ".json", state)
        return True
    except Exception as error:
        record_error(boundary, error)
        return False

def run_payload(mode, argv):
    payload = {
        "argv": argv, "cwd": os.getcwd(),
        "environment_names": sorted(environment),
    }
    child = None
    pending = []
    def forward(signum, frame):
        if child is None:
            pending.append(signum)
        else:
            try:
                os.kill(child.pid, signum)
            except ProcessLookupError:
                pass
    for signum in (signal.SIGHUP, signal.SIGINT, signal.SIGQUIT, signal.SIGTERM):
        if signal.getsignal(signum) != signal.SIG_IGN:
            signal.signal(signum, forward)
    if mode == "step":
        capture("step-entry", payload)
    child = subprocess.Popen(
        argv, env=environment, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        restore_signals=True,
    )
    for signum in pending:
        forward(signum, None)
    streams = selectors.DefaultSelector()
    streams.register(child.stdout, selectors.EVENT_READ, (1, []))
    streams.register(child.stderr, selectors.EVENT_READ, (2, []))
    output = {}
    while streams.get_map():
        for key, events in streams.select():
            fd, blocks = key.data
            block = os.read(key.fileobj.fileno(), 65536)
            if not block:
                streams.unregister(key.fileobj)
                key.fileobj.close()
                output[fd] = b"".join(blocks)
                continue
            blocks.append(block)
            view = memoryview(block)
            while view:
                try:
                    written = os.write(fd, view)
                    view = view[written:]
                except BrokenPipeError:
                    forward(signal.SIGPIPE, None)
                    break
    streams.close()
    status = child.wait()
    payload["returncode"] = status
    for fd, label in ((1, "stdout"), (2, "stderr")):
        name = mode + "-" + str(os.getpid()) + "." + label
        try:
            with open(os.path.join(directory, name), "xb") as target:
                target.write(output[fd])
        except Exception as error:
            record_error(mode + "-output", error)
        payload[label + "_file"] = name
    capture("step-return" if mode == "step" else "native-git-return", payload)
    if status < 0:
        signum = -status
        if signum != signal.SIGKILL:
            signal.signal(signum, signal.SIG_DFL)
        os.kill(os.getpid(), signum)
    os._exit(status)

mode = os.path.basename(sys.argv[0])
if mode == "capture":
    if len(sys.argv) != 2 or sys.argv[1] not in ("baseline", "whole-command-return"):
        raise SystemExit("capture requires baseline or whole-command-return")
    raise SystemExit(0 if capture(sys.argv[1], json.load(sys.stdin)) else 1)
if mode == "step":
    run_payload(mode, [settings["step"], *sys.argv[1:]])
elif mode == "native-git":
    run_payload(mode, sys.argv[1:])
else:
    raise SystemExit("unknown caller observer mode")
`
