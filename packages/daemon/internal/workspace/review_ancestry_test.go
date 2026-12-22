package workspace

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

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
	store, err := openReviewObjectStore(t.Context(), run, f.ws.Dir)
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

func TestReviewMergeBaseRefusesWhenItCannotVerifyWhichAncestorIsBest(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	h := newReviewShadowedBase(f)
	f.checkout(h.head)
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	if base, err := store.mergeBase(t.Context(), h.base, h.head); err != nil || base != h.x {
		t.Fatalf("complete store: merge base = %s, %v; want %s", base, err, h.x)
	}
	if err := os.Remove(f.loose(h.m)); err != nil {
		t.Fatal(err)
	}
	if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, h.base, h.head, ""); !errors.Is(err, errIncompleteReviewWalk) || !strings.Contains(err.Error(), h.m) {
		t.Fatalf("diff from %s, %v; want the incomplete ancestry error naming missing parent %s", diff.From, err, h.m)
	}
}

// Of several best common ancestors, Git's merge-base takes the newest committer date, and at a tie
// the one its walk from the two tips reaches first: the walk takes the newest commit it has queued,
// and of one date the one it queued first. x and y are both best common ancestors of left and right,
// and each history dates every commit, so its tie and its walk are the same on every run.
func TestReviewMergeBaseKeepsGitsChoiceBetweenVerifiedBases(t *testing.T) {
	t.Parallel()
	for _, h := range []struct {
		name              string
		x, y, left, right int
		// The dates of a, b, c and d, where set: left merges a, a child of x, and b, a child of y,
		// and right merges c, a child of x, and d, a child of y. Otherwise left merges x and y, and
		// right merges y and x.
		sides []int
	}{
		{name: "x0 y0 left0 right0"},
		{name: "x0 y1 left1 right1", y: 1, left: 1, right: 1},
		{name: "x0 y0 left0 right1", right: 1},
		{name: "x10 y10 left9 right9", x: 10, y: 10, left: 9, right: 9},
		{name: "x0 y0 a0 b0 c0 d1 left1 right1", sides: []int{0, 0, 0, 1}, left: 1, right: 1},
		{name: "x0 y1 a1 b0 c2 d1 left1 right2", y: 1, sides: []int{1, 0, 2, 1}, left: 1, right: 2},
	} {
		t.Run(h.name, func(t *testing.T) {
			t.Parallel()
			f := newReviewFixture(t)
			root := f.at(0).commit("root", map[string]string{"notes.txt": "root\n"})
			x := f.at(h.x).commit("x", map[string]string{"x.txt": "x\n"})
			f.fixture.Run(f.ws.Clone, f.git, "switch", "--quiet", "--detach", root)
			y := f.at(h.y).commit("y", map[string]string{"y.txt": "y\n"})
			tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", root+"^{tree}")
			leftParents, rightParents := []string{x, y}, []string{y, x}
			if h.sides != nil {
				leftParents = []string{reviewFixtureCommitTree(f.at(h.sides[0]), tree, "a", x), reviewFixtureCommitTree(f.at(h.sides[1]), tree, "b", y)}
				rightParents = []string{reviewFixtureCommitTree(f.at(h.sides[2]), tree, "c", x), reviewFixtureCommitTree(f.at(h.sides[3]), tree, "d", y)}
			}
			left := reviewFixtureCommitTree(f.at(h.left), tree, "left", leftParents...)
			right := reviewFixtureCommitTree(f.at(h.right), tree, "right", rightParents...)
			f.checkout(right)
			candidates := strings.Fields(f.fixture.Run(f.ws.Clone, f.git, "merge-base", "--all", left, right))
			if len(candidates) != 2 || !slices.Contains(candidates, x) || !slices.Contains(candidates, y) {
				t.Fatalf("control: Git found bases %v, want %s and %s", candidates, x, y)
			}
			want := f.fixture.Run(f.ws.Clone, f.git, "-c", "core.commitGraph=false", "merge-base", left, right)
			store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(store.close)
			if got, err := store.mergeBase(t.Context(), left, right); err != nil || got != want {
				t.Fatalf("merge base = %s, %v; want Git's choice %s", got, err, want)
			}
		})
	}
}

