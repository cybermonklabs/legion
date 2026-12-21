package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/reviewround"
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
	if !reviewround.IsHead(left) || !reviewround.IsHead(right) {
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
	// A dominated commit the store lacks is below a common ancestor. While an undominated
	// commit is still queued, its walk may need that ancestry, so a missing dominated commit
	readFrontier := func(ids []string, live bool) error {
		for len(ids) != 0 {
			err := store.readReviewParents(ctx, ids)
			// Propagate dominance from entries just read before deciding
			// which missing entries are still needed.
			for _, id := range ids {
				if _, verified := store.commits[id]; verified && !undominated(id) {
					dominated = append(dominated, id)
				}
			}
			prune()
			var incomplete *reviewIncompleteObjects
			if !errors.As(err, &incomplete) {
				// An unreadable dominated commit is treated like a missing one.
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
		// Read dominated entries first so their marks prune live entries before
		// those are demanded. A missing or unreadable dominated entry only ends
		// that branch; any other error (a failed Git command) stops the walk.
		unread = unread[:0]
		var liveUnread []string
		for _, id := range visit {
			if _, verified := store.commits[id]; !verified {
				if undominated(id) {
					liveUnread = append(liveUnread, id)
				} else {
					unread = append(unread, id)
				}
			}
		}
		if len(unread) > 0 {
			if err := readFrontier(unread, len(liveUnread) > 0); err != nil {
				return nil, err
			}
		}
		if err := readFrontier(liveUnread, true); err != nil {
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
		parents, err := reviewCommitParents(id, body)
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
			parents, parseErr := reviewCommitParents(id, body)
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
