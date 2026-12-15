package leakguard

import (
	"errors"
	"fmt"
	"io/fs"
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
// weak match, reads the branch, the one git's push sends, and clears; and a full name git names to
// the hook, a branch's, a tag's or a remote-tracking ref's, clears beside a ref at another commit
// whose name is that full name under refs/, refs/tags/ or refs/heads/, since git's native transport
// sends the named ref's object and a remote helper refuses such a push itself, while the branch
// moved is refused. Each source the reread refuses as a setup failure names the source and its
// cause: a ref that no longer exists, which no ref matches and which names no object, by the
// object read that failed; a name two strong refs match and a name two weak ones match, which
// git's push refuses as ambiguous, by the words that the source matches more than one ref. The two
// weak matches are refs/remotes/pair and refs/remotes/pair/HEAD, which no ref update makes
// together, since the one's name is a directory of the other's, but which git reads from a
// packed-refs file that holds both (fixturegit.PackTwoWeakRefs). A git that does not read that
// file, as with the reftable ref store, matches no ref to that name, and the cause tells that
// refusal from the ambiguity.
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
	for _, ref := range []string{"refs/heads/a", "refs/heads/b", "refs/heads/c", "refs/tags/d", "refs/remotes/o/e"} {
		git.Run(repo, "git", "update-ref", ref, sha)
	}
	for _, ref := range []string{"refs/heads/refs/heads/a", "refs/tags/refs/heads/b", "refs/refs/heads/c", "refs/tags/refs/tags/d", "refs/heads/refs/remotes/o/e"} {
		git.Run(repo, "git", "update-ref", ref, other)
	}
	fixturegit.PackTwoWeakRefs(t, repo, "pair", sha, sha)
	guard := New(Options{Check: leakguardtest.Write(t, t.TempDir(), passes), Env: fixtureenv.Isolated(t.TempDir())})
	for _, tc := range []struct {
		name, ref, oid string
		// cause is the start of the failure under the setup failure the reread refuses the source
		// as, and "" for a source it clears or refuses as moved.
		cause  string
		noRepo bool
		moved  bool
	}{
		{"unmoved ref", "refs/heads/main", sha, "", false, false},
		{"deleted ref", "refs/heads/missing", noSHA, "", true, false},
		{"object name beside refs/<object name>", sha, sha, "", false, false},
		{"abbreviated object name", sha[:12], sha, "", false, false},
		{"name a strong and a weak ref match, where the strong one decides", "both", sha, "", false, false},
		{"missing ref", "refs/heads/missing", sha, "git rev-parse exited 1", false, false},
		{"name two strong refs match", "twice", sha, "the source matches more than one ref", false, false},
		{"name two weak refs match", "pair", sha, "the source matches more than one ref", false, false},
		{"a branch's full name beside refs/heads/<that name> at another commit", "refs/heads/a", sha, "", false, false},
		{"a branch's full name beside refs/tags/<that name> at another commit", "refs/heads/b", sha, "", false, false},
		{"a branch's full name beside refs/<that name> at another commit", "refs/heads/c", sha, "", false, false},
		{"a tag's full name beside refs/tags/<that name> at another commit", "refs/tags/d", sha, "", false, false},
		{"a remote-tracking ref's full name beside refs/heads/<that name> at another commit", "refs/remotes/o/e", sha, "", false, false},
		{"a moved branch's full name beside refs/heads/<that name>", "refs/heads/a", other, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := repo
			if tc.noRepo {
				dir = t.TempDir()
			}
			err := checkedPush(t, guard, PushRequest{Dir: dir, Remote: "origin", URL: "https://example.invalid/repo", Updates: []Update{{LocalRef: tc.ref, LocalSHA: tc.oid, RemoteRef: "refs/heads/main", RemoteSHA: noSHA}}})
			if tc.moved {
				if refused := refusal(t, err); refused.By != byMovedRef {
					t.Errorf("got %v, want the moved-ref refusal", err)
				}
				return
			}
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

// A source that names a path relative to the directory git push ran in, HEAD:./f, is read from
// that directory, GIT_PREFIX, where the push's transport sends the object git resolved for the
// hook, and from the top of the work tree where a helper may be handed the name and resolve it
// again there. The repository holds sub/f and a top-level f with other contents, and the hook was
// named sub/f. These clear: a local path, an scp-like host:path, file://, ssh://, git+ssh://,
// ssh+git://, git://, ext:: and fd::; ext:: from a remote whose remote.<name>.vcs names hg, since
// the helper a URL names wins; a remote whose remote.<name>.vcs names ext; the remote .vcs whose
// last key, from `git -c`, names ext; the empty name to a local path, which takes no helper from
// remote..vcs, the .vcs remote's key; and a remote whose name begins with '/' or holds a newline,
// for which git reads no remote.<name>.vcs, the first with one in the repository's file. These
// read the top-level f and refuse the push as moved, as every push does with no GIT_PREFIX:
// http(s)://; another helper's <helper>::<address>, a digit-led one included, as git's
// is_urlschemechar allows; a <scheme>:// git does not take natively, a digit-led one and SSH:// in
// capitals included; and a remote whose remote.<name>.vcs names a helper, in the repository's
// file, also where GIT_CONFIG names a file without it, which git's push does not read, or in the
// command line's scope, from `git -c` (GIT_CONFIG_PARAMETERS) or a GIT_CONFIG_COUNT block, a remote
// a/b whose name holds '/' after its first character included, the remote .vcs, whose helper git
// also reads from remote..vcs, with hg read last after ext in either order of its two keys, an
// empty value, in the file or from `git -c`, which runs the helper git-remote-, and the empty name
// over HTTP, with remote..vcs naming ext. A read of the push's configuration that fails refuses
// the push as a setup failure.
func TestPushRereadsARelativeSourceWhereItsTransportSendsIt(t *testing.T) {
	repo := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(repo, fixturegit.InitWorkTree("", "main")...)
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{filepath.Join(repo, "sub", "f"): "sub\n", filepath.Join(repo, "f"): "top\n"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git.Run(repo, "git", "add", "-A")
	git.Run(repo, "git", "commit", "-qm", "files")
	git.Run(repo, "git", "config", "remote.hg.vcs", "hg")
	git.Run(repo, "git", "config", "remote.viaext.vcs", "ext")
	git.Run(repo, "git", "config", "remote./srv/r.vcs", "hg")
	git.Run(repo, "git", "config", "remote.a/b.vcs", "hg")
	git.Run(repo, "git", "config", "remote..vcs", "hg")
	git.Run(repo, "git", "config", "remote.empty.vcs", "")
	sub, top := git.Run(repo, "git", "rev-parse", "HEAD:sub/f"), git.Run(repo, "git", "rev-parse", "HEAD:f")
	push := PushRequest{Dir: repo, Updates: []Update{{LocalRef: "HEAD:./f", LocalSHA: sub, RemoteRef: "refs/tags/blob", RemoteSHA: noSHA}}}
	local := filepath.Join(t.TempDir(), "dst.git")
	for _, tc := range []struct {
		remote, url string
		// env is the hook's environment beyond the guard's own: GIT_PREFIX=sub/, as git gives
		// the hook of a push run in sub/, unless a row says otherwise.
		env []string
		// sends is whether the transport sends sub/f, the object git resolved in sub/.
		sends bool
	}{
		{remote: "origin", url: local, sends: true},
		{remote: "origin", url: "host.example.invalid:o/r.git", sends: true},
		{remote: "origin", url: "file:///srv/r.git", sends: true},
		{remote: "origin", url: "ssh://host.example.invalid/o/r.git", sends: true},
		{remote: "origin", url: "git+ssh://host.example.invalid/o/r.git", sends: true},
		{remote: "origin", url: "ssh+git://host.example.invalid/o/r.git", sends: true},
		{remote: "origin", url: "git://host.example.invalid/o/r.git", sends: true},
		{remote: "origin", url: "ext::git %s /srv/r.git", sends: true},
		{remote: "origin", url: "fd::3", sends: true},
		{remote: "hg", url: "ext::git %s /srv/r.git", sends: true},
		{remote: "viaext", url: "git %s /srv/r.git", sends: true},
		{remote: "/srv/r", url: "/srv/r", sends: true},
		{remote: "or\nigin", url: local, sends: true},
		{remote: "origin", url: "https://host.example.invalid/o/r.git"},
		{remote: "origin", url: "http://host.example.invalid/o/r.git"},
		{remote: "origin", url: "hg::https://host.example.invalid/o/r"},
		{remote: "origin", url: "0x::https://host.example.invalid/o/r.git"},
		{remote: "origin", url: "1foo://host.example.invalid/o/r.git"},
		{remote: "origin", url: "SSH://host.example.invalid/o/r.git"},
		{remote: "hg", url: "/srv/r"},
		{remote: "a/b", url: local},
		{remote: ".vcs", url: local},
		{remote: ".vcs", url: local, env: []string{"GIT_PREFIX=sub/", "GIT_CONFIG_PARAMETERS='remote..vcs.vcs'='ext'"}, sends: true},
		{remote: ".vcs", url: local, env: []string{"GIT_PREFIX=sub/", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=remote..vcs.vcs", "GIT_CONFIG_VALUE_0=ext", "GIT_CONFIG_KEY_1=remote..vcs", "GIT_CONFIG_VALUE_1=hg"}},
		{remote: ".vcs", url: local, env: []string{"GIT_PREFIX=sub/", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=remote..vcs", "GIT_CONFIG_VALUE_0=ext", "GIT_CONFIG_KEY_1=remote..vcs.vcs", "GIT_CONFIG_VALUE_1=hg"}},
		{remote: "empty", url: local},
		{remote: "", url: local, sends: true},
		{remote: "", url: "https://host.example.invalid/o/r.git", env: []string{"GIT_PREFIX=sub/", "GIT_CONFIG_PARAMETERS='remote..vcs'='ext'"}},
		{remote: "origin", url: local, env: []string{"GIT_PREFIX=sub/", "GIT_CONFIG_PARAMETERS='remote.origin.vcs'=''"}},
		{remote: "hg", url: "/srv/r", env: []string{"GIT_PREFIX=sub/", "GIT_CONFIG=" + os.DevNull}},
		{remote: "origin", url: local, env: []string{"GIT_PREFIX=sub/", "GIT_CONFIG_PARAMETERS='remote.origin.vcs'='hg'"}},
		{remote: "origin", url: local, env: []string{"GIT_PREFIX=sub/", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=remote.origin.vcs", "GIT_CONFIG_VALUE_0=hg"}},
		{remote: "origin", url: local, env: []string{}},
	} {
		env := tc.env
		if env == nil {
			env = []string{"GIT_PREFIX=sub/"}
		}
		t.Run(fmt.Sprintf("%s %s %q", tc.remote, tc.url, env), func(t *testing.T) {
			guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), env...)})
			req := push
			req.Remote, req.URL = tc.remote, tc.url
			err := guard.RecheckPushRefs(bound(t), req)
			if tc.sends {
				if err != nil {
					t.Errorf("a push whose transport sends sub/f: %v, want it cleared", err)
				}
				return
			}
			if refused := refusal(t, err); refused.By != byMovedRef || len(refused.Lines) != 1 || !strings.Contains(refused.Lines[0], top) {
				t.Errorf("a push that reads HEAD:./f at the top: got %v, want the moved-ref refusal naming the top-level f %s", refused, top)
			}
		})
	}
	failing := t.TempDir()
	writeProgram(t, failing, "git", `case " $* " in *" config "*)
	echo 'fatal: this read fails' >&2
	exit 128
esac
exec `+shQuote(fixturegit.CompiledGit(t))+` "$@"
`)
	guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(failing), "GIT_PREFIX=sub/")})
	req := push
	req.Remote, req.URL = "origin", local
	if failed := setupFailure(t, guard.RecheckPushRefs(bound(t), req)); failed.Why != "the remote's helper could not be read" || failed.Err == nil {
		t.Errorf("a reread whose read of the push's configuration fails: got %v, want the setup failure that says so, with git's error", failed)
	}
}

// The refs a push's sources can match are read by one git for the whole reread: by the names it
// is given for at most pushSourcePatternLimit names, and by one listing of every ref, given no
// name, for more. A git first on the guard's PATH records each git the guard starts
// (recordingGit), and the names each read was given are held to the ones git's rules for an
// abbreviated name give, written out here: for a short source s, refs/tags/s, refs/heads/s,
// refs/remotes/s and refs/remotes/s/HEAD. Exactly the limit's count of names is read by name, and
// one more by a listing. Either read keeps exactly the refs that exist among those a source can
// match: a source w's one weak match refs/remotes/w, a source pair's two weak matches
// refs/remotes/pair and refs/remotes/pair/HEAD and a source notes/n's one strong match
// refs/notes/n among them, and neither refs/tags/x/y, which a read of the name refs/tags/x lists
// for a source x, nor a ref no source can match, refs/heads/other. Through the reread, a push of
// 4,000 tags by their short names clears where none moved, with one git; its last tag, moved, is
// refused; a last source two strong refs match, refs/heads/both and refs/tags/both, is refused as
// ambiguous, which a read that left either out would miss, since each names the checked object; a
// push of deletions alone starts no git; and a read that fails refuses the push as a setup failure.
func TestPushRereadsTheSourcesOfAPushOfFewOrManyRefs(t *testing.T) {
	limit := pushSourcePatternLimit
	if limit%4 != 0 || limit < 8 {
		t.Fatalf("the limit %d is no multiple of 4 from 8, the count of names of a short source", limit)
	}
	repo := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(repo, fixturegit.InitWorkTree("", "main")...)
	git.Run(repo, "git", "commit", "--allow-empty", "-qm", "earlier")
	earlier := git.Run(repo, "git", "rev-parse", "HEAD")
	git.Run(repo, "git", "commit", "--allow-empty", "-qm", "checked")
	sha := git.Run(repo, "git", "rev-parse", "HEAD")
	var create strings.Builder
	for _, ref := range []string{"refs/heads/both", "refs/tags/both", "refs/remotes/w", "refs/notes/n", "refs/tags/x/y", "refs/heads/other", "refs/tags/refs/x"} {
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
	realGit := fixturegit.CompiledGit(t)
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "gits")
	recordingGit(t, bin, realGit, log)
	guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(bin))})
	// started are the gits the guard started since the last call.
	started := func() []gitCall {
		t.Helper()
		if _, err := os.Stat(log); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		calls := gitCalls(t, log)
		if err := os.Remove(log); err != nil {
			t.Fatal(err)
		}
		return calls
	}
	// oneRead is the names the one git the guard started since the last call was given, which
	// must be a for-each-ref: its arguments that are no option, and the lines it read on its
	// standard input where it takes names there.
	oneRead := func(what string) []string {
		t.Helper()
		calls := started()
		if len(calls) != 1 {
			t.Errorf("%s: the guard started %d gits (%q), want one", what, len(calls), calls)
			return nil
		}
		sub, args := subcommandOf(calls[0].args)
		if sub != "for-each-ref" {
			t.Errorf("%s: the guard started git %q, want a for-each-ref", what, calls[0].args)
		}
		names := []string{}
		for _, arg := range args {
			switch {
			case arg == "--stdin":
				names = append(names, strings.Fields(calls[0].stdin)...)
			case !strings.HasPrefix(arg, "-"):
				names = append(names, arg)
			}
		}
		slices.Sort(names)
		return names
	}
	abbreviated := func(sources ...string) []string {
		var names []string
		for _, s := range sources {
			names = append(names, "refs/tags/"+s, "refs/heads/"+s, "refs/remotes/"+s, "refs/remotes/"+s+"/HEAD")
		}
		return names
	}
	sorted := func(names ...string) []string {
		slices.Sort(names)
		return names
	}
	pushOf := func(source string) Update {
		return Update{LocalRef: source, LocalSHA: sha, RemoteRef: "refs/heads/" + source, RemoteSHA: noSHA}
	}
	x, w, pair, n, both := pushOf("x"), pushOf("w"), pushOf("pair"), pushOf("notes/n"), pushOf("both")
	notes := []string{"refs/notes/n", "refs/tags/notes/n", "refs/heads/notes/n", "refs/remotes/notes/n", "refs/remotes/notes/n/HEAD"}
	for _, tc := range []struct {
		name    string
		updates []Update
		names   []string
		want    map[string]string
	}{
		{"a few sources, read by name", []Update{tags[0], x, w, pair, n, both}, sorted(append(abbreviated("t0", "x", "w", "pair", "both"), notes...)...), map[string]string{"refs/tags/t0": sha, "refs/remotes/w": sha, "refs/notes/n": sha, "refs/remotes/pair": sha, "refs/remotes/pair/HEAD": sha, "refs/heads/both": sha, "refs/tags/both": sha}},
		{"many sources, read by one listing", append(slices.Clone(tags), x, w, pair, n, both), []string{}, want},
	} {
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
		if names := oneRead(tc.name); !slices.Equal(names, tc.names) {
			t.Errorf("%s: the read was given the names %q, want %q", tc.name, names, tc.names)
		}
	}
	push := func(updates []Update) error {
		return guard.RecheckPushRefs(bound(t), PushRequest{Dir: repo, Remote: "origin", URL: "https://example.invalid/repo", Updates: updates})
	}
	var at, over []Update
	var atNames []string
	for i := range limit / 4 {
		source := fmt.Sprintf("t%d", i)
		at = append(at, pushOf(source))
		atNames = append(atNames, abbreviated(source)...)
	}
	over = append(slices.Clone(at[:len(at)-1]), pushOf("refs/x"))
	for _, tc := range []struct {
		name    string
		updates []Update
		names   []string
	}{
		{fmt.Sprintf("a push of the limit's %d names, read by name", limit), at, sorted(atNames...)},
		{fmt.Sprintf("a push of %d names, one past the limit, read by one listing", limit+1), over, []string{}},
	} {
		if err := push(tc.updates); err != nil {
			t.Errorf("%s: %v, want it cleared", tc.name, err)
		}
		if names := oneRead(tc.name); !slices.Equal(names, tc.names) {
			t.Errorf("%s: the read was given the names %q, want %q", tc.name, names, tc.names)
		}
	}
	if err := push(tags); err != nil {
		t.Errorf("a push of 4,000 unmoved tags: %v, want it cleared", err)
	}
	oneRead("a push of 4,000 unmoved tags")
	moved := slices.Clone(tags)
	moved[len(moved)-1].LocalSHA = earlier
	if refused := refusal(t, push(moved)); refused.By != byMovedRef || len(refused.Lines) != 1 || !strings.Contains(refused.Lines[0], "t3999") || !strings.Contains(refused.Lines[0], earlier) || !strings.Contains(refused.Lines[0], sha) {
		t.Errorf("the last tag moved: got %v, want the moved-ref refusal naming t3999, %s and %s", refused, earlier, sha)
	}
	oneRead("a push of 4,000 tags, the last one moved")
	if failed := setupFailure(t, push(append(slices.Clone(tags), both))); !strings.Contains(failed.Why, "both") || failed.Err == nil {
		t.Errorf("a last source two strong refs match: got %v, want a setup failure that names both", failed)
	}
	oneRead("a push of 4,000 tags and an ambiguous source")
	if err := push([]Update{{LocalRef: "(delete)", LocalSHA: noSHA, RemoteRef: "refs/heads/gone", RemoteSHA: sha}}); err != nil {
		t.Errorf("a push of a deletion alone: %v, want it cleared", err)
	}
	if calls := started(); len(calls) != 0 {
		t.Errorf("a push of a deletion alone started gits %q, want none", calls)
	}
	failing := t.TempDir()
	writeProgram(t, failing, "git", `case " $* " in *" for-each-ref "*)
	echo 'fatal: this read fails' >&2
	exit 128
esac
exec `+shQuote(realGit)+` "$@"
`)
	broken := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(failing))})
	if failed := setupFailure(t, broken.RecheckPushRefs(bound(t), PushRequest{Dir: repo, Remote: "origin", URL: "https://example.invalid/repo", Updates: []Update{tags[0]}})); failed.Err == nil {
		t.Errorf("a reread whose read of the refs fails: got %v, want a setup failure with git's error", failed)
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
