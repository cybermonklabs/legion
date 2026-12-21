package leakguard

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// readsNewObjects is a stand-in shared check that reads, through one git cat-file --batch, every
// object each pushed commit reaches that base does not, as the real check reads the objects a
// push adds, and clears the push. In a blobless clone each file it reads that the clone lacks is
// fetched as it reads it, unless the guard fetched it before the check ran.
func readsNewObjects(base string) string {
	return `while read -r _ sha _ _; do
  git rev-list --objects --no-object-names "$sha" --not ` + base + ` | git cat-file --batch >/dev/null || exit 2
done
exit 0
`
}

// prefetchPush is the push the blobless-clone tests read: four commits over the base the
// destination holds. The first changes six files, adding to one of them a line the rules refuse,
// and puts a regular file in place of a symbolic link, both of one blob, which git's rename
// detection does not pair, so the read reads the regular file. The second renames a file and
// changes a line of it, which the read compares with the file it renames, and renames another
// file as it is, which the read reads nothing of. The third, on a side branch, changes the first
// file, and the fourth merges the two and resolves that file to a line of its own. The promisor is
// a bare repository that serves a blobless clone and a fetch of an object by its id; the
// destination, another, holds the base alone.
type prefetchPush struct {
	fixture                     fixturegit.Runner
	root, promisor, destination string
	base, head                  string
	// blobs are the files the read reads, sorted: the files of the base and of each commit of the
	// push, but for unread.
	blobs []string
	// unread are a file of a commit before the base, which the destination holds, and the file
	// the second commit renames as it is: files no read reads.
	unread []string
}

