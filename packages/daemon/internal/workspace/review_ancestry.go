package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

const (
	reviewLeft uint8 = 1 << iota
	reviewRight
	reviewDominated
	reviewVisited
)

const (
	// reviewWalkFirst is the most commits the first ancestry walk lists; each walk that ends
	// short of an answer lists sixteen times more, up to reviewLimits.readObjects.
	reviewWalkFirst = 4096
	// reviewWalkWindow is the commits the walk reads and verifies at a time.
	reviewWalkWindow = 1024
)

var (
	errIncompleteReviewWalk = errors.New("incomplete review ancestry")
	errReviewWalkDone       = errors.New("review walk done")
)

// mergeBase is the verified merge base of left and right: their one best common ancestor, or, of
// several, the one Git chooses. Git's choice is taken only where it is one of the verified best
// bases, and Git makes it with no commit-graph (reviewGit), from the commit objects themselves; any
// of those bases is one the verified headers give.
func (store *reviewObjectStore) mergeBase(ctx context.Context, left, right string) (string, error) {
	best, err := store.bestCommonAncestors(ctx, left, right)
	if err != nil {
		return "", err
	}
	switch len(best) {
	case 0:
		return "", fmt.Errorf("no verified common ancestor of %s and %s", left, right)
	case 1:
		return best[0], nil
	}
	result, err := store.gitOK(ctx, store.objects, "", "merge-base", left, right)
	chosen := strings.TrimSpace(result.Stdout)
	if err != nil || !slices.Contains(best, chosen) {
		return "", fmt.Errorf("cannot select a verified merge base of %s and %s", left, right)
	}
	return chosen, nil
}

// isAncestor is whether ancestor is head or one of head's verified ancestors. The walk's common
// ancestors of the two (commonAncestors) hold ancestor exactly then: each of them is a verified
// ancestor of both, and they hold every best common ancestor, which ancestor is when it is one of
// head's.
func (store *reviewObjectStore) isAncestor(ctx context.Context, ancestor, head string) (bool, error) {
	common, err := store.commonAncestors(ctx, ancestor, head)
	if err != nil {
		return false, err
	}
	return slices.Contains(common, ancestor), nil
}

// bestCommonAncestors answers the best common ancestors of left and right, none for unrelated
// histories: the walk's common ancestors (commonAncestors), less each that the verified headers
// show to be an ancestor of another, which is no best one. A walk in Git's own order holds no such
// commit, but one over a listing that leaves a commit out or lists it late can.
func (store *reviewObjectStore) bestCommonAncestors(ctx context.Context, left, right string) ([]string, error) {
	common, err := store.commonAncestors(ctx, left, right)
	if err != nil || len(common) < 2 {
		return common, err
	}
	redundant := make([]bool, len(common))
	for i := range common {
		for j := i + 1; j < len(common) && !redundant[i]; j++ {
			if redundant[j] {
				continue
			}
			// The common ancestors of two commits hold one of them exactly when it is an ancestor
			// of the other (isAncestor).
			shared, err := store.commonAncestors(ctx, common[i], common[j])
			if err != nil {
				return nil, err
			}
			redundant[i], redundant[j] = slices.Contains(shared, common[i]), slices.Contains(shared, common[j])
		}
	}
	best := common[:0]
	for i, oid := range common {
		if !redundant[i] {
			best = append(best, oid)
		}
	}
	return best, nil
}

// commonAncestors is the common ancestors of left and right that one ancestry walk visits (walk):
// each a verified ancestor of both, and among them every best common ancestor, whichever commits
// Git lists and in whatever order, or else an error. A walk that lists too few commits to answer
// is listed again with more, reusing the verified headers from its shorter prefix.
func (store *reviewObjectStore) commonAncestors(ctx context.Context, left, right string) ([]string, error) {
	if !store.isID(left) || !store.isID(right) {
		return nil, fmt.Errorf("review needs full commit IDs, got %q and %q", left, right)
	}
	for limit := min(reviewWalkFirst, reviewLimits.readObjects); ; limit = min(limit*16, reviewLimits.readObjects) {
		common, listed, err := store.walk(ctx, left, right, limit)
		if err != nil || !listed {
			return common, err
		}
		if limit == reviewLimits.readObjects {
			return nil, reviewTooLarge(fmt.Sprintf("the commits of the ancestry of %s and %s", left, right), int64(limit), "commits")
		}
	}
}

