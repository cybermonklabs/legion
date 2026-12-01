package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// The init container's sweep (RemoveStaleGitLocks) reads the clone through the same walk as the
// launcher's (GitLocksOf), so an entry whose gitdir it cannot read is decided the same way: a
// sibling's is passed over without a line and fails nothing, even one it may not open at all,
// and the workspace's own — the entry its .git names — is a line naming the entry and the cause,
// its locks left, while every other lock of the clone is removed and the provisioning goes on.
func TestRemoveStaleGitLocksSweepsPastAnUnreadableWorktreeEntry(t *testing.T) {
	t.Parallel()
	located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
	if err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(located.Clone, ".git")
	own := filepath.Join(gitDir, "worktrees", "infra-1")
	sibling := filepath.Join(gitDir, "worktrees", "infra-2")
	for _, dir := range []string{own, sibling, located.Dir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(located.Dir, ".git"), "gitdir: "+own+"\n")
	gitdir := filepath.Join(own, "gitdir")
	if err := syscall.Mkfifo(gitdir, 0o600); err != nil {
		t.Fatal(err)
	}
	siblingGitdir := filepath.Join(sibling, "gitdir")
	write(siblingGitdir, filepath.Join(filepath.Dir(located.Dir), "infra-2", ".git")+"\n")
	if err := os.Chmod(siblingGitdir, 0); err != nil {
		t.Fatal(err)
	}
	if file, err := os.Open(siblingGitdir); err == nil {
		_ = file.Close()
		t.Fatalf("%s is readable at mode 000, so this row would prove nothing (is the test running as root?)", siblingGitdir)
	}
	stale := filepath.Join(gitDir, "index.lock")
	entryLock := filepath.Join(own, "index.lock")
	write(stale, "stale")
	write(entryLock, "stale")

	var lines []string
	if err := RemoveStaleGitLocks(located, time.Now(), func(line string) { lines = append(lines, line) }); err != nil {
		t.Fatalf("the sweep failed the provisioning: %v", err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("the sweep left %s (%v); its lines:\n%s", stale, err, strings.Join(lines, "\n"))
	}
	if _, err := os.Lstat(entryLock); err != nil {
		t.Fatalf("the sweep removed %s, under an entry it could not read (%v); its lines:\n%s", entryLock, err, strings.Join(lines, "\n"))
	}
	want := "swept only the git directory of the workspace " + located.Dir + "'s clone: the git worktree entry " +
		own + ", which " + filepath.Join(located.Dir, ".git") + " names, cannot be read: " + gitdir + " is a fifo"
	if len(lines) != 2 || lines[1] != want {
		t.Fatalf("the sweep wrote:\n%s\nwant a removal line, then:\n%s", strings.Join(lines, "\n"), want)
	}
	if strings.Contains(strings.Join(lines, "\n"), sibling) {
		t.Fatalf("the sweep wrote a line naming the sibling entry it skips:\n%s", strings.Join(lines, "\n"))
	}
}

// When no entry's gitdir names the workspace and its .git names no entry it can take (case B of
// gitWorktreeEntries' table), or names a sibling's entry whose gitdir names that sibling (case D),
// the init container's sweep removes the git directory's locks, keeps every entry's, writes one
// line saying why and fails nothing. The .git only chooses that line: the sibling it names keeps
// its lock.
func TestRemoveStaleGitLocksSaysWhyNoEntryIsTheWorkspaces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		pointer func(sibling string) string
		why     func(dir, sibling string) string
	}{
		{
			name:    "a .git that names no entry (B)",
			pointer: func(string) string { return "ref: refs/heads/main\n" },
			why: func(dir, _ string) string {
				return "no git worktree entry's gitdir names the workspace " + dir + ", and its .git, which would name its entry, names none: " +
					dir + "/.git names no git worktree: \"ref: refs/heads/main\\n\""
			},
		},
		{
			name:    "a .git that names a sibling's entry (D)",
			pointer: func(sibling string) string { return "gitdir: " + sibling + "\n" },
			why: func(dir, sibling string) string {
				return "no git worktree entry's gitdir names the workspace " + dir + ", not even that of the entry " + sibling + ", which its .git names"
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
			if err != nil {
				t.Fatal(err)
			}
			gitDir := filepath.Join(located.Clone, ".git")
			own := filepath.Join(gitDir, "worktrees", "infra-1")
			sibling := filepath.Join(gitDir, "worktrees", "infra-2")
			for _, dir := range []string{own, sibling, located.Dir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, content string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// The workspace's own entry has no gitdir, so no entry's names the workspace.
			write(filepath.Join(sibling, "gitdir"), filepath.Join(filepath.Dir(located.Dir), "infra-2", ".git")+"\n")
			write(filepath.Join(located.Dir, ".git"), row.pointer(sibling))
			stale := filepath.Join(gitDir, "index.lock")
			kept := []string{filepath.Join(own, "index.lock"), filepath.Join(sibling, "index.lock")}
			for _, path := range append([]string{stale}, kept...) {
				write(path, "stale")
			}

			var lines []string
			if err := RemoveStaleGitLocks(located, time.Now(), func(line string) { lines = append(lines, line) }); err != nil {
				t.Fatalf("the sweep failed the provisioning: %v", err)
			}
			if _, err := os.Lstat(stale); !os.IsNotExist(err) {
				t.Fatalf("the sweep left %s (%v); its lines:\n%s", stale, err, strings.Join(lines, "\n"))
			}
			for _, path := range kept {
				if _, err := os.Lstat(path); err != nil {
					t.Fatalf("the sweep removed %s, under an entry whose gitdir names no workspace of its own (%v); its lines:\n%s", path, err, strings.Join(lines, "\n"))
				}
			}
			want := "swept only the git directory of the workspace " + located.Dir + "'s clone: " + row.why(located.Dir, sibling)
			if len(lines) != 2 || lines[1] != want {
				t.Fatalf("the sweep wrote:\n%s\nwant a removal line, then:\n%s", strings.Join(lines, "\n"), want)
			}
		})
	}
}

