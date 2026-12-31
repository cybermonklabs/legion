package classify

import (
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type Arrival struct {
	Before, Sender string
	At, Since      time.Time
}

func AdvancePullRequestHead(pr record.PullRequest, arrival Arrival, headSHA string) record.PullRequest {
	if pr.Run == nil {
		if read := arrivalPushes(pr, arrival, headSHA, nil); (read.chained(pr.HeadSHA, headSHA) && !read.waits) || pr.HeadSHA == "" {
			pr, _, _ = advance(pr, arrival, headSHA, nil)
			return pr
		}
		pr.Run = &record.HeadRun{Anchor: judgementOf(pr), Pushes: clone(pr.Pushes), Since: pr.HeadUpdatedAt, Settled: clone(pr.SettledHeads)}
	}
	pr = runStep(pr, record.RunStep{Head: headSHA, Before: arrival.Before, Sender: arrival.Sender, SyncedAt: arrival.At})
	pr.Pushes = unspentPushes(pr.Pushes, pr.Moves, true)
	return pr
}

func MovesBy(pr record.PullRequest, head string) bool {
	return head != "" && head != pr.HeadSHA
}

func NameMove(pr record.PullRequest, named record.Named) record.PullRequest {
	if pr.Run == nil || named.Before == "" || named.SHA == "" || named.Sender == "" || named.Before == named.SHA ||
		!inAGap(*pr.Run, named) || namedAlready(pr.Run.Names, named) {
		return pr
	}
	run := *pr.Run
	run.Names = append(clone(run.Names), named)
	if len(run.Names) > maxMoves {
		run.Names = run.Names[len(run.Names)-maxMoves:]
	}
	pr.Run = &run
	return replayRun(pr)
}

func namedAlready(names []record.Named, named record.Named) bool {
	for _, n := range names {
		if sameName(n, named) {
			return true
		}
	}
	return false
}

func inAGap(run record.HeadRun, named record.Named) bool {
	since, prev := run.Since, run.Anchor.HeadSHA
	for _, s := range run.Steps {
		if s.Head == "" {
			continue
		}
		if s.Before != "" && s.Sender != "" && !LateLifecycle(s.SyncedAt, named.At) && inWindow(named, prev, since) {
			return true
		}
		since, prev = s.SyncedAt, s.Head
	}
	return false
}

func inWindow(named record.Named, start string, since time.Time) bool {
	if named.At.IsZero() || since.IsZero() {
		return true
	}
	return !named.At.Before(since) && !(named.At.Equal(since) && named.SHA == start)
}

func advance(pr record.PullRequest, arrival Arrival, headSHA string, names []record.Named) (record.PullRequest, bool, []record.Named) {
	read := arrivalPushes(pr, arrival, headSHA, names)
	var chain []record.ClassifiedPush
	chained := read.path
	if read.path {
		chain = read.pushes
	} else {
		chain = chainOf(read.pushes, pr.HeadSHA, headSHA)
		chained = chain != nil
	}
	if headSHA != pr.HeadSHA {
		pr.Mergeability, pr.MergeState, pr.StateReadAt = "", record.MergeStateUnread, time.Time{}
		pr.ReviewsRequested, pr.HeadChecks, pr.EvidenceReadAt = nil, record.HeadChecksUnread, time.Time{}
		pr.NullMergeableReads, pr.NullMergeableSince = 0, time.Time{}
	}
	if !read.waits {
		pr.Moves = madeMoves(pr.Moves, pr.HeadSHA, headSHA, chain, pr.Pushes)
	}
	pr.Pushes = unspentPushes(pr.Pushes, pr.Moves, true)
	pr.HeadSHA = headSHA
	return pr, chained && !read.waits, read.names
}

const maxMoves = 32

func madeMoves(moves []record.Move, previous, head string, chain, recorded []record.ClassifiedPush) []record.Move {
	made := make([]record.Move, 0, len(chain)+1)
	for _, p := range chain {
		if moveIndex(made, p.Before, p.SHA) < 0 {
			made = append(made, record.Move{Before: p.Before, SHA: p.SHA, Pushed: true})
		}
	}
	if previous != "" && previous != head && moveIndex(made, previous, head) < 0 {
		made = append(made, record.Move{Before: previous, SHA: head, Pushed: chain != nil})
	}
	for i := range made {
		earlier := moveIndex(moves, made[i].Before, made[i].SHA)
		if earlier < 0 || len(moves[earlier].Repeats) == 0 {
			continue
		}
		if repeats := withoutCopies(moves[earlier].Repeats, chain); len(repeats) > 0 {
			made[i].Repeats = clone(repeats)
		}
	}
	kept := make([]record.Move, 0, len(moves)+len(made))
	for _, m := range moves {
		if moveIndex(made, m.Before, m.SHA) < 0 {
			kept = append(kept, m)
		}
	}
	kept = append(kept, made...)
	if len(kept) > maxMoves {
		kept = kept[len(kept)-maxMoves:]
	}
	taken := clone(chain)
	for _, p := range recorded {
		if k := indexOf(taken, p); k >= 0 {
			taken = append(taken[:k:k], taken[k+1:]...)
			continue
		}
		if moveIndex(kept, p.Before, p.SHA) >= 0 {
			kept, _ = pushedMoves(kept, p)
		}
	}
	return kept
}

func moveIndex(moves []record.Move, before, sha string) int {
	for i, m := range moves {
		if m.Before == before && m.SHA == sha {
			return i
		}
	}
	return -1
}

func indexOf(pushes []record.ClassifiedPush, p record.ClassifiedPush) int {
	for i, q := range pushes {
		if q == p {
			return i
		}
	}
	return -1
}

const maxRepeats = maxWaitingPushes

func pushedMoves(moves []record.Move, push record.ClassifiedPush) ([]record.Move, *record.ClassifiedPush) {
	i := moveIndex(moves, push.Before, push.SHA)
	if i < 0 {
		return moves, nil
	}
	moves = clone(moves)
	if !moves[i].Pushed {
		moves[i].Pushed = true
		return moves, nil
	}
	repeats := append(clone(moves[i].Repeats), push)
	var gone *record.ClassifiedPush
	if len(repeats) > maxRepeats {
		gone, repeats = &repeats[0], repeats[1:]
	}
	moves[i].Repeats = repeats
	return moves, gone
}

func arrivalPushes(pr record.PullRequest, arrival Arrival, head string, names []record.Named) arrivalRead {
	before := arrival.Before
	if before == "" {
		return arrivalRead{pushes: newestOfEachMove(pr.Pushes), names: names}
	}
	if arrival.Sender == "" || pr.HeadSHA == "" {
		return arrivalRead{pushes: beforeChain(pr, before, head), names: names}
	}
	var required, optional []record.Named
	later := func(n record.Named) bool { return !arrival.At.IsZero() && !n.At.IsZero() && n.At.After(arrival.At) }
	for _, n := range names {
		switch {
		case later(n) || !inWindow(n, pr.HeadSHA, arrival.Since):
		case !n.At.IsZero() && (n.At.Equal(arrival.At) || n.At.Equal(arrival.Since)):
			optional = append(optional, n)
		default:
			required = append(required, n)
		}
	}
	seen := append(clone(required), optional...)
	waiting := func(own *record.ClassifiedPush) arrivalRead {
		return arrivalRead{pushes: provisional(pr, seen, own), waits: true, names: names}
	}
	own := pushOf(pr, before, head, arrival.Sender)
	if own == nil {
		return waiting(nil)
	}
	path, ok := gapPath(required, optional, pr.HeadSHA, before)
	if !ok {
		return waiting(own)
	}
	var gap []record.ClassifiedPush
	for _, n := range path {
		p := pushOf(pr, n.Before, n.SHA, n.Sender)
		if p == nil {
			return waiting(own)
		}
		gap = append(gap, *p)
	}
	var left []record.Named
	for _, n := range names {
		if later(n) || (!arrival.At.IsZero() && n.At.Equal(arrival.At) && !namedAlready(path, n)) {
			left = append(left, n)
		}
	}
	return arrivalRead{pushes: withoutLoops(pr.HeadSHA, append(gap, *own)), path: true, names: left}
}

func sameName(a, b record.Named) bool {
	return a.Before == b.Before && a.SHA == b.SHA && a.Sender == b.Sender && a.At.Equal(b.At)
}

func withoutLoops(from string, path []record.ClassifiedPush) []record.ClassifiedPush {
	kept := make([]record.ClassifiedPush, 0, len(path))
	reached := map[string]int{from: 0}
	for i, p := range path {
		if k, ok := reached[p.SHA]; ok && (i < len(path)-1 || p.SHA != from) {
			for _, q := range kept[k:] {
				delete(reached, q.SHA)
			}
			reached[p.SHA] = k
			kept = kept[:k]
			continue
		}
		kept = append(kept, p)
		reached[p.SHA] = len(kept)
	}
	return kept
}

type arrivalRead struct {
	pushes      []record.ClassifiedPush
	path, waits bool
	names       []record.Named
}

func (read arrivalRead) chained(previous, head string) bool {
	return read.path || chainOf(read.pushes, previous, head) != nil
}

func gapPath(required, optional []record.Named, from, before string) ([]record.Named, bool) {
	all := append(clone(required), optional...)
	for _, n := range all {
		if n.At.IsZero() {
			byKey := map[[2]string]record.Named{}
			var named []record.ClassifiedPush
			for _, m := range newestOfEachName(all) {
				byKey[[2]string{m.Before, m.SHA}] = m
				named = append(named, record.ClassifiedPush{Before: m.Before, SHA: m.SHA})
			}
			chain := chainOf(named, from, before)
			path := make([]record.Named, 0, len(chain))
			for _, p := range chain {
				path = append(path, byKey[pushKey(p)])
			}
			return path, chain != nil || from == before
		}
	}
	sorted := make([]candidate, 0, len(all))
	for i, n := range all {
		sorted = append(sorted, candidate{n, i >= len(required)})
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].named.At.Before(sorted[j].named.At) })
	var best []record.Named
	bestOptional, ties, tries := -1, 0, 0
	var walk func(start int, at string, acc []record.Named, optional int)
	walk = func(start int, at string, acc []record.Named, optional int) {
		if tries > maxTiedOrders || (bestOptional >= 0 && optional > bestOptional) {
			return
		}
		if start == len(sorted) {
			if at != before {
				return
			}
			if bestOptional < 0 || optional < bestOptional {
				best, bestOptional, ties = acc, optional, 1
			} else {
				ties++
			}
			return
		}
		end := start
		for end < len(sorted) && sorted[end].named.At.Equal(sorted[start].named.At) {
			end++
		}
		var order func(left []candidate, at string, acc []record.Named, optional int)
		order = func(left []candidate, at string, acc []record.Named, optional int) {
			if tries++; tries > maxTiedOrders {
				return
			}
			if onlyOptional(left) {
				walk(end, at, acc, optional)
			}
			for k, c := range left {
				if c.named.Before == at {
					rest := append(append(make([]candidate, 0, len(left)-1), left[:k]...), left[k+1:]...)
					took := optional
					if c.optional {
						took++
					}
					order(rest, c.named.SHA, append(clone(acc), c.named), took)
				}
			}
		}
		order(sorted[start:end], at, acc, optional)
	}
	walk(0, from, nil, 0)
	if bestOptional < 0 || ties != 1 || tries > maxTiedOrders {
		return nil, false
	}
	return best, true
}

