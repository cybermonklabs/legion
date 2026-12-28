package workspace

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func (f *reviewFixture) at(when int) *reviewFixture {
	date := strconv.Itoa(1_700_000_000+when) + " +0000"
	dated := *f
	dated.fixture = f.fixture.With("GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	return &dated
}

func (f *reviewFixture) merge(message, other string) string {
	f.t.Helper()
	f.fixture.Run(f.ws.Clone, f.git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "merge", "--quiet", "--no-ff", "-m", message, other)
	return f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "HEAD")
}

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

func (f *reviewFixture) forgeCommitGraph(oid string) {
	f.t.Helper()
	f.fixture.Run(f.ws.Clone, f.git, "commit-graph", "write", "--reachable")
	path := filepath.Join(f.ws.Clone, ".git", "objects", "info", "commit-graph")
	graph, err := os.ReadFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(graph) < 8 || string(graph[:4]) != "CGPH" || graph[4] != 1 || graph[5] != 1 || graph[7] != 0 {
		f.t.Fatalf("unexpected commit-graph header % x", graph[:min(len(graph), 8)])
	}
	chunks := make(map[string][]byte)
	for i := range int(graph[6]) {
		entry := graph[8+12*i:]
		chunks[string(entry[:4])] = graph[binary.BigEndian.Uint64(entry[4:12]):binary.BigEndian.Uint64(entry[16:24])]
	}
	const entryBytes, parentNone = sha1.Size + 16, 0x70000000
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
	sum := sha1.Sum(graph[:len(graph)-sha1.Size])
	copy(graph[len(graph)-sha1.Size:], sum[:])
	if err := os.Chmod(path, 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, graph, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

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

	run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
	if err != nil {
		t.Fatal(err)
	}
	store, err := openReviewObjectStore(t.Context(), run, f.ws.Dir, reviewSHA1)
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
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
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

func TestReviewMergeBaseKeepsGitsChoiceBetweenVerifiedBases(t *testing.T) {
	t.Parallel()
	for _, h := range []struct {
		name              string
		x, y, left, right int
		sides             []int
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
			store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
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
	pick := func(ids []string, n int) []string {
		picked := slices.Clone(ids)
		random.Shuffle(len(picked), func(i, j int) { picked[i], picked[j] = picked[j], picked[i] })
		return picked[:min(n, len(picked))]
	}
	type tips struct{ left, right string }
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
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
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

func TestReviewDoesNotReconsiderACommonAncestorAlreadyProvedOlder(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t).at(1)
	old := f.commit("older candidate", map[string]string{"notes.txt": "root\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", old+"^{tree}")
	newer := reviewFixtureCommitTree(f, tree, "newer candidate", old)
	other := reviewFixtureCommitTree(f, tree, "independent candidate", old)
	left := reviewFixtureCommitTree(f, tree, "left", old, newer, other)
	right := reviewFixtureCommitTree(f, tree, "right", old, other, newer)
	f.checkout(right)
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	got, err := store.commonAncestors(t.Context(), left, right)
	want := []string{newer, other}
	slices.Sort(got)
	slices.Sort(want)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ancestry candidates = %v, %v; want %v without the older candidate %s", got, err, want, old)
	}
}

func TestReviewMergeBaseDoesNotReadMergeDenseHistoryBehindIt(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	const bits, layers = 7, 128
	const lanes, sideLength = 1 << bits, layers + 2
	var stream strings.Builder
	old := reviewImportDenseHistory(&stream, bits, layers, func(layer, _ int) int { return 2 + layer })
	mark := func(n int) string { return ":" + strconv.Itoa(n) }
	fork := old + lanes
	reviewImportCommit(&stream, "refs/heads/fork", fork, mark(old), layers+2, "fork")
	side := "refs/heads/side"
	for i := range sideLength {
		parent := fork + i
		if i == 0 {
			parent = old
		}
		reviewImportCommit(&stream, side, fork+i+1, mark(parent), layers+3+i, "side")
	}
	reviewImportCommit(&stream, "refs/heads/base", 0, mark(fork), layers+sideLength+3, "base")
	fmt.Fprintf(&stream, "merge %s\n", mark(fork+sideLength))
	reviewImportCommit(&stream, "refs/heads/review", 0, mark(fork), layers+sideLength+4, "head")
	const deepSideLength = 30
	deepSide := "refs/heads/deep-side"
	for i := range deepSideLength {
		parent := fork + sideLength + i
		if i == 0 {
			parent = old - 27*lanes
		}
		reviewImportCommit(&stream, deepSide, fork+sideLength+i+1, mark(parent), layers+3+i, "deep side")
	}
	reviewImportCommit(&stream, "refs/heads/deep-base", 0, mark(fork), layers+sideLength+3, "deep base")
	fmt.Fprintf(&stream, "merge %s\n", mark(fork+sideLength+deepSideLength))
	argv := []string{"git", "fast-import", "--quiet"}
	run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CloneTimeout, map[string]string{"git": f.git})
	result, err := run.Run(t.Context(), Command{Argv: argv, Dir: f.ws.Clone, Stdin: stream.String(), Timeout: CloneTimeout})
	if _, err := checkedResult(argv, result, err); err != nil {
		t.Fatal(err)
	}

	head := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "review")
	want := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "fork")
	f.checkout(head)
	for _, tc := range []struct {
		name, base string
		maxReads   int
	}{
		{"one_long_live_path", "base", 2 * sideLength},
		{"side_joins_deep_wide_history", "deep-base", 64 * lanes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", tc.base)
			store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(store.close)
			got, err := store.mergeBase(t.Context(), base, head)
			if err != nil || got != want {
				t.Fatalf("merge base = %q, %v after %d verified objects; want %s", got, err, store.readObjects, want)
			}
			if store.readObjects > tc.maxReads {
				t.Fatalf("merge base read %d objects, want at most %d without reading the older history", store.readObjects, tc.maxReads)
			}
			t.Logf("merge base verified %d objects", store.readObjects)
		})
	}
	t.Run("missing_long_side_path", func(t *testing.T) {
		receiver := newReviewFixture(t)
		missing := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "base")
		receiver.fixture.Run(receiver.ws.Clone, receiver.git, "fetch", "--quiet", "--no-tags", f.ws.Clone, head)
		receiver.checkout(head)
		if _, err := receiver.fixture.Try(receiver.ws.Clone, receiver.git, "cat-file", "-e", missing); err == nil {
			t.Fatal("the receiver already holds the side path")
		}
		store, err := openReviewRead(t.Context(), procgroup.NoReaper, receiver.git, receiver.ws.Dir, reviewSHA1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(store.close)
		origin := ReviewOrigin{URL: f.ws.Clone, credential: func() (remote, error) { return remote{}, nil }}
		if _, err := store.prepare(t.Context(), head, missing, origin, true); err != nil {
			t.Fatalf("prepare with a missing side path: %v after %d verified objects", err, store.readObjects)
		}
		if store.readObjects > 4*sideLength {
			t.Fatalf("preparation verified %d objects for a missing %d-commit side path", store.readObjects, sideLength)
		}
		t.Logf("preparation with a missing side path verified %d objects", store.readObjects)
	})
}

