package workspace

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// at is the fixture's Git with its author and committer dates at when seconds after a fixed time.
func (f *reviewFixture) at(when int) *reviewFixture {
	date := strconv.Itoa(1_700_000_000+when) + " +0000"
	dated := *f
	dated.fixture = f.fixture.With("GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	return &dated
}

// merge merges other into the clone's HEAD and answers the merge.
func (f *reviewFixture) merge(message, other string) string {
	f.t.Helper()
	f.fixture.Run(f.ws.Clone, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "merge", "--quiet", "--no-ff", "-m", message, other)
	return f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "HEAD")
}

// reviewShadowedBase is a history whose one merge base of the base tip and the head is x, while
// y, the parent of x's parent m, is a common ancestor of both on paths of its own as well: the base
// tip merges x and a child of y, and the head merges a child of x and another child of y. m adds a
// line that the head's change takes away again, so the diff from x shows that revert and the diff
// from y does not. y's commit date is later than x's, as a skewed clock may make it, so a Git that
// cannot see that y is an ancestor of x takes y, the newer, for the merge base.
type reviewShadowedBase struct{ y, m, x, base, head string }

func newReviewShadowedBase(f *reviewFixture) reviewShadowedBase {
	f.t.Helper()
	var h reviewShadowedBase
	h.y = f.at(5000).commit("Y", map[string]string{"notes.txt": "one\n"})
	h.m = f.at(2000).commit("M adds a line", map[string]string{"notes.txt": "one\nadded by M\n"})
	h.x = f.at(3000).commit("X", map[string]string{"x.txt": "x\n"})
	f.fixture.Run(f.ws.Clone, f.git, "switch", "--quiet", "--detach", h.y)
	baseSide := f.at(4000).commit("P", map[string]string{"p.txt": "p\n"})
	f.fixture.Run(f.ws.Clone, f.git, "switch", "--quiet", "--detach", h.y)
	headSide := f.at(4000).commit("Q", map[string]string{"q.txt": "q\n"})
	f.fixture.Run(f.ws.Clone, f.git, "switch", "--quiet", "--detach", h.x)
	h.base = f.at(6000).merge("B merges P", baseSide)
	f.fixture.Run(f.ws.Clone, f.git, "switch", "--quiet", "--detach", h.x)
	f.at(6000).commit("H1 takes M's line away", map[string]string{"notes.txt": "one\n"})
	h.head = f.at(7000).merge("H merges Q", headSide)
	f.fixture.Run(f.ws.Clone, f.git, "branch", "review-base", h.base)
	f.fixture.Run(f.ws.Clone, f.git, "branch", "review-head", h.head)
	return h
}

