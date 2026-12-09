package windowjudge

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The historical merge list (dispatch://INFRA-6540/comment/29b34500-c919-4ffe-8b2f-0d11a2d30a5f,
// "Merge list"): the merges M after which a pull request H, ready before M entered the queue and
// above M by the spec's delivery rank, could no longer land on the base. The replay lists them in
// its own loop, at each entry step (Step): it filters the pairs from the facts of that moment alone,
// by the rule judge's own readiness (readinessOf) and the spec's rank (oneRank, R1 and R19), and then
// asks Git two directional questions of each pair left, a second family beside the entry-base
// questions the snapshots plan. A pair whose facts or answers are not read stays unjudged under its
// reason; it is never excluded and never listed, and the list is complete only where no pair is.
//
// Beside the decision's filter, a pair whose head the record shows merged at or before M's merge is
// excluded: that head had landed, so no later merge kept it from landing, and its own merge commit
// would otherwise stand as M's parent with its change in it.
//
// On a recorded window the rule judge reads no pull request's state at its head and no stack, so it
// reads no pull request outside the queue ready and no rank strictly above another's (aloneOf,
// inheritBound): every pair of a recorded window is excluded or unjudged, and such a list is never
// complete with a pair left open.

// The reasons a merge list excludes a pair: each names a kind of fact, never a pull request.
const (
	listHeadMerged = "the head had merged at or before the merge"
	listNotReady   = "the rule judge reads the head not ready"
	listNotAbove   = "the rule judge reads the merge not below the head by the spec's rank"
)

// The reasons a merge list leaves a pair unjudged, beside the rule judge's own reasons for a
// readiness or a rank it leaves open: each names a kind of missing fact, never a pull request.
const (
	listNoMergeTime  = "the time of the merge is not recorded"
	listBeforeReplay = "the merge entered the queue before the replay's first moment"
	listMovedEntry   = "the run read the merge's queue entry at a moment other than its recorded entry"
	listNoSquash     = "the squash commit of the merge is not recorded"
	listNoParent     = "the parent of the squash commit is not recorded"
	listNoHead       = "the pull request's head is not read"
	listCovered      = "a recorded Git gap covers the question"
	listNoAnswer     = "no Git answer"
	listErrorAnswer  = "the Git answer is an error"
)

// listedBound is sim.MaxListedMerges, which a test lowers.
var listedBound = sim.MaxListedMerges

// listingBook is one observed repository's merge list (sim.ListingReport): the pairs it read by
// what became of them, the excluded ones and the unjudged ones by reason, the merges it listed, and
// its own family of Git questions, asked at each pair (asked) and distinct by key (questions, capped
// as the entry-base set is), overlap counting the distinct ones the entry-base family lists too.
// bases is the place of each base in the recorded file's Listing, and kept how many questions it
// holds.
type listingBook struct {
	considered int
	excluded   int
	excludedBy map[string]int
	qualified  int
	answered   int
	clean      int
	unjudged   map[string]int
	merges     []sim.ListedMerge
	asked      int
	questions  map[[16]byte]struct{}
	capped     bool
	overlap    int
	bases      map[string]int
	kept       int
}

// listedPair is a qualified pair of a merge list, read once its questions are answered: the entry
// of the merge M, the head H, the question of H's head, and M's recorded merge, squash commit and
// that commit's parent.
type listedPair struct {
	entry          sim.QueueEntry
	h              int
	q              bridge.Question
	merged         time.Time
	squash, parent string
}

// list reads the merge list at one entry step of a repository: input is the step's moment as the
// rule judge judged it (judgeRules), record the repository's record, waiting the pull requests that
// ask to enter its queue there, and at the step's moment. Each waiting pull request M whose
// recorded stay ended in a merge makes a pair with each other pull request H of the snapshot. In
// this order, the pair is:
//
//   - excluded where the record shows H merged at or before M's merge (listHeadMerged), and
//     unjudged where H merged and M's merge time is not recorded;
//   - unjudged, every pair of M, where the step is not M's recorded entry: the record's stay began
//     before the replay's first moment, which the run reads as standing at its first moment, or the
//     run moved M's work, so the snapshot is not the moment M entered the queue;
//   - excluded where the rule judge reads H not ready (readinessOf), or H not strictly above M by
//     effective delivery rank under the spec's rank (rankedAbove, oneRank); unjudged, with the rule
//     judge's own reason, where either is left open, a tie that only a creation time would order
//     among them (gapCreation);
//   - qualified otherwise. Its two questions, whether H's head lands on the parent P of M's squash
//     commit S on M's base branch (parentOf) and whether it lands on S itself, are each a
//     Question{Head: H's head, Protected: H's head} with nothing below. The worker answers
//     change_conflicts_base exactly where that head cannot land on the base, which it decides
//     before it reads the protected head (conflicts/gitrepo.go judgeBatch, method.go land and
//     judge), so a clean or conflict answer is a head that lands. A pair whose S, P or head is not
//     recorded, or whose answer is covered by a recorded Git gap, missing or an error, stays
//     unjudged. A pair answered clean at P and change_conflicts_base at S is listed, whole, with
//     the window's verdict of M at its entry.
//
// No pair asks Git anything until every pair of the step is read: the step's questions are then
// asked of the repository's source of Git answers once for each base, through the memo the
// entry-base questions read (gitReader.ask), which answers a question asked before. A run lists at
// most listedBound merges: one more sets r.err, which refuses the run rather than drop it.
func (r *Rule) list(input RuleInput, record *window.Repository, waiting []sim.QueueEntry, at time.Time) {
	repo := input.Snapshot.Repo
	book := r.books[repo]
	if book == nil {
		return
	}
	l := &book.listing
	var s *scene
	var pairs []listedPair
	var bases []string
	byBase := map[string][]bridge.Question{}
	queued := map[bridge.ConflictKey]bool{}
	for _, entry := range waiting {
		if !entry.RecordedMerged {
			continue
		}
		if s == nil {
			s = newScene(input)
		}
		m := entry.PullRequest
		pull := recordedPull(record, m)
		squash, merged := squashOf(pull), mergedAt(pull)
		parent := ""
		if squash != "" {
			parent = parentOf(record, record.BranchOf(pull), squash, m)
		}
		moment := ""
		switch {
		case !entry.RecordedEntered.IsZero() && entry.RecordedEntered.Before(r.from):
			moment = listBeforeReplay
		case !at.Equal(entry.RecordedEntered):
			moment = listMovedEntry
		}
		for _, h := range s.numbers {
			if h == m {
				continue
			}
			l.considered++
			if headMerged := mergedAt(recordedPull(record, h)); !headMerged.IsZero() {
				if merged.IsZero() {
					l.unjudge(listNoMergeTime)
					continue
				}
				if !headMerged.After(merged) {
					l.exclude(listHeadMerged)
					continue
				}
			}
			if moment != "" {
				l.unjudge(moment)
				continue
			}
			ready := s.readyOf(h)
			above, aboveGap := s.rankedAbove(oneRank, h, m)
			switch {
			case ready.ready == no:
				l.exclude(listNotReady)
				continue
			case above == no:
				l.exclude(listNotAbove)
				continue
			case ready.ready == maybe:
				l.unjudge(ready.why)
				continue
			case above == maybe:
				l.unjudge(aboveGap)
				continue
			}
			l.qualified++
			head := s.pulls[h].Head
			switch {
			case squash == "":
				l.unjudge(listNoSquash)
				continue
			case parent == "":
				l.unjudge(listNoParent)
				continue
			case head == "":
				l.unjudge(listNoHead)
				continue
			}
			q := bridge.Question{Head: head, Protected: head}
			for _, base := range []string{parent, squash} {
				if err := book.countListing(base, q); err != nil {
					r.err = err
					return
				}
				if key := bridge.ConflictKeyOf(base, q); !queued[key] {
					if _, held := byBase[base]; !held {
						bases = append(bases, base)
					}
					queued[key] = true
					byBase[base] = append(byBase[base], q)
				}
			}
			pairs = append(pairs, listedPair{entry: entry, h: h, q: q, merged: merged, squash: squash, parent: parent})
		}
	}
	if len(pairs) == 0 {
		return
	}
	unknown := r.gaps[repo].answers(input.Snapshot.PullRequests)
	reader := r.readers[repo]
	if reader != nil {
		for _, base := range bases {
			if err := reader.ask(base, byBase[base], unknown); err != nil {
				r.err = fmt.Errorf("listing conflicts of %s at %s: %w", repo, base, err)
				return
			}
		}
	}
	for _, p := range pairs {
		before, beforeGap := listingVerdict(reader, unknown, p.parent, p.q)
		after, afterGap := listingVerdict(reader, unknown, p.squash, p.q)
		if gap := firstGap(beforeGap, afterGap); gap != "" {
			l.unjudge(gap)
			continue
		}
		l.answered++
		if before == bridge.VerdictChangeConflictsBase {
			continue
		}
		l.clean++
		if after != bridge.VerdictChangeConflictsBase {
			continue
		}
		if r.listedMerges() >= listedBound {
			r.err = fmt.Errorf("listed merges reached their bound of %d at %s %s: a run lists no more and drops none",
				listedBound, repo, at.UTC().Format(time.RFC3339Nano))
			return
		}
		l.merges = append(l.merges, s.listedMerge(input.Evaluation, p.entry, p.h, at, p.merged, p.squash, p.parent))
	}
}

// listedMerge is the listed merge of M, the waiting entry, by squash on parent, which H, at its
// head, no longer lands on: with the ranks each counts at by its issue, and the window's verdict of
// M at its entry, evaluation, at at.
func (s *scene) listedMerge(evaluation bridge.Evaluation, entry sim.QueueEntry, h int, at, merged time.Time, squash, parent string) sim.ListedMerge {
	m := entry.PullRequest
	mergeRanks, _ := s.issueRanks(oneRank, m)
	headRanks, _ := s.issueRanks(oneRank, h)
	listed := sim.ListedMerge{
		Repo: s.in.Snapshot.Repo, Merge: m, MergeIssue: entry.Issue,
		Entered: momentText(at), RecordedEntered: momentText(entry.RecordedEntered), Merged: momentText(merged),
		Squash: squash, Parent: parent, Head: h, HeadSHA: s.pulls[h].Head,
		MergeRanks: listedRanks(mergeRanks), HeadRanks: listedRanks(headRanks),
		Verdict: noVerdict, Line: "the entering pull request is in no verdict of the snapshot", Holders: []int{},
	}
	for _, head := range evaluation.Heads {
		for _, v := range head.PullRequests {
			if v.Number == m && v.Kind != bridge.MergeGroup {
				listed.Verdict, listed.Line, listed.Holders = bridge.Name(v.Kind), v.Line, holderNumbers(v)
				listed.NamesHead = namesHolder(v, h)
				return listed
			}
		}
	}
	return listed
}

// listingVerdict is the verdict the repository's source of Git answers gives q at base, as the
// memo the entry-base questions read holds it once the step's questions were asked (list), or the
// reason none is read: a recorded Git gap that covers it, no source or no answer, or an error
// answer.
func listingVerdict(reader *gitReader, unknown unknownAnswers, base string, q bridge.Question) (bridge.Verdict, string) {
	switch {
	case unknown.conflict(q):
		return "", listCovered
	case reader == nil:
		return "", listNoAnswer
	}
	answer, held := reader.conflicts[bridge.ConflictKeyOf(base, q)]
	switch {
	case !held:
		return "", listNoAnswer
	case answer.Verdict == bridge.VerdictError:
		return "", listErrorAnswer
	}
	return answer.Verdict, ""
}

// listedMerges is how many merges the run has listed, over every repository.
func (r *Rule) listedMerges() int {
	listed := 0
	for _, book := range r.books {
		listed += len(book.listing.merges)
	}
	return listed
}

// recordedPull is pull request n of record, nil where record holds none.
func recordedPull(record *window.Repository, n int) *window.PullRequest {
	if record == nil {
		return nil
	}
	for i := range record.PullRequests {
		if record.PullRequests[i].Number == n {
			return &record.PullRequests[i]
		}
	}
	return nil
}

// squashOf is the squash commit of pull's recorded merge: its merge commit where the record shows
// it merged, else the merge commit of its last stay that ended in a merge; "" where the record
// names none.
func squashOf(pull *window.PullRequest) string {
	if pull == nil {
		return ""
	}
	if !pull.Merged.IsZero() && pull.MergeCommit != "" {
		return pull.MergeCommit
	}
	for i := len(pull.QueueStays) - 1; i >= 0; i-- {
		if stay := pull.QueueStays[i]; stay.Merged && stay.MergeCommit != "" {
			return stay.MergeCommit
		}
	}
	return ""
}

// mergedAt is when the record shows pull merged: its merge time, else the exit of its last stay
// that ended in a merge; the zero time where it shows no merge, or none with a time.
func mergedAt(pull *window.PullRequest) time.Time {
	if pull == nil {
		return time.Time{}
	}
	if !pull.Merged.IsZero() {
		return pull.Merged
	}
	for i := len(pull.QueueStays) - 1; i >= 0; i-- {
		if stay := pull.QueueStays[i]; stay.Merged {
			return stay.Exited
		}
	}
	return time.Time{}
}

// parentOf is the parent of squash, the merge of pull request m, on branch: the commit before it
// among the record's base commits of branch, in their order, a commit that names no branch being
// one of every branch (window.BaseCommit.OnBranch). It is "" where those commits do not hold
// squash or hold none before it, where squash or the commit before it has no merge time (the
// untimed tail of commits git read and GitHub did not, whose order is not the order of the
// merges), and where the record names squash the merge of another pull request (a queue that
// rebases, whose commits are not one squash each).
func parentOf(record *window.Repository, branch, squash string, m int) string {
	if record == nil {
		return ""
	}
	var previous *window.BaseCommit
	for i := range record.BaseCommits {
		commit := &record.BaseCommits[i]
		if !commit.OnBranch(branch) {
			continue
		}
		if commit.SHA == squash {
			if previous == nil || commit.At.IsZero() || previous.At.IsZero() || commit.PR != 0 && commit.PR != m {
				return ""
			}
			return previous.SHA
		}
		previous = commit
	}
	return ""
}

// listedRanks is ranks as a listed merge reports them.
func listedRanks(ranks []ownRank) []sim.ListedRank {
	out := make([]sim.ListedRank, len(ranks))
	for i, rank := range ranks {
		out[i] = sim.ListedRank{Issue: rank.issue, Project: rank.project, Board: rank.board}
		if rank.priority != nil {
			out[i].Priority = "P" + strconv.Itoa(*rank.priority)
		}
	}
	return out
}

// momentText is at in RFC3339Nano, "" for the zero time.
func momentText(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// exclude counts one pair excluded for reason.
func (l *listingBook) exclude(reason string) {
	if l.excludedBy == nil {
		l.excludedBy = map[string]int{}
	}
	l.excluded++
	l.excludedBy[reason]++
}

// unjudge counts one pair left unjudged for reason.
func (l *listingBook) unjudge(reason string) {
	if l.unjudged == nil {
		l.unjudged = map[string]int{}
	}
	l.unjudged[reason]++
}

// countListing counts one listing question at base: asked at each pair, and distinct by its key
// (keyOf) apart from the entry-base questions, an overlap where that family lists it too. A
// recorded repository keeps each the first time it is listed, in its file's Listing, and fails past
// recordBound or fileBound or once the distinct set stops growing, since its file would then lose
// questions.
func (b *questionBook) countListing(base string, q bridge.Question) error {
	l := &b.listing
	l.asked++
	if l.questions == nil {
		l.questions = make(map[[16]byte]struct{})
	}
	key := b.keyOf(base, q.Below, q.Head, q.Protected)
	if insert(l.questions, &l.capped, key) {
		if _, listed := b.conflicts[key]; listed {
			l.overlap++
		}
		if b.file != nil {
			if err := b.keepListing(base, q); err != nil {
				return err
			}
		}
	}
	if b.file != nil && l.capped {
		return fmt.Errorf("the distinct listing questions of %s passed the %d keys a count holds, so its questions file would lose some",
			b.file.Repo, distinctBound)
	}
	return nil
}

// keepListing adds q, listed at base for the first time, to the recorded file's Listing.
func (b *questionBook) keepListing(base string, q bridge.Question) error {
	l := &b.listing
	if l.kept >= recordBound {
		return b.pastRecordBound("listing")
	}
	if err := b.fileFull(); err != nil {
		return err
	}
	if l.bases == nil {
		l.bases = make(map[string]int)
	}
	at, held := l.bases[base]
	if !held {
		at = len(b.file.Listing)
		l.bases[base] = at
		b.file.Listing = append(b.file.Listing, bridge.BaseQuestions{Base: base})
	}
	b.file.Listing[at].Questions = append(b.file.Listing[at].Questions, q)
	l.kept++
	return nil
}

// report is the book's merge list as a run reports it: each slice its own copy, the excluded and the
// unjudged pairs by reason in the order of their reasons, complete only where no pair is unjudged,
// and the overlap a lower bound where either family's distinct set stopped growing (entryCapped for
// the entry-base family's).
func (l *listingBook) report(entryCapped bool) sim.ListingReport {
	out := sim.ListingReport{
		Considered: l.considered, Excluded: l.excluded, ExcludedBy: reasonCounts(l.excludedBy), Qualified: l.qualified,
		Unjudged: reasonCounts(l.unjudged), Answered: l.answered, Clean: l.clean, Listed: len(l.merges), Complete: len(l.unjudged) == 0,
		Asked: l.asked, Distinct: len(l.questions), DistinctCapped: l.capped, Overlap: l.overlap, OverlapCapped: entryCapped || l.capped,
		Merges: make([]sim.ListedMerge, len(l.merges)), Bound: listedBound,
	}
	for i, merge := range l.merges {
		merge.MergeRanks, merge.HeadRanks, merge.Holders = slices.Clone(merge.MergeRanks), slices.Clone(merge.HeadRanks), slices.Clone(merge.Holders)
		out.Merges[i] = merge
	}
	return out
}

// reasonCounts is counts by reason, in the order of their reasons, empty and never nil for none.
func reasonCounts(counts map[string]int) []sim.ListingGap {
	out := make([]sim.ListingGap, 0, len(counts))
	for _, reason := range slices.Sorted(maps.Keys(counts)) {
		out = append(out, sim.ListingGap{Reason: reason, Count: counts[reason]})
	}
	return out
}