func reviewImportDenseHistory(stream *strings.Builder, bits, layers int, date func(layer, lane int) int) int {
	const history = "refs/heads/history"
	lanes := 1 << bits
	mark := func(n int) string { return ":" + strconv.Itoa(n) }
	reviewImportCommit(stream, history, 1, "", date(0, 0)-1, "root")
	for i := range lanes {
		reviewImportCommit(stream, history, 2+i, ":1", date(0, i), mark(i))
	}
	for layer := 1; layer < layers; layer++ {
		prev := 2 + (layer-1)*lanes
		for i := range lanes {
			reviewImportCommit(stream, history, prev+lanes+i, mark(prev+i), date(layer, i), "merge")
			fmt.Fprintf(stream, "merge %s\n", mark(prev+(i^(1<<(layer%bits)))))
		}
	}
	return 2 + (layers-1)*lanes
}

func TestReviewBoundsStaleReadsWithDistinctDates(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	const bits, layers, sideLength = 9, 32, 34
	const lanes = 1 << bits
	const forkDate = 10_000 + lanes*layers
	var stream strings.Builder
	mark := func(n int) string { return ":" + strconv.Itoa(n) }
	old := reviewImportDenseHistory(&stream, bits, layers, func(layer, lane int) int {
		return 10_000 + layer*lanes + lane
	})
	fork := old + lanes
	reviewImportCommit(&stream, "refs/heads/fork", fork, mark(old), forkDate, "fork")
	reviewImportCommit(&stream, "refs/heads/review", 0, mark(fork), forkDate+sideLength+2, "head")
	cases := []struct {
		name   string
		first  int
		budget int
	}{
		{"fair_dates", forkDate + 1, 2 * sideLength},
		{"backdated", 1, 200 * sideLength},
	}
	for n, tc := range cases {
		parent := old
		for i := range sideLength {
			id := fork + n*sideLength + i + 1
			reviewImportCommit(&stream, "refs/heads/side-"+tc.name, id, mark(parent), tc.first+i, "side")
			parent = id
		}
		reviewImportCommit(&stream, "refs/heads/"+tc.name, 0, mark(fork), forkDate+sideLength+1, "base")
		fmt.Fprintf(&stream, "merge %s\n", mark(parent))
	}
	argv := []string{"git", "fast-import", "--quiet"}
	run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CloneTimeout, map[string]string{"git": f.git})
	result, err := run.Run(t.Context(), Command{Argv: argv, Dir: f.ws.Clone, Stdin: stream.String(), Timeout: CloneTimeout})
	if _, err := checkedResult(argv, result, err); err != nil {
		t.Fatal(err)
	}
	head := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "review")
	want := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "fork")
	f.checkout(head)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", tc.name)
			if gitBase := f.fixture.Run(f.ws.Clone, f.git, "-c", "core.commitGraph=false", "merge-base", "--all", base, head); gitBase != want {
				t.Fatalf("control: Git merge base = %s; want %s", gitBase, want)
			}
			store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
			if err != nil {
				t.Fatal(err)
			}
			store.limits.readObjects = 24_000
			t.Cleanup(store.close)
			got, err := store.mergeBase(t.Context(), base, head)
			if err != nil || got != want {
				t.Fatalf("merge base = %q, %v after %d verified commits; want %s", got, err, store.readObjects, want)
			}
			t.Logf("merge base verified %d commits", store.readObjects)
			if store.readObjects > tc.budget {
				t.Fatalf("verified %d commits, want at most %d for a %d-commit side path", store.readObjects, tc.budget, sideLength)
			}
		})
	}
}

