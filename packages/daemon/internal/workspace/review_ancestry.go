package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

const (
	reviewLeft uint8 = 1 << iota
	reviewRight
	reviewDominated
	reviewQueued
)

var errIncompleteReviewWalk = errors.New("incomplete review ancestry")

// mergeBase returns a verified best common ancestor. When there are several, prefer the
// newest committer date, as Git does, without walking outside the verified set to sort it.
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
	args := slices.Concat([]string{"rev-list", "--no-walk=sorted", "--max-count=1"}, best, []string{"--"})
	result, err := store.gitOK(ctx, store.objects, "", args...)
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

// A commit can be reached by a shorter path than one to a common descendant. Discard any
// common ancestor that the verified edges show to be an ancestor of another.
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

// The best ancestors are reachable from each tip without passing through a different common
// ancestor. Walk from both tips and stop at every common ancestor rather than sorting history
// by committer date. An already visited commit can receive a mark by another path later.
func (store *reviewObjectStore) commonAncestors(ctx context.Context, left, right string) ([]string, error) {
	if !store.isID(left) || !store.isID(right) {
		return nil, fmt.Errorf("review needs full commit IDs, got %q and %q", left, right)
	}
	tips := [2]string{left, right}
	unread := make([]string, 0, len(tips))
	for _, id := range slices.Compact(tips[:]) {
		if _, verified := store.commits[id]; !verified {
			unread = append(unread, id)
		}
	}
	if err := store.readReviewParents(ctx, unread); err != nil {
		return nil, err
	}
	switch {
	case left == right || slices.Contains(store.commits[right], left):
		return []string{left}, nil
	case slices.Contains(store.commits[left], right):
		return []string{right}, nil
	}

	marks := make(map[string]uint8)
	var common, pending, visit, dominated []string
	mark := func(id string, ancestry uint8) {
		prior := marks[id]
		if prior&reviewDominated != 0 || prior&ancestry == ancestry {
			return
		}
		if ancestry == reviewDominated {
			marks[id] = prior | reviewDominated
			dominated = append(dominated, id)
			// Walk an unread dominated commit too: a one-sided frontier that reached its
			// ancestry by a shorter path stops only where this mark meets it.
			if _, verified := store.commits[id]; !verified && prior&reviewQueued == 0 {
				pending = append(pending, id)
				marks[id] |= reviewQueued
			}
			return
		}
		if prior&reviewQueued == 0 {
			pending = append(pending, id)
		}
		marks[id] = prior | ancestry | reviewQueued
	}
	prune := func() {
		for len(dominated) != 0 {
			id := dominated[len(dominated)-1]
			dominated = dominated[:len(dominated)-1]
			for _, parent := range store.commits[id] {
				mark(parent, reviewDominated)
			}
		}
	}
	meet := func(ids []string) {
		for _, id := range ids {
			if marks[id]&^reviewQueued != reviewLeft|reviewRight {
				continue
			}
			if _, verified := store.commits[id]; !verified {
				continue
			}
			common = append(common, id)
			mark(id, reviewDominated)
			prune()
		}
	}
	undominated := func(id string) bool { return marks[id]&reviewDominated == 0 }
	// While an undominated commit is still queued, a missing dominated commit is reported
	// for repair. Once no live work remains, it only ends that branch of the dominated walk.
	readFrontier := func(ids []string) error {
		for len(ids) != 0 {
			err := store.readReviewParents(ctx, ids)
			for _, id := range ids {
				if _, verified := store.commits[id]; verified && !undominated(id) {
					dominated = append(dominated, id)
				}
			}
			prune()
			live := slices.ContainsFunc(visit, undominated)
			var incomplete *reviewIncompleteObjects
			if !errors.As(err, &incomplete) {
				var objErr *reviewObjectError
				if errors.As(err, &objErr) && !undominated(objErr.oid) && !live {
					ids = slices.DeleteFunc(ids, func(id string) bool {
						return id == objErr.oid || store.commits[id] != nil
					})
					continue
				}
				return err
			}
			needed := slices.DeleteFunc(slices.Clone(incomplete.ids), func(id string) bool {
				if undominated(id) {
					return false
				}
				return !live
			})
			if len(needed) != 0 {
				return &reviewIncompleteObjects{needed, errIncompleteReviewWalk}
			}
			ids = slices.DeleteFunc(ids, func(id string) bool {
				_, verified := store.commits[id]
				return verified || slices.Contains(incomplete.ids, id)
			})
		}
		return nil
	}
	mark(left, reviewLeft)
	mark(right, reviewRight)
	// Git's paint_down_to_common stops once every queued commit is dominated, and so does this.
	for slices.ContainsFunc(pending, undominated) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		visit, pending = pending, visit[:0]
		// Read common commits first, so their dominated mark reaches what they reach.
		unread = unread[:0]
		for _, id := range visit {
			if _, verified := store.commits[id]; !verified && marks[id]&^reviewQueued == reviewLeft|reviewRight {
				unread = append(unread, id)
			}
		}
		var commonMissing *reviewIncompleteObjects
		if err := store.readReviewParents(ctx, unread); err != nil {
			if !errors.As(err, &commonMissing) {
				return nil, err
			}
		}
		meet(visit)
		if commonMissing != nil {
			live := slices.ContainsFunc(visit, undominated)
			var still []string
			for _, id := range commonMissing.ids {
				if undominated(id) || live {
					still = append(still, id)
				}
			}
			if len(still) != 0 {
				return nil, &reviewIncompleteObjects{still, errIncompleteReviewWalk}
			}
		}
		// Read all unread entries in one batch. readFrontier propagates
		// dominance, then reports a missing dominated entry only while an
		// undominated commit is still queued.
		unread = unread[:0]
		for _, id := range visit {
			if _, verified := store.commits[id]; !verified {
				unread = append(unread, id)
			}
		}
		if err := readFrontier(unread); err != nil {
			return nil, err
		}
		for _, id := range visit {
			if _, verified := store.commits[id]; verified && !undominated(id) {
				dominated = append(dominated, id)
			}
		}
		prune()
		for _, id := range visit {
			ancestry := marks[id] &^ reviewQueued
			marks[id] = ancestry
			switch {
			case ancestry&reviewDominated != 0:
				continue
			case ancestry == reviewLeft|reviewRight:
				common = append(common, id)
				mark(id, reviewDominated)
				prune()
				continue
			}
			for _, parent := range store.commits[id] {
				mark(parent, ancestry)
			}
		}
	}
	return common, nil
}

