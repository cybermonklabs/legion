package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// The helpers every test of a role's namespaces shares: roleInitEnv carries role-init's flags to
// the test binary re-entered as role-init (TestRoleInitHelper), roleProbeEnv names the
// directory requireRoleNamespaces' probe mounts over (TestRoleNamespaceProbeHelper),
// roleDrainBoundEnv, where a row sets it, the bound of role-init's wait over the role's
// namespace in place of roleNamespaceDrain (roleDrainBound), and roleInitOwnTemporariesEnv,
// which useRoleLayout sets, has role-init cover the directories it carries mounts under with
// memory filesystems of its own before it runs (coverRoleInitTemporaries).
const (
	roleInitEnv               = "LEGION_ROLE_INIT_TEST_INIT"
	roleProbeEnv              = "LEGION_ROLE_INIT_TEST_PROBE"
	roleDrainBoundEnv         = "LEGION_ROLE_INIT_TEST_DRAIN_BOUND"
	roleInitOwnTemporariesEnv = "LEGION_ROLE_INIT_TEST_OWN_TEMPORARIES"
)

// coverRoleInitTemporaries is what role-init does first where roleInitOwnTemporariesEnv is set:
// ownTemporaries, under Linux (roleinit_temporaries_linux_test.go), the one system a role-init
// runs on.
var coverRoleInitTemporaries func(RoleCover) error

// requireRoleNamespaces skips a test that cannot create the namespaces a role generation runs
// in, or cannot mount inside them. Unprivileged user namespaces are refused on a host whose
// AppArmor sysctl restricts them (Ubuntu 24.04's default), and the job that must run these
// tests turns the restriction off and proves it (the daemon-go job of
// .github/workflows/ci.yaml), so a refusal under GITHUB_ACTIONS is a failure and never a skip,
// as namespace_test's rig has it.
func requireRoleNamespaces(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("a role's namespaces need Linux")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	attr, err := roleNamespaceAttr(false)
	var output []byte
	if err == nil {
		probe := exec.Command(self, reentry(t, "TestRoleNamespaceProbeHelper")...)
		probe.Env = append(os.Environ(), roleProbeEnv+"="+t.TempDir())
		probe.SysProcAttr = attr
		output, err = probe.CombinedOutput()
	}
	if err == nil {
		return
	}
	skipOutsideCI(t, "a role's namespaces: %v: %s", err, output)
}

