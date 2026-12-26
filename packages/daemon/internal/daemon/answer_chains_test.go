package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// TestTheBootNamesEachRoleWhoseOverlayTheDaemonCannotRead turns the answer loop on through
// checkAnswersHost on a host with no runner and no systemd-run on its PATH, under a
// role_config_files that names a file that is not there for the implementer and a file the daemon
// reads for the reviewer. Boot logs one warning, naming the implementer and its missing file, and
// no line of its log names the reviewer's file.
func TestTheBootNamesEachRoleWhoseOverlayTheDaemonCannotRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := filepath.Join(dir, "implementer-missing.yml")
	readable := filepath.Join(dir, "reviewer-readable.yml")
	if err := os.WriteFile(readable, []byte("retry:\n  fallbackChains: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Answers: &config.Answers{}, RoleConfigFiles: map[claim.Role][]string{
		claim.RoleImplementer: {missing},
		claim.RoleReviewer:    {readable},
	}}
	var logs testlog.Buffer
	w := workflowRuntime{log: slog.New(slog.NewJSONHandler(&logs, nil))}
	w.checkAnswersHost(t.Context(), cfg, answerTestEnv(answerOMPFixture(t)), environLookup(nil), bootprobe.ImageReport{}, answerLaunchOptions{})
	if w.answers == nil {
		t.Fatalf("the answer loop did not turn on; log: %s", logs.String())
	}
	lines := loggedMessages(t, logs.String(), answerChainsUnreadable)
	if len(lines) != 1 {
		t.Fatalf("boot logged %d lines of overlays the daemon cannot read, want 1: %v", len(lines), lines)
	}
	got := lines[0]
	line, _ := got["line"].(string)
	implementer := string(claim.RoleImplementer)
	if got["level"] != slog.LevelWarn.String() || got["role"] != implementer || got["file"] != missing || !strings.Contains(line, implementer) || !strings.Contains(line, missing) {
		t.Fatalf("boot logged %v; want a warning whose role, file and line name the %s and %s", got, implementer, missing)
	}
	if named := loggedLines(t, logs.String(), readable); len(named) != 0 {
		t.Fatalf("boot named the reviewer's readable overlay: %v", named)
	}
}

// TestTheAnswerOperatorOverlaysAreTheOverlaysEveryLaunchNamesFirst reads the operator's overlays
// out of each runtime's block: tmux's pi_config_files as the file lists them, the entries of the
// pod env's PI_CONFIG_FILES with its empty ones left out, and none where the block names none or
// there is no block.
func TestTheAnswerOperatorOverlaysAreTheOverlaysEveryLaunchNamesFirst(t *testing.T) {
	t.Parallel()
	podEnv := func(env map[string]string) config.Runtime {
		return config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{Pod: config.PodConfig{Env: env}}}
	}
	for _, row := range []struct {
		name    string
		runtime config.Runtime
		want    []string
	}{
		{"tmux", config.Runtime{Name: "tmux", Tmux: &config.Tmux{PiConfigFiles: []string{"/etc/omp/b.yml", "/etc/omp/a.yml"}}}, []string{"/etc/omp/b.yml", "/etc/omp/a.yml"}},
		{"tmux_naming_none", config.Runtime{Name: "tmux", Tmux: &config.Tmux{}}, nil},
		{"tmux_without_a_block", config.Runtime{Name: "tmux"}, nil},
		{"kubernetes", podEnv(map[string]string{"PI_CONFIG_FILES": "/etc/omp/b.yml:/etc/omp/a.yml"}), []string{"/etc/omp/b.yml", "/etc/omp/a.yml"}},
		{"kubernetes_empty_entries", podEnv(map[string]string{"PI_CONFIG_FILES": ":/etc/omp/b.yml::/etc/omp/a.yml:"}), []string{"/etc/omp/b.yml", "/etc/omp/a.yml"}},
		{"kubernetes_naming_none", podEnv(map[string]string{"OTHER": "/etc/omp/b.yml"}), nil},
		{"kubernetes_without_an_env", podEnv(nil), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := answerOperatorOverlays(config.Config{Runtime: row.runtime}); !slices.Equal(got, row.want) {
				t.Fatalf("answerOperatorOverlays = %q, want %q", got, row.want)
			}
		})
	}
}
