package daemon

import (
	"bytes"
	"log/slog"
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

func TestTmuxGitHubBrokerRequiresExplicitOptIn(t *testing.T) {
	t.Parallel()
	cfg := config.Config{StateDir: t.TempDir(), Project: "demo"}
	client, binary, login, err := tmuxGitHubBroker(cfg, tmuxReads{
		environ: []string{"AGENT_SECRETS_URL=https://shell-broker.example"},
	}, quietLogger())
	if err != nil || client != nil || binary != "" || login != nil {
		t.Fatalf("inheriting AGENT_SECRETS_URL must not enable tmux GitHub enrollment: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(cfg.StateDir, "tmux-github-launcher.pem")); !os.IsNotExist(err) {
		t.Fatalf("boot without opt-in must not generate a launcher key: %v", err)
	}
}

func TestTmuxGitHubBrokerOptInAllowsTheDaemonAccount(t *testing.T) {
	t.Parallel()
	cfg := config.Config{StateDir: t.TempDir(), Project: "demo"}
	tools := t.TempDir()
	binary := filepath.Join(tools, "agent-secrets")
	if err := execfile.Write(binary, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	reads := tmuxReads{environ: []string{
		"PATH=" + tools,
		"AGENT_SECRETS_MACHINE_IDENTITY=metadata",
		"AGENT_SECRETS_MACHINE_AUDIENCE=https://broker.example",
		"LEGION_TMUX_GITHUB_BROKER_URL=https://broker.example",
	}}
	var firstKey []byte
	for _, name := range []string{"implicit daemon account", "explicit same Unix account"} {
		t.Run(name, func(t *testing.T) {
			if name == "explicit same Unix account" {
				reads.pane = paneUserOf(t, paneuser.Account{Name: "pane", UID: os.Geteuid(), GID: os.Getegid(), Home: t.TempDir()}, &answeringSwitch{})
			}
			client, tool, login, err := tmuxGitHubBroker(cfg, reads, quietLogger())
			if err != nil || client == nil || client.MachineLauncher == nil || tool != binary || login == nil {
				t.Fatalf("same-account launch could not configure broker enrollment: %v", err)
			}
			key, err := os.ReadFile(filepath.Join(cfg.StateDir, "tmux-github-launcher.pem"))
			if err != nil || len(key) == 0 {
				t.Fatalf("launcher did not retain the key Cipher must pin: %v", err)
			}
			if firstKey != nil && !bytes.Equal(firstKey, key) {
				t.Fatal("the same daemon booted with a different launcher key")
			}
			firstKey = key
		})
	}
}

func TestTmuxGitHubBrokerUsesOnlyTheOptInOrigin(t *testing.T) {
	t.Parallel()
	cfg := config.Config{StateDir: t.TempDir(), Project: "demo"}
	tools := t.TempDir()
	binary := filepath.Join(tools, "agent-secrets")
	if err := execfile.Write(binary, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	reads := tmuxReads{
		pane: paneUserOf(t, paneuser.Account{Name: "pane", UID: os.Geteuid() + 1, GID: os.Getegid(), Home: t.TempDir()}, &answeringSwitch{}),
		environ: []string{
			"PATH=" + tools,
			"AGENT_SECRETS_URL=https://shell-broker.example",
			"AGENT_SECRETS_MACHINE_IDENTITY=metadata",
			"AGENT_SECRETS_MACHINE_AUDIENCE=https://broker.example",
			"LEGION_TMUX_GITHUB_BROKER_URL=https://broker.example/",
		},
	}
	var bootLog bytes.Buffer
	client, agentSecrets, login, err := tmuxGitHubBroker(cfg, reads, slog.New(slog.NewTextHandler(&bootLog, nil)))
	if err != nil || client == nil || client.URL != "https://broker.example" || agentSecrets != binary || login == nil {
		t.Fatalf("the opt-in origin did not configure the tmux broker: %v", err)
	}
	if !strings.Contains(bootLog.String(), "BROKER_TMUX_LAUNCHER_THUMBPRINT=") {
		t.Fatalf("tmux boot did not report the public launcher pin: %s", &bootLog)
	}
}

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
	// nothing of the three. Both are refused, and only the first is named in the reason. The
	// first also holds a tmux, which the row that passes needs: boot resolves the daemon's tmux
	// from this same PATH (resolveTmux), and the refusal names gh, git and jj alone.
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

				_, err := readTmux(cfg, environ, func(string) string { return "" }, false, thisHost(), quietLogger())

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

// anotherUnixUser is an account of this host that a deployment could name as its pane user: not
// root, not the daemon's own, and whose own group this process is not a member of, which is
// what the last row below is about. It is the first system account (uid 1 to 999) that
// qualifies, `daemon` or `bin` on a Linux host: os/user looks a name or an id up and lists
// nothing, so the rows read the ids themselves.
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

// Boot under a `runtime.tmux` that names a pane user refuses a daemon that is not a member of
// that user's own group: everything the panes read is given that group, and a process may give a
// file away only to a group it is itself in, so such a daemon would write every launch secret
// where no pane could read it. The refusal names the group and says to start the daemon again
// after the usermod, since a process keeps the groups it was started with.
//
// The rows before it are the rest of what boot reads of that one key: a user this host has no
// account for, a user that may run no pane at all, and a host with no sudo to run a helper
// through. `legion config check` makes every one of them, since it runs this same read.
func TestABootNotInThePaneUsersGroupIsRefused(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	// A PATH led by the launcher directory, as every boot of this runtime is held to, and with
	// nothing else on it: the sudo of the last row is the one LEGION_SUDO_PATH names, so the row
	// reads the same refusal on a host that has a sudo of its own and on one that has none.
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
	// A test process that is root is the root of the second row as well, and reads that row's
	// refusal for its own user: a daemon that is root may give its panes no user at all.
	ownUser := "is the daemon's own user"
	if os.Getuid() == 0 {
		ownUser = "is root"
	}

	// A lower-case hex token fits the loader's grammar of a user name, so it reaches the lookup,
	// whose refusal must not print it.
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

			_, err := readTmux(cfg, append([]string{path}, tc.environ...), func(string) string { return "" }, false, thisHost(), quietLogger())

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