func newPrefetchPush(t *testing.T) *prefetchPush {
	t.Helper()
	p := &prefetchPush{root: t.TempDir(), fixture: fixturegit.Isolated(t, t.TempDir())}
	seed := filepath.Join(p.root, "seed")
	p.fixture.Run(p.root, fixturegit.InitWorkTree(seed, "main")...)
	noAutoMaintenance(p.fixture, "git", seed)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(seed, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		p.fixture.Run(seed, "git", "add", "-A")
		p.fixture.Run(seed, "git", "commit", "--quiet", "--no-edit", "-m", message)
		return p.fixture.Run(seed, "git", "rev-parse", "HEAD")
	}
	const files = 6
	file := func(i int) string { return fmt.Sprintf("f%d.md", i) }
	baseLines := func(i int) string {
		return fmt.Sprintf("a line of ordinary prose in file %d\nanother line of file %d\n", i, i)
	}
	write(file(1), "an older version of file 1\n")
	older := commit("a commit before the base")
	p.unread = append(p.unread, p.fixture.Run(seed, "git", "rev-parse", older+":"+file(1)))
	var moved strings.Builder
	for i := range 10 {
		fmt.Fprintf(&moved, "line %d of the file the push moves\n", i)
	}
	for i := range files {
		write(file(i), baseLines(i))
	}
	write("moved.md", moved.String())
	write("kept.md", "a file the push renames as it is\n")
	const target = "link-target.md"
	if err := os.Symlink(target, filepath.Join(seed, "link")); err != nil {
		t.Fatal(err)
	}
	p.base = commit("the base the destination holds")
	base := p.base
	p.unread = append(p.unread, p.fixture.Run(seed, "git", "rev-parse", base+":kept.md"))
	p.fixture.Run(seed, "git", "checkout", "--quiet", "-b", "work")
	for i := range files {
		added := fmt.Sprintf("a new line of file %d\n", i)
		if i == 2 {
			added = heldLine
		}
		write(file(i), baseLines(i)+added)
	}
	if err := os.Remove(filepath.Join(seed, "link")); err != nil {
		t.Fatal(err)
	}
	write("regular.md", target)
	changed := commit("change every file, and put a regular file in place of the link")
	if link, regular := p.fixture.Run(seed, "git", "rev-parse", base+":link"), p.fixture.Run(seed, "git", "rev-parse", changed+":regular.md"); link != regular {
		t.Fatalf("the link's blob %s and the regular file's %s differ, so the case would prove nothing", link, regular)
	}
	p.fixture.Run(seed, "git", "mv", "moved.md", "renamed.md")
	write("renamed.md", strings.Replace(moved.String(), "line 3 of", "a changed line 3 of", 1))
	p.fixture.Run(seed, "git", "mv", "kept.md", "kept-renamed.md")
	renamed := commit("rename a file and change a line of it, and rename another as it is")
	p.fixture.Run(seed, "git", "checkout", "--quiet", "-b", "side", base)
	write(file(0), baseLines(0)+"a line the side branch adds to file 0\n")
	side := commit("change the first file on a side branch")
	p.fixture.Run(seed, "git", "checkout", "--quiet", "work")
	if out, err := p.fixture.Try(seed, "git", "merge", "--quiet", "--no-edit", "side"); err == nil {
		t.Fatalf("the merge of the side branch did not stop on file 0, so the merge would resolve nothing of its own: %s", out)
	}
	write(file(0), baseLines(0)+"a line the merge resolves file 0 to\n")
	p.head = commit("merge the side branch")

	p.promisor = destinationAt(t, p.fixture, seed, "main", "work")
	p.fixture.Run(p.promisor, "git", "config", "uploadpack.allowFilter", "true")
	p.fixture.Run(p.promisor, "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	p.destination = destinationAt(t, p.fixture, seed, base+":"+heldMain)
	blobs := map[string]bool{}
	for _, at := range []string{base, changed, renamed, side, p.head} {
		for line := range strings.Lines(p.fixture.Run(seed, "git", "ls-tree", "-r", at)) {
			blobs[strings.Fields(line)[2]] = true
		}
	}
	for _, unread := range p.unread {
		delete(blobs, unread)
	}
	p.blobs = slices.Sorted(maps.Keys(blobs))
	return p
}

// clone makes a clone of the promisor with no checkout, blobless where filter is set, whose remote
// is named remote, and then names for that remote's fetches a stand-in upload-pack, which writes a
// line to fetches for each fetch and runs before what it then runs, prelude, the real one.
func (p *prefetchPush) clone(t *testing.T, filter bool, remote, prelude string) (repo, fetches string) {
	t.Helper()
	repo = filepath.Join(t.TempDir(), "repo")
	argv := []string{"git", "clone", "--quiet", "--no-checkout", "--origin", remote}
	if filter {
		argv = append(argv, "--filter=blob:none")
	}
	// The clone and the fetches of its reads both use file transport, which the fixture allows.
	p.fixture.Run(p.root, append(argv, "file://"+p.promisor, repo)...)
	noAutoMaintenance(p.fixture, "git", repo)
	bin := t.TempDir()
	fetches = filepath.Join(t.TempDir(), "upload-pack.log")
	uploadPack := filepath.Join(p.fixture.Run(repo, "git", "--exec-path"), "git-upload-pack")
	writeProgram(t, bin, "upload-pack", "echo called >> "+shQuote(fetches)+"\n"+prelude+"exec "+shQuote(uploadPack)+" \"$@\"\n")
	p.fixture.Run(repo, "git", "config", "remote."+remote+".uploadpack", shQuote(filepath.Join(bin, "upload-pack")))
	return repo, fetches
}

// lacked is how many of ids repo does not hold, asked with lazy fetch off.
func (p *prefetchPush) lacked(t *testing.T, repo string, ids ...string) int {
	t.Helper()
	argv := append([]string{"sh", "-c", `printf '%s\n' "$@" | git cat-file --batch-check`, "_"}, ids...)
	answer := p.fixture.With("GIT_NO_LAZY_FETCH=1").Raw(repo, argv...)
	return strings.Count(answer, " missing\n")
}

// prefetchRun is one read of the push: the refusal's lines, what the guard wrote on its standard
// error, and every git a recording git on its PATH ran, the guard's own among them.
type prefetchRun struct {
	lines  []string
	stderr string
	calls  []gitCall
}

// push reads the push from repo through a guard whose shared check is check, and checks that it
// is refused for the line the rules refuse, and for nothing else.
func (p *prefetchPush) push(t *testing.T, repo, check string) prefetchRun {
	t.Helper()
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	recordingGit(t, bin, realGit(t), calls)
	var stderr bytes.Buffer
	guard := New(Options{
		Check:      leakguardtest.Write(t, t.TempDir(), check),
		Visibility: answers(Public, nil),
		RoleState:  t.TempDir(),
		Env:        withRules(t, append(fixtureenv.Isolated(t.TempDir()), pathWith(bin))),
		Stderr:     &stderr,
	})
	err := guard.Push(bound(t), PushRequest{Dir: repo, Remote: "origin", URL: p.destination,
		Updates: []Update{{LocalRef: "refs/heads/work", LocalSHA: p.head, RemoteRef: "refs/heads/work", RemoteSHA: noSHA}}})
	lines := refusal(t, err).Lines
	reports(t, lines, "f2.md: "+leakguardtest.RulesHostClass)
	return prefetchRun{lines: lines, stderr: stderr.String(), calls: gitCalls(t, calls)}
}

// guardRuns are the calls of calls that the guard ran with its pins (gitPins) whose subcommand is
// sub: a git the shared check or another git starts carries no pins.
func guardRuns(calls []gitCall, sub string) []gitCall {
	var runs []gitCall
	for _, call := range calls {
		if len(call.args) <= len(gitPins) || !slices.Equal(call.args[:len(gitPins)], gitPins) {
			continue
		}
		if got, _ := subcommandOf(call.args[len(gitPins):]); got == sub {
			runs = append(runs, call)
		}
	}
	return runs
}

// A push from a blobless clone (`git clone --filter=blob:none`) is read with one fetch from the
// clone's promisor remote, where git would fetch each file the guard's read and the shared check's
// read ask for alone, and is refused in the same words as from a full clone (prefetchPush). The
// shared check is a stand-in that reads every object the push adds (readsNewObjects), and
// the guard fetches before it runs, so its reads find each file present. The promisor's
// upload-pack is a stand-in that counts each fetch, whoever starts it.
//
//   - Its control: in another blobless clone, a cat-file --batch of two files the clone lacks
//     fetches twice, one fetch a file, so the counter sees each fetch git makes for a read.
//   - A full clone makes no fetch, and the guard runs one git config for this, which finds no
//     promisor remote, and no other git a read does not run: no git fetch, and one diff-tree for
//     each commit it reads. It writes nothing on its standard error.
//   - The blobless clone, whose remote is named upstream rather than origin, the remote the push
//     names, lacks every file of the push before it is read. The read makes one fetch, from
//     upstream, whose standard input holds every file the read reads and no other, so the files
//     no read reads, one of a commit before the base and one a commit renames as it is, stay
//     missing, and the clone lacks none of the push's files after it. The guard writes nothing on
//     its standard error.
//   - The same push read again from it fetches nothing.
func TestAPushFromABloblessCloneIsReadWithOneFetch(t *testing.T) {
	t.Parallel()
	p := newPrefetchPush(t)

	control, controlFetches := p.clone(t, true, "origin", "")
	p.fixture.Raw(control, "sh", "-c", `printf '%s\n' "$1" "$2" | git cat-file --batch >/dev/null`, "_", p.blobs[0], p.blobs[1])
	if got := countLines(t, controlFetches); got != 2 {
		t.Fatalf("a cat-file --batch of 2 files the clone lacks reached the stand-in upload-pack %d times, want 2: the counter cannot see a fetch git makes for a read", got)
	}

	full, fullFetches := p.clone(t, false, "origin", "")
	want := p.push(t, full, readsNewObjects(p.base))
	if got := countLines(t, fullFetches); got != 0 {
		t.Errorf("the push read from a full clone fetched %d times, want none", got)
	}
	if got := len(guardRuns(want.calls, "config")); got != 1 {
		t.Errorf("the guard ran git config %d times in a full clone, want once, for its promisor remotes", got)
	}
	if got := len(guardRuns(want.calls, "fetch")); got != 0 {
		t.Errorf("the guard ran git fetch %d times in a full clone, want none", got)
	}
	if got := len(guardRuns(want.calls, "diff-tree")); got != 4 {
		t.Errorf("the guard ran git diff-tree %d times in a full clone, want 4, one for each commit it reads", got)
	}
	if want.stderr != "" {
		t.Errorf("the guard wrote %q on its standard error for a full clone, want nothing", want.stderr)
	}

	repo, fetches := p.clone(t, true, "upstream", "")
	if got := p.lacked(t, repo, p.blobs...); got != len(p.blobs) {
		t.Fatalf("the blobless clone lacks %d of the %d files the push is read from before the read, want all of them", got, len(p.blobs))
	}
	got := p.push(t, repo, readsNewObjects(p.base))
	if !slices.Equal(got.lines, want.lines) {
		t.Errorf("the push read from a blobless clone is refused with\n%q\nwant the full clone's\n%q", got.lines, want.lines)
	}
	if got.stderr != "" {
		t.Errorf("the guard wrote %q on its standard error, want nothing", got.stderr)
	}
	first := countLines(t, fetches)
	if first != 1 {
		t.Errorf("the push read from a blobless clone fetched %d times, want once", first)
	}
	if fetched := guardRuns(got.calls, "fetch"); len(fetched) != 1 {
		t.Errorf("the guard ran git fetch %d times, want once", len(fetched))
	} else {
		if args := fetched[0].args; args[len(args)-1] != "upstream" {
			t.Errorf("the guard fetched with %q, want a fetch from the promisor remote upstream", args)
		}
		if asked := slices.Sorted(strings.Lines(fetched[0].stdin)); !slices.Equal(asked, linesOf(p.blobs)) {
			t.Errorf("the guard's fetch asked for\n%q\nwant the files the read reads\n%q", asked, linesOf(p.blobs))
		}
	}
	if n := p.lacked(t, repo, p.blobs...); n != 0 {
		t.Errorf("the blobless clone lacks %d of the files the push is read from after the read, want none", n)
	}
	if n := p.lacked(t, repo, p.unread...); n != len(p.unread) {
		t.Errorf("the read fetched %d of %q, files no read reads: a file of a commit before the base, and one a commit renames as it is", len(p.unread)-n, p.unread)
	}
	again := p.push(t, repo, readsNewObjects(p.base))
	if !slices.Equal(again.lines, want.lines) || again.stderr != "" {
		t.Errorf("the push read again from the blobless clone is refused with\n%q\nand wrote %q, want the full clone's\n%q\nand nothing", again.lines, again.stderr, want.lines)
	}
	if n := countLines(t, fetches) - first; n != 0 {
		t.Errorf("the push read again from a blobless clone that lacks none of its files fetched %d times more, want none", n)
	}
}

func TestSharedCheckFetchesOnlyThePushItScans(t *testing.T) {
	t.Parallel()
	checker := os.Getenv("LEGION_TEST_SHARED_LEAK_CHECK")
	if checker == "" {
		t.Skip("LEGION_TEST_SHARED_LEAK_CHECK must name the pinned shared checker's launcher")
	}
	p := &prefetchPush{root: t.TempDir(), fixture: fixturegit.Isolated(t, t.TempDir())}
	seed := filepath.Join(p.root, "seed")
	p.fixture.Run(p.root, fixturegit.InitWorkTree(seed, "main")...)
	var cold []string
	for _, stage := range []string{"base", "middle", "tip"} {
		for i := range 8 {
			name := filepath.Join(seed, fmt.Sprintf("example-%d.txt", i))
			if err := os.WriteFile(name, []byte(fmt.Sprintf("Example line for stage %s, item %d.\n", stage, i)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		p.fixture.Run(seed, "git", "add", ".")
		p.fixture.Run(seed, "git", "commit", "--quiet", "-m", "Example "+stage)
		switch stage {
		case "base":
			p.base = p.fixture.Run(seed, "git", "rev-parse", "HEAD")
			p.fixture.Run(seed, "git", "switch", "-qc", "work")
		case "middle":
			for line := range strings.Lines(p.fixture.Run(seed, "git", "ls-tree", "-r", "HEAD")) {
				cold = append(cold, strings.Fields(line)[2])
			}
		case "tip":
			p.head = p.fixture.Run(seed, "git", "rev-parse", "HEAD")
		}
	}
	p.promisor = destinationAt(t, p.fixture, seed, "main", "work")
	p.fixture.Run(p.promisor, "git", "config", "uploadpack.allowFilter", "true")
	p.fixture.Run(p.promisor, "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	p.destination = destinationAt(t, p.fixture, seed, p.base+":"+heldMain)
	update := PushRequest{Remote: "target", URL: p.destination, Updates: []Update{{
		LocalRef: "refs/heads/work", LocalSHA: p.head, RemoteRef: "refs/heads/work", RemoteSHA: noSHA,
	}}}
	warmTips := func(repo, calls string) int {
		t.Helper()
		for _, ref := range []string{p.base, p.head} {
			p.fixture.Run(repo, "git", "checkout", "--quiet", "--detach", ref)
		}
		if missing := p.lacked(t, repo, cold...); missing != 8 {
			t.Fatalf("warmed clone lacks %d intermediate blobs, want 8", missing)
		}
		return countLines(t, calls)
	}
	control, calls := p.clone(t, true, "origin", "")
	before := warmTips(control, calls)
	p.fixture.Run(control, "sh", "-c", `printf '%s\n' "$@" | git cat-file --batch >/dev/null`, "_", cold[0], cold[1])
	if tries := countLines(t, calls) - before; tries != 2 {
		t.Fatalf("unbatched reads reached upload-pack %d times, want 2", tries)
	}
	for _, tc := range []struct {
		name    string
		partial bool
		calls   int
	}{{"full", false, 0}, {"blobless", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			repo, calls := p.clone(t, tc.partial, "origin", "")
			before := 0
			if tc.partial {
				before = warmTips(repo, calls)
			}
			var stderr bytes.Buffer
			guard := New(Options{
				Check: checker, RoleState: t.TempDir(), Env: p.fixture.Env, Stderr: &stderr,
				Visibility: func(context.Context, string) (Visibility, error) {
					t.Error("the Go rule pass looked up visibility without a rule file")
					return Public, nil
				},
			})
			req := update
			req.Dir = repo
			if err := guard.Push(bound(t), req); err != nil {
				t.Fatalf("the pinned shared check refused the clean push: %v\n%s", err, &stderr)
			}
			if tries := countLines(t, calls) - before; tries != tc.calls {
				t.Errorf("the shared check reached upload-pack %d times, want %d", tries, tc.calls)
			}
			if missing := p.lacked(t, repo, cold...); missing != 0 {
				t.Errorf("%d outgoing blobs still missing after the shared check", missing)
			}
		})
	}
	t.Run("private destination", func(t *testing.T) {
		const url = "http://github.com/fixtureowner/private-widget"
		cache := filepath.Join(p.root, "cache", "public-leak-check")
		if err := os.MkdirAll(cache, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cache, "fixtureowner_private-widget"), []byte("private\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var reads atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			http.NotFound(w, r)
		}))
		defer server.Close()
		repo, calls := p.clone(t, true, "origin", "")
		before := warmTips(repo, calls)
		client := p.fixture.With("http_proxy="+server.URL, "GIT_ALLOW_PROTOCOL=file:http", "XDG_CACHE_HOME="+filepath.Dir(cache))
		if _, err := client.Try(repo, "git", "ls-remote", url); err == nil || reads.Load() != 1 {
			t.Fatalf("negative control: Git's advertisement reached the proxy %d times, error %v", reads.Load(), err)
		}
		guard := New(Options{Check: checker, RoleState: t.TempDir(), Env: client.Env})
		req := update
		req.Dir, req.URL = repo, url
		if err := guard.Push(bound(t), req); err != nil {
			t.Fatal(err)
		}
		if got := reads.Load() - 1; got != 0 {
			t.Errorf("a skipped private destination received %d requests", got)
		}
		if tries := countLines(t, calls) - before; tries != 0 {
			t.Errorf("a skipped private push reached upload-pack %d times", tries)
		}
		if missing := p.lacked(t, repo, cold...); missing != 8 {
			t.Errorf("a skipped private push left %d cold blobs missing, want eight", missing)
		}
	})
}

// linesOf is each of ids as a line.
func linesOf(ids []string) []string {
	lines := make([]string, len(ids))
	for i, id := range ids {
		lines[i] = id + "\n"
	}
	return lines
}

// Where the one fetch fails, the guard writes one line that says so and decides nothing more: the
// reads then fetch each file the clone lacks as they reach it, and the push is refused for the line
// the rules refuse, as it is where the fetch succeeds. The promisor's stand-in upload-pack fails
// its first call, the guard's fetch, and serves every later one.
func TestAFetchThatFailsLeavesEachFileToTheRead(t *testing.T) {
	t.Parallel()
	p := newPrefetchPush(t)
	failed := filepath.Join(t.TempDir(), "failed")
	repo, fetches := p.clone(t, true, "origin",
		"if [ ! -e "+shQuote(failed)+" ]; then : > "+shQuote(failed)+"; echo 'fatal: the stand-in upload-pack failed' >&2; exit 128; fi\n")
	run := p.push(t, repo, readsNewObjects(p.base))
	const say = "legion leak-check: the push to origin: the %d blobs the push is read from that this partial clone lacks were not fetched together, so the guard's reads fetch each as they read it, and the shared check fetches what its reads lack itself: "
	if lines := strings.Split(strings.TrimSuffix(run.stderr, "\n"), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], fmt.Sprintf(say, len(p.blobs))) {
		t.Errorf("the guard wrote\n%q\nwant one line that begins %q", run.stderr, fmt.Sprintf(say, len(p.blobs)))
	}
	if got := countLines(t, fetches); got < 3 {
		t.Errorf("the push fetched %d times after the guard's fetch failed, want the failed fetch and one for each file a read reached", got)
	}
	if n := p.lacked(t, repo, p.blobs...); n != 0 {
		t.Errorf("the clone lacks %d of the files the push is read from after the read, want none", n)
	}
}

// Under GIT_NO_LAZY_FETCH git fetches no object a read lacks, and the guard fetches none either:
// in a blobless clone it runs no git config and no git fetch, nothing reaches the promisor, and
// the read refuses the push as a setup failure that names the file cat-file answers missing.
func TestAPushUnderNoLazyFetchFetchesNothing(t *testing.T) {
	t.Parallel()
	p := newPrefetchPush(t)
	repo, fetches := p.clone(t, true, "origin", "")
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	recordingGit(t, bin, realGit(t), calls)
	guard := New(Options{
		Check:      leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
		Visibility: answers(Public, nil),
		RoleState:  t.TempDir(),
		Env:        withRules(t, append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "GIT_NO_LAZY_FETCH=1")),
		Stderr:     &bytes.Buffer{},
	})
	err := guard.Push(bound(t), PushRequest{Dir: repo, Remote: "origin", URL: p.destination,
		Updates: []Update{{LocalRef: "refs/heads/work", LocalSHA: p.head, RemoteRef: "refs/heads/work", RemoteSHA: noSHA}}})
	says(t, setupFailure(t, err), pushReadFailed, " missing")
	run := gitCalls(t, calls)
	if n := len(guardRuns(run, "config")) + len(guardRuns(run, "fetch")); n != 0 {
		t.Errorf("the guard ran %d git config or git fetch under GIT_NO_LAZY_FETCH=1, want none", n)
	}
	if n := countLines(t, fetches); n != 0 {
		t.Errorf("the push reached the promisor %d times under GIT_NO_LAZY_FETCH=1, want none", n)
	}
}

