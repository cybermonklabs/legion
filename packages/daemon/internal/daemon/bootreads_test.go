package daemon

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

// Boot under `runtime: tmux` refuses a PATH that is not led by the daemon's launcher directory,
// the daemon's own PATH and the one `runtime.tmux.pane_env` names alike: every pane's gh, git and
// jj are the wrappers the daemon writes there, and a gh, git or jj found before them answers in
// their place. The refusal names which PATH it read, the directory, and — where one before it
// holds a gh, a git or a jj — that directory too, so an operator reads what to move.
//
// A PATH led by a launcher directory that does not exist yet passes: the first boot of a
// deployment runs this check before workerbin.Install has written one wrapper there, and refusing
// it would leave the daemon unable to make what it is refused for.
func TestTheDaemonRefusesAPathWithoutItsLauncherDirectoryFirst(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	// Two directories an operator's PATH could lead with: one holding a gh and a git, one holding
	// nothing of the three. Both are refused, and only the first is named in the reason.
	withGH, empty := t.TempDir(), t.TempDir()
	for _, tool := range []string{"gh", "git"} {
		if err := execfile.Write(filepath.Join(withGH, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lead := func(dirs ...string) string { return strings.Join(dirs, string(filepath.ListSeparator)) }

	for _, tc := range []struct {
		name   string
		path   string
		says   []string
		absent []string
	}{
		{name: "the launcher directory is on no entry", path: lead(withGH, empty),
			says: []string{"does not hold the daemon's launcher directory " + launcher}},
		{name: "a directory holding a gh leads", path: lead(withGH, launcher, empty),
			says: []string{"leads with " + withGH, "not the daemon's launcher directory " + launcher, withGH + " holds a gh and a git"}},
		{name: "a directory holding none of the three leads", path: lead(empty, launcher, withGH),
			says:   []string{"leads with " + empty, "not the daemon's launcher directory " + launcher},
			absent: []string{" holds a "}},
		{name: "the launcher directory leads, and nothing is in it yet", path: lead(launcher, withGH)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, where := range []string{"the daemon's own PATH", "runtime.tmux.pane_env's PATH"} {
				cfg := config.Config{StateDir: stateDir, Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{}}}
				environ := tmuxBootEnviron(stateDir)
				if where == "the daemon's own PATH" {
					environ = []string{"PATH=" + tc.path}
				} else {
					cfg.Runtime.Tmux.PaneEnv = map[string]string{"PATH": tc.path}
				}

				_, err := readTmux(cfg, environLookup(environ), func(string) string { return "" }, false)

				if len(tc.says) == 0 {
					if err != nil {
						t.Fatalf("%s %s: readTmux = %v, want no refusal", where, tc.path, err)
					}
					continue
				}
				if err == nil {
					t.Fatalf("%s %s: readTmux refused nothing", where, tc.path)
				}
				for _, want := range append([]string{where}, tc.says...) {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%s %s: readTmux = %q, want it to name %q", where, tc.path, err, want)
					}
				}
				for _, absent := range tc.absent {
					if strings.Contains(err.Error(), absent) {
						t.Errorf("%s %s: readTmux = %q, want nothing of %q", where, tc.path, err, absent)
					}
				}
			}
		})
	}
}
