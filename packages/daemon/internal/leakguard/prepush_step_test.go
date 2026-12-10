package leakguard_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// The push step's harness, which holds the step to its verdict of each pushed commit, to what it
// runs for a destination off the trusted list, and to how it ends when it cannot finish or is
// stopped:
// real `git push` and `jj git push` pushes through copies of a pod's git and jj wrappers
// (packages/daemon/docker/git and docker/jj) and of its pre-push hook (docker/githooks/pre-push),
// pointed at a legion built from the head, whose push step is the head's own script
// (docker/githooks/prepush-check), copied byte for byte, which runs each pushed commit's own
// bazel/prepush.sh. The wrappers run the real git and jj (fixturegit.CompiledGit and
// CompiledJJ). It is in package leakguard_test rather than beside wrappers_test.go's helpers,
// because internal/runtime/sandbox imports this package and the pushes carry the runtime's git
// settings (sandbox.GitConfigPairs), as a pod's role environment does.
//
// Each pushing repository is a jj repository colocated with its git repository, as a pod's
// workspace is, and each destination that must not read as local is a bare repository behind a git
// daemon of the test's own on 127.0.0.1 (fixturegit.ServeGitDaemon), Q, so that the leak check
// does not clear its push as one that can only write to this machine. Every commit the harness
// pushes holds the head's own consumer, bazel/prepush.sh (prepushConsumerFiles), beside a fixture
// of testdata/prepush-standin (prepushStandInFiles), but a commit of a case that holds no
// bazel/prepush.sh: a required-target catalog whose lint configuration marks //checks/... quality;
// a setup-bazel bootstrap that installs the commit's stand-in Bazel (standin/bazel) and refuses a
// tree that holds PREPFAIL; and the stand-in check check-fast.sh, which records its run in a
// directory the push names (prepushStandInLog) and fails for a tree that holds FAIL. Each push runs
// the real consumer and native verdict reader (the real //tools/bazelci/cmd/bazel-cache,
// prepushTool). The stand-in Bazel supplies the committed-input collector and required-target
// planner/runner interface, runs each requested check's work and writes native build events from
// what that work did. The native cases, whose preparation reads real sources, run real Bazel and
// the real //tools/bazelci/cmd/bazel-shards (prepushTool) instead (prepushNative). The consumer
// replaces TMPDIR with its own scratch/tmp and strips caller CI event and lint-input variables;
// the harness names its log through prepushStandInLog, which neither it nor the push step changes.
//
// Beside Q, the cases of the trusted list's reach and most cases of a step that cannot finish push
// to G, the listed repository of github.com (prepushGURL), which the GitHub stand-in serves
// (fixturegit.GitHubStandIn, and prepushGitHub for what a push to it carries), and the cases of
// unlisted destinations to hosts of their own (fixturegit.ServeGitHost, the git daemon, a path). A
// case whose step must meet a program of the test's first on its PATH puts it there: a git through
// a kit whose hook's copy puts it first (gitKit), since git puts its exec path, which holds a git,
// first on a hook's PATH, and any other program through the push's own PATH (prepushPush.path).
//
// Every go command the harness runs, its builds of legion and of the tools module's commands, runs
// in the checkout (testcheckout), since under Bazel the test's working directory is in its
// runfiles, which hold no Go module; the files it copies into a commit or a kit it reads from its
// working directory, which its data puts in the runfiles.

// The variables a push carries for the harness: the stand-in's log directory, the wrappers and the
// local bare repository of its nested push and the client it pushes with, the file whose being
// there lets a held stand-in run end (check-fast.sh); the real compiled verdict reader the
// stand-in Bazel builds (testdata/prepush-standin/bazel) and the bun a native case's repository
// rule installs with (prepushNative); the file the shared check appends git's update lines to
// (prepushCheck); the push's own mark, which every process the push starts inherits, so a process
// of it that is left is found by it; what gitKit's git and hook and the stand-in timeout of
// TestPushStepGoesOnWhenTheWorkEndsBeforeItsVerdicts do for the push; and the fixture's system-trust
// git directory.
const (
	prepushStandInLog          = "PREPUSH_STANDIN_LOG"
	prepushStandInWrappers     = "PREPUSH_STANDIN_WRAPPERS"
	prepushStandInLocal        = "PREPUSH_STANDIN_LOCAL"
	prepushStandInClient       = "PREPUSH_STANDIN_CLIENT"
	prepushStandInRelease      = "PREPUSH_STANDIN_RELEASE"
	prepushStandInBazelCache   = "PREPUSH_STANDIN_BAZEL_CACHE"
	prepushStandInBazelShards  = "PREPUSH_STANDIN_BAZEL_SHARDS"
	prepushHarnessBun          = "PREPUSH_HARNESS_BUN"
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
// wrappedJJAt); the push step names the commit's scratch parent and failure marker; and
// bazel/prepush.sh exports its shell controls, sets its own TMPDIR and lint-inputs carrier, takes
// the bazelisk home and its digest from H's setup-bazel bootstrap, and names its bounded Bazel,
// that Bazel's rc file, output base and tool manifest. The shared runner exports CI_BASE_SHA,
// REGISTRY_MODE and REGISTRY_HEAD_SHA. Python may set LC_CTYPE where the push's locale is C,
// coercing that locale for itself and its children (PEP 538), and the shells set their own.
// A name outside this list, or a value of the push's own that changed other than PATH and TMPDIR,
// is a variable the step gave a check, which checkRuns refuses: the step gives a check no secret.
var prepushAdded = []string{
	"GIT_EXEC_PATH",
	"LC_MESSAGES",
	"WRAPPED_JJ_AT",
	"PREPUSH_SCRATCH_PARENT", "PREPUSH_FAILURE_MARKER",
	"PYTHONDONTWRITEBYTECODE", "PREPUSH_GIT_COMMAND", "PREPUSH_RM_COMMAND",
	"TMPDIR", "CI_TOOLS_MANIFEST",
	"BAZELISK_HOME", "BAZELISK_VERIFY_SHA256",
	"BAZEL", "PREPUSH_BAZEL", "PREPUSH_BAZEL_RC", "PREPUSH_OUTPUT_BASE",
	"LEGION_LINT_INPUTS_DIR", "CI_BASE_SHA", "REGISTRY_MODE", "REGISTRY_HEAD_SHA",
	"LC_CTYPE",
	"PWD", "OLDPWD", "SHLVL", "_",
}

// prepushHost is the invented host of the harness's one private-name rule (prepushRules), a
// machine of an invented tailnet, as scripts/e2e/leak-guard-image-probe.sh names one. It is spelled
// in two pieces so that no line of this file holds a MagicDNS host whole, which
// .github/scripts/check-private-names.sh refuses.
const prepushHost = "pine-heron.quiet-harbor.ts" + ".net"

// prepushHostClass is the description of the harness's rule, which a refusal by it names.
const prepushHostClass = "names the invented tailnet host of the push step harness"

// prepushRules is the harness's rule file: one rule, for prepushHost and no other name, its full
// stops each a one-character class, so the rule's own text does not match it.
const prepushRules = `title = "the push step harness's own rules"

[[rules]]
id = "prepush_harness_host"
description = "` + prepushHostClass + `"
regex = '''pine-heron[.]quiet-harbor[.]ts[.]net'''
`

// prepushCheck is the shared public leak check of every push (PUBLIC_LEAK_CHECK): the guard runs it
// with git's update lines on its standard input, as the leak check read them, and it appends them
// to the file prepushCheckLog names and clears the push. That file is the leak check's log of the
// update lines it read, which TestPushStepSkipsADeletion and
// TestPushStepRunsNothingWhenTheLeakCheckRefuses read back.
const prepushCheck = "#!/bin/sh\ncat >>\"$" + prepushCheckLog + "\"\n"

// prepushZero is the object id git writes for a ref that is not there.
var prepushZero = strings.Repeat("0", 40)

// prepushKit is a legion built from the head for the harness, and the files its link names and the
// pushes run: the trusted list it reads (prepushRepositoriesFile), the hooks directory whose
// prepush-check it execs (prepushCheckPath) beside a copy of the pod's pre-push hook pointed at that
// legion, and copies of the pod's git and jj wrappers in bin, pointed at that legion, that hooks
// directory and the real git and jj.
type prepushKit struct {
	dir, legion, hooks, list, bin, git, jj string

	mu     sync.Mutex
	listed map[string]int
}

// kitOnce is a kit the whole test binary shares, built once, by the first test that asks for it,
// in a directory of the one TestMain makes and removes (leakguard.PrepushHarnessDir). Its legion
// takes its bounds from the test binary's deadline (programbound's linkedDeadline), as
// cmd/legion's builds do, where the binary has one.
type kitOnce struct {
	once sync.Once
	kit  *prepushKit
}

// The three kits the harness shares: the step as the head builds it, the same with the step taken
// out of the hook, and the step with gitKit's git first on its PATH.
var sharedKits struct{ step, stepless, git kitOnce }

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

// harnessKit is the kit of the step as the head builds it, in leakguard.PrepushHarnessDir itself.
func harnessKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.step.get(t, "", func(*testing.T, string) kitBuild { return kitBuild{prefix: prepushTrustPrefix} })
}

// prepushRoot is the root of the repository the test runs in, from the package's directory: the
// test's working directory under go test, and under Bazel its runfiles, which hold the files of
// the root that its data names. A go command runs in the checkout instead (testcheckout).
const prepushRoot = "../../../.."

// prepushToolBuilds is each command of the tools module, //tools/bazelci/cmd/<name>, that the
// harness runs, compiled once for the whole test binary in leakguard.PrepushHarnessDir:
// bazel-cache, the head's native verdict reader, which the stand-in Bazel of every push builds by
// linking that file where rules_go puts it (testdata/prepush-standin/bazel) and the Bazel of a
// native case by copying it (prepushNative), so each push reads its checks' native events with
// the real program; and bazel-shards, the head's real required-target planner and runner, which
// a native case's Bazel copies the same way.
var prepushToolBuilds = map[string]*prepushToolBuild{"bazel-cache": {}, "bazel-shards": {}}

// prepushToolBuild is one command's build, and the path it made.
type prepushToolBuild struct {
	once sync.Once
	path string
}

// prepushTool is the path of the head's compiled //tools/bazelci/cmd/<name>, which `go build`
// makes in the checkout's tools module on the first call for name.
func prepushTool(t *testing.T, name string) string {
	t.Helper()
	build, ok := prepushToolBuilds[name]
	if !ok {
		t.Fatalf("the harness builds no //tools/bazelci/cmd/%s", name)
	}
	build.once.Do(func() {
		path := filepath.Join(leakguard.PrepushHarnessDir, name)
		command := exec.Command("go", "build", "-o", path, "./bazelci/cmd/"+name)
		command.Dir = testcheckout.In(t, filepath.Join(prepushRoot, "tools"))
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("go build the head's //tools/bazelci/cmd/%s: %v\n%s", name, err, out)
		}
		build.path = path
	})
	if build.path == "" {
		t.Fatalf("the head's %s was not built: the test that first asked for it says why", name)
	}
	return build.path
}

// prepushStepCall is the decision's one call of the push step in leakCheckPrePush
// (cmd/legion/leak_check.go), which steplessKit's build takes out.
const prepushStepCall = "step = prepushStepOf(ctx, guard, dir, remote, url, lines, stderr)"

// steplessKit is the kit of the hook with the step taken out: its legion is the head's, built
// with the decision's one call of the step (prepushStepCall) made `step = nil` through go build's
// -overlay, so the hook runs the leak check alone, and nothing of the step's runs for any push. It
// is what a push to a destination off the list is compared with
// (TestPushStepTrustsNoUnlistedDestination): such a destination still reaches the step's
// decision, so taking it off the list takes nothing out. The overlay replaces the checkout's
// file, the one the go command reads (testcheckout).
func steplessKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.stepless.get(t, "stepless", func(t *testing.T, dir string) kitBuild {
		source := testcheckout.In(t, "../../cmd/legion/leak_check.go")
		read, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(read), prepushStepCall) != 1 {
			t.Fatalf("%s holds %q %d times, want once: the stepless kit takes that call out", source, prepushStepCall, strings.Count(string(read), prepushStepCall))
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		taken := filepath.Join(dir, "leak_check.go")
		body := strings.Replace(string(read), prepushStepCall, "step = nil // the push step taken out (prepush_step_test.go's steplessKit)", 1)
		if err := os.WriteFile(taken, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		overlay := filepath.Join(dir, "overlay.json")
		if err := os.WriteFile(overlay, []byte(fmt.Sprintf(`{"Replace": {%q: %q}}`, source, taken)), 0o600); err != nil {
			t.Fatal(err)
		}
		return kitBuild{prefix: prepushTrustPrefix, overlay: overlay}
	})
}

// gitKit is the kit whose hook's copy puts gitKit's git first on the PATH of the leak check and
// the step (gitStandIn), and, for a push that names a file in PREPUSH_HARNESS_HOOK_STATUS, runs
// legion as its child under a trap of SIGINT, SIGTERM and SIGHUP and writes its exit status to
// that file: git dies of a signal it shares with its hook and reads no status of the hook's, and
// a trapped signal comes back to its default in legion and the script after it, so the hook is
// as the pod's in all but that it outlives git to say how it ended.
func gitKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.git.get(t, "git-stand-in", func(t *testing.T, dir string) kitBuild {
		bin := filepath.Join(dir, "stand-in")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(bin, "git"), []byte(gitStandIn(fixturegit.CompiledGit(t))))
		legion := shellprefix.Literal(filepath.Join(dir, "legion"))
		return kitBuild{prefix: "PATH=" + shellprefix.Literal(bin) + ":$PATH\n" +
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
// the step runs: it runs real, the real git, for every call but those of the step's script and of
// the consumer it starts (a process whose environment holds PREPUSH_DIR, which the script sets and
// takes out of the consumer's, or PREPUSH_SCRATCH_PARENT, which it sets for the consumer) that
// PREPUSH_HARNESS_GIT names. With `merge-base` it hangs in the consumer's git merge-base, and with
// `rev-parse` in the step's git rev-parse that peels a pushed object (TestPushStepBoundsItsOwnGit);
// with `worktree-remove` it ignores SIGTERM and hangs in any git worktree remove of the step's
// cleanup or the consumer's (TestPushStepEndsEveryProcessOfTheSession), after it appends the
// command of its parent and its own arguments to the file PREPUSH_HARNESS_GIT_LOG names. A hang is
// a sleep that ends at the first signal it does not ignore, as a git that waits on its network or
// disk does.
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
// before it execs legion (prefix), and a go build -overlay file (overlay) that replaces source
// files of the head for the build.
type kitBuild struct{ deadline, prefix, overlay string }

// buildKit builds a kit in dir: legion, in the checkout (testcheckout), with the list's and the
// script's paths linked to files of dir, and the link flags cmd/legion's tests link
// (leakguardtest.NoCurlLinked, and a role state and TLS stamps directory of dir's), so the built
// legion runs no curl of the machine's and reaches no state of the pod's, and the rest as b says.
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
	ldflags := leakguardtest.NoCurlLinked +
		" -X main.ghRoleStateBase=" + filepath.Join(dir, "role-state") +
		" -X main.tlsTimeoutCurl=" + leakguardtest.NoCurl +
		" -X main.tlsTimeoutStampDir=" + filepath.Join(dir, "tls-stamps") +
		" -X main.prepushRepositoriesFile=" + k.list +
		" -X main.prepushCheckPath=" + filepath.Join(k.hooks, "prepush-check")
	if b.deadline != "" {
		ldflags += " -X github.com/sjawhar/legion/daemon/internal/programbound.linkedDeadline=" + b.deadline
	}
	args := []string{"build", "-ldflags", ldflags, "-o", k.legion}
	if b.overlay != "" {
		args = append(args, "-overlay", b.overlay)
	}
	build := exec.Command("go", append(args, "github.com/sjawhar/legion/daemon/cmd/legion")...)
	build.Dir = testcheckout.Dir(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build legion: %v\n%s", err, out)
	}
	script, err := os.ReadFile("../../docker/githooks/prepush-check")
	if err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(k.hooks, "prepush-check"), script)
	execs := "exec " + shellprefix.Literal(k.legion)
	if b.prefix != "" {
		execs = b.prefix + "\n" + execs
	}
	repointed(t, "githooks/pre-push", filepath.Join(k.hooks, "pre-push"), [2]string{"exec '/opt/legion/bin/legion'", execs})
	repointed(t, "git", filepath.Join(k.bin, "git"),
		[2]string{"real=/usr/bin/git", "real=" + k.git},
		[2]string{"hooks=/opt/legion/githooks", "hooks=" + k.hooks},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + k.legion},
	)
	repointed(t, "jj", filepath.Join(k.bin, "jj"),
		[2]string{"real=/usr/local/bin/jj", "real=" + k.jj},
		[2]string{"wrapper=/opt/legion/bin/git", "wrapper=" + filepath.Join(k.bin, "git")},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + k.legion},
	)
	return k
}

// repointed writes to path the file of packages/daemon/docker named name with each of pairs'
// replacements made once, as wrappers_test.go's wrapperCopy does, failing the test where one
// matches nothing, so no copy still names a pod's path.
func repointed(t *testing.T, name, path string, pairs ...[2]string) {
	t.Helper()
	read, err := os.ReadFile(filepath.Join("../../docker", name))
	if err != nil {
		t.Fatal(err)
	}
	script := string(read)
	for _, pair := range pairs {
		if !strings.Contains(script, pair[0]) {
			t.Fatalf("docker/%s holds no %q to repoint", name, pair[0])
		}
		script = strings.Replace(script, pair[0], pair[1], 1)
	}
	writeExecutable(t, path, []byte(script))
}

