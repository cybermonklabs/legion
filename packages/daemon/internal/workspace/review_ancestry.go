package workspace

import (
	"bytes"
	"container/heap"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

const (
	reviewLeft uint8 = 1 << iota
	reviewRight
	reviewDominated
	reviewQueued
	reviewShadowed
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

type reviewPaintEntry struct {
	id    string
	date  uint64
	order int
	depth int
	marks uint8
}

func (entry *reviewPaintEntry) before(other *reviewPaintEntry) bool {
	if entry.date != other.date {
		return entry.date > other.date
	}
	return entry.order < other.order
}

type reviewPaintQueue []*reviewPaintEntry

func (q reviewPaintQueue) Len() int           { return len(q) }
func (q reviewPaintQueue) Less(i, j int) bool { return q[i].before(q[j]) }
func (q reviewPaintQueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *reviewPaintQueue) Push(entry any) {
	*q = append(*q, entry.(*reviewPaintEntry))
}
func (q *reviewPaintQueue) Pop() any {
	last := len(*q) - 1
	entry := (*q)[last]
	(*q)[last] = nil
	*q = (*q)[:last]
	return entry
}

type reviewPaintDepthQueue struct{ *reviewPaintQueue }

func (q reviewPaintDepthQueue) Less(i, j int) bool {
	a, b := (*q.reviewPaintQueue)[i], (*q.reviewPaintQueue)[j]
	if a.depth != b.depth {
		return a.depth < b.depth
	}
	return a.before(b)
}

// Date-order discovery need not find a live entry by its shortest route.
// Compute the repair boundary using only parents the walk already verified.
func (store *reviewObjectStore) reviewLiveDepth(tips [2]string, entries map[string]*reviewPaintEntry, limit int) int {
	frontier := tips[:]
	var next []string
	seen := map[string]bool{tips[0]: true, tips[1]: true}
	for depth := 0; depth < limit && len(frontier) != 0; depth++ {
		for _, id := range frontier {
			entry := entries[id]
			if entry == nil || entry.marks&reviewDominated != 0 {
				continue
			}
			if entry.marks&reviewQueued != 0 {
				return depth
			}
			for _, parent := range store.commits[id].parents {
				if !seen[parent] {
					seen[parent] = true
					next = append(next, parent)
				}
			}
		}
		frontier, next = next, frontier[:0]
	}
	return limit
}

// commonAncestors paints both tips down to common ancestors. Both sides take
// breadth-first steps until they meet, so a backdated tip can reach the first
// common ancestor before the other side reads behind it. Then, as in Git's
// paint_down_to_common, the walk gives newer work priority until only stale
// work remains. Dates order the walk but only verified parent edges can prune it.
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
	l, r := store.commits[left], store.commits[right]
	switch {
	case left == right || slices.Contains(r.parents, left):
		return []string{left}, nil
	case slices.Contains(l.parents, right):
		return []string{right}, nil
	}

	entries := make(map[string]*reviewPaintEntry)
	var live, stale reviewPaintQueue
	var staleOrder heap.Interface = &stale
	var common, dominated []string
	var visit []*reviewPaintEntry
	byDate := false
	order := 0
	mark := func(id string, marks uint8, date uint64, depth int) {
		entry := entries[id]
		if entry == nil {
			entry = &reviewPaintEntry{id: id}
			entries[id] = entry
		}
		if entry.marks&reviewDominated != 0 || entry.marks&marks == marks {
			if marks == reviewDominated {
				entry.marks |= reviewShadowed
			}
			return
		}
		entry.marks |= marks
		if marks != reviewDominated && entry.marks&reviewQueued != 0 {
			entry.depth = min(entry.depth, depth)
			return
		}
		entry.depth = depth
		if marks == reviewDominated {
			if _, verified := store.commits[id]; verified {
				dominated = append(dominated, id)
				return
			}
		}
		if entry.marks&reviewQueued == 0 {
			entry.marks |= reviewQueued
			entry.date, entry.order = date, order
			order++
		}
		if marks == reviewDominated {
			heap.Push(staleOrder, entry)
		} else if byDate {
			heap.Push(&live, entry)
		} else {
			live = append(live, entry)
		}
	}
	prune := func() {
		for len(dominated) != 0 {
			last := len(dominated) - 1
			entry := entries[dominated[last]]
			commit := store.commits[entry.id]
			dominated = dominated[:last]
			for _, parent := range commit.parents {
				mark(parent, reviewDominated, commit.date, entry.depth+1)
			}
		}
	}
	meet := func(entry *reviewPaintEntry) {
		if entry.marks&^reviewQueued != reviewLeft|reviewRight {
			return
		}
		if commit, verified := store.commits[entry.id]; verified {
			common = append(common, entry.id)
			mark(entry.id, reviewDominated, commit.date, entry.depth)
			prune()
		}
	}
	readStale := func(ids []string) error {
		err := store.readReviewParents(ctx, ids)
		for _, id := range ids {
			if _, verified := store.commits[id]; verified {
				dominated = append(dominated, id)
			}
		}
		prune()
		return err
	}
	// A backdated live path must advance even if the stale queue holds newer dates.
	// Bound the extra reads by the work left on live paths, not the width of old merges.
	const staleBurst = 32
	credit := staleBurst
	staleLookahead := 0
	// Wider batches may spend at most one eighth of the remaining object budget.
	// After that, both stale allowances grow only with live work.
	wideStaleCredit := (reviewLimits.readObjects - store.readObjects) / 8
	var probe []string
	resolveLiveHoles := func(incomplete *reviewIncompleteObjects) error {
		needed := incomplete.ids
		dominatedID := func(id string) bool { return entries[id].marks&reviewDominated != 0 }
		needed = slices.DeleteFunc(needed, dominatedID)
		if len(needed) == 0 {
			return nil
		}
		if len(stale) != 0 && credit != 0 {
			horizon := 0
			for _, id := range needed {
				horizon = max(horizon, entries[id].depth)
			}
			// A date group can encounter a live hole before a shallower stale
			// path proves the hole irrelevant. Dates are not evidence for repair.
			staleOrder = reviewPaintDepthQueue{&stale}
			heap.Init(staleOrder)
			defer func() {
				staleOrder = &stale
				heap.Init(&stale)
			}()
			for len(stale) != 0 && stale[0].depth <= horizon && len(needed) != 0 && credit != 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
				depth := stale[0].depth
				probe = probe[:0]
				for len(stale) != 0 && stale[0].depth == depth && len(probe) < reviewChunkObjects && credit != 0 {
					entry := heap.Pop(staleOrder).(*reviewPaintEntry)
					credit--
					if _, verified := store.commits[entry.id]; !verified {
						probe = append(probe, entry.id)
					}
				}
				var olderHole *reviewIncompleteObjects
				if err := readStale(probe); err != nil && !errors.As(err, &olderHole) {
					return err
				}
				needed = slices.DeleteFunc(needed, dominatedID)
			}
		}
		if len(needed) != 0 {
			return &reviewIncompleteObjects{needed, errIncompleteReviewWalk}
		}
		return nil
	}
	mark(left, reviewLeft, l.date, 0)
	mark(right, reviewRight, r.date, 0)
	var pendingRepair *reviewIncompleteObjects
	repairWaves := 0
	const liveBatchesPerStaleProbe = 2
	liveBatchesSinceStale := liveBatchesPerStaleProbe
	skippedStaleProbe := ""
	hasLive := func() bool {
		// Promotion leaves an entry in the live heap until it reaches the front.
		for len(live) != 0 && live[0].marks&reviewDominated != 0 {
			heap.Pop(&live)
		}
		return len(live) != 0
	}
	// A later date must not cause repair or refusal before the earlier
	// work has propagated its verified edges.
	restoreLaterDates := func(queue *reviewPaintQueue, incomplete *reviewIncompleteObjects) {
		date := visit[0].date
		split := slices.IndexFunc(visit, func(entry *reviewPaintEntry) bool { return entry.date != date })
		if split < 0 {
			return
		}
		for _, entry := range visit[split:] {
			if queue == &stale {
				// readStale already propagated the verified entries.
				if _, verified := store.commits[entry.id]; verified {
					continue
				}
			} else if entry.marks&reviewDominated != 0 {
				continue
			}
			heap.Push(queue, entry)
		}
		visit = visit[:split]
		if incomplete != nil {
			incomplete.ids = slices.DeleteFunc(incomplete.ids, func(id string) bool { return entries[id].date != date })
		}
	}
	readDateBatch := func(ids []string, queue *reviewPaintQueue, read func([]string) error) error {
		err := read(ids)
		if err == nil || queue == nil {
			return err
		}
		var refusal *reviewObjectError
		if !errors.As(err, &refusal) || entries[refusal.oid] == nil || entries[refusal.oid].date == visit[0].date {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		date := visit[0].date
		restoreLaterDates(queue, nil)
		needed := slices.DeleteFunc(ids, func(id string) bool {
			_, verified := store.commits[id]
			return verified || entries[id].date != date
		})
		return read(needed)
	}
	readLive := func(ids []string) error { return store.readReviewParents(ctx, ids) }
	for {
		if !byDate && len(common) != 0 {
			heap.Init(&live)
			byDate = true
		}
		if !hasLive() {
			// Save the pairwise pass for candidates whose order is still unknown.
			return slices.DeleteFunc(common, func(id string) bool { return entries[id].marks&reviewShadowed != 0 }), nil
		}
		if pendingRepair != nil && repairWaves == 0 {
			return nil, pendingRepair
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		advanceStale := false
		staleProbe := false
		firstDateStale := 0
		orderedBatch := byDate && pendingRepair == nil
		var liveOrder *reviewPaintQueue
		if !orderedBatch {
			visit, live = live, visit[:0]
		} else {
			liveOrder = &live
			queue, limit := &live, reviewChunkObjects
			crossDateLimit := 64
			var other *reviewPaintEntry
			if len(stale) != 0 {
				other = stale[0]
				if credit != 0 && other.before(live[0]) {
					queue, limit = &stale, min(credit+staleLookahead, reviewChunkObjects)
					crossDateLimit = 512
					advanceStale = true
					other = live[0]
				} else if credit != 0 && liveBatchesSinceStale >= liveBatchesPerStaleProbe && other.id != skippedStaleProbe {
					// Dates can hide the stale proof that would stop the live
					// walk. Probe once, then let live work advance twice.
					queue, limit = &stale, 1
					advanceStale, staleProbe = true, true
					other = live[0]
				}
			}
			// Batch across dates, but leave the other queue's higher-priority
			// work a chance to expose new edges before reading farther.
			date := (*queue)[0].date
			visit = visit[:0]
			for len(*queue) != 0 && len(visit) < limit {
				next := (*queue)[0]
				if advanceStale && firstDateStale == credit {
					break
				}
				if next.date != date {
					if len(visit) >= crossDateLimit || (other != nil && other.before(next)) ||
						(advanceStale && len(visit)-firstDateStale >= staleLookahead) {
						break
					}
				} else if advanceStale {
					firstDateStale++
				}
				entry := heap.Pop(queue).(*reviewPaintEntry)
				if advanceStale || entry.marks&reviewDominated == 0 {
					visit = append(visit, entry)
				}
			}
		}

		unread = unread[:0]
		if advanceStale {
			liveBatchesSinceStale = 0
			// Work from later dates cannot spend the slots reserved for the
			// next stale entry in priority order, even when every read succeeds.
			credit -= firstDateStale
			laterDates := len(visit) - firstDateStale
			staleLookahead -= laterDates
			wideStaleCredit = max(0, wideStaleCredit-laterDates)
			for _, entry := range visit {
				if _, verified := store.commits[entry.id]; !verified {
					unread = append(unread, entry.id)
				}
			}
			if err := readDateBatch(unread, &stale, readStale); err != nil {
				incomplete := errors.As(err, &pendingRepair)
				if staleProbe {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return nil, ctxErr
					}
					var refused *reviewObjectError
					if incomplete || (errors.As(err, &refused) && refused.oid == visit[0].id) {
						// The ordinary walk still checks this object if needed.
						skippedStaleProbe = visit[0].id
						heap.Push(&stale, visit[0])
						pendingRepair = nil
						continue
					}
				}
				if !incomplete {
					return nil, err
				}
				restoreLaterDates(&stale, pendingRepair)
				if len(pendingRepair.ids) == 0 {
					pendingRepair = nil
					continue
				}
				deepestHole := 0
				for _, id := range pendingRepair.ids {
					deepestHole = max(deepestHole, entries[id].depth)
				}
				// A speculative stale probe can outrun several live date groups.
				// Let the live paths catch up before requesting a repair.
				repairWaves = deepestHole - store.reviewLiveDepth(tips, entries, deepestHole) + 1
			}
			continue
		}

		// A readable common commit may prove another commit in the batch
		// irrelevant before the walk has to treat it as missing.
		for _, entry := range visit {
			if _, verified := store.commits[entry.id]; !verified && entry.marks&^reviewQueued == reviewLeft|reviewRight {
				unread = append(unread, entry.id)
			}
		}
		var incomplete *reviewIncompleteObjects
		if err := readDateBatch(unread, liveOrder, readLive); err != nil && !errors.As(err, &incomplete) {
			return nil, err
		}
		if incomplete != nil && orderedBatch {
			restoreLaterDates(&live, incomplete)
		}
		for _, entry := range visit {
			meet(entry)
		}
		credit = staleBurst * len(visit)
		if incomplete != nil {
			if err := resolveLiveHoles(incomplete); err != nil {
				return nil, err
			}
		}
		unread = unread[:0]
		for _, entry := range visit {
			if _, verified := store.commits[entry.id]; !verified && entry.marks&reviewDominated == 0 {
				unread = append(unread, entry.id)
			}
		}
		err := readDateBatch(unread, liveOrder, readLive)
		credit = min(credit, staleBurst*len(visit))
		if err != nil {
			if !errors.As(err, &incomplete) {
				return nil, err
			}
			if orderedBatch {
				restoreLaterDates(&live, incomplete)
				credit = min(credit, staleBurst*len(visit))
			}
			if err := resolveLiveHoles(incomplete); err != nil {
				return nil, err
			}
		}
		for _, entry := range visit {
			entry.marks &^= reviewQueued
			meet(entry)
			if entry.marks&reviewDominated != 0 {
				continue
			}
			commit := store.commits[entry.id]
			for _, parent := range commit.parents {
				mark(parent, entry.marks, commit.date, entry.depth+1)
			}
		}
		staleLookahead = max(credit, min(64*credit, wideStaleCredit))
		liveBatchesSinceStale++
		if pendingRepair != nil {
			repairWaves--
		}
	}
}

func (store *reviewObjectStore) readReviewParents(ctx context.Context, ids []string) error {
	read := func(ids []string) error {
		return store.readEach(ctx, "commit", ids, false, func(i int, body []byte) error {
			id := ids[i]
			commit, err := parseReviewCommit(store.format, id, body)
			if err != nil {
				return &reviewObjectError{"commit", id, err}
			}
			store.commits[id] = commit
			return nil
		})
	}
	err := read(ids)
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
	if err := read(present); err != nil {
		return err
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

// parseReviewCommit is the verified commit oid, an object of format: its parents
// (reviewCommitParents) and the committer date in the headers that follow its tree and parent lines
// (reviewCommitDate).
func parseReviewCommit(format commitid.Format, oid string, body []byte) (reviewCommit, error) {
	parents, err := reviewCommitParents(format, oid, body)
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