// The init container sweeps before it provisions anything, so on a fresh disk there is no clone
// and no workspace: the last row of gitWorktreeEntries' table, which has no locks and writes no
// line, rather than a line every new pod would write about a workspace not yet made.
func TestRemoveStaleGitLocksSaysNothingOfADiskWithNoClone(t *testing.T) {
	t.Parallel()
	located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := RemoveStaleGitLocks(located, time.Now(), func(line string) { lines = append(lines, line) }); err != nil {
		t.Fatalf("the sweep failed the provisioning: %v", err)
	}
	if len(lines) != 0 {
		t.Fatalf("the sweep of a disk with no clone wrote:\n%s", strings.Join(lines, "\n"))
	}
}

// A first attempt the kubelet retries can leave a clone and no workspace yet: killed after it made
// the clone and before it added the workspace. The retry's sweep removes the clone's locks, and
// writes no line saying it swept only the git directory: the workspace's .git cannot be read only
// because the workspace is not made yet (the row above the last of gitWorktreeEntries' table).
func TestRemoveStaleGitLocksSaysNothingOfAWorkspaceNotYetMade(t *testing.T) {
	t.Parallel()
	located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
	if err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(located.Clone, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(gitDir, "index.lock")
	if err := os.WriteFile(stale, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := RemoveStaleGitLocks(located, time.Now(), func(line string) { lines = append(lines, line) }); err != nil {
		t.Fatalf("the sweep failed the provisioning: %v", err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("the sweep left %s (%v); its lines:\n%s", stale, err, strings.Join(lines, "\n"))
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "removed the stale git lock "+stale) {
		t.Fatalf("the sweep of a clone whose workspace is not made yet wrote:\n%s\nwant its removal line alone", strings.Join(lines, "\n"))
	}
}

// A git killed while it wrote packed-refs leaves packed-refs.new beside it, and every later write
// of packed-refs then fails on it (`unable to create file …/packed-refs.new: File exists`). The
// init container's sweep removes one as it removes a lock, with the same line; a ref named
// refs/heads/packed-refs.new is a ref, and it stays. One the sweep cannot remove fails the
// provisioning with an error naming it, as a lock does.
func TestRemoveStaleGitLocksRemovesALeftPackedRefsNew(t *testing.T) {
	t.Parallel()
	clone := func(t *testing.T) (located Workspace, left, ref string) {
		t.Helper()
		located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
		if err != nil {
			t.Fatal(err)
		}
		gitDir := filepath.Join(located.Clone, ".git")
		heads := filepath.Join(gitDir, "refs", "heads")
		if err := os.MkdirAll(heads, 0o755); err != nil {
			t.Fatal(err)
		}
		left, ref = filepath.Join(gitDir, "packed-refs.new"), filepath.Join(heads, "packed-refs.new")
		if err := os.WriteFile(left, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ref, []byte(strings.Repeat("1", 40)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return located, left, ref
	}

	located, left, ref := clone(t)
	var lines []string
	if err := RemoveStaleGitLocks(located, time.Now(), func(line string) { lines = append(lines, line) }); err != nil {
		t.Fatalf("the sweep failed the provisioning: %v", err)
	}
	if _, err := os.Lstat(left); !os.IsNotExist(err) {
		t.Fatalf("the sweep left %s (%v); its lines:\n%s", left, err, strings.Join(lines, "\n"))
	}
	if _, err := os.Lstat(ref); err != nil {
		t.Fatalf("the sweep removed the ref %s (%v); its lines:\n%s", ref, err, strings.Join(lines, "\n"))
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "removed the stale git lock "+left+",") {
		t.Fatalf("the sweep wrote:\n%s\nwant the removal line of %s alone", strings.Join(lines, "\n"), left)
	}

	t.Run("one it cannot remove fails the provisioning naming it", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root removes a file from a directory it may not write, so no removal fails here")
		}
		located, left, _ := clone(t)
		gitDir := filepath.Dir(left)
		if err := os.Chmod(gitDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(gitDir, 0o755) })
		err := RemoveStaleGitLocks(located, time.Now(), func(string) {})
		if err == nil || !strings.Contains(err.Error(), "remove the stale git lock "+left) {
			t.Fatalf("a packed-refs.new the sweep could not remove answered %v, want an error naming it", err)
		}
	})
}

// A git killed while it wrote packed-refs leaves packed-refs.new beside it, and every later write
// of packed-refs then fails on it, the prune of a fetch into the repository cache among them. The
// cache's sweep before that fetch removes one at the top of the bare repository as it removes a
// lock, at any age and with the same line, and git then writes packed-refs again; a ref named
// refs/heads/packed-refs.new is a ref, and it stays. One the sweep cannot remove fails the fetch
// with an error naming it, as a lock does.
func TestRemoveStaleCacheLocksRemovesALeftPackedRefsNew(t *testing.T) {
	t.Parallel()
	cache := func(t *testing.T) (setup fixturegit.Runner, gitDir, left, commit string) {
		t.Helper()
		root := t.TempDir()
		setup = fixturegit.Isolated(t, filepath.Join(root, "home"))
		gitDir = filepath.Join(root, "widgets.git")
		setup.Run(root, fixturegit.InitBare(gitDir, "main")...)
		// The runner gives git no standard input, so mktree writes the empty tree.
		tree := setup.Run(gitDir, "git", "mktree")
		commit = setup.Run(gitDir, "git", "commit-tree", "-m", "base", tree)
		for _, ref := range []string{"refs/heads/main", "refs/heads/packed-refs.new"} {
			setup.Run(gitDir, "git", "update-ref", ref, commit)
		}
		left = filepath.Join(gitDir, "packed-refs.new")
		if err := os.WriteFile(left, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return setup, gitDir, left, commit
	}

	setup, gitDir, left, commit := cache(t)
	if said, err := setup.Try(gitDir, "git", "pack-refs", "--all"); err == nil || !strings.Contains(said, "packed-refs.new: File exists") {
		t.Fatalf("git pack-refs beside the left %s answered %v:\n%s\nwant it refused on that file", left, err, said)
	}
	var lines []string
	if err := RemoveStaleCacheLocks(gitDir, time.Now(), func(line string) { lines = append(lines, line) }); err != nil {
		t.Fatalf("the cache's sweep failed: %v", err)
	}
	if _, err := os.Lstat(left); !os.IsNotExist(err) {
		t.Fatalf("the cache's sweep left %s (%v); its lines:\n%s", left, err, strings.Join(lines, "\n"))
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "removed the stale git lock "+left+",") {
		t.Fatalf("the cache's sweep wrote:\n%s\nwant the removal line of %s alone", strings.Join(lines, "\n"), left)
	}
	if at := setup.Run(gitDir, "git", "rev-parse", "--verify", "refs/heads/packed-refs.new"); at != commit {
		t.Fatalf("after the cache's sweep the ref refs/heads/packed-refs.new stands at %q, want %s", at, commit)
	}
	setup.Run(gitDir, "git", "pack-refs", "--all")

	t.Run("one it cannot remove fails the fetch naming it", func(t *testing.T) {
		t.Parallel()
		if os.Geteuid() == 0 {
			t.Skip("root removes a file from a directory it may not write, so no removal fails here")
		}
		_, gitDir, left, _ := cache(t)
		if err := os.Chmod(gitDir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(gitDir, 0o755) })
		err := RemoveStaleCacheLocks(gitDir, time.Now(), func(string) {})
		if err == nil || !strings.Contains(err.Error(), "remove the stale git lock "+left) {
			t.Fatalf("a packed-refs.new the cache's sweep could not remove answered %v, want an error naming it", err)
		}
	})

	// The walk descends into no link, and the read of packed-refs.new follows the walk's rule: a
	// gitDir that is itself a symlink has nothing removed through it, neither a lock nor the
	// packed-refs.new of the directory the link names, and that is no error.
	t.Run("a gitDir that is a symlink has nothing removed through it", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		named := filepath.Join(root, "elsewhere")
		if err := os.Mkdir(named, 0o755); err != nil {
			t.Fatal(err)
		}
		kept := []string{filepath.Join(named, "HEAD.lock"), filepath.Join(named, "packed-refs.new")}
		for _, path := range kept {
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		link := filepath.Join(root, "widgets.git")
		if err := os.Symlink(named, link); err != nil {
			t.Fatal(err)
		}
		var lines []string
		if err := RemoveStaleCacheLocks(link, time.Now(), func(line string) { lines = append(lines, line) }); err != nil {
			t.Fatalf("the cache's sweep of %s, a symlink, failed: %v", link, err)
		}
		for _, path := range kept {
			if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
				t.Errorf("the cache's sweep of %s, a symlink, did not leave %s in place (%v); its lines:\n%s", link, path, err, strings.Join(lines, "\n"))
			}
		}
		if len(lines) != 0 {
			t.Errorf("the cache's sweep of %s, a symlink, wrote:\n%s\nwant no line", link, strings.Join(lines, "\n"))
		}
	})
}

// packLayout is a workspace and its clone where Location puts them, each a directory, with the
// clone's .git one: the layout the guard holds the launcher's pack to.
func packLayout(t *testing.T) Workspace {
	t.Helper()
	located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(located.Clone, ".git"), located.Dir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return located
}

// linkedAside moves path aside and leaves a symlink to it in its place, as a role that can write
// the volume could, and answers the link.
func linkedAside(t *testing.T, path string) string {
	t.Helper()
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, path); err != nil {
		t.Fatal(err)
	}
	return path
}