// writeExecutable writes body to path as a program under the fork lock (testexec.WriteFile), since
// the harness's tests run beside each other (docs/testing.md, "A file a test runs").
func writeExecutable(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := testexec.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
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

// prepushConsumerFiles are the head's files every fixture commit holds unchanged.
var prepushConsumerFiles = []string{"bazel/prepush.sh"}

// prepushStandInFiles is the rest of a mechanism case's commit: each path in the commit to its file
// of testdata/prepush-standin, the stand-in check, Bazel and its graph, the setup-bazel bootstrap,
// and the required-target CI definition, catalog and cold-seconds row.
var prepushStandInFiles = map[string]string{
	"check-fast.sh":      "check-fast.sh",
	"standin/bazel":      "bazel",
	"standin/graph.json": "graph.json",
	".github/actions/setup-bazel/bootstrap.sh": "bootstrap.sh",
	".github/workflows/ci.yaml":                "ci.yaml",
	".github/ci/configurations.json":           "configurations.json",
	".github/ci/cold-seconds.tsv":              "cold-seconds.tsv",
	"tools/bazelci/cmd/bazel-shards/main.go":   "main.go",
}

// prepushStandInPins are a mechanism case's pins, which bazel/prepush.sh keys the installation of
// the stand-in Bazel by and the fixture's bootstrap reads none of.
var prepushStandInPins = map[string]string{
	".bazelversion":         "prepush-harness-stand-in\n",
	".github/ci-tools.yaml": "# The push step harness's commits install their own stand-in Bazel: no tool row.\ntools: []\n",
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

// prepushRig is one case's destinations and the runner of its setup: its own git daemon, Q (a bare
// repository behind it, on the kit's trusted list, whose main holds three commits of the fixture,
// main[2] its tip, none of them a Bazel workspace), a home that setup and every push share, the
// head's compiled verdict reader, the rule file and the shared check.
type prepushRig struct {
	kit        *prepushKit
	root, home string
	setup      fixturegit.Runner
	daemon     *fixturegit.GitDaemon
	q, qURL    string
	main       []string
	// reader is the head's compiled bazel-cache (prepushTool), which each push names to the
	// stand-in Bazel.
	reader       string
	rules, check string
	// standIn is the mechanism fixture's files, by their paths in a commit: the head's consumer
	// files, testdata/prepush-standin's and the pins.
	standIn map[string]string
	// pairs is the runtime's git settings (sandbox.GitConfigPairs), which each push carries.
	pairs  [][2]string
	pushes int
}

func newPrepushRig(t *testing.T, kit *prepushKit) *prepushRig {
	t.Helper()
	root := t.TempDir()
	r := &prepushRig{kit: kit, root: root, home: filepath.Join(root, "home"), pairs: sandbox.GitConfigPairs()}
	r.setup = fixturegit.Isolated(t, r.home).With("GIT_ALLOW_PROTOCOL=git:file")
	r.reader = prepushTool(t, "bazel-cache")
	r.daemon = fixturegit.ServeGitDaemon(t, kit.git)
	r.q, r.qURL = r.daemon.Bare(r.setup, "q.git", "main")
	r.pinMaintenance(t, r.q)
	r.standIn = maps.Clone(prepushStandInPins)
	for _, name := range prepushConsumerFiles {
		r.standIn[name] = prepushFile(t, filepath.Join(prepushRoot, name))
	}
	for name, file := range prepushStandInFiles {
		r.standIn[name] = prepushFile(t, filepath.Join("testdata/prepush-standin", file))
	}
	// The same catalog serves stand-in and native cases on either supported runner architecture.
	switch runtime.GOARCH {
	case "amd64":
	case "arm64":
		r.standIn[".github/ci/configurations.json"] = strings.ReplaceAll(
			r.standIn[".github/ci/configurations.json"], `"architecture": "x86-64"`, `"architecture": "arm64"`)
	default:
		t.Fatalf("the push step fixture supports amd64 and arm64, not %s", runtime.GOARCH)
	}
	parent := ""
	for i := range 3 {
		var parents []string
		if parent != "" {
			parents = []string{parent}
		}
		parent = r.commit(t, r.q, r.tree(map[string]string{"README": fmt.Sprintf("main, commit %d\n", i)}), fmt.Sprintf("main %d", i), parents...)
		r.main = append(r.main, parent)
	}
	r.git(t, r.q, "update-ref", "refs/heads/main", parent)
	kit.trust(t, r.qURL)
	r.rules = filepath.Join(root, "private-name-rules.toml")
	if err := os.WriteFile(r.rules, []byte(prepushRules), 0o600); err != nil {
		t.Fatal(err)
	}
	r.check = filepath.Join(root, "public-leak-check.sh")
	writeExecutable(t, r.check, []byte(prepushCheck))
	return r
}

// git runs the real git in dir for the rig's setup and answers its trimmed output.
func (r *prepushRig) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return r.setup.Run(dir, append([]string{r.kit.git}, args...)...)
}

// jj runs the real jj in dir for the rig's setup.
func (r *prepushRig) jj(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return r.setup.Run(dir, append([]string{r.kit.jj}, args...)...)
}

// pinMaintenance turns off git's automatic maintenance in each repository, which would start a gc
// or maintenance that outlives the command behind it, so that what a push started reads as a
// process left by the push step.
func (r *prepushRig) pinMaintenance(t *testing.T, repos ...string) {
	t.Helper()
	for _, repo := range repos {
		r.git(t, repo, "config", "gc.auto", "0")
		r.git(t, repo, "config", "maintenance.auto", "false")
		r.git(t, repo, "config", "receive.autogc", "false")
	}
}

// tree is the mechanism fixture with files beside it, each a path in the tree to its content.
func (r *prepushRig) tree(files map[string]string) map[string]string {
	tree := maps.Clone(r.standIn)
	maps.Copy(tree, files)
	return tree
}

// withoutInterface is tree with no bazel/prepush.sh, as a commit made before main held one is.
func withoutInterface(tree map[string]string) map[string]string {
	delete(tree, "bazel/prepush.sh")
	return tree
}

// commit makes, in the git directory or repository at dir, a commit of tree with message and
// parents, by git's own plumbing, and answers it: no working tree, index or jj working copy is
// touched.
func (r *prepushRig) commit(t *testing.T, dir string, tree map[string]string, message string, parents ...string) string {
	t.Helper()
	args := []string{"commit-tree", r.mktree(t, dir, tree), "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return r.git(t, dir, args...)
}

// mktree writes, in the git directory or repository at dir, the tree of files, each a path under the
// tree to its content, and answers it: a file whose content begins with #! is a program (mode
// 100755), as the head's own scripts are, and each directory a path names is a tree of its own.
func (r *prepushRig) mktree(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	var entries strings.Builder
	subtrees := map[string]map[string]string{}
	for name, body := range files {
		if first, rest, nested := strings.Cut(name, "/"); nested {
			if subtrees[first] == nil {
				subtrees[first] = map[string]string{}
			}
			subtrees[first][rest] = body
			continue
		}
		mode := "100644"
		if strings.HasPrefix(body, "#!") {
			mode = "100755"
		}
		fmt.Fprintf(&entries, "%s blob %s\t%s\n", mode, r.gitIn(t, dir, body, "hash-object", "-w", "--stdin"), name)
	}
	for name, subtree := range subtrees {
		fmt.Fprintf(&entries, "040000 tree %s\t%s\n", r.mktree(t, dir, subtree), name)
	}
	return r.gitIn(t, dir, entries.String(), "mktree")
}

// gitIn is git in dir with stdin on its standard input, and its trimmed standard output.
func (r *prepushRig) gitIn(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	command := exec.Command(r.kit.git, args...)
	command.Dir, command.Env, command.Stdin = dir, r.setup.Env, strings.NewReader(stdin)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// repo is a new jj repository colocated with its git repository, name under the rig's root, as a
// pod's workspace is: its remote origin is url, fetched, and with head its remote-tracking ref of
// the default branch, refs/remotes/origin/HEAD, names refs/remotes/origin/main, as a clone's does.
func (r *prepushRig) repo(t *testing.T, name, url string, head bool) string {
	t.Helper()
	dir := filepath.Join(r.root, name)
	r.setup.Run(r.root, append([]string{r.kit.jj}, fixturegit.JJInit(dir, true)[1:]...)...)
	r.pinMaintenance(t, dir)
	r.jj(t, dir, "git", "remote", "add", "origin", url)
	r.jj(t, dir, "git", "fetch")
	if head {
		r.git(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	}
	return dir
}

// branch points refs/heads/<name> of repo at commit, and has jj import it as the bookmark name.
func (r *prepushRig) branch(t *testing.T, repo, name, commit string) {
	t.Helper()
	r.git(t, repo, "update-ref", "refs/heads/"+name, commit)
	r.jj(t, repo, "git", "import")
}

// land pushes each bookmark of names to origin with the real jj and the real git, no hook and no
// step, so the destination holds it and jj tracks it, as a ref a case then deletes or moves.
func (r *prepushRig) land(t *testing.T, repo string, names ...string) {
	t.Helper()
	args := []string{"--config", "git.executable-path=" + strconv.Quote(r.kit.git), "git", "push"}
	for _, name := range names {
		args = append(args, "-b", name)
	}
	r.jj(t, repo, args...)
}

// refs is every ref of the bare repository at dir with the object it names, one a line.
func (r *prepushRig) refs(t *testing.T, dir string) string {
	t.Helper()
	return r.git(t, dir, "for-each-ref", "--format=%(objectname) %(refname)")
}

// holds is the object refs/heads/<name> of the bare repository at dir names, "" for none: git
// rev-parse -q --verify answers a ref that is not there with status 1 alone, and any other failure
// fails the test.
func (r *prepushRig) holds(t *testing.T, dir, name string) string {
	t.Helper()
	out, err := r.setup.Try(dir, r.kit.git, "rev-parse", "-q", "--verify", "refs/heads/"+name)
	var exited *exec.ExitError
	switch {
	case err == nil:
		return strings.TrimSpace(out)
	case errors.As(err, &exited) && exited.ExitCode() == 1:
		return ""
	default:
		t.Fatalf("git rev-parse -q --verify refs/heads/%s in %s: %v\n%s", name, dir, err, out)
		return ""
	}
}

// mergeBase is the merge base of commit and refs/remotes/origin/HEAD in repo, as bazel/prepush.sh
// reads it, and "" where there is none: the ref is not there (git rev-parse -q --verify answers
// status 1 alone) or the two have no common history (git merge-base answers status 1 alone). Any
// other failure of either fails the test, so a read that broke is never taken for no base.
func (r *prepushRig) mergeBase(t *testing.T, repo, commit string) string {
	t.Helper()
	var exited *exec.ExitError
	if out, err := r.setup.Try(repo, r.kit.git, "rev-parse", "-q", "--verify", "refs/remotes/origin/HEAD"); err != nil {
		if errors.As(err, &exited) && exited.ExitCode() == 1 {
			return ""
		}
		t.Fatalf("git rev-parse -q --verify refs/remotes/origin/HEAD in %s: %v\n%s", repo, err, out)
	}
	out, err := r.setup.Try(repo, r.kit.git, "merge-base", commit, "refs/remotes/origin/HEAD")
	switch {
	case err == nil:
		return strings.TrimSpace(out)
	case errors.As(err, &exited) && exited.ExitCode() == 1:
		return ""
	default:
		t.Fatalf("git merge-base %s refs/remotes/origin/HEAD in %s: %v\n%s", commit, repo, err, out)
		return ""
	}
}

// prepushPush is one push of a case: its command line, whose first word git or jj names the kit's
// wrapper and any other word a program by its path; what the environment adds or replaces; the
// transports it may use (GIT_ALLOW_PROTOCOL, git where empty); and whether the recorder (strace)
// logs every program its process tree starts. The rest a case sets where it needs it: the kit
// whose wrappers, hook and legion the push runs (the rig's where nil); the directories its PATH
// holds first, and the system's directories after the wrappers (/usr/bin and /bin where empty);
// what the case does while the push runs (during); a session of the push's own, as a
// terminal's foreground group is, so a signal to its process group reaches git and the hook
// (setsid); and the worktrees git worktree list may name besides the repository's own once the
// push has ended: each under others.
type prepushPush struct {
	args      []string
	env       []string
	protocols string
	record    bool

	kit    *prepushKit
	path   []string
	system string
	during func(t *testing.T, run *prepushRunning)
	setsid bool
	others string
}

// prepushResult is what one push did: its output and exit status, its own directory (dir) and
// TMPDIR (tmp), the environment it ran with, each stand-in run and whether any stand-in wrote its
// sentinel, the update lines the leak check read, and, recorded, every program its process tree
// started; how long it took, the clock the step's first line printed (started, zero where the
// step printed none) and when it ended.
type prepushResult struct {
	// out is all the push printed, in the order it printed it, and stdout what of it went to its
	// standard output.
	out, stdout    string
	code           int
	dir, tmp       string
	env            map[string]string
	runs           []standInRun
	sentinel       bool
	lines          string
	programs       []prepushExec
	took           time.Duration
	started, ended time.Time
}

// prepushOutput is a push's output in the order it came, and its standard output apart. Each
// buffer holds its own lock: merged is what a case reads while the push runs, and stdout is read
// once the push has ended.
type prepushOutput struct {
	stdout, merged testlog.Buffer
}

// streams are the writers of a command's standard output, which goes to both buffers, and of its
// standard error, which goes to merged alone.
func (o *prepushOutput) streams() (stdout, stderr io.Writer) {
	return io.MultiWriter(&o.stdout, &o.merged), &o.merged
}

// standInRun is one run of the stand-in check, as check-fast.sh recorded it: its environment, its
// working directory, the worktree its own file came from (source), the commit that worktree holds
// (head), what its HEAD names (ref), the common git directory of the repository it is a worktree
// of (common), and the run's own directory.
type standInRun struct {
	env               map[string]string
	pwd, source, head string
	ref, common, dir  string
}

// prepushRunning is a push while it runs, which a case acts on then (prepushPush.during): its
// process, its own directory and its stand-in's log, and what it has printed so far. done is
// closed once the push has ended, which ends each wait of the case's.
type prepushRunning struct {
	pid          int
	dir, standIn string
	output       *prepushOutput
	done         <-chan struct{}
}

// printed is all the push has printed so far.
func (p *prepushRunning) printed() string {
	return p.output.String()
}

// String is all of the output so far, as a command still writes it.
func (o *prepushOutput) String() string {
	return o.merged.String()
}

// waitFor is whether cond, read every 50 ms, came true before the push ended.
func (p *prepushRunning) waitFor(cond func() bool) bool {
	for {
		if cond() {
			return true
		}
		select {
		case <-p.done:
			return cond()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// push runs p from repo and reads back what it did. Its environment is the rig's (environment).
// Once it ends, no process that carries its mark may be left (leftOf), by ten seconds after its
// end or by 240 s after the step's first line, whichever comes first, and git worktree list in
// repo must name no worktree but repo's own and those p allows. A process of it that is still
// there when the test ends is killed then (killMarked).
func (r *prepushRig) push(t *testing.T, repo string, p prepushPush) prepushResult {
	t.Helper()
	kit := p.kit
	if kit == nil {
		kit = r.kit
	}
	r.pushes++
	res := prepushResult{dir: filepath.Join(r.root, "pushes", strconv.Itoa(r.pushes))}
	res.tmp = filepath.Join(res.dir, "tmp")
	// However the case ends, each process that still carries the push's mark when the test ends is
	// killed then, by the pid the census read, so a case that failed leaves no process of its push
	// to the tests after it.
	mark := res.dir
	t.Cleanup(func() { killMarked(t, mark) })
	standIn := filepath.Join(res.dir, "stand-in")
	lines := filepath.Join(res.dir, "update-lines")
	env := r.environment(t, kit, res.dir, p)
	res.env = map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		res.env[name] = value
	}
	argv := slices.Clone(p.args)
	if argv[0] == "git" || argv[0] == "jj" {
		argv[0] = filepath.Join(kit.bin, argv[0])
	}
	trace := filepath.Join(res.dir, "trace")
	if p.record {
		strace, err := exec.LookPath("strace")
		if err != nil {
			t.Fatalf("the recorder of this case is strace, and the test's PATH holds none: %v", err)
		}
		// -v prints each program's environment whole, beside its arguments.
		argv = append([]string{strace, "-f", "-qq", "-v", "-e", "trace=execve", "-e", "signal=none", "-s", "65535", "-o", trace}, argv...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Dir, command.Env = repo, env
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = time.Second
	if p.setsid {
		// git dies of the case's signal at once, and the hook it ran, which holds the push's
		// output, goes on to its cleanup: the push has ended once that output closes.
		command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		command.WaitDelay = time.Minute
	}
	started := time.Now()
	var output prepushOutput
	command.Stdout, command.Stderr = output.streams()
	if err := command.Start(); err != nil {
		t.Fatalf("%s: %v", strings.Join(p.args, " "), err)
	}
	done := make(chan struct{})
	var acted sync.WaitGroup
	if p.during != nil {
		running := &prepushRunning{pid: command.Process.Pid, dir: res.dir, standIn: standIn, output: &output, done: done}
		acted.Go(func() { p.during(t, running) })
	}
	err := command.Wait()
	res.ended = time.Now()
	close(done)
	acted.Wait()
	res.took = res.ended.Sub(started)
	res.out, res.stdout = output.merged.String(), output.stdout.String()
	var exited *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exited):
		res.code = exited.ExitCode()
	default:
		t.Fatalf("%s: %v\n%s", strings.Join(p.args, " "), err, res.out)
	}
	t.Logf("%s (in %s, %s) exited %d:\n%s", strings.Join(p.args, " "), filepath.Base(repo), res.took.Round(time.Millisecond), res.code, res.out)
	deadline := res.ended.Add(10 * time.Second)
	if clock := prepushStarted.FindStringSubmatch(res.out); clock != nil {
		seconds, err := strconv.ParseInt(clock[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		res.started = time.Unix(seconds, 0)
		// The line prints whole seconds, so the step started within the second after it.
		if bound := res.started.Add(241 * time.Second); bound.Before(deadline) {
			deadline = bound
		}
	}
	if left := leftOf(t, res.dir, deadline); len(left) > 0 {
		t.Errorf("processes the push started are left after it ended:\n%s", strings.Join(left, "\n"))
	}
	worktrees := r.worktrees(t, repo)
	others := slices.DeleteFunc(slices.Clone(worktrees[min(1, len(worktrees)):]), func(worktree string) bool {
		return p.others != "" && strings.HasPrefix(worktree, p.others+"/")
	})
	if len(worktrees) == 0 || len(others) > 0 {
		t.Errorf("git worktree list names %q after the push, want the repository's own worktree alone", worktrees)
	}
	res.runs = standInRuns(t, standIn)
	if _, err := os.Stat(filepath.Join(standIn, "sentinel")); err == nil {
		res.sentinel = true
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if read, err := os.ReadFile(lines); err == nil {
		res.lines = string(read)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if p.record {
		res.programs = programsOf(t, trace, res.dir)
	}
	return res
}

// prepushStarted is the step's first line, which holds the clock it started at.
var prepushStarted = regexp.MustCompile(`prepush: started at ([0-9]+), bound 240 s`)

// environment is the environment of a push of p through kit whose own directory is dir, which it
// makes: the rig's home, whose cache bazel/prepush.sh keeps its tools, output base and evidence in
// as a role's home holds them, a TMPDIR (dir/tmp) of the push's own, git's identity and no
// configuration file but the repository's, the runtime's git settings (sandbox.GitConfigPairs, as
// GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n and GIT_CONFIG_VALUE_n) and GIT_TERMINAL_PROMPT=0, its
// transports, the rig's rule file and shared check, the stand-in's log (dir/stand-in), the head's
// compiled verdict reader, the push's mark, and a PATH of p's directories, the wrappers and the
// system's programs: nothing more of the test process's, so a stand-in run's environment shows
// what the step added. p's own variables come last.
func (r *prepushRig) environment(t *testing.T, kit *prepushKit, dir string, p prepushPush) []string {
	t.Helper()
	for _, sub := range []string{filepath.Join(dir, "tmp"), filepath.Join(dir, "stand-in")} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	protocols := p.protocols
	if protocols == "" {
		protocols = "git"
	}
	system := p.system
	if system == "" {
		system = "/usr/bin:/bin"
	}
	env := slices.Concat([]string{"PATH=" + strings.Join(slices.Concat(p.path, []string{kit.bin, system}), ":")}, fixtureenv.Home(r.home), []string{
		"TMPDIR=" + filepath.Join(dir, "tmp"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid",
		"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid",
		"GIT_CONFIG_COUNT=" + strconv.Itoa(len(r.pairs)),
	})
	for i, pair := range r.pairs {
		env = append(env, "GIT_CONFIG_KEY_"+strconv.Itoa(i)+"="+pair[0], "GIT_CONFIG_VALUE_"+strconv.Itoa(i)+"="+pair[1])
	}
	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL="+protocols,
		leakguard.CheckVar+"="+r.check, prepushCheckLog+"="+filepath.Join(dir, "update-lines"),
		leakguard.RulesFileVar+"="+r.rules,
		prepushStandInLog+"="+filepath.Join(dir, "stand-in"),
		prepushStandInBazelCache+"="+r.reader,
		prepushPushMark+"="+dir,
	)
	return append(env, p.env...)
}

// prepushProcess is a process as /proc shows it: its pid, its command line, its environment, and
// the fields of its stat after the command's name (its state, its parent, its process group, its
// session, and on).
type prepushProcess struct {
	pid     int
	argv    []string
	environ []byte
	stat    []string
}

// processesOf is each process, but a zombie, whose environment holds the mark of the push whose
// directory is dir, or why the process table could not be read, which is no answer that no process
// is left.
func processesOf(dir string) ([]prepushProcess, error) {
	mark := []byte(prepushPushMark + "=" + dir + "\x00")
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	var found []prepushProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		environ, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil || !bytes.HasPrefix(environ, mark) && !bytes.Contains(environ, append([]byte{0}, mark...)) {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(fields) < 4 || fields[0] == "Z" {
			continue
		}
		cmdline, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		found = append(found, prepushProcess{pid: pid, argv: strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00"), environ: environ, stat: fields})
	}
	return found, nil
}

// leftOf is each process, but a zombie, whose environment holds the mark of the push whose
// directory is dir, waited for until deadline to go: a process the step killed may take a moment
// to be reaped. Each is its pid and command line. A process table it cannot read fails the test.
func leftOf(t *testing.T, dir string, deadline time.Time) []string {
	t.Helper()
	for ; ; time.Sleep(100 * time.Millisecond) {
		processes, err := processesOf(dir)
		if err != nil {
			t.Fatal(err)
		}
		var left []string
		for _, process := range processes {
			left = append(left, strconv.Itoa(process.pid)+": "+strings.Join(process.argv, " "))
		}
		if len(left) == 0 || time.Now().After(deadline) {
			return left
		}
	}
}

// killMarked kills with SIGKILL each process the census finds with the mark of the push or the
// hand run whose directory is dir, by the pid the census read, and fails the test where it cannot
// read the process table. Its callers are cleanups, once no process of the push may still run.
func killMarked(t testing.TB, dir string) {
	processes, err := processesOf(dir)
	if err != nil {
		t.Error(err)
		return
	}
	for _, process := range processes {
		_ = syscall.Kill(process.pid, syscall.SIGKILL)
	}
}

// worktrees is each worktree git worktree list names for repo.
func (r *prepushRig) worktrees(t *testing.T, repo string) []string {
	t.Helper()
	var worktrees []string
	for line := range strings.Lines(r.git(t, repo, "worktree", "list", "--porcelain")) {
		if path, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "worktree "); ok {
			worktrees = append(worktrees, path)
		}
	}
	return worktrees
}

// standInRuns is each stand-in run recorded under log, in the order the runs came.
func standInRuns(t *testing.T, log string) []standInRun {
	t.Helper()
	index, err := os.ReadFile(filepath.Join(log, "runs"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var runs []standInRun
	for line := range strings.Lines(string(index)) {
		dir := strings.TrimSuffix(line, "\n")
		run := standInRun{dir: dir, env: map[string]string{}}
		read := func(name string) string {
			body, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("the stand-in run %s: %v", dir, err)
			}
			return string(body)
		}
		for entry := range strings.SplitSeq(strings.TrimSuffix(read("env"), "\x00"), "\x00") {
			name, value, _ := strings.Cut(entry, "=")
			run.env[name] = value
		}
		run.pwd = strings.TrimSpace(read("pwd"))
		run.source = strings.TrimSpace(read("source"))
		run.head = strings.TrimSpace(read("head"))
		run.ref = strings.TrimSpace(read("ref"))
		run.common = strings.TrimSpace(read("common"))
		runs = append(runs, run)
	}
	return runs
}

// prepushPidChanged is how strace ends the line of an execve a thread made when the process takes
// its leader's pid, which the line that resumes it is under: ` <pid changed to <pid> ...>`.
var prepushPidChanged = regexp.MustCompile(` <pid changed to ([0-9]+) \.\.\.>$`)

// programsOf is every program strace logged in trace as started, with its arguments, with dir, the
// push's own directory, written <push> in each, and its environment, sorted by the arguments: two
// pushes that started the same programs give the same list, whatever order their processes ran in.
func programsOf(t *testing.T, trace, dir string) []prepushExec {
	t.Helper()
	read, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("the recorder wrote no log: %v", err)
	}
	// An execve strace could not print whole is left unfinished on the line of the thread that
	// made it and resumed on the line of the process: under a thread of a multi-threaded program,
	// legion's or jj's, the process takes the pid of its leader, and strace says so on the
	// unfinished line, or, now and then, does not; a line that resumes an execve of a pid with
	// none unfinished resumes the one execve left unfinished, where one alone is.
	unfinished := map[string]string{}
	var programs []prepushExec
	for line := range strings.Lines(string(read)) {
		line = strings.TrimSuffix(line, "\n")
		pid, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		rest = strings.TrimLeft(rest, " ")
		var call string
		switch {
		case strings.HasPrefix(rest, "execve("):
			call = strings.TrimPrefix(rest, "execve(")
			if before, ok := strings.CutSuffix(call, " <unfinished ...>"); ok {
				unfinished[pid] = before
				continue
			}
			if changed := prepushPidChanged.FindStringSubmatchIndex(call); changed != nil {
				unfinished[call[changed[2]:changed[3]]] = call[:changed[0]]
				continue
			}
		case strings.HasPrefix(rest, "<... execve resumed>"):
			before, ok := unfinished[pid]
			if !ok && len(unfinished) == 1 {
				for other, call := range unfinished {
					pid, before, ok = other, call, true
				}
			}
			if !ok {
				t.Fatalf("the recorder's line %q resumes an execve it did not start", line)
			}
			call = before + strings.TrimPrefix(rest, "<... execve resumed>")
			delete(unfinished, pid)
		default:
			continue
		}
		if !strings.HasSuffix(call, " = 0") {
			continue
		}
		program, env, err := straceProgram(call)
		if err != nil {
			t.Fatalf("the recorder's line %q: %v", line, err)
		}
		for i := range program {
			program[i] = strings.ReplaceAll(program[i], dir, "<push>")
		}
		programs = append(programs, prepushExec{argv: program, env: env})
	}
	sortPrograms(programs)
	return programs
}

// sortPrograms sorts programs by their arguments.
func sortPrograms(programs []prepushExec) {
	slices.SortFunc(programs, func(a, b prepushExec) int {
		return strings.Compare(strings.Join(a.argv, "\x00"), strings.Join(b.argv, "\x00"))
	})
}

// atKit is programs with kitDir, the directory of the kit the push ran, written <kit> in each, and
// sorted again: two pushes through two kits' copies of the wrappers and hook that started the
// same programs give the same list.
func atKit(programs []prepushExec, kitDir string) []prepushExec {
	normal := make([]prepushExec, len(programs))
	for i, program := range programs {
		argv := make([]string, len(program.argv))
		for j, arg := range program.argv {
			argv[j] = strings.ReplaceAll(arg, kitDir, "<kit>")
		}
		normal[i] = prepushExec{argv: argv, env: program.env}
	}
	sortPrograms(normal)
	return normal
}

// prepushExec is one program the recorder logged as started: its path and then its arguments, and
// the environment it was started with.
type prepushExec struct {
	argv, env []string
}

// straceProgram is the path and the arguments of one execve, and its environment, as strace -v
// prints its arguments: `"<path>", ["<arg>", …], ["<name>=<value>", …]`, each string in C's
// escapes.
func straceProgram(call string) (program, env []string, err error) {
	path, rest, err := straceString(call)
	if err != nil {
		return nil, nil, err
	}
	program = []string{path}
	for _, list := range []*[]string{&program, &env} {
		var ok bool
		if rest, ok = strings.CutPrefix(rest, ", ["); !ok {
			return nil, nil, fmt.Errorf("no list of strings where %q stands", rest)
		}
		for !strings.HasPrefix(rest, "]") {
			var word string
			if word, rest, err = straceString(rest); err != nil {
				return nil, nil, err
			}
			*list = append(*list, word)
			rest = strings.TrimPrefix(rest, ", ")
		}
		rest = strings.TrimPrefix(rest, "]")
	}
	return program, env, nil
}

// straceString reads the quoted string s starts with and answers it and what follows it.
func straceString(s string) (string, string, error) {
	if !strings.HasPrefix(s, `"`) {
		return "", "", fmt.Errorf("no string at %q", s)
	}
	var out strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			rest := s[i+1:]
			// strace marks a string it cut with "..." after the quote; -s 65535 cuts none.
			if strings.HasPrefix(rest, "...") {
				return "", "", fmt.Errorf("strace cut the string %q", s[:i+1])
			}
			return out.String(), rest, nil
		case c != '\\':
			out.WriteByte(c)
		case i+1 < len(s):
			i++
			switch e := s[i]; e {
			case 'n':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			case 'r':
				out.WriteByte('\r')
			case 'v':
				out.WriteByte('\v')
			case 'f':
				out.WriteByte('\f')
			case 'x':
				value, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
				if err != nil {
					return "", "", err
				}
				out.WriteByte(byte(value))
				i += 2
			case '0', '1', '2', '3', '4', '5', '6', '7':
				end := i
				for end < len(s) && end < i+3 && s[end] >= '0' && s[end] <= '7' {
					end++
				}
				value, err := strconv.ParseUint(s[i:end], 8, 8)
				if err != nil {
					return "", "", err
				}
				out.WriteByte(byte(value))
				i = end - 1
			default:
				out.WriteByte(e)
			}
		}
	}
	return "", "", fmt.Errorf("an unterminated string at %q", s)
}

// checkRuns holds res's stand-in runs to one run for each of commits, in order, from repo, each as
// the step runs a commit's own bazel/prepush.sh and the stand-in Bazel hands the check the
// environment bazel/prepush.sh started Bazel with: the check came from the private worktree of the
// pushed commit (checkWorktrees) and ran from its root; the push step named the commit's own
// directory under the push's (PREPUSH_SCRATCH_PARENT) and its failure marker there
// (PREPUSH_FAILURE_MARKER); the runner named the commit as REGISTRY_HEAD_SHA, the registry mode as
// head and the merge base as CI_BASE_SHA, matching the lint-inputs carrier's comparison fact;
// TMPDIR is this worktree's scratch/tmp, not the push's; none of PREPUSH_DIR and the eight Git
// context variables; the runtime's git settings and GIT_TERMINAL_PROMPT as the push set them; and
// no variable the push did not carry but those prepushAdded names, and no value of the push's own
// changed but PATH's and TMPDIR's, so the step and bazel/prepush.sh gave the checks no secret.
func (r *prepushRig) checkRuns(t *testing.T, repo string, res prepushResult, commits ...string) {
	t.Helper()
	for i, run := range r.checkWorktrees(t, repo, res, commits) {
		commit := commits[i]
		if run.pwd != run.source {
			t.Errorf("the run of %s ran in %s, want the root of the worktree its check came from, %s", commit, run.pwd, run.source)
		}
		parent := run.env["PREPUSH_SCRATCH_PARENT"]
		if push := filepath.Dir(filepath.Dir(parent)); filepath.Dir(push) != res.tmp || !strings.HasPrefix(filepath.Base(push), "tmp.") ||
			filepath.Base(filepath.Dir(parent)) != "scratch" || filepath.Base(parent) != commit {
			t.Errorf("the run of %s had PREPUSH_SCRATCH_PARENT=%q, want <the push's own directory>/scratch/%s, the push's directory made by mktemp -d in its TMPDIR %s", commit, parent, commit, res.tmp)
		}
		if got, want := run.env["PREPUSH_FAILURE_MARKER"], parent+"/native-failures"; got != want {
			t.Errorf("the run of %s had PREPUSH_FAILURE_MARKER=%q, want %q in the commit's own directory", commit, got, want)
		}
		if got := run.env["REGISTRY_HEAD_SHA"]; got != commit {
			t.Errorf("the run of %s had REGISTRY_HEAD_SHA=%q, want the pushed commit", commit, got)
		}
		base := r.mergeBase(t, repo, commit)
		if got, set := run.env["CI_BASE_SHA"]; !set || got != base {
			t.Errorf("the run of %s had CI_BASE_SHA=%q (set %t), want %q, the merge base of the commit and refs/remotes/origin/HEAD", commit, got, set, base)
		}
		if got := run.env["REGISTRY_MODE"]; got != "head" {
			t.Errorf("the run of %s had REGISTRY_MODE=%q, want head", commit, got)
		}
		scratch := filepath.Dir(filepath.Dir(run.source))
		givenScratch := filepath.Join(parent, filepath.Base(scratch))
		if got, want := run.env["TMPDIR"], filepath.Join(scratch, "tmp"); got != want && got != filepath.Join(givenScratch, "tmp") {
			t.Errorf("the run of %s had TMPDIR=%q, want %q or its given path, not the push's %q", commit, got, want, res.env["TMPDIR"])
		}
		if got, want := run.env["LEGION_LINT_INPUTS_DIR"], filepath.Join(givenScratch, "lint-inputs"); got != want {
			t.Errorf("the run of %s had LEGION_LINT_INPUTS_DIR=%q, want %q in its scratch", commit, got, want)
		}
		var inputs struct {
			Comparison map[string]string `json:"comparison"`
		}
		if err := json.Unmarshal([]byte(prepushFile(t, filepath.Join(run.dir, "lint-inputs"))), &inputs); err != nil {
			t.Fatalf("the run of %s recorded unreadable lint-inputs: %v", commit, err)
		}
		wantComparison := map[string]string{"kind": "none"}
		if base != "" {
			wantComparison = map[string]string{"kind": "base", "base": base}
		}
		if !maps.Equal(inputs.Comparison, wantComparison) {
			t.Errorf("the run of %s had lint-inputs comparison %v, want %v", commit, inputs.Comparison, wantComparison)
		}
		if value, ok := run.env["PREPUSH_DIR"]; ok {
			t.Errorf("the run of %s saw PREPUSH_DIR=%q, which the step takes out", commit, value)
		}
		for i, pair := range r.pairs {
			key, value := "GIT_CONFIG_KEY_"+strconv.Itoa(i), "GIT_CONFIG_VALUE_"+strconv.Itoa(i)
			if run.env[key] != pair[0] || run.env[value] != pair[1] {
				t.Errorf("the run of %s saw %s=%q and %s=%q, want the runtime's %q and %q", commit, key, run.env[key], value, run.env[value], pair[0], pair[1])
			}
		}
		for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_TERMINAL_PROMPT"} {
			if got, want := run.env[name], res.env[name]; got != want {
				t.Errorf("the run of %s saw %s=%q, want %q as the push set it", commit, name, got, want)
			}
		}
		for name, value := range run.env {
			pushed, carried := res.env[name]
			switch {
			case carried && name != "PATH" && name != "TMPDIR" && value != pushed:
				t.Errorf("the run of %s saw %s=%q, which the push set to %q", commit, name, value, pushed)
			case !carried && !slices.Contains(prepushAdded, name):
				t.Errorf("the run of %s saw %s=%q, which the push did not carry and no program between it and the check adds", commit, name, value)
			}
		}
	}
}

// checkWorktrees holds res's runs to one run for each of commits, in order, from repo, each a check
// of the commit's own private worktree, and answers the runs: the commit its check's worktree
// holds is the pushed commit; that worktree is the one bazel/prepush.sh makes for it,
// <the push's own directory>/scratch/<commit>/prepush.<random>/worktrees/head, under the push's
// TMPDIR, outside the checkout's working tree; its HEAD is detached; and it is a worktree of repo's
// own repository, which bazel/prepush.sh found from the root of repo's working tree; and the check
// saw none of the eight Git context variables.
func (r *prepushRig) checkWorktrees(t *testing.T, repo string, res prepushResult, commits []string) []standInRun {
	t.Helper()
	var ran []string
	for _, run := range res.runs {
		ran = append(ran, run.head)
	}
	if !slices.Equal(ran, commits) {
		t.Fatalf("the stand-in ran on the worktree commits %q, want %q, one run each in the order of git's lines", ran, commits)
	}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(res.tmp)
	if err != nil {
		t.Fatal(err)
	}
	common, err := filepath.EvalSymlinks(filepath.Join(root, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	for i, run := range res.runs {
		commit := commits[i]
		worktrees := filepath.Dir(run.source)
		scratch := filepath.Dir(worktrees)
		parent := filepath.Dir(scratch)
		push := filepath.Dir(filepath.Dir(parent))
		if filepath.Base(run.source) != "head" || filepath.Base(worktrees) != "worktrees" || !strings.HasPrefix(filepath.Base(scratch), "prepush.") ||
			filepath.Base(parent) != commit || filepath.Base(filepath.Dir(parent)) != "scratch" ||
			filepath.Dir(push) != tmp || !strings.HasPrefix(filepath.Base(push), "tmp.") {
			t.Errorf("the check of %s came from %s, want bazel/prepush.sh's private worktree <the push's own directory>/scratch/%s/prepush.<random>/worktrees/head, the push's directory made by mktemp -d in its TMPDIR %s", commit, run.source, commit, tmp)
		}
		if run.source == root || strings.HasPrefix(run.source, root+"/") {
			t.Errorf("the check of %s came from %s, inside the checkout's working tree %s", commit, run.source, root)
		}
		if run.ref != "HEAD" {
			t.Errorf("the worktree the check of %s came from has HEAD naming %q, want it detached", commit, run.ref)
		}
		if got, err := filepath.EvalSymlinks(run.common); err != nil || got != common {
			t.Errorf("the worktree the check of %s came from is one of the repository %q (%v), want the checkout's own, %s", commit, run.common, err, common)
		}
		for _, name := range prepushGitContext {
			if value, ok := run.env[name]; ok {
				t.Errorf("the run of %s saw %s=%q, one of the Git context variables the step takes out", commit, name, value)
			}
		}
	}
	return res.runs
}

// prepushClient is the client a case pushes with, `git push` or `jj git push`, and the command
// line of a push of refs to origin: a ref is a branch's name, or `:<name>` for a deletion, which
// for jj is a bookmark the case deleted first (deleteBookmark).
type prepushClient string

const (
	gitClient prepushClient = "git"
	jjClient  prepushClient = "jj"
)

func (c prepushClient) push(refs ...string) []string {
	if c == gitClient {
		return append([]string{"git", "push", "origin"}, refs...)
	}
	args := []string{"jj", "git", "push"}
	for _, ref := range refs {
		args = append(args, "-b", strings.TrimPrefix(ref, ":"))
	}
	return args
}

// deleteBookmark readies a deletion of name for c: jj pushes the deletion of a bookmark it tracks
// once the bookmark is gone, and git needs nothing, its refspec `:<name>` being the deletion.
func (c prepushClient) deleteBookmark(t *testing.T, r *prepushRig, repo, name string) {
	t.Helper()
	if c == jjClient {
		r.jj(t, repo, "bookmark", "delete", name)
	}
}

// line is the update line git writes to a pre-push hook for name at local, the ref the
// destination holds at remote (prepushZero for none): git names the local ref refs/heads/<name>
// for `git push origin <name>`, and jj's refspec names the commit itself; a deletion is
// `(delete)` with no object.
func (c prepushClient) line(name, local, remote string) string {
	ref := "refs/heads/" + name
	switch {
	case local == prepushZero:
		return "(delete) " + prepushZero + " " + ref + " " + remote + "\n"
	case c == gitClient:
		return ref + " " + local + " " + ref + " " + remote + "\n"
	default:
		return local + " " + local + " " + ref + " " + remote + "\n"
	}
}

// eachClient runs run as a subtest of t for each client, beside each other.
func eachClient(t *testing.T, run func(t *testing.T, client prepushClient)) {
	for _, client := range []prepushClient{gitClient, jjClient} {
		name := "git push"
		if client == jjClient {
			name = "jj git push"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, client)
		})
	}
}

// prepushCheckLabel is the check of the fixture's graph whose work is check-fast.sh, and so the
// check a FAIL of the harness's comes from.
const prepushCheckLabel = "//checks:fast"

// refusedFail holds res to a refusal of the push to Q by the step for a FAIL of each of failed
// (refusedAt), whose failing check, //checks:fast, bazel/prepush.sh's native verdict names.
func (r *prepushRig) refusedFail(t *testing.T, res prepushResult, before string, failed ...string) {
	t.Helper()
	r.refusedAt(t, res, r.q, before, failed...)
	failedChecks(t, res, prepushCheckLabel)
}

// failedChecks fails the test unless the push's output holds, for each of labels, the line in which
// bazel/prepush.sh reports that check's native verdict a FAIL.
func failedChecks(t *testing.T, res prepushResult, labels ...string) {
	t.Helper()
	for _, label := range labels {
		if !regexp.MustCompile(`(?m)prepush: ` + regexp.QuoteMeta(label) + `: FAIL;`).MatchString(res.out) {
			t.Errorf("the push's output holds no native verdict of bazel/prepush.sh's that names the failed check %s", label)
		}
	}
}

// refusedAt holds res to a refusal of the push by the step for a FAIL of each of failed: the
// refusal line below the checks' own output that names them and no ref of the bare repository dest
// changed from before (refusedFor), and the FAIL line of each commit.
func (r *prepushRig) refusedAt(t *testing.T, res prepushResult, dest, before string, failed ...string) {
	t.Helper()
	r.refusedFor(t, res, dest, before, failed...)
	for _, commit := range failed {
		if !strings.Contains(res.out, "prepush "+commit+": FAIL") {
			t.Errorf("the push's output holds no line `prepush %s: FAIL`", commit)
		}
	}
}

// refusedFor holds res to a push refused by the step's refusal line, which names each of failed,
// with no ref of the bare repository dest changed from before.
func (r *prepushRig) refusedFor(t *testing.T, res prepushResult, dest, before string, failed ...string) {
	t.Helper()
	if res.code == 0 {
		t.Fatalf("the push exited 0, want it refused for a FAIL of %q", failed)
	}
	refusal := "prepush: the push is refused, since a check failed on " + strings.Join(failed, " ")
	if !regexp.MustCompile(`(?m)` + regexp.QuoteMeta(refusal) + `[ \t]*$`).MatchString(res.out) {
		t.Errorf("the push's output holds no refusal line %q", refusal)
	}
	if after := r.refs(t, dest); after != before {
		t.Errorf("the destination's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
	}
}

// landed holds res to a push that exited 0 with Q holding each of names at its commit, a pair
// apiece.
func (r *prepushRig) landed(t *testing.T, res prepushResult, dest string, pairs ...string) {
	t.Helper()
	if res.code != 0 {
		t.Fatalf("the push exited %d, want it to reach its destination", res.code)
	}
	for i := 0; i < len(pairs); i += 2 {
		if got := r.holds(t, dest, pairs[i]); got != pairs[i+1] {
			t.Errorf("the destination's %s is %q after the push, want %s", pairs[i], got, pairs[i+1])
		}
	}
}

// A push of a commit that holds FAIL, from a clean checkout, is refused before any ref reaches
// Q, and the refusal names the commit with FAIL and its failing check.
func TestPushStepRefusesAFailingCommit(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "a", fail)
		before := r.refs(t, r.q)
		res := r.push(t, repo, prepushPush{args: client.push("a")})
		r.refusedFail(t, res, before, fail)
		r.checkRuns(t, repo, res, fail)
	})
}

// saysLine fails the test unless the push's output holds each of lines as a line of its own, as
// git prints it or as jj passes on a line its git printed (after `git: `, with blanks after it).
func saysLine(t *testing.T, res prepushResult, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !regexp.MustCompile(`(?m)^(git: )?` + regexp.QuoteMeta(line) + `[ \t]*$`).MatchString(res.out) {
			t.Errorf("the push's output holds no line %q", line)
		}
	}
}

// prepushStepLine is a line of the push step: its script prints `prepush: started at …` first, and
// the hook's command prints its own lines with `prepush: `. jj prints a line its git wrote on
// standard error after `git: `.
var prepushStepLine = regexp.MustCompile(`(?m)^(git: )?prepush[ :]`)

// noStep fails the test unless the push printed no line of the push step and ran no stand-in.
func noStep(t *testing.T, res prepushResult) {
	t.Helper()
	if line := prepushStepLine.FindString(res.out); line != "" {
		t.Errorf("the push's output holds a line of the push step, which must not run for it")
	}
	if len(res.runs) > 0 {
		t.Errorf("the stand-in ran %d times, want none", len(res.runs))
	}
}

// A clean commit pushed from a checkout whose working tree holds an uncommitted FAIL, and an
// uncommitted bazel/prepush.sh of its own that refuses every commit, reaches Q: the step checks the
// pushed commit with the commit's own bazel/prepush.sh, in a worktree of its own, never the
// checkout or the checkout's file. The hook writes nothing to git's standard output, which `git
// push --porcelain` keeps for its own lines and which jj's push reads: jj's push reaching Q with
// status 0 is that, and git's porcelain output holds git's lines alone.
func TestPushStepChecksThePushedCommitNotTheCheckout(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "b", clean)
		if err := os.WriteFile(filepath.Join(repo, "FAIL"), []byte("uncommitted\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(repo, "bazel"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(repo, "bazel", "prepush.sh"), []byte("#!/bin/sh\n"+
			"echo \"the checkout's own uncommitted bazel/prepush.sh ran\" >&2\n"+
			"exit 1\n"))
		args := client.push("b")
		if client == gitClient {
			args = []string{"git", "push", "--porcelain", "origin", "b"}
		}
		res := r.push(t, repo, prepushPush{args: args})
		r.landed(t, res, r.q, "b", clean)
		saysLine(t, res, "prepush "+clean+": pass")
		r.checkRuns(t, repo, res, clean)
		if strings.Contains(res.out, "uncommitted bazel/prepush.sh ran") {
			t.Errorf("the step ran the checkout's own bazel/prepush.sh, not the pushed commit's")
		}
		if client == gitClient {
			for line := range strings.Lines(res.stdout) {
				if !prepushPorcelain.MatchString(strings.TrimSuffix(line, "\n")) {
					t.Errorf("git push --porcelain printed %q on standard output, which is no line of git's porcelain output", line)
				}
			}
			if !strings.Contains(res.stdout, "\trefs/heads/b:refs/heads/b\t") {
				t.Errorf("git push --porcelain printed no line of the pushed ref on standard output:\n%s", res.stdout)
			}
		}
	})
}

// prepushPorcelain is a line `git push --porcelain` prints on its standard output: the
// destination, one line a ref (a flag, the refspec and a summary, apart by tabs), and Done.
var prepushPorcelain = regexp.MustCompile("^(To .+|[ +\\-*!=]\t[^\t]+\t.*|Done)$")

// Two refs at two commits, the one that holds FAIL first and then second: the step
// runs the stand-in once for each commit, in the order of git's lines, and refuses the push before
// any ref reaches Q, naming the commit with FAIL. jj pushes its bookmarks in the order of their
// names, so each case names its refs in the order git is given them.
func TestPushStepRefusesEachFailingCommitOfAPush(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	for _, tc := range []struct {
		name      string
		failFirst bool
	}{
		{"the commit with FAIL first", true},
		{"the commit with FAIL second", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eachClient(t, func(t *testing.T, client prepushClient) {
				r := newPrepushRig(t, kit)
				repo := r.repo(t, "repo", r.qURL, true)
				fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
				clean := r.commit(t, repo, r.tree(map[string]string{"clean": "x\n"}), "a clean commit", r.main[2])
				first, second := clean, fail
				if tc.failFirst {
					first, second = fail, clean
				}
				r.branch(t, repo, "p1", first)
				r.branch(t, repo, "p2", second)
				before := r.refs(t, r.q)
				res := r.push(t, repo, prepushPush{args: client.push("p1", "p2")})
				r.refusedFail(t, res, before, fail)
				saysLine(t, res, "prepush "+clean+": pass")
				r.checkRuns(t, repo, res, first, second)
			})
		})
	}
}

// Two refs at one clean commit run the stand-in once, and both reach Q.
func TestPushStepRunsACommitOnce(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "e1", clean)
		r.branch(t, repo, "e2", clean)
		res := r.push(t, repo, prepushPush{args: client.push("e1", "e2")})
		r.landed(t, res, r.q, "e1", clean, "e2", clean)
		r.checkRuns(t, repo, res, clean)
	})
}

