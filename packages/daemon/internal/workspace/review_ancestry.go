package workspace

import (
	"bytes"
	"context"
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

// mergeBase is the verified merge base of left and right.
func (store *reviewObjectStore) mergeBase(ctx context.Context, left, right string) (string, error) {
	common, err := store.bestCommonAncestors(ctx, left, right)
	if err != nil {
		return "", err
	}
	switch len(common) {
	case 0:
		return "", fmt.Errorf("no verified common ancestor of %s and %s", left, right)
	case 1:
		return common[0], nil
	}
	// Git's single-base choice is valid only if it is among the verified best bases.
	result, err := store.gitOK(ctx, store.objects, "", "merge-base", left, right)
	chosen := strings.TrimSpace(result.Stdout)
	if err != nil || !slices.Contains(common, chosen) {
		return "", fmt.Errorf("cannot select a verified merge base of %s and %s", left, right)
	}
	return chosen, nil
}

// isAncestor is whether ancestor is head or one of head's verified ancestors: then, and only then,
// ancestor is the one best common ancestor of the two.
func (store *reviewObjectStore) isAncestor(ctx context.Context, ancestor, head string) (bool, error) {
	common, err := store.bestCommonAncestors(ctx, ancestor, head)
	if err != nil {
		return false, err
	}
	return len(common) == 1 && common[0] == ancestor, nil
}

// bestCommonAncestors answers the best common ancestors of left and right, none for unrelated
// histories. Git only orders the walk; only verified commit headers add edges. Parents of a common
// commit cannot themselves be a best common commit. A walk that lists too few commits to answer is
// listed again with more, reusing the verified headers from its shorter prefix.
func (store *reviewObjectStore) bestCommonAncestors(ctx context.Context, left, right string) ([]string, error) {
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

// walk is one ancestry walk over at most limit commits in Git's topological order. listed is
// whether Git listed limit commits and the walk needs more to answer.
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
			if !reviewround.IsHead(parent) || prior&reviewVisited != 0 {
				return fmt.Errorf("review commit %s has an invalid or out-of-order parent %q", oid, parent)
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
				parents := reviewCommitParents(body)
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

func reviewCommitParents(body []byte) []string {
	var parents []string
	for len(body) > 0 {
		line, rest, _ := bytes.Cut(body, []byte{'\n'})
		if len(line) == 0 {
			break
		}
		body = rest
		if parent, ok := bytes.CutPrefix(line, []byte("parent ")); ok {
			parents = append(parents, string(parent))
		}
	}
	return parents
}