type candidate struct {
	named    record.Named
	optional bool
}

func onlyOptional(left []candidate) bool {
	for _, c := range left {
		if !c.optional {
			return false
		}
	}
	return true
}

const maxTiedOrders = 4096

func provisional(pr record.PullRequest, seen []record.Named, own *record.ClassifiedPush) []record.ClassifiedPush {
	all := clone(pr.Pushes)
	for _, m := range pr.Moves {
		all = append(all, m.Repeats...)
	}
	pick := map[[2]string]record.ClassifiedPush{}
	for _, p := range all {
		pick[pushKey(p)] = p
	}
	for _, n := range newestOfEachName(seen) {
		if p := pushOf(pr, n.Before, n.SHA, n.Sender); p != nil {
			pick[pushKey(*p)] = *p
		}
	}
	if own != nil {
		pick[pushKey(*own)] = *own
	}
	kept := make([]record.ClassifiedPush, 0, len(pick))
	for _, p := range newestOfEachMove(all) {
		kept = append(kept, pick[pushKey(p)])
	}
	return kept
}

func beforeChain(pr record.PullRequest, before, head string) []record.ClassifiedPush {
	pushes := oldestOfEachMove(pr.Pushes)
	if pr.HeadSHA == "" || chainOf(pushes, pr.HeadSHA, head) != nil {
		return pushes
	}
	with := clone(pushes)
	for _, m := range pr.Moves {
		if len(m.Repeats) > 0 {
			with = append(with, m.Repeats[0])
		}
	}
	if len(with) == len(pushes) {
		return pushes
	}
	var first []record.ClassifiedPush
	if before != pr.HeadSHA {
		if first = chainOf(with, pr.HeadSHA, before); first == nil {
			return pushes
		}
	}
	second := chainOf(with, before, head)
	if second == nil {
		return pushes
	}
	return append(first, second...)
}