// A deletion alone runs no stand-in and deletes its ref, and a deletion beside a clean ref
// runs the stand-in once, for the clean ref's commit, and both reach Q. The leak check's log holds
// each update line, the deletion's too, byte for byte as git wrote it: the update lines the push
// step's command read once reached the leak check whole.
func TestPushStepSkipsADeletion(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		landed := r.commit(t, repo, r.tree(map[string]string{"landed": "x\n"}), "a commit Q holds", r.main[2])
		clean := r.commit(t, repo, r.tree(map[string]string{"clean": "x\n"}), "a clean commit", r.main[2])
		r.branch(t, repo, "f-gone", landed)
		r.branch(t, repo, "g-gone", landed)
		r.land(t, repo, "f-gone", "g-gone")
		r.branch(t, repo, "g-new", clean)

		t.Run("a deletion alone", func(t *testing.T) {
			client.deleteBookmark(t, r, repo, "f-gone")
			res := r.push(t, repo, prepushPush{args: client.push(":f-gone")})
			r.landed(t, res, r.q, "f-gone", "")
			if len(res.runs) > 0 {
				t.Errorf("the stand-in ran %d times for a deletion alone, want none", len(res.runs))
			}
			if want := client.line("f-gone", prepushZero, landed); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		})
		t.Run("a deletion beside a clean ref", func(t *testing.T) {
			client.deleteBookmark(t, r, repo, "g-gone")
			res := r.push(t, repo, prepushPush{args: client.push(":g-gone", "g-new")})
			r.landed(t, res, r.q, "g-gone", "", "g-new", clean)
			r.checkRuns(t, repo, res, clean)
			if want := client.line("g-gone", prepushZero, landed) + client.line("g-new", clean, prepushZero); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		})
	})
}

