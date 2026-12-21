package daemon

import (
	"bufio"
	"bytes"
	"cmp"
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// The review preparation proof (scripts/e2e/review-prepare-kind.sh, whose driver is
// review_prepare_kind_live_test.go, built with -tags e2e) serves a synthetic repository whose
// default branch has the shape of a measured production history. The generator here writes it as
// a git fast-import stream; it is untagged so that ordinary `go test` checks it at a small scale.

// reviewHistoryBucket is how many side branches bring Low to High commits each; High is -1 for a
// bucket with no upper end.
type reviewHistoryBucket struct {
	Low, High, Count int
}

// reviewHistoryShape is the shape of a default branch: its commits (git rev-list --count), its
// first-parent chain (--first-parent --count), and the merges off that chain. Each merge on the
// chain brings one side branch: Lengths is how many commits the side branches bring that the chain
// does not hold, LongestSide the longest of them, and Ages how far back each forks, Ages[b] being
// the side branches whose oldest first-parent commit lies 2^b to 2^(b+1)-1 first-parent steps back
// from the merge that brings them; the last bucket holds every age from its start below
// AgeCeiling. A side merge is a merge of a newer first-parent commit into a side branch.
type reviewHistoryShape struct {
	Commits, FirstParent, SideMerges int
	Lengths                          []reviewHistoryBucket
	LongestSide                      int
	Ages                             []int
	AgeCeiling                       int
}

// productionReviewHistory is the shape measured on a production repository's default branch:
// 1,856,310 commits over about 100 days, one root, and 878,053 merges, 366,806 on the first-parent
// chain and 511,247 inside side branches. It leaves out the 1,540 octopus merges, writing each as
// a merge of two parents. The side lengths are the measured histogram, the 11 to 63 bucket holding
// the side branches the others leave of the 366,806 the chain merges; the bucket with no upper end
// is the measured count with its longest side, its other lengths drawn and scaled to the commits
// left (reviewHistory.sideLengths).
var productionReviewHistory = reviewHistoryShape{
	Commits: 1_856_310, FirstParent: 657_509, SideMerges: 511_247,
	Lengths: []reviewHistoryBucket{
		{0, 0, 3_725}, {1, 1, 150_024}, {2, 2, 186_359}, {3, 3, 10_568}, {4, 4, 6_204}, {5, 5, 2_745},
		{6, 6, 1_987}, {7, 7, 1_094}, {8, 8, 764}, {9, 9, 480}, {10, 10, 324}, {11, 63, 1_780}, {64, -1, 752},
	},
	LongestSide: 108_251,
	Ages: []int{5_928, 842, 2_062, 4_117, 8_170, 15_674, 29_689, 62_508, 105_122, 78_389, 36_376, 13_098,
		4_244, 416, 21, 142, 8},
	AgeCeiling: 1 << 18,
}

const (
	reviewHistoryMain = "refs/heads/main"
	// reviewHistorySide is the ref each side branch is written on before the merge that brings it;
	// importInto removes it once the history is written.
	reviewHistorySide = "refs/heads/review-history-side"
	// Each work commit changes one file of reviewHistoryDirs directories of reviewHistoryFiles
	// files each, so every tree stays small: a work commit adds a blob and two trees.
	reviewHistoryDirs  = 32
	reviewHistoryFiles = 32
	// The committer dates run from 2026-01-01 over the measured 100 days.
	reviewHistoryEpoch = 1_767_225_600
	reviewHistorySpan  = 100 * 24 * 60 * 60
	// reviewHistoryTail is the Pareto index of the side lengths past the bounded buckets, before they
	// are scaled: the measured tail's mean, about 714 commits from 64, gives about 1.1.
	reviewHistoryTail = 1.1
	// reviewHistoryTypicalAge is the measured median fork age, which the typical side branch of the
	// measured history forks at (writeHead).
	reviewHistoryTypicalAge = 184
)

// firstParentMerges is how many merges the first-parent chain holds: one for each side branch.
func (s reviewHistoryShape) firstParentMerges() int {
	n := 0
	for _, b := range s.Lengths {
		n += b.Count
	}
	return n
}

// ageBucket is the bucket of Ages that age falls in.
func (s reviewHistoryShape) ageBucket(age int) int {
	return min(bits.Len(uint(age))-1, len(s.Ages)-1)
}

// lengthBucket is the bucket of Lengths that length falls in, -1 for none.
func (s reviewHistoryShape) lengthBucket(length int) int {
	for i, b := range s.Lengths {
		if length >= b.Low && (b.High < 0 || length <= b.High) {
			return i
		}
	}
	return -1
}

// reviewSide is one first-parent merge's side branch: the commits it brings, how many of them are
// merges of a newer first-parent commit into it, and how many first-parent steps back it forks.
type reviewSide struct {
	length, merges, age int
}

// reviewHistory is a planned history of a shape, and, once written, the marks of its first-parent
// chain, so that writeHead and extend can go on from it in a later fast-import of the same marks.
type reviewHistory struct {
	shape reviewHistoryShape
	rng   *rand.Rand
	// sides are the side branches in the order the first-parent merges bring them.
	sides []reviewSide
	// mergeAt is, for each position of the first-parent chain from the root, whether it is a merge.
	mergeAt []bool
	fp      []int
	mark    int
}

// newReviewHistory plans a history of shape from seed: the same shape and seed plan, and write,
// the same history.
func newReviewHistory(shape reviewHistoryShape, seed uint64) (*reviewHistory, error) {
	h := &reviewHistory{shape: shape, rng: rand.New(rand.NewPCG(seed, seed))}
	merges, aged := shape.firstParentMerges(), 0
	for _, n := range shape.Ages {
		aged += n
	}
	switch {
	case merges != aged:
		return nil, fmt.Errorf("the shape's side lengths count %d side branches and its fork ages %d", merges, aged)
	case merges > shape.FirstParent-1:
		return nil, fmt.Errorf("%d first-parent merges do not fit a first-parent chain of %d commits", merges, shape.FirstParent)
	}
	lengths, err := h.sideLengths()
	if err != nil {
		return nil, err
	}
	counts, err := h.sideMerges(lengths)
	if err != nil {
		return nil, err
	}
	ages, err := h.sideAges(lengths, counts)
	if err != nil {
		return nil, err
	}
	sides := make([]reviewSide, len(lengths))
	for i := range sides {
		sides[i] = reviewSide{length: lengths[i], merges: counts[i], age: ages[i]}
	}
	return h, h.place(sides)
}

// sideLengths draws each side branch's length: every bucket's count, a bucket of one length at
// that length, a bounded bucket falling off as 1/length² across it, and the bucket with no upper
// end its longest side and a Pareto tail from its start, scaled so that every length adds up to
// the commits off the first-parent chain and capped at the longest.
func (h *reviewHistory) sideLengths() ([]int, error) {
	s := h.shape
	lengths := make([]int, 0, s.firstParentMerges())
	var open []int
	low := 0
	for _, b := range s.Lengths {
		switch {
		case b.High < 0:
			if open != nil {
				return nil, errors.New("the shape names two side-length buckets with no upper end")
			}
			open, low = make([]int, b.Count), b.Low
		case b.High == b.Low:
			for range b.Count {
				lengths = append(lengths, b.Low)
			}
		default:
			cumulative := make([]float64, 0, b.High-b.Low+1)
			total := 0.0
			for length := b.Low; length <= b.High; length++ {
				total += 1 / float64(length*length)
				cumulative = append(cumulative, total)
			}
			for range b.Count {
				i, _ := slices.BinarySearch(cumulative, h.rng.Float64()*total)
				lengths = append(lengths, b.Low+min(i, len(cumulative)-1))
			}
		}
	}
	taken := 0
	for _, length := range lengths {
		taken += length
	}
	left := s.Commits - s.FirstParent - taken
	if len(open) == 0 {
		if left != 0 {
			return nil, fmt.Errorf("the side lengths add up to %d commits, and the history holds %d off its first-parent chain", taken, s.Commits-s.FirstParent)
		}
		return lengths, nil
	}
	if s.LongestSide < low || left < s.LongestSide+low*(len(open)-1) {
		return nil, fmt.Errorf("%d commits cannot make %d side branches of %d commits or more, the longest of %d", left, len(open), low, s.LongestSide)
	}
	open[0] = s.LongestSide
	excess := make([]float64, len(open)-1)
	sum := 0.0
	for i := range excess {
		drawn := float64(low) / math.Pow(1-h.rng.Float64(), 1/reviewHistoryTail)
		excess[i] = min(drawn, float64(s.LongestSide)) - float64(low)
		sum += excess[i]
	}
	spare := left - s.LongestSide - low*len(excess)
	given := 0
	for i, e := range excess {
		share := 0
		if sum > 0 {
			share = int(float64(spare) * e / sum)
		}
		open[i+1] = low + share
		given += share
	}
	over := spare - given
	for i := 1; i < len(open); i++ {
		if open[i] > s.LongestSide {
			over += open[i] - s.LongestSide
			open[i] = s.LongestSide
		}
	}
	// What rounding and the cap left over goes a commit at a time to each side below the cap in
	// turn.
	for over > 0 {
		placed := false
		for i := 1; i < len(open) && over > 0; i++ {
			if open[i] < s.LongestSide {
				open[i]++
				over--
				placed = true
			}
		}
		if !placed {
			return nil, fmt.Errorf("%d side branches of at most %d commits cannot hold %d commits", len(open), s.LongestSide, left)
		}
	}
	return append(lengths, open...), nil
}

// sideMerges is how many of each side branch's commits are merges of a newer first-parent commit
// into it. A side branch of two commits is a work commit and such a merge, the measured history's
// typical side branch. Each later commit of a longer side branch, and the one commit of a side
// branch of one, is a merge at one chance, the one that makes the merges add up to the shape's;
// the few the draws leave over or under are made up a side branch at a time.
func (h *reviewHistory) sideMerges(lengths []int) ([]int, error) {
	twos, places := 0, 0
	for _, length := range lengths {
		switch {
		case length == 1:
			places++
		case length == 2:
			twos++
		case length > 2:
			places += length - 1
		}
	}
	want := h.shape.SideMerges
	if want < twos || want > twos+places {
		return nil, fmt.Errorf("%d side merges cannot be made of %d side branches of two commits and %d more places", want, twos, places)
	}
	chance := 0.0
	if places > 0 {
		chance = float64(want-twos) / float64(places)
	}
	counts := make([]int, len(lengths))
	total := 0
	for i, length := range lengths {
		switch {
		case length == 2:
			counts[i] = 1
		case length == 1:
			if h.rng.Float64() < chance {
				counts[i] = 1
			}
		case length > 2:
			for range length - 1 {
				if h.rng.Float64() < chance {
					counts[i]++
				}
			}
		}
		total += counts[i]
	}
	most := func(i int) int {
		if lengths[i] == 1 {
			return 1
		}
		return max(lengths[i]-1, 0)
	}
	for total != want {
		i := h.rng.IntN(len(lengths))
		switch {
		case lengths[i] == 2:
		case total < want && counts[i] < most(i):
			counts[i]++
			total++
		case total > want && counts[i] > 0:
			counts[i]--
			total--
		}
	}
	return counts, nil
}

// sideAges draws each side branch's fork age: each bucket's count, uniform across the bucket.
// The longest side branches fork furthest back: the side branches of the bucket with no upper end
// take the oldest forks, the longest the oldest. An age of one forks at the merge's own first
// parent, which leaves no newer first-parent commit to merge in and nothing for a side branch of no
// commits to bring, so those ages go to side branches of work commits alone. The rest are dealt at
// random.
func (h *reviewHistory) sideAges(lengths, counts []int) ([]int, error) {
	s := h.shape
	pool := make([]int, 0, len(lengths))
	for b, n := range s.Ages {
		lo, hi := 1<<b, 1<<(b+1)
		if b == len(s.Ages)-1 {
			hi = s.AgeCeiling
		}
		if hi <= lo {
			return nil, fmt.Errorf("fork-age bucket %d starts at %d and ends at %d", b, lo, hi)
		}
		for range n {
			pool = append(pool, lo+h.rng.IntN(hi-lo))
		}
	}
	slices.SortFunc(pool, func(a, b int) int { return cmp.Compare(b, a) })
	openLow := -1
	for _, b := range s.Lengths {
		if b.High < 0 {
			openLow = b.Low
		}
	}
	ages := make([]int, len(lengths))
	taken := make([]bool, len(lengths))
	var long []int
	for i, length := range lengths {
		if openLow >= 0 && length >= openLow {
			long = append(long, i)
		}
	}
	slices.SortStableFunc(long, func(a, b int) int { return cmp.Compare(lengths[b], lengths[a]) })
	for k, i := range long {
		ages[i], taken[i] = pool[k], true
	}
	pool = pool[len(long):]
	ones := 0
	for len(pool) > 0 && pool[len(pool)-1] == 1 {
		pool = pool[:len(pool)-1]
		ones++
	}
	var plain []int
	for i, length := range lengths {
		if !taken[i] && counts[i] == 0 && length > 0 {
			plain = append(plain, i)
		}
	}
	if len(plain) < ones {
		return nil, fmt.Errorf("%d side branches fork one step back, and only %d are of work commits alone", ones, len(plain))
	}
	h.rng.Shuffle(len(plain), func(a, b int) { plain[a], plain[b] = plain[b], plain[a] })
	for _, i := range plain[:ones] {
		ages[i], taken[i] = 1, true
	}
	h.rng.Shuffle(len(pool), func(a, b int) { pool[a], pool[b] = pool[b], pool[a] })
	k := 0
	for i := range lengths {
		if !taken[i] {
			ages[i] = pool[k]
			k++
		}
	}
	return ages, nil
}

// place deals the first-parent merges out along the chain at random and gives them the side
// branches in a random order. A merge at position pos forks its side branch at position pos-age,
// so a side branch takes no position before its age; one that the next merge's position is too
// early for waits, the youngest fork first, for a later one.
func (h *reviewHistory) place(sides []reviewSide) error {
	h.mergeAt = make([]bool, h.shape.FirstParent)
	for i := range sides {
		h.mergeAt[1+i] = true
	}
	rest := h.mergeAt[1:]
	h.rng.Shuffle(len(rest), func(a, b int) { rest[a], rest[b] = rest[b], rest[a] })
	h.rng.Shuffle(len(sides), func(a, b int) { sides[a], sides[b] = sides[b], sides[a] })
	waiting := &reviewSideHeap{}
	h.sides = make([]reviewSide, 0, len(sides))
	next := 0
	for pos, merge := range h.mergeAt {
		if !merge {
			continue
		}
		for {
			if waiting.Len() > 0 && (*waiting)[0].age <= pos {
				h.sides = append(h.sides, heap.Pop(waiting).(reviewSide))
				break
			}
			if next == len(sides) {
				return fmt.Errorf("no side branch forks recently enough for the merge at first-parent position %d", pos)
			}
			side := sides[next]
			next++
			if side.age <= pos {
				h.sides = append(h.sides, side)
				break
			}
			heap.Push(waiting, side)
		}
	}
	return nil
}

// reviewSideHeap holds the side branches waiting for a position, the youngest fork first.
type reviewSideHeap []reviewSide

func (q reviewSideHeap) Len() int           { return len(q) }
func (q reviewSideHeap) Less(i, j int) bool { return q[i].age < q[j].age }
func (q reviewSideHeap) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *reviewSideHeap) Push(x any)        { *q = append(*q, x.(reviewSide)) }
func (q *reviewSideHeap) Pop() any {
	old := *q
	last := old[len(old)-1]
	*q = old[:len(old)-1]
	return last
}