// walk is one ancestry walk over at most limit commits, visited in the order Git lists them
// (rev-list --topo-order). Git's listing orders the visits and adds no edge: the edges are the
// verified commit headers alone. A visited commit passes its marks to its parents, and a commit
// listed after its parent is refused, so each visited commit carries every mark a path of visited
// commits brings it. A common commit marks its parents dominated: no ancestor of a common commit
// is a best one. The walk ends once it has visited every marked commit that is not dominated
// (remaining). No commit on a path from a tip to a best common ancestor is dominated, so common
// then holds every best common ancestor, and each commit in common is a verified ancestor of both
// tips. Git's own order lists every commit before its parents, and there common holds no other
// commit; but where the listing leaves a dominated commit out, or lists it after its parent, the
// mark does not reach that commit's ancestors, and an ancestor of a best one can join common
// (bestCommonAncestors drops it). listed is whether Git listed limit commits and the walk needs
// more to answer.
func (store *reviewObjectStore) walk(ctx context.Context, left, right string, limit int) (common []string, listed bool, err error) {
	result, err := store.gitRun(ctx, store.objects, "", "rev-list", "--topo-order", "--max-count="+strconv.Itoa(limit), left, right, "--")
	if err != nil {
		return nil, false, err
	}
	var order []string
	if out := strings.TrimSuffix(result.Stdout, "\n"); out != "" {
		order = strings.Split(out, "\n")
	}

	marks := make(map[string]uint8)
	marks[left] |= reviewLeft
	marks[right] |= reviewRight
	remaining := len(marks)
	visit := func(oid string, parents []string) error {
		if marks[oid]&reviewVisited != 0 {
			return fmt.Errorf("invalid review commit walk entry %q", oid)
		}
		mark := marks[oid]
		marks[oid] = mark | reviewVisited
		if mark == 0 {
			return nil
		}
		if mark&reviewDominated == 0 {
			remaining--
			if mark == reviewLeft|reviewRight {
				common = append(common, oid)
				mark |= reviewDominated
			}
		}
		for _, parent := range parents {
			prior := marks[parent]
			if prior&reviewVisited != 0 {
				return fmt.Errorf("review commit %s is listed after its parent %s", oid, parent)
			}
			next := prior | mark
			if prior == 0 && next&reviewDominated == 0 {
				remaining++
			} else if prior != 0 && prior&reviewDominated == 0 && next&reviewDominated != 0 {
				remaining--
			}
			marks[parent] = next
		}
		if remaining == 0 {
			return errReviewWalkDone
		}
		return nil
	}
	for start := 0; remaining > 0 && start < len(order); start += reviewWalkWindow {
		window := order[start:min(start+reviewWalkWindow, len(order))]
		for from := 0; remaining > 0 && from < len(window); {
			if parents, verified := store.commits[window[from]]; verified {
				if err := visit(window[from], parents); err != nil && !errors.Is(err, errReviewWalkDone) {
					return nil, false, err
				}
				from++
				continue
			}
			to := from + 1
			for to < len(window) {
				if _, verified := store.commits[window[to]]; verified {
					break
				}
				to++
			}
			err := store.readEach(ctx, "commit", window[from:to], false, func(i int, body []byte) error {
				oid := window[from+i]
				parents, err := reviewCommitParents(store.format, oid, body)
				if err != nil {
					return err
				}
				store.commits[oid] = parents
				return visit(oid, parents)
			})
			if err != nil && !errors.Is(err, errReviewWalkDone) {
				return nil, false, err
			}
			from = to
		}
	}
	switch {
	case remaining == 0:
		return common, false, nil
	case result.ExitCode == 0 && len(order) == limit:
		return nil, true, nil
	}
	return nil, false, fmt.Errorf("%w for %s and %s: %s", errIncompleteReviewWalk, left, right, strings.TrimSpace(result.Stderr))
}

// reviewCommitParents is the parents of the verified commit oid, an object of format, as Git reads
// them from its object (parse_commit_buffer in Git's commit.c): the "parent <id>" lines that
// directly follow its first line, "tree <id>", each id a full one of format. Git takes no "parent"
// header that follows another header, and nor does this. A commit Git refuses to parse, whose first
// line is no tree or whose parent line names no full ID or ends the commit, is refused. Git reads an
// ID's hex digits in either case, and each parent is answered in lower case.
func reviewCommitParents(format commitid.Format, oid string, body []byte) ([]string, error) {
	treeLine, parentLine := len("tree ")+format.HexLength()+1, len("parent ")+format.HexLength()+1
	if len(body) <= treeLine || !bytes.HasPrefix(body, []byte("tree ")) || body[treeLine-1] != '\n' || !reviewHexID(body[len("tree "):treeLine-1]) {
		return nil, fmt.Errorf("review commit %s does not open with its tree", oid)
	}
	var parents []string
	for rest := body[treeLine:]; len(rest) >= parentLine && bytes.HasPrefix(rest, []byte("parent ")); rest = rest[parentLine:] {
		line := rest[:parentLine]
		digits := line[len("parent ") : parentLine-1]
		if len(rest) == parentLine || line[parentLine-1] != '\n' || !reviewHexID(digits) {
			return nil, fmt.Errorf("review commit %s has the parent line %q, which Git cannot read", oid, line)
		}
		parents = append(parents, strings.ToLower(string(digits)))
	}
	return parents, nil
}

// reviewHexID is whether digits are some hex digits, of either case.
func reviewHexID(digits []byte) bool {
	for _, digit := range digits {
		if !('0' <= digit && digit <= '9' || 'a' <= digit && digit <= 'f' || 'A' <= digit && digit <= 'F') {
			return false
		}
	}
	return len(digits) > 0
}
