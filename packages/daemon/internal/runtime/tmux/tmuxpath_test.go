package tmux

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

func TestThePaneMarkerNamesTheTmuxTheBootResolved(t *testing.T) {
	t.Parallel()
	pinned := writeStubTmux(t, t.TempDir())

	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) { o.TmuxPath = pinned })
	if _, err := f.Spawn(context.Background(), f.spec(t, claim.RoleTester)); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if command := f.paneCommand(t); !strings.HasPrefix(command, pinned+" set-option ") {
		t.Errorf("the pane's command = %q, want it to begin with the marker run by %s", command, pinned)
	}
}

func TestNewRefusesATmuxThatIsNoAbsolutePath(t *testing.T) {
	t.Parallel()
	for _, tmuxPath := range []string{"", "tmux"} {
		_, err := New(tmuxPathOptions(t.TempDir(), tmuxPath))
		want := `tmux runtime: the tmux this daemon runs is "` + tmuxPath + `", which is no absolute path`
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("New with TmuxPath %q = %v, want a refusal starting %q", tmuxPath, err, want)
		}
	}
}

func tmuxPathOptions(stateDir, tmuxPath string) Options {
	return Options{
		Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Conns: fake.NewConns(), Environ: []string{"PATH=/usr/bin:/bin"}, TmuxPath: tmuxPath,
		Executable: func() (string, error) { return "/opt/legion", nil },
	}
}

func writeStubTmux(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "tmux")
	if err := execfile.Write(path, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