// when is the committer time of the commit of mark k: the measured span over the shape's commits,
// in the order the stream writes them.
func (h *reviewHistory) when(k int) int64 {
	return reviewHistoryEpoch + int64(k)*reviewHistorySpan/int64(h.shape.Commits)
}

// tip is the mark of the first-parent chain's last commit, 0 before the root.
func (h *reviewHistory) tip() int {
	if len(h.fp) == 0 {
		return 0
	}
	return h.fp[len(h.fp)-1]
}

// commit writes one commit on ref, its parent from (none for 0) and its second parent merge (none
// for 0), and answers its mark. A merge takes its first parent's tree; a work commit changes one
// file, whose content is its own mark, so its blob is new.
func (h *reviewHistory) commit(w *bufio.Writer, ref string, from, merge int, work bool) int {
	h.mark++
	k := h.mark
	message := "merge " + strconv.Itoa(k)
	if work {
		message = "work " + strconv.Itoa(k)
	}
	fmt.Fprintf(w, "commit %s\nmark :%d\ncommitter Review history <review-history@example.invalid> %d +0000\ndata %d\n%s\n",
		ref, k, h.when(k), len(message), message)
	if from != 0 {
		fmt.Fprintf(w, "from :%d\n", from)
	}
	if merge != 0 {
		fmt.Fprintf(w, "merge :%d\n", merge)
	}
	if work {
		content := strconv.Itoa(k) + "\n"
		fmt.Fprintf(w, "M 100644 inline d%02d/f%02d\ndata %d\n%s", h.rng.IntN(reviewHistoryDirs), h.rng.IntN(reviewHistoryFiles), len(content), content)
	}
	_ = w.WriteByte('\n')
	return k
}

