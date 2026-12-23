package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

type gitProgramKey struct {
	key, source string
	form        programForm
}

type programForm int

const (
	programPath programForm = iota
	shellCommand
	extURL
	hookDirectory
	autoGC
	remoteURL
	remoteHelper
)

const remoteHelperName = "v/helper"

var gitProgramKeys = []gitProgramKey{
	{"alias.run", "alias.txt", shellCommand},
	{"browser.b.cmd", "browser.txt", programPath},
	{"browser.b.path", "browser.txt", programPath},
	{"core.alternateRefsCommand", "core.txt", programPath},
	{"core.askPass", "core.txt", programPath},
	{"core.editor", "core.txt", programPath},
	{"core.fsmonitor", "core.txt", programPath},
	{"core.gitProxy", "core.txt", programPath},
	{"core.hooksPath", "core.txt", hookDirectory},
	{"core.pager", "core.txt", programPath},
	{"core.sshCommand", "core.txt", programPath},
	{"credential.helper", "credential.txt", programPath},
	{"credential.https://example.invalid.helper", "credential.txt", programPath},
	{"diff.external", "diff.txt", programPath},
	{"diff.d.command", "diff.txt", programPath},
	{"diff.d.textconv", "diff.txt", programPath},
	{"difftool.d.cmd", "difftool.txt", programPath},
	{"difftool.d.path", "difftool.txt", programPath},
	{"filter.f.clean", "filter.txt", programPath},
	{"filter.f.smudge", "filter.txt", programPath},
	{"gc.auto", "gc.txt", autoGC},
	{"gc.recentObjectsHook", "gc.txt", programPath},
	{"gpg.program", "gpg.txt", programPath},
	{"gpg.openpgp.program", "gpg.txt", programPath},
	{"gpg.x509.program", "gpg.txt", programPath},
	{"gpg.ssh.program", "gpg.txt", programPath},
	{"gpg.ssh.defaultKeyCommand", "gpg.txt", programPath},
	{"guitool.g.cmd", "guitool.txt", programPath},
	{"imap.tunnel", "imap.txt", programPath},
	{"instaweb.httpd", "instaweb.txt", programPath},
	{"interactive.diffFilter", "interactive.txt", programPath},
	{"man.m.cmd", "man.txt", programPath},
	{"man.m.path", "man.txt", programPath},
	{"merge.m.driver", "merge.txt", programPath},
	{"mergetool.m.cmd", "mergetool.txt", programPath},
	{"mergetool.m.path", "mergetool.txt", programPath},
	{"pager.pack-refs", "pager.txt", programPath},
	{"remote.promisor.pushurl", "remote.txt", extURL},
	{"remote.promisor.receivepack", "remote.txt", programPath},
	{"remote.promisor.uploadpack", "remote.txt", programPath},
	{"remote.promisor.url", "remote.txt", remoteURL},
	{"remote.promisor.vcs", "remote.txt", remoteHelper},
	{"sendemail.ccCmd", "sendemail.txt", programPath},
	{"sendemail.headerCmd", "sendemail.txt", programPath},
	{"sendemail.smtpServer", "sendemail.txt", programPath},
	{"sendemail.toCmd", "sendemail.txt", programPath},
	{"sequence.editor", "sequencer.txt", programPath},
	{"submodule.s.update", "submodule.txt", shellCommand},
	{"submodule.s.url", "submodule.txt", extURL},
	{"uploadpack.packObjectsHook", "uploadpack.txt", programPath},
	{"filter.f.process", "gitattributes.txt", programPath},
	{"sendemail.sendmailCmd", "git-send-email.txt", programPath},
	{"tar.t.command", "git-archive.txt", programPath},
	{"trailer.t.cmd", "git-interpret-trailers.txt", programPath},
	{"trailer.t.command", "git-interpret-trailers.txt", programPath},
	{"svn.authorsProg", "git-svn.txt", programPath},
}

