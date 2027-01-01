package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadIgnoresPrepushRepositoriesWithOneWarning(t *testing.T) {
	t.Parallel()
	const says = "setting prepush_repositories changes nothing: the key is retired and read by nothing"
	for _, tc := range []struct{ name, line string }{
		{name: "a list", line: "prepush_repositories:\n  - https://github.com/cybermonklabs/legion.git\n  - git@git.example.test:acme/widgets.git\n"},
		{name: "no value", line: "prepush_repositories:\n"},
		{name: "an empty list", line: "prepush_repositories: []\n"},
		{name: "a value that is no list", line: "prepush_repositories: https://github.com/cybermonklabs/legion.git\n"},
		{name: "an entry that is no repository URL", line: "prepush_repositories:\n  - /srv/git/widgets.git\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "legion.yaml")
			load := func(body string) (Config, error) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				return Load(path, noEnv)
			}
			without, err := load(minimalFile)
			if err != nil || without.Warnings != nil {
				t.Fatalf("Load without the key = warnings %q, %v; want the file to load with no warning", without.Warnings, err)
			}
			cfg, err := load(minimalFile + tc.line)
			if err != nil {
				t.Fatalf("Load = %v, want the file to load", err)
			}
			if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], says) {
				t.Errorf("Load warned %q, want one warning starting %q", cfg.Warnings, says)
			}
			cfg.Warnings = nil
			if !reflect.DeepEqual(cfg, without) {
				t.Errorf("Load settles\n%+v\nwant what the file without the key settles\n%+v", cfg, without)
			}
		})
	}
}