// writeMain writes the default branch, root first, each side branch just before the first-parent
// merge that brings it.
func (h *reviewHistory) writeMain(w *bufio.Writer) error {
	sides := h.sides
	for _, merge := range h.mergeAt {
		if !merge {
			h.fp = append(h.fp, h.commit(w, reviewHistoryMain, h.tip(), 0, true))
			continue
		}
		mark, err := h.merge(w, sides[0])
		if err != nil {
			return err
		}
		sides = sides[1:]
		h.fp = append(h.fp, mark)
	}
	return nil
}

// merge writes side and then the first-parent merge that brings it, at the chain's next position,
// and answers the merge's mark. The side branch's merges take newer first-parent commits, from
// after its fork to before the merge, oldest first.
func (h *reviewHistory) merge(w *bufio.Writer, side reviewSide) (int, error) {
	pos := len(h.fp)
	if side.age < 1 || side.age > pos || side.age < 2 && (side.length == 0 || side.merges > 0) {
		return 0, fmt.Errorf("a side branch of %d commits, %d of them merges, cannot fork %d steps back from first-parent position %d", side.length, side.merges, side.age, pos)
	}
	fork := h.fp[pos-side.age]
	if side.length == 0 {
		return h.commit(w, reviewHistoryMain, h.tip(), fork, false), nil
	}
	newer := make([]int, side.merges)
	for i := range newer {
		newer[i] = pos - side.age + 1 + h.rng.IntN(side.age-1)
	}
	slices.Sort(newer)
	merging := make([]bool, side.length)
	if side.merges == side.length {
		for i := range merging {
			merging[i] = true
		}
	} else {
		for _, i := range h.rng.Perm(side.length - 1)[:side.merges] {
			merging[1+i] = true
		}
	}
	tip := fork
	for _, isMerge := range merging {
		if isMerge {
			tip = h.commit(w, reviewHistorySide, tip, h.fp[newer[0]], false)
			newer = newer[1:]
			continue
		}
		tip = h.commit(w, reviewHistorySide, tip, 0, true)
	}
	return h.commit(w, reviewHistoryMain, h.tip(), tip, false), nil
}