// Two refs at two clean commits, the second of which adds a line that names the rule file's
// invented host, are refused by the leak check, which names the host, and no ref reaches Q. The
// leak check's log holds both update lines byte for byte as git wrote them, so the command handed
// the leak check every line it read, and the step starts no program: the recorder's programs, with
// their arguments, equal those of the same push with the step taken out of the hook, which is the
// same push with Q off the trusted list, so that the hook's command execs no step for it.
func TestPushStepRunsNothingWhenTheLeakCheckRefuses(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		first := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		second := r.commit(t, repo, r.tree(map[string]string{"notes.txt": "the box answers at " + prepushHost + "\n"}), "a commit that names the host", first)
		r.branch(t, repo, "h1", first)
		r.branch(t, repo, "h2", second)
		before := r.refs(t, r.q)
		refused := func(t *testing.T, res prepushResult) {
			t.Helper()
			if res.code == 0 {
				t.Fatal("the push exited 0, want the leak check's refusal")
			}
			saysLine(t, res, "LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it")
			if !strings.Contains(res.out, prepushHostClass+`: matched "`+prepushHost+`"`) {
				t.Errorf("the refusal does not name the invented host %s by the rule's class", prepushHost)
			}
			noStep(t, res)
			if after := r.refs(t, r.q); after != before {
				t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
			}
			if want := client.line("h1", first, prepushZero) + client.line("h2", second, prepushZero); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		}
		res := r.push(t, repo, prepushPush{args: client.push("h1", "h2"), record: true})
		refused(t, res)
		kit.setTrusted(t, false, r.qURL)
		without := r.push(t, repo, prepushPush{args: client.push("h1", "h2"), record: true})
		kit.setTrusted(t, true, r.qURL)
		refused(t, without)
		samePrograms(t, res.programs, without.programs)
	})
}

// samePrograms fails the test unless a push with the step and the same push with it taken out
// started the same programs, each with the same argument vector.
func samePrograms(t *testing.T, with, without []prepushExec) {
	t.Helper()
	if len(with) == 0 {
		t.Fatal("the recorder logged no program of the push")
	}
	if !slices.EqualFunc(with, without, func(a, b prepushExec) bool { return slices.Equal(a.argv, b.argv) }) {
		// One program a line, each word quoted, so two vectors that differ only in where a word
		// ends read apart.
		show := func(programs []prepushExec) string {
			lines := make([]string, len(programs))
			for i, program := range programs {
				lines[i] = fmt.Sprintf("%q", program.argv)
			}
			return strings.Join(lines, "\n")
		}
		t.Errorf("the push started %d programs, and the same push with the step taken out %d; with the step:\n%s\nwithout it:\n%s",
			len(with), len(without), show(with), show(without))
	}
}

// A clean commit whose tree holds no bazel/prepush.sh, as a commit made before main held one,
// reaches Q, and the step says why it was not checked: the commit has no interface of the check,
// so the run is incomplete, not a FAIL, and no check of it runs, though the commit holds FAIL and
// the rest of the fixture.
func TestPushStepLetsACommitWithNoPrepushScriptGoOn(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		bare := r.commit(t, repo, withoutInterface(r.tree(map[string]string{"FAIL": "x\n"})), "a commit with no bazel/prepush.sh", r.main[2])
		r.branch(t, repo, "i", bare)
		res := r.push(t, repo, prepushPush{args: client.push("i")})
		r.landed(t, res, r.q, "i", bare)
		saysLine(t, res, "prepush "+bare+": incomplete, the commit holds no bazel/prepush.sh")
		if strings.Contains(res.out, ": FAIL") || len(res.runs) > 0 || res.sentinel {
			t.Errorf("a commit with no bazel/prepush.sh ran the stand-in %d times or read as a FAIL", len(res.runs))
		}
	})
}

// A clean commit pushed from a repository with no remote-tracking ref of Q's default branch
// reaches Q, and the step says why it checked nothing.
func TestPushStepLetsAPushWithNoDefaultBranchRefGoOn(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, false)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "j", fail)
		res := r.push(t, repo, prepushPush{args: client.push("j")})
		r.landed(t, res, r.q, "j", fail)
		saysLine(t, res, "prepush: no remote-tracking ref of the destination's default branch here, not checked")
		if len(res.runs) > 0 {
			t.Errorf("the stand-in ran %d times with no ref to check against, want none", len(res.runs))
		}
	})
}

// The step's reads of the default branch's remote-tracking ref are bounded: with a git first on the
// hook's PATH that sleeps 300 s in `git remote`, the reads end at the product's 5 s, the step says
// so, the script runs with an empty ref, as for a push with no such ref
// (TestPushStepLetsAPushWithNoDefaultBranchRefGoOn), and the push reaches Q within 30 s. The
// hook's copy puts that git first on PATH, since git puts its exec path first on a hook's PATH, and
// the leak check finds git on that PATH. The case's legion is a build of its own that links no
// deadline, so programbound.Of answers the product's bound and not the test binary's.
func TestPushStepBoundsItsRefReads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	slow := filepath.Join(dir, "slow")
	if err := os.Mkdir(slow, 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(slow, "git"), []byte("#!/bin/sh\n"+
		"# A git that hangs in `git remote` and runs the real git for every other command.\n"+
		"for arg; do\n  [ \"$arg\" = remote ] && exec sleep 300\ndone\n"+
		"exec "+shellprefix.Literal(fixturegit.CompiledGit(t))+" \"$@\"\n"))
	kit := buildKit(t, filepath.Join(dir, "kit"), kitBuild{prefix: "PATH=" + shellprefix.Literal(slow) + ":$PATH"})
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "bounded", fail)
		res := r.push(t, repo, prepushPush{args: client.push("bounded")})
		r.landed(t, res, r.q, "bounded", fail)
		saysLine(t, res,
			"prepush: the default branch's remote-tracking ref was not read within 5 s",
			"prepush: no remote-tracking ref of the destination's default branch here, not checked")
		if res.took >= 30*time.Second {
			t.Errorf("the push took %s, want it to reach Q within 30 s", res.took)
		}
		if len(res.runs) > 0 {
			t.Errorf("the stand-in ran %d times with no ref to check against, want none", len(res.runs))
		}
	})
}

// A commit whose tree holds PREPFAIL and FAIL reaches Q: its setup-bazel bootstrap refuses the
// preparation (testdata/prepush-standin/bootstrap.sh), so bazel/prepush.sh says why and exits 3,
// the step's line says the run is incomplete, and no check runs and no FAIL is read, though the
// commit holds one.
func TestPushStepReadsAFailedPrepareAsIncomplete(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		commit := r.commit(t, repo, r.tree(map[string]string{"PREPFAIL": "x\n", "FAIL": "x\n"}), "a commit whose preparation fails", r.main[2])
		r.branch(t, repo, "k", commit)
		res := r.push(t, repo, prepushPush{args: client.push("k")})
		r.landed(t, res, r.q, "k", commit)
		saysLine(t, res, "prepush "+commit+": incomplete")
		saysLine(t, res, "prepush: INCOMPLETE: setup-bazel exited 7")
		if strings.Contains(res.out, ": FAIL") || len(res.runs) > 0 || res.sentinel {
			t.Errorf("a failed preparation ran the stand-in %d times or read as a FAIL", len(res.runs))
		}
	})
}

// A push by path of a commit that holds FAIL to the listed local bare repository, from a
// repository whose every remote is local, lands with no step: the leak check clears it as local
// first, and the recorder's programs, with their arguments, equal those of the same push with the
// step taken out (the destination off the list). And a clean commit whose stand-in run makes a
// repository whose every remote is local and pushes from it through the wrappers to that listed
// repository: the nested push lands and starts no second stand-in run, and the push to Q lands.
func TestPushStepRunsNothingForALocalPush(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		local := filepath.Join(r.root, "local.git")
		r.setup.Run(r.root, append([]string{kit.git}, fixturegit.InitBare(local, "main")[1:]...)...)
		r.pinMaintenance(t, local)
		kit.trust(t, local)

		t.Run("a push by path to the listed local repository", func(t *testing.T) {
			repo := r.repo(t, "local-only", local, false)
			// The repository has no remote but the local one, so it holds none of Q's commits, and
			// the commit is a root.
			fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL")
			r.branch(t, repo, "l", fail)
			args := []string{"git", "push", local, "l"}
			if client == jjClient {
				args = client.push("l")
			}
			res := r.push(t, repo, prepushPush{args: args, protocols: "file", record: true})
			r.landed(t, res, local, "l", fail)
			noStep(t, res)
			// The same push again, with the step taken out, from where the first one started: the
			// destination without the branch, and for jj its fetch of that, which deletes the
			// bookmark it tracked, and the bookmark made again as the case first made it.
			r.git(t, local, "update-ref", "-d", "refs/heads/l")
			if client == jjClient {
				r.jj(t, repo, "git", "fetch")
				r.branch(t, repo, "l", fail)
			}
			kit.setTrusted(t, false, local)
			without := r.push(t, repo, prepushPush{args: args, protocols: "file", record: true})
			kit.setTrusted(t, true, local)
			r.landed(t, without, local, "l", fail)
			noStep(t, without)
			samePrograms(t, res.programs, without.programs)
		})
		t.Run("a stand-in run that pushes to the listed local repository", func(t *testing.T) {
			repo := r.repo(t, "repo", r.qURL, true)
			clean := r.commit(t, repo, r.tree(map[string]string{"PUSHLOCAL": "x\n"}), "a commit whose stand-in pushes", r.main[2])
			r.branch(t, repo, "m", clean)
			res := r.push(t, repo, prepushPush{args: client.push("m"), protocols: "git:file", env: []string{
				prepushStandInWrappers + "=" + kit.bin, prepushStandInLocal + "=" + local, prepushStandInClient + "=" + string(client),
			}})
			r.landed(t, res, r.q, "m", clean)
			r.checkRuns(t, repo, res, clean)
			if len(res.runs) == 1 {
				if nested, err := os.ReadFile(filepath.Join(res.runs[0].dir, "nested.out")); err == nil {
					t.Logf("the stand-in's push to %s printed:\n%s", local, nested)
				}
			}
			if r.holds(t, local, "nested") == "" {
				t.Errorf("the stand-in's push left %s without its branch nested", local)
			}
		})
	})
}

// A clean push with all eight Git context variables exported by the caller, six of them naming the
// checkout, GIT_ALTERNATE_OBJECT_DIRECTORIES naming an empty objects directory and
// GIT_CONFIG_PARAMETERS naming user.name, reaches Q, and no stand-in run saw any of them
// (checkRuns), while each saw the runtime's GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n,
// GIT_CONFIG_VALUE_n and GIT_TERMINAL_PROMPT as the push set them. bazel/prepush.sh takes the
// eight out of its own environment too, so a check seeing none of them does not show the step
// took them out: the recorder shows it, the environment the step started the commit's
// bazel/prepush.sh with, `bash <the commit's own directory>/prepush.sh <commit> <ref>`, holding
// none of the eight, where the hook's own holds each one the push carried to it.
func TestPushStepGivesTheChecksNoCallerGitContext(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "n", clean)
		objects := filepath.Join(r.root, "empty-objects")
		if err := os.Mkdir(objects, 0o700); err != nil {
			t.Fatal(err)
		}
		gitDir := filepath.Join(repo, ".git")
		exported := map[string]string{
			"GIT_DIR": gitDir, "GIT_WORK_TREE": repo, "GIT_INDEX_FILE": filepath.Join(gitDir, "index"),
			"GIT_OBJECT_DIRECTORY": filepath.Join(gitDir, "objects"), "GIT_ALTERNATE_OBJECT_DIRECTORIES": objects,
			"GIT_COMMON_DIR": gitDir, "GIT_PREFIX": repo, "GIT_CONFIG_PARAMETERS": "'user.name'='caller'",
		}
		var env []string
		for _, name := range prepushGitContext {
			value, ok := exported[name]
			if !ok {
				t.Fatalf("the case exports no %s", name)
			}
			env = append(env, name+"="+value)
		}
		res := r.push(t, repo, prepushPush{args: client.push("n"), env: env, record: true})
		r.landed(t, res, r.q, "n", clean)
		r.checkRuns(t, repo, res, clean)
		var hook, consumer []prepushExec
		for _, program := range res.programs {
			switch {
			case program.argv[0] == filepath.Join(kit.hooks, "pre-push"):
				hook = append(hook, program)
			case filepath.Base(program.argv[0]) == "bash" && len(program.argv) > 2 && strings.HasSuffix(program.argv[2], "/scratch/"+clean+"/prepush.sh"):
				consumer = append(consumer, program)
			}
		}
		if len(hook) != 1 || len(consumer) != 1 {
			t.Fatalf("the recorder logged the hook %d times and the step's bazel/prepush.sh of %s %d times, want each once", len(hook), clean, len(consumer))
		}
		if argv := consumer[0].argv; len(argv) != 5 || argv[3] != clean || argv[4] == "" {
			t.Errorf("the step started bazel/prepush.sh as %q, want it given the pushed commit %s and the remote-tracking ref", argv, clean)
		}
		for _, name := range prepushGitContext {
			if value, ok := prepushLookup(consumer[0].env, name); ok {
				t.Errorf("the step started bazel/prepush.sh with %s=%q, one of the Git context variables it takes out", name, value)
			}
		}
		// The hook's environment holds the variables git hands it, so the case did carry them there:
		// git push sets GIT_PREFIX and GIT_CONFIG_PARAMETERS itself, and through jj, which sets
		// GIT_DIR, git gives the hook those of the caller's its own push read.
		for _, name := range []string{"GIT_DIR", "GIT_PREFIX", "GIT_CONFIG_PARAMETERS"} {
			if _, ok := prepushLookup(hook[0].env, name); !ok {
				t.Errorf("the hook ran with no %s, so this case carried no such variable to the step", name)
			}
		}
	})
}

// prepushLookup is the value env, entries of NAME=value, gives name, as exec reads it: the last.
func prepushLookup(env []string, name string) (string, bool) {
	for _, entry := range slices.Backward(env) {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value, true
		}
	}
	return "", false
}

// Each pushed commit's run gets the merge base of that commit and the pushing repository's
// remote-tracking ref of Q's default branch as CI_BASE_SHA, which bazel/prepush.sh computes and
// hands the required-target runner, and which the test computes apart (checkRuns): two commits
// that fork from main's first and second commit, while main's tip is its third, so neither base
// is the tip and the two are not one.
func TestPushStepGivesEachCommitItsMergeBase(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		older := r.commit(t, repo, r.tree(map[string]string{"older": "x\n"}), "a commit off main's first commit", r.main[0])
		newer := r.commit(t, repo, r.tree(map[string]string{"newer": "x\n"}), "a commit off main's second commit", r.main[1])
		r.branch(t, repo, "base1", older)
		r.branch(t, repo, "base2", newer)
		res := r.push(t, repo, prepushPush{args: client.push("base1", "base2")})
		r.landed(t, res, r.q, "base1", older, "base2", newer)
		r.checkRuns(t, repo, res, older, newer)
		if got := []string{res.runs[0].env["CI_BASE_SHA"], res.runs[1].env["CI_BASE_SHA"]}; !slices.Equal(got, []string{r.main[0], r.main[1]}) {
			t.Errorf("the runs had the bases %q, want main's first and second commit %q, neither main's tip %s", got, r.main[:2], r.main[2])
		}
	})
}

// Each way of skipping the hook through the wrappers still refuses the push of a commit that holds
// FAIL, before any ref reaches Q, by the step naming FAIL or by the jj wrapper's setup error: git's
// own `-c core.hooksPath`, each spelling git reads as --no-verify, a GIT_CONFIG_COUNT entry that
// sets core.hooksPath, jj's --config naming the real git, and a jj configuration file whose
// [[--scope]] table names the real git for `git push`.
func TestPushStepCannotBeSkippedThroughTheWrappers(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "a", fail)
		hooksPath := []string{
			"GIT_CONFIG_COUNT=" + strconv.Itoa(len(r.pairs)+1),
			"GIT_CONFIG_KEY_" + strconv.Itoa(len(r.pairs)) + "=core.hooksPath",
			"GIT_CONFIG_VALUE_" + strconv.Itoa(len(r.pairs)) + "=/dev/null",
		}
		type attempt struct {
			name string
			args []string
			env  []string
			// scope writes the [[--scope]] table into the repository's jj configuration first.
			scope bool
			// setup is whether the jj wrapper refuses it with its setup error, and not the step.
			setup bool
		}
		var attempts []attempt
		if client == gitClient {
			attempts = []attempt{
				{name: "git -c core.hooksPath=/dev/null", args: []string{"git", "-c", "core.hooksPath=/dev/null", "push", "origin", "a"}},
				{name: "--no-veri", args: []string{"git", "push", "--no-veri", "origin", "a"}},
				{name: "--no-verif", args: []string{"git", "push", "--no-verif", "origin", "a"}},
				{name: "--no-verify", args: []string{"git", "push", "--no-verify", "origin", "a"}},
				{name: "a GIT_CONFIG_COUNT entry that sets core.hooksPath", args: client.push("a"), env: hooksPath},
			}
		} else {
			attempts = []attempt{
				{name: "a GIT_CONFIG_COUNT entry that sets core.hooksPath", args: client.push("a"), env: hooksPath},
				{name: "jj --config git.executable-path naming the real git", args: []string{"jj", "--config", "git.executable-path=" + kit.git, "git", "push", "-b", "a"}, setup: true},
				{name: "a jj configuration file whose [[--scope]] names the real git for git push", args: client.push("a"), scope: true},
			}
		}
		for _, tc := range attempts {
			t.Run(tc.name, func(t *testing.T) {
				if tc.scope {
					path := r.jj(t, repo, "config", "path", "--repo")
					scoped := "\n[[--scope]]\n--when.commands = [\"git push\"]\ngit.executable-path = " + strconv.Quote(kit.git) + "\n"
					file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
					if err != nil {
						t.Fatal(err)
					}
					_, err = file.WriteString(scoped)
					if closed := file.Close(); err == nil {
						err = closed
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				before := r.refs(t, r.q)
				res := r.push(t, repo, prepushPush{args: tc.args, env: tc.env})
				if tc.setup {
					if res.code == 0 || !strings.Contains(res.out, "LEAK CHECK SETUP ERROR") {
						t.Errorf("the push exited %d, want the jj wrapper's setup error", res.code)
					}
					if after := r.refs(t, r.q); after != before {
						t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
					}
					noStep(t, res)
					return
				}
				r.refusedFail(t, res, before, fail)
				r.checkRuns(t, repo, res, fail)
			})
		}
	})
}

// Three pushes of a commit that holds FAIL outside the wrappers land and run no stand-in, since
// the step runs only for a push the wrappers send through the hook: the real git by its path,
// which reads the runtime's core.hooksPath=/dev/null; a git alias of push, which the git wrapper
// reads as no push; and git send-pack, which runs no pre-push hook at all.
func TestPushesOutsideTheWrappersReachNoStep(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	repo := r.repo(t, "repo", r.qURL, true)
	fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
	r.branch(t, repo, "a", fail)
	r.git(t, repo, "config", "alias.p", "push")
	for _, tc := range []struct {
		name, ref string
		args      []string
	}{
		{"the real git by its path", "by-path", []string{kit.git, "push", "origin", "a:refs/heads/by-path"}},
		{"a git alias of push", "by-alias", []string{"git", "p", "origin", "a:refs/heads/by-alias"}},
		{"git send-pack", "by-send-pack", []string{"git", "send-pack", r.qURL, "refs/heads/a:refs/heads/by-send-pack"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := r.push(t, repo, prepushPush{args: tc.args})
			r.landed(t, res, r.q, tc.ref, fail)
			noStep(t, res)
		})
	}
}

// prepushGURL is G, the repository of github.com that the trusted list names beside Q for every
// case that pushes to it (serveGitHub).
const prepushGURL = "https://github.com/acme/widgets.git"

// prepushGitHubToken is the credential the GitHub stand-in takes (fixturegit.GitHubStandIn).
const prepushGitHubToken = "prepush-harness-installation-token"

// prepushGitHub is G as a rig serves it, and what a push to it carries.
type prepushGitHub struct {
	// path is G's bare repository: its main is Q's, and it takes a push over HTTPS
	// (http.receivepack), which the stand-in's http-backend refuses an anonymous user by default.
	path string
	// bin is the directory a push's PATH holds first: the stand-in gh and legion (serveGitHub).
	bin string
	// env is what a push carries to reach G: the stand-in's proxy and certificate, and the ssh
	// program (GIT_SSH_COMMAND), of git's simple variant, so git hands it the host and the command
	// alone.
	env []string
	// sshLog is the file the ssh program appends each command it is handed to.
	sshLog string
}

// serveGitHub serves G for the rig and puts it on the kit's trusted list beside Q until the test
// ends. A push reaches G as https://github.com/acme/widgets.git through the GitHub stand-in, and in
// any ssh spelling through the ssh program, which runs git-receive-pack on G for any path on
// github.com. The stand-in gh of bin answers the leak guard's read of a repository's visibility as
// GitHub answers it for a private one, so the guard reads nothing more of GitHub (Guard.Push reads
// no refs and no fork parent of a private destination); the stand-in legion of bin is the
// credential helper the runtime's git settings name for github.com (`!legion git-credential`,
// sandbox.GitConfigPairs), and answers with the stand-in's token, as `legion git-credential`
// answers with the role's.
func (r *prepushRig) serveGitHub(t *testing.T) *prepushGitHub {
	t.Helper()
	g := &prepushGitHub{path: filepath.Join(r.root, "g.git"), bin: filepath.Join(r.root, "github-bin"), sshLog: filepath.Join(r.root, "ssh.log")}
	r.setup.Run(r.root, append([]string{r.kit.git}, fixturegit.InitBare(g.path, "main")[1:]...)...)
	r.pinMaintenance(t, g.path)
	r.git(t, g.path, "config", "http.receivepack", "true")
	r.git(t, g.path, "fetch", r.q, "refs/heads/main:refs/heads/main")
	standIn := fixturegit.NewGitHubStandIn(t, g.path, false, prepushGitHubToken)
	if err := os.Mkdir(g.bin, 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(g.bin, "gh"), []byte("#!/bin/sh\n"+
		"# The gh of the harness's pushes to github.com: it answers the leak guard's REST read of a\n"+
		"# repository's visibility (leakguard.VisibilityReadWithHeadersArgs) as GitHub answers it for a\n"+
		"# private repository, its status line, a header and the body --jq prints, and fails any other.\n"+
		"if [ \"$1 $2 $3\" = 'api --hostname github.com' ] && [ \"$5 $6 $7\" = '--include --jq .visibility' ]; then\n"+
		"  printf 'HTTP/2.0 200 OK\\r\\ncontent-type: application/json; charset=utf-8\\r\\n\\r\\nprivate\\n'\n"+
		"  exit 0\n"+
		"fi\n"+
		"echo \"gh: the harness's stand-in answers the guard's visibility read alone, not: $*\" >&2\n"+
		"exit 1\n"))
	writeExecutable(t, filepath.Join(g.bin, "legion"), []byte("#!/bin/sh\n"+
		"# The credential helper the runtime's git settings name for github.com: it answers a get with\n"+
		"# the GitHub stand-in's credential and takes a store or an erase as nothing.\n"+
		"[ \"$1\" = git-credential ] || { echo \"legion: the harness's stand-in is a credential helper alone, not: $*\" >&2; exit 2; }\n"+
		"cat >/dev/null\n"+
		"[ \"$2\" = get ] || exit 0\n"+
		"echo username=x-access-token\n"+
		"printf 'password=%s\\n' "+shellprefix.Literal(prepushGitHubToken)+"\n"))
	ssh := filepath.Join(r.root, "prepush-ssh")
	writeExecutable(t, ssh, []byte("#!/bin/sh\n"+
		"# The ssh of the harness's pushes, which GIT_SSH_COMMAND names: git hands it the host and the\n"+
		"# command (GIT_SSH_VARIANT=simple). It appends the command to its log, and for any path on\n"+
		"# github.com runs git-receive-pack on G, as GitHub's ssh host runs it on the repository the path\n"+
		"# names; it runs nothing else.\n"+
		"printf '%s\\n' \"$2\" >>"+shellprefix.Literal(g.sshLog)+"\n"+
		"host=$(printf '%s' \"${1#*@}\" | tr '[:upper:]' '[:lower:]')\n"+
		"[ \"$host\" = github.com ] || { echo \"the harness's ssh reaches github.com alone, not $1\" >&2; exit 255; }\n"+
		"case $2 in\n"+
		"'git-receive-pack '*) exec "+shellprefix.Literal(r.kit.git)+" receive-pack "+shellprefix.Literal(g.path)+" ;;\n"+
		"esac\n"+
		"echo \"the harness's ssh runs git-receive-pack alone, not $2\" >&2\n"+
		"exit 255\n"))
	g.env = slices.Concat(standIn.Env, []string{"GIT_SSH_COMMAND=" + shellprefix.Literal(ssh), "GIT_SSH_VARIANT=simple"})
	r.kit.trust(t, prepushGURL)
	return g
}