func TestReviewPreparationBatchesCommitReadsAcrossDates(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	const branches = 256
	var stream strings.Builder
	mark := 0
	id := func(n int) string { return ":" + strconv.Itoa(n) }
	add := func(ref, message string, parents ...int) int {
		mark++
		from := ""
		if len(parents) != 0 {
			from = id(parents[0])
			parents = parents[1:]
		}
		reviewImportCommit(&stream, "refs/heads/"+ref, mark, from, mark, message)
		for _, parent := range parents {
			fmt.Fprintf(&stream, "merge %s\n", id(parent))
		}
		return mark
	}
	old := add("history", "old")
	fork := add("fork", "fork", old)
	add("review", "head", fork)
	level := make([]int, branches)
	for i := range level {
		level[i] = add("side", "side", old)
	}
	for len(level) > 1 {
		for i := 0; i < len(level); i += 2 {
			level[i/2] = add("side", "join side branches", level[i], level[i+1])
		}
		level = level[:len(level)/2]
	}
	add("base", "base", fork, level[0])
	argv := []string{"git", "fast-import", "--quiet"}
	setUp := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CloneTimeout, map[string]string{"git": f.git})
	result, err := setUp.Run(t.Context(), Command{Argv: argv, Dir: f.ws.Clone, Stdin: stream.String(), Timeout: CloneTimeout})
	if _, err := checkedResult(argv, result, err); err != nil {
		t.Fatal(err)
	}

	held := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "review")
	side := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "base")
	f.checkout(held)
	for _, tc := range []struct {
		name    string
		missing bool
	}{
		{"both_present", false},
		{"base_missing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receiver, origin := f, ReviewOrigin{}
			if tc.missing {
				receiver = newReviewFixture(t)
				receiver.fixture.Run(receiver.ws.Clone, receiver.git, "fetch", "--quiet", "--no-tags", f.ws.Clone, held)
				receiver.checkout(held)
				if _, err := receiver.fixture.Try(receiver.ws.Clone, receiver.git, "cat-file", "-e", side); err == nil {
					t.Fatal("the receiver already holds the recorded base")
				}
				origin = ReviewOrigin{URL: f.ws.Clone, credential: func() (remote, error) { return remote{}, nil }}
			}
			run := &reviewCommandLog{Runner: NewRunnerIn(procgroup.NoReaper, receiver.fixture.Env, CommandTimeout, map[string]string{"git": receiver.git})}
			store, err := openReviewObjectStore(t.Context(), run, receiver.ws.Dir, reviewSHA1)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(store.close)
			if _, err := store.prepare(t.Context(), side, held, origin, true); err != nil {
				t.Fatal(err)
			}
			var reads, fetches int
			for _, args := range run.argv {
				switch {
				case slices.Contains(args, "cat-file") && slices.Contains(args, "--batch"):
					reads++
				case slices.Contains(args, "fetch"):
					fetches++
				}
			}
			if tc.missing != (fetches > 0) || store.readObjects < branches {
				t.Fatalf("fixture did not exercise preparation: verified %d objects, %d fetches", store.readObjects, fetches)
			}
			t.Logf("preparation verified %d objects in %d cat-file body reads (%d Git commands, %d fetches)", store.readObjects, reads, len(run.argv), fetches)
			if reads == 0 || reads > branches/4 {
				t.Fatalf("preparation used %d cat-file body reads for %d side branches, want 1 to %d", reads, branches, branches/4)
			}
		})
	}
}

type reviewKilledGit struct {
	reviewCommandLog
	kills int
}

type reviewCutAnswers struct {
	io.Writer
	left int
	kill context.CancelFunc
}

func (w *reviewCutAnswers) Write(p []byte) (int, error) {
	if w.left -= len(p); w.left < 0 {
		w.kill()
		return 0, errors.New("the test killed Git here")
	}
	return w.Writer.Write(p)
}

func (r *reviewKilledGit) Run(ctx context.Context, command Command) (Result, error) {
	if command.stdout != nil && r.kills > 0 {
		r.kills--
		var kill context.CancelFunc
		ctx, kill = context.WithCancel(ctx)
		defer kill()
		command.stdout = &reviewCutAnswers{command.stdout, 5000, kill}
	}
	return r.reviewCommandLog.Run(ctx, command)
}

