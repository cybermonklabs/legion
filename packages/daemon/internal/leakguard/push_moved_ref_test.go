package leakguard

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
// weak match, reads the branch, the one git's push sends, and clears. Each source the reread
// refuses is a setup failure that names the source and its cause: a ref that no longer exists,
// which no ref matches and which names no object, by the object read that failed; a name two
// strong refs match and a name two weak ones match, which git's push refuses as ambiguous, by the
// words that the source matches more than one ref. The two weak matches are refs/remotes/pair and
// refs/remotes/pair/HEAD, which no ref update makes together, since the one's name is a directory
// of the other's, but which git reads from a packed-refs file that holds both
// (fixturegit.PackTwoWeakRefs). A git that does not read that file, as with the reftable ref
// store, matches no ref to that name, and the cause tells that refusal from the ambiguity.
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
	fixturegit.PackTwoWeakRefs(t, repo, "pair", sha, sha)
	guard := New(Options{Check: leakguardtest.Write(t, t.TempDir(), passes), Env: fixtureenv.Isolated(t.TempDir())})
	for _, tc := range []struct {
		name, ref, oid string
		// cause is the start of the failure under the setup failure the reread refuses the source
		// as, and "" for a source it clears.
		cause  string
		noRepo bool
	}{
		{"unmoved ref", "refs/heads/main", sha, "", false},
		{"deleted ref", "refs/heads/missing", noSHA, "", true},
		{"object name beside refs/<object name>", sha, sha, "", false},
		{"abbreviated object name", sha[:12], sha, "", false},
		{"name a strong and a weak ref match, where the strong one decides", "both", sha, "", false},
		{"missing ref", "refs/heads/missing", sha, "git rev-parse exited 1", false},
		{"name two strong refs match", "twice", sha, "the source matches more than one ref", false},
		{"name two weak refs match", "pair", sha, "the source matches more than one ref", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := repo
			if tc.noRepo {
				dir = t.TempDir()
			}
			err := checkedPush(t, guard, PushRequest{Dir: dir, Remote: "origin", URL: "https://example.invalid/repo", Updates: []Update{{LocalRef: tc.ref, LocalSHA: tc.oid, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}}})
			if tc.cause == "" {
				if err != nil {
					t.Fatalf("push refused: %v", err)
				}
				return
			}
			failed := setupFailure(t, err)
			if want := "the source ref " + tc.ref + " could not be reread"; failed.Why != want || failed.Err == nil || !strings.HasPrefix(failed.Err.Error(), tc.cause) {
				t.Errorf("got %v, want the setup failure %q caused by %q", err, want, tc.cause)
			}
		})
	}
}

