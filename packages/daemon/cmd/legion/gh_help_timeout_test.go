package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute/ghroutetest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
)

func TestASignalToLegionGhsGroupStopsWhatItStartedBeforeGh(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Fatalf("/proc does not answer (%v): this row reads from it whether the stand-in is still running", err)
	}
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	passes := func(string, string) string { return leakguardtest.Passes }
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	holdsGit := func(read string) func(pidFile, seconds string) string {
		return func(pidFile, seconds string) string {
			return "#!/bin/sh\ncase \" $* \" in\n*' " + read + " '*)\n" + ghroutetest.HoldsStandIn(pidFile, seconds) + ";;\nesac\nexec " + shellprefix.Literal(realGit) + " \"$@\"\n"
		}
	}
	answersHelp := func(string, string) string { return ghStandInPrefix(help) + "exit 0\n" }
	for _, held := range []struct {
		name           string
		seconds        string
		gh, check, git func(pidFile, seconds string) string
		fromRemotes    bool
		keepsNothing   bool
	}{
		{
			name: "the configuration read", seconds: "86394", check: passes, gh: answersHelp, keepsNothing: true,
			git: holdsGit("config --show-origin"),
		},
		{
			name: "the remotes read", seconds: "86393", check: passes, gh: answersHelp, fromRemotes: true,
			git: holdsGit("remote -v"),
		},
		{
			name: "the help read", seconds: "86397", check: passes, keepsNothing: true,
			gh: func(pidFile, seconds string) string {
				return "#!/bin/sh\nfor last; do :; done\nif [ \"$last\" = --help ]; then\n  cat " + shellprefix.Literal(filepath.Join(help, "gh.txt")) + "\n" +
					ghroutetest.HoldsStandIn(pidFile, seconds) + "fi\nexit 0\n"
			},
		},
		{
			name: "the shared check", seconds: "86396", check: ghroutetest.HoldsStandIn,
			gh: answersHelp,
		},
		{
			name: "the guard's visibility read", seconds: "86395", check: passes,
			gh: func(pidFile, seconds string) string {
				return ghStandInHelp(help) +
					"case \" $* \" in\n" + ghVisibilityReadArgv + ")\n" + ghroutetest.HoldsStandIn(pidFile, seconds) + ";;\nesac\nexit 0\n"
			},
		},
	} {
		for _, tc := range []struct {
			name   string
			signal syscall.Signal
		}{
			{"SIGINT", syscall.SIGINT},
			{"SIGHUP", syscall.SIGHUP},
		} {
			t.Run(held.name+" "+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				pidFile := filepath.Join(dir, "stand-in")
				stub := filepath.Join(dir, "gh")
				if err := execfile.Write(stub, []byte(held.gh(pidFile, held.seconds)), 0o700); err != nil {
					t.Fatal(err)
				}
				state, roleState := t.TempDir(), t.TempDir()
				env := map[string]string{
					"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
					"PUBLIC_LEAK_CHECK":    leakguardtest.Write(t, t.TempDir(), held.check(pidFile, held.seconds)),
					"XDG_STATE_HOME":       state,
					testRoleStateEnv:       roleState,
					leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
				}
				if held.git != nil {
					bin := t.TempDir()
					if err := execfile.Write(filepath.Join(bin, "git"), []byte(held.git(pidFile, held.seconds)), 0o700); err != nil {
						t.Fatal(err)
					}
					env["PATH"] = bin + string(os.PathListSeparator) + ghWrapperDir(t) + string(os.PathListSeparator) + os.Getenv("PATH")
				}
				args := []string{"pr", "create", "-R", "acme/widgets", "--title", "a title", "--body", "a body"}
				if held.fromRemotes {
					args = []string{"pr", "create", "--title", "a title", "--body", "a body"}
				}
				command := legionGhCommand(t, t.TempDir(), env, args...)
				signalWhileHeld(t, command, "legion gh", pidFile, held.seconds, held.name, tc.signal)
				kept, err := os.ReadDir(filepath.Join(roleState, "legion-gh", "help"))
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
				if held.keepsNothing && len(kept) > 0 {
					t.Errorf("legion gh kept %d help copies after a %s stopped its only help read; want none", len(kept), tc.name)
				}
			})
		}
	}
}