// PackRefsCommand, the launcher's pack of the loose refs under refs/jj, answers its command only
// once the layout guard holds the workspace and its clone to the layout, and a clone's .git to a
// directory git made: a symlink at any of them is refused before anything is answered, so no pack
// runs in a directory a role pointed it at. A sound layout answers the arguments after the
// program, the environment git runs in (no configuration of the system's or the user's, and no
// lazy fetch), and the clone.
func TestPackRefsCommandRefusesASymlinkedLayout(t *testing.T) {
	t.Parallel()

	t.Run("a sound layout answers the command", func(t *testing.T) {
		t.Parallel()
		ws := packLayout(t)
		args, env, dir, err := PackRefsCommand(ws)
		if err != nil {
			t.Fatal(err)
		}
		wantArgs := []string{"--git-dir=" + filepath.Join(ws.Clone, ".git"), "--no-pager", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "pack-refs", "--include", "refs/jj/*"}
		wantEnv := []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1"}
		if !slices.Equal(args, wantArgs) || !slices.Equal(env, wantEnv) || dir != ws.Clone {
			t.Fatalf("PackRefsCommand = %q, %q, %q; want %q, %q, %q", args, env, dir, wantArgs, wantEnv, ws.Clone)
		}
		// The environment is the caller's to append to: a change to it reaches no later command.
		env[0] = "GIT_CONFIG_GLOBAL=" + filepath.Join(t.TempDir(), "gitconfig")
		if _, again, _, err := PackRefsCommand(ws); err != nil || !slices.Equal(again, wantEnv) {
			t.Fatalf("PackRefsCommand after a caller changed its environment answered %q (%v), want %q", again, err, wantEnv)
		}
	})

	for name, plant := range map[string]func(*testing.T, Workspace) string{
		"a clone that is a symlink":     func(t *testing.T, ws Workspace) string { return linkedAside(t, ws.Clone) },
		"a workspace that is a symlink": func(t *testing.T, ws Workspace) string { return linkedAside(t, ws.Dir) },
		"a .git that is a symlink":      func(t *testing.T, ws Workspace) string { return linkedAside(t, filepath.Join(ws.Clone, ".git")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := packLayout(t)
			link := plant(t, ws)
			args, env, dir, err := PackRefsCommand(ws)
			if err == nil || !strings.Contains(err.Error(), link+" is a symlink") {
				t.Fatalf("PackRefsCommand over %s answered %v, want a refusal naming the link", link, err)
			}
			if args != nil || env != nil || dir != "" {
				t.Fatalf("a refused PackRefsCommand answered %q, %q, %q beside its refusal", args, env, dir)
			}
		})
	}

	t.Run("no workspace at all", func(t *testing.T) {
		t.Parallel()
		if _, _, _, err := PackRefsCommand(Workspace{}); err == nil {
			t.Fatal("PackRefsCommand answered a command for no workspace, which no guard held")
		}
	})
}