func pushOf(pr record.PullRequest, before, head, sender string) *record.ClassifiedPush {
	by := func(p record.ClassifiedPush) bool {
		return p.Before == before && p.SHA == head && (p.Sender == sender || p.Sender == "")
	}
	for _, p := range pr.Pushes {
		if by(p) {
			return &p
		}
	}
	if i := moveIndex(pr.Moves, before, head); i >= 0 {
		for _, p := range pr.Moves[i].Repeats {
			if by(p) {
				return &p
			}
		}
	}
	return nil
}

func newestOfEachName(names []record.Named) []record.Named {
	newest := map[[2]string]int{}
	for i, n := range names {
		key := [2]string{n.Before, n.SHA}
		if j, ok := newest[key]; !ok || !names[j].At.After(n.At) {
			newest[key] = i
		}
	}
	kept := make([]record.Named, 0, len(newest))
	for i, n := range names {
		if newest[[2]string{n.Before, n.SHA}] == i {
			kept = append(kept, n)
		}
	}
	return kept
}

func oldestOfEachMove(pushes []record.ClassifiedPush) []record.ClassifiedPush {
	seen := map[[2]string]bool{}
	kept := make([]record.ClassifiedPush, 0, len(pushes))
	for _, p := range pushes {
		if !seen[pushKey(p)] {
			seen[pushKey(p)] = true
			kept = append(kept, p)
		}
	}
	return kept
}

func newestOfEachMove(pushes []record.ClassifiedPush) []record.ClassifiedPush {
	last := map[[2]string]int{}
	for i, p := range pushes {
		last[pushKey(p)] = i
	}
	kept := make([]record.ClassifiedPush, 0, len(last))
	for i, p := range pushes {
		if last[pushKey(p)] == i {
			kept = append(kept, p)
		}
	}
	return kept
}

func chainOf(pushes []record.ClassifiedPush, from, to string) []record.ClassifiedPush {
	if from == "" || from == to {
		return nil
	}
	type reach struct {
		head string
		via  []record.ClassifiedPush
	}
	reached := map[string]bool{to: true}
	for frontier := []reach{{head: to}}; len(frontier) > 0; {
		current := frontier[0]
		frontier = frontier[1:]
		for _, p := range pushes {
			if p.SHA != current.head || p.Before == "" || reached[p.Before] {
				continue
			}
			via := append([]record.ClassifiedPush{p}, current.via...)
			if p.Before == from {
				return via
			}
			reached[p.Before] = true
			frontier = append(frontier, reach{head: p.Before, via: via})
		}
	}
	return nil
}

func Settled(pr record.PullRequest) bool {
	return pr.CheckedHead != "" && pr.CheckedHead == pr.HeadSHA
}

func ChecksConcludedOnHead(pr record.PullRequest) bool {
	return len(HeadRuns(pr)) > 0
}

func HeadRuns(pr record.PullRequest) []record.AttemptRun {
	var runs []record.AttemptRun
	for _, run := range pr.CheckRuns {
		if run.Head != "" && run.Head == pr.HeadSHA {
			runs = append(runs, run)
		}
	}
	return runs
}

func SettlementFor(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	head := candidate.Head
	if head != pr.HeadSHA {
		return pr, false
	}
	if head == pr.CheckedHead {
		return pr, true
	}
	remembered := record.Settlement{Head: head}
	for _, settled := range pr.SettledHeads {
		if settled.Head == head {
			remembered = settled
		}
	}
	return withFence(pr, remembered), true
}