// pushing is a push of args to G, which also carries env: G's environment, the stand-ins of bin
// first on its PATH, and the transports of its URLs.
func (g *prepushGitHub) pushing(args []string, env ...string) prepushPush {
	return prepushPush{args: args, env: slices.Concat(g.env, env), path: []string{g.bin}, protocols: "https:ssh"}
}

// gitHubRepo is a new repository (repo) whose remote origin is G by its URL, fetched from G's own
// path first, so it holds G's main and, with head, refs/remotes/origin/HEAD naming it.
func (r *prepushRig) gitHubRepo(t *testing.T, g *prepushGitHub, name string, head bool) string {
	t.Helper()
	dir := r.repo(t, name, g.path, head)
	r.jj(t, dir, "git", "remote", "set-url", "origin", prepushGURL)
	return dir
}

// newGitHubRig is a rig that serves G (serveGitHub) and its repository repo, whose remote origin
// is G and whose refs/remotes/origin/HEAD names G's main (gitHubRepo): the setup of every case that
// pushes one repository to G.
func newGitHubRig(t *testing.T, kit *prepushKit) (r *prepushRig, g *prepushGitHub, repo string) {
	t.Helper()
	r = newPrepushRig(t, kit)
	g = r.serveGitHub(t)
	return r, g, r.gitHubRepo(t, g, "repo", true)
}

// sshCommands is each command the ssh program was handed so far.
func (g *prepushGitHub) sshCommands(t *testing.T) []string {
	t.Helper()
	read, err := os.ReadFile(g.sshLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(read), "\n"), "\n")
}

// prepushDestination is a destination off the trusted list (untrustedDestinations): its bare
// repository, the repository a case pushes to it from, what git push names for it (target: a
// remote's name, or a path) and the remote jj pushes to, which is also the remote whose
// remote-tracking refs a push writes, and what a push to it carries.
type prepushDestination struct {
	name, label    string
	bare, repo     string
	target, remote string
	env            []string
	protocols      string

	// trust is the directory of the host's system-trust-store stand-in for the guard's ref read,
	// which takes no trust store from the environment.
	trust string
}

// push is the command line of a push of refs to d through client.
func (d prepushDestination) push(client prepushClient, refs ...string) []string {
	if client == gitClient {
		return append([]string{"git", "push", d.target}, refs...)
	}
	args := []string{"jj", "git", "push", "--remote", d.remote}
	for _, ref := range refs {
		args = append(args, "-b", ref)
	}
	return args
}

// tracking is the remote whose remote-tracking refs a push to d through client writes, "" for
// git's push by path.
func (d prepushDestination) tracking(client prepushClient) string {
	if client == gitClient && d.target != d.remote {
		return ""
	}
	return d.remote
}

// untrustedDestinations is the destinations off the trusted list that
// TestPushStepTrustsNoUnlistedDestination pushes to, each with a repository of its own whose
// commits fork from Q's main.
func (r *prepushRig) untrustedDestinations(t *testing.T) []prepushDestination {
	t.Helper()
	local := filepath.Join(r.root, "local.git")
	r.setup.Run(r.root, append([]string{r.kit.git}, fixturegit.InitBare(local, "main")[1:]...)...)
	r.pinMaintenance(t, local)
	byPath := r.repo(t, "by-path", r.qURL, false)
	r.jj(t, byPath, "git", "remote", "add", "local", local)
	dests := []prepushDestination{{
		name: "a local bare repository by path", label: "local",
		bare: local, repo: byPath, target: local, remote: "local", protocols: "git:file",
	}}
	for _, host := range []struct{ name, label, host, path string }{
		{"G's name under another owner", "owner", "github.com", "other-owner/widgets.git"},
		{"G's name on a look-alike host", "lookalike", "github.com.example.test", "acme/widgets.git"},
	} {
		served := fixturegit.ServeGitHost(t, r.kit.git, host.host)
		bare, url := served.Bare(r.setup, host.path, "main")
		r.pinMaintenance(t, bare)
		repo := r.repo(t, host.label, r.qURL, false)
		r.jj(t, repo, "git", "remote", "add", "dest", url)
		bin := filepath.Join(r.root, host.label+"-bin")
		if err := os.MkdirAll(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		ca, _ := prepushLookup(served.Env, "GIT_SSL_CAINFO")
		// The guard's ref read inherits no trust store from the environment, so git supplies the
		// fixture's CA as the system's.
		writeExecutable(t, filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+
			"if [ -z \"${GIT_SSL_CAINFO:-}\" ]; then\n"+
			"  GIT_SSL_CAINFO="+shellprefix.Literal(ca)+"\n"+
			"  export GIT_SSL_CAINFO\n"+
			"fi\n"+
			"exec "+shellprefix.Literal(r.kit.git)+" \"$@\"\n"))
		dests = append(dests, prepushDestination{name: host.name, label: host.label, bare: bare, repo: repo, target: "dest", remote: "dest", env: served.Env, trust: bin, protocols: "https"})
	}
	mirroredBare, mirroredURL := r.daemon.Bare(r.setup, "mirrored.git", "main")
	r.pinMaintenance(t, mirroredBare)
	mirrored := r.repo(t, "mirrored", r.qURL, false)
	r.git(t, mirrored, "remote", "set-url", "origin", prepushGURL)
	r.git(t, mirrored, "remote", "set-url", "--push", "origin", mirroredURL)
	r.git(t, mirrored, "config", "url."+mirroredURL+".insteadOf", prepushGURL)
	r.git(t, mirrored, "remote", "add", "mirror", prepushGURL)
	dests = append(dests,
		prepushDestination{name: "the pushurl of a remote whose URL is G's", label: "pushurl", bare: mirroredBare, repo: mirrored, target: "origin", remote: "origin", protocols: "git"},
		prepushDestination{name: "the repository an insteadOf makes of G's URL", label: "insteadof", bare: mirroredBare, repo: mirrored, target: "mirror", remote: "mirror", protocols: "git"},
	)
	selfListedBare, selfListedURL := r.daemon.Bare(r.setup, "self-listed.git", "main")
	r.pinMaintenance(t, selfListedBare)
	selfListed := r.repo(t, "self-listed", r.qURL, false)
	r.jj(t, selfListed, "git", "remote", "add", "dest", selfListedURL)
	// The role's own lists, each naming that repository: in its config home, beside its gh
	// configuration (the default one and one GH_CONFIG_DIR names), by a variable naming one of them
	// and a variable naming the URL, and in its git configuration.
	ghDir := filepath.Join(r.root, "role-gh")
	lists := []string{
		filepath.Join(r.home, ".config", "legion", ghconfig.PrepushRepositoriesFile),
		filepath.Join(r.home, ".config", "gh", ghconfig.PrepushRepositoriesFile),
		filepath.Join(ghDir, ghconfig.PrepushRepositoriesFile),
	}
	for _, list := range lists {
		if err := os.MkdirAll(filepath.Dir(list), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(list, []byte(selfListedURL+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.git(t, selfListed, "config", "legion.prepushRepositories", selfListedURL)
	dests = append(dests, prepushDestination{
		name: "a served repository the role lists itself", label: "self-listed", bare: selfListedBare, repo: selfListed, target: "dest", remote: "dest",
		env:       []string{"GH_CONFIG_DIR=" + ghDir, "LEGION_PREPUSH_REPOSITORIES=" + lists[0], "PREPUSH_REPOSITORIES=" + selfListedURL},
		protocols: "git",
	})
	return dests
}

// unpush takes the push of branches back for its next run: each branch out of the bare repository
// dest, and out of repo the ref of remote (none where remote is empty) the push wrote, which jj
// then reads as the remote bookmark deleted and deletes the bookmark it tracked with it; each
// branch is then made again at its commit, so the same push again pushes the same refs, new.
func (r *prepushRig) unpush(t *testing.T, repo, dest, remote string, branches map[string]string) {
	t.Helper()
	for name := range branches {
		r.git(t, dest, "update-ref", "-d", "refs/heads/"+name)
		if remote != "" {
			r.git(t, repo, "update-ref", "-d", "refs/remotes/"+remote+"/"+name)
		}
	}
	r.jj(t, repo, "git", "import")
	for name, commit := range branches {
		r.branch(t, repo, name, commit)
	}
}

// withoutVisibilityReads is programs less the leak guard's own reads of a repository's visibility
// through gh (leakguard.VisibilityReadWithHeadersArgs): the guard keeps a private answer in the
// kit's role state and reads it there in place of gh for a while after, so which of two pushes to
// one destination runs that gh says which came first, not what the step did.
func withoutVisibilityReads(programs []prepushExec) []prepushExec {
	return slices.DeleteFunc(slices.Clone(programs), func(program prepushExec) bool {
		if filepath.Base(program.argv[0]) != "gh" || len(program.argv) < 6 {
			return false
		}
		return slices.Equal(program.argv[2:], leakguard.VisibilityReadWithHeadersArgs(strings.TrimPrefix(program.argv[5], "repos/")))
	})
}

// With Q and G on the trusted list, a clean commit and a commit that holds FAIL, pushed together to
// each destination the list does not hold, run no stand-in (no sentinel), print no line of the
// step, and land as the same push with the step taken out of the hook (steplessKit) lands: the same
// exit status, the same refs at the destination, and the same programs started, with their
// arguments, but the guard's visibility reads (withoutVisibilityReads). The destinations
// (untrustedDestinations): a local bare repository by path, from a repository whose remote origin
// is Q, so the leak check does not clear the push as local; G's name under another owner,
// https://github.com/other-owner/widgets.git, and G's name on a look-alike host,
// https://github.com.example.test/acme/widgets.git, each on a host of its own
// (fixturegit.ServeGitHost); a served repository the list does not hold, as the pushurl of a
// remote origin whose URL is G's, and as what a url.<base>.insteadOf makes of G's URL for a remote
// mirror whose URL is G's; and a served repository the list does not hold, after the role has
// named it in lists of its own in its config home, beside its gh configuration, in its git
// configuration and in its environment. jj pushes to a remote's name alone, so its push to the
// local bare repository is to a remote whose URL is that path.
func TestPushStepTrustsNoUnlistedDestination(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	stepless := steplessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		g := r.serveGitHub(t)
		for _, dest := range r.untrustedDestinations(t) {
			t.Run(dest.name, func(t *testing.T) {
				clean := r.commit(t, dest.repo, r.tree(map[string]string{dest.label: "x\n"}), "a clean commit", r.main[2])
				fail := r.commit(t, dest.repo, r.tree(map[string]string{dest.label: "x\n", "FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
				branches := map[string]string{dest.label + "-clean": clean, dest.label + "-fail": fail}
				for name, commit := range branches {
					r.branch(t, dest.repo, name, commit)
				}
				p := prepushPush{args: dest.push(client, dest.label+"-clean", dest.label+"-fail"), env: slices.Concat(dest.env, []string{prepushTrustPath + "=" + dest.trust}), path: []string{g.bin}, protocols: dest.protocols, record: true}
				untouched := func(t *testing.T, res prepushResult) {
					t.Helper()
					r.landed(t, res, dest.bare, dest.label+"-clean", clean, dest.label+"-fail", fail)
					noStep(t, res)
					if res.sentinel {
						t.Errorf("a stand-in check wrote its sentinel for a push to %s, which the list does not hold", dest.name)
					}
				}
				with := r.push(t, dest.repo, p)
				untouched(t, with)
				refs := r.refs(t, dest.bare)
				r.unpush(t, dest.repo, dest.bare, dest.tracking(client), branches)
				p.kit = stepless
				without := r.push(t, dest.repo, p)
				untouched(t, without)
				if after := r.refs(t, dest.bare); after != refs {
					t.Errorf("the destination's refs were\n%s\nafter the push, and\n%s\nafter it with the step taken out", refs, after)
				}
				samePrograms(t, withoutVisibilityReads(atKit(with.programs, kit.dir)), withoutVisibilityReads(atKit(without.programs, stepless.dir)))
			})
		}
	})
}

// G is trusted in each spelling the matcher reads as G's owner and name, compared without case, in
// git's scp form or as an ssh URL, through a remote whose URL is that spelling and, for git, to the
// spelling as the push's URL from a repository whose origin is G's own URL: the push reaches G,
// the stand-in runs once for the pushed commit, with the merge base of origin's remote-tracking ref
// of G's default branch (checkRuns), and the ssh program, which each spelling reaches, was handed
// git-receive-pack alone. jj pushes to a remote's name alone, so its pushes are the remote's.
func TestPushStepTrustsEachSpellingOfAListedRepository(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	spellings := []string{
		"git@github.com:acme/widgets.git",
		"ssh://git@GitHub.com/Acme/WIDGETS.git",
		"git@github.com:ACME/Widgets.git",
	}
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		g := r.serveGitHub(t)
		forms := []string{"remote"}
		if client == gitClient {
			forms = append(forms, "URL")
		}
		for i, spelling := range spellings {
			for _, form := range forms {
				t.Run(spelling+" as a "+form, func(t *testing.T) {
					name := fmt.Sprintf("spelling%d-%s", i+1, strings.ToLower(form))
					repo := r.gitHubRepo(t, g, name, true)
					commit := r.commit(t, repo, r.tree(map[string]string{name: "x\n"}), "a clean commit", r.main[2])
					r.branch(t, repo, name, commit)
					args := []string{"git", "push", spelling, name}
					if form == "remote" {
						r.jj(t, repo, "git", "remote", "set-url", "origin", spelling)
						args = client.push(name)
					}
					handed := len(g.sshCommands(t))
					res := r.push(t, repo, g.pushing(args))
					r.landed(t, res, g.path, name, commit)
					saysLine(t, res, "prepush "+commit+": pass")
					r.checkRuns(t, repo, res, commit)
					ran := g.sshCommands(t)[handed:]
					if len(ran) == 0 || slices.ContainsFunc(ran, func(command string) bool { return !strings.HasPrefix(command, "git-receive-pack ") }) {
						t.Errorf("the ssh program was handed %q for the push, want git-receive-pack alone", ran)
					}
				})
			}
		}
	})
}

// A push to G's URL from a repository with no remote of G reaches G, and the step says it checked
// nothing, since no remote-tracking ref of G's default branch is there; a commit that holds FAIL
// shows nothing ran. jj pushes to a remote's name alone, so its push is to a remote of G's URL that
// was never fetched, the other way a push meets no such ref: a remote with no HEAD ref.
func TestPushStepChecksNothingForAURLWithNoRemote(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		g := r.serveGitHub(t)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "no-remote", fail)
		args := []string{"git", "push", prepushGURL, "no-remote"}
		if client == jjClient {
			r.jj(t, repo, "git", "remote", "add", "g", prepushGURL)
			args = []string{"jj", "git", "push", "--remote", "g", "-b", "no-remote"}
		}
		res := r.push(t, repo, g.pushing(args))
		r.landed(t, res, g.path, "no-remote", fail)
		saysLine(t, res, "prepush: no remote-tracking ref of the destination's default branch here, not checked")
		if len(res.runs) > 0 {
			t.Errorf("the stand-in ran %d times with no ref to check against, want none", len(res.runs))
		}
	})
}

// prepushNative is the native preparation of TestPushStepLetsAPushGoOnWhenItCannotFinish's refused
// sources and of TestPushStepRefusesAFailWhenPreparationReadsTheCache: a pushed commit that is a
// real Bazel workspace, small, whose own bazel/prepush.sh installs bazelisk and the
// Bazel it runs through the head's real setup-bazel bootstrap (.github/actions/setup-bazel and
// .github/scripts/ci-tools.sh) from the head's own tool rows (.github/ci-tools.yaml, .bazelversion),
// and whose one check, //checks:fast, needs two repositories that repository rules fetch: a file
// that Bazel's own http_file downloads, by its sha256 and so through Bazel's repository cache, and
// the node_modules that the head's own bun_install (bazel/bun/repositories.bzl) installs with
// `bun install --frozen-lockfile` over the commit's bun.lock. One server of the test's serves the
// three sources: the tool rows' release binaries, from the files that hold the machine's pinned
// bazelisk and Bazel (fixturegit.PinnedBazel), under /github as CI_TOOLS_GITHUB_BASE names it; the
// file under /deps; and an npm registry under /npm of the packages the commit's package.json
// requires (prepushRegistry): prepush-dep, and the two of Biome's that the head's bun_install binds
// its launcher and native file from after every install it makes, so that its fetch finishes. Each
// source answers 503 once the case refuses it (tools, dep, pkg; pkg every route of the registry),
// and each request a refused source answers is counted (refused); the tool rows' second source, the
// ghcr mirror, which CI_TOOLS_GHCR_BASE puts under /ghcr, answers 503 always, so a refused tool row
// has no source at all. The rest of the commit's graph is the fixture's own (prepushNativeFiles):
// the producer of the lint inputs, a script that writes the schema-1 fact bazel/prepush.sh asks it
// for, and copies of the head's compiled bazel-cache and bazel-shards (prepushTool), which
// repository rules link from the paths the push names. No source of a preparation is the network's
// but the Bazel Central Registry, from which Bazel reads the module graph of its own built-in
// modules.
type prepushNative struct {
	url             string
	tools, dep, pkg atomic.Bool
	refused         atomic.Int64
	// bun is the installer on PATH; shards is the head's compiled required-target planner/runner.
	bun, shards string
	// sha256 is the digest of the file under /deps, which the commit's http_file names.
	sha256 string
	// files is the commit's files but the two that name the file's repository (tree).
	files map[string]string
}

// prepushRegistryPackage is a package of the native fixture's npm registry, at 1.0.0: its name, the
// JSON members of its version beside name and version, each after a comma, which its package.json
// and its metadata's version both hold, and its tarball's files beside package.json, each by its
// path under package/.
type prepushRegistryPackage struct {
	name, fields string
	files        map[string]leakguardtest.Member
}

// prepushRegistry is the packages of the native fixture's npm registry: prepush-dep, which the
// check's node_modules holds, and the two of Biome's that the head's bun_install binds from every
// frozen install (bazel/bun/repositories.bzl), whose fetch fails without them: @biomejs/biome, whose
// bin/biome is the launcher node_modules/.bin/biome links, and this machine's native package
// (prepushBiomeNative), whose file biome the rule reads beside the launcher's package. The
// launcher's package depends on the native one, as Biome's own does through its
// optionalDependencies, so the native package is beside it under either of Bun's linkers: the
// isolated one puts beside a package only its dependencies, and the fixture does not choose the
// linker, since the rule copies no bunfig.toml.
func prepushRegistry() []prepushRegistryPackage {
	native := prepushBiomeNative()
	return []prepushRegistryPackage{
		{name: "prepush-dep", fields: `,"main":"index.js"`, files: map[string]leakguardtest.Member{
			"index.js": {Body: "module.exports = 1;\n", Mode: 0o644},
		}},
		{name: "@biomejs/biome", fields: `,"bin":{"biome":"bin/biome"},"optionalDependencies":{"` + native + `":"1.0.0"}`, files: map[string]leakguardtest.Member{
			"bin/biome": {Body: "#!/bin/sh\n# The Biome launcher of the push step harness's native fixture.\nexit 0\n", Mode: 0o755},
		}},
		{name: native, files: map[string]leakguardtest.Member{
			"biome": {Body: "#!/bin/sh\n# The native Biome of the push step harness's native fixture.\nexit 0\n", Mode: 0o755},
		}},
	}
}

// prepushBiomeNative is the package of Biome's native file for this machine, named as the head's
// bun_install names it: @biomejs/cli-<linux|darwin>-<arm64|x64>, linux on Linux and darwin
// elsewhere, arm64 on arm64 and x64 elsewhere.
func prepushBiomeNative() string {
	platform, arch := "darwin", "x64"
	if runtime.GOOS == "linux" {
		platform = "linux"
	}
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	return "@biomejs/cli-" + platform + "-" + arch
}

// prepushPackage is the package.json of the native commit, which requires each package of
// registry at 1.0.0: the head's bun_install binds Biome's launcher and native file from every
// install, so the commit requires Biome's two packages beside prepush-dep. serveNative makes it
// once, and the commit holds it and lockfile installs from it, the same bytes.
func prepushPackage(registry []prepushRegistryPackage) string {
	dependencies := make([]string, 0, len(registry))
	for _, p := range registry {
		dependencies = append(dependencies, `"`+p.name+`":"1.0.0"`)
	}
	return `{"name":"prepush-standin","private":true,"dependencies":{` + strings.Join(dependencies, ",") + "}}\n"
}

// prepushRegistryRefused matches a line that names a package of the native fixture's registry
// (prepushRegistry) beside a 503, as Bun prints a request the refused registry answered. Bun asks
// for the packages together and may name any of them first, or several, and a request's path may
// spell a scoped name's "/" as %2f.
func prepushRegistryRefused() string {
	var names []string
	for _, p := range prepushRegistry() {
		names = append(names, strings.ReplaceAll(regexp.QuoteMeta(p.name), "/", "(?:/|%2[fF])"))
	}
	name := "(?:" + strings.Join(names, "|") + ")"
	return name + ".*503|503.*" + name
}

// prepushNativeHeadFiles are the files of the head beside prepushConsumerFiles that a native commit
// holds as the head holds them: the setup-bazel bootstrap, the tool rows and the pin it reads, and
// the repository rule of the Bun targets.
var prepushNativeHeadFiles = []string{
	".github/actions/setup-bazel/bootstrap.sh", ".github/scripts/ci-tools.sh", ".github/ci-tools.yaml",
	".bazelversion", "bazel/bun/repositories.bzl",
}