// writeHead writes on ref the measured history's typical side branch, forked age first-parent
// steps back from the chain's tip: a work commit, then a merge of a newer first-parent commit into
// it, the branch's tip, whose mark it answers.
func (h *reviewHistory) writeHead(w *bufio.Writer, ref string, age int) (int, error) {
	pos := len(h.fp)
	if age < 2 || age > pos {
		return 0, fmt.Errorf("a side branch cannot fork %d steps back from a chain of %d commits and merge a newer one", age, pos)
	}
	work := h.commit(w, ref, h.fp[pos-age], 0, true)
	return h.commit(w, ref, work, h.fp[pos-age+1+h.rng.IntN(age-1)], false), nil
}

// extend writes steps more commits of the first-parent chain onto the default branch, each a
// merge at the shape's rate of merges on the chain, which brings a side branch drawn from the
// history's own, and answers the new tip's mark.
func (h *reviewHistory) extend(w *bufio.Writer, steps int) (int, error) {
	rate := float64(len(h.sides)) / float64(len(h.mergeAt)-1)
	for range steps {
		if h.rng.Float64() >= rate {
			h.fp = append(h.fp, h.commit(w, reviewHistoryMain, h.tip(), 0, true))
			continue
		}
		mark, err := h.merge(w, h.sides[h.rng.IntN(len(h.sides))])
		if err != nil {
			return 0, err
		}
		h.fp = append(h.fp, mark)
	}
	return h.tip(), nil
}