func (store *reviewObjectStore) readReviewParents(ctx context.Context, ids []string) error {
	err := store.readEach(ctx, "commit", ids, false, func(i int, body []byte) error {
		id := ids[i]
		parents, err := reviewCommitParents(store.format, id, body)
		if err == nil {
			store.commits[id] = parents
		}
		return err
	})
	if !errors.Is(err, errReviewObjectMissing) {
		return err
	}
	// readEach stopped at the first missing header. Identify all missing
	// entries and read the rest so their verified parents are available.
	result, checkErr := store.gitOK(ctx, store.objects, strings.Join(ids, "\n")+"\n", "cat-file", "--batch-check=%(objectname)")
	if checkErr != nil {
		return checkErr
	}
	lines := strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n")
	if len(lines) != len(ids) || result.Stderr != "" {
		return err
	}
	var missing, present []string
	for i, id := range ids {
		if _, ok := store.commits[id]; ok {
			continue
		}
		switch lines[i] {
		case id:
			present = append(present, id)
		case id + " missing":
			missing = append(missing, id)
		default:
			return err
		}
	}
	if len(present) > 0 {
		if readErr := store.readEach(ctx, "commit", present, false, func(i int, body []byte) error {
			id := present[i]
			parents, parseErr := reviewCommitParents(store.format, id, body)
			if parseErr == nil {
				store.commits[id] = parents
			}
			return parseErr
		}); readErr != nil {
			return readErr
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &reviewIncompleteObjects{missing, errIncompleteReviewWalk}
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