// The refs a push's sources can match are read by one git: by name for a few sources, the names
// on its standard input, and by one listing of every ref, with no name, for many
// (pushSourcePatternLimit), which a git first on the guard's PATH records; and either read keeps
// exactly the refs that exist among those a source can match, among them a source w's one weak
// match refs/remotes/w, a source pair's two weak matches refs/remotes/pair and
// refs/remotes/pair/HEAD, and a source notes/n's one strong match refs/notes/n, and neither
// refs/tags/x/y, which a read of the name refs/tags/x lists for a source x, nor a ref no source
// can match, refs/heads/other. Through the reread, a push of 4,000 tags by their short names
// clears where none moved; its last tag, moved, is refused; and a last source two strong refs
// match, refs/heads/both and refs/tags/both, is refused as ambiguous, which a read that left
// either out would miss, since each of them names the checked object.
func TestPushRereadsTheSourcesOfAPushOfFewOrManyRefs(t *testing.T) {
	repo := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(repo, fixturegit.InitWorkTree("", "main")...)
	git.Run(repo, "git", "commit", "--allow-empty", "-qm", "earlier")
	earlier := git.Run(repo, "git", "rev-parse", "HEAD")
	git.Run(repo, "git", "commit", "--allow-empty", "-qm", "checked")
	sha := git.Run(repo, "git", "rev-parse", "HEAD")
	var create strings.Builder
	for _, ref := range []string{"refs/heads/both", "refs/tags/both", "refs/remotes/w", "refs/notes/n", "refs/tags/x/y", "refs/heads/other"} {
		fmt.Fprintf(&create, "create %s %s\n", ref, sha)
	}
	tags := make([]Update, 4000)
	want := map[string]string{"refs/heads/both": sha, "refs/tags/both": sha, "refs/remotes/w": sha, "refs/notes/n": sha, "refs/remotes/pair": sha, "refs/remotes/pair/HEAD": sha}
	for i := range tags {
		name := fmt.Sprintf("t%d", i)
		fmt.Fprintf(&create, "create refs/tags/%s %s\n", name, sha)
		tags[i] = Update{LocalRef: name, LocalSHA: sha, RemoteRef: "refs/tags/" + name, RemoteSHA: noSHA}
		want["refs/tags/"+name] = sha
	}
	update := exec.Command("git", "update-ref", "--stdin")
	update.Dir, update.Env, update.Stdin = repo, git.Env, strings.NewReader(create.String())
	if out, err := update.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref --stdin of the refs: %v\n%s", err, out)
	}
	fixturegit.PackTwoWeakRefs(t, repo, "pair", sha, sha)
	bin, record := t.TempDir(), t.TempDir()
	argvFile, stdinFile := filepath.Join(record, "argv"), filepath.Join(record, "stdin")
	writeProgram(t, bin, "git", `git=`+shQuote(fixturegit.CompiledGit(t))+` argv=`+shQuote(argvFile)+` stdin=`+shQuote(stdinFile)+`
case " $* " in
*" for-each-ref "*)
	printf '%s\n' "$*" >>"$argv"
	: >"$stdin"
	case " $* " in *" --stdin "*)
		cat >"$stdin"
		exec "$git" "$@" <"$stdin"
	esac
esac
exec "$git" "$@"
`)
	guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(bin))})
	pushOf := func(source string) Update {
		return Update{LocalRef: source, LocalSHA: sha, RemoteRef: "refs/heads/" + source, RemoteSHA: noSHA}
	}
	x, w, pair, n, both := pushOf("x"), pushOf("w"), pushOf("pair"), pushOf("notes/n"), pushOf("both")
	const listing = "for-each-ref --format=%(objectname) %(refname)"
	for _, tc := range []struct {
		name    string
		updates []Update
		many    bool
		want    map[string]string
	}{
		{"a few sources, read by name", []Update{tags[0], x, w, pair, n, both}, false, map[string]string{"refs/tags/t0": sha, "refs/remotes/w": sha, "refs/notes/n": sha, "refs/remotes/pair": sha, "refs/remotes/pair/HEAD": sha, "refs/heads/both": sha, "refs/tags/both": sha}},
		{"many sources, read by one listing", append(slices.Clone(tags), x, w, pair, n, both), true, want},
	} {
		names, _ := pushSourceRefNames(tc.updates)
		if (len(names) > pushSourcePatternLimit) != tc.many {
			t.Fatalf("%s: %d names against the limit of %d", tc.name, len(names), pushSourcePatternLimit)
		}
		if err := os.RemoveAll(argvFile); err != nil {
			t.Fatal(err)
		}
		got, err := guard.pushSourceRefs(bound(t), repo, tc.updates)
		if err != nil || !maps.Equal(got, tc.want) {
			var extra []string
			for ref := range got {
				if _, ok := tc.want[ref]; !ok {
					extra = append(extra, ref)
				}
			}
			t.Errorf("%s: read %d refs (%v), want the %d that exist; of those read, no source can match %q", tc.name, len(got), err, len(tc.want), extra)
		}
		read := func(path string) string {
			t.Helper()
			text, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			return string(text)
		}
		argv, stdin := read(argvFile), read(stdinFile)
		wantArgv, wantStdin := listing+"\n", ""
		if !tc.many {
			wantArgv, wantStdin = listing+" --stdin\n", strings.Join(names, "\n")+"\n"
		}
		if !strings.HasSuffix(argv, wantArgv) || strings.Count(argv, "\n") != 1 || stdin != wantStdin {
			t.Errorf("%s: git ran %q with standard input %q; want one for-each-ref ending %q, with standard input %q", tc.name, argv, stdin, wantArgv, wantStdin)
		}
	}
	push := func(updates []Update) error {
		return guard.RecheckPushRefs(bound(t), PushRequest{Dir: repo, Remote: "origin", URL: "https://example.invalid/repo", Updates: updates})
	}
	if err := push(tags); err != nil {
		t.Errorf("a push of 4,000 unmoved tags: %v, want it cleared", err)
	}
	moved := slices.Clone(tags)
	moved[len(moved)-1].LocalSHA = earlier
	if refused := refusal(t, push(moved)); refused.By != byMovedRef || !slices.Contains(refused.Lines, "t3999 was "+earlier+" and now names "+sha+"; nothing was sent; push again") {
		t.Errorf("the last tag moved: got %v, want the moved-ref refusal naming t3999", refused)
	}
	if failed := setupFailure(t, push(append(slices.Clone(tags), both))); failed.Why != "the source ref both could not be reread" || failed.Err == nil || failed.Err.Error() != "the source matches more than one ref" {
		t.Errorf("a last source two strong refs match: got %v, want the setup failure for an ambiguous source", failed)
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
