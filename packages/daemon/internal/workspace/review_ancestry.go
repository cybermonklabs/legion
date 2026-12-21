package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

const (
	reviewLeft uint8 = 1 << iota
	reviewRight
	reviewDominated
	reviewVisited
)

// A nearby merge base should not need a large prefix. Each incomplete prefix grows until it
// covers the answer or reaches the review's object limit.
const reviewWalkFirst = 16

var errIncompleteReviewWalk = errors.New("incomplete review ancestry")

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
	if !reviewround.IsHead(left) || !reviewround.IsHead(right) {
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

// A common commit marks its parents dominated: no ancestor of a common commit is a best one.
// Once every marked, undominated commit has been visited, the walk has reached every best
// common ancestor. A listing can omit a dominated commit and so leave an older ancestor
// marked common; bestCommonAncestors removes those using their verified parent edges.
func (store *reviewObjectStore) walk(ctx context.Context, left, right string, limit int) (common []string, listed bool, err error) {
	// --topo-order can read all ancestors before printing its first line without a trusted
	// commit graph. Git supplies only a bounded list of candidates; the ordering below uses
	// the checked commit objects, not dates or metadata from the shared clone.
	result, err := store.gitRun(ctx, store.objects, "", "rev-list", "--max-count="+strconv.Itoa(limit), "--missing=print", left, right, "--")
	if err != nil {
		return nil, false, err
	}
	var order, missing []string
	for line := range strings.Lines(result.Stdout) {
		id := strings.TrimSuffix(line, "\n")
		if oid, ok := strings.CutPrefix(id, "?"); ok {
			missing = append(missing, oid)
		} else {
			order = append(order, id)
		}
	}
	order, err = store.orderReviewCommits(ctx, order)
	if err != nil {
		return nil, false, err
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
		return nil
	}
	for _, oid := range order {
		if err := visit(oid, store.commits[oid]); err != nil {
			return nil, false, err
		}
		if remaining == 0 {
			break
		}
	}
	switch {
	case remaining == 0:
		return common, false, nil
	case result.ExitCode == 0 && len(order) == limit:
		return nil, true, nil
	}
	if result.ExitCode == 0 {
		missing = slices.DeleteFunc(missing, func(oid string) bool {
			return marks[oid] == 0 || marks[oid]&(reviewDominated|reviewVisited) != 0
		})
		if len(missing) != 0 {
			return nil, false, &reviewIncompleteObjects{missing, errIncompleteReviewWalk}
		}
	}
	return nil, false, fmt.Errorf("%w for %s and %s: %s", errIncompleteReviewWalk, left, right, strings.TrimSpace(result.Stderr))
}

// Only checked parent edges can order the prefix. Ordering it in memory lets Git stop after
// reading a small prefix even where a commit's date precedes its parent's.
func (store *reviewObjectStore) orderReviewCommits(ctx context.Context, ids []string) ([]string, error) {
	children := make(map[string]int, len(ids))
	var unread []string
	for _, id := range ids {
		if _, exists := children[id]; exists {
			return nil, fmt.Errorf("duplicate review commit walk entry %q", id)
		}
		children[id] = 0
		if _, verified := store.commits[id]; !verified {
			unread = append(unread, id)
		}
	}
	if err := store.readEach(ctx, "commit", unread, false, func(i int, body []byte) error {
		id := unread[i]
		parents, err := reviewCommitParents(id, body)
		if err == nil {
			store.commits[id] = parents
		}
		return err
	}); err != nil {
		return nil, err
	}
	for _, id := range ids {
		for _, parent := range store.commits[id] {
			if n, ok := children[parent]; ok {
				children[parent] = n + 1
			}
		}
	}
	order := ids[:0]
	for _, id := range ids {
		if children[id] == 0 {
			order = append(order, id)
		}
	}
	for i := 0; i < len(order); i++ {
		for _, parent := range store.commits[order[i]] {
			if n, ok := children[parent]; ok {
				children[parent] = n - 1
				if n == 1 {
					order = append(order, parent)
				}
			}
		}
	}
	if len(order) != len(ids) {
		return nil, errors.New("review commit walk contains a cycle")
	}
	return order, nil
}

// reviewCommitParents is the parents of the verified commit oid as Git reads them from its object
// (parse_commit_buffer in Git's commit.c): the "parent <id>" lines that directly follow its first
// line, "tree <id>". Git takes no "parent" header that follows another header, and nor does this.
// A commit Git refuses to parse, whose first line is no tree or whose parent line names no full
// ID or ends the commit, is refused. Git reads an ID's hex digits in either case.
func reviewCommitParents(oid string, body []byte) ([]string, error) {
	const treeLine, parentLine = len("tree ") + 41, len("parent ") + 41
	var id [20]byte
	if len(body) <= treeLine || !bytes.HasPrefix(body, []byte("tree ")) || body[treeLine-1] != '\n' || !reviewHexID(&id, body[len("tree "):treeLine-1]) {
		return nil, fmt.Errorf("review commit %s does not open with its tree", oid)
	}
	var parents []string
	for rest := body[treeLine:]; len(rest) >= parentLine && bytes.HasPrefix(rest, []byte("parent ")); rest = rest[parentLine:] {
		line := rest[:parentLine]
		if len(rest) == parentLine || line[parentLine-1] != '\n' || !reviewHexID(&id, line[len("parent "):parentLine-1]) {
			return nil, fmt.Errorf("review commit %s has the parent line %q, which Git cannot read", oid, line)
		}
		parents = append(parents, hex.EncodeToString(id[:]))
	}
	return parents, nil
}

// reviewHexID decodes the 40 hex digits of an object ID into id, and is whether they are that.
func reviewHexID(id *[20]byte, digits []byte) bool {
	n, err := hex.Decode(id[:], digits)
	return err == nil && n == len(id)
}
