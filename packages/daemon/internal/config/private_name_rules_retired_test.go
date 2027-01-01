package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadIgnoresAPrivateNameRuleFileWithOneWarning(t *testing.T) {
	t.Parallel()
	absent := filepath.Join(t.TempDir(), "private-names.toml")
	for _, tc := range []struct {
		name, line string
		env        map[string]string
		says       string
	}{
		{name: "the key", line: "private_name_rules_file: " + absent + "\n", says: "setting private_name_rules_file changes nothing: "},
		{name: "a blank key", line: "private_name_rules_file: \" \"\n", says: "setting private_name_rules_file changes nothing: "},
		{
			name: "the variable", env: map[string]string{"LEGION_PRIVATE_NAME_RULES_FILE": absent},
			says: "LEGION_PRIVATE_NAME_RULES_FILE in the daemon's environment changes nothing: ",
		},
		{name: "the variable set empty", env: map[string]string{"LEGION_PRIVATE_NAME_RULES_FILE": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "legion.yaml")
			load := func(body string, env map[string]string) (Config, error) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				return Load(path, envMap(env))
			}
			without, err := load(minimalFile, nil)
			if err != nil || without.Warnings != nil {
				t.Fatalf("Load without the key = warnings %q, %v; want the file to load with no warning", without.Warnings, err)
			}
			cfg, err := load(minimalFile+tc.line, tc.env)
			if err != nil {
				t.Fatalf("Load = %v, want the file to load", err)
			}
			switch {
			case tc.says == "" && cfg.Warnings != nil:
				t.Errorf("Load warned %q, want no warning", cfg.Warnings)
			case tc.says != "" && (len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], tc.says)):
				t.Errorf("Load warned %q, want one warning starting %q", cfg.Warnings, tc.says)
			}
			cfg.Warnings = nil
			if !reflect.DeepEqual(cfg, without) {
				t.Errorf("Load settles\n%+v\nwant what the file without the key settles\n%+v", cfg, without)
			}
		})
	}
}
