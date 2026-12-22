package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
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

// mergeBase returns a verified best common ancestor. Of several, it is the one Git's merge-base
// prints: the newest committer date, and of that date the one its walk from left and right reaches
// first (firstReached), which reads no commit outside the verified set.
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
	var newest uint64
	for _, id := range best {
		newest = max(newest, store.commits[id].date)
	}
	chosen, found := store.firstReached(left, right, func(id string) bool {
		return store.commits[id].date == newest && slices.Contains(best, id)
	})
	if !found {
		return "", fmt.Errorf("cannot select a verified merge base of %s and %s", left, right)
	}
	return chosen, nil
}

// firstReached is the first commit for which wanted holds that Git's merge-base, with no
// commit-graph, finds common to left and right (paint_down_to_common in Git's commit-reach.c). Its
// walk takes the newest commit queued, and of one date the one queued first; it marks each parent
// with the sides that reach it, queueing the parent again whenever that adds a side, and passes a
// dominated mark down from each commit both sides reach. Taking only verified commits, this walk
// still reaches in Git's order the tips, the commits that one tip and no common ancestor reach, and
// the best common ancestors: commonAncestors verified each of them, and each child of one of them
// that a tip reaches is one of them, so no other commit queues or marks one of them.
func (store *reviewObjectStore) firstReached(left, right string, wanted func(string) bool) (string, bool) {
	marks := make(map[string]uint8)
	var queue reviewWalkQueue
	put := func(id string, ancestry uint8) {
		marks[id] |= ancestry
		queue.put(id, store.commits[id].date)
	}
	put(left, reviewLeft)
	put(right, reviewRight)
	for len(queue.entries) != 0 {
		id := queue.get()
		ancestry := marks[id]
		if ancestry == reviewLeft|reviewRight {
			if wanted(id) {
				return id, true
			}
			ancestry |= reviewDominated
		}
		for _, parent := range store.commits[id].parents {
			if _, verified := store.commits[parent]; verified && marks[parent]&ancestry != ancestry {
				put(parent, ancestry)
			}
		}
	}
	return "", false
}

// reviewWalkQueue is a binary heap in the order of Git's prio_queue under paint_down_to_common with
// no commit-graph: the newest committer date first, and of one date the entry put first.
type reviewWalkQueue struct {
	entries []reviewQueuedCommit
	puts    int
}

type reviewQueuedCommit struct {
	id   string
	date uint64
	put  int
}

func (queue *reviewWalkQueue) before(i, j int) bool {
	a, b := &queue.entries[i], &queue.entries[j]
	return a.date > b.date || a.date == b.date && a.put < b.put
}

func (queue *reviewWalkQueue) put(id string, date uint64) {
	queue.entries = append(queue.entries, reviewQueuedCommit{id, date, queue.puts})
	queue.puts++
	for i := len(queue.entries) - 1; i > 0; {
		parent := (i - 1) / 2
		if !queue.before(i, parent) {
			break
		}
		queue.entries[i], queue.entries[parent] = queue.entries[parent], queue.entries[i]
		i = parent
	}
}

func (queue *reviewWalkQueue) get() string {
	first := queue.entries[0].id
	last := len(queue.entries) - 1
	queue.entries[0] = queue.entries[last]
	queue.entries = queue.entries[:last]
	for i := 0; ; {
		child := 2*i + 1
		if child >= last {
			break
		}
		if child+1 < last && queue.before(child+1, child) {
			child++
		}
		if !queue.before(child, i) {
			break
		}
		queue.entries[i], queue.entries[child] = queue.entries[child], queue.entries[i]
		i = child
	}
	return first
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
	case left == right || slices.Contains(store.commits[right].parents, left):
		return []string{left}, nil
	case slices.Contains(store.commits[left].parents, right):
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
			for _, parent := range store.commits[id].parents {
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
						return id == objErr.oid || store.commits[id].parents != nil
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
			for _, parent := range store.commits[id].parents {
				mark(parent, ancestry)
			}
		}
	}
	return common, nil
}

func (store *reviewObjectStore) readReviewParents(ctx context.Context, ids []string) error {
	err := store.readEach(ctx, "commit", ids, false, func(i int, body []byte) error {
		id := ids[i]
		commit, err := parseReviewCommit(id, body)
		if err == nil {
			store.commits[id] = commit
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
			commit, parseErr := parseReviewCommit(id, body)
			if parseErr == nil {
				store.commits[id] = commit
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

// reviewCommit is a verified commit as Git reads it from its object.
type reviewCommit struct {
	parents []string
	date    uint64
}

// parseReviewCommit is the verified commit oid: its parents (reviewCommitParents) and the committer
// date in the headers that follow its tree and parent lines (reviewCommitDate).
func parseReviewCommit(oid string, body []byte) (reviewCommit, error) {
	parents, err := reviewCommitParents(oid, body)
	if err != nil {
		return reviewCommit{}, err
	}
	headers := body
	for range 1 + len(parents) {
		_, headers, _ = bytes.Cut(headers, []byte("\n"))
	}
	return reviewCommit{parents, reviewCommitDate(headers)}, nil
}

// reviewCommitDate is the committer date Git reads from the headers that follow a commit's tree and
// parent lines (parse_commit_date in Git's commit.c): they open with an "author" line and then a
// "committer" line, whose date is what follows its last ">" and Git's spaces, read as strtoumax
// reads a number in base 10. Git reads 0 for headers that lack any of that.
func reviewCommitDate(headers []byte) uint64 {
	if len(headers) <= len("author") || !bytes.HasPrefix(headers, []byte("author")) {
		return 0
	}
	_, committer, _ := bytes.Cut(headers, []byte("\n"))
	if len(committer) <= len("committer") || !bytes.HasPrefix(committer, []byte("committer")) {
		return 0
	}
	line, _, ended := bytes.Cut(committer, []byte("\n"))
	email := bytes.LastIndexByte(line, '>')
	if !ended || email < 0 {
		return 0
	}
	// Git skips its own spaces (sane_ctype), not C's: tab, carriage return and space, as the line
	// holds no line feed.
	date := bytes.TrimLeft(line[email+1:], "\t\r ")
	if len(date) == 0 || date[0] != '-' && (date[0] < '0' || date[0] > '9') {
		return 0
	}
	negative := date[0] == '-'
	if negative {
		date = date[1:]
	}
	var n uint64
	for _, c := range date {
		if c < '0' || c > '9' {
			break
		}
		digit := uint64(c - '0')
		if n > (math.MaxUint64-digit)/10 {
			return math.MaxUint64
		}
		n = n*10 + digit
	}
	if negative {
		return -n
	}
	return n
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
