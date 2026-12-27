package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestCodexStartRefusesAnIncompleteImageAndDoesNotEnterTheOhMyPiSQLGate(t *testing.T) {
	t.Parallel()
	dialer := &sessionDialer{addr: idleUpstream(t), check: func() error { return errors.New("test session database refused") }}
	g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build})
	var assets = t.TempDir()
	plugin := filepath.Join(assets, "codex-envoy")
	role := filepath.Join(assets, "legion", "codex-role-server.js")
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(plugin, ".codex-plugin", "plugin.json"))
	write(filepath.Join(plugin, "hooks", "hooks.json"))
	write(filepath.Join(plugin, "dist", "envoy-channel.js"))
	adapter := filepath.Join(assets, "codex-acp", "index.js")
	write(adapter)
	childMarker := filepath.Join(t.TempDir(), "child-started")
	codexEnv := []string{
		"LEGION_CODEX_THREAD_FILE=" + filepath.Join(assets, "thread-1.json"),
		"LEGION_CODEX_BINARY=/bin/true", "LEGION_CODEX_BUN=/bin/true",
		"LEGION_CODEX_PLUGIN_DIR=" + plugin, "LEGION_CODEX_ROLE_ENTRY=" + role, "LEGION_CODEX_ACP_ADAPTER=" + adapter,
	}
	incomplete := g.childStart(1, childMarker, nil)
	incomplete.Env = append(incomplete.Env, codexEnv...)
	if got := g.start(incomplete); got.OK || !strings.Contains(got.Error, "missing the Legion role server") {
		t.Fatalf("start with missing role bundle = %#v", got)
	}
	if _, err := os.Stat(childMarker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("launcher ran a child with an incomplete image: %v", err)
	}
	if got := g.start(g.childStart(2, childMarker, nil)); got.OK || !strings.Contains(got.Error, "test session database refused") {
		t.Fatalf("Oh My Pi start against unavailable SQL = %#v", got)
	}
	if got := dialer.built(); len(got) != 1 {
		t.Fatalf("only the Oh My Pi control should try the database, got %d dialers", len(got))
	}
	write(role)
	for _, row := range runtime.BundleRows {
		for _, kind := range []string{"agents", "skills"} {
			if err := os.MkdirAll(filepath.Join(assets, "legion", "roles", string(row), "codex", kind), 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	complete := g.childStart(3, childMarker, nil)
	complete.Env = append(complete.Env, codexEnv...)
	if got := g.start(complete); !got.OK {
		t.Fatalf("start with complete bundle = %#v", got)
	}
	publishedAll(t, childMarker)
	if got := dialer.built(); len(got) != 1 {
		t.Fatalf("native Codex entered the Oh My Pi SQL gate, got %d dialers", len(got))
	}
	g.stop(3)
}