func TestReviewPreparationReadsLongBranchesInFewGitCommands(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	const length, most = 400, 20
	var stream strings.Builder
	reviewImportCommit(&stream, "refs/heads/fork", 1, "", 0, "fork")
	from := ":1"
	for i := range length {
		reviewImportCommit(&stream, "refs/heads/base", 0, from, 2*i+1, "base")
		reviewImportCommit(&stream, "refs/heads/review", 0, from, 2*i+2, "head")
		from = ""
	}
	argv := []string{"git", "-c", "fastimport.unpackLimit=" + strconv.Itoa(4*length), "fast-import", "--quiet"}
	setUp := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CloneTimeout, map[string]string{"git": f.git})
	result, err := setUp.Run(t.Context(), Command{Argv: argv, Dir: f.ws.Clone, Stdin: stream.String(), Timeout: CloneTimeout})
	if _, err := checkedResult(argv, result, err); err != nil {
		t.Fatal(err)
	}
	ids := strings.Fields(f.fixture.Run(f.ws.Clone, f.git, "rev-parse", "fork", "base", "review", "review~200"))
	fork, base, head, midway := ids[0], ids[1], ids[2], ids[3]
	f.checkout(head)
	whole := filepath.Join(f.root, "whole.git")
	f.fixture.Run(f.root, f.git, "clone", "--quiet", "--bare", "--no-local", f.ws.Clone, whole)
	for _, tc := range []struct {
		name    string
		kills   int
		missing bool
	}{
		{"every_commit_held", 0, false},
		{"git_killed_midway", 3, false},
		{"a_commit_missing_midway", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.missing {
				if err := os.Remove(f.loose(midway)); err != nil {
					t.Fatal(err)
				}
			}
			run := &reviewKilledGit{reviewCommandLog{Runner: setUp}, tc.kills}
			store, err := openReviewObjectStore(t.Context(), run, f.ws.Dir, reviewSHA1)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(store.close)
			origin := ReviewOrigin{URL: whole, credential: func() (remote, error) { return remote{}, nil }}
			if _, err := store.prepare(t.Context(), base, head, origin, true); err != nil {
				t.Fatal(err)
			}
			fetched := slices.ContainsFunc(run.argv, func(argv []string) bool { return slices.Contains(argv, "fetch") })
			t.Logf("preparation verified %d commits with %d Git commands", store.readObjects, len(run.argv))
			if run.kills != 0 || fetched != tc.missing || store.readObjects != 2*length+1 {
				t.Errorf("preparation left %d kills, fetched = %t and verified %d commits, want 0, %t and %d", run.kills, fetched, store.readObjects, tc.missing, 2*length+1)
			}
			if len(run.argv) > most {
				t.Errorf("preparation of two branches of %d commits ran %d Git commands, want at most %d", length, len(run.argv), most)
			}
			if got, err := store.mergeBase(t.Context(), base, head); err != nil || got != fork {
				t.Errorf("merge base = %q, %v; want %s", got, err, fork)
			}
		})
	}
}

func TestReviewReadOfACommitRemovedAfterItsSizeWasReadDoesNotWait(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t).at(1)
	id := f.commit("root", map[string]string{"notes.txt": "root\n"})
	f.checkout(id)
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	store.running = make(map[string]*reviewGitProcess)
	defer store.endGit()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	sizes, err := store.sizes(ctx, "commit", []string{id})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.loose(id)); err != nil {
		t.Fatal(err)
	}
	_, err = store.readChunk(ctx, store.objects, "commit", []string{id}, sizes, sizes[0])
	var unreadable *reviewObjectError
	if !errors.As(err, &unreadable) {
		t.Errorf("read of a commit removed after its size was read = %v, want the commit named as unreadable", err)
	}
}

type reviewEndlessGit struct{ Runner }

func (reviewEndlessGit) Run(ctx context.Context, _ Command) (Result, error) {
	<-ctx.Done()
	return Result{}, ctx.Err()
}

func TestReviewStopsAGitThatDoesNotEndWithItsInput(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	store := &reviewObjectStore{run: reviewEndlessGit{}}
	git, err := store.startGit(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	git.end()
	if err := ctx.Err(); err != nil {
		t.Errorf("Git ended only with the search's own context: %v", err)
	}
}

type reviewScriptedGit struct {
	Runner
	answer string
}

func (r reviewScriptedGit) Run(_ context.Context, command Command) (Result, error) {
	_, err := io.WriteString(command.stdout, r.answer)
	return Result{}, err
}

func TestReviewRefusesABrokenAnswerAndIsDoneWithItsQuestions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, answer string }{
		{"git_ended", ""},
		{"body_without_its_newline", "id commit 3\nabcX"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &reviewObjectStore{run: reviewScriptedGit{answer: tc.answer}}
			git, err := store.startGit(t.Context(), "", nil)
			if err != nil {
				t.Fatal(err)
			}
			questions := []string{"id"}
			answer, err := git.ask("commit", questions, []int64{3}, 0, CommandTimeout)
			questions[0] = "the walk's next commit"
			git.end()
			if err == nil {
				t.Errorf("the reader took the answer %q", answer)
			}
		})
	}
}

