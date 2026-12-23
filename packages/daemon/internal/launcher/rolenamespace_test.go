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
	"sync"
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
// memory filesystems of its own before it runs (coverRoleInitTemporaries). roleInitSetsEnv,
// where a row sets it, is a NAME=VALUE that role-init sets in its own environment just before
// RoleInit, so every process RoleInit starts inherits it while role-init itself was never
// started with it: the marker of a main helper the role's setup starts as one of its tools
// (setupGitProbeEnv), which TestMain would otherwise run in role-init's place.
// roleInitLeftoversEnv, where a row sets it, has role-init print the role's processes it finds
// when RoleInit returns an error, before it exits (readRoleLeftovers). roleInitVirtualEnv, where a
// row sets it, is the virtual-mode pod's paths role-init reads (roleInitVirtualPaths), since a
// machine running the tests has no /vws.
const (
	roleInitEnv               = "LEGION_ROLE_INIT_TEST_INIT"
	roleProbeEnv              = "LEGION_ROLE_INIT_TEST_PROBE"
	roleDrainBoundEnv         = "LEGION_ROLE_INIT_TEST_DRAIN_BOUND"
	roleInitOwnTemporariesEnv = "LEGION_ROLE_INIT_TEST_OWN_TEMPORARIES"
	roleInitSetsEnv           = "LEGION_ROLE_INIT_TEST_SETS"
	roleInitLeftoversEnv      = "LEGION_ROLE_INIT_TEST_LEFTOVERS"
	roleInitVirtualEnv        = "LEGION_ROLE_INIT_TEST_VIRTUAL"
)

// roleInitVirtualPaths is roleInitVirtualEnv's value: where the virtual-mode pod's workspaces are
// mounted (virtualRoot). vwsd's admin directory comes in the cover (RoleCover.AdminDir).
type roleInitVirtualPaths struct {
	Root string `json:"root"`
	// Unmasked leaves the admin directory reachable, so a case can prove role-init refuses to
	// start the role when the mask is absent (TestRoleInitHelper, coverAdminDir).
	Unmasked bool `json:"unmasked"`
}

// coverRoleInitTemporaries is what role-init does first where roleInitOwnTemporariesEnv is set:
// ownTemporaries, under Linux (roleinit_temporaries_linux_test.go), the one system a role-init
// runs on.
var coverRoleInitTemporaries func(RoleCover) error

// readRoleLeftovers is the line role-init prints where roleInitLeftoversEnv is set and RoleInit
// returned an error, given whether role-init ran as a microVM pod's: roleLeftovers, under Linux
// (roleinit_review_test.go), the one system a role-init runs on.
var readRoleLeftovers func(microVM bool) string

// requireRoleNamespaces skips a test that cannot create the namespaces a role generation runs
// in, or cannot mount inside them. Unprivileged user namespaces are refused on a host whose
// AppArmor sysctl restricts them (Ubuntu 24.04's default), and the leg that must run these tests
// turns the restriction off (launcher_test carries the requires-userns tag, for which
// .github/scripts/ci-leg.sh prepare sets kernel.apparmor_restrict_unprivileged_userns=0 in a
// test-x86_64 leg of .github/workflows/ci.yaml), so a refusal under GITHUB_ACTIONS is a failure
// and never a skip, as namespace_test's rig has it.
func requireRoleNamespaces(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("a role's namespaces need Linux")
	}
	dir := t.TempDir()
	roleNamespaces.once.Do(func() { roleNamespaces.refusal = probeRoleNamespaces(t, dir) })
	if roleNamespaces.refusal != "" {
		skipOutsideCI(t, "%s", roleNamespaces.refusal)
	}
}

// Namespace support does not change during the test binary's run.
var roleNamespaces struct {
	once    sync.Once
	refusal string
}

