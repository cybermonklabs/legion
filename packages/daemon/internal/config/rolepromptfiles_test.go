package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadIgnoresRolePromptFilesWithOneWarningAndOpensNoneOfItsFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	unreadable := filepath.Join(dir, "planner.md")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "legion.yaml")
	load := func(body string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path, noEnv)
	}
	opened := opensOf(t, unreadable)

	without, err := load(minimalFile)
	if err != nil || without.Warnings != nil {
		t.Fatalf("Load without role_prompt_files = warnings %q, %v; want the file to load with no warning", without.Warnings, err)
	}
	for _, value := range []string{"{}", "null", "{planner: " + unreadable + "}", unreadable} {
		cfg, err := load(minimalFile + "role_prompt_files: " + value + "\n")
		if err != nil {
			t.Errorf("Load with role_prompt_files: %s = %v, want the file to load", value, err)
			continue
		}
		if len(cfg.Warnings) != 1 {
			t.Errorf("Load with role_prompt_files: %s warned %q, want one warning", value, cfg.Warnings)
			continue
		}
		if !strings.Contains(cfg.Warnings[0], "role_prompt_files") {
			t.Errorf("Load with role_prompt_files: %s warned %q, which does not name the key", value, cfg.Warnings[0])
		}
		cfg.Warnings = nil
		if !reflect.DeepEqual(cfg, without) {
			t.Errorf("Load with role_prompt_files: %s settles\n%+v\nwant what the file without the key settles\n%+v", value, cfg, without)
		}
	}
	if _, err := load(minimalFile + "role_prompt_file: " + unreadable + "\n"); err == nil || err.Error() != "unknown key role_prompt_file" {
		t.Errorf("Load with role_prompt_file, a key Legion never had = %v, want unknown key role_prompt_file", err)
	}
	if opened == nil {
		return
	}
	if seen, err := opened(); seen || err != nil {
		t.Errorf("the watch of %s, which role_prompt_files names, answered opened %t, %v; want no open", unreadable, seen, err)
	}

	file, err := os.Open(unreadable)
	if err != nil {
		t.Fatalf("control: open %s: %v", unreadable, err)
	}
	_ = file.Close()
	if seen, err := opened(); !seen || err != nil {
		t.Fatalf("control: the watch answered opened %t, %v after the test opened %s; it could not record the loader's open either", seen, err, unreadable)
	}
}
