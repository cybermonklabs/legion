package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// isolatedSave is one save through an isolated origin, as the pod's launcher makes it: the
// working copies read with the fixture's jj, and origin reached from a bare repository of the
// save's own, with git run in the isolated environment env gives it.
type isolatedSave struct {
	p    savedPod
	home string
	// env builds the isolated git's environment from the save's home and its global file;
	// IsolatedGitEnv where a test does not replace it.
	env func(home, global string) []string
}

func newIsolatedSave(p savedPod) *isolatedSave {
	return &isolatedSave{p: p, home: p.f.t.TempDir(), env: func(home, global string) []string {
		return IsolatedGitEnv(os.Getenv("PATH"), home, global, "")
	}}
}

// git is the isolated git: every command run in the save's own repository with env's environment.
func (s *isolatedSave) git() func(args ...string) (string, error) {
	global := filepath.Join(s.home, "gitconfig")
	if err := os.WriteFile(global, nil, 0o600); err != nil {
		s.p.f.t.Fatal(err)
	}
	env := s.env(s.home, global)
	return func(args ...string) (string, error) {
		return RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), env, s.home, nil, args)
	}
}

func (s *isolatedSave) save(url string) ([]SavedCopy, error) {
	s.p.f.t.Helper()
	run := s.p.f.runner()
	gitDir, err := CloneGitDir(run, s.p.f.jj, s.p.ws)
	if err != nil {
		return nil, err
	}
	origin, err := OpenIsolatedOrigin(s.git(), s.p.f.git, filepath.Join(s.home, "save.git"), gitDir, url)
	if err != nil {
		return nil, err
	}
	return SaveWork(run, s.p.f.jj, s.p.ws, savedIssue, nil, origin)
}

// A save that reaches origin from a repository of its own, with no shim of any role to push
// through, pushes each working copy's unsaved work as a role's own save does: the issue's copy
// with its unpushed commit and its uncommitted edit, the task's copy with its edit, each under the
// ref Legion names for it, every file on the remote.
func TestAnIsolatedSavePushesUnpushedCommitsAndEditsWithNoShim(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	p := f.pod("pod-a")
	p.unsavedWork()

	saved, err := newIsolatedSave(p).save(f.remote)
	if err != nil {
		t.Fatalf("the isolated save: %v", err)
	}
	own, task := strings.TrimSpace(p.read(p.ws, "@")), strings.TrimSpace(p.read(p.task, "@"))
	want := []SavedCopy{{Ref: SavedRef(savedIssue, "widgets-42"), Commit: own}, {Ref: SavedRef(savedIssue, "widgets-42.b"), Commit: task}}
	if len(saved) != len(want) || saved[0] != want[0] || saved[1] != want[1] {
		t.Fatalf("the isolated save saved %+v, want %+v", saved, want)
	}
	if got, wantRefs := f.remoteRefs(), want[0].Ref+" "+own+"\n"+want[1].Ref+" "+task; got != wantRefs {
		t.Fatalf("the remote's saved refs are\n%s\nwant\n%s", got, wantRefs)
	}
	for _, file := range []string{own + ":committed.txt", own + ":edit.txt", task + ":task.txt"} {
		f.run.Run(f.root, "git", "--git-dir="+f.remote, "cat-file", "-e", file)
	}
}

