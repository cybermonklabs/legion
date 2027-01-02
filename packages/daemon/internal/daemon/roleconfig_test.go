package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/omplaunch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
)

func TestTheTmuxBootGateRefusesARoleOverlayOhMyPiCannotParse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	omp := filepath.Join(dir, "omp")
	script := "#!/bin/sh\nIFS=:\nfor f in $PI_CONFIG_FILES; do case \"$f\" in *malformed*)\n" +
		"  echo \"error: Failed to parse config overlay $f: SyntaxError\" >&2; exit 1;; esac; done\n" +
		"echo '{\"value\": false}'\n"
	if err := execfile.Write(omp, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	operator, good, malformed := filepath.Join(dir, "operator.yml"), filepath.Join(dir, "fallback.yml"), filepath.Join(dir, "malformed.yml")
	for _, file := range []string{operator, good, malformed} {
		if err := os.WriteFile(file, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	image := capabilities.Image{Launch: shellprefix.Word(omp), Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: dir}
	cfg := config.Config{Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PiConfigFiles: []string{operator}}}}
	for _, tc := range []struct {
		name  string
		files map[claim.Role][]string
		want  string
	}{
		{"no key", nil, ""},
		{"a file Oh My Pi starts on", map[claim.Role][]string{claim.RoleImplementer: {good}}, ""},
		{"a file Oh My Pi cannot parse", map[claim.Role][]string{claim.RoleImplementer: {good}, claim.RoleTester: {good, malformed}},
			"boot gate: role_config_files.tester: the tester's Oh My Pi would not start: Oh My Pi refuses " + malformed +
				": error: Failed to parse config overlay " + malformed + ": SyntaxError"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.RoleConfigFiles = tc.files
			err := checkPaneRoleOverlays(context.Background(), cfg, image, quietLogger())
			if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || err.Error() != tc.want)) {
				t.Fatalf("checkPaneRoleOverlays = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTheTmuxBootRefusesARoleOverlayOhMyPiCannotParse(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	t.Setenv("LEGION_TEST_PG_DSN", "postgres://legion:legion@127.0.0.1:1/legion?sslmode=disable&connect_timeout=1")
	dir := t.TempDir()
	omp := filepath.Join(dir, "omp")
	script := "#!/bin/sh\nIFS=:\nfor f in $PI_CONFIG_FILES; do case \"$f\" in *malformed*)\n" +
		"  echo \"error: Failed to parse config overlay $f: SyntaxError\" >&2; exit 1;; esac; done\n" +
		"echo '{\"value\": false}'\n"
	if err := execfile.Write(omp, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	malformed := filepath.Join(dir, "malformed.yml")
	if err := os.WriteFile(malformed, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t)
	cfg.RoleConfigFiles = map[claim.Role][]string{claim.RoleMerger: {malformed}}
	p, err := prepare(cfg, quietLogger(), bootEnviron(cfg, overrides{getenv: func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return omp
		}
		return os.Getenv(name)
	}}))
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	want := "boot gate: role_config_files.merger: the merger's Oh My Pi would not start: Oh My Pi refuses " + malformed +
		": error: Failed to parse config overlay " + malformed + ": SyntaxError"
	if p.gate == nil {
		t.Fatal("prepare built no boot gate")
	}
	if err := p.gate(context.Background()); err == nil || err.Error() != want {
		t.Fatalf("the boot gate = %v, want %q", err, want)
	}
}

func TestTheTmuxBootGateRefusesAnOhMyPiThatDoesNotTakeResumeInCWD(t *testing.T) {
	t.Parallel()
	const token = "madeUpPrefixToken0123456789"
	for _, tc := range []struct {
		name, help, version string
		want                []string
	}{
		{"help that lists the flag", "printf '      --resume-in-cwd  Resume in the current working directory\\n'", "echo omp/18.18.6", nil},
		{"help that lists no such flag", "printf '      --resume=<value>  Resume a session\\n'", "echo omp/18.18.6",
			[]string{"boot gate: the configured Oh My Pi invocation ", ", version omp/18.18.6, does not take --resume-in-cwd (its help lists no such flag)", "install an Oh My Pi that takes --resume-in-cwd"}},
		{"help that could not be read", "echo 'Error: the profile is locked' >&2; exit 1", "echo omp/18.18.6",
			[]string{"boot gate: the daemon could not read whether the configured Oh My Pi invocation ", ", version omp/18.18.6, takes --resume-in-cwd", "the profile is locked"}},
		{"no such flag and a version that could not be read", "printf '      --resume=<value>  Resume a session\\n'", "exit 1",
			[]string{", whose version could not be read, does not take --resume-in-cwd"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			omp := filepath.Join(dir, "omp")
			script := "#!/bin/sh\ncase \"$*\" in\n--help) " + tc.help + " ;;\n--version) " + tc.version + " ;;\n*) exit 64 ;;\nesac\n"
			if err := execfile.Write(omp, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			prefix := []string{"env", "OMP_TOKEN=" + token}
			image := capabilities.Image{Launch: omplaunch.WithPrefix(prefix, omp), Shown: omplaunch.WithPrefixShown(prefix, omp), Prefix: prefix,
				Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: dir}

			err := checkPaneResumeInCWD(context.Background(), image)

			if tc.want == nil {
				if err != nil {
					t.Fatalf("checkPaneResumeInCWD = %v, want a pass", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkPaneResumeInCWD passed, want a refusal holding %q", tc.want)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("checkPaneResumeInCWD = %q, want it to hold %q", err, want)
				}
			}
			if strings.Contains(err.Error(), token[:10]) {
				t.Errorf("checkPaneResumeInCWD = %q, which quotes the launch prefix's argument", err)
			}
		})
	}
}

func TestTheTmuxBootGatePassesAnOhMyPiThatDoesNotTakeSessionID(t *testing.T) {
	t.Parallel()
	const resumeOnly = "printf '      --resume-in-cwd  Resume in the current working directory\\n'"
	const neither = "printf '      --resume=<value>  Resume a session\\n'"
	for _, tc := range []struct {
		name, help, want string
	}{
		{"no --session-id", resumeOnly, ""},
		{"neither flag", neither, ", version omp/18.18.6, does not take --resume-in-cwd (its help lists no such flag)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			omp := filepath.Join(dir, "omp")
			script := "#!/bin/sh\ncase \"$*\" in\n--help) " + tc.help + " ;;\n--version) echo omp/18.18.6 ;;\n*) exit 64 ;;\nesac\n"
			if err := execfile.Write(omp, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			image := capabilities.Image{Launch: omp, Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: dir}

			err := checkPaneResumeInCWD(context.Background(), image)

			if tc.want == "" {
				if err != nil {
					t.Fatalf("the boot gate = %v, want a pass", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the boot gate = %v, want a refusal holding %q", err, tc.want)
			}
		})
	}
}

func TestTheTmuxBootAsksOhMyPiOnlyWhereARoleRunsOnIt(t *testing.T) {
	t.Parallel()
	broken := filepath.Join(t.TempDir(), "omp")
	if err := execfile.Write(broken, []byte("#!/bin/sh\necho 'this Oh My Pi is broken' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	getenv := func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return broken
		}
		return os.Getenv(name)
	}
	installed := claudeCodeInstalled(t)
	prepared := func(t *testing.T, onClaude []claim.Role, paneUser bool) *plan {
		t.Helper()
		cfg := testConfigOn(t, "postgres://legion@127.0.0.1:1/legion?sslmode=disable&connect_timeout=1")
		cfg.ACPRoles, cfg.WorkerBackends = onClaude, map[claim.Role]runtime.Backend{}
		for _, role := range onClaude {
			cfg.WorkerBackends[role] = runtime.BackendClaude
		}
		o := overrides{getenv: getenv, environ: tmuxBootEnviron(cfg.StateDir, installed...)}
		if paneUser {
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
			cfg, o.paneUser = standInPaneUser(cfg, account, &theHelpersWork{t: t})
		}
		p, err := prepare(cfg, quietLogger(), bootEnviron(cfg, o))
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		return p
	}

	t.Run("the architect runs on it", func(t *testing.T) {
		t.Parallel()
		workers := slices.DeleteFunc(slices.Clone(claim.Roles), func(role claim.Role) bool { return role == claim.RoleArchitect })
		if p := prepared(t, workers, false); p.gate == nil || p.gate(t.Context()) == nil {
			t.Error("the boot passes with a broken Oh My Pi, want its gate to refuse")
		}
	})
	t.Run("no role runs on it", func(t *testing.T) {
		t.Parallel()
		p := prepared(t, claim.Roles, false)
		if p.gate != nil {
			t.Errorf("the boot has a gate for Oh My Pi, which answers %v, want none", p.gate(t.Context()))
		}
		if p.modelFallback != nil {
			t.Error("the boot reads the model fallback of Oh My Pi, want no read")
		}
	})
	t.Run("no role runs on it under a pane user", func(t *testing.T) {
		t.Parallel()
		p := prepared(t, claim.Roles, true)
		if p.gate != nil {
			t.Errorf("the boot has a gate for Oh My Pi, which answers %v, want none", p.gate(t.Context()))
		}
		if p.launchGate == nil {
			t.Fatal("a boot under a pane user has no check before a launch")
		}
		if err := p.launchGate(t.Context()); err != nil {
			t.Errorf("the check before a launch answers %v, want a pass without Oh My Pi", err)
		}
	})
}

func claudeCodeInstalled(t *testing.T) []string {
	t.Helper()
	bin, plugin := t.TempDir(), t.TempDir()
	for _, file := range capabilities.ClaudePluginFiles() {
		path := filepath.Join(plugin, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	environ := []string{claudePluginDirEnv + "=" + plugin}
	for _, tool := range []string{"claude", "bun", "claude-agent-acp", "activate-role"} {
		environ = append(environ, toolEnv(tool)+"="+executable(t, bin, tool))
	}
	return environ
}
