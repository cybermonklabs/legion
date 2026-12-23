package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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
	claudeWorkers := map[claim.Role]runtime.Backend{}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		claudeWorkers[role] = runtime.BackendClaude
	}
	for _, tc := range []struct {
		name, help, version string
		backends            map[claim.Role]runtime.Backend
		want                []string
	}{
		{"help that lists the flag", "printf '      --resume-in-cwd  Resume in the current working directory\\n'", "echo omp/18.18.6", nil, nil},
		{"help that lists no such flag", "printf '      --resume=<value>  Resume a session\\n'", "echo omp/18.18.6", nil,
			[]string{"boot gate: the configured Oh My Pi invocation ", ", version omp/18.18.6, does not take --resume-in-cwd (its help lists no such flag)", "install an Oh My Pi that takes --resume-in-cwd"}},
		{"help that could not be read", "echo 'Error: the profile is locked' >&2; exit 1", "echo omp/18.18.6", nil,
			[]string{"boot gate: the daemon could not read whether the configured Oh My Pi invocation ", ", version omp/18.18.6, takes --resume-in-cwd", "the profile is locked"}},
		{"no such flag and a version that could not be read", "printf '      --resume=<value>  Resume a session\\n'", "exit 1", nil,
			[]string{", whose version could not be read, does not take --resume-in-cwd"}},
		{"every phase worker on Claude Code", "printf '      --resume=<value>  Resume a session\\n'", "echo omp/18.18.6", claudeWorkers,
			[]string{"does not take --resume-in-cwd"}},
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
			cfg := config.Config{Runtime: config.Runtime{Name: "tmux"}, WorkerBackends: tc.backends}

			err := checkPaneResumeInCWD(context.Background(), cfg, image)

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

// Under dispatch_token_broker a fresh Oh My Pi pane starts with `--session-id <id>`, but the boot
// gate does not check that flag: an Oh My Pi without it fails at the pane's launch with its own
// error. So help that lists --resume-in-cwd and no --session-id passes the gate under the broker.
// The --resume-in-cwd check stays the same: help that lists neither flag is refused for
// --resume-in-cwd under the broker too.
func TestTheTmuxBootGateUnderTheDispatchBrokerPassesAnOhMyPiThatDoesNotTakeSessionID(t *testing.T) {
	t.Parallel()
	const resumeOnly = "printf '      --resume-in-cwd  Resume in the current working directory\\n'"
	const neither = "printf '      --resume=<value>  Resume a session\\n'"
	broker := config.Config{Runtime: config.Runtime{Name: "tmux"}, DispatchURL: "https://dispatch.example", DispatchTokenBroker: true}
	for _, tc := range []struct {
		name, help, want string
	}{
		{"no --session-id under the broker", resumeOnly, ""},
		{"neither flag under the broker", neither, ", version omp/18.18.6, does not take --resume-in-cwd (its help lists no such flag)"},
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

			err := checkPaneResumeInCWD(context.Background(), broker, image)

			if tc.want == "" {
				if err != nil {
					t.Fatalf("the boot gate under dispatch_token_broker = %v, want a pass", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the boot gate under dispatch_token_broker = %v, want a refusal holding %q", err, tc.want)
			}
		})
	}
}