// The shared check fetches the destination's default-branch tip into the clone where the clone
// lacks it, before it reads the push, and the guard's read of the push counts that tip as held,
// although in a partial clone the guard lists the push before the shared check runs
// (Guard.relistPush). The destination's main is A-B-C with v1 at A, and B adds a line the rules
// refuse; the clone, made when main was B, lacks C; the push is a new branch, B-W, whose W is
// clean. With a stand-in shared check that fetches the destination's main, B is the
// destination's and the push passes, from a blobless clone as from a full one. Its control: with a
// stand-in that fetches nothing, the clone holds no tip that reaches B, and the push is refused
// for B's line, so the case can fail.
func TestAPushListedBeforeTheSharedCheckCountsTheTipItFetches(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	seed := filepath.Join(root, "seed")
	fixture.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	noAutoMaintenance(fixture, "git", seed)
	write := func(dir, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(dir, message string) string {
		t.Helper()
		fixture.Run(dir, "git", "add", "-A")
		fixture.Run(dir, "git", "commit", "--quiet", "--no-edit", "-m", message)
		return fixture.Run(dir, "git", "rev-parse", "HEAD")
	}
	write(seed, "readme.md", "a line of ordinary prose\n")
	a := commit(seed, "A")
	fixture.Run(seed, "git", "tag", "v1", a)
	write(seed, "notes.md", heldLine)
	b := commit(seed, "B, which adds a line the rules refuse")
	promisor := destinationAt(t, fixture, seed, "main", "refs/tags/v1")
	fixture.Run(promisor, "git", "config", "uploadpack.allowFilter", "true")
	fixture.Run(promisor, "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	write(seed, "readme.md", "a line of ordinary prose\nanother one\n")
	c := commit(seed, "C")
	destination := destinationAt(t, fixture, seed, c+":"+heldMain, "refs/tags/v1")

	const fetchesMain = `cat >/dev/null
git fetch --quiet --no-tags "$2" refs/heads/main || exit 2
exit 0
`
	// push makes a clone of the promisor at B, blobless where filter is set, adds W on a new
	// branch, and reads the push through a guard whose shared check is check.
	push := func(t *testing.T, filter bool, check string) error {
		t.Helper()
		repo := filepath.Join(t.TempDir(), "repo")
		argv := []string{"git", "clone", "--quiet"}
		if filter {
			argv = append(argv, "--filter=blob:none")
		}
		fixture.Run(root, append(argv, "file://"+promisor, repo)...)
		noAutoMaintenance(fixture, "git", repo)
		if got := fixture.Run(repo, "git", "rev-parse", "HEAD"); got != b {
			t.Fatalf("the clone is at %s, want B %s", got, b)
		}
		if _, err := fixture.Try(repo, "git", "cat-file", "-e", c); err == nil {
			t.Fatalf("the clone holds C %s before the push, so the case would prove nothing", c)
		}
		fixture.Run(repo, "git", "checkout", "--quiet", "-b", "work")
		write(repo, "work.md", "a clean line of the branch\n")
		w := commit(repo, "W")
		guard := New(Options{
			Check:      leakguardtest.Write(t, t.TempDir(), check),
			Visibility: answers(Public, nil),
			RoleState:  t.TempDir(),
			Env:        withRules(t, fixtureenv.Isolated(t.TempDir())),
			Stderr:     &bytes.Buffer{},
		})
		return guard.Push(bound(t), PushRequest{Dir: repo, Remote: "origin", URL: destination,
			Updates: []Update{{LocalRef: "refs/heads/work", LocalSHA: w, RemoteRef: "refs/heads/work", RemoteSHA: noSHA}}})
	}
	reports(t, refusal(t, push(t, true, leakguardtest.Passes)).Lines, "notes.md: "+leakguardtest.RulesHostClass)
	if err := push(t, false, fetchesMain); err != nil {
		t.Errorf("the push from a full clone whose shared check fetches the destination's main: %v, want it to pass", err)
	}
	if err := push(t, true, fetchesMain); err != nil {
		t.Errorf("the push from a blobless clone whose shared check fetches the destination's main: %v, want it to pass, as from a full clone", err)
	}
}

// A push from a shallow clone of a fork's parent, relisted after the shared check
// (Guard.relistPush), stops where its first listing stopped. The parent's main is the base and
// four commits; the clone, two deep, lacks the base, which is the fork's main. The push is one
// clean commit W on the parent's main, which the parent's tips reach. The stand-in shared check
// fetches the fork's main, as the real check fetches the destination's default branch, so the
// clone holds one more of the destination's tips after it. The push passes from a blobless clone
// as from a clone that is not partial: a walk without the parent's exclusions would reach the
// shallow boundary and refuse the push as one past it.
func TestARelistAfterTheSharedCheckStopsWhereTheFirstListingStopped(t *testing.T) {
	t.Parallel()
	for _, filter := range []bool{false, true} {
		name := "not partial"
		if filter {
			name = "blobless"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newForkHarness(t)
			for _, file := range []string{"c1.md", "c2.md", "c3.md", "c4.md"} {
				h.commit(t, h.clone, file, "an ordinary line\n")
			}
			h.run(h.clone, "push", "--quiet", h.parent, "main")
			repo := filepath.Join(t.TempDir(), "shallow")
			argv := []string{"clone", "--quiet", "--depth", "2"}
			if filter {
				argv = append(argv, "--filter=blob:none")
			}
			h.run(h.root, append(argv, forkFileURL(h.parent), repo)...)
			noAutoMaintenance(h.fixture, h.git, repo)
			lacksBase := func() bool {
				_, err := h.fixture.With("GIT_NO_LAZY_FETCH=1").Try(repo, h.git, "cat-file", "-e", h.base+"^{commit}")
				return err != nil
			}
			if !lacksBase() {
				t.Fatalf("the shallow clone holds the base %s, so the case would prove nothing", h.base)
			}
			h.run(repo, "switch", "--quiet", "-c", "work")
			head := h.commit(t, repo, "work.md", "a clean line of the branch\n")
			opts := h.options(t)
			opts.Check = leakguardtest.Write(t, t.TempDir(), `cat >/dev/null
git fetch --quiet --no-tags "$2" refs/heads/main || exit 2
exit 0
`)
			err := New(opts).Push(bound(t), PushRequest{Dir: repo, Remote: "origin", URL: forkDestinationURL, Updates: []Update{{
				LocalRef: "refs/heads/work", LocalSHA: head, RemoteRef: "refs/heads/probe", RemoteSHA: strings.Repeat("0", len(head)),
			}}})
			if lacksBase() {
				t.Fatalf("the stand-in shared check did not fetch the fork's main, so the case would prove nothing")
			}
			if err != nil {
				t.Errorf("the push from a %s shallow clone: %v, want it to pass", name, err)
			}
		})
	}
}
