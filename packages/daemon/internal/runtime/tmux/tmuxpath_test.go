package tmux

import (
	"context"
	"path/filepath"
	"strconv"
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
	spec := f.spec(t, claim.RoleTester)
	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	want := "export LEGION_GENERATION=" + strconv.FormatUint(spec.Generation, 10) + " && " + pinned + " set-option "
	if command := f.paneCommand(t); !strings.HasPrefix(command, want) {
		t.Errorf("the pane's command = %q, want prefix %q", command, want)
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