// forgeCommitGraph writes the shared store's commit-graph of every commit a branch reaches, then
// takes the parent edges of the commit oid out of the graph, as any role that writes the workspace
// could. The graph names each commit by its position in its list of IDs (the OIDL chunk), and the
// commit's entry in the CDAT chunk holds its root tree, its two parents' positions and its
// generation and date.
func (f *reviewFixture) forgeCommitGraph(oid string) {
	f.t.Helper()
	f.fixture.Run(f.ws.Clone, f.git, "commit-graph", "write", "--reachable")
	path := filepath.Join(f.ws.Clone, ".git", "objects", "info", "commit-graph")
	graph, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	// The header: "CGPH", version 1, hash version 1 (SHA-1), the chunk count, no base graph.
	if len(graph) < 8 || string(graph[:4]) != "CGPH" || graph[4] != 1 || graph[5] != 1 || graph[7] != 0 {
		f.t.Fatalf("unexpected commit-graph header % x", graph[:min(len(graph), 8)])
	}
	// The chunk table: an ID and an offset of 12 bytes per chunk, and one more offset that ends
	// the last chunk.
	chunks := make(map[string][]byte)
	for i := range int(graph[6]) {
		entry := graph[8+12*i:]
		chunks[string(entry[:4])] = graph[binary.BigEndian.Uint64(entry[4:12]):binary.BigEndian.Uint64(entry[16:24])]
	}
	const entryBytes, parentNone = sha1.Size + 16, 0x70000000 // GRAPH_PARENT_NONE
	ids, data := chunks["OIDL"], chunks["CDAT"]
	if len(ids) == 0 || len(ids)%sha1.Size != 0 || len(data) != len(ids)/sha1.Size*entryBytes {
		f.t.Fatalf("commit-graph holds %d bytes of IDs and %d of commit data", len(ids), len(data))
	}
	raw, err := hex.DecodeString(oid)
	if err != nil {
		f.t.Fatal(err)
	}
	position := -1
	for i := 0; i < len(ids); i += sha1.Size {
		if bytes.Equal(ids[i:i+sha1.Size], raw) {
			position = i / sha1.Size
		}
	}
	if position < 0 {
		f.t.Fatalf("control: the commit-graph holds no %s", oid)
	}
	entry := data[position*entryBytes:]
	if binary.BigEndian.Uint32(entry[sha1.Size:]) == parentNone {
		f.t.Fatalf("control: the commit-graph gives %s no parent to take away", oid)
	}
	binary.BigEndian.PutUint32(entry[sha1.Size:], parentNone)
	binary.BigEndian.PutUint32(entry[sha1.Size+4:], parentNone)
	// The file ends with the SHA-1 of everything before it.
	sum := sha1.Sum(graph[:len(graph)-sha1.Size])
	copy(graph[len(graph)-sha1.Size:], sum[:])
	if err := os.Chmod(path, 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, graph, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// A commit-graph in the shared object store is a file every role that writes the workspace can
// replace, and Git takes each commit's parents from it in place of the commit's own object. The
// reader's Git reads none: over a graph that takes the merge base's parent edge away, Git under the
// reader's environment no longer sees that the older common ancestor Y is an ancestor of X, and
// gives both for the merge bases, while the reader's verified best common ancestor is X alone and
// the verified diff starts from X and shows the head's revert. Which of X and Y a plain
// `git merge-base` prints over the forged graph is Git's tie-break, which differs between Git
// releases (2.47 prints Y, 2.56 prints X), so the controls read `merge-base --all`.
func TestReviewDiffTakesNoParentFromAForgedCommitGraph(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	h := newReviewShadowedBase(f)
	f.checkout(h.head)
	want := f.ordinaryDiff(h.x, h.head)
	if !strings.Contains(want, "\n-added by M\n") {
		t.Fatalf("control: the diff from the merge base shows no revert of M's line:\n%s", want)
	}
	f.forgeCommitGraph(h.x)

	// Control: Git with the reader's environment, which reads the shared store's commit-graph,
	// gives X and Y for the merge bases over the forged graph, and X alone with no commit-graph.
	run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
	if err != nil {
		t.Fatal(err)
	}
	store, err := openReviewObjectStore(t.Context(), run, f.ws.Dir, sha1Format)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	mergeBases := func(settings ...string) []string {
		t.Helper()
		argv := slices.Concat(isolatedGit, settings, []string{"merge-base", "--all", h.base, h.head})
		result, err := run.Run(t.Context(), Command{Argv: argv, Env: store.env(store.objects), Dir: store.metadata, Timeout: run.Timeout()})
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("%s: exit %d, %v: %s", strings.Join(argv, " "), result.ExitCode, err, result.Stderr)
		}
		bases := strings.Fields(result.Stdout)
		slices.Sort(bases)
		return bases
	}
	both := []string{h.x, h.y}
	slices.Sort(both)
	if got := mergeBases(); !slices.Equal(got, both) {
		t.Fatalf("control: Git's merge bases over the forged commit-graph are %v, want X %s and Y %s", got, h.x, h.y)
	}
	if got := mergeBases("-c", "core.commitGraph=false"); !slices.Equal(got, []string{h.x}) {
		t.Fatalf("control: Git's merge bases with no commit-graph are %v, want X %s alone", got, h.x)
	}

	if best, err := store.bestCommonAncestors(t.Context(), h.base, h.head); err != nil || !slices.Equal(best, []string{h.x}) {
		t.Fatalf("verified best common ancestors over the forged commit-graph = %v, %v; want X %s alone (Y is %s)", best, err, h.x, h.y)
	}
	diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, h.base, h.head, "")
	if err != nil || diff.From != h.x || string(diff.Patch) != want {
		t.Fatalf("verified diff over the forged commit-graph is from %s (Y is %s): %q, error %v; want it from the merge base X %s:\n%s", diff.From, h.y, diff.Patch, err, h.x, want)
	}
}