// The launcher packs as PID 1 of the roles container, while the clone's own .git/config is on the
// issue's volume, which every role writes. So each row writes every key of gitProgramKeys into the
// configuration of a real repository where Location puts a workspace's clone, each naming a
// program of its own that leaves a marker, and gives that configuration a promisor remote, whose
// transport is the row's, and a loose ref under refs/jj that names an object the clone does not
// hold: a read of that object, which the pack makes, turns into a fetch through the remote. The
// row runs git with exactly the arguments, environment and directory PackRefsCommand answers, over
// the fixture's isolated environment less its GIT_ALLOW_PROTOCOL, which the roles container does
// not set: once with its standard output and standard error on a pipe, as the launcher runs it,
// and once on a pseudo-terminal the test opens, with TERM=xterm and with neither GIT_PAGER, which
// git takes over any pager the clone names, nor PAGER. After each run no marker is there. git
// 2.47.3 fetches nothing there: it writes that the ref does not point to a valid object, leaves it
// loose and exits 0, and the row judges the programs alone.
//
// Two runs after those show that the fixture reaches what the pack must not start, so no row
// passes on a fixture that no longer does: a read of the missing object under the same environment
// without the pack's starts the program of the row's transport, and the pack's own command less
// --no-pager starts pager.pack-refs on the pseudo-terminal.
func TestPackRefsCommandRunsNoProgramOfTheClone(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	for _, row := range []struct {
		name    string
		remote  func(t *testing.T, programs map[string]string) []string
		reaches string
	}{
		{"an ssh URL, through core.sshCommand", func(*testing.T, map[string]string) []string {
			return []string{"remote.promisor.url", "ssh://example.invalid/repo"}
		}, "core.sshCommand"},
		{"an https URL behind a proxy that names a user, through credential.helper", func(*testing.T, map[string]string) []string {
			return []string{"remote.promisor.url", "https://example.invalid/repo"}
		}, "credential.helper"},
		{"a file URL, through remote.<name>.uploadpack", func(t *testing.T, _ map[string]string) []string {
			return []string{"remote.promisor.url", "file://" + filepath.Join(t.TempDir(), "promisor")}
		}, "remote.promisor.uploadpack"},
		{"a git URL, through core.gitProxy", func(*testing.T, map[string]string) []string {
			return []string{"remote.promisor.url", "git://example.invalid/repo"}
		}, "core.gitProxy"},
		{"an ext URL, through the command it names", func(_ *testing.T, programs map[string]string) []string {
			return []string{"remote.promisor.url", "ext::" + programs["remote.promisor.url"]}
		}, "remote.promisor.url"},
		{"a helper remote.<name>.vcs names by a path under the clone", func(*testing.T, map[string]string) []string {
			return []string{"remote.promisor.url", "helper://example.invalid/repo", "remote.promisor.vcs", remoteHelperName}
		}, "remote.promisor.vcs"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ws, home := packLayout(t), t.TempDir()
			setup := fixturegit.Isolated(t, home)
			setup.Run(ws.Clone, fixturegit.InitWorkTree(ws.Clone, "")...)
			config, programs := plantPrograms(t, ws.Clone)
			config = slices.Concat([]string{
				"extensions.partialClone", "promisor",
				"remote.promisor.promisor", "true",
				"protocol.ext.allow", "always",
				"http.proxy", "http://user@" + testport.Refused(t),
				"gc.autoDetach", "false",
				"maintenance.autoDetach", "false",
			}, config, row.remote(t, programs))
			for i := 0; i < len(config); i += 2 {
				setup.Run(ws.Clone, "git", "config", config[i], config[i+1])
			}
			missing := strings.Repeat("1", 40)
			keep := filepath.Join(ws.Clone, ".git", "refs", "jj", "keep")
			if err := os.MkdirAll(keep, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(keep, missing), []byte(missing+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			args, env, dir, err := PackRefsCommand(ws)
			if err != nil {
				t.Fatal(err)
			}
			base := slices.DeleteFunc(fixtureenv.Isolated(home), func(entry string) bool {
				return strings.HasPrefix(entry, "GIT_ALLOW_PROTOCOL=")
			})
			launcher := fixturegit.Runner{TB: t, Env: base}
			said, _ := launcher.With(env...).Try(dir, append([]string{git}, args...)...)
			if ran := ranOf(t, programs); len(ran) > 0 {
				t.Fatalf("the pack with its standard output on a pipe ran what the clone's configuration names: %s; git printed:\n%s", strings.Join(ran, ", "), said)
			}
			terminal := slices.Concat(slices.DeleteFunc(slices.Clone(base), func(entry string) bool {
				key, _, _ := strings.Cut(entry, "=")
				return key == "GIT_PAGER" || key == "PAGER" || key == "TERM"
			}), env, []string{"TERM=xterm"})
			said = onTerminal(t, git, args, terminal, dir)
			if ran := ranOf(t, programs); len(ran) > 0 {
				t.Fatalf("the pack with its standard output on a pseudo-terminal ran what the clone's configuration names: %s; git printed:\n%s", strings.Join(ran, ", "), said)
			}

			read, _ := launcher.Try(dir, git, "cat-file", "-e", missing)
			if _, err := os.Stat(programs[row.reaches] + ".ran"); err != nil {
				t.Fatalf("a read of the missing object without the pack's environment did not run %s either (%v), so the fixture reaches no program through the row's transport; git printed:\n%s", row.reaches, err, read)
			}
			paged := onTerminal(t, git, slices.DeleteFunc(slices.Clone(args), func(arg string) bool { return arg == "--no-pager" }), terminal, dir)
			if _, err := os.Stat(programs["pager.pack-refs"] + ".ran"); err != nil {
				t.Fatalf("the pack's command less --no-pager on the pseudo-terminal did not run pager.pack-refs either (%v), so the run on it reaches no pager; git printed:\n%s", err, paged)
			}
		})
	}
}

func plantPrograms(t *testing.T, clone string) (config []string, programs map[string]string) {
	t.Helper()
	dir := t.TempDir()
	programs = map[string]string{}
	plant := func(name, path string) string {
		writeExecutable(t, path, "#!/bin/sh\nprintf '%s\\n' \"$*\" > '"+path+".ran'\nexit 1\n")
		programs[name] = path
		return path
	}
	for i, k := range gitProgramKeys {
		path := filepath.Join(dir, strconv.Itoa(i))
		switch k.form {
		case programPath:
			config = append(config, k.key, plant(k.key, path))
		case shellCommand:
			config = append(config, k.key, "!"+plant(k.key, path))
		case extURL:
			config = append(config, k.key, "ext::"+plant(k.key, path))
		case hookDirectory:
			for _, hook := range gitHooks {
				plant(k.key+"/"+hook, filepath.Join(path, hook))
			}
			config = append(config, k.key, path)
		case autoGC:
			config = append(config, k.key, "1")
		case remoteURL:
			plant(k.key, path)
		case remoteHelper:
			plant(k.key, filepath.Join(clone, "git-remote-"+remoteHelperName))
		default:
			t.Fatalf("%s (%s) has no form plantPrograms writes", k.key, k.source)
		}
	}
	return config, programs
}

func ranOf(t *testing.T, programs map[string]string) []string {
	t.Helper()
	var ran []string
	for _, name := range slices.Sorted(maps.Keys(programs)) {
		given, err := os.ReadFile(programs[name] + ".ran")
		switch {
		case err == nil:
			ran = append(ran, fmt.Sprintf("%s (given %q)", name, strings.TrimSpace(string(given))))
		case !errors.Is(err, fs.ErrNotExist):
			t.Fatal(err)
		}
	}
	return ran
}

func onTerminal(t *testing.T, git string, args, env []string, dir string) string {
	t.Helper()
	master, slave := openTerminal(t)
	var said bytes.Buffer
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(&said, master)
	}()
	cmd := exec.CommandContext(testwait.Context(t), git, args...)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = env, dir, slave, slave
	_ = cmd.Run()
	if err := slave.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the end of what git printed on the pseudo-terminal", copied)
	return said.String()
}

func openTerminal(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open a pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlock the pseudo-terminal: %v", err)
	}
	n, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("name the pseudo-terminal: %v", err)
	}
	slave, err = os.OpenFile("/dev/pts/"+strconv.FormatUint(uint64(n), 10), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open the slave of the pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	return master, slave
}