func probeRoleNamespaces(t *testing.T, dir string) string {
	self, err := os.Executable()
	if err != nil {
		return fmt.Sprintf("a role's namespaces: the test binary: %v", err)
	}
	attr, err := roleNamespaceAttr(false)
	var output []byte
	if err == nil {
		probe := exec.Command(self, reentry(t, "TestRoleNamespaceProbeHelper")...)
		probe.Env = append(os.Environ(), roleProbeEnv+"="+dir)
		probe.SysProcAttr = attr
		output, err = probe.CombinedOutput()
	}
	if err == nil {
		return ""
	}
	return fmt.Sprintf("a role's namespaces: %v: %s", err, output)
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

// namespaceScratch stays outside the temporary mounts a role replaces. Under Bazel it uses the
// test's own scratch through the short mount set up by the Linux test stage. Outside Bazel, use
// TMPDIR where it fits and is outside /tmp, or HOME. socket is the longest relative socket path.
func namespaceScratch(t *testing.T, socket string) string {
	t.Helper()
	if root := os.Getenv(launcherScratchRoot); root != "" {
		return namespaceScratchUnder(t, root, socket)
	}
	var dir string
	if socket == "" {
		dir = t.TempDir()
	} else {
		dir = testtmp.Dir(t, socket)
	}
	if !strings.HasPrefix(dir, "/tmp/") {
		return dir
	}
	home := os.Getenv("HOME")
	if home == "" {
		skipOutsideCI(t, "no directory outside /tmp for the role's layout: TMPDIR is under /tmp and HOME is unset")
	}
	return namespaceScratchUnder(t, home, socket)
}

const launcherScratchRoot = "LAUNCHER_TEST_SCRATCH_ROOT"

func namespaceScratchUnder(t *testing.T, root, socket string) string {
	t.Helper()
	prefix := "legion-launcher-"
	if socket != "" {
		prefix = "lg"
	}
	dir, err := os.MkdirTemp(root, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if path := filepath.Join(dir, socket); socket != "" && len(path) > testtmp.MaxSocketPath {
		skipOutsideCI(t, "the socket path %s is longer than a unix socket path holds", path)
	}
	return dir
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
	launch := roleInitByTestBinary(t)
	withLauncher(t, func(cfg *Config) {
		cfg.roleHome, cfg.roleHomeMounts, cfg.roleFixedRoot, cfg.roleInitLaunch = home, homeMounts, fixed, launch
	})
}

func roleInitByTestBinary(t *testing.T) roleInitLauncher {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return roleInitHelperLaunch(t, self, roleInitOwnTemporariesEnv+"=1")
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
// deadline (reentry), and exits without the race runtime's sleep, as `legion launcher role-init`
// does (childRaceOptions), so a stop a test times carries no second of it.
func roleInitHelperLaunch(t *testing.T, self string, extra ...string) func(RoleInitConfig) ([]string, []string, error) {
	return func(cfg RoleInitConfig) ([]string, []string, error) {
		body, err := json.Marshal(cfg)
		if err != nil {
			return nil, nil, err
		}
		env := append([]string{roleInitEnv + "=" + string(body)}, extra...)
		return append([]string{self}, reentry(t, "TestRoleInitHelper")...), env, nil
	}
}

// TestRoleInitHelper is role-init itself, as `legion launcher role-init` runs it: the launcher or
// the stage clones it into a role's new namespaces, and it reads the flags it would have been
// given on the command line from its environment.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestRoleInitHelper(t *testing.T) {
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
	if spelled := os.Getenv(roleInitVirtualEnv); spelled != "" {
		var paths roleInitVirtualPaths
		if err := json.Unmarshal([]byte(spelled), &paths); err != nil {
			fmt.Fprintf(os.Stderr, "role-init: the virtual pod's paths %q: %v\n", spelled, err)
			os.Exit(2)
		}
		virtualRoot = paths.Root
		if paths.Unmasked {
			coverAdminDir = func(string) error { return nil }
		}
	}
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if os.Getenv(roleInitOwnTemporariesEnv) != "" && coverRoleInitTemporaries != nil {
		if err := coverRoleInitTemporaries(cfg.RoleCover); err != nil {
			fmt.Fprintln(os.Stderr, "role-init: the test's own temporary directories:", err)
			os.Exit(RoleInitSetupFailedExit)
		}
	}
	if pair := os.Getenv(roleInitSetsEnv); pair != "" {
		name, value, _ := strings.Cut(pair, "=")
		if err := os.Setenv(name, value); err != nil {
			fmt.Fprintf(os.Stderr, "role-init: set %s: %v\n", name, err)
			os.Exit(2)
		}
	}
	if err := RoleInit(stop, cfg); err != nil {
		// The role's processes as RoleInit left them, read before this process exits and so
		// before anything the launcher does once it has: printed on stdout, so the error stays
		// the last line of stderr, the line the daemon quotes for a failed generation.
		if os.Getenv(roleInitLeftoversEnv) != "" && readRoleLeftovers != nil {
			fmt.Println(readRoleLeftovers(cfg.MicroVM))
		}
		fmt.Fprintln(os.Stderr, "role-init:", err)
		os.Exit(RoleInitSetupFailedExit)
	}
	exitHelper(t)
}
