package daemon

import (
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

func TestTheDaemonRefusesAPathWithoutItsLauncherDirectoryFirst(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	launcher := workerbin.LauncherDir(stateDir)
	withGH, empty := t.TempDir(), t.TempDir()
	for _, tool := range []string{"gh", "git", "tmux"} {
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

				_, err := readTmux(cfg, environ, func(string) string { return "" }, false, thisHost(), "", quietLogger())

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

func TestTmuxStartupRefusesAColonInTheStateDirectory(t *testing.T) {
	t.Parallel()
	root, tools := t.TempDir(), t.TempDir()
	for _, name := range []string{"git", "gh", "tmux"} {
		executable(t, tools, name)
	}
	for _, tc := range []struct {
		name string
		bad  bool
	}{
		{"state", false},
		{"state:partition", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := filepath.Join(root, tc.name)
			if err := os.Mkdir(stateDir, 0o700); err != nil {
				t.Fatal(err)
			}
			launcher := workerbin.LauncherDir(stateDir)
			cfg := config.Config{StateDir: stateDir, Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{}}}
			env := []string{"PATH=" + launcher + string(filepath.ListSeparator) + tools}
			reads, err := readTmux(cfg, env, func(string) string { return "" }, false, thisHost(), "", quietLogger())
			if !tc.bad {
				if err != nil || reads.tmuxPath != filepath.Join(tools, "tmux") {
					t.Fatalf("startup with a plain state directory resolved tmux to %q (%v)", reads.tmuxPath, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "the daemon's own PATH does not hold the daemon's launcher directory "+launcher) {
				t.Fatalf("startup with %q returned %v, want the launcher PATH refusal", stateDir, err)
			}
			if reads.tmuxPath != "" {
				t.Errorf("startup already resolved tmux to %q before refusing the path", reads.tmuxPath)
			}
		})
	}
}

func anotherUnixUser(t *testing.T) paneuser.Account {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatalf("read this process's groups: %v", err)
	}
	for uid := 1; uid < 1000; uid++ {
		found, err := user.LookupId(strconv.Itoa(uid))
		if err != nil {
			continue
		}
		gid, err := strconv.Atoi(found.Gid)
		switch {
		case err != nil, uid == os.Getuid(), gid == os.Getegid(), slices.Contains(groups, gid), !filepath.IsAbs(found.HomeDir):
			continue
		}
		return paneuser.Account{Name: found.Username, UID: uid, GID: gid, Home: found.HomeDir}
	}
	t.Fatal("this host has no system account outside this process's own groups to stand for a pane user")
	return paneuser.Account{}
}

func TestABootNotInThePaneUsersGroupIsRefused(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	path := "PATH=" + workerbin.LauncherDir(stateDir) + string(filepath.ListSeparator) + t.TempDir()
	sudo := filepath.Join(t.TempDir(), "sudo")
	if err := execfile.Write(sudo, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := anotherUnixUser(t)
	me, err := user.Current()
	if err != nil {
		t.Fatalf("read this process's own user: %v", err)
	}
	ownUser := "is the daemon's own user"
	if os.Getuid() == 0 {
		ownUser = "is root"
	}

	const token = "a3f9c2d17b8e4f6a0c5d9e2b7f1a4c8d"
	for _, tc := range []struct {
		name, paneUser string
		environ        []string
		says           []string
		absent         string
	}{
		{name: "a user this host has no account for", paneUser: "legion-pane-nobody-made",
			says: []string{`runtime.tmux.pane_user: this host has no user "legion-pane-nobody-made"`, "make the account and its own group first"}},
		{name: "a token pasted where the name goes", paneUser: token, absent: token,
			says: []string{"runtime.tmux.pane_user: this host has no user [a name that holds a token's run]", "make the account and its own group first"}},
		{name: "root", paneUser: "root",
			says: []string{"runtime.tmux.pane_user:", `the user "root" is root`, "reads every file on this host"}},
		{name: "the daemon's own user", paneUser: me.Username,
			says: []string{"runtime.tmux.pane_user:", ownUser}},
		{name: "no sudo to run a helper through", paneUser: other.Name,
			says: []string{"runtime.tmux.pane_user is " + other.Name, "no sudo on the daemon's PATH past its launcher directory", "LEGION_SUDO_PATH"}},
		{name: "a daemon outside the pane user's group", paneUser: other.Name, environ: []string{"LEGION_SUDO_PATH=" + sudo},
			says: []string{"runtime.tmux.pane_user is " + other.Name, "is not a member of that user's group", "gid " + strconv.Itoa(other.GID), "usermod -aG", "start the daemon again"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := config.Config{StateDir: stateDir, Runtime: config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneUser: tc.paneUser}}}

			_, err := readTmux(cfg, append([]string{path}, tc.environ...), func(string) string { return "" }, false, thisHost(), "", quietLogger())

			if err == nil {
				t.Fatalf("readTmux refused nothing for the pane user %s", tc.paneUser)
			}
			for _, want := range tc.says {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("readTmux = %q, want it to name %q", err, want)
				}
			}
			if tc.absent != "" && strings.Contains(err.Error(), tc.absent) {
				t.Errorf("readTmux = %q, want nothing of %q", err, tc.absent)
			}
		})
	}
}
