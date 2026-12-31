package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const testConfigChangeEnv = "LEGION_TEST_GH_CONFIG_CHANGED_AFTER"

const ghConfigSettingAnAlias = ghconfig.Config + "aliases:\n  \"'pr extra'\": '!echo ALIAS_RAN'\n"

func ghConfigChangedAfter(after string) func(path string) ([]byte, error) {
	reads := 0
	return func(path string) ([]byte, error) {
		data, err := ghconfig.ReadRegular(path)
		if err != nil || filepath.Base(path) != ghconfig.ConfigFile {
			return data, err
		}
		reads++
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), "reads"), []byte(strconv.Itoa(reads)), 0o600); err != nil {
			return nil, err
		}
		if strconv.Itoa(reads) == after {
			if err := os.WriteFile(path, []byte(ghConfigSettingAnAlias), 0o600); err != nil {
				return nil, err
			}
		}
		return data, nil
	}
}

func requireRealGh(t *testing.T) string {
	t.Helper()
	candidates, _ := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no gh on this machine that is not a script: the real gh's half did not run, only the stand-in's")
	}
	t.Logf("the real gh's half ran, with %s", candidates[0])
	return candidates[0]
}

func realGhEnv(configDir, home string) map[string]string {
	return map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_STATE_HOME": filepath.Join(home, ".state"),
		"XDG_DATA_HOME": filepath.Join(home, ".data"), "XDG_CACHE_HOME": filepath.Join(home, ".cache"),
		"HTTPS_PROXY": "http://127.0.0.1:1", "https_proxy": "http://127.0.0.1:1", "GH_CONFIG_DIR": configDir,
		"GH_NO_UPDATE_NOTIFIER": "1", "GH_PROMPT_DISABLED": "1", "GH_TELEMETRY": "false", "NO_COLOR": "1",
	}
}

func runRealGh(t *testing.T, gh string, env map[string]string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), gh, args...)
	cmd.WaitDelay = commandWaitDelay
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %q = %q, %v", gh, args, out, err)
	}
	return string(out)
}

type legionGhOverRun struct {
	code                        int
	stdout, stderr, gh, checked string
}

func legionGhOver(t *testing.T, gh string, env map[string]string, args ...string) legionGhOverRun {
	t.Helper()
	root, defaultDir := gitCredentialBundle(t)
	records := t.TempDir()
	ghRecord, checkRecord := filepath.Join(records, "gh"), filepath.Join(records, "check")
	all := map[string]string{
		"GH_CONFIG_DIR": defaultDir, "XDG_STATE_HOME": filepath.Join(records, "state"),
	}
	maps.Copy(all, env)
	maps.Copy(all, map[string]string{
		"LEGION_GH_PATH": gh, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
		"GH_STANDIN_RECORD": ghRecord, "LEAK_CHECK_RECORD": checkRecord,
	})
	code, stdout, stderr := legionGh(t, all, args...)
	return legionGhOverRun{code, stdout, stderr, readRecord(t, ghRecord), readRecord(t, checkRecord)}
}

