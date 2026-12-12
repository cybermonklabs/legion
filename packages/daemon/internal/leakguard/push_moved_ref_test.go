package leakguard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// checkedPush is the pre-push hook's order: every check, then one source reread.
func checkedPush(t *testing.T, guard *Guard, req PushRequest) error {
	t.Helper()
	if err := guard.Push(bound(t), req); err != nil {
		return err
	}
	return guard.RecheckPushRefs(bound(t), req)
}

// A source that moves while the shared check reads the push is refused on every path the guard
// takes, with no rules, to a private and to a public destination. The refusal names the source as
// a setup failure names it, bounded (shownText), the object it named when checked and the one it
// names now, and says nothing was sent and to push again. A branch whose name is longer than that
// bound is shown cut, not whole. A source git's push matches no ref for, HEAD, moves when the check
// makes a ref that git's push then matches it to, a weak one (refs/remotes/HEAD/HEAD) included.
func TestPushRefMovedDuringSharedCheck(t *testing.T) {
	for _, tc := range []struct {
		name string
		ref  string
		// made is the ref the check moves or makes, ref where it is empty.
		made       string
		rules      bool
		visibility Visibility
		cut        bool
	}{
		{"no rules", "refs/heads/main", "", false, Public, false},
		{"private destination", "refs/heads/main", "", true, Private, false},
		{"public destination", "refs/heads/main", "", true, Public, false},
		{"a branch name past the shown bound", "refs/heads/" + strings.Repeat("a-long-branch-name-", 12), "", false, Public, true},
		{"HEAD, which gains a remote-tracking ref refs/remotes/HEAD/HEAD", "HEAD", "refs/remotes/HEAD/HEAD", false, Public, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cut && shownText(tc.ref) == tc.ref {
				t.Fatalf("shownText shows the %d-byte source whole, so this row no longer tests the cut; give it a source past shownText's bound", len(tc.ref))
			}
			made := tc.made
			if made == "" {
				made = tc.ref
			}
			root, repo, remote := t.TempDir(), t.TempDir(), t.TempDir()
			git := fixturegit.Isolated(t, t.TempDir())
			git.Run(repo, fixturegit.InitWorkTree("", "main")...)
			git.Run(remote, fixturegit.InitBare("", "main")...)
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "checked")
			checked := git.Run(repo, "git", "rev-parse", "HEAD")
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "later")
			later := git.Run(repo, "git", "rev-parse", "HEAD")
			git.Run(repo, "git", "update-ref", "refs/heads/main", checked)
			git.Run(repo, "git", "update-ref", tc.ref, checked)
			check := leakguardtest.Write(t, root, fmt.Sprintf("cat >/dev/null\ngit update-ref %s %s\n", made, later))
			env := fixtureenv.Isolated(t.TempDir())
			if tc.rules {
				env = withRules(t, env)
			}
			guard := New(Options{Check: check, Env: env, Visibility: answers(tc.visibility, nil), RoleState: t.TempDir()})
			url := remote
			if tc.visibility == Private {
				url = "https://github.com/example/repo.git"
			}
			err := checkedPush(t, guard, PushRequest{Dir: repo, Remote: "origin", URL: url, Updates: []Update{{LocalRef: tc.ref, LocalSHA: checked, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}}})
			if err == nil {
				t.Fatal("moved source was cleared")
			}
			if want := shownText(tc.ref) + " was " + checked + " and now names " + later + "; nothing was sent; push again"; !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lacks %q", err, want)
			}
			if tc.cut && strings.Contains(err.Error(), tc.ref) {
				t.Errorf("error %q holds the source %q whole, past the shown bound", err, tc.ref)
			}
		})
	}
}