// reviewHistoryGit runs git with env and answers its trimmed standard output; a failure names
// what was run and what git printed.
func reviewHistoryGit(git string, env []string, args ...string) (string, error) {
	cmd := exec.Command(git, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// fastImport runs git fast-import with env in the bare repository gitDir over what write writes,
// importing the marks of marksIn first where it names a file, and writing every mark to marksOut.
func fastImport(git string, env []string, gitDir, marksIn, marksOut string, write func(*bufio.Writer) error) error {
	args := []string{"--git-dir=" + gitDir, "fast-import", "--quiet", "--done", "--export-marks=" + marksOut}
	if marksIn != "" {
		args = append(args, "--import-marks="+marksIn)
	}
	cmd := exec.Command(git, args...)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start git fast-import: %w", err)
	}
	w := bufio.NewWriterSize(stdin, 1<<20)
	written := write(w)
	if written == nil {
		_, written = w.WriteString("done\n")
	}
	if written == nil {
		written = w.Flush()
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("git fast-import: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	if written != nil {
		return fmt.Errorf("write the history to git fast-import: %w", written)
	}
	return nil
}

// importInto makes the bare repository gitDir, whose default branch is main, and writes h into it:
// the default branch, then the typical side branch (writeHead) at each ref of heads. It keeps its
// marks in marks, which pushExtension reads to go on from it.
func (h *reviewHistory) importInto(git string, env []string, gitDir, marks string, heads []string) error {
	if _, err := reviewHistoryGit(git, env, "init", "--quiet", "--bare", "--initial-branch", "main", gitDir); err != nil {
		return err
	}
	if err := fastImport(git, env, gitDir, "", marks, func(w *bufio.Writer) error {
		if err := h.writeMain(w); err != nil {
			return err
		}
		for _, ref := range heads {
			if _, err := h.writeHead(w, ref, reviewHistoryTypicalAge); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	_, err := reviewHistoryGit(git, env, "--git-dir="+gitDir, "update-ref", "-d", reviewHistorySide)
	return err
}

// pushExtension writes steps more commits of the chain (extend) into a bare repository of its own
// under work, which borrows gitDir's objects and takes the marks importInto kept in marks, and
// pushes its default branch onto gitDir's, as a push of new commits to the origin does. It
// answers the new tip.
func (h *reviewHistory) pushExtension(git string, env []string, gitDir, marks, work string, steps int) (string, error) {
	staging := filepath.Join(work, "extension.git")
	if _, err := reviewHistoryGit(git, env, "init", "--quiet", "--bare", "--initial-branch", "main", staging); err != nil {
		return "", err
	}
	objects, err := filepath.Abs(filepath.Join(gitDir, "objects"))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(staging, "objects", "info", "alternates"), []byte(objects+"\n"), 0o644); err != nil {
		return "", err
	}
	if err := fastImport(git, env, staging, marks, filepath.Join(work, "extension.marks"), func(w *bufio.Writer) error {
		_, err := h.extend(w, steps)
		return err
	}); err != nil {
		return "", err
	}
	tip, err := reviewHistoryGit(git, env, "--git-dir="+staging, "rev-parse", "--verify", reviewHistoryMain)
	if err != nil {
		return "", err
	}
	if _, err := reviewHistoryGit(git, env, "--git-dir="+staging, "push", "--quiet", gitDir, reviewHistoryMain+":"+reviewHistoryMain); err != nil {
		return "", err
	}
	return tip, nil
}

// reviewHistoryCounts is what git counts of a branch: its commits, its first-parent chain, its
// merges and its roots.
type reviewHistoryCounts struct {
	Commits, FirstParent, Merges, Roots int
}

// countReviewHistory counts rev in the repository gitDir with git itself.
func countReviewHistory(git string, env []string, gitDir, rev string) (reviewHistoryCounts, error) {
	var counts reviewHistoryCounts
	for _, read := range []struct {
		into *int
		args []string
	}{
		{&counts.Commits, []string{"rev-list", "--count", rev}},
		{&counts.FirstParent, []string{"rev-list", "--first-parent", "--count", rev}},
		{&counts.Merges, []string{"rev-list", "--merges", "--count", rev}},
		{&counts.Roots, []string{"rev-list", "--max-parents=0", "--count", rev}},
	} {
		out, err := reviewHistoryGit(git, env, append([]string{"--git-dir=" + gitDir}, read.args...)...)
		if err != nil {
			return counts, err
		}
		if *read.into, err = strconv.Atoi(out); err != nil {
			return counts, fmt.Errorf("git %s answered %q, no count", strings.Join(read.args, " "), out)
		}
	}
	return counts, nil
}

// plannedBuckets is how many of h's side branches each bucket of the shape's lengths and of its
// ages holds, and how many side merges the side branches hold.
func (h *reviewHistory) plannedBuckets() (lengths, ages []int, merges int) {
	lengths, ages = make([]int, len(h.shape.Lengths)), make([]int, len(h.shape.Ages))
	for _, side := range h.sides {
		lengths[h.shape.lengthBucket(side.length)]++
		ages[h.shape.ageBucket(side.age)]++
		merges += side.merges
	}
	return lengths, ages, merges
}

// The generator writes, at a small scale, a default branch with exactly the shape's commits,
// first-parent chain and merges, one root, and side branches git itself shows in the shape's
// length and fork-age buckets, each count exact; the same seed writes the same stream; a typical
// side branch stands at each named ref; and the extension pushed onto it moves the chain on by its
// steps from the branch's old tip.
func TestTheReviewHistoryGeneratorWritesTheShapeItIsGiven(t *testing.T) {
	t.Parallel()
	shape := reviewHistoryShape{
		Commits: 5_400, FirstParent: 2_000, SideMerges: 1_400,
		Lengths: []reviewHistoryBucket{
			{0, 0, 20}, {1, 1, 300}, {2, 2, 350}, {3, 3, 40}, {4, 4, 20}, {5, 10, 30}, {11, 63, 20}, {64, -1, 6},
		},
		LongestSide: 500,
		Ages:        []int{15, 10, 20, 40, 80, 150, 220, 160, 70, 21},
		AgeCeiling:  1 << 10,
	}
	stream := func() string {
		h, err := newReviewHistory(shape, 7)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.New()
		w := bufio.NewWriter(sum)
		if err := h.writeMain(w); err != nil {
			t.Fatal(err)
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		return hex.EncodeToString(sum.Sum(nil))
	}
	if first, second := stream(), stream(); first != second {
		t.Fatalf("one shape and seed wrote two streams, %s and %s", first, second)
	}

	dir := t.TempDir()
	git, env := fixturegit.CompiledGit(t), fixtureenv.Isolated(filepath.Join(dir, "home"))
	h, err := newReviewHistory(shape, 7)
	if err != nil {
		t.Fatal(err)
	}
	bare, marks := filepath.Join(dir, "history.git"), filepath.Join(dir, "history.marks")
	heads := []string{"refs/heads/legion/REVIEW-1", "refs/heads/legion/REVIEW-2"}
	if err := h.importInto(git, env, bare, marks, heads); err != nil {
		t.Fatal(err)
	}
	counts, err := countReviewHistory(git, env, bare, reviewHistoryMain)
	if err != nil {
		t.Fatal(err)
	}
	want := reviewHistoryCounts{Commits: shape.Commits, FirstParent: shape.FirstParent, Merges: shape.firstParentMerges() + shape.SideMerges, Roots: 1}
	if counts != want {
		t.Fatalf("git counts the generated branch %+v, want %+v", counts, want)
	}
	if refs, err := reviewHistoryGit(git, env, "--git-dir="+bare, "for-each-ref", "--format=%(refname)"); err != nil || refs != strings.Join(heads, "\n")+"\n"+reviewHistoryMain {
		t.Fatalf("the repository's refs are %q (%v), want main and the two heads alone", refs, err)
	}

	measured := measureReviewHistory(t, git, env, bare, reviewHistoryMain)
	lengths, ages, merges := h.plannedBuckets()
	gotLengths, gotAges := make([]int, len(shape.Lengths)), make([]int, len(shape.Ages))
	sideMerges := 0
	for _, side := range measured {
		gotLengths[shape.lengthBucket(side.length)]++
		gotAges[shape.ageBucket(side.age)]++
		sideMerges += side.merges
	}
	for i, b := range shape.Lengths {
		if gotLengths[i] != b.Count || lengths[i] != b.Count {
			t.Errorf("side lengths %d to %d: git shows %d side branches and the plan %d, want %d", b.Low, b.High, gotLengths[i], lengths[i], b.Count)
		}
	}
	if !slices.Equal(gotAges, shape.Ages) || !slices.Equal(ages, shape.Ages) {
		t.Errorf("fork ages by bucket: git shows %v and the plan %v, want %v", gotAges, ages, shape.Ages)
	}
	if sideMerges != shape.SideMerges || merges != shape.SideMerges {
		t.Errorf("side merges: git shows %d and the plan %d, want %d", sideMerges, merges, shape.SideMerges)
	}
	longest := 0
	for _, side := range measured {
		longest = max(longest, side.length)
	}
	if longest != shape.LongestSide {
		t.Errorf("the longest side branch git shows brings %d commits, want %d", longest, shape.LongestSide)
	}

	tip, err := reviewHistoryGit(git, env, "--git-dir="+bare, "rev-parse", reviewHistoryMain)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range heads {
		parents, err := reviewHistoryGit(git, env, "--git-dir="+bare, "rev-list", "--parents", "--first-parent", "--max-count=2", ref)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(parents, "\n")
		if len(lines) != 2 || len(strings.Fields(lines[0])) != 3 || len(strings.Fields(lines[1])) != 2 {
			t.Errorf("%s is %q, want a merge whose first parent is a work commit", ref, parents)
			continue
		}
		fork := strings.Fields(lines[1])[1]
		if back, err := reviewHistoryGit(git, env, "--git-dir="+bare, "rev-list", "--first-parent", "--count", fork+".."+tip); err != nil || back != strconv.Itoa(reviewHistoryTypicalAge-1) {
			t.Errorf("%s forks %s first-parent steps behind main's parent's chain (%v), want %d", ref, back, err, reviewHistoryTypicalAge-1)
		}
		if _, err := reviewHistoryGit(git, env, "--git-dir="+bare, "merge-base", "--is-ancestor", ref, tip); err == nil {
			t.Errorf("%s is merged into main, want a side branch main does not hold", ref)
		}
	}

	const steps = 100
	moved, err := h.pushExtension(git, env, bare, marks, t.TempDir(), steps)
	if err != nil {
		t.Fatal(err)
	}
	if now, err := reviewHistoryGit(git, env, "--git-dir="+bare, "rev-parse", reviewHistoryMain); err != nil || now != moved {
		t.Fatalf("after the push main is %s (%v), want %s", now, err, moved)
	}
	if _, err := reviewHistoryGit(git, env, "--git-dir="+bare, "merge-base", "--is-ancestor", tip, moved); err != nil {
		t.Fatalf("the extension does not hold main's old tip: %v", err)
	}
	if after, err := countReviewHistory(git, env, bare, reviewHistoryMain); err != nil || after.FirstParent != shape.FirstParent+steps || after.Roots != 1 {
		t.Fatalf("after the extension git counts %+v (%v), want a chain of %d commits and one root", after, err, shape.FirstParent+steps)
	}
}

// measureReviewHistory reads rev's side branches from git as the shape counts them: for each merge
// on its first-parent chain, the commits its second parent reaches that the chain does not hold,
// how many of them are merges, and how many first-parent steps back from the merge lies the oldest
// commit of the chain they reach.
func measureReviewHistory(t *testing.T, git string, env []string, gitDir, rev string) []reviewSide {
	t.Helper()
	all, err := reviewHistoryGit(git, env, "--git-dir="+gitDir, "rev-list", "--parents", rev)
	if err != nil {
		t.Fatal(err)
	}
	parents := map[string][]string{}
	for line := range strings.Lines(all) {
		fields := strings.Fields(line)
		parents[fields[0]] = fields[1:]
	}
	chain, err := reviewHistoryGit(git, env, "--git-dir="+gitDir, "rev-list", "--first-parent", "--reverse", rev)
	if err != nil {
		t.Fatal(err)
	}
	position := map[string]int{}
	ordered := strings.Fields(chain)
	for i, commit := range ordered {
		position[commit] = i
	}
	var sides []reviewSide
	for pos, commit := range ordered {
		if len(parents[commit]) < 2 {
			continue
		}
		second := parents[commit][1]
		side := reviewSide{}
		oldest := pos
		seen := map[string]bool{}
		queue := []string{second}
		for len(queue) > 0 {
			next := queue[0]
			queue = queue[1:]
			if at, onChain := position[next]; onChain {
				oldest = min(oldest, at)
				continue
			}
			if seen[next] {
				continue
			}
			seen[next] = true
			side.length++
			if len(parents[next]) > 1 {
				side.merges++
			}
			queue = append(queue, parents[next]...)
		}
		side.age = pos - oldest
		sides = append(sides, side)
	}
	return sides
}
