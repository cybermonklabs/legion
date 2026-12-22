package leakguard_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
// events: work 10 s, 6 s past the 4-second merge-base timeout of the stand-in bazel/prepush.sh
// (testdata/prepush-standin/prepush.sh), room for its start, so a git that hangs in its merge base
// still leaves the commit incomplete inside the work (TestPushStepBoundsItsOwnGit), and twice what a
// clean commit's run takes before the next commit starts when its own git worktree remove runs to
// its timeout's kill (4 s; TestPushStepBoundsItsOwnGit's two worktrees left at the bound); grace
// 3 s, time enough to see the work alive between the bound's SIGTERM and timeout's SIGKILL
// (workLivesAtBound); each 3 s and kill 1 s, the cleanup's own; and bound 28 s, which leaves the
// cleanup the production bound's window: its deadline (deadline, 26 s) comes 13 s after timeout's
// SIGKILL at work + grace (13 s), as 238 s comes after 225 s, room for the wait of up to each
// seconds after the session's SIGTERM, a worktree command that runs to its kill and the removal of
// the registrations and the directory after it (TestPushStepEndsEveryProcessOfTheSession). Each
// second of work is a second of every case that waits for the bound.
var prepushScaledBound = prepushBound{bound: 28, work: 10, grace: 3, each: 3, kill: 1}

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
// takes its bounds from the test binary's deadline and testwait.DefaultSpan (programbound's
// linkedDeadline and linkedSpan), as cmd/legion's builds do, where the binary has a deadline.
type kitOnce struct {
	once sync.Once
	kit  *prepushKit
}

// The five kits the harness shares: the step as the head builds it, the same on the scaled bound,
// the same with the step taken out of the hook, and the step with gitKit's git first on its PATH,
// on the scaled bound and on the production bound.
var sharedKits struct{ step, bound, stepless, git, gitProduction kitOnce }

// get is the kit, built in sub of leakguard.PrepushHarnessDir as how says on the first call.
func (k *kitOnce) get(t *testing.T, sub string, how func(t *testing.T, dir string) kitBuild) *prepushKit {
	t.Helper()
	k.once.Do(func() {
		dir := filepath.Join(leakguard.PrepushHarnessDir, sub)
		b := how(t, dir)
		if end, ok := t.Deadline(); ok {
			b.deadline, b.span = end.Format(time.RFC3339Nano), testwait.DefaultSpan.String()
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
	return sharedKits.git.get(t, "git-stand-in", gitKitBuild(prepushScaledBound))
}

// gitProductionKit is gitKit on the production bound, the kit of a case that needs gitKit's hook
// but waits for no bound: on the scaled bound's 10 s of work, a loaded machine can start the
// stand-in only after the work's SIGTERM, and the case then reaches nothing it was written for
// (TestPushStepLeavesNoProcessWhenStopped, INFRA-7852).
func gitProductionKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.gitProduction.get(t, "git-stand-in-production", gitKitBuild(prepushProductionBound))
}

// gitKitBuild is the build of gitKit's hook and git on bound.
func gitKitBuild(bound prepushBound) func(t *testing.T, dir string) kitBuild {
	return func(t *testing.T, dir string) kitBuild {
		bin := standInBin(t, filepath.Join(dir, "stand-in"), map[string]func(string) string{"git": gitStandIn})
		legion := shellprefix.Literal(filepath.Join(dir, "legion"))
		return kitBuild{bound: bound, prefix: "PATH=" + shellprefix.Literal(bin) + ":$PATH\n" +
			"if [ -n \"${" + prepushHarnessHookStatus + ":-}\" ]; then\n" +
			"  trap : INT TERM HUP\n" +
			"  " + legion + " leak-check pre-push \"$@\"\n" +
			"  status=$?\n" +
			"  echo \"$status\" >\"$" + prepushHarnessHookStatus + "\"\n" +
			"  exit \"$status\"\n" +
			"fi"}
	}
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
// and the span its legion links (programbound's linkedDeadline and linkedSpan, none where the
// deadline is empty), lines the hook's copy runs before it execs legion (prefix), the trusted list
// its legion links (list), the kit's own list file where empty, and the bound its copy of
// prepush-check holds (bound), the production bound where zero.
type kitBuild struct {
	deadline, span, prefix, list string
	bound                        prepushBound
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
	built := kitLegion{
		dir: testcheckout.Dir(t), out: k.legion, roleState: filepath.Join(dir, "role-state"),
		stamps: filepath.Join(dir, "tls-stamps"), list: list, check: filepath.Join(k.hooks, "prepush-check"), deadline: b.deadline, span: b.span,
	}
	if out, err := buildLegion(built); err != nil {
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
	leakguard.RepointedCopy(t, "git", filepath.Join(k.bin, "git"), 0o755,
		[2]string{"real=/usr/bin/git", "real=" + shellprefix.Literal(k.git)},
		[2]string{"hooks=/opt/legion/githooks", "hooks=" + shellprefix.Literal(k.hooks)},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + shellprefix.Literal(k.legion)},
	)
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

// legionCompiled holds every build of legion behind the first one that succeeds: that build
// compiles the packages legion is built from into the go command's build cache, so each build after
// it, which differs in its link flags alone, compiles package main and links. Two first builds at
// once would each compile all of those packages, since the go command shares no compile between
// processes, and every test of the binary that needs a kit would wait on both.
var legionCompiled struct {
	mu   sync.Mutex
	done bool
}

// kitLegion is a kit's legion as buildLegion builds it: in dir, the checkout, to out, linking
// leakguardtest.LegionLinkFlags of roleState, stamps, list, check, deadline and span. Its caller
// names each of these strings, which as eight arguments in a row would still compile with two
// swapped.
type kitLegion struct {
	dir, out, roleState, stamps, list, check, deadline, span string
}

// buildLegion builds legion as l says and answers what go build printed. The link is composed
// here, beside the build, because cmd/legion's
// TestEveryLegionATestBuildsLinksNoNetworkOrReachesNoGuardRead reads each build's link in the
// declaration that makes it. A build runs alone until one has succeeded (legionCompiled), and
// beside the others after.
func buildLegion(l kitLegion) ([]byte, error) {
	ldflags := leakguardtest.LegionLinkFlags(l.roleState, l.stamps, l.list, l.check, l.deadline, l.span)
	build := func() ([]byte, error) {
		command := exec.Command("go", "build", "-ldflags", ldflags, "-o", l.out, "github.com/sjawhar/legion/daemon/cmd/legion")
		command.Dir = l.dir
		return command.CombinedOutput()
	}
	legionCompiled.mu.Lock()
	if legionCompiled.done {
		legionCompiled.mu.Unlock()
		return build()
	}
	defer legionCompiled.mu.Unlock()
	printed, err := build()
	legionCompiled.done = err == nil
	return printed, err
}

// prepushJJForce is docker/jj's assignment of its force word, the `--config=git.executable-path=`
// layer it gives every jj it runs. The pod's script writes $wrapper between two quotes, which is
// the TOML string of its own /opt/legion/bin/git but of no path that holds a `"` or a `\`, as a
// kit's git wrapper under the test's TMPDIR may: jj then refuses the value before the push. So
// buildKit's copy assigns the word as one single-quoted shell word whose value is the kit's git
// wrapper as one TOML basic string (workspace.TOMLString), which jj reads back byte for byte.
const prepushJJForce = `force="--config=git.executable-path=\"$wrapper\""`

// writeExecutable writes body to path as a program under the fork lock (testexec.WriteFile), since
// the harness's tests run beside each other (docs/testing/a-file-a-test-runs.md, "A file a test runs").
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