func TestReviewMergeBasePrunesHistoryWithEqualCommitDates(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t).at(1)
	old := f.commit("root", map[string]string{"notes.txt": "root\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", old+"^{tree}")
	for range 32 {
		old = reviewFixtureCommitTree(f, tree, "old", old)
	}
	older := reviewFixtureCommitTree(f, tree, "older parent of fork", old)
	fork := reviewFixtureCommitTree(f, tree, "fork", older)
	side := reviewFixtureCommitTree(f, tree, "side", old)
	base := reviewFixtureCommitTree(f, tree, "base", fork, side)
	head := reviewFixtureCommitTree(f, tree, "head", fork)
	f.checkout(head)
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	if got, err := store.mergeBase(t.Context(), base, head); err != nil || got != fork {
		t.Fatalf("merge base = %q, %v; want %s", got, err, fork)
	}
	if store.readObjects > 6 {
		t.Fatalf("merge base verified %d objects; want at most 6 without the older chain", store.readObjects)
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

func TestReviewDiffRejectsCorruptionOnAMergedSideBranch(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	root := f.at(1).commit("root", map[string]string{"notes.txt": "root\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", root+"^{tree}")
	olderSide := reviewFixtureCommitTree(f.at(2), tree, "older side commit", root)
	side := olderSide
	for date := 3; date < 12; date++ {
		side = reviewFixtureCommitTree(f.at(date), tree, "side commit", side)
	}
	base := reviewFixtureCommitTree(f.at(20), tree, "recorded base", root)
	train := reviewFixtureCommitTree(f.at(21), tree, "train commit", base)
	head := reviewFixtureCommitTree(f.at(22), tree, "review merge", side, train)
	f.checkout(head)
	if got := f.fixture.Run(f.ws.Clone, f.git, "merge-base", "--all", base, head); got != base {
		t.Fatalf("Git merge base = %s, want the recorded base %s", got, base)
	}
	diff := func() (ReviewDiff, error) {
		return ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
	}
	if got, err := diff(); err != nil || got.From != base {
		t.Fatalf("verified diff on intact history: %+v, %v", got, err)
	}

	other := reviewFixtureCommitTree(f.at(2), tree, "different side commit", root)
	body, err := os.ReadFile(f.loose(other))
	if err != nil {
		t.Fatal(err)
	}
	f.overwrite(olderSide, body)
	if _, err := diff(); err == nil || !strings.Contains(err.Error(), olderSide) {
		t.Errorf("diff with corrupt merged commit returned %v, want refusal naming %s", err, olderSide)
	}
	if err := os.Remove(f.loose(olderSide)); err != nil {
		t.Fatal(err)
	}
	if _, err := diff(); !errors.Is(err, errIncompleteReviewWalk) || !strings.Contains(err.Error(), olderSide) {
		t.Errorf("diff with missing merged commit returned %v, want incomplete ancestry naming %s", err, olderSide)
	}
}

func TestReviewDiffExcludesHistoryFromEveryVerifiedMergeBase(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	root := f.at(1).commit("root", map[string]string{"notes.txt": "root\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", root+"^{tree}")
	left := reviewFixtureCommitTree(f.at(2), tree, "left", root)
	right := reviewFixtureCommitTree(f.at(3), tree, "right", root)
	base := reviewFixtureCommitTree(f.at(4), tree, "base merge", left, right)
	head := reviewFixtureCommitTree(f.at(5), tree, "review merge", right, left)
	f.checkout(head)
	bases := strings.Fields(f.fixture.Run(f.ws.Clone, f.git, "merge-base", "--all", base, head))
	if len(bases) != 2 {
		t.Fatalf("Git found %d merge bases, want 2: %v", len(bases), bases)
	}
	trace := &reviewCommandLog{Runner: NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})}
	store, err := openReviewObjectStore(t.Context(), trace, f.ws.Dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	if _, err := store.pullDiff(t.Context(), base, head, "", ReviewOrigin{}); err != nil {
		t.Fatal(err)
	}
	var exclusions []string
	for _, args := range trace.argv {
		if !slices.Contains(args, "--boundary") || slices.Contains(args, "--ancestry-path") {
			continue
		}
		for _, arg := range args {
			if id, excluded := strings.CutPrefix(arg, "^"); excluded {
				exclusions = append(exclusions, id)
			}
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(exclusions)), slices.Sorted(slices.Values(bases))) {
		t.Errorf("review range excludes %v, want Git's merge bases %v", exclusions, bases)
	}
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

func TestReviewMergeBaseDoesNotNeedOlderMissingCommitWithBackdatedPaths(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	old := f.at(1).commit("old", map[string]string{"notes.txt": "old\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", old+"^{tree}")
	fork := reviewFixtureCommitTree(f.at(100), tree, "fork", old)
	step := reviewFixtureCommitTree(f.at(2), tree, "step", fork)
	side := reviewFixtureCommitTree(f.at(3), tree, "side", step)
	base := reviewFixtureCommitTree(f.at(101), tree, "base", fork)
	merge := reviewFixtureCommitTree(f.at(101), tree, "base with side", fork, side)
	head := reviewFixtureCommitTree(f.at(102), tree, "head", fork)
	f.checkout(head)
	if err := os.Remove(f.loose(old)); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, base, head string }{
		{"head_reaches_base_later", base, side},
		{"old_parent_is_stale_while_side_is_live", merge, head},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(store.close)
			if got, err := store.mergeBase(t.Context(), tc.base, tc.head); err != nil || got != fork {
				t.Fatalf("merge base = %q, %v; want %s without the missing older commit", got, err, fork)
			}
		})
	}
}

func TestReviewIgnoresMissingOlderCommitWhenLivePathsCloseAtDifferentDates(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	old := f.at(1).commit("old", map[string]string{"notes.txt": "old\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", old+"^{tree}")
	older := reviewFixtureCommitTree(f.at(90), tree, "older parent", old)
	fork := reviewFixtureCommitTree(f.at(100), tree, "fork", older)
	x := reviewFixtureCommitTree(f.at(95), tree, "x", fork)
	y := reviewFixtureCommitTree(f.at(96), tree, "y", fork)
	sideA := reviewFixtureCommitTree(f.at(3), tree, "side A", x)
	sideB := reviewFixtureCommitTree(f.at(4), tree, "side B", y)
	base := reviewFixtureCommitTree(f.at(110), tree, "base", fork, sideA, sideB)
	head := reviewFixtureCommitTree(f.at(111), tree, "head", fork)
	p := reviewFixtureCommitTree(f.at(90), tree, "p", older)
	farFork := reviewFixtureCommitTree(f.at(100), tree, "far fork", p)
	stepA := reviewFixtureCommitTree(f.at(2), tree, "step A", farFork)
	stepB := reviewFixtureCommitTree(f.at(3), tree, "step B", stepA)
	farSide := reviewFixtureCommitTree(f.at(4), tree, "far side", stepB)
	farBase := reviewFixtureCommitTree(f.at(110), tree, "far base", farFork, farSide)
	farHead := reviewFixtureCommitTree(f.at(111), tree, "far head", farFork)
	q := reviewFixtureCommitTree(f.at(100), tree, "stale grandparent", old)
	batchParent := reviewFixtureCommitTree(f.at(100), tree, "stale parent", q)
	batchFork := reviewFixtureCommitTree(f.at(100), tree, "batch fork", batchParent)
	u := reviewFixtureCommitTree(f.at(100), tree, "path to fork", batchFork)
	newSide := reviewFixtureCommitTree(f.at(200), tree, "new side", u)
	oldSide := reviewFixtureCommitTree(f.at(10), tree, "old side", old)
	batchBase := reviewFixtureCommitTree(f.at(210), tree, "batch base", batchFork, newSide, oldSide)
	batchHead := reviewFixtureCommitTree(f.at(211), tree, "batch head", batchFork)
	firstBase := reviewFixtureCommitTree(f.at(1), tree, "first common ancestor")
	betterBase := reviewFixtureCommitTree(f.at(100), tree, "better base", firstBase, old)
	leftSide := reviewFixtureCommitTree(f.at(150), tree, "left side", betterBase)
	rightPath := reviewFixtureCommitTree(f.at(120), tree, "right path to better base", betterBase)
	rightSide := reviewFixtureCommitTree(f.at(200), tree, "right side", rightPath)
	betterLeft := reviewFixtureCommitTree(f.at(212), tree, "left with better base", firstBase, leftSide, oldSide)
	betterRight := reviewFixtureCommitTree(f.at(213), tree, "right with better base", firstBase, rightSide)
	missingStale := reviewFixtureCommitTree(f.at(1), tree, "missing on another stale path")
	proof := reviewFixtureCommitTree(f.at(5), tree, "proof old is dominated", old)
	proofParent := reviewFixtureCommitTree(f.at(175), tree, "proof parent", proof)
	firstStale := reviewFixtureCommitTree(f.at(200), tree, "first stale", proofParent)
	secondStale := reviewFixtureCommitTree(f.at(150), tree, "second stale", missingStale)
	staleFork := reviewFixtureCommitTree(f.at(210), tree, "fork with stale paths", firstStale, secondStale)
	liveSide := reviewFixtureCommitTree(f.at(100), tree, "live path to old side", oldSide)
	staleLeft := reviewFixtureCommitTree(f.at(220), tree, "base with stale paths", staleFork, liveSide)
	staleRight := reviewFixtureCommitTree(f.at(221), tree, "head with stale paths", staleFork)
	f.checkout(head)
	for _, missing := range []string{old, missingStale} {
		if err := os.Remove(f.loose(missing)); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct{ name, base, head, want string }{
		{"two_live_date_groups", base, head, fork},
		{"stale_path_gets_several_edges_ahead", farBase, farHead, farFork},
		{"live_batch_does_not_skip_dominating_stale_path", batchBase, batchHead, batchFork},
		{"live_batch_finds_better_base_before_requesting_missing_commit", betterLeft, betterRight, betterBase},
		{"stale_batch_does_not_repair_before_dominating_another_path", staleLeft, staleRight, staleFork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
			if err != nil {
				t.Fatal(err)
			}
			if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, tc.base, tc.head, ReviewOrigin{}); err != nil {
				t.Errorf("prepare with only an older ancestor missing: %v", err)
			}
			if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, tc.base, tc.head, ""); err != nil || diff.From != tc.want {
				t.Errorf("review diff = %+v, %v; want the verified base %s", diff, err, tc.want)
			}
		})
	}
}

func TestReviewKeepsStaleProofAllowanceWhenReadingAhead(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	missing := f.at(1).commit("older ancestor", map[string]string{"notes.txt": "root\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", missing+"^{tree}")
	commit := func(date int, name string, parents ...string) string {
		return reviewFixtureCommitTree(f.at(date), tree, name, parents...)
	}
	q := commit(100, "proof", missing)
	p := commit(200, "parent of proof", q)
	a := commit(200, "stale priority path", p)
	roots := make([]string, 61)
	for i := range roots {
		roots[i] = commit(1, fmt.Sprintf("old root %d", i))
	}
	b := commit(150, "stale wide path", roots...)
	fork := commit(300, "fork", a, b)
	side := commit(10, "live path", missing)
	base := commit(400, "base", fork, side)
	head := commit(401, "head", fork)
	f.checkout(head)
	if err := os.Remove(f.loose(missing)); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T) {
		t.Helper()
		run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
		if err != nil {
			t.Fatal(err)
		}
		if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, ReviewOrigin{}); err != nil {
			t.Errorf("prepare with only older commits missing: %v", err)
		}
		if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, ""); err != nil || diff.From != fork {
			t.Errorf("review diff = %+v, %v; want the verified base %s", diff, err, fork)
		}
	}
	t.Run("later_date_present", check)
	if err := os.Remove(f.loose(roots[0])); err != nil {
		t.Fatal(err)
	}
	t.Run("later_date_missing", check)
}