// prepushNativeFiles are the native commit's own graph: the configuration CI's invocation names
// (--config=ci), the root package, whose files the check reads (FAIL among them), the check's rule,
// a repository rule that links a file of this machine's that a variable names, the producer of the
// lint inputs, the native reader and planner/runner targets and the package of bazel/bun/repositories.bzl.
var prepushNativeFiles = map[string]string{
	".bazelrc": "# The configuration that CI's shared invocation and bazel/prepush.sh name.\n" +
		"common:ci --color=no\n",
	"BUILD.bazel": "# The root package of the push step harness's native fixture\n" +
		"# (packages/daemon/internal/leakguard/prepush_step_test.go, prepushNative).\n" +
		"exports_files([\"package.json\"])\n\n" +
		"# Every file at the root: the check's work and the files it reads, FAIL among them.\n" +
		"filegroup(\n" +
		"    name = \"markers\",\n" +
		"    srcs = glob([\"*\"], exclude = [\"MODULE.bazel.lock\"]),\n" +
		"    visibility = [\"//visibility:public\"],\n" +
		")\n",
	"harness.bzl": "\"\"\"A repository of one file of this machine's, which the variable `variable` names.\"\"\"\n\n" +
		"def _host_file_impl(rctx):\n" +
		"    path = rctx.getenv(rctx.attr.variable)\n" +
		"    if not path:\n" +
		"        fail(\"%s names no file for this repository\" % rctx.attr.variable)\n" +
		"    rctx.symlink(path, rctx.attr.file)\n" +
		"    rctx.file(\"BUILD.bazel\", 'exports_files([\"%s\"], visibility = [\"//visibility:public\"])\\n' % rctx.attr.file)\n\n" +
		"host_file = repository_rule(\n" +
		"    implementation = _host_file_impl,\n" +
		"    attrs = {\n" +
		"        \"file\": attr.string(mandatory = True),\n" +
		"        \"variable\": attr.string(mandatory = True),\n" +
		"    },\n" +
		")\n",
	"checks/defs.bzl": "\"\"\"The check of the push step harness's native fixture: a test whose work is check-fast.sh.\"\"\"\n\n" +
		"def _prepush_check_test_impl(ctx):\n" +
		"    launcher = ctx.actions.declare_file(ctx.label.name + \".sh\")\n" +
		"    ctx.actions.write(launcher, \"#!/bin/sh\\nexec sh check-fast.sh \\\"$@\\\"\\n\", is_executable = True)\n" +
		"    return [DefaultInfo(executable = launcher, runfiles = ctx.runfiles(files = ctx.files.data))]\n\n" +
		"prepush_check_test = rule(\n" +
		"    implementation = _prepush_check_test_impl,\n" +
		"    test = True,\n" +
		"    attrs = {\"data\": attr.label_list(allow_files = True)},\n" +
		")\n",
	"tools/bazelci/cmd/lint-inputs/BUILD.bazel": "# The producer of the lint inputs that bazel/prepush.sh runs before its checks.\n" +
		"genrule(\n" +
		"    name = \"lint-inputs\",\n" +
		"    srcs = [\"collect.sh\"],\n" +
		"    outs = [\"lint-inputs.sh\"],\n" +
		"    cmd = \"cp $< $@ && chmod +x $@\",\n" +
		"    executable = True,\n" +
		")\n",
	"tools/bazelci/cmd/lint-inputs/collect.sh": "#!/bin/sh\n" +
		"# `collect --head <H> (--base <B> | --no-base) --event <event> --out <dir>`: the schema-1\n" +
		"# comparison fact of the push step harness's native fixture, written to <dir>.\n" +
		"set -eu\n" +
		"[ \"${1:-}\" = collect ] || { echo \"lint-inputs: answers collect alone\" >&2; exit 2; }\n" +
		"shift\n" +
		"out= comparison=\n" +
		"while [ \"$#\" -gt 0 ]; do\n" +
		"  case $1 in\n" +
		"  --out) out=$2; shift 2 ;;\n" +
		"  --base) comparison=\"{\\\"kind\\\":\\\"base\\\",\\\"base\\\":\\\"$2\\\"}\"; shift 2 ;;\n" +
		"  --no-base) comparison='{\"kind\":\"none\"}'; shift ;;\n" +
		"  --head | --event) shift 2 ;;\n" +
		"  *) echo \"lint-inputs: no argument $1\" >&2; exit 2 ;;\n" +
		"  esac\n" +
		"done\n" +
		"[ -n \"$out\" ] && [ -n \"$comparison\" ] || { echo \"lint-inputs: no --out or no base fact\" >&2; exit 2; }\n" +
		"mkdir -p \"$out\"\n" +
		"printf '{\"schema\":1,\"comparison\":%s}\\n' \"$comparison\" >\"$out/schema1-fixture\"\n",
	"tools/bazelci/cmd/bazel-cache/BUILD.bazel": "# The head's compiled native verdict reader, where rules_go puts a go_binary's output.\n" +
		"genrule(\n" +
		"    name = \"bazel-cache\",\n" +
		"    srcs = [\"@prepush_reader//:bazel-cache\"],\n" +
		"    outs = [\"bazel-cache_/bazel-cache\"],\n" +
		"    cmd = \"cp -L $< $@ && chmod +x $@\",\n" +
		"    executable = True,\n" +
		")\n",
	"tools/bazelci/cmd/bazel-shards/BUILD.bazel": "# The head's compiled required-target planner and runner.\n" +
		"genrule(\n" +
		"    name = \"bazel-shards\",\n" +
		"    srcs = [\"@prepush_shards//:bazel-shards\"],\n" +
		"    outs = [\"bazel-shards_/bazel-shards\"],\n" +
		"    cmd = \"cp -L $< $@ && chmod +x $@\",\n" +
		"    executable = True,\n" +
		")\n",
	"bazel/bun/BUILD.bazel": "# The package of repositories.bzl, which MODULE.bazel loads its bun_install from.\n",
	"patches/.keep":         "",
}

// prepushNativeModule is the native commit's MODULE.bazel, of the name of the file's repository,
// its sha256 and the server's URL.
const prepushNativeModule = `module(name = "prepush_harness")

http_file = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_file")

http_file(
    name = "%[1]s",
    sha256 = "%[2]s",
    urls = ["%[3]s/deps/prepush-dep.txt"],
)

host_file = use_repo_rule("//:harness.bzl", "host_file")

host_file(
    name = "prepush_host_bun",
    file = "bun",
    variable = "` + prepushHarnessBun + `",
)

host_file(
    name = "prepush_reader",
    file = "bazel-cache",
    variable = "` + prepushStandInBazelCache + `",
)

host_file(
    name = "prepush_shards",
    file = "bazel-shards",
    variable = "` + prepushStandInBazelShards + `",
)

bun_install = use_repo_rule("//bazel/bun:repositories.bzl", "bun_install")

bun_install(
    name = "prepush_node_modules",
    bun = "@prepush_host_bun//:bun",
    package_json = "//:package.json",
)
`

// prepushNativeChecks is the native commit's checks/BUILD.bazel, of the name of the file's
// repository. The check holds the install through :files, the public target of the head's
// bun_install that holds its install_fields.json and install.tar, the archive of the whole
// installed tree, as the head's own Bun targets hold @bun_deps//:files (bazel/bun/inputs.bzl); the
// rule exports no package.json.
const prepushNativeChecks = `load(":defs.bzl", "prepush_check_test")

# The check whose work is check-fast.sh. It needs the downloaded file and the installed
# node_modules, the install's archive and its manifest fields, so its preparation fetches both
# and its test action reads the installed bytes.
prepush_check_test(
    name = "fast",
    data = [
        "//:markers",
        "@%s//file",
        "@prepush_node_modules//:files",
    ],
)
`

// serveNative starts the rig's native sources and makes the native commit's files.
func (r *prepushRig) serveNative(t *testing.T) *prepushNative {
	t.Helper()
	bazelisk, bazel := fixturegit.PinnedBazel(t)
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("the native cases' repository rule installs with bun, and the test's PATH holds none: %v", err)
	}
	n := &prepushNative{bun: bun, shards: prepushTool(t, "bazel-shards")}
	dep := "the file a repository rule of the push step harness's native commit downloads\n"
	digest := sha256.Sum256([]byte(dep))
	n.sha256 = hex.EncodeToString(digest[:])
	type route struct {
		refused *atomic.Bool
		serve   func(w http.ResponseWriter, req *http.Request)
	}
	fixed := func(body []byte) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }
	}
	routes := map[string]route{"/deps/prepush-dep.txt": {&n.dep, fixed([]byte(dep))}}
	// Each package of the registry, refused with it (pkg): its metadata at /npm/<name>, and its
	// tarball at the path the metadata names, npm's /npm/<name>/-/<name without its scope>-1.0.0.tgz.
	// The routes are of the decoded path (req.URL.Path), so a scoped name's route answers a request
	// whether it spells the scope's "/" as it is or as %2f, as npm's client asks for a scoped
	// package's metadata.
	registry := prepushRegistry()
	for _, p := range registry {
		members := map[string]leakguardtest.Member{
			"package/package.json": {Body: `{"name":"` + p.name + `","version":"1.0.0"` + p.fields + "}\n", Mode: 0o644},
		}
		for name, member := range p.files {
			members["package/"+name] = member
		}
		archive := leakguardtest.Tarball(t, members)
		sum := sha512.Sum512(archive)
		integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
		tarball := "/npm/" + p.name + "/-/" + p.name[strings.LastIndexByte(p.name, '/')+1:] + "-1.0.0.tgz"
		routes[tarball] = route{&n.pkg, fixed(archive)}
		routes["/npm/"+p.name] = route{&n.pkg, func(w http.ResponseWriter, req *http.Request) {
			_, _ = w.Write([]byte(`{"name":"` + p.name + `","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{"name":"` + p.name + `","version":"1.0.0"` + p.fields + `,` +
				`"dist":{"tarball":"http://` + req.Host + tarball + `","integrity":"` + integrity + `"}}}}`))
		}}
	}
	for _, tool := range []fixturegit.PinnedTool{bazelisk, bazel} {
		path, ok := strings.CutPrefix(tool.Primary, "https://github.com/")
		if !ok {
			t.Fatalf("the primary of .github/ci-tools.yaml's row %s, %s, is no address of github.com, which CI_TOOLS_GITHUB_BASE replaces", tool.Row, tool.Primary)
		}
		file := tool.Path
		routes["/github/"+path] = route{&n.tools, func(w http.ResponseWriter, req *http.Request) { http.ServeFile(w, req, file) }}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		served, ok := routes[req.URL.Path]
		switch {
		case strings.HasPrefix(req.URL.Path, "/ghcr/"):
			http.Error(w, "the harness serves no ghcr mirror", http.StatusServiceUnavailable)
		case !ok:
			http.NotFound(w, req)
		case served.refused.Load():
			n.refused.Add(1)
			http.Error(w, "the case refuses this source", http.StatusServiceUnavailable)
		default:
			served.serve(w, req)
		}
	}))
	t.Cleanup(server.Close)
	n.url = server.URL
	n.files = maps.Clone(prepushNativeFiles)
	for _, name := range slices.Concat(prepushConsumerFiles, prepushNativeHeadFiles) {
		n.files[name] = prepushFile(t, filepath.Join(prepushRoot, name))
	}
	for _, name := range []string{"check-fast.sh", ".github/workflows/ci.yaml", ".github/ci/configurations.json", ".github/ci/cold-seconds.tsv", "tools/bazelci/cmd/bazel-shards/main.go"} {
		n.files[name] = r.standIn[name]
	}
	n.files["package.json"] = prepushPackage(registry)
	n.files["bun.lock"] = n.lockfile(t, r)
	return n
}

// lockfile is the bun.lock that `bun install` writes for the native commit's package.json against
// the registry, in a scratch directory of the rig's whose Bun cache no push reads.
func (n *prepushNative) lockfile(t *testing.T, r *prepushRig) string {
	t.Helper()
	dir := filepath.Join(r.root, "native-lock")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(n.files["package.json"]), 0o600); err != nil {
		t.Fatal(err)
	}
	r.setup.With("PATH="+filepath.Dir(n.bun)+":/usr/bin:/bin", "BUN_CONFIG_REGISTRY="+n.url+"/npm/",
		"BUN_INSTALL_CACHE_DIR="+filepath.Join(dir, "bun-cache")).Run(dir, n.bun, "install")
	return prepushFile(t, filepath.Join(dir, "bun.lock"))
}

// tree is the native commit with files beside it, each a path in the tree to its content, and its
// MODULE.bazel and checks/BUILD.bazel naming dep as the downloaded file's repository: two commits
// of two names fetch the one file once each, the second time by its sha256 from Bazel's
// repository cache where the first left it.
func (n *prepushNative) tree(dep string, files map[string]string) map[string]string {
	tree := maps.Clone(n.files)
	tree["MODULE.bazel"] = fmt.Sprintf(prepushNativeModule, dep, n.sha256, n.url)
	tree["checks/BUILD.bazel"] = fmt.Sprintf(prepushNativeChecks, dep)
	maps.Copy(tree, files)
	return tree
}

// pushing is a push of args to Q by a native commit: the tool rows' sources through the two seams
// of .github/scripts/ci-tools.sh that fixture tests set, the registry, and the bun of the commit's
// repository rule. It pushes to Q, not G: the GitHub stand-in's https_proxy would take every
// address Bazel reads, the Bazel Central Registry's among them, to its own github.com.
func (n *prepushNative) pushing(args []string) prepushPush {
	return prepushPush{args: args, env: []string{
		"CI_TOOLS_GITHUB_BASE=" + n.url + "/github", "CI_TOOLS_GHCR_BASE=" + n.url + "/ghcr",
		"BUN_CONFIG_REGISTRY=" + n.url + "/npm/", prepushHarnessBun + "=" + n.bun,
		prepushStandInBazelShards + "=" + n.shards,
	}}
}

// checkNativeRuns holds res's runs of real Bazel's check to one run for each of commits, in order,
// from repo, each of the commit's own private worktree (checkWorktrees): Bazel ran the check as a
// test action from its runfiles, not from that worktree, with Bazel's own test environment, in
// which no variable of the push's holds the push's value but the two the catalog's --test_env
// words forward (the fixture's configurations.json), so the native route hands a check no value
// of the push's that its CI definition does not name. A test action of Bazel's carries none of the
// runtime's git settings, which checkRuns holds where the stand-in Bazel hands a check the
// environment bazel/prepush.sh started Bazel with.
func (r *prepushRig) checkNativeRuns(t *testing.T, repo string, res prepushResult, commits ...string) {
	t.Helper()
	for i, run := range r.checkWorktrees(t, repo, res, commits) {
		commit := commits[i]
		if run.pwd == run.source {
			t.Errorf("the run of %s ran in its worktree %s, want Bazel's runfiles of the check", commit, run.pwd)
		}
		for name, value := range run.env {
			if pushed, carried := res.env[name]; carried && value == pushed && name != prepushStandInLog && name != prepushPushMark {
				t.Errorf("the run of %s saw %s=%q as the push set it, which no --test_env word of the workflow forwards", commit, name, value)
			}
		}
	}
}

// prepushBoundLine is the step's line for a commit the bound stopped, and prepushUnrunLine the
// one for a commit the bound left unrun.
func prepushBoundLine(commit string) string {
	return "prepush " + commit + ": incomplete, stopped by the 240-second bound"
}

func prepushUnrunLine(commit string) string {
	return "prepush " + commit + ": not run, the 240-second bound was reached"
}

// endedWithin fails the test unless res ended within limit after the step's first line, which
// the step prints when the leak check has ended.
func endedWithin(t *testing.T, res prepushResult, limit time.Duration) {
	t.Helper()
	if res.started.IsZero() {
		t.Fatalf("the push's output holds no first line of the step, `prepush: started at <epoch seconds>, bound 240 s`")
	}
	if took := res.ended.Sub(res.started); took > limit {
		t.Errorf("the push ended %s after the step's first line, want within %s", took.Round(time.Second), limit)
	}
}

// A clean commit reaches its destination within 250 s after the leak check ends, the bound and
// 10 s for the transfer, when the step cannot finish, and the step says why. Three cases are
// native (prepushNative), each with an empty cache, and each refuses one source of the commit's
// real preparation, so bazel/prepush.sh exits 3 and the commit is incomplete, with the refused
// source and its 503 in the output and the refused source read: the downloads of the head's tool
// rows, which the commit's setup-bazel bootstrap installs bazelisk and Bazel from; the download of
// the file that Bazel's http_file fetches; and the registry that the head's bun_install installs
// the check's node_modules from. In the other two the stand-in check sleeps 300 s under STALL,
// ending at once on SIGTERM or ignoring it, so the bound stops the commit. When the registry is
// refused, Bun prints its refusal on a line that begins `error:`, and the case holds that the line
// and the step's line after it are both shown: `jj git push` shows the lines of git's standard
// error from its first error-looking line on, which the jj that .github/ci-tools.yaml pins does
// (its row's "push output"). The native cases push to Q (prepushNative.pushing), and the stand-in
// cases to G. Each case runs on a rig of its own, beside the others.
func TestPushStepLetsAPushGoOnWhenItCannotFinish(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	cases := []struct {
		name string
		// refuse is the source of the native preparation the case refuses, none for a stand-in the
		// bound stops.
		refuse func(n *prepushNative) *atomic.Bool
		files  map[string]string
		// reasons are what the output must hold, each on a line: the refused source and its 503.
		reasons []string
		// errorLine is whether the preparation prints a line that begins `error:`.
		errorLine bool
	}{
		{name: "the tool rows' downloads refused", refuse: func(n *prepushNative) *atomic.Bool { return &n.tools },
			reasons: []string{`ci-tools: bazelisk(-aarch64)?: github-release did not serve the bytes`, `returned error: 503`, `prepush: INCOMPLETE: setup-bazel exited`}},
		{name: "the repository rule's download refused", refuse: func(n *prepushNative) *atomic.Bool { return &n.dep },
			reasons: []string{`/deps/prepush-dep\.txt.*503|503.*/deps/prepush-dep\.txt`}},
		{name: "the package registry refused", refuse: func(n *prepushNative) *atomic.Bool { return &n.pkg },
			reasons: []string{prepushRegistryRefused()}, errorLine: true},
		{name: "a stand-in that ends at once on SIGTERM", files: map[string]string{"STALL": "x\n"}},
		{name: "a stand-in that ignores SIGTERM", files: map[string]string{"STALL": "x\n", "IGNORETERM": "x\n"}},
	}
	eachClient(t, func(t *testing.T, client prepushClient) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r := newPrepushRig(t, kit)
				var res prepushResult
				var line string
				if tc.refuse != nil {
					n := r.serveNative(t)
					repo := r.repo(t, "repo", r.qURL, true)
					commit := r.commit(t, repo, n.tree("prepush_dep", nil), "a clean commit", r.main[2])
					r.branch(t, repo, "recovery", commit)
					tc.refuse(n).Store(true)
					res = r.push(t, repo, n.pushing(client.push("recovery")))
					r.landed(t, res, r.q, "recovery", commit)
					line = "prepush " + commit + ": incomplete"
					if n.refused.Load() == 0 {
						t.Errorf("the preparation read the refused source not once, want its refusal to be what left the commit incomplete")
					}
				} else {
					g := r.serveGitHub(t)
					repo := r.gitHubRepo(t, g, "repo", true)
					commit := r.commit(t, repo, r.tree(tc.files), "a clean commit", r.main[2])
					r.branch(t, repo, "recovery", commit)
					res = r.push(t, repo, g.pushing(client.push("recovery")))
					r.landed(t, res, g.path, "recovery", commit)
					line = prepushBoundLine(commit)
				}
				saysLine(t, res, line)
				for _, reason := range tc.reasons {
					if !regexp.MustCompile(reason).MatchString(res.out) {
						t.Errorf("the push's output holds no line that matches %q, the reason the preparation did not finish", reason)
					}
				}
				if tc.errorLine {
					errorAt := regexp.MustCompile(`(?m)^(git: )? ?error: .*503`).FindStringIndex(res.out)
					lineAt := strings.Index(res.out, line)
					if errorAt == nil || lineAt < errorAt[1] {
						t.Errorf("the push's output holds no line of the preparation's that begins `error:` with the step's line %q after it", line)
					}
				}
				if regexp.MustCompile(`(?m)^(?:git: )?prepush(?: [^:\n]+: FAIL\b|: the push is refused\b)`).MatchString(res.out) {
					t.Errorf("a push the step could not finish read as a FAIL")
				}
				endedWithin(t, res, 250*time.Second)
			})
		}
	})
}

// Native (prepushNative): a commit that holds FAIL is refused while every source of its
// preparation refuses, since a push of a clean commit while they answered filled the caches
// bazel/prepush.sh keeps in the role's home: the bootstrap's verified bazelisk and Bazel, the
// downloaded file in Bazel's repository cache, which the FAIL commit's http_file reads by its
// sha256 under a repository name the first commit did not use, and the installed node_modules in
// the output base. The preparation then reads none of the refused sources, the check runs from the
// FAIL commit's private worktree (checkNativeRuns), and the refusal names the commit and its
// failing check.
func TestPushStepRefusesAFailWhenPreparationReadsTheCache(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		n := r.serveNative(t)
		repo := r.repo(t, "repo", r.qURL, true)
		warm := r.commit(t, repo, n.tree("prepush_dep_warm", nil), "a clean commit whose preparation fills the caches", r.main[2])
		r.branch(t, repo, "warm", warm)
		res := r.push(t, repo, n.pushing(client.push("warm")))
		r.landed(t, res, r.q, "warm", warm)
		saysLine(t, res, "prepush "+warm+": pass")
		n.tools.Store(true)
		n.dep.Store(true)
		n.pkg.Store(true)
		fail := r.commit(t, repo, n.tree("prepush_dep", map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "cached-fail", fail)
		before := r.refs(t, r.q)
		res = r.push(t, repo, n.pushing(client.push("cached-fail")))
		r.refusedFail(t, res, before, fail)
		r.checkNativeRuns(t, repo, res, fail)
		if refused := n.refused.Load(); refused != 0 {
			t.Errorf("the preparation read its refused sources %d times, want it to read its caches alone", refused)
		}
	})
}

// Two refs at two commits, the first holding FAIL and the second STALL, are
// refused within 250 s after the leak check ends: the FAIL the step recorded before the bound
// came still refuses the push, which names it, and the step says the bound stopped the second.
func TestPushStepKeepsAFailItHoldsAtTheBound(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
		r.branch(t, repo, "kept-1", fail)
		r.branch(t, repo, "kept-2", stall)
		before := r.refs(t, g.path)
		res := r.push(t, repo, g.pushing(client.push("kept-1", "kept-2")))
		r.refusedAt(t, res, g.path, before, fail)
		saysLine(t, res, prepushBoundLine(stall))
		endedWithin(t, res, 250*time.Second)
	})
}

// waitingCheck is the process group of a stand-in run under log that waits for the test's signal
// (SIGNALME), 0 for none yet: the check's own group, which the Bazel that ran it gave it and the
// run's "process" names.
func waitingCheck(log string) int {
	index, err := os.ReadFile(filepath.Join(log, "runs"))
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(index)) {
		dir := strings.TrimSuffix(line, "\n")
		if _, err := os.Stat(filepath.Join(dir, "signal-me")); err != nil {
			continue
		}
		if process := standInProcess(dir); process[1] > 0 {
			return process[1]
		}
	}
	return 0
}