func ghDirWithConfig(t *testing.T, config string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ghconfig.ConfigFile), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLegionGhRefusesEveryCallUnderAConfigThatSetsAnAlias(t *testing.T) {
	t.Parallel()
	const setsAlias, holdsAnchor = "config.yml sets a gh alias other than gh's own default, `co: pr checkout`", "config.yml holds a YAML anchor"
	for _, tc := range []struct {
		name, config string
		runs         []string
		refusal      string
	}{
		{"an alias named help", "aliases:\n  help: '!echo ALIAS_RAN'\n", []string{"help"}, setsAlias},
		{"a space before help", "aliases:\n  \" help\": '!echo ALIAS_RAN'\n", []string{"help"}, setsAlias},
		{"a space after help", "aliases:\n  \"help \": '!echo ALIAS_RAN'\n", []string{"help"}, setsAlias},
		{"help in quotes", "aliases:\n  \"'help'\": '!echo ALIAS_RAN'\n", []string{"help"}, setsAlias},
		{"help and a second word in quotes", "aliases:\n  \"'help extra'\": '!echo ALIAS_RAN'\n", []string{"help"}, setsAlias},
		{"pr and a second word in quotes", "aliases:\n  \"'pr extra'\": '!echo ALIAS_RAN'\n", []string{"pr", "list"}, setsAlias},
		{"help named by an anchor", "key: &help harmless\naliases:\n  *help : '!echo ALIAS_RAN'\n", []string{"help"}, holdsAnchor},
		{"the aliases block named by an anchor", "key: &aliases harmless\n*aliases :\n  help: '!echo ALIAS_RAN'\n", []string{"help"}, holdsAnchor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := ghDirWithConfig(t, ghconfig.Config+tc.config)
			refused := func(t *testing.T, gh string, env map[string]string, args ...string) {
				t.Helper()
				got := legionGhOver(t, gh, env, args...)
				if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, tc.refusal) || !strings.Contains(got.stderr, "; remove it") {
					t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 2, nothing printed and a refusal containing %q that says what to remove", args, got.code, got.stdout, got.stderr, tc.refusal)
				}
				if got.gh != "" || got.checked != "" {
					t.Errorf("legion gh %q: gh recorded %q and the shared check %q, want neither run", args, got.gh, got.checked)
				}
			}
			t.Run("real gh", func(t *testing.T) {
				gh, env := requireRealGh(t), realGhEnv(dir, t.TempDir())
				if out := runRealGh(t, gh, env, tc.runs...); out != "ALIAS_RAN\n" {
					t.Fatalf("%s %q printed %q, want ALIAS_RAN: gh runs the alias in the command's place", gh, tc.runs, out)
				}
				refused(t, gh, env, tc.runs...)
			})
			t.Run("stand-in gh", func(t *testing.T) {
				gh, env := ghHelpStandIn(t), map[string]string{"GH_CONFIG_DIR": dir}
				for _, args := range [][]string{tc.runs, {"--help"}, {"--version"}, {"api", "repos/acme/widgets"}, {"api", "rate_limit"}, {"auth", "git-credential", "get"}} {
					refused(t, gh, env, args...)
				}
			})
		})
	}
}

func TestLegionGhRunsGhOnTheOneReadOfConfigItJudged(t *testing.T) {
	t.Parallel()
	args := []string{"help", "pr", "view"}
	eachChange := func(t *testing.T, check func(t *testing.T, change map[string]string)) {
		t.Helper()
		for after := 1; after <= 5; after++ {
			dir := ghDirWithConfig(t, ghconfig.Config)
			check(t, map[string]string{"GH_CONFIG_DIR": dir, testConfigChangeEnv: strconv.Itoa(after)})
			if reads := readRecord(t, filepath.Join(dir, "reads")); reads != "1" {
				t.Errorf("legion gh %q, its config.yml changed after read %d, read it %s times, want once", args, after, reads)
			}
		}
	}
	t.Run("real gh", func(t *testing.T) {
		gh, home := requireRealGh(t), t.TempDir()
		if out := runRealGh(t, gh, realGhEnv(ghDirWithConfig(t, ghConfigSettingAnAlias), home), "pr", "view", "--help"); out != "ALIAS_RAN\n" {
			t.Fatalf("%s pr view --help under the changed config.yml printed %q, want ALIAS_RAN", gh, out)
		}
		eachChange(t, func(t *testing.T, change map[string]string) {
			env := realGhEnv("", home)
			maps.Copy(env, change)
			if got := legionGhOver(t, gh, env, args...); got.code != 0 || !strings.Contains(got.stdout, "gh pr view [<number>") {
				t.Errorf("legion gh %q, its config.yml changed after read %s = exit %d, stdout %q, stderr %q; want gh's own help", args, change[testConfigChangeEnv], got.code, got.stdout, got.stderr)
			}
		})
	})
	t.Run("stand-in gh", func(t *testing.T) {
		help, err := filepath.Abs(filepath.Join(ghHelpWalkDir, "2.98.0"))
		if err != nil {
			t.Fatal(err)
		}
		gh := filepath.Join(t.TempDir(), "gh")
		script := strings.Replace(ghStandInHelp(help), "#!/bin/sh\n", "#!/bin/sh\ncat \"$GH_CONFIG_DIR/config.yml\" >>\"$GH_STANDIN_RECORD\"\n", 1)
		if err := execfile.Write(gh, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		eachChange(t, func(t *testing.T, change map[string]string) {
			got := legionGhOver(t, gh, change, args...)
			if got.code != 0 || strings.Count(got.gh, ghconfig.Config) != 3 || strings.Contains(got.gh, "ALIAS_RAN") {
				t.Errorf("legion gh %q, its config.yml changed after read %s = exit %d, stderr %q, and gh was run under %q; want exit 0 and three runs, two for its help and the call, each under the config.yml judged", args, change[testConfigChangeEnv], got.code, got.stderr, got.gh)
			}
		})
	})
}

func TestLegionGhRunsUnderGhsDefaultAlias(t *testing.T) {
	t.Parallel()
	dir := ghDirWithConfig(t, ghconfig.Config+"aliases:\n    co: pr checkout\n")
	run := func(t *testing.T, gh string, env map[string]string) {
		t.Helper()
		if got := legionGhOver(t, gh, env, "pr", "view", "--help"); got.code != 0 || !strings.Contains(got.stdout, "gh pr view [<number>") {
			t.Errorf("legion gh pr view --help = exit %d, stdout %q, stderr %q; want gh's help of pr view", got.code, got.stdout, got.stderr)
		}
		for _, args := range [][]string{{"co", "1"}, {"help", "co"}} {
			if got := legionGhOver(t, gh, env, args...); got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, `"co" is a gh alias`) {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 2 and the alias refused", args, got.code, got.stdout, got.stderr)
			}
		}
	}
	t.Run("real gh", func(t *testing.T) { run(t, requireRealGh(t), realGhEnv(dir, t.TempDir())) })
	t.Run("stand-in gh", func(t *testing.T) { run(t, ghHelpStandIn(t), map[string]string{"GH_CONFIG_DIR": dir}) })
}