func TestReviewMergeBaseDoesNotScanHistoryBehindABackdatedBase(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	const longHistory = 320
	history := make([]string, longHistory)
	history[0] = f.at(10_000).commit("root", map[string]string{"notes.txt": "root\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", history[0]+"^{tree}")
	for i := 1; i < len(history); i++ {
		history[i] = reviewFixtureCommitTree(f.at(10_000+i), tree, "older", history[i-1])
	}
	f.checkout(history[len(history)-1])
	for _, size := range []int{64, longHistory} {
		t.Run(fmt.Sprintf("%d_commits", size), func(t *testing.T) {
			side := reviewFixtureCommitTree(f.at(20_000), tree, "side", history[size-2])
			for _, tc := range []struct {
				name string
				date int
			}{
				{"fair_date", 22_000},
				{"backdated", 5},
			} {
				t.Run(tc.name, func(t *testing.T) {
					fork := reviewFixtureCommitTree(f.at(tc.date), tree, "fork", history[size-1])
					base := reviewFixtureCommitTree(f.at(30_000), tree, "base", fork, side)
					head := reviewFixtureCommitTree(f.at(30_001), tree, "head", fork)
					store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(store.close)
					got, err := store.mergeBase(t.Context(), base, head)
					if err != nil || got != fork {
						t.Fatalf("merge base = %s, %v; want %s", got, err, fork)
					}
					t.Logf("verified %d objects with %d commits below the merge base", store.readObjects, size)
					if store.readObjects > 6 {
						t.Fatalf("verified %d objects, want at most 6 without reading history behind the base", store.readObjects)
					}
				})
			}
		})
	}
}

func TestReviewStaleProbeDoesNotRequireAnOversizeAncestor(t *testing.T) {
	f := newReviewFixture(t)
	const limit = 1024
	old := f.at(1).commit(strings.Repeat("x", 2*limit), map[string]string{"notes.txt": "root\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", old+"^{tree}")
	fork := reviewFixtureCommitTree(f.at(5), tree, "backdated fork", old)
	rejoin := reviewFixtureCommitTree(f.at(100), tree, "rejoin", fork)
	side := reviewFixtureCommitTree(f.at(200), tree, "side", rejoin)
	base := reviewFixtureCommitTree(f.at(300), tree, "base", fork, side)
	head := reviewFixtureCommitTree(f.at(301), tree, "head", fork)
	f.checkout(head)

	x := reviewFixtureCommitTree(f.at(119), tree, "join reached by stale work")
	stalePath := reviewFixtureCommitTree(f.at(190), tree, "proof path", x)
	a := reviewFixtureCommitTree(f.at(200), tree, "earlier stale date", stalePath)
	b := reviewFixtureCommitTree(f.at(150), tree, "later stale date", old)
	staleFork := reviewFixtureCommitTree(f.at(300), tree, "fork with stale work", a, b)
	staleSide := reviewFixtureCommitTree(f.at(120), tree, "side to stale proof", x)
	staleBase := reviewFixtureCommitTree(f.at(400), tree, "stale read base", staleFork, staleSide)
	staleHead := reviewFixtureCommitTree(f.at(401), tree, "stale read head", staleFork)

	early := reviewFixtureCommitTree(f.at(1), tree, "earlier common candidate")
	later := reviewFixtureCommitTree(f.at(100), tree, "better candidate", early, old)
	leftSide := reviewFixtureCommitTree(f.at(150), tree, "left path to better candidate", later)
	rightPath := reviewFixtureCommitTree(f.at(120), tree, "right path to better candidate", later)
	rightSide := reviewFixtureCommitTree(f.at(200), tree, "right side", rightPath)
	oldSide := reviewFixtureCommitTree(f.at(10), tree, "side to oversize commit", old)
	liveBase := reviewFixtureCommitTree(f.at(400), tree, "live read base", early, leftSide, oldSide)
	liveHead := reviewFixtureCommitTree(f.at(401), tree, "live read head", early, rightSide)
	setReviewLimits(t, func(limits *reviewBounds) { limits.objectBytes = limit })
	run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("required_object", func(t *testing.T) {
		err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, old, head, ReviewOrigin{})
		if !errors.Is(err, errReviewTooLarge) || !strings.Contains(err.Error(), old) {
			t.Errorf("prepare = %v; want the required oversize commit %s refused", err, old)
		}
		_, err = ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, old, head, "")
		if !errors.Is(err, errReviewTooLarge) || !strings.Contains(err.Error(), old) {
			t.Errorf("diff = %v; want the required oversize commit %s refused", err, old)
		}
	})
	for _, tc := range []struct{ name, base, head, want string }{
		{"optional_probe", base, head, fork},
		{"later_stale_date", staleBase, staleHead, staleFork},
		{"later_live_date", liveBase, liveHead, later},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, tc.base, tc.head, ReviewOrigin{}); err != nil {
				t.Errorf("prepare with only an older commit over the object limit: %v", err)
			}
			if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, tc.base, tc.head, ""); err != nil || diff.From != tc.want {
				t.Errorf("review diff = %+v, %v; want the verified base %s", diff, err, tc.want)
			}
		})
	}
}