// standInProcess is the pid, the process group and the session of the stand-in run whose
// directory is dir, zeros where it wrote none.
func standInProcess(dir string) [3]int {
	var process [3]int
	read, err := os.ReadFile(filepath.Join(dir, "process"))
	if err != nil {
		return process
	}
	for i, field := range strings.Fields(string(read)) {
		if i < len(process) {
			process[i], _ = strconv.Atoi(field)
		}
	}
	return process
}

// signalsTheCheck is what a case does while its push runs that sends sig, from this process, to
// the process group of the stand-in check that waits for it (SIGNALME), once it waits: the check,
// not bazel/prepush.sh or its Bazel, as a check whose own process a signal ended.
func signalsTheCheck(sig syscall.Signal) func(t *testing.T, run *prepushRunning) {
	return func(t *testing.T, run *prepushRunning) {
		group := 0
		if !run.waitFor(func() bool { group = waitingCheck(run.standIn); return group > 0 }) {
			t.Errorf("no stand-in check waited for the case's %s", sig)
			return
		}
		if err := syscall.Kill(-group, sig); err != nil {
			t.Errorf("send %s to the stand-in check's process group %d: %v", sig, group, err)
		}
	}
}

// A check that a signal ended, or that exited 143 or 124 by itself, is a FAIL, as CI reports a
// test a signal ended or that exited non-zero, and none is read as stopped by the bound: the
// stand-in check is ended by SIGKILL from this process while bazel/prepush.sh and its Bazel run on;
// it exits 143, and 124; it is ended by SIGINT; and of two checks of one invocation
// (testdata/prepush-standin/two-checks.json as the commit's graph), one is ended by SIGKILL and the
// other exits 1. Each is refused, and bazel/prepush.sh's native verdict in the push's output names
// each failed check. A signal goes to the check's process group, the one its Bazel gave it, as a
// terminal's goes to its group.
func TestPushStepReadsAnEndedCheckAsAFail(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	twoChecks, err := os.ReadFile("testdata/prepush-standin/two-checks.json")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		files  map[string]string
		signal syscall.Signal
		failed []string
	}{
		{"a check ended by SIGKILL", map[string]string{"SIGNALME": "x\n"}, syscall.SIGKILL, []string{prepushCheckLabel}},
		{"a check that exits 143", map[string]string{"EXIT": "143\n"}, 0, []string{prepushCheckLabel}},
		{"a check that exits 124", map[string]string{"EXIT": "124\n"}, 0, []string{prepushCheckLabel}},
		{"a check ended by SIGINT", map[string]string{"SIGNALME": "x\n"}, syscall.SIGINT, []string{prepushCheckLabel}},
		{"one check ended by SIGKILL and one that exits 1", map[string]string{"standin/graph.json": string(twoChecks), "SIGNALME": "x\n"}, syscall.SIGKILL, []string{prepushCheckLabel, "//checks:fails"}},
	}
	eachClient(t, func(t *testing.T, client prepushClient) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				r, g, repo := newGitHubRig(t, kit)
				commit := r.commit(t, repo, r.tree(tc.files), "a commit whose check ends", r.main[2])
				r.branch(t, repo, "ended", commit)
				before := r.refs(t, g.path)
				p := g.pushing(client.push("ended"))
				if tc.signal != 0 {
					p.during = signalsTheCheck(tc.signal)
				}
				res := r.push(t, repo, p)
				r.refusedAt(t, res, g.path, before, commit)
				failedChecks(t, res, tc.failed...)
				if strings.Contains(res.out, "240-second bound") {
					t.Errorf("a check that ended read as stopped by the bound")
				}
			})
		}
	})
}

// A clean commit pushed while the git that the step and its bazel/prepush.sh find first on their
// path (gitKit's) hangs in bazel/prepush.sh's git merge-base, and once while it hangs in the step's
// git rev-parse of the pushed object, reaches G with the line of what stopped it, and every process
// of the step is gone within 240 s after its first line (push). The merge base is
// bazel/prepush.sh's to compute, under a timeout of its own, so that hang leaves the commit
// incomplete with bazel/prepush.sh's reason; the peeling is the step's, under the work's bound.
func TestPushStepBoundsItsOwnGit(t *testing.T) {
	t.Parallel()
	kit := gitKit(t)
	for _, tc := range []struct{ name, hang string }{
		{"a git that hangs in git merge-base", "merge-base"},
		{"a git that hangs in git rev-parse of the pushed object", "rev-parse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eachClient(t, func(t *testing.T, client prepushClient) {
				r, g, repo := newGitHubRig(t, kit)
				clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
				r.branch(t, repo, "own-git", clean)
				res := r.push(t, repo, g.pushing(client.push("own-git"), prepushHarnessGit+"="+tc.hang))
				r.landed(t, res, g.path, "own-git", clean)
				if tc.hang == "merge-base" {
					saysLine(t, res, "prepush "+clean+": incomplete")
					saysLine(t, res, "prepush: INCOMPLETE: merge-base preparation exited 124")
				} else {
					saysLine(t, res, "prepush: stopped by the 240-second bound before any commit started")
				}
				endedWithin(t, res, 250*time.Second)
			})
		})
	}
}

// prepushHandRun is bazel/prepush.sh run by hand in a repository beside a push, as a second run of
// the command the step runs (TestPushStepEndsEveryProcessOfTheSession): its own directory, the
// scratch parent its worktree is under, the file whose being there lets its held stand-in end, and
// the command, which exited once exited is closed.
type prepushHandRun struct {
	dir, scratch, release string
	command               *exec.Cmd
	output                prepushOutput
	exited                chan struct{}
	err                   error
}

// handRun starts bazel/prepush.sh in repo for commit, `bash bazel/prepush.sh <commit>
// refs/remotes/origin/HEAD` with the commit's own bazel/prepush.sh, as the step runs it, with the
// environment of a push of the rig's kit, a mark of its own, and a scratch parent and a cache of
// its own, and returns once its stand-in run has started, so its worktree is there. The run's
// stand-in is held (HOLD) until the test releases it.
func (r *prepushRig) handRun(t *testing.T, repo, commit string) *prepushHandRun {
	t.Helper()
	dir := filepath.Join(r.root, "hand-run")
	h := &prepushHandRun{dir: dir, scratch: filepath.Join(dir, "scratch"), release: filepath.Join(dir, "release"), exited: make(chan struct{})}
	env := r.environment(t, r.kit, dir, prepushPush{})
	if err := os.MkdirAll(h.scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	consumer := filepath.Join(dir, "prepush.sh")
	writeExecutable(t, consumer, []byte(r.standIn["bazel/prepush.sh"]))
	h.command = exec.Command("bash", consumer, commit, "refs/remotes/origin/HEAD")
	h.command.Dir = repo
	h.command.Env = append(env, "PREPUSH_SCRATCH_PARENT="+h.scratch, "PREPUSH_CACHE="+filepath.Join(dir, "cache"),
		prepushStandInRelease+"="+h.release)
	h.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	h.command.Stdout, h.command.Stderr = h.output.streams()
	h.command.WaitDelay = 10 * time.Second
	if err := h.command.Start(); err != nil {
		t.Fatalf("start the hand run of bazel/prepush.sh: %v", err)
	}
	go func() {
		h.err = h.command.Wait()
		close(h.exited)
	}()
	// A run the case did not let complete is killed with every process of its own: bazel/prepush.sh
	// runs Bazel in a process group of its own, and Bazel each check, which a kill of the command's
	// group does not reach.
	t.Cleanup(func() {
		select {
		case <-h.exited:
		default:
			_ = syscall.Kill(-h.command.Process.Pid, syscall.SIGKILL)
			killMarked(t, h.dir)
			<-h.exited
		}
	})
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "stand-in", "runs")); err == nil {
			return h
		}
		select {
		case <-h.exited:
			t.Fatalf("the hand run of bazel/prepush.sh ended (%v) before its stand-in started:\n%s", h.err, h.output.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hand run of bazel/prepush.sh started no stand-in within two minutes:\n%s", h.output.String())
		}
	}
}

// The hand-run case also observes the work, identified before the bound by its pid and start time,
// still alive after its bound record appears. A setsid observer waits for the real setsid, with
// the original arguments, and records its native return code: timeout's group-wide SIGKILL kills
// timeout too (-9), whereas a work that exits at the first SIGTERM lets timeout return 124. The
// observer stays outside the work's session and changes neither signal nor timeout.
//
// A commit whose stand-in check starts a child that ignores SIGTERM and then ends at once on
// SIGTERM itself, under STALL, so bazel/prepush.sh, its Bazel and the work's own child end before
// that child does. The child, in the process group the check's Bazel gave the check, which no kill
// of bazel/prepush.sh's reaches, is gone within 240 s after the step's first line (push), and git
// worktree list names no worktree bazel/prepush.sh made for the push, while a second run of the
// same command, started by hand in the same repository before the push and still running, keeps
// its worktree and completes. Once more with a git first on the cleanup's path
// (gitKit's) that ignores SIGTERM in git worktree remove: every process is still gone within 240
// s, each git worktree remove of bazel/prepush.sh's cleanup and of the step's has a timeout as its
// parent, and git worktree list still names no worktree of the push's, since the cleanup also
// removes the registration of each worktree git did not remove. And once with a check that deletes
// its worktree's .git file and then stalls (NOGITFILE and STALL), as a removal the bound's kill
// stopped part way leaves the worktree, which git worktree remove refuses, beside two worktrees the
// test added to the same repository for other runs of bazel/prepush.sh: one intact and one also
// missing its .git file. The push's TMPDIR is reached through a symbolic link, so git records a
// different, physical path. Within 240 s the push's directory and registration are gone and no
// process of the push is left, while the intact worktree's files and both other runs'
// registrations are unchanged. Two reruns keep those registrations unchanged too: an rm first on
// the cleanup's path sleeps 60 s when removing the push's directory, yet the step ends within 240 s
// and names the directory it left; a date first on the path answers the exit trap with 239 s after
// the start, and an rm records each start, so the trap must start no rm and print the same
// left-directory line.
func TestPushStepEndsEveryProcessOfTheSession(t *testing.T) {
	t.Parallel()
	stubborn := map[string]string{"STUBBORN": "x\n", "STALL": "x\n"}
	t.Run("beside a hand run of the consumer", func(t *testing.T) {
		t.Parallel()
		kit := harnessKit(t)
		eachClient(t, func(t *testing.T, client prepushClient) {
			r, g, repo := newGitHubRig(t, kit)
			commit := r.commit(t, repo, r.tree(stubborn), "a commit whose check leaves a child that ignores SIGTERM", r.main[2])
			held := r.commit(t, repo, r.tree(map[string]string{"HOLD": "x\n"}), "a commit the hand run holds", r.main[2])
			r.branch(t, repo, "session", commit)
			hand := r.handRun(t, repo, held)
			p := g.pushing(client.push("session"))
			p.others = hand.scratch
			observer := filepath.Join(r.root, "bound-observer")
			if err := os.Mkdir(observer, 0o700); err != nil {
				t.Fatal(err)
			}
			realSetsid, err := exec.LookPath("setsid")
			if err != nil {
				t.Fatal(err)
			}
			boundStatus := filepath.Join(r.root, "bound-status")
			// subprocess waits for its own child, not a pid rediscovered after it might be
			// reused. Its child is not a process-group leader, so real setsid execs timeout
			// without forking, as it does for the hook's non-job-control shell.
			observe := "#!/usr/bin/env python3\n" +
				"from pathlib import Path\n" +
				"import os\n" +
				"import subprocess\n" +
				"import sys\n" +
				"if sys.argv[1:6] != ['-w', 'timeout', '-k', '10', '215']:\n" +
				"    os.execv(" + strconv.Quote(realSetsid) + ", [" + strconv.Quote(realSetsid) + ", *sys.argv[1:]])\n" +
				"run = subprocess.run([" + strconv.Quote(realSetsid) + ", *sys.argv[1:]])\n" +
				"Path(" + strconv.Quote(boundStatus) + ").write_text(str(run.returncode) + '\\n')\n" +
				"sys.exit(run.returncode if run.returncode >= 0 else 128 - run.returncode)\n"
			writeExecutable(t, filepath.Join(observer, "setsid"), []byte(observe))
			p.path = append(p.path, observer)
			p.during = workLivesAtBound
			res := r.push(t, repo, p)
			if read, err := os.ReadFile(boundStatus); err != nil || strings.TrimSpace(string(read)) != "-9" {
				t.Errorf("the work's real timeout ended with native return code %q (%v), want -9, killed by its SIGKILL after the first SIGTERM, not 124 from an early-exiting work", strings.TrimSpace(string(read)), err)
			}
			r.landed(t, res, g.path, "session", commit)
			saysLine(t, res, prepushBoundLine(commit))
			if len(res.runs) != 1 {
				t.Fatalf("the stand-in ran %d times, want once", len(res.runs))
			}
			if _, err := os.Stat(filepath.Join(res.runs[0].dir, "stubborn")); err != nil {
				t.Errorf("the stand-in started no child that ignores SIGTERM: %v", err)
			}
			if process := standInProcess(res.runs[0].dir); process[1] == 0 || process[1] == process[2] {
				t.Errorf("the stand-in check ran as pid, group and session %v, want a process group of its own that its Bazel gave it", process)
			}
			select {
			case <-hand.exited:
				t.Fatalf("the hand run ended (%v) before the test let it:\n%s", hand.err, hand.output.String())
			default:
			}
			if worktrees := r.worktrees(t, repo); !slices.ContainsFunc(worktrees, func(w string) bool { return strings.HasPrefix(w, hand.scratch+"/") }) {
				t.Errorf("git worktree list names %q after the push, want the hand run's worktree under %s still there", worktrees, hand.scratch)
			}
			if err := os.WriteFile(hand.release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			select {
			case <-hand.exited:
			case <-time.After(2 * time.Minute):
				t.Fatalf("the hand run did not complete within two minutes of its release:\n%s", hand.output.String())
			}
			if hand.err != nil {
				t.Errorf("the hand run of bazel/prepush.sh ended with %v, want it to complete:\n%s", hand.err, hand.output.String())
			}
			if worktrees := r.worktrees(t, repo); len(worktrees) != 1 {
				t.Errorf("git worktree list names %q once the hand run completed, want the repository's own worktree alone", worktrees)
			}
		})
	})
	t.Run("with a git that ignores SIGTERM in git worktree remove", func(t *testing.T) {
		t.Parallel()
		kit := gitKit(t)
		eachClient(t, func(t *testing.T, client prepushClient) {
			r, g, repo := newGitHubRig(t, kit)
			commit := r.commit(t, repo, r.tree(stubborn), "a commit whose check leaves a child that ignores SIGTERM", r.main[2])
			r.branch(t, repo, "session", commit)
			calls := filepath.Join(r.root, "git-worktree-remove")
			p := g.pushing(client.push("session"), prepushHarnessGit+"=worktree-remove", prepushHarnessGitLog+"="+calls)
			res := r.push(t, repo, p)
			r.landed(t, res, g.path, "session", commit)
			saysLine(t, res, prepushBoundLine(commit))
			read, err := os.ReadFile(calls)
			if err != nil {
				t.Fatalf("the cleanup ran no git worktree remove: %v", err)
			}
			for line := range strings.Lines(string(read)) {
				if parent, _, _ := strings.Cut(line, " "); parent != "timeout" {
					t.Errorf("the cleanup ran %q under %s, want each git of it a child of a timeout", strings.TrimSpace(line), parent)
				}
			}
		})
	})
	halfRemovedCase := func(t *testing.T, cleanup string) {
		t.Parallel()
		kit := gitKit(t)
		eachClient(t, func(t *testing.T, client prepushClient) {
			r, g, repo := newGitHubRig(t, kit)
			commit := r.commit(t, repo, r.tree(map[string]string{"NOGITFILE": "x\n", "STALL": "x\n"}), "a commit whose check deletes its worktree's .git file and stalls", r.main[2])
			r.branch(t, repo, "session", commit)
			// The concurrent worktree sits where bazel/prepush.sh puts another run's (handRun's), so a
			// cleanup that went by the consumer's layout alone, and not by the push's own directory,
			// would take it.
			scratch := filepath.Join(r.root, "hand-run", "scratch")
			concurrent := filepath.Join(scratch, "prepush.concurrent", "worktrees", "head")
			r.git(t, repo, "worktree", "add", "--detach", concurrent, r.main[2])
			// Another run's half-removed worktree must keep its registration too: a sweep of every
			// registration whose .git file is gone would remove it along with the push's own.
			halfRemoved := filepath.Join(scratch, "prepush.half-removed", "worktrees", "head")
			r.git(t, repo, "worktree", "add", "--detach", halfRemoved, r.main[2])
			if err := os.Remove(filepath.Join(halfRemoved, ".git")); err != nil {
				t.Fatal(err)
			}
			// files is each file of the concurrent worktree by its path there, its .git file among
			// them, and registration the given worktree's block of git worktree list --porcelain, ""
			// for none.
			files := func() (map[string][]byte, error) {
				held := map[string][]byte{}
				err := filepath.WalkDir(concurrent, func(path string, entry os.DirEntry, err error) error {
					if err != nil || entry.IsDir() {
						return err
					}
					body, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					rel, err := filepath.Rel(concurrent, path)
					held[rel] = body
					return err
				})
				return held, err
			}
			registration := func(worktree string) string {
				for block := range strings.SplitSeq(r.git(t, repo, "worktree", "list", "--porcelain"), "\n\n") {
					if strings.HasPrefix(block, "worktree "+worktree+"\n") {
						return block
					}
				}
				return ""
			}
			held, err := files()
			if err != nil {
				t.Fatal(err)
			}
			registered := registration(concurrent)
			if registered == "" {
				t.Fatalf("git worktree list names no worktree %s after the test added it", concurrent)
			}
			halfRemovedRegistered := registration(halfRemoved)
			if halfRemovedRegistered == "" {
				t.Fatalf("git worktree list names no other run's half-removed worktree %s after the test added it", halfRemoved)
			}
			status := filepath.Join(r.root, "hook-status")
			p := g.pushing(client.push("session"), prepushHarnessHookStatus+"="+status)
			p.others = scratch
			// The link is outside the push's directory and names its real TMPDIR, which push makes.
			tmp := filepath.Join(r.root, "pushes", strconv.Itoa(r.pushes+1), "tmp")
			link := filepath.Join(r.root, "push-tmp")
			if err := os.Symlink(tmp, link); err != nil {
				t.Fatal(err)
			}
			p.env = append(p.env, "TMPDIR="+link)
			calls := filepath.Join(r.root, "rm-calls")
			if cleanup != "" {
				bin := filepath.Join(r.root, "cleanup-bin")
				if err := os.Mkdir(bin, 0o700); err != nil {
					t.Fatal(err)
				}
				realRM, err := exec.LookPath("rm")
				if err != nil {
					t.Fatal(err)
				}
				rm := "#!/bin/sh\n"
				switch cleanup {
				case "slow rm":
					rm += "if [ -n \"${PREPUSH_DIR:-}\" ]; then\n" +
						"  for last; do :; done\n" +
						"  if [ \"$last\" = \"$PREPUSH_DIR\" ]; then sleep 60; fi\n" +
						"fi\n"
				case "no second left":
					rm += "printf '%s\\n' \"$@\" >>" + shellprefix.Literal(calls) + "\n"
					realDate, err := exec.LookPath("date")
					if err != nil {
						t.Fatal(err)
					}
					clock := shellprefix.Literal(filepath.Join(r.root, "start"))
					date := "#!/bin/sh\n" +
						"case \"$(tr '\\0' '\\n' </proc/$PPID/cmdline)\" in\n" +
						"  *" + shellprefix.Literal(filepath.Join(kit.hooks, "prepush-check")) + "*)\n" +
						"    if [ \"$*\" = +%s ]; then\n" +
						"      if [ -n \"${PREPUSH_DIR:-}\" ]; then\n" +
						"        IFS= read -r start <" + clock + " || exit 1\n" +
						"        echo \"$((start + 239))\"\n" +
						"      else\n" +
						"        " + shellprefix.Literal(realDate) + " \"$@\" | tee " + clock + "\n" +
						"      fi\n" +
						"      exit\n" +
						"    fi\n" +
						"    ;;\n" +
						"esac\n" +
						"exec " + shellprefix.Literal(realDate) + " \"$@\"\n"
					writeExecutable(t, filepath.Join(bin, "date"), []byte(date))
				}
				rm += "exec " + shellprefix.Literal(realRM) + " \"$@\"\n"
				writeExecutable(t, filepath.Join(bin, "rm"), []byte(rm))
				p.path = append(p.path, bin)
			}
			res := r.push(t, repo, p)
			r.landed(t, res, g.path, "session", commit)
			saysLine(t, res, prepushBoundLine(commit))
			if len(res.runs) != 1 {
				t.Fatalf("the stand-in ran %d times, want once", len(res.runs))
			}
			given := filepath.Dir(filepath.Dir(res.runs[0].env["PREPUSH_SCRATCH_PARENT"]))
			physicalTMP, err := filepath.EvalSymlinks(res.tmp)
			if err != nil {
				t.Fatal(err)
			}
			physical := filepath.Join(physicalTMP, filepath.Base(given))
			if res.env["TMPDIR"] != link || !strings.HasPrefix(given, link+"/") ||
				given == physical || !strings.HasPrefix(res.runs[0].pwd, physical+"/scratch/") {
				t.Fatalf("the push used TMPDIR %q, directory %q and worktree %q, want the symbolic link %s distinct from the physical path %s", res.env["TMPDIR"], given, res.runs[0].pwd, link, physical)
			}
			if cleanup == "" {
				if entries, err := os.ReadDir(res.tmp); err != nil || len(entries) != 0 {
					t.Errorf("the push's real TMPDIR %s holds %v (%v) after the push, want no directory the step made", res.tmp, entries, err)
				}
				if strings.Contains(res.out, " is left, the bound came first") {
					t.Error("the push printed a left-directory line, want its directory gone")
				}
				if _, err := os.Stat(res.runs[0].pwd); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the push's own worktree directory %s is there after the push (%v), want it gone", res.runs[0].pwd, err)
				}
			} else {
				saysLine(t, res, "prepush: "+given+" is left, the bound came first")
			}
			if cleanup == "no second left" {
				read, err := os.ReadFile(calls)
				if err != nil {
					t.Fatalf("the cleanup recorded no rm calls: %v", err)
				}
				if slices.Contains(strings.Split(string(read), "\n"), given) {
					t.Errorf("the exit trap started rm on %s with no second left", given)
				}
			}
			for _, worktree := range r.worktrees(t, repo) {
				if strings.HasPrefix(worktree, physical+"/") || strings.HasPrefix(worktree, given+"/") {
					t.Errorf("git worktree list names %s, the push's own worktree, after the push, want its registration gone", worktree)
				}
			}
			if after, err := files(); err != nil || !maps.EqualFunc(after, held, bytes.Equal) {
				t.Errorf("the concurrent worktree's directory %s holds %q (%v) after the push, want the files %q it held before, unchanged", concurrent, slices.Sorted(maps.Keys(after)), err, slices.Sorted(maps.Keys(held)))
			}
			if after := registration(concurrent); after != registered {
				t.Errorf("the concurrent worktree's registration is %q after the push, want %q as before it", after, registered)
			}
			if after := registration(halfRemoved); after != halfRemovedRegistered {
				t.Errorf("another run's half-removed worktree %s has registration %q after the push, want %q as before it", halfRemoved, after, halfRemovedRegistered)
			}
			if left := leftOf(t, res.dir, res.ended); len(left) > 0 {
				t.Errorf("processes the push started are still there after its cleanup:\n%s", strings.Join(left, "\n"))
			}
			if res.started.IsZero() {
				t.Fatal("the push's output holds no first line of the step, `prepush: started at <epoch seconds>, bound 240 s`")
			}
			hook, err := os.Stat(status)
			if err != nil {
				t.Fatalf("the hook wrote no exit status: %v", err)
			}
			// The hook writes its status just before exiting, before git's transfer. The first
			// line floors the start to whole seconds, which can hide up to one more second.
			if took := hook.ModTime().Sub(res.started); took > 241*time.Second {
				t.Errorf("the step ended %s after its first line, want within 240 s plus one floored second:\n%s", took, res.out)
			}
		})
	}
	for _, tc := range []struct{ suffix, cleanup string }{
		{},
		{" with a 60-second rm", "slow rm"},
		{" with no cleanup second left", "no second left"},
	} {
		t.Run("with a half-removed worktree beside a concurrent worktree"+tc.suffix, func(t *testing.T) {
			halfRemovedCase(t, tc.cleanup)
		})
	}
}

