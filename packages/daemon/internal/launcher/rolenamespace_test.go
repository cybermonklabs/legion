package launcher

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testtmp"
)

const (
	roleInitEnv               = "LEGION_ROLE_INIT_TEST_INIT"
	roleProbeEnv              = "LEGION_ROLE_INIT_TEST_PROBE"
	roleDrainBoundEnv         = "LEGION_ROLE_INIT_TEST_DRAIN_BOUND"
	roleInitOwnTemporariesEnv = "LEGION_ROLE_INIT_TEST_OWN_TEMPORARIES"
	roleInitSetsEnv           = "LEGION_ROLE_INIT_TEST_SETS"
	roleInitLeftoversEnv      = "LEGION_ROLE_INIT_TEST_LEFTOVERS"
	roleInitVirtualEnv        = "LEGION_ROLE_INIT_TEST_VIRTUAL"
)

type roleInitVirtualPaths struct {
	Root     string `json:"root"`
	Unmasked bool   `json:"unmasked"`
}

var coverRoleInitTemporaries func(RoleCover) error

var readRoleLeftovers func(microVM bool) string

func requireRoleNamespaces(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("a role's namespaces need Linux")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	roleNamespaces.once.Do(func() { roleNamespaces.refusal = probeRoleNamespaces(context.Background(), t, self, dir) })
	if roleNamespaces.refusal != "" {
		if os.Getenv("LEGION_TEST_REQUIRE_ROLE_NAMESPACES") == "1" {
			t.Fatal(roleNamespaces.refusal)
		}
		skipOutsideCI(t, "%s", roleNamespaces.refusal)
	}
}

var roleNamespaces struct {
	once    sync.Once
	refusal string
}

func probeRoleNamespaces(ctx context.Context, t *testing.T, self, dir string) string {
	attr, err := roleNamespaceAttr(false)
	var output []byte
	if err == nil {
		probe := exec.CommandContext(ctx, self, reentry(t, "TestRoleNamespaceProbeHelper")...)
		probe.WaitDelay = procgroup.WaitDelayNow()
		probe.Env = append(os.Environ(), roleProbeEnv+"="+dir)
		probe.SysProcAttr = attr
		output, err = probe.CombinedOutput()
	}
	if err == nil {
		return ""
	}
	return fmt.Sprintf("a role's namespaces: %v: %s", err, output)
}

func skipOutsideCI(t *testing.T, format string, args ...any) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf(format, args...)
	}
	t.Skipf(format, args...)
}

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

// useRoleLayout points the launcher's own cover at a test's layout. The pods' home layers
// directory is role-homes beside temp, which a cover built by the launcher keys by its pod UID;
// a test that gives the launcher no pod UID, as Run's validation would refuse, is given one.
func useRoleLayout(t *testing.T, home, homeMounts, fixed, temp string) {
	t.Helper()
	homeLayers := filepath.Join(filepath.Dir(temp), "role-homes")
	for _, dir := range []string{temp, homeLayers} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	launch := roleInitByTestBinary(t)
	withLauncher(t, func(cfg *Config) {
		cfg.roleHome, cfg.roleHomeMounts, cfg.roleFixedRoot, cfg.roleTempDir, cfg.roleInitLaunch = home, homeMounts, fixed, temp, launch
		cfg.roleHomeLayers = homeLayers
		if cfg.PodUID == "" {
			cfg.PodUID = "test-pod"
		}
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

func layOutRoles(rolesDir, fixed string, tokens map[string]string) error {
	for role, token := range tokens {
		for _, name := range []string{RoleLauncherDir, RoleGHDir, RolePrivateDir, RoleStateDir} {
			if err := os.MkdirAll(filepath.Join(rolesDir, role, name), 0o755); err != nil {
				return err
			}
		}
		if err := os.MkdirAll(brokerKeysForSlot(rolesDir, role), 0o755); err != nil {
			return err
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
		if os.Getenv(roleInitLeftoversEnv) != "" && readRoleLeftovers != nil {
			fmt.Println(readRoleLeftovers(cfg.MicroVM))
		}
		fmt.Fprintln(os.Stderr, "role-init:", err)
		if errors.Is(err, ErrRoleLeft) {
			os.Exit(RoleLeftExit)
		}
		os.Exit(RoleInitSetupFailedExit)
	}
	exitHelper(t)
}