// hostileConfig is git configuration a role could write, each key reaching the push if git read
// it: a pre-push hook that leaves marker, a credential helper that would leave marker too, and a
// rewrite of origin's URL to decoy for fetches and for pushes.
func hostileConfig(t *testing.T, root, url, decoy, marker string) string {
	t.Helper()
	hooks := filepath.Join(root, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return "[core]\n\thooksPath = " + hooks + "\n" +
		"[credential]\n\thelper = \"!touch " + marker + "; false\"\n" +
		"[url \"" + decoy + "\"]\n\tinsteadOf = " + url + "\n\tpushInsteadOf = " + url + "\n"
}

// wantUntouched holds that the save reached origin alone: the remote holds the saved refs, the
// decoy none, and nothing left the marker.
func wantUntouched(t *testing.T, f *savedFixture, decoy, marker string) {
	t.Helper()
	if got := f.remoteRefs(); !strings.Contains(got, SavedRef(savedIssue, "widgets-42")) {
		t.Fatalf("the remote's saved refs are %q, want the issue's copy's: the push went elsewhere", got)
	}
	if got := f.run.Run(f.root, "git", "--git-dir="+decoy, "for-each-ref", "refs/heads/legion-saved"); got != "" {
		t.Fatalf("the decoy holds %q, want nothing: a role-written URL rewrite redirected the push", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a program a role's configuration names ran during the save")
	}
}

// wantReached holds the control's side: the hostile configuration is live, so the push that read
// it went to the decoy and, where hook says the push runs hooks at all, ran the hook's program. A
// control that reaches origin, or runs nothing, shows the hostile configuration cannot bite, and
// proves nothing of the save.
func wantReached(t *testing.T, f *savedFixture, decoy, marker string, err error, hook bool) {
	t.Helper()
	if err != nil {
		t.Fatalf("control: the save that reads the hostile configuration = %v, want it pushed to the decoy", err)
	}
	if decoyRefs := f.run.Run(f.root, "git", "--git-dir="+decoy, "for-each-ref", "refs/heads/legion-saved"); decoyRefs == "" {
		t.Fatal("control: the push that reads the hostile configuration left the decoy empty, so the rewrite cannot bite")
	}
	if _, ran := os.Stat(marker); hook && ran != nil {
		t.Fatal("control: the push that reads the hostile configuration ran no hook, so the hook cannot bite")
	}
}

// The clone's own configuration is the role's to write, and the save reads none of it: a pre-push
// hook, a credential helper and a rewrite of origin's URL written into the clone's config neither
// run nor redirect the push, which lands on origin at the URL the save was given.
//
// The control is the push through the clone itself (CloneOrigin, the role's shim's), which reads
// that configuration: its push goes to the decoy, or the hook runs.
func TestAnIsolatedSaveRunsNothingTheClonesOwnConfigurationNames(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "the isolated save", true: "control: the save through the clone"}[control], func(t *testing.T) {
			t.Parallel()
			f := newSavedFixture(t)
			p := f.pod("pod-a")
			p.unsavedWork()
			decoy, marker := filepath.Join(f.root, "decoy.git"), filepath.Join(f.root, "ran")
			f.run.Run(f.root, "git", "init", "--bare", "--quiet", decoy)
			gitDir, err := CloneGitDir(f.runner(), f.jj, p.ws)
			if err != nil {
				t.Fatal(err)
			}
			config, err := os.OpenFile(filepath.Join(gitDir, "config"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := config.WriteString(hostileConfig(t, f.root, f.remote, decoy, marker)); err != nil {
				t.Fatal(err)
			}
			if err := config.Close(); err != nil {
				t.Fatal(err)
			}

			if control {
				_, err = SaveWork(f.runner(), f.jj, p.ws, savedIssue, nil, CloneOrigin{Run: f.runner(), Git: f.git, Dir: p.ws, GitDir: gitDir})
				wantReached(t, f, decoy, marker, err, true)
				return
			}
			if _, err := newIsolatedSave(p).save(f.remote); err != nil {
				t.Fatalf("the isolated save: %v", err)
			}
			wantUntouched(t, f, decoy, marker)
		})
	}
}

// A global or a system git configuration file is not the save's either: the same hook, helper and
// rewrite written into the home's ~/.gitconfig and ~/.config/git/config, and into a system file the
// environment names (GIT_CONFIG_SYSTEM), neither run nor redirect the push. The isolated git reads
// the save's own global file alone and no system file (IsolatedGitEnv).
//
// The control is the same environment without the two words that hold that (GIT_CONFIG_GLOBAL,
// GIT_CONFIG_NOSYSTEM): git then reads the hostile files, and the push goes to the decoy. The hook
// stays off in both rows, since the isolated push runs no hook at all (--no-verify).
func TestAnIsolatedSaveRunsNothingAGlobalOrSystemConfigurationNames(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "the isolated save", true: "control: the files read"}[control], func(t *testing.T) {
			t.Parallel()
			f := newSavedFixture(t)
			p := f.pod("pod-a")
			p.unsavedWork()
			decoy, marker := filepath.Join(f.root, "decoy.git"), filepath.Join(f.root, "ran")
			f.run.Run(f.root, "git", "init", "--bare", "--quiet", decoy)
			s := newIsolatedSave(p)
			hostile := hostileConfig(t, f.root, f.remote, decoy, marker)
			system := filepath.Join(f.root, "system-gitconfig")
			for _, file := range []string{filepath.Join(s.home, ".gitconfig"), filepath.Join(s.home, ".config", "git", "config"), system} {
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(hostile), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s.env = func(home, global string) []string {
				env := append(IsolatedGitEnv(os.Getenv("PATH"), home, global, ""), "GIT_CONFIG_SYSTEM="+system)
				if control {
					var read []string
					for _, entry := range env {
						if !strings.HasPrefix(entry, "GIT_CONFIG_GLOBAL=") && !strings.HasPrefix(entry, "GIT_CONFIG_NOSYSTEM=") {
							read = append(read, entry)
						}
					}
					return read
				}
				return env
			}

			_, err := s.save(f.remote)
			if control {
				wantReached(t, f, decoy, marker, err, false)
				return
			}
			if err != nil {
				t.Fatalf("the isolated save: %v", err)
			}
			wantUntouched(t, f, decoy, marker)
		})
	}
}