func TestReviewProvesMissingCommitIsDominatedBeforeRequestingIt(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	old := f.at(30).commit("old", map[string]string{"notes.txt": "old\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", old+"^{tree}")
	older := reviewFixtureCommitTree(f.at(40), tree, "older", old)
	fork := reviewFixtureCommitTree(f.at(50), tree, "fork", older)
	olderSide := reviewFixtureCommitTree(f.at(45), tree, "older side", old)
	newerSide := reviewFixtureCommitTree(f.at(60), tree, "newer side", old)
	control := reviewFixtureCommitTree(f.at(100), tree, "control", fork, olderSide)
	base := reviewFixtureCommitTree(f.at(100), tree, "base", fork, newerSide)
	head := reviewFixtureCommitTree(f.at(101), tree, "head", fork)
	f.checkout(head)
	if err := os.Remove(f.loose(old)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, base string }{
		{"dominated_path_first", control},
		{"missing_path_first", base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
			if err != nil {
				t.Fatal(err)
			}
			if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, tc.base, head, ReviewOrigin{}); err != nil {
				t.Errorf("prepare with only an older ancestor missing: %v", err)
			}
			if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, tc.base, head, ""); err != nil || diff.From != fork {
				t.Errorf("review diff = %+v, %v; want the verified base %s", diff, err, fork)
			}
		})
	}
}

