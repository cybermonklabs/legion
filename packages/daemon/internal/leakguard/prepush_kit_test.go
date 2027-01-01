package leakguard_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
	"github.com/cybermonklabs/legion/packages/envoy/testgo"
)

const (
	prepushStandInLog          = "PREPUSH_STANDIN_LOG"
	prepushStandInWrappers     = "PREPUSH_STANDIN_WRAPPERS"
	prepushStandInLocal        = "PREPUSH_STANDIN_LOCAL"
	prepushStandInClient       = "PREPUSH_STANDIN_CLIENT"
	prepushCheckLog            = "PREPUSH_HARNESS_CHECK_LOG"
	prepushPushMark            = "PREPUSH_PUSH_MARK"
	prepushHarnessGit          = "PREPUSH_HARNESS_GIT"
	prepushHarnessGitLog       = "PREPUSH_HARNESS_GIT_LOG"
	prepushHarnessHookStatus   = "PREPUSH_HARNESS_HOOK_STATUS"
	prepushHarnessTimeoutAfter = "PREPUSH_HARNESS_TIMEOUT_AFTER"
	prepushTrustPath           = "PREPUSH_HARNESS_TRUST_PATH"
)

var prepushGitContext = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_CONFIG_PARAMETERS",
}

var prepushAdded = []string{
	"GIT_EXEC_PATH",
	"LC_MESSAGES",
	"WRAPPED_JJ_AT",
	"PREPUSH_SCRATCH_PARENT", "PREPUSH_FAILURE_MARKER",
	"PREPUSH_STANDIN_COMMIT", "PREPUSH_STANDIN_REF", "PREPUSH_STANDIN_BASE",
	"PWD", "OLDPWD", "SHLVL", "_",
}

const prepushCheckRefuses = "PREPUSH_CHECK_REFUSES"

const prepushCheck = "cat >>\"$" + prepushCheckLog + "\"\n" +
	"if [ -n \"${" + prepushCheckRefuses + ":-}\" ]; then echo 'LEAK CHECK: refusing: one of ours'; exit 3; fi\n"

var prepushZero = strings.Repeat("0", 40)

type prepushKit struct {
	dir, legion, hooks, list, bin, git, jj string
	bound                                  prepushBound

	mu     sync.Mutex
	listed map[string]int
}

type prepushBound struct{ bound, work, grace, each, kill int }

var prepushProductionBound = prepushBound{bound: 240, work: 215, grace: 10, each: 3, kill: 1}

var prepushScaledBound = prepushBound{bound: 28, work: 10, grace: 3, each: 3, kill: 1}

func (b prepushBound) line() string {
	return fmt.Sprintf("bound=%d work=%d grace=%d each=%d kill=%d", b.bound, b.work, b.grace, b.each, b.kill)
}

func (b prepushBound) deadline() int {
	return b.bound - b.kill - 1
}

type kitOnce struct {
	once sync.Once
	kit  *prepushKit
}

var sharedKits struct{ step, bound, stepless, git, gitProduction kitOnce }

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

const prepushTrustPrefix = "if [ -n \"${" + prepushTrustPath + ":-}\" ]; then\n" +
	"  PATH=\"$" + prepushTrustPath + ":$PATH\"\n" +
	"fi\n"

func harnessKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.step.get(t, "", func(*testing.T, string) kitBuild { return kitBuild{prefix: prepushTrustPrefix} })
}

func boundKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.bound.get(t, "scaled", func(*testing.T, string) kitBuild {
		return kitBuild{prefix: prepushTrustPrefix, bound: prepushScaledBound}
	})
}

const prepushNoList = "/nonexistent/legion-prepush-harness-no-list"

func steplessKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.stepless.get(t, "stepless", func(*testing.T, string) kitBuild {
		return kitBuild{prefix: prepushTrustPrefix, list: prepushNoList}
	})
}

func gitKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.git.get(t, "git-stand-in", gitKitBuild(prepushScaledBound))
}

func gitProductionKit(t *testing.T) *prepushKit {
	t.Helper()
	return sharedKits.gitProduction.get(t, "git-stand-in-production", gitKitBuild(prepushProductionBound))
}

func gitKitBuild(bound prepushBound) func(t *testing.T, dir string) kitBuild {
	return func(t *testing.T, dir string) kitBuild {
		bin := standInBin(t, filepath.Join(dir, "stand-in"), map[string]func(string) string{"git": gitStandIn})
		legion := shellprefix.Literal(filepath.Join(dir, leakguardtest.PrepushFixtureName))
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

type kitBuild struct {
	deadline, span, prefix, list string
	bound                        prepushBound
}

func buildKit(t *testing.T, dir string, b kitBuild) *prepushKit {
	t.Helper()
	k := &prepushKit{
		dir: dir, legion: filepath.Join(dir, leakguardtest.PrepushFixtureName), hooks: filepath.Join(dir, "hooks"),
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
	config, err := json.Marshal(leakguardtest.PrepushFixture{TrustedList: list, Deadline: b.deadline, Span: b.span})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(k.legion+".json", config, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prepushFixture(t), k.legion); err != nil {
		t.Fatal(err)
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

var prepushExecutable struct {
	once sync.Once
	path string
	err  error
}

func prepushFixture(t *testing.T) string {
	t.Helper()
	prepushExecutable.once.Do(func() {
		if root := os.Getenv("TEST_SRCDIR"); root != "" {
			prepushExecutable.path, prepushExecutable.err = testbuild.Runfile(root, os.Getenv("LEGION_PREPUSH_FIXTURE"))
			return
		}
		prepushExecutable.path = filepath.Join(leakguard.PrepushHarnessDir, "legion")
		command := exec.CommandContext(t.Context(), "go", "build", "-tags", "legion_prepush_fixture",
			"-ldflags", leakguardtest.NoNetworkLinked, "-o", prepushExecutable.path, "github.com/cybermonklabs/legion/packages/daemon/cmd/legion")
		command.Dir = testcheckout.Dir(t)
		if _, err := testgo.Output(command); err != nil {
			prepushExecutable.err = fmt.Errorf("build the Legion fixture executable: %w", err)
		}
	})
	if prepushExecutable.err != nil {
		t.Fatal(prepushExecutable.err)
	}
	return prepushExecutable.path
}

const prepushJJForce = `force="--config=git.executable-path=\"$wrapper\""`

func writeExecutable(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := testexec.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
}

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

func (k *prepushKit) trust(t *testing.T, urls ...string) {
	t.Helper()
	k.setTrusted(t, true, urls...)
	t.Cleanup(func() { k.setTrusted(t, false, urls...) })
}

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

var prepushStandInFiles = map[string]string{
	"bazel/prepush.sh": "prepush.sh",
	"standin/checks":   "checks",
	"check.sh":         "check.sh",
}

func prepushFile(t *testing.T, path string) string {
	t.Helper()
	read, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(read)
}
