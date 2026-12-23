package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A file that still sets role_prompt_files, whose files once replaced the job text of Legion's
// step roles, loads whatever the key holds: an empty map, null, a map that names a file, and a bare
// path. Each load settles what the same file without the key settles, but for one warning, which
// names the key and the two places a role's prompt comes from: a repository's
// .legion/roles/reviewer.md and a plan_role block of an issue's plan. The file without the key loads
// with no warning, and a key Legion never had is still refused. On Linux the test also holds that
// the loader opens none of the files the key names: the one named here is a directory, which no
// read as a file can take, and inotify records every open of it (opensOf).
//
// Control: the test opens the directory itself, and the watch records that open.
func TestLoadIgnoresRolePromptFilesWithOneWarningAndOpensNoneOfItsFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	unreadable := filepath.Join(dir, "planner.md")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	// Each load reads one path: Config records the file it read (Config.ConfigFile), so two paths
	// would settle two configurations.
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
		for _, named := range []string{"role_prompt_files", ".legion/roles/reviewer.md", "plan_role"} {
			if !strings.Contains(cfg.Warnings[0], named) {
				t.Errorf("Load with role_prompt_files: %s warned %q, which does not name %q", value, cfg.Warnings[0], named)
			}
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