func TestReviewUsesShorterPathWhenCheckingWhetherToRepair(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	old := f.at(1).commit("old", map[string]string{"notes.txt": "old\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", old+"^{tree}")
	commit := func(date int, name string, parents ...string) string {
		return reviewFixtureCommitTree(f.at(date), tree, name, parents...)
	}
	older := old
	for range 4 {
		older = commit(100, "older path", older)
	}
	fork := commit(100, "fork", older)
	y := commit(5, "y", fork)
	x := commit(5, "x", y)
	long := commit(10, "long parent", x)
	for range 4 {
		long = commit(200, "long path", long)
	}
	short := commit(11, "short parent", x)
	short = commit(150, "short path", short)
	base := commit(201, "base", fork, long, short)
	head := commit(202, "head", fork)
	f.checkout(head)
	if err := os.Remove(f.loose(old)); err != nil {
		t.Fatal(err)
	}
	run, err := reviewReaderRunner(procgroup.NoReaper, f.git)
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareReviewObjects(t.Context(), run, f.ws.Dir, base, head, ReviewOrigin{}); err != nil {
		t.Errorf("prepare with only the older ancestor missing: %v", err)
	}
	if diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, ""); err != nil || diff.From != fork {
		t.Errorf("review diff = %+v, %v; want the verified base %s", diff, err, fork)
	}
}

func TestReviewPreparationDoesNotNeedAMissingAncestorBelowAReadableCommonOne(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	o := f.commit("o", map[string]string{"notes.txt": "o\n"})
	tree := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", o+"^{tree}")
	c := reviewFixtureCommitTree(f, tree, "c", o)
	x := reviewFixtureCommitTree(f, tree, "x", o)
	y := reviewFixtureCommitTree(f, tree, "y", o)
	cl := reviewFixtureCommitTree(f, tree, "cl", c)
	cr := reviewFixtureCommitTree(f, tree, "cr", c)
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
	store, err := openReviewRead(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, reviewSHA1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	if got, err := store.mergeBase(t.Context(), base, head); err != nil || got != want {
		t.Fatalf("verified merge base = %s, %v; want Git's choice among the best bases %s", got, err, want)
	}
}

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
		if got, err := reviewCommitParents(reviewSHA1, tc.name, []byte(tc.body)); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("parents of %s = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ name, body string }{
		{"a commit that opens with its parent", "parent " + one + "\ntree " + tree + "\n" + identity},
		{"a tree of no full ID", "tree " + tree[:39] + "\n" + identity},
		{"a parent of no full ID", "tree " + tree + "\nparent " + one[:39] + "\n" + identity},
		{"a parent line that ends the commit", "tree " + tree + "\nparent " + one + "\n"},
	} {
		if got, err := reviewCommitParents(reviewSHA1, tc.name, []byte(tc.body)); err == nil {
			t.Errorf("parents of %s = %v, want a refusal", tc.name, got)
		}
	}
}
