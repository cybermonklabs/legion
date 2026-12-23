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

// The tmux boot gate reads each named role's PI_CONFIG_FILES as its pane will start Oh My Pi on it
// (runtime.tmux.pi_config_files, then the role's own): a role file Oh My Pi cannot parse refuses
// the boot, naming the role, the file and Oh My Pi's error line, rather than failing each launch of
// that role; a role file Oh My Pi starts on, or no key at all, passes.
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
	checker := []config.Role{{Name: "checker", Type: "testing", PromptFile: filepath.Join(dir, "checker.md")}}
	for _, tc := range []struct {
		name  string
		roles []config.Role
		files map[claim.Role][]string
		want  string
	}{
		{"no key", nil, nil, ""},
		{"a file Oh My Pi starts on", nil, map[claim.Role][]string{claim.RoleImplementer: {good}}, ""},
		{"a file Oh My Pi cannot parse", nil, map[claim.Role][]string{claim.RoleImplementer: {good}, claim.RoleTester: {good, malformed}},
			"boot gate: role_config_files.tester: the tester's Oh My Pi would not start: Oh My Pi refuses " + malformed +
				": error: Failed to parse config overlay " + malformed + ": SyntaxError"},
		{"a deployment role's file Oh My Pi cannot parse", checker, map[claim.Role][]string{"checker": {good, malformed}},
			"boot gate: role_config_files.checker: the checker's Oh My Pi would not start: Oh My Pi refuses " + malformed +
				": error: Failed to parse config overlay " + malformed + ": SyntaxError"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.Roles = tc.roles
			cfg.RoleConfigFiles = tc.files
			err := checkPaneRoleOverlays(context.Background(), cfg, image, quietLogger())
			if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || err.Error() != tc.want)) {
				t.Fatalf("checkPaneRoleOverlays = %v, want %q", err, tc.want)
			}
		})
	}
}

// The gate boot builds for a tmux daemon (prepare) refuses a role file Oh My Pi cannot parse,
// before the plugin gate's load probes run, naming the role and the file.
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

// The tmux boot gate reads, from one help of the configured Oh My Pi as a pane runs it, whether it
// takes the --resume-in-cwd every pane's resume carries (checkPaneSessionFlags). Help that lists
// the flag passes. Help that lists no such flag, and help that could not be read, refuse the boot,
// naming the Oh My Pi's version or that it could not be read, and naming the invocation without
// the launch prefix's argument, which can carry a credential. A deployment that puts every phase
// worker on Claude Code still reads it, since its architect runs on Oh My Pi alone: no
// configuration has no Oh My Pi role. A regression that passed such an Oh My Pi would leave every
// resumed pane stopping at an unknown flag; one that quoted the prefix would print its secret.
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

			err := checkPaneSessionFlags(context.Background(), cfg, image)

			if tc.want == nil {
				if err != nil {
					t.Fatalf("checkPaneSessionFlags = %v, want a pass", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkPaneSessionFlags passed, want a refusal holding %q", tc.want)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("checkPaneSessionFlags = %q, want it to hold %q", err, want)
				}
			}
			if strings.Contains(err.Error(), token[:10]) {
				t.Errorf("checkPaneSessionFlags = %q, which quotes the launch prefix's argument", err)
			}
		})
	}
}

// Under dispatch_token_broker every fresh Oh My Pi pane starts with `--session-id <id>`, the id the
// launch registers at the secrets broker before the pane opens, so the tmux boot gate reads from
// the same help whether the configured Oh My Pi takes --session-id too. Help that lists both flags
// passes; help that lists --resume-in-cwd and no --session-id refuses the boot under the broker,
// naming the flag, the Oh My Pi's version and the release that takes it, and never the launch
// prefix's argument; the same help passes a deployment with no broker, whose panes are never handed
// the flag. A regression that passed it under the broker would open every fresh pane on an Oh My
// Pi that stops at an unknown flag.
func TestTheTmuxBootGateUnderTheDispatchBrokerRefusesAnOhMyPiThatDoesNotTakeSessionID(t *testing.T) {
	t.Parallel()
	const token = "madeUpPrefixToken0123456789"
	const both = "printf '      --resume-in-cwd  Resume in the current working directory\\n      --session-id <id>  Start a session under this id\\n'"
	const resumeOnly = "printf '      --resume-in-cwd  Resume in the current working directory\\n'"
	broker := config.Config{Runtime: config.Runtime{Name: "tmux"}, DispatchURL: "https://dispatch.example", DispatchTokenBroker: true}
	for _, tc := range []struct {
		name, help string
		cfg        config.Config
		want       []string
	}{
		{"both flags under the broker", both, broker, nil},
		{"no --session-id under the broker", resumeOnly, broker,
			[]string{"boot gate: the configured Oh My Pi invocation ", ", version omp/18.18.6, does not take --session-id (its help lists no such flag)",
				"dispatch_token_broker", "v18.18.6-sami.20261117-074351"}},
		{"no --session-id with no broker", resumeOnly, config.Config{Runtime: config.Runtime{Name: "tmux"}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			omp := filepath.Join(dir, "omp")
			script := "#!/bin/sh\ncase \"$*\" in\n--help) " + tc.help + " ;;\n--version) echo omp/18.18.6 ;;\n*) exit 64 ;;\nesac\n"
			if err := execfile.Write(omp, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			prefix := []string{"env", "OMP_TOKEN=" + token}
			image := capabilities.Image{Launch: omplaunch.WithPrefix(prefix, omp), Shown: omplaunch.WithPrefixShown(prefix, omp), Prefix: prefix,
				Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: dir}

			err := checkPaneSessionFlags(context.Background(), tc.cfg, image)

			if tc.want == nil {
				if err != nil {
					t.Fatalf("checkPaneSessionFlags = %v, want a pass", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkPaneSessionFlags passed, want a refusal holding %q", tc.want)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("checkPaneSessionFlags = %q, want it to hold %q", err, want)
				}
			}
			if strings.Contains(err.Error(), token[:10]) {
				t.Errorf("checkPaneSessionFlags = %q, which quotes the launch prefix's argument", err)
			}
		})
	}
}