func fenceEntry(pr record.PullRequest) record.Settlement {
	return record.Settlement{Head: pr.CheckedHead, CheckRuns: clone(pr.CheckRuns), Generation: pr.Generation, Snapshot: pr.Snapshot,
		Failing: clone(pr.Failing), Cancelled: clone(pr.Cancelled), Statuses: clone(pr.Statuses)}
}

func withFence(pr record.PullRequest, entry record.Settlement) record.PullRequest {
	pr.CheckedHead = entry.Head
	pr.Failing, pr.Cancelled = append([]string{}, entry.Failing...), append([]string{}, entry.Cancelled...)
	pr.CheckRuns, pr.Statuses = clone(entry.CheckRuns), clone(entry.Statuses)
	pr.Generation, pr.Snapshot = entry.Generation, entry.Snapshot
	return pr
}

const maxSettledHeads = 16

func rememberSettled(settled []record.Settlement, pr record.PullRequest) []record.Settlement {
	kept := make([]record.Settlement, 0, len(settled)+1)
	for _, entry := range settled {
		if entry.Head != pr.CheckedHead {
			kept = append(kept, entry)
		}
	}
	if drop := len(kept) - (maxSettledHeads - 1); drop > 0 {
		kept = kept[drop:]
	}
	return append(kept, fenceEntry(pr))
}

func HeadPushKnown(pr record.PullRequest, head string) bool {
	for _, p := range pr.Pushes {
		if p.SHA == head {
			return true
		}
	}
	return false
}

func unspentPushes(pushes []record.ClassifiedPush, moves []record.Move, arrival bool) []record.ClassifiedPush {
	made := map[[2]string]bool{}
	for _, m := range moves {
		made[[2]string{m.Before, m.SHA}] = true
	}
	kept := make([]record.ClassifiedPush, 0, len(pushes))
	for _, p := range pushes {
		if (p.Before == "" && arrival) || made[pushKey(p)] {
			continue
		}
		kept = append(kept, p)
	}
	return kept
}

func ApplyPush(pr record.PullRequest, push record.ClassifiedPush) record.PullRequest {
	pr, _ = ApplyPushDropping(pr, push)
	return pr
}

type Dropped struct {
	Waiting []record.ClassifiedPush
	Repeat  *record.ClassifiedPush
	Copy    *record.ClassifiedPush
}

func ApplyPushDropping(pr record.PullRequest, push record.ClassifiedPush) (record.PullRequest, Dropped) {
	var dropped Dropped
	pr.Moves, dropped.Repeat = pushedMoves(pr.Moves, push)
	recorded := append(append(make([]record.ClassifiedPush, 0, len(pr.Pushes)+1), pr.Pushes...), push)
	unspent, copied := cappedCopies(unspentPushes(recorded, pr.Moves, false), push)
	dropped.Copy = copied
	var gone map[[2]string]bool
	pr.Pushes, gone = boundedPushes(unspent, pr.HeadSHA)
	dropped.Waiting = newestOfKeys(unspent, gone)
	if pr.Run == nil {
		return pr, dropped
	}
	run := *pr.Run
	run.Pushes = append(clone(run.Pushes), push)
	run.Pushes, _ = cappedCopies(withoutKeys(run.Pushes, gone), push)
	if dropped.Repeat != nil {
		run.Pushes = withoutCopies(run.Pushes, []record.ClassifiedPush{*dropped.Repeat})
	}
	pr.Run = &run
	return replayRun(pr), dropped
}

const maxCopies = maxRepeats + 1

func cappedCopies(pushes []record.ClassifiedPush, push record.ClassifiedPush) ([]record.ClassifiedPush, *record.ClassifiedPush) {
	var at []int
	for i, p := range pushes {
		if pushKey(p) == pushKey(push) {
			at = append(at, i)
		}
	}
	if len(at) <= maxCopies {
		return pushes, nil
	}
	gone := pushes[at[1]]
	return append(append(make([]record.ClassifiedPush, 0, len(pushes)-1), pushes[:at[1]]...), pushes[at[1]+1:]...), &gone
}

func withoutCopies(pushes, gone []record.ClassifiedPush) []record.ClassifiedPush {
	if len(gone) == 0 {
		return pushes
	}
	left := clone(gone)
	kept := make([]record.ClassifiedPush, 0, len(pushes))
	for _, p := range pushes {
		if k := indexOf(left, p); k >= 0 {
			left = append(left[:k:k], left[k+1:]...)
			continue
		}
		kept = append(kept, p)
	}
	return kept
}

func withoutKeys(pushes []record.ClassifiedPush, gone map[[2]string]bool) []record.ClassifiedPush {
	if len(gone) == 0 {
		return pushes
	}
	kept := make([]record.ClassifiedPush, 0, len(pushes))
	for _, p := range pushes {
		if !gone[pushKey(p)] {
			kept = append(kept, p)
		}
	}
	return kept
}

func newestOfKeys(pushes []record.ClassifiedPush, keys map[[2]string]bool) []record.ClassifiedPush {
	if len(keys) == 0 {
		return nil
	}
	var newest []record.ClassifiedPush
	for _, p := range newestOfEachMove(pushes) {
		if keys[pushKey(p)] {
			newest = append(newest, p)
		}
	}
	return newest
}

const maxWaitingPushes = 16

func boundedPushes(pushes []record.ClassifiedPush, head string) ([]record.ClassifiedPush, map[[2]string]bool) {
	onPath := onPathFrom(pushes, head)
	newest := map[[2]string]int{}
	for i, p := range pushes {
		if !onPath[pushKey(p)] {
			newest[pushKey(p)] = i
		}
	}
	if len(newest) <= maxWaitingPushes {
		return pushes, nil
	}
	gone := map[[2]string]bool{}
	for i, p := range pushes {
		if newest[pushKey(p)] == i && !onPath[pushKey(p)] && len(newest)-len(gone) > maxWaitingPushes {
			gone[pushKey(p)] = true
		}
	}
	return withoutKeys(pushes, gone), gone
}