// The same choice over histories drawn from a fixed seed, whose commits share a few dates. In the
// first, both tips merge 13 to 16 bases of one date and a few a second older, so the walk holds more
// than 12 commits of one date at once among commits of another: there, Go's unstable sorts can
// reorder entries that compare equal. In the second, the right tip is dated 0, the date Git also
// gives a commit whose committer line it cannot read.
func TestReviewMergeBaseKeepsGitsChoiceOverSeededHistories(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	root := f.at(0).commit("root", map[string]string{"notes.txt": "root\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", root+"^{tree}")
	const epoch = 1_700_000_000
	random := rand.New(rand.NewPCG(1682, 2915))
	dir := t.TempDir()
	dates := map[string]int{root: epoch}
	var paths, made []string
	// commit writes the object of a commit of tree with parents at date, and answers the ID Git
	// hashes it to. One hash-object command writes them all.
	commit := func(message string, date int, parents ...string) string {
		body := "tree " + tree + "\n"
		for _, parent := range parents {
			body += "parent " + parent + "\n"
		}
		identity := "Fixture <fixture@example.com> " + strconv.Itoa(date) + " +0000\n"
		body += "author " + identity + "committer " + identity + "\n" + message + "\n"
		sum := sha1.Sum([]byte("commit " + strconv.Itoa(len(body)) + "\x00" + body))
		id := hex.EncodeToString(sum[:])
		path := filepath.Join(dir, id)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		paths, made, dates[id] = append(paths, path), append(made, id), date
		return id
	}
	date := func() int { return epoch + random.IntN(3) }
	// pick is n of ids, or all of them where they are fewer, in a random order.
	pick := func(ids []string, n int) []string {
		picked := slices.Clone(ids)
		random.Shuffle(len(picked), func(i, j int) { picked[i], picked[j] = picked[j], picked[i] })
		return picked[:min(n, len(picked))]
	}
	type tips struct{ left, right string }
	// oneDate is n bases on the root dated when and older ones dated a second before, with a left
	// tip that merges them all in a random order and a right tip that merges them in the reverse of
	// it.
	oneDate := func(history, n, older, when, leftDate, rightDate int) tips {
		name := "history " + strconv.Itoa(history)
		var bases []string
		for i := range n + older {
			dated := when
			if i >= n {
				dated--
			}
			bases = append(bases, commit(name+" base "+strconv.Itoa(i), dated, root))
		}
		order := pick(bases, len(bases))
		reverse := slices.Clone(order)
		slices.Reverse(reverse)
		return tips{commit(name+" left", leftDate, order...), commit(name+" right", rightDate, reverse...)}
	}
	histories := []tips{
		oneDate(0, 13+random.IntN(4), 3+random.IntN(3), epoch, epoch, epoch+1),
		oneDate(1, 2+random.IntN(4), 0, date(), date(), 0),
	}
	// In the rest, two or more bases that both tips reach, and some that one tip reaches, take two
	// dates, so that bases tie often; each tip reaches each base directly or through a commit of its
	// own that merges one to three of them, and those commits take three dates, so the walk reaches
	// tied bases in an order that their dates decide.
	for history := 2; history < 16; history++ {
		name := "history " + strconv.Itoa(history)
		var bases []string
		for i := range 2 + random.IntN(5) {
			parent := root
			if len(bases) != 0 && random.IntN(4) == 0 {
				parent = bases[random.IntN(len(bases))]
			}
			bases = append(bases, commit(name+" base "+strconv.Itoa(i), epoch+random.IntN(2), parent))
		}
		shared := pick(bases, 2+random.IntN(len(bases)-1))
		tip := func(side string) string {
			var reach []string
			for _, base := range bases {
				if slices.Contains(shared, base) || random.IntN(2) == 0 {
					reach = append(reach, base)
				}
			}
			reach = pick(reach, len(reach))
			var parents []string
			for i := 0; len(reach) != 0; i++ {
				group := reach[:min(1+random.IntN(3), len(reach))]
				reach = reach[len(group):]
				if len(group) == 1 && random.IntN(2) == 0 {
					parents = append(parents, group[0])
				} else {
					parents = append(parents, commit(name+" "+side+" "+strconv.Itoa(i), date(), group...))
				}
			}
			return commit(name+" "+side, date(), parents...)
		}
		histories = append(histories, tips{tip("left"), tip("right")})
	}
	hashed := strings.Fields(f.fixture.Out(f.ws.Clone, slices.Concat([]string{f.git, "hash-object", "-t", "commit", "-w", "--"}, paths)...))
	if !slices.Equal(hashed, made) {
		t.Fatalf("control: Git hashed the seeded commits to %v, want %v", hashed, made)
	}
	f.checkout(root)
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	tied := make([]int, len(histories))
	ties := 0
	for history, h := range histories {
		bases := strings.Fields(f.fixture.Run(f.ws.Clone, f.git, "-c", "core.commitGraph=false", "merge-base", "--all", h.left, h.right))
		newest := slices.MaxFunc(bases, func(a, b string) int { return dates[a] - dates[b] })
		for _, base := range bases {
			if dates[base] == dates[newest] {
				tied[history]++
			}
		}
		if tied[history] > 1 {
			ties++
		}
		for _, pair := range [][2]string{{h.left, h.right}, {h.right, h.left}} {
			want := f.fixture.Run(f.ws.Clone, f.git, "-c", "core.commitGraph=false", "merge-base", pair[0], pair[1])
			if got, err := store.mergeBase(t.Context(), pair[0], pair[1]); err != nil || got != want {
				t.Errorf("seeded history %d: merge base of %s and %s = %s, %v; want Git's choice %s", history, pair[0], pair[1], got, err, want)
			}
		}
	}
	if tied[0] <= 12 || tied[1] < 2 || ties < len(histories)/2 {
		t.Errorf("control: the seeded histories hold %v best bases of their newest date, want more than 12 in the first, two or more in the second and in at least half", tied)
	}
}

func reviewFixtureCommitTree(f *reviewFixture, tree, message string, parents ...string) string {
	f.t.Helper()
	args := []string{f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit-tree", tree, "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return f.fixture.Run(f.ws.Clone, args...)
}

func TestReviewPreparationDoesNotNeedAMissingParentBelowTheMergeBase(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	old := f.commit("old", map[string]string{"notes.txt": "old\n"})
	fork := f.commit("fork", map[string]string{"notes.txt": "fork\n"})
	head := f.commit("head", map[string]string{"notes.txt": "head\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", fork+"^{tree}")
	base := reviewFixtureCommitTree(f, tree, "base", fork, old)
	f.checkout(head)
	if got := f.fixture.Run(f.ws.Clone, f.git, "merge-base", base, head); got != fork {
		t.Fatalf("control: merge base = %s, want %s", got, fork)
	}
	if err := os.Remove(f.loose(old)); err != nil {
		t.Fatal(err)
	}
	run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, ReviewOrigin{}); err != nil {
		t.Fatalf("prepare with only the older ancestor %s absent: %v", old, err)
	}
	if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, ""); err != nil || diff.From != fork {
		t.Fatalf("review diff = %+v, %v; want the verified base %s", diff, err, fork)
	}
}

func TestReviewPreparationDoesNotNeedAMissingAncestorBelowAReadableCommonOne(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	// CL/CR→C→O, X→O, Y→O. O is missing. C dominates O.
	// The parent order controls whether C or O enters the common batch first.
	o := f.commit("o", map[string]string{"notes.txt": "o\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", o+"^{tree}")
	c := reviewFixtureCommitTree(f, tree, "c", o)
	x := reviewFixtureCommitTree(f, tree, "x", o)
	y := reviewFixtureCommitTree(f, tree, "y", o)
	cl := reviewFixtureCommitTree(f, tree, "cl", c)
	cr := reviewFixtureCommitTree(f, tree, "cr", c)
	// Set up the workspace once; both subtests use it sequentially.
	anchor := reviewFixtureCommitTree(f, tree, "anchor", cr, y)
	f.checkout(anchor)
	type p2Case struct {
		name string
		base string
		head string
	}
	var cases []p2Case
	for _, tc := range []struct {
		name       string
		baseFirst  string
		baseSecond string
	}{
		{"c_before_o", cl, x},
		{"o_before_c", x, cl},
	} {
		base := reviewFixtureCommitTree(f, tree, "base-"+tc.name, tc.baseFirst, tc.baseSecond)
		head := reviewFixtureCommitTree(f, tree, "head-"+tc.name, cr, y)
		if got := f.fixture.Run(f.ws.Clone, f.git, "merge-base", base, head); got != c {
			t.Fatalf("control %s: merge base = %s, want %s", tc.name, got, c)
		}
		cases = append(cases, p2Case{tc.name, base, head})
	}
	if err := os.Remove(f.loose(o)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
			if err != nil {
				t.Fatal(err)
			}
			if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, tc.base, tc.head, ReviewOrigin{}); err != nil {
				t.Fatalf("prepare with the dominated common ancestor %s absent: %v", o, err)
			}
		})
	}
}