// The reread of each source after the checks, as git's push resolves it: a ref that still names
// the checked object clears; a deletion is not read, even outside a repository; a full or
// abbreviated object name clears, the full one beside a refs/<object name> ref at another commit,
// which git's push does not match; a name a branch and a remote-tracking ref match, a strong and a
// weak match, reads the branch, the one git's push sends, and clears; a ref that no longer exists,
// a name two strong refs match and a name two weak ones match, which git's push refuses as
// ambiguous, refuse as a setup failure. The two weak matches are refs/remotes/pair and
// refs/remotes/pair/HEAD, which no ref update makes together, since the one's name is a directory
// of the other's, but which git reads from a packed-refs file that holds both.
func TestPushRereadsEachSourceShape(t *testing.T) {
	repo := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(repo, fixturegit.InitWorkTree("", "main")...)
	git.Run(repo, "git", "commit", "--allow-empty", "-qm", "other")
	other := git.Run(repo, "git", "rev-parse", "HEAD")
	git.Run(repo, "git", "commit", "--allow-empty", "-qm", "checked")
	sha := git.Run(repo, "git", "rev-parse", "HEAD")
	git.Run(repo, "git", "update-ref", "refs/"+sha, other)
	git.Run(repo, "git", "update-ref", "refs/heads/twice", sha)
	git.Run(repo, "git", "update-ref", "refs/tags/twice", sha)
	git.Run(repo, "git", "update-ref", "refs/heads/both", sha)
	git.Run(repo, "git", "update-ref", "refs/remotes/both", other)
	if err := os.WriteFile(filepath.Join(repo, ".git", "packed-refs"), []byte("# pack-refs with: peeled fully-peeled sorted \n"+sha+" refs/remotes/pair\n"+sha+" refs/remotes/pair/HEAD\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard := New(Options{Check: leakguardtest.Write(t, t.TempDir(), passes), Env: fixtureenv.Isolated(t.TempDir())})
	for _, tc := range []struct {
		name, ref, oid  string
		failure, noRepo bool
	}{
		{"unmoved ref", "refs/heads/main", sha, false, false},
		{"deleted ref", "refs/heads/missing", noSHA, false, true},
		{"object name beside refs/<object name>", sha, sha, false, false},
		{"abbreviated object name", sha[:12], sha, false, false},
		{"name a strong and a weak ref match, where the strong one decides", "both", sha, false, false},
		{"missing ref", "refs/heads/missing", sha, true, false},
		{"name two strong refs match", "twice", sha, true, false},
		{"name two weak refs match", "pair", sha, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := repo
			if tc.noRepo {
				dir = t.TempDir()
			}
			err := checkedPush(t, guard, PushRequest{Dir: dir, Remote: "origin", URL: "https://example.invalid/repo", Updates: []Update{{LocalRef: tc.ref, LocalSHA: tc.oid, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}}})
			if tc.failure {
				setupFailure(t, err)
			} else if err != nil {
				t.Fatalf("push refused: %v", err)
			}
		})
	}
}

func TestPushAnnotatedTagRecheckedAsObject(t *testing.T) {
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			repo := t.TempDir()
			git := fixturegit.Isolated(t, t.TempDir())
			git.Run(repo, fixturegit.InitWorkTree("", "main")...)
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "commit")
			git.Run(repo, "git", "tag", "-am", "first tag", "first")
			checked := git.Run(repo, "git", "rev-parse", "refs/tags/first")
			git.Run(repo, "git", "tag", "-am", "second tag", "second")
			later := git.Run(repo, "git", "rev-parse", "refs/tags/second")
			script := passes
			if moved {
				script = fmt.Sprintf("cat >/dev/null\ngit update-ref refs/tags/first %s\n", later)
			}
			guard := New(Options{Check: leakguardtest.Write(t, t.TempDir(), script), Env: fixtureenv.Isolated(t.TempDir())})
			err := checkedPush(t, guard, PushRequest{Dir: repo, Remote: "origin", URL: "https://example.invalid/repo", Updates: []Update{{LocalRef: "refs/tags/first", LocalSHA: checked, RemoteRef: "refs/tags/first", RemoteSHA: noSHA}}})
			if moved {
				if err == nil || !strings.Contains(err.Error(), checked) || !strings.Contains(err.Error(), later) {
					t.Errorf("moved tag: got %v, want refusal naming both tag objects", err)
				}
			} else if err != nil {
				t.Errorf("unchanged tag refused: %v", err)
			}
		})
	}
}