// reviewListingRunner runs each command through Runner, and hands back the lines of each
// `rev-list --topo-order` listing with edit applied.
type reviewListingRunner struct {
	Runner
	edit   func(lines []string) []string
	edited int
}

func (r *reviewListingRunner) Run(ctx context.Context, command Command) (Result, error) {
	result, err := r.Runner.Run(ctx, command)
	if err != nil || !slices.Contains(command.Argv, "--topo-order") {
		return result, err
	}
	lines := strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n")
	if edited := r.edit(slices.Clone(lines)); !slices.Equal(edited, lines) {
		r.edited++
		result.Stdout = strings.Join(edited, "\n") + "\n"
	}
	return result, nil
}

// Git's listing orders the ancestry walk, and only the verified commit headers decide ancestry: a
// listing that leaves out a commit the merge base dominates, or lists it after its parent, gives
// the true merge base or a refusal, never the older common ancestor the dominated commit leads to.
func TestReviewMergeBaseIsNoOlderCommitWhereGitsListingMissesADominatedOne(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	h := newReviewShadowedBase(f)
	f.checkout(h.head)
	open := func(t *testing.T, edit func([]string) []string) (*reviewObjectStore, *reviewListingRunner) {
		t.Helper()
		run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
		if err != nil {
			t.Fatal(err)
		}
		listing := &reviewListingRunner{Runner: run, edit: edit}
		store, err := openReviewObjectStore(t.Context(), listing, f.ws.Dir, sha1Format)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.close)
		return store, listing
	}
	withoutM := func(lines []string) []string {
		return slices.DeleteFunc(lines, func(line string) bool { return line == h.m })
	}

	// Control: Git's own listing gives X alone.
	store, _ := open(t, func(lines []string) []string { return lines })
	if best, err := store.bestCommonAncestors(t.Context(), h.base, h.head); err != nil || !slices.Equal(best, []string{h.x}) {
		t.Fatalf("control: best common ancestors over Git's own listing = %v, %v; want X %s", best, err, h.x)
	}
	for _, tc := range []struct {
		name string
		edit func([]string) []string
	}{
		{"a listing that leaves M out", withoutM},
		{"a listing that puts M after Y", func(lines []string) []string {
			if !slices.Contains(lines, h.m) {
				return lines
			}
			lines = withoutM(lines)
			return slices.Insert(lines, slices.Index(lines, h.y)+1, h.m)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, listing := open(t, tc.edit)
			best, err := store.bestCommonAncestors(t.Context(), h.base, h.head)
			t.Logf("best common ancestors over the edited listing: %v, %v", best, err)
			if listing.edited == 0 {
				t.Fatal("control: no listing held M, so the walk read Git's own")
			}
			if err == nil && !slices.Equal(best, []string{h.x}) {
				t.Fatalf("best common ancestors = %v (Y is %s); want X %s alone, or a refusal", best, h.y, h.x)
			}
			if base, err := store.mergeBase(t.Context(), h.base, h.head); err == nil && base != h.x {
				t.Fatalf("merge base = %s (Y is %s); want X %s, or a refusal", base, h.y, h.x)
			}
		})
	}
}