func ApplySettlement(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	classified := ClassifySettlement(pr, candidate)
	if classified == SettlementStatusesOnly && candidate.Head == pr.CheckedHead {
		pr.Statuses = mergedStatuses(pr, candidate, SettlementStatusesOnly)
		return pr, true
	}
	if classified != SettlementNewer {
		return pr, false
	}
	fence := mergeAttemptSets(pr.CheckRuns, stampedRuns(candidate))
	outcome := concludedBy(fence, EffectiveOutcome(pr, candidate))
	pr.CheckRuns = fence
	if candidate.Head == pr.CheckedHead {
		pr.Generation = candidate.Generation
		pr.Snapshot = candidate.Snapshot
		pr.Statuses = mergedStatuses(pr, candidate, SettlementNewer)
	}
	pr.Failing = append([]string(nil), outcome.Failing...)
	pr.Cancelled = append([]string(nil), outcome.Cancelled...)
	return pr, true
}

func LateLifecycle(observed, applied time.Time) bool {
	return !observed.IsZero() && !applied.IsZero() && observed.Before(applied)
}

// A move that starts elsewhere can be the first delivered move of an out-of-order sequence.
func SynchronizeNeedsHeadRead(pr record.PullRequest, move record.Named) bool {
	return pr.State == record.PullRequestOpen && move.Before != "" && move.SHA != "" &&
		move.Before != pr.HeadSHA && !move.At.IsZero() && !move.At.Before(pr.HeadUpdatedAt)
}

func RepeatedClose(pr record.PullRequest, observed time.Time) bool {
	return pr.State == record.PullRequestClosed && !observed.After(pr.HeadUpdatedAt)
}

func LatestClock(applied, observed time.Time) time.Time {
	if observed.After(applied) {
		return observed
	}
	return applied
}

func pathFrom(pushes []record.ClassifiedPush, head string, unplaced bool) []record.ClassifiedPush {
	var path []record.ClassifiedPush
	reached, included := map[string]bool{head: true}, make([]bool, len(pushes))
	for grew := true; grew; {
		grew = false
		for i, p := range pushes {
			if !included[i] && ((unplaced && p.Before == "") || reached[p.Before]) {
				path = append(path, p)
				included[i], reached[p.SHA] = true, true
				grew = true
			}
		}
	}
	return path
}

func pushKey(p record.ClassifiedPush) [2]string {
	return [2]string{p.Before, p.SHA}
}

func onPathFrom(pushes []record.ClassifiedPush, head string) map[[2]string]bool {
	onPath := map[[2]string]bool{}
	for _, p := range pathFrom(pushes, head, false) {
		onPath[pushKey(p)] = true
	}
	return onPath
}

// ApprovalStands says that an approval of reviewed counts at pr's head because it names that head. A
// person's approval, a linked pull request's approval, the merger's instructions and a push's take-back
// read only this; the review app's approval of the task's own pull request also counts where
// ApprovalCarries says so.
func ApprovalStands(pr record.PullRequest, reviewed string) bool {
	return reviewed != "" && reviewed == pr.HeadSHA && !CodeOnItsWay(pr)
}

// ApprovalCarries says that an approval of reviewed, an earlier commit, counts at pr's head: Dispatch
// answered that the head adds only merges of pr's base to reviewed (ForwardCarries), and no push is on
// its way. Only the review app's approval submitted on the task's own pull request (ApprovalOn) counts
// by it.
func ApprovalCarries(pr record.PullRequest, reviewed string) bool {
	return ForwardCarries(pr, reviewed) && !CodeOnItsWay(pr)
}

// ApprovalOn says that d is the review app's approval submitted on pr itself: the only decision that
// can carry to a later head of pr (ApprovalCarries) or ask Dispatch for that (ForwardDue). A person's
// approval, one copied from another pull request at the same head, and one that names no pull request
// it was submitted on count only at the head they name.
func ApprovalOn(pr record.PullRequest, d *record.ReviewDecision) bool {
	return d != nil && d.State == "approved" && !d.Person && d.SubmittedOn != nil &&
		d.SubmittedOn.Number == pr.Number && strings.EqualFold(d.SubmittedOn.Repo, pr.Repo)
}

// ForwardCarries says that pr's stored forward-merge answer, read from reviewed to pr's present head
// on pr's present base, decides that the head adds only merges of the base: the read the core's
// carriedTo takes for a pass.
func ForwardCarries(pr record.PullRequest, reviewed string) bool {
	read := pr.ForwardRead
	if read == nil || read.Answer == nil || !forwardReadOf(pr, reviewed) {
		return false
	}
	carries, decided := read.Answer.Carries()
	return carries && decided
}

// ForwardDue says that the review app's approval of reviewed, an earlier commit than pr's head, asks
// Dispatch whether the head adds only merges of pr's base to it: pr is an open pull request of a task on
// a base, no push is on its way, and pr holds no read of that pair on that base that is answered or that
// a round or an attestation waits for (Carry). An answer that decides nothing ends it too: the approval
// stays set aside as one of other code, and nothing is asked again (it fails closed).
func ForwardDue(pr record.PullRequest, reviewed string) bool {
	if !forwardOpen(pr, reviewed) || pr.Base == "" || pr.Task == "" {
		return false
	}
	read := pr.ForwardRead
	return !forwardReadOf(pr, reviewed) || read.Answer == nil && !read.Carry
}

