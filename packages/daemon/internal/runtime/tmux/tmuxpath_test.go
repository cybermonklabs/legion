package tmux

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

// The tmux the daemon runs is LEGION_TMUX_PATH where its own environment names one, and otherwise
// the first tmux on its PATH past its launcher directory, which holds Legion's own wrappers and
// never the real tmux. A LEGION_TMUX_PATH that is relative, or that names no executable file, is
// refused naming the variable, before a pane is opened on a tmux the operator did not mean. The
// pane's marker command names the very path that was resolved: it runs under the pane's own PATH,
// which may lead with anything, and the window it marks is this daemon's private server's.
func TestTheDaemonRunsTheTmuxLegionTmuxPathNames(t *testing.T) {
	stateDir := t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	if err := os.MkdirAll(launcher, 0o700); err != nil {
		t.Fatal(err)
	}
	// A tmux in the launcher directory is what workerbin would write there, never the real one:
	// the resolution must pass over it and find the next.
	onPath, named := t.TempDir(), t.TempDir()
	wrapper := writeStubTmux(t, launcher)
	real := writeStubTmux(t, onPath)
	pinned := writeStubTmux(t, named)
	path := launcher + string(filepath.ListSeparator) + onPath

	for _, tc := range []struct {
		name    string
		environ []string
		want    string
		refusal string
	}{
		{name: "LEGION_TMUX_PATH names it", environ: []string{"PATH=" + path, "LEGION_TMUX_PATH=" + pinned}, want: pinned},
		{name: "unset, the first past the launcher directory", environ: []string{"PATH=" + path}, want: real},
		{name: "empty, the first past the launcher directory", environ: []string{"PATH=" + path, "LEGION_TMUX_PATH="}, want: real},
		{name: "relative", environ: []string{"PATH=" + path, "LEGION_TMUX_PATH=tmux"},
			refusal: `tmux runtime: LEGION_TMUX_PATH "tmux" is not an absolute path`},
		{name: "not an executable", environ: []string{"PATH=" + path, "LEGION_TMUX_PATH=" + filepath.Join(named, "notes.txt")},
			refusal: `tmux runtime: LEGION_TMUX_PATH "` + filepath.Join(named, "notes.txt") + `" is not an executable file`},
		{name: "nothing but the launcher directory", environ: []string{"PATH=" + launcher},
			refusal: "tmux runtime: tmux is on no entry of the daemon's PATH past its launcher directory " + launcher},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, err := New(tmuxPathOptions(stateDir, tc.environ))
			if tc.refusal != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.refusal) {
					t.Fatalf("New = %v, want a refusal starting %q", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if rt.tmuxPath != tc.want {
				t.Fatalf("the runtime's tmux = %q, want %q", rt.tmuxPath, tc.want)
			}
		})
	}
	if _, err := os.Stat(wrapper); err != nil {
		t.Fatalf("the launcher directory's tmux: %v", err)
	}

	// The marker command of a launched pane names the same path, so the pane marks the window on
	// the daemon's own server whatever its PATH leads with.
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.StateDir, o.Environ = stateDir, []string{"PATH=" + path, "LEGION_TMUX_PATH=" + pinned}
	})
	if _, err := f.Spawn(context.Background(), f.spec(t, claim.RoleTester)); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if command := f.paneCommand(t); !strings.HasPrefix(command, pinned+" set-option ") {
		t.Errorf("the pane's command = %q, want it to begin with the marker run by %s", command, pinned)
	}
}

// tmuxPathOptions are the Options of a runtime over stateDir and the daemon environment environ,
// with nothing else that New resolves from the environment.
func tmuxPathOptions(stateDir string, environ []string) Options {
	return Options{
		Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		AdoptTimeout: time.Second, Conns: fake.NewConns(), Environ: environ,
		Executable: func() (string, error) { return "/opt/legion", nil },
	}
}

// writeStubTmux writes an executable named tmux in dir, which nothing here runs, and answers its
// path. A file beside it, notes.txt, is the row for a LEGION_TMUX_PATH that names no executable.
func writeStubTmux(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "tmux")
	if err := execfile.Write(path, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a program\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