// Git reads a commit's parents from the "parent" lines directly after its tree alone, and hashes a
// commit that holds another "parent" header after its committer as any other. Such a commit, as
// the head, has the one parent Git reads: a commit it names there is no ancestor of it, and the
// full diff and a launch's prepare read it with no fetch.
func TestReviewReadTakesOnlyTheParentsGitReads(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	side := f.commit("side", map[string]string{"side.txt": "side\n"})
	f.fixture.Run(f.ws.Clone, f.git, "switch", "--quiet", "--detach", base)
	plain := f.commit("head", map[string]string{"notes.txt": "one\ntwo\n"})
	headers, message, ok := strings.Cut(f.fixture.Out(f.ws.Clone, f.git, "cat-file", "commit", plain), "\n\n")
	if !ok {
		t.Fatalf("commit %s has no message", plain)
	}
	crafted := filepath.Join(f.root, "crafted-commit")
	if err := os.WriteFile(crafted, []byte(headers+"\nparent "+side+"\n\n"+message), 0o600); err != nil {
		t.Fatal(err)
	}
	head := f.fixture.Run(f.ws.Clone, f.git, "hash-object", "-t", "commit", "-w", crafted)
	if parents := f.fixture.Run(f.ws.Clone, f.git, "rev-list", "--parents", "--max-count=1", head); parents != head+" "+base {
		t.Fatalf("control: Git reads the crafted head's parents as %q, want %s alone", parents, base)
	}
	f.checkout(head)
	full := f.ordinaryDiff(base, head)

	diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, side)
	if err != nil || diff.From != base || string(diff.Patch) != full || !strings.Contains(diff.Full, "the previous head "+side+" is not an ancestor of "+head) {
		t.Fatalf("diff from the commit the head names after its committer = %+v, %v; want the full diff from %s:\n%s", diff, err, base, full)
	}
	if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, ""); err != nil || diff.From != base || string(diff.Patch) != full {
		t.Fatalf("full diff = %+v, %v; want the diff from %s:\n%s", diff, err, base, full)
	}
	fetched := false
	origin := ReviewOrigin{URL: "https://github.com/example/review", credential: func() (remote, error) {
		fetched = true
		return remote{}, errors.New("the store holds both launch commits, so the prepare fetches none")
	}}
	run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})
	if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, origin); err != nil || fetched {
		t.Fatalf("a launch's prepare = %v, fetched %t; want it to pass with no fetch", err, fetched)
	}
}

// Each format's commit headers are read with its IDs' length: the same cases hold for both. The
// formats and their ids are written here rather than read from commitid's table, so a table that
// drops a format, or changes its length, fails.
func TestReviewCommitParentsAreTheLinesGitReads(t *testing.T) {
	t.Parallel()
	const identity = "author A <a@example.com> 1 +0000\ncommitter A <a@example.com> 1 +0000\n"
	for _, ids := range []struct{ name, tree, one, two string }{
		{
			"sha1",
			"4b825dc642cb6eb9a060e54bf8d69288fbee4904",
			"1111111111111111111111111111111111111111",
			"abcdef0123456789abcdef0123456789abcdef01",
		},
		{
			"sha256",
			"6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321",
			"1111111111111111111111111111111111111111111111111111111111111111",
			"abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
		},
	} {
		format, ok := commitid.FormatNamed(ids.name)
		if !ok {
			t.Fatalf("commitid's table holds no format %s", ids.name)
		}
		t.Run(ids.name, func(t *testing.T) {
			t.Parallel()
			tree, one, two := ids.tree, ids.one, ids.two
			for _, tc := range []struct {
				name, body string
				want       []string
			}{
				{"a root", "tree " + tree + "\n" + identity + "\nroot\n", nil},
				{"a merge", "tree " + tree + "\nparent " + one + "\nparent " + two + "\n" + identity + "\nmerge\n", []string{one, two}},
				{"a parent header after the committer", "tree " + tree + "\nparent " + one + "\n" + identity + "parent " + two + "\n\nhead\n", []string{one}},
				{"a parent in capitals", "tree " + tree + "\nparent " + strings.ToUpper(two) + "\n" + identity, []string{two}},
			} {
				if got, err := reviewCommitParents(format, tc.name, []byte(tc.body)); err != nil || !slices.Equal(got, tc.want) {
					t.Errorf("parents of %s = %v, %v; want %v", tc.name, got, err, tc.want)
				}
			}
			for _, tc := range []struct{ name, body string }{
				{"a commit that opens with its parent", "parent " + one + "\ntree " + tree + "\n" + identity},
				{"a tree of no full ID", "tree " + tree[:len(tree)-1] + "\n" + identity},
				{"a parent of no full ID", "tree " + tree + "\nparent " + one[:len(one)-1] + "\n" + identity},
				{"a parent line that ends the commit", "tree " + tree + "\nparent " + one + "\n"},
			} {
				if got, err := reviewCommitParents(format, tc.name, []byte(tc.body)); err == nil {
					t.Errorf("parents of %s = %v, want a refusal", tc.name, got)
				}
			}
		})
	}
}