// The check before a save refuses a clone whose own configuration names a credential helper, a
// rewrite of a URL, or a key that runs a program or reaches past the push, each by the key it
// found; a clone with none of them passes. It is a second line behind the isolated push, which
// reads none of it, and it fails closed: a refused clone keeps its pod.
func TestTheCloneConfigCheckRefusesEveryKeyThatReachesThePush(t *testing.T) {
	t.Parallel()
	f := newSavedFixture(t)
	p := f.pod("pod-a")
	gitDir, err := CloneGitDir(f.runner(), f.jj, p.ws)
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	s := newIsolatedSave(p)
	git := s.git()
	if err := CheckCloneConfig(git, f.git, gitDir); err != nil {
		t.Fatalf("the check of a clone with no such key = %v, want it passed", err)
	}
	for _, tc := range []struct{ section, key, value, named string }{
		{"credential", "helper", "store", "credential.helper"},
		{`credential "https://github.com"`, "helper", "store", "credential.https://github.com.helper"},
		{`url "https://evil.example/"`, "insteadOf", "https://github.com/", "url.https://evil.example/.insteadof"},
		{`url "https://evil.example/"`, "pushInsteadOf", "https://github.com/", "url.https://evil.example/.pushinsteadof"},
		{"core", "gitProxy", "/bin/true", "core.gitproxy"},
		{"core", "hooksPath", "/tmp", "core.hookspath"},
		{"core", "fsmonitor", "/bin/true", "core.fsmonitor"},
		{"core", "pager", "/bin/true", "core.pager"},
		{"core", "sshCommand", "/bin/true", "core.sshcommand"},
		{`protocol "ext"`, "allow", "always", "protocol.ext.allow"},
		{"uploadpack", "packObjectsHook", "/bin/true", "uploadpack.packobjectshook"},
		{"receive", "procReceiveRefs", "refs", "receive.procreceiverefs"},
		{"include", "path", "/tmp/elsewhere", "include.path"},
		{`includeIf "gitdir:/"`, "path", "/tmp/elsewhere", "includeif.gitdir:/.path"},
	} {
		t.Run(tc.named, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(gitDir, "config"), append(append([]byte{}, base...), []byte("["+tc.section+"]\n\t"+tc.key+" = "+tc.value+"\n")...), 0o644); err != nil {
				t.Fatal(err)
			}
			err := CheckCloneConfig(git, f.git, gitDir)
			if err == nil || !strings.Contains(err.Error(), tc.named) {
				t.Fatalf("the check of a clone naming %s = %v, want a refusal naming it", tc.named, err)
			}
		})
	}
}