// workLivesAtBound observes the same work process, not a pid reused after its exit, alive once
// its first-SIGTERM record appears. The enclosing case also requires the real timeout's native
// SIGKILL status: merely catching the work between touching the record and an early exit is not
// enough. timeout waits on that work and sends its kill only if the work has not ended.
func workLivesAtBound(t *testing.T, run *prepushRunning) {
	if !run.waitFor(func() bool { return len(standInRunsSoFar(run.standIn)) > 0 }) {
		t.Error("the stand-in never ran, so the case observed no work before the bound")
		return
	}
	shell, err := workShell(run.dir)
	if err != nil {
		t.Error(err)
		return
	}
	if shell == 0 {
		t.Error("no work's shell of the step was running when its stand-in started")
		return
	}
	proc := filepath.Join("/proc", strconv.Itoa(shell))
	stat := func() ([]string, error) {
		read, err := os.ReadFile(filepath.Join(proc, "stat"))
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(string(read[bytes.LastIndexByte(read, ')')+1:]))
		if len(fields) < 20 {
			return nil, fmt.Errorf("work %d has no start time in its stat: %s", shell, read)
		}
		return fields, nil
	}
	before, err := stat()
	if err != nil {
		t.Error(err)
		return
	}
	environ, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		t.Error(err)
		return
	}
	dir, ok := prepushLookup(strings.Split(string(environ), "\x00"), "PREPUSH_DIR")
	if !ok || dir == "" {
		t.Errorf("work %d names no PREPUSH_DIR", shell)
		return
	}
	if !run.waitFor(func() bool {
		_, err := os.Stat(filepath.Join(dir, "bound"))
		return err == nil
	}) {
		t.Errorf("work %d recorded no first SIGTERM before the push ended", shell)
		return
	}
	after, err := stat()
	// Start time is stat's field 22, the twentieth field after the command name.
	if err != nil || after[19] != before[19] || after[0] == "Z" || after[0] == "X" {
		t.Errorf("work %d (start time %s) is not alive after its first-SIGTERM record: stat %v (%v)", shell, before[19], after, err)
	}
}

// workShell is the pid of the step's work, the script run again under timeout in a session of its
// own (prepush-check's `setsid -w timeout -k 10 215 "$0" "$@"`), among the processes of the push
// whose directory is dir: the script's process whose environment holds PREPUSH_DIR, which the outer
// part exports after its own start, and whose parent is timeout, where the parent of each of the
// work's subshells is the work. 0 for none; the error is why the process table could not be read.
func workShell(dir string) (int, error) {
	processes, err := processesOf(dir)
	if err != nil {
		return 0, err
	}
	for _, process := range processes {
		if !slices.ContainsFunc(process.argv, func(arg string) bool { return strings.HasSuffix(arg, "/prepush-check") }) {
			continue
		}
		if !bytes.HasPrefix(process.environ, []byte("PREPUSH_DIR=")) && !bytes.Contains(process.environ, []byte("\x00PREPUSH_DIR=")) {
			continue
		}
		if parent, err := os.ReadFile(filepath.Join("/proc", process.stat[1], "comm")); err == nil && strings.TrimSpace(string(parent)) == "timeout" {
			return process.pid, nil
		}
	}
	return 0, nil
}

// A commit whose stand-in check fails is refused when this process sends SIGSTOP to the work's
// shell as soon as the step's FAIL line for that commit appears: the step prints FAIL only once it
// has recorded it, so however the stopped work then ends, the push is refused for it. A second
// ref, at a commit that holds STALL, keeps the work's shell in its loop after the FAIL line, so the
// stop reaches it running, where a lone commit's work exits moments after that line; that commit
// gets no verdict. The stopped work may wait for timeout's kill, or timeout may end by a SIGHUP
// within seconds of the stop (status 129, which the step reports as a work that ended before its
// verdicts), so the case holds the refusal and not which end came.
func TestPushStepKeepsAFailItPrinted(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
		r.branch(t, repo, "printed-1", fail)
		r.branch(t, repo, "printed-2", stall)
		before := r.refs(t, g.path)
		p := g.pushing(client.push("printed-1", "printed-2"))
		var stopped atomic.Bool
		p.during = func(t *testing.T, run *prepushRunning) {
			if !run.waitFor(func() bool { return strings.Contains(run.printed(), "prepush "+fail+": FAIL") }) {
				t.Errorf("the push printed no FAIL line for %s", fail)
				return
			}
			shell, err := workShell(run.dir)
			if err != nil {
				t.Error(err)
				return
			}
			if shell == 0 {
				t.Errorf("no work's shell of the step was running when its FAIL line appeared")
				return
			}
			if err := syscall.Kill(shell, syscall.SIGSTOP); err != nil {
				t.Errorf("send SIGSTOP to the work's shell %d: %v", shell, err)
				return
			}
			stopped.Store(true)
		}
		res := r.push(t, repo, p)
		if !stopped.Load() {
			t.Errorf("the case stopped no work's shell")
		}
		r.refusedFor(t, res, g.path, before, fail)
		for _, verdict := range []string{"pass", "FAIL"} {
			if strings.Contains(res.out, "prepush "+stall+": "+verdict) {
				t.Errorf("the commit after the stop got the verdict %s, from a work that was stopped before it", verdict)
			}
		}
	})
}

// The bound with two refs at two commits, the first holding STALL: the bound stops the first, the
// second is not run, each with its line, and the push goes on, both refs reaching G within 250 s
// after the leak check ends.
func TestPushStepPrintsEachCommitTheBoundLeftUnrun(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r, g, repo := newGitHubRig(t, kit)
		stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
		next := r.commit(t, repo, r.tree(map[string]string{"next": "x\n"}), "a clean commit after it", r.main[2])
		r.branch(t, repo, "unrun-1", stall)
		r.branch(t, repo, "unrun-2", next)
		res := r.push(t, repo, g.pushing(client.push("unrun-1", "unrun-2")))
		r.landed(t, res, g.path, "unrun-1", stall, "unrun-2", next)
		saysLine(t, res, prepushBoundLine(stall))
		saysLine(t, res, prepushUnrunLine(next))
		endedWithin(t, res, 250*time.Second)
	})
}

// A signal to the outer part: SIGINT, SIGTERM and SIGHUP, one case each, sent to the process group
// of a push started in a session of its own, as a terminal's signal reaches its foreground group,
// git and the hook among it, once the stand-in runs under STALL. The step kills the work's session
// and cleans up as at the bound, the hook exits 128 plus the signal (gitKit's hook writes its
// status), git refuses the push, no ref of Q moves, and no process and no worktree of the push is
// left.
func TestPushStepLeavesNoProcessWhenStopped(t *testing.T) {
	t.Parallel()
	kit := gitKit(t)
	for _, sig := range []struct {
		name   string
		signal syscall.Signal
	}{{"SIGINT", syscall.SIGINT}, {"SIGTERM", syscall.SIGTERM}, {"SIGHUP", syscall.SIGHUP}} {
		t.Run(sig.name, func(t *testing.T) {
			t.Parallel()
			eachClient(t, func(t *testing.T, client prepushClient) {
				r := newPrepushRig(t, kit)
				repo := r.repo(t, "repo", r.qURL, true)
				stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
				r.branch(t, repo, "stopped", stall)
				before := r.refs(t, r.q)
				status := filepath.Join(r.root, "hook-status")
				p := prepushPush{args: client.push("stopped"), env: []string{prepushHarnessHookStatus + "=" + status}, setsid: true}
				p.during = func(t *testing.T, run *prepushRunning) {
					if !run.waitFor(func() bool { return len(standInRunsSoFar(run.standIn)) > 0 }) {
						t.Errorf("the stand-in never ran, so the case sent no %s", sig.name)
						return
					}
					if err := syscall.Kill(-run.pid, sig.signal); err != nil {
						t.Errorf("send %s to the push's process group: %v", sig.name, err)
					}
				}
				res := r.push(t, repo, p)
				if res.code == 0 {
					t.Errorf("the push exited 0, want git to refuse it")
				}
				read, err := os.ReadFile(status)
				if err != nil {
					t.Fatalf("the hook wrote no exit status: %v", err)
				}
				if got, want := strings.TrimSpace(string(read)), strconv.Itoa(128+int(sig.signal)); got != want {
					t.Errorf("the hook exited %s for %s, want %s, 128 plus the signal", got, sig.name, want)
				}
				if after := r.refs(t, r.q); after != before {
					t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a stopped push", before, after)
				}
			})
		})
	}
}

// standInRunsSoFar is each stand-in run log records so far, in the order the runs came.
func standInRunsSoFar(log string) []string {
	index, err := os.ReadFile(filepath.Join(log, "runs"))
	if err != nil {
		return nil
	}
	return strings.Fields(string(index))
}

// A push with no working tree: a push from a bare repository through the git wrapper, whose
// remote-tracking ref of Q's default branch is there, checks nothing, says so, runs no stand-in,
// and reaches Q though its commit holds FAIL. jj has no bare repository, so the case is git's
// alone.
func TestPushStepChecksNothingWithoutAWorkingTree(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	bare := filepath.Join(r.root, "bare.git")
	r.setup.Run(r.root, append([]string{kit.git}, fixturegit.InitBare(bare, "main")[1:]...)...)
	r.pinMaintenance(t, bare)
	r.git(t, bare, "remote", "add", "origin", r.qURL)
	r.git(t, bare, "fetch", "origin")
	r.git(t, bare, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	fail := r.commit(t, bare, r.tree(map[string]string{"FAIL": "x\n"}), "a commit pushed from a bare repository", r.main[2])
	r.git(t, bare, "update-ref", "refs/heads/bare", fail)
	res := r.push(t, bare, prepushPush{args: []string{"git", "push", "origin", "bare"}})
	r.landed(t, res, r.q, "bare", fail)
	saysLine(t, res, "prepush: no working tree, not checked")
	if len(res.runs) > 0 || res.sentinel {
		t.Errorf("the stand-in ran %d times for a push with no working tree, want none", len(res.runs))
	}
}

// An object that names no commit: a tag of a tree, pushed beside a clean branch, is skipped with
// its line, and the branch's commit is checked as any other. jj pushes no tag, so the case is
// git's alone.
func TestPushStepSkipsARefOfNoCommit(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	repo := r.repo(t, "repo", r.qURL, true)
	clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
	tree := r.commit(t, repo, r.tree(map[string]string{"a tree": "x\n"}), "a commit whose tree a tag names", r.main[2])
	tree = r.git(t, repo, "rev-parse", tree+"^{tree}")
	r.git(t, repo, "update-ref", "refs/tags/a-tree", tree)
	r.branch(t, repo, "beside", clean)
	res := r.push(t, repo, prepushPush{args: []string{"git", "push", "origin", "refs/tags/a-tree", "beside"}})
	r.landed(t, res, r.q, "beside", clean)
	if got := r.git(t, r.q, "rev-parse", "refs/tags/a-tree"); got != tree {
		t.Errorf("Q's tag a-tree names %s after the push, want the tree %s", got, tree)
	}
	verdicts(t, res, "prepush "+tree+": names no commit, not checked", "prepush "+clean+": pass")
	r.checkRuns(t, repo, res, clean)
}

// prepushVerdict is a line of the step about one object or commit, `prepush <object>: …`, as git
// prints it or as jj passes on a line its git printed.
var prepushVerdict = regexp.MustCompile(`(?m)^(?:git: )?(prepush [^ :]+: .*?)[ \t]*$`)

// verdicts fails the test unless the step's lines about objects and commits in the push's output
// are lines, in order, and no more.
func verdicts(t *testing.T, res prepushResult, lines ...string) {
	t.Helper()
	var got []string
	for _, match := range prepushVerdict.FindAllStringSubmatch(res.out, -1) {
		got = append(got, match[1])
	}
	if !slices.Equal(got, lines) {
		t.Errorf("the step's lines about the push's objects are %q, want %q", got, lines)
	}
}

// An annotated tag, and a second ref at a commit already kept: an annotated tag and a branch at
// one commit run the stand-in once, which logs the commit the tag peels to as its worktree's, and
// an annotated tag at a commit that holds FAIL is refused. jj pushes no tag, so the case is git's
// alone.
func TestPushStepPeelsATagToItsCommit(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	repo := r.repo(t, "repo", r.qURL, true)
	t.Run("an annotated tag and a branch at one commit", func(t *testing.T) {
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "peeled", clean)
		r.git(t, repo, "tag", "-a", "-m", "a tag of the clean commit", "v-clean", clean)
		tag := r.git(t, repo, "rev-parse", "refs/tags/v-clean")
		res := r.push(t, repo, prepushPush{args: []string{"git", "push", "origin", "peeled", "refs/tags/v-clean"}})
		r.landed(t, res, r.q, "peeled", clean)
		if got := r.git(t, r.q, "rev-parse", "refs/tags/v-clean"); got != tag {
			t.Errorf("Q's tag v-clean names %s after the push, want the tag object %s", got, tag)
		}
		verdicts(t, res, "prepush "+clean+": pass")
		r.checkRuns(t, repo, res, clean)
	})
	t.Run("an annotated tag at a commit that holds FAIL", func(t *testing.T) {
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.git(t, repo, "tag", "-a", "-m", "a tag of the failing commit", "v-fail", fail)
		before := r.refs(t, r.q)
		res := r.push(t, repo, prepushPush{args: []string{"git", "push", "origin", "refs/tags/v-fail"}})
		r.refusedFail(t, res, before, fail)
		r.checkRuns(t, repo, res, fail)
	})
}

// A commit with no merge base: a commit with no common history with the ref, whose default-branch
// ref is there, is no commit with no ref. Its checks still run, with the no-base fact:
// bazel/prepush.sh names why there is no base, and the required-target runner exports an empty
// CI_BASE_SHA beside the lint-inputs carrier's comparison.kind=none (checkRuns holds both to the
// merge base the test computes, none). The run is incomplete, so a clean commit's push goes on,
// and a FAIL in such a commit still refuses the push.
func TestPushStepChecksACommitWithNoMergeBaseWithNoBase(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		noBase := func(t *testing.T, res prepushResult) {
			t.Helper()
			if !strings.Contains(res.out, "prepush: no B: ") {
				t.Errorf("the push's output holds no line of bazel/prepush.sh's `prepush: no B: <why>`, which says why there is no base")
			}
			for _, run := range res.runs {
				if base, set := run.env["CI_BASE_SHA"]; !set || base != "" {
					t.Errorf("the run of a commit with no merge base had CI_BASE_SHA=%q (set %t), want it set and empty", base, set)
				}
			}
		}
		t.Run("a clean commit", func(t *testing.T) {
			root := r.commit(t, repo, r.tree(map[string]string{"unrelated": "x\n"}), "a commit with no common history")
			r.branch(t, repo, "no-base", root)
			res := r.push(t, repo, prepushPush{args: client.push("no-base")})
			r.landed(t, res, r.q, "no-base", root)
			saysLine(t, res, "prepush "+root+": incomplete")
			r.checkRuns(t, repo, res, root)
			noBase(t, res)
		})
		t.Run("a commit that holds FAIL", func(t *testing.T) {
			root := r.commit(t, repo, r.tree(map[string]string{"unrelated": "x\n", "FAIL": "x\n"}), "a failing commit with no common history")
			r.branch(t, repo, "no-base-fail", root)
			before := r.refs(t, r.q)
			res := r.push(t, repo, prepushPush{args: client.push("no-base-fail")})
			r.refusedFail(t, res, before, root)
			r.checkRuns(t, repo, res, root)
			noBase(t, res)
		})
	})
}

// A mktemp that fails: with a stand-in mktemp first on the PATH that exits 1, the script's own
// `mktemp -d` fails while the decision's temporary file, which it makes itself, is still made, and
// the step prints exactly its line, exits 0 and runs no stand-in, and the push reaches Q. A script
// without that line's handler prints instead the line of a work that ended before its verdicts,
// with status 2, the line TestPushStepGoesOnWhenTheWorkEndsBeforeItsVerdicts holds with status 3,
// so the case holds its own line.
func TestPushStepGoesOnWhenItCannotMakeItsDirectory(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		standIn := filepath.Join(r.root, "stand-in")
		if err := os.Mkdir(standIn, 0o700); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(standIn, "mktemp"), []byte("#!/bin/sh\n"+
			"# A mktemp that makes nothing, first on the push's PATH.\n"+
			"echo 'mktemp: the harness makes no file here' >&2\n"+
			"exit 1\n"))
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "no-directory", fail)
		res := r.push(t, repo, prepushPush{args: client.push("no-directory"), path: []string{standIn}})
		r.landed(t, res, r.q, "no-directory", fail)
		saysLine(t, res, "prepush: no directory of its own could be made, not checked")
		if len(res.runs) > 0 || res.sentinel {
			t.Errorf("the stand-in ran %d times with no directory of the step's own, want none", len(res.runs))
		}
	})
}

// systemWithout is a directory of links to every program of /usr/bin and /bin but those named,
// for a PATH that holds the system's programs less those.
func (r *prepushRig) systemWithout(t *testing.T, names ...string) string {
	t.Helper()
	dir := filepath.Join(r.root, "system-without-"+strings.Join(names, "-"))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, system := range []string{"/usr/bin", "/bin"} {
		entries, err := os.ReadDir(system)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || slices.Contains(names, entry.Name()) {
				continue
			}
			if err := os.Symlink(filepath.Join(system, entry.Name()), filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrExist) {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// Status 127: on a PATH with no setsid the work cannot start, and the step prints exactly the line
// of a work that ended before its verdicts with status 127, exits 0 and runs no stand-in, and the
// push reaches Q.
func TestPushStepGoesOnWithNoSetsid(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		system := r.systemWithout(t, "setsid")
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "no-setsid", fail)
		res := r.push(t, repo, prepushPush{args: client.push("no-setsid"), system: system})
		r.landed(t, res, r.q, "no-setsid", fail)
		saysLine(t, res, "prepush: the check ended with status 127 before its verdicts, not checked")
		if len(res.runs) > 0 || res.sentinel {
			t.Errorf("the stand-in ran %d times with no setsid, want none", len(res.runs))
		}
	})
}

// prepushTimeoutStandIn is the timeout of TestPushStepGoesOnWhenTheWorkEndsBeforeItsVerdicts, first
// on the push's PATH: for the work's command line (`-k 10 215 <script> …`) it runs the work, on
// the standard input it was given, and exits 3 once the work has written the file of PREPUSH_DIR
// that PREPUSH_HARNESS_TIMEOUT_AFTER names, or once the work has ended; every other command line,
// the cleanup's among them, goes to real, the real timeout.
func prepushTimeoutStandIn(real string) string {
	return "#!/bin/sh\n" +
		"[ \"$1 $2 $3\" = '-k 10 215' ] || exec " + shellprefix.Literal(real) + " \"$@\"\n" +
		"shift 3\n" +
		"exec 3<&0\n" +
		"\"$@\" <&3 3<&- &\n" +
		"work=$!\n" +
		"while kill -0 \"$work\" 2>/dev/null && [ ! -s \"$PREPUSH_DIR/$" + prepushHarnessTimeoutAfter + "\" ]; do\n" +
		"  sleep 0.1\n" +
		"done\n" +
		"exit 3\n"
}

// A work that ends before its verdicts with another status than 0, 124 or 137: a stand-in timeout
// (prepushTimeoutStandIn) ends with status 3 once the work has started its commit's run, and the
// step prints exactly the line with that status, gives no verdict, exits 0, and the push reaches Q
// with no process left; and once the work has recorded the FAIL of the first of two commits, where
// that FAIL still refuses the push. The first ends the work in the run, not as it peels the pushed
// objects: a git the session's kill stopped there reads as an object that names no commit, a line
// of its own.
func TestPushStepGoesOnWhenTheWorkEndsBeforeItsVerdicts(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	real, err := exec.LookPath("timeout")
	if err != nil {
		t.Fatal(err)
	}
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		standIn := filepath.Join(r.root, "stand-in")
		if err := os.Mkdir(standIn, 0o700); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(standIn, "timeout"), []byte(prepushTimeoutStandIn(real)))
		repo := r.repo(t, "repo", r.qURL, true)
		line := "prepush: the check ended with status 3 before its verdicts, not checked"
		t.Run("once the work started", func(t *testing.T) {
			stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n", "FAIL": "x\n"}), "a commit that stalls", r.main[2])
			r.branch(t, repo, "ended", stall)
			res := r.push(t, repo, prepushPush{args: client.push("ended"), path: []string{standIn}, env: []string{prepushHarnessTimeoutAfter + "=started"}})
			r.landed(t, res, r.q, "ended", stall)
			saysLine(t, res, line)
			if strings.Contains(res.out, "prepush "+stall+": ") {
				t.Errorf("the step gave the commit a verdict, after its work ended before its verdicts")
			}
		})
		t.Run("once the work recorded a FAIL", func(t *testing.T) {
			fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
			stall := r.commit(t, repo, r.tree(map[string]string{"STALL": "x\n"}), "a commit that stalls", r.main[2])
			r.branch(t, repo, "failed-1", fail)
			r.branch(t, repo, "failed-2", stall)
			before := r.refs(t, r.q)
			res := r.push(t, repo, prepushPush{args: client.push("failed-1", "failed-2"), path: []string{standIn}, env: []string{prepushHarnessTimeoutAfter + "=failed"}})
			r.refusedFor(t, res, r.q, before, fail)
			saysLine(t, res, line)
		})
	})
}