// ForwardPending says that the read asked for the review app's approval of reviewed (ForApproval) is
// not answered yet: the review round waits for it, and its answer settles the round again. Another
// read of the pair, such as an attestation's, does not hold the round.
func ForwardPending(pr record.PullRequest, reviewed string) bool {
	return forwardOpen(pr, reviewed) && forwardReadOf(pr, reviewed) && pr.ForwardRead.Answer == nil &&
		pr.ForwardRead.ForApproval()
}

func forwardOpen(pr record.PullRequest, reviewed string) bool {
	return reviewed != "" && reviewed != pr.HeadSHA && pr.State == record.PullRequestOpen && !CodeOnItsWay(pr)
}

// forwardReadOf says that pr holds a read from reviewed to its present head on its present base.
func forwardReadOf(pr record.PullRequest, reviewed string) bool {
	read := pr.ForwardRead
	return read != nil && reviewed != "" && reviewed != pr.HeadSHA && read.From == reviewed && read.Head == pr.HeadSHA &&
		read.BaseBranch == pr.Base
}

func ApprovalSetAside(pr record.PullRequest, reviewed string) bool {
	return reviewed != "" && !ApprovalStands(pr, reviewed) && !CodeOnItsWay(pr)
}

func CodeOnItsWay(pr record.PullRequest) bool {
	return len(pathFrom(withoutDeletions(pr.Pushes), pr.HeadSHA, true)) > 0
}

func withoutDeletions(pushes []record.ClassifiedPush) []record.ClassifiedPush {
	for i, p := range pushes {
		if !commitid.Zero(p.SHA) {
			continue
		}
		kept := append(make([]record.ClassifiedPush, 0, len(pushes)-1), pushes[:i]...)
		for _, q := range pushes[i+1:] {
			if !commitid.Zero(q.SHA) {
				kept = append(kept, q)
			}
		}
		return kept
	}
	return pushes
}

func RoundWaitsOnMergeState(at phase.Phase, joinedReview bool, reviewer record.PhaseRow, pr *record.PullRequest) bool {
	return RoundWaitsOnMergeStateOf(at, joinedReview, reviewer, pr, false)
}

// RoundWaitsOnMergeStateOf is RoundWaitsOnMergeState where carried says that the reviewer's approval
// counts at pr's head by ApprovalCarries, as the review app's approval of the task's own pull request.
func RoundWaitsOnMergeStateOf(at phase.Phase, joinedReview bool, reviewer record.PhaseRow, pr *record.PullRequest, carried bool) bool {
	if (at != phase.Reviewing && !joinedReview) || pr == nil || reviewer.Decision == nil {
		return false
	}
	return pr.State == record.PullRequestOpen && reviewer.Decision.State == "approved" &&
		(ApprovalStands(*pr, reviewer.Decision.Head) || carried) && MergeOutcomeOf(*pr, pr.StateReadAt) != MergeEndsRound &&
		!ConflictRound(*pr)
}

type MergeOutcome int

const (
	MergeEndsRound MergeOutcome = iota + 1
	MergeWaitsQuietly
	MergeWaitsTold
	MergeWaitsToldNullMergeable
	MergeWaitsToldReviewRequested
)

func (o MergeOutcome) Told() bool {
	return o == MergeWaitsTold || o == MergeWaitsToldNullMergeable || o == MergeWaitsToldReviewRequested
}

func (o MergeOutcome) Hold() record.StuckHold {
	switch o {
	case MergeWaitsToldNullMergeable:
		return record.StuckHoldMergeableNull
	case MergeWaitsToldReviewRequested:
		return record.StuckHoldReviewRequested
	}
	return ""
}

func EvidenceStands(pr record.PullRequest) bool {
	return pr.EvidenceReadAt.Equal(pr.StateReadAt)
}

func NullMergeableStanding(pr record.PullRequest) bool {
	return EvidenceStands(pr) && pr.NullMergeableReads > 0
}

const NullMergeableFloor = 90 * time.Second

const NullMergeableTellAfter = 30 * time.Minute

func MergeOutcomeOf(pr record.PullRequest, at time.Time) MergeOutcome {
	switch {
	case pr.MergeState.Mergeable():
		return MergeEndsRound
	case pr.MergeState == record.MergeStateUnread, FirstConflictReadWaits(pr), !ChecksConcludedOnHead(pr):
		return MergeWaitsQuietly
	case pr.MergeState != record.MergeStateBlocked && pr.MergeState != record.MergeStateUnknown:
		return MergeWaitsTold
	}
	reviews, checks, nulls, since := pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince
	if !EvidenceStands(pr) {
		reviews, checks, nulls, since = nil, record.HeadChecksUnread, 0, time.Time{}
	}
	switch {
	case checks == record.HeadChecksRunning:
		return MergeWaitsQuietly
	case pr.Mergeability == record.MergeabilityUnknown && nullOutlived(nulls, since, pr.StateReadAt, at):
		return MergeWaitsToldNullMergeable
	case pr.MergeState == record.MergeStateUnknown, pr.Mergeability != record.MergeabilityMergeable,
		checks == record.HeadChecksUnread, reviews == nil:
		return MergeWaitsQuietly
	case *reviews > 0:
		return MergeWaitsToldReviewRequested
	}
	return MergeEndsRound
}

func nullOutlived(nulls int, since, last, at time.Time) bool {
	if nulls < 1 || since.IsZero() {
		return false
	}
	return nulls >= 2 && last.Sub(since) >= NullMergeableFloor || at.Sub(since) >= NullMergeableTellAfter
}

func MergeAnswerIncomplete(answer record.PullRequest) bool {
	switch answer.MergeState {
	case record.MergeStateUnknown:
		return true
	case record.MergeStateBlocked:
		return answer.Mergeability != record.MergeabilityMergeable && answer.Mergeability != record.MergeabilityConflicting ||
			answer.HeadChecks == record.HeadChecksUnread || answer.ReviewsRequested == nil
	}
	return false
}