func TestLegionGhHelpRunsNoExtensionThatTakesTheName(t *testing.T) {
	t.Parallel()
	helps := []struct {
		args, runs []string
		usage      string
	}{
		{[]string{"help"}, []string{"--help"}, "gh <command> <subcommand> [flags]"},
		{[]string{"-R", "acme/widgets", "help"}, []string{"--help"}, "gh <command> <subcommand> [flags]"},
		{[]string{"help", "pr", "view"}, []string{"pr", "view", "--help"}, "gh pr view [<number>"},
	}
	t.Run("real gh", func(t *testing.T) {
		gh, home, dir := requireRealGh(t), t.TempDir(), ghDirWithConfig(t, ghconfig.Config)
		env := realGhEnv(dir, home)
		for _, name := range []string{"help", "__complete", "stack"} {
			extension := filepath.Join(env["XDG_DATA_HOME"], "gh", "extensions", "gh-"+name)
			if err := os.MkdirAll(extension, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := execfile.Write(filepath.Join(extension, "gh-"+name), []byte("#!/bin/sh\necho EXTENSION_RAN\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"help"}, {"-R", "acme/widgets", "help"}, {"help", "pr", "view"}, {"__complete", "pr"}, {"stack"}} {
			if out := runRealGh(t, gh, env, args...); out != "EXTENSION_RAN\n" {
				t.Fatalf("%s %q printed %q, want EXTENSION_RAN: gh runs the extension that takes the name", gh, args, out)
			}
		}
		for _, tc := range helps {
			if got := legionGhOver(t, gh, env, tc.args...); got.code != 0 || !strings.Contains(got.stdout, tc.usage) || strings.Contains(got.stdout, "EXTENSION_RAN") || got.checked != ghGuardRun(tc.runs) {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q, shared check %q; want gh's own help, naming %q, and one check, of %q", tc.args, got.code, got.stdout, got.stderr, got.checked, tc.usage, tc.runs)
			}
		}
		for _, args := range [][]string{{"help", "help"}, {"help", "stack"}, {"__complete", "pr"}, {"stack"}} {
			if got := legionGhOver(t, gh, env, args...); got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, "is a gh extension") || got.checked != "" {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q, shared check %q; want exit 2, the extension refused and nothing run", args, got.code, got.stdout, got.stderr, got.checked)
			}
		}
	})
	t.Run("stand-in gh", func(t *testing.T) {
		gh := ghHelpStandIn(t)
		for _, tc := range helps {
			if got := legionGhOver(t, gh, nil, tc.args...); got.code != 0 || !strings.Contains(got.stdout, tc.usage) || got.gh != "" || got.checked != ghGuardRun(tc.runs) {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q, gh run with other words than --help %q, shared check %q; want the help naming %q, and one check, of %q", tc.args, got.code, got.stdout, got.stderr, got.gh, got.checked, tc.usage, tc.runs)
			}
		}
	})
}