// The launcher packs as PID 1 of the roles container, while the clone's own .git/config is on the
// issue's volume, which every role writes. A remote that configuration marks as a promisor turns a
// read of an object the clone lacks into a fetch through that remote, and the pack reads the
// object each ref it packs names. So in each row the configuration points a promisor remote at a
// program, through a setting of its own, and a ref under refs/jj names an object the clone does
// not hold. The row runs git with exactly the arguments, environment and directory
// PackRefsCommand answers, over the fixture's isolated environment less its GIT_ALLOW_PROTOCOL,
// which the roles container does not set, so git's default lets ssh and https through and the
// clone's own protocol.ext.allow lets ext, and requires that the program did not run. git 2.47.3
// fetches nothing there: it writes that the ref does not point to a valid object, leaves it loose
// and exits 0, and the row judges the program alone. A read of that object under the same
// environment without the pack's then runs the program, so no row passes on a fixture that no
// longer reaches it.
func TestPackRefsCommandRunsNoProgramOfTheClone(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	// The program writes the arguments it was given to a file beside itself.
	const script = "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$0.ran\"\nexit 1\n"
	for _, row := range []struct {
		name string
		// config is the settings, each a key and its value, that point the promisor remote at
		// program.
		config func(t *testing.T, program string) []string
	}{
		{"the ssh command of an ssh URL", func(t *testing.T, program string) []string {
			return []string{"remote.promisor.url", "ssh://example.invalid/repo", "core.sshCommand", program}
		}},
		{"the credential helper of a proxy that names a user", func(t *testing.T, program string) []string {
			return []string{"remote.promisor.url", "https://example.invalid/repo", "http.proxy", "http://user@" + testport.Refused(t), "credential.helper", program}
		}},
		{"the upload-pack of a local URL", func(t *testing.T, program string) []string {
			return []string{"remote.promisor.url", "file://" + filepath.Join(t.TempDir(), "promisor"), "remote.promisor.uploadpack", program}
		}},
		{"the command of an ext URL the clone allows", func(t *testing.T, program string) []string {
			return []string{"remote.promisor.url", "ext::" + program, "protocol.ext.allow", "always"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ws, home := packLayout(t), t.TempDir()
			setup := fixturegit.Isolated(t, home)
			setup.Run(ws.Clone, fixturegit.InitWorkTree(ws.Clone, "")...)
			program := filepath.Join(t.TempDir(), "program")
			if err := execfile.Write(program, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			config := append([]string{"extensions.partialClone", "promisor", "remote.promisor.promisor", "true"}, row.config(t, program)...)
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
			launcher := fixturegit.Runner{TB: t, Env: slices.DeleteFunc(fixtureenv.Isolated(home), func(entry string) bool {
				return strings.HasPrefix(entry, "GIT_ALLOW_PROTOCOL=")
			})}
			said, _ := launcher.With(env...).Try(dir, append([]string{git}, args...)...)
			if ran, err := os.ReadFile(program + ".ran"); !os.IsNotExist(err) {
				t.Fatalf("the pack ran the program the clone's configuration names (given %q, %v); git printed:\n%s", ran, err, said)
			}

			read, _ := launcher.Try(dir, git, "cat-file", "-e", missing)
			if _, err := os.Stat(program + ".ran"); err != nil {
				t.Fatalf("a read of the missing object without the pack's environment ran no program either (%v), so the fixture reaches none; git printed:\n%s", err, read)
			}
		})
	}
}

// PackLeftoversOf, where the launcher reads the files a stopped pack can have left, answers the
// clone's top-level packed-refs.lock and packed-refs.new and every lock under refs/jj, and nothing
// else: no other lock of the clone, no ref, no packed-refs.new that is a directory. It answers
// them only once the layout guard holds the workspace and its clone to the layout, and refuses a
// .git, .git/refs or .git/refs/jj that is a symlink before anything is answered, so no removal
// follows a link a role put there to the locks of a directory outside the clone.
func TestPackLeftoversOfRefusesASymlinkedLayout(t *testing.T) {
	t.Parallel()
	// plant writes an empty file at each of names under the clone's .git, with the directories
	// above it, and answers their paths.
	plant := func(t *testing.T, ws Workspace, names ...string) []string {
		t.Helper()
		paths := make([]string, len(names))
		for i, name := range names {
			paths[i] = filepath.Join(ws.Clone, ".git", filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(paths[i]), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(paths[i], nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return paths
	}

	t.Run("a sound layout answers the files a pack can leave", func(t *testing.T) {
		t.Parallel()
		ws := packLayout(t)
		// In the order it answers them: the two top-level files, then refs/jj as WalkDir reads it.
		want := plant(t, ws, "packed-refs.lock", "packed-refs.new", "refs/jj/b.lock", "refs/jj/keep/a.lock")
		plant(t, ws, "index.lock", "refs/heads/main.lock", "refs/heads/packed-refs.new", "refs/jj/keep/c")
		got, err := PackLeftoversOf(ws)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("PackLeftoversOf = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("a missing refs or refs/jj and a packed-refs.new that is a directory answer nothing", func(t *testing.T) {
		t.Parallel()
		ws := packLayout(t)
		gitDir := filepath.Join(ws.Clone, ".git")
		if err := os.Mkdir(filepath.Join(gitDir, "packed-refs.new"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got, err := PackLeftoversOf(ws); err != nil || got != nil {
			t.Fatalf("PackLeftoversOf with no .git/refs = %q, %v; want nothing and no error", got, err)
		}
		plant(t, ws, "refs/heads/main.lock")
		if got, err := PackLeftoversOf(ws); err != nil || got != nil {
			t.Fatalf("PackLeftoversOf with no .git/refs/jj = %q, %v; want nothing and no error", got, err)
		}
	})

	for name, linked := range map[string]func(Workspace) string{
		"a clone that is a symlink":        func(ws Workspace) string { return ws.Clone },
		"a workspace that is a symlink":    func(ws Workspace) string { return ws.Dir },
		"a .git that is a symlink":         func(ws Workspace) string { return filepath.Join(ws.Clone, ".git") },
		"a .git/refs that is a symlink":    func(ws Workspace) string { return filepath.Join(ws.Clone, ".git", "refs") },
		"a .git/refs/jj that is a symlink": func(ws Workspace) string { return filepath.Join(ws.Clone, ".git", "refs", "jj") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ws := packLayout(t)
			// Files the link then names, each of which a walk through it would answer.
			plant(t, ws, "packed-refs.lock", "refs/jj/keep/a.lock")
			link := linkedAside(t, linked(ws))
			got, err := PackLeftoversOf(ws)
			if err == nil || !strings.Contains(err.Error(), link+" is a symlink") {
				t.Fatalf("PackLeftoversOf over %s answered %v, want a refusal naming the link", link, err)
			}
			if got != nil {
				t.Fatalf("a refused PackLeftoversOf answered %q beside its refusal", got)
			}
		})
	}

	t.Run("no workspace at all", func(t *testing.T) {
		t.Parallel()
		if _, err := PackLeftoversOf(Workspace{}); err == nil {
			t.Fatal("PackLeftoversOf answered files for no workspace, which no guard held")
		}
	})
}
