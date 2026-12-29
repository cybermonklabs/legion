package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestAStateDirThatHoldsALineBreakIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateDir string
		under    string
		relative bool
		refused  bool
	}{
		{name: "a line feed", stateDir: "/srv/legion\nstate", refused: true},
		{name: "a carriage return", stateDir: "/srv/legion\rstate", refused: true},
		{name: "a relative path under a directory that holds a line feed", stateDir: "state", under: "legion\nconfig", refused: true},
		{name: "a relative path of a file named by a relative path, from a working directory that holds a line feed",
			stateDir: "state", under: "legion\nwork", relative: true, refused: true},
		{name: "a plain path", stateDir: "/srv/legion v2. state"},
		{name: "a relative path of a file named by a relative path", stateDir: "state", relative: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfigFile(t, strings.Replace(minimalFile, "state_dir: /var/lib/legion", "state_dir: "+strconv.Quote(tc.stateDir), 1))
			if tc.under != "" {
				moved := filepath.Join(filepath.Dir(path), tc.under, filepath.Base(path))
				if err := os.Mkdir(filepath.Dir(moved), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(path, moved); err != nil {
					t.Fatal(err)
				}
				path = moved
			}
			resolved := tc.stateDir
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(filepath.Dir(path), resolved)
			}
			named := path
			if tc.relative {
				t.Chdir(filepath.Dir(path))
				named = filepath.Base(path)
				wd, err := os.Getwd()
				if err != nil {
					t.Fatal(err)
				}
				resolved = filepath.Join(wd, tc.stateDir)
			}
			cfg, err := Load(named, noEnv)
			if !tc.refused {
				if err != nil {
					t.Fatalf("Load: %v, want the file loaded: its state_dir holds no line break", err)
				}
				if cfg.StateDir != resolved {
					t.Fatalf("StateDir = %q, want %q", cfg.StateDir, resolved)
				}
				return
			}
			const want = "state_dir, as the daemon resolves it, holds a line break, which a state directory may not hold: under tmux the working copy line every phase task opens with names a workspace directory under it and ends at its line break"
			if err == nil {
				t.Fatalf("Load succeeded with StateDir %q, want error %q", cfg.StateDir, want)
			}
			if err.Error() != want {
				t.Errorf("Load error = %q, want %q", err.Error(), want)
			}
		})
	}
}