func TestReviewMergeBaseTieCannotSelectAnOlderAncestorOnABypass(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	old := f.at(5000).commit("old", map[string]string{"notes.txt": "old\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", old+"^{tree}")
	x := reviewFixtureCommitTree(f.at(3000), tree, "x", old)
	y := reviewFixtureCommitTree(f.at(4000), tree, "y", old)
	base := reviewFixtureCommitTree(f.at(6000), tree, "base", x, y, old)
	head := reviewFixtureCommitTree(f.at(7000), tree, "head", y, x, old)
	f.checkout(head)

	want := f.fixture.Run(f.ws.Clone, f.git, "-c", "core.commitGraph=false", "merge-base", base, head)
	boundary := filepath.Join(t.TempDir(), "shallow")
	if err := os.WriteFile(boundary, []byte(x+"\n"+y+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cut := f.fixture.Run(f.ws.Clone, f.git, "--shallow-file", boundary, "-c", "core.commitGraph=false", "merge-base", base, head)
	if cut != old || (want != x && want != y) {
		t.Fatalf("control: Git chose %s with ancestry and %s with cut bases, want %s or %s, then %s", want, cut, x, y, old)
	}
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	if got, err := store.mergeBase(t.Context(), base, head); err != nil || got != want {
		t.Fatalf("verified merge base = %s, %v; want Git's choice among the best bases %s", got, err, want)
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

func TestReviewCommitParentsAreTheLinesGitReads(t *testing.T) {
	t.Parallel()
	const (
		tree     = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
		one      = "1111111111111111111111111111111111111111"
		two      = "abcdef0123456789abcdef0123456789abcdef01"
		identity = "author A <a@example.com> 1 +0000\ncommitter A <a@example.com> 1 +0000\n"
	)
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"a root", "tree " + tree + "\n" + identity + "\nroot\n", nil},
		{"a merge", "tree " + tree + "\nparent " + one + "\nparent " + two + "\n" + identity + "\nmerge\n", []string{one, two}},
		{"a parent header after the committer", "tree " + tree + "\nparent " + one + "\n" + identity + "parent " + two + "\n\nhead\n", []string{one}},
		{"a parent in capitals", "tree " + tree + "\nparent " + strings.ToUpper(two) + "\n" + identity, []string{two}},
	} {
		if got, err := reviewCommitParents(tc.name, []byte(tc.body)); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("parents of %s = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ name, body string }{
		{"a commit that opens with its parent", "parent " + one + "\ntree " + tree + "\n" + identity},
		{"a tree of no full ID", "tree " + tree[:39] + "\n" + identity},
		{"a parent of no full ID", "tree " + tree + "\nparent " + one[:39] + "\n" + identity},
		{"a parent line that ends the commit", "tree " + tree + "\nparent " + one + "\n"},
	} {
		if got, err := reviewCommitParents(tc.name, []byte(tc.body)); err == nil {
			t.Errorf("parents of %s = %v, want a refusal", tc.name, got)
		}
	}
}
