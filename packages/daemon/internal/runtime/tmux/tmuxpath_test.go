package tmux

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The pane's marker command names the very tmux boot resolved and handed this runtime
// (Options.TmuxPath, from the daemon's resolveTmux): the marker runs under the pane's own PATH,
// which an operator may lead with anything, and the window it marks is this daemon's private
// server's. The resolution itself is the boot's, read with the daemon's git, jj and gh
// (internal/daemon's TestTheDaemonRunsTheTmuxLegionTmuxPathNames), and New takes the absolute
// path alone.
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

// A runtime built with no absolute tmux is refused: boot resolves one for every daemon of this
// runtime, so an empty or relative path is a runtime built by something else — a test, the
// skill-scenario rig — whose panes would mark their windows with whatever tmux a PATH leads with.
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

// tmuxPathOptions are the Options of a runtime over stateDir whose tmux is tmuxPath, with nothing
// else that New reads from the environment.
func tmuxPathOptions(stateDir, tmuxPath string) Options {
	return Options{
		Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		SlowCommandTimeout: time.Second, Conns: fake.NewConns(), Environ: []string{"PATH=/usr/bin:/bin"}, TmuxPath: tmuxPath,
		Executable: func() (string, error) { return "/opt/legion", nil },
	}
}

// writeStubTmux writes an executable named tmux in dir, which nothing here runs, and answers its
// path.
func writeStubTmux(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "tmux")
	if err := execfile.Write(path, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