func SameCount(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func FirstConflictReadWaits(pr record.PullRequest) bool {
	return pr.ConflictRead != nil && pr.ConflictRead.Head == pr.HeadSHA
}

func MergeForwardStands(implementation, place record.TaskPlace) bool {
	return implementation.Started() && place.Started() && place.Rank() >= implementation.Rank()
}

func ConflictDefersForRound(current phase.Phase, hold *record.Hold) bool {
	at := record.StandsAtOf(current, hold)
	return at == phase.Testing || at == phase.Reviewing
}

func MergeStateReadOnce(issue record.Issue) bool {
	return record.StandsIn(issue, phase.Merging)
}

func ConflictNeedsMerge(current phase.Phase, hold *record.Hold, reviewerRuns bool, line []phase.Phase, pr *record.PullRequest, reviewer *record.PhaseRow, rules *record.BaseRules, green []string) record.ConflictWhy {
	switch {
	case record.StandsAtOf(current, hold) == phase.Merging:
		return record.ConflictMergeNext
	case reviewOpen(current, hold, reviewerRuns) && ReviewedConflictingHead(reviewer, pr):
		return technicalReviewNeedsMerge(pr, rules)
	case !conflictDecidedByBaseRules(current, hold, line):
		return ""
	case rules == nil || rules.Unread != "":
		return record.ConflictRulesUnread
	case rules.Strict:
		return record.ConflictRequiresCurrent
	}
	for _, required := range rules.Required {
		if notGreen(green, required) {
			if pr != nil && pr.HeadChecks == record.HeadChecksRunning {
				return ""
			}
			return record.ConflictCheckNotGreen
		}
	}
	return ""
}

func reviewOpen(current phase.Phase, hold *record.Hold, reviewerRuns bool) bool {
	return current == phase.Reviewing || hold == nil && reviewerRuns
}

func conflictDecidedByBaseRules(current phase.Phase, hold *record.Hold, line []phase.Phase) bool {
	return !ConflictDefersForRound(current, hold) && !MergeComesNext(current, hold, line)
}

func ConflictReadsHeadChecks(current phase.Phase, hold *record.Hold, reviewerRuns bool, line []phase.Phase, reviewer *record.PhaseRow, pr record.PullRequest) bool {
	if conflictDecidedByBaseRules(current, hold, line) {
		return true
	}
	pr.ConflictingHead = pr.HeadSHA
	return reviewOpen(current, hold, reviewerRuns) && ReviewedConflictingHead(reviewer, &pr)
}

func RequiredWithNoPass(rules *record.BaseRules, green []string) []string {
	if rules == nil {
		return nil
	}
	var missing []string
	for _, required := range rules.Required {
		if notGreen(green, required) {
			missing = append(missing, required)
		}
	}
	return missing
}

func notGreen(green []string, context string) bool {
	at := sort.SearchStrings(green, context)
	return at == len(green) || green[at] != context
}

func technicalReviewNeedsMerge(pr *record.PullRequest, rules *record.BaseRules) record.ConflictWhy {
	switch {
	case pr.HeadChecks != record.HeadChecksConcluded:
		return ""
	case rules == nil || rules.Unread != "":
		return record.ConflictRulesUnread
	}
	for _, required := range rules.Required {
		if !hasCheckResultAtHead(pr, required) {
			return record.ConflictCheckNotGreen
		}
	}
	return ""
}

func ReviewedConflictingHead(reviewer *record.PhaseRow, pr *record.PullRequest) bool {
	return reviewer != nil && pr != nil && pr.State == record.PullRequestOpen && ConflictRound(*pr) &&
		reviewer.HandoffRecord != "" && reviewer.HandoffCommit == pr.HeadSHA &&
		(reviewer.Decision == nil || reviewer.Decision.State == "")
}

func hasCheckResultAtHead(pr *record.PullRequest, required string) bool {
	for _, run := range pr.CheckRuns {
		if run.Name == required && run.Head == pr.HeadSHA {
			return true
		}
	}
	for _, status := range pr.Statuses {
		if status.Context == required && status.StampedWith(pr.HeadSHA) {
			return true
		}
	}
	return false
}

func MergeComesNext(current phase.Phase, hold *record.Hold, line []phase.Phase) bool {
	switch record.StandsAtOf(current, hold) {
	case phase.Retro, phase.Merging:
		return true
	case phase.Accepting:
		steps := record.LineSteps(line)
		return len(steps) > 0 && steps[len(steps)-1] == phase.Accepting
	}
	return false
}

func GreenContexts(pr record.PullRequest) []string {
	var green []string
	for _, run := range HeadRuns(pr) {
		if run.Conclusion == record.RunSucceeded || run.Conclusion == record.RunSkipped {
			green = append(green, run.Name)
		}
	}
	if Settled(pr) {
		for _, status := range pr.Statuses {
			if status.StampedWith(pr.HeadSHA) && status.State == record.CommitStatusSuccess {
				green = append(green, status.Context)
			}
		}
	}
	sort.Strings(green)
	once := green[:0]
	for _, name := range green {
		if len(once) == 0 || once[len(once)-1] != name {
			once = append(once, name)
		}
	}
	return once
}

func ConflictRound(pr record.PullRequest) bool {
	return pr.ConflictingHead != "" && pr.ConflictingHead == pr.HeadSHA
}

type DesignGateEventKind string

const (
	DesignGateApproved         DesignGateEventKind = "approved"
	DesignGateChangesRequested DesignGateEventKind = "changes_requested"
	DesignGateVersion          DesignGateEventKind = "version"
	DesignGateDigest           DesignGateEventKind = "digest"
)

func ApplyDesignGateEvent(gate record.DesignGate, kind DesignGateEventKind, version int, mark record.EventMark) record.DesignGate {
	registered := gate.LatestVersion
	if version > gate.LatestVersion {
		gate.LatestVersion = version
	}
	if gate.Basis != nil {
		if version < registered || kind == DesignGateVersion && version == registered {
			return gate
		}
		gate = record.EndPendingBasis(record.CloseBasis(gate))
	}
	switch kind {
	case DesignGateApproved:
		if gate.ApprovedVersion != nil && *gate.ApprovedVersion == version && gate.ApprovedMark.Same(mark) {
			mark = mark.Merged(gate.ApprovedMark)
		}
		approved := version
		gate.ApprovedVersion, gate.ApprovedMark = &approved, mark
		gate = clearChangesTold(gate)
	case DesignGateChangesRequested:
		gate.ApprovedVersion, gate.ApprovedMark = nil, record.EventMark{}
	}
	return gate
}

func clearChangesTold(gate record.DesignGate) record.DesignGate {
	gate.ToldChangesVersion, gate.ToldChangesReason, gate.ToldChangesMark = nil, "", record.EventMark{}
	return gate
}

func LatestReview(gate record.DesignGate) (record.EventMark, int, bool) {
	if approval := gate.ApprovedByPerson(); approval != nil {
		return approval.Mark, approval.Version, true
	}
	if gate.ToldChangesVersion != nil {
		return gate.ToldChangesMark, *gate.ToldChangesVersion, true
	}
	return record.EventMark{}, 0, false
}

func StaleReview(gate record.DesignGate, version int, mark record.EventMark) bool {
	recorded, reviewed, ok := LatestReview(gate)
	return ok && reviewed == version && !mark.Same(recorded) && !mark.After(recorded)
}

func KeptOlderApproval(stored, read *record.PersonApproval, changes *record.EventMark, version int) *record.PersonApproval {
	if stored != nil && (stored.Version >= version || changes != nil && changes.After(stored.Mark)) {
		stored = nil
	}
	if read != nil && read.Version >= version {
		read = nil
	}
	switch {
	case stored == nil && read == nil:
		return nil
	case stored == nil, read != nil && read.Version > stored.Version:
		kept := *read
		return &kept
	case read == nil, stored.Version > read.Version:
		kept := *stored
		return &kept
	case stored.Mark.Same(read.Mark):
		return &record.PersonApproval{Version: stored.Version, Mark: stored.Mark.Merged(read.Mark)}
	case read.Mark.After(stored.Mark):
		kept := *read
		return &kept
	}
	kept := *stored
	return &kept
}

func ReviewAfter(gate record.DesignGate, version int, since record.EventMark) bool {
	recorded, reviewed, ok := LatestReview(gate)
	return ok && reviewed == version && recorded.After(since)
}

func DesignGateChangesTold(gate record.DesignGate, version int, reason string, mark record.EventMark) bool {
	return gate.ToldChangesVersion != nil && *gate.ToldChangesVersion == version && gate.ToldChangesReason == reason &&
		gate.ToldChangesMark.Same(mark)
}

func RecordChangesTold(gate record.DesignGate, version int, reason string, mark record.EventMark) record.DesignGate {
	if DesignGateChangesTold(gate, version, reason, mark) {
		gate.ToldChangesMark = gate.ToldChangesMark.Merged(mark)
		return gate
	}
	told := version
	gate.ToldChangesVersion, gate.ToldChangesReason, gate.ToldChangesMark = &told, reason, mark
	return gate
}

func ReviewSuperseded(gate record.DesignGate, version int, mark record.EventMark) bool {
	approval := gate.ApprovedByPerson()
	if approval == nil {
		return false
	}
	return approval.Version > version || approval.Version == version && !mark.After(approval.Mark)
}

func DesignGateOpen(gate record.DesignGate) bool {
	return record.GateOpen(gate)
}

func TreeSteps(configured []record.DesignStep, gates map[record.DesignStep]record.DesignGate) []record.DesignStep {
	return record.TreeSteps(configured, gates)
}

func DesignGatesOpen(configured []record.DesignStep, gates map[record.DesignStep]record.DesignGate) bool {
	return record.TreeGate{Steps: configured, Rows: gates}.Open()
}

func FirstClosedStep(configured []record.DesignStep, gates map[record.DesignStep]record.DesignGate) (record.DesignStep, record.DesignGate, bool) {
	for _, step := range (record.TreeGate{Steps: configured, Rows: gates}).Required() {
		if gate, ok := gates[step]; !ok || !DesignGateOpen(gate) {
			return step, gate, true
		}
	}
	return "", record.DesignGate{}, false
}

func StandingGate(configured []record.DesignStep, gates map[record.DesignStep]record.DesignGate) (record.DesignGate, bool) {
	return standingGateBy(configured, gates, DesignGateOpen)
}

func StandingGateTold(configured []record.DesignStep, gates map[record.DesignStep]record.DesignGate) (record.DesignGate, bool) {
	return standingGateBy(configured, gates, record.ToldStanding)
}

func standingGateBy(configured []record.DesignStep, gates map[record.DesignStep]record.DesignGate, open func(record.DesignGate) bool) (record.DesignGate, bool) {
	if len(configured) == 0 {
		return record.DesignGate{}, false
	}
	for _, step := range (record.TreeGate{Steps: configured, Rows: gates}).Required() {
		if gate, ok := gates[step]; ok && !open(gate) {
			return gate, true
		}
	}
	return record.DesignGate{}, false
}
