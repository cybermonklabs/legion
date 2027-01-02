package tmux

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
)

func TestThePaneMarkerNamesTheTmuxTheBootResolved(t *testing.T) {
	t.Parallel()
	pinned := writeStubTmux(t, t.TempDir())

	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) { o.TmuxPath = pinned })
	spec := f.spec(t, claim.RoleTester)
	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	generation, marker := "export LEGION_GENERATION="+strconv.FormatUint(spec.Generation, 10)+" && cd ", " && "+pinned+" set-option "
	if command := f.paneCommand(t); !strings.HasPrefix(command, generation) || !strings.Contains(command, marker) {
		t.Errorf("the pane's command = %q, want it to begin with %q and to hold %q", command, generation, marker)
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
		Environ: []string{"PATH=/usr/bin:/bin"}, TmuxPath: tmuxPath,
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