// skipOutsideCI skips a test this machine cannot run — a role-namespace test, a TestPGDisk test
// with no server for legion-testpg (newPGDiskRig), or a test of a process of another mount
// namespace with no unprivileged user namespaces for its holder's `unshare -Urm`
// (requireUserNamespaces) — and fails it under GITHUB_ACTIONS: the job that must run these
// tests is set up to run them, so anything that would make it skip is a broken runner, never a
// green job with the proof gone from it.
func skipOutsideCI(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

// layoutBaseEnv names the directory a role's layout goes under when the test's temporary directory
// is under /tmp: one no role covers with its own (RoleCover.replaced), and short enough for the
// unix sockets a layout holds. The target's BUILD.bazel sets it to the path where .bazelrc's ci
// configuration has linux-sandbox mount an empty memory filesystem for each test
// (--sandbox_tmpfs_path), whose mount point .github/actions/setup-bazel makes on the runner.
const layoutBaseEnv = "LAUNCHER_TEST_LAYOUT_BASE"

// namespaceScratch is a directory for a test whose role mounts its own /tmp over the container's:
// a layout kept under /tmp would be hidden from role-init the moment it binds the role's own
// temporary directory there, so the scratch sits outside it. A non-empty socket is the path,
// relative to the directory, of a socket a generation binds or a role connects to under it. The
// directory then comes from testtmp.Dir, with room for that path. Where that directory is under
// /tmp, as under Bazel, the scratch is made under layoutBaseEnv's directory instead, with
// testtmp's two-byte prefix, and held to the length a unix socket path holds
// (testtmp.MaxSocketPath). Bazel requires that base, as does an explicit setting outside Bazel.
// Plain go test with no configured base uses HOME, or skips outside CI when HOME is unset.
func namespaceScratch(t *testing.T, socket string) string {
	t.Helper()
	dir, prefix := "", "legion-launcher-"
	if socket == "" {
		dir = t.TempDir()
	} else {
		dir, prefix = testtmp.Dir(t, socket), "lg"
	}
	if !strings.HasPrefix(dir, "/tmp/") {
		return dir
	}
	base, source := os.Getenv(layoutBaseEnv), layoutBaseEnv
	if base == "" {
		if os.Getenv("TEST_TMPDIR") != "" {
			t.Fatalf("a role's layout needs a directory outside /tmp, and %s names none (its target's BUILD.bazel sets it)", layoutBaseEnv)
		}
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			skipOutsideCI(t, "a role's layout needs HOME outside /tmp when %s is unset", layoutBaseEnv)
		}
		base, source = home, "HOME"
	}
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		t.Fatalf("a role's layout needs a directory outside /tmp, and %s=%s takes none: %v", source, base, err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if path := filepath.Join(dir, socket); socket != "" && len(path) > testtmp.MaxSocketPath {
		skipOutsideCI(t, "the socket path %s is longer than a unix socket path holds", path)
	}
	return dir
}

func TestNamespaceScratchKeepsThePlainGoFallback(t *testing.T) {
	// Each refusal runs in a copy so its Fatal or Skip is the observed result.
	const rowEnv = "LAUNCHER_TEST_SCRATCH_ROW"
	if row := os.Getenv(rowEnv); row != "" {
		t.Setenv("TMPDIR", "/tmp")
		t.Setenv("GOTMPDIR", "/tmp")
		t.Setenv("TEST_TMPDIR", "")
		t.Setenv(layoutBaseEnv, "")
		t.Setenv("HOME", "")
		t.Setenv("GITHUB_ACTIONS", "")
		root := t.TempDir()
		base := root
		switch row {
		case "base":
			t.Setenv(layoutBaseEnv, base)
			t.Setenv("TEST_TMPDIR", root)
		case "unwritable":
			base = filepath.Join(root, "not-a-directory")
			// A file refuses children even when the test runs as root.
			if err := os.WriteFile(base, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv(layoutBaseEnv, base)
			t.Setenv("HOME", root)
		case "bazel":
			t.Setenv("TEST_TMPDIR", root)
			t.Setenv("HOME", root)
		case "home":
			t.Setenv("HOME", root)
		case "nohome":
		default:
			t.Fatalf("unknown scratch row %q", row)
		}
		dir := namespaceScratch(t, "")
		if !strings.HasPrefix(dir, base+string(filepath.Separator)) {
			t.Fatalf("scratch %s is not under the selected base %s", dir, base)
		}
		t.Logf("scratch used %s", row)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		fail bool
		want string
	}{
		{"base", false, "scratch used base"},
		{"unwritable", true, layoutBaseEnv + "="},
		{"bazel", true, layoutBaseEnv + " names none"},
		{"home", false, "scratch used home"},
		{"nohome", false, "--- SKIP: TestNamespaceScratchKeepsThePlainGoFallback"},
	} {
		t.Run(row.name, func(t *testing.T) {
			child := exec.Command(self, append(reentry(t, "TestNamespaceScratchKeepsThePlainGoFallback"), "-test.v")...)
			child.Env = append(os.Environ(), rowEnv+"="+row.name)
			output, err := child.CombinedOutput()
			if (err != nil) != row.fail || !strings.Contains(string(output), row.want) {
				t.Fatalf("scratch row %s: error %v, output:\n%s\nwant failure %t and %q", row.name, err, output, row.fail, row.want)
			}
		})
	}
}

// useRoleLayout runs the package's role generations the way a test can: role-init is this test
// binary re-entered as TestRoleInitHelper, since the binary is not `legion`, and the home, the home
// mounts and the fixed root are the test's own directories, since a machine running the tests has
// neither the image's /home/legion nor its /var/run/legion mount points, and could not create them.
// The launcher under test runs in the test process, so its role-init's mount namespace is a copy
// of the machine's: role-init covers the temporary directories it carries mounts under with its
// own first (roleInitOwnTemporariesEnv), so a mount another process makes under the machine's
// /tmp never reaches a role of the test.
func useRoleLayout(t *testing.T, home, homeMounts, fixed string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	previousHome, previousMounts, previousFixed, previousLaunch := roleHome, roleHomeMounts, roleFixedRoot, roleInitLaunch
	roleHome, roleHomeMounts, roleFixedRoot = home, homeMounts, fixed
	roleInitLaunch = roleInitHelperLaunch(t, self, roleInitOwnTemporariesEnv+"=1")
	t.Cleanup(func() {
		roleHome, roleHomeMounts, roleFixedRoot, roleInitLaunch = previousHome, previousMounts, previousFixed, previousLaunch
	})
}

// layOutRoles lays out under rolesDir what an issue pod's one container holds of each role tokens
// names: its launcher directory, holding the role's token in LauncherTokenFile, and its gh,
// private, state and agent-secrets directories; and, where fixed is not "", the fixed root's mount
// points of the four directories a role is given its own of there. Every test that lays out an
// issue pod's roles builds them here.
func layOutRoles(rolesDir, fixed string, tokens map[string]string) error {
	for role, token := range tokens {
		for _, name := range []string{RoleLauncherDir, RoleGHDir, RolePrivateDir, RoleStateDir, RoleAgentSecretsDir} {
			if err := os.MkdirAll(filepath.Join(rolesDir, role, name), 0o755); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(rolesDir, role, RoleLauncherDir, LauncherTokenFile), []byte(token), 0o400); err != nil {
			return err
		}
	}
	if fixed == "" {
		return nil
	}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir, RoleAgentSecretsDir} {
		if err := os.MkdirAll(filepath.Join(fixed, name), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// roleInitHelperLaunch is roleInitLaunch for a test binary: it re-enters self as role-init, with
// the flags the launcher would pass on the command line carried in roleInitEnv, and extra in its
// environment besides. Each role-init it starts is a child of t, which ends before t's own
// deadline (reentry).
//
// A binary built with -race sleeps atexit_sleep_ms (1 s by default) before it exits, so a role-init
// re-entered from a race build would end its namespace a second after its shim, which `legion
// launcher role-init` never does, and every stop a test times would carry that second. The helper
// turns the sleep off, keeping whatever else GORACE asks for.
func roleInitHelperLaunch(t *testing.T, self string, extra ...string) func(RoleInitConfig) ([]string, []string, error) {
	return func(cfg RoleInitConfig) ([]string, []string, error) {
		body, err := json.Marshal(cfg)
		if err != nil {
			return nil, nil, err
		}
		gorace := strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
		env := append([]string{roleInitEnv + "=" + string(body), "GORACE=" + gorace}, extra...)
		return append([]string{self}, reentry(t, "TestRoleInitHelper")...), env, nil
	}
}

// TestRoleInitHelper is role-init itself, as `legion launcher role-init` runs it: the launcher or
// the stage clones it into a role's new namespaces, and it reads the flags it would have been
// given on the command line from its environment.
func TestRoleInitHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
	encoded := os.Getenv(roleInitEnv)
	if encoded == "" {
		return
	}
	var cfg RoleInitConfig
	if err := json.Unmarshal([]byte(encoded), &cfg); err != nil {
		fmt.Fprintln(os.Stderr, "role-init:", err)
		os.Exit(2)
	}
	cfg.Stdout, cfg.Stderr = os.Stdout, os.Stderr
	if spelled := os.Getenv(roleDrainBoundEnv); spelled != "" {
		bound, err := time.ParseDuration(spelled)
		if err != nil || bound <= 0 {
			fmt.Fprintf(os.Stderr, "role-init: the drain bound %q: %v\n", spelled, err)
			os.Exit(2)
		}
		roleDrainBound = bound
	}
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if os.Getenv(roleInitOwnTemporariesEnv) != "" && coverRoleInitTemporaries != nil {
		if err := coverRoleInitTemporaries(cfg.RoleCover); err != nil {
			fmt.Fprintln(os.Stderr, "role-init: the test's own temporary directories:", err)
			os.Exit(RoleInitSetupFailedExit)
		}
	}
	if err := RoleInit(stop, cfg); err != nil {
		fmt.Fprintln(os.Stderr, "role-init:", err)
		os.Exit(RoleInitSetupFailedExit)
	}
	exitHelper(t)
}
