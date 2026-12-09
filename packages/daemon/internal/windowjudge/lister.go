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
// On a recorded window the rule judge reads no pull request's state at its head and no stack, so it
// reads no pull request outside the queue ready and no rank strictly above another's (aloneOf,
// inheritBound): every pair of a recorded window is excluded or unjudged, and such a list is never
// complete with a pair left open.

// The reasons a merge list leaves a qualified pair unjudged, beside the rule judge's own reasons for
// a readiness or a rank it leaves open: each names a kind of missing fact, never a pull request.
const (
	listNoSquash    = "the squash commit of the merge is not recorded"
	listNoParent    = "the parent of the squash commit is not recorded"
	listNoHead      = "the pull request's head is not read"
	listCovered     = "a recorded Git gap covers the question"
	listNoAnswer    = "no Git answer"
	listErrorAnswer = "the Git answer is an error"
)

// listedBound is sim.MaxListedMerges, which a test lowers.
var listedBound = sim.MaxListedMerges

// listingBook is one observed repository's merge list (sim.ListingReport): the pairs it read by
// what became of them, the unjudged ones by reason, the merges it listed, and its own family of Git
// questions, asked at each pair (asked) and distinct by key (questions, capped as the entry-base set
// is), overlap counting the distinct ones the entry-base family lists too. bases is the place of
// each base in the recorded file's Listing, and kept how many questions it holds.
type listingBook struct {
	considered int
	excluded   int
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

// list reads the merge list at one entry step of a repository: input is the step's moment as the
// rule judge judged it (judgeRules), record the repository's record, waiting the pull requests that
// ask to enter its queue there, and at the step's moment. Each waiting pull request M whose
// recorded stay ended in a merge makes a pair with each other pull request H of the snapshot:
//
//   - excluded where the rule judge reads H not ready (readinessOf) or H not strictly above M by
//     effective delivery rank under the spec's rank (rankedAbove, oneRank), which asks Git nothing;
//   - unjudged, with the rule judge's own reason, where either is left open, a tie that only a
//     creation time would order among them (gapCreation);
//   - qualified otherwise. Its two questions, whether H's head lands on the parent P of M's squash
//     commit S on M's base branch and whether it lands on S itself, are asked of the repository's
//     source of Git answers through the memo the entry-base questions read (gitReader.ask), each a
//     Question{Head: H's head, Protected: H's head} with nothing below. The worker answers
//     change_conflicts_base exactly where that head cannot land on the base, which it decides
//     before it reads the protected head (conflicts/gitrepo.go judgeBatch, method.go land and
//     judge), so a clean or conflict answer is a head that lands. A pair whose S, P or head is not
//     recorded, or whose answer is covered by a recorded Git gap, missing or an error, stays
//     unjudged. A pair answered clean at P and change_conflicts_base at S is listed, whole, with
//     the window's verdict of M at its entry.
//
// A run lists at most listedBound merges: one more sets r.err, which refuses the run rather than
// drop it.
func (r *Rule) list(input RuleInput, record *window.Repository, waiting []sim.QueueEntry, at time.Time) {
	repo := input.Snapshot.Repo
	book := r.books[repo]
	if book == nil {
		return
	}
	var s *scene
	var unknown unknownAnswers
	reader := r.readers[repo]
	for _, entry := range waiting {
		if !entry.RecordedMerged {
			continue
		}
		if s == nil {
			s = newScene(input)
			unknown = r.gaps[repo].answers(input.Snapshot.PullRequests)
		}
		m := entry.PullRequest
		pull := recordedPull(record, m)
		squash, merged := squashOf(pull)
		parent := ""
		if squash != "" {
			parent = parentOf(record, record.BranchOf(pull), squash)
		}
		l := &book.listing
		for _, h := range s.numbers {
			if h == m {
				continue
			}
			l.considered++
			ready := s.readyOf(h)
			above, aboveGap := s.rankedAbove(oneRank, h, m)
			switch {
			case ready.ready == no || above == no:
				l.excluded++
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
			verdicts := [2]bridge.Verdict{}
			gap := ""
			for i, base := range []string{parent, squash} {
				if err := book.countListing(base, q); err != nil {
					r.err = err
					return
				}
				verdict, why, err := listingAnswer(reader, unknown, base, q)
				if err != nil {
					r.err = fmt.Errorf("listing conflicts of %s at %s: %w", repo, base, err)
					return
				}
				verdicts[i], gap = verdict, firstGap(gap, why)
			}
			if gap != "" {
				l.unjudge(gap)
				continue
			}
			l.answered++
			if verdicts[0] == bridge.VerdictChangeConflictsBase {
				continue
			}
			l.clean++
			if verdicts[1] != bridge.VerdictChangeConflictsBase {
				continue
			}
			if r.listedMerges() >= listedBound {
				r.err = fmt.Errorf("listed merges reached their bound of %d at %s %s: a run lists no more and drops none",
					listedBound, repo, at.UTC().Format(time.RFC3339Nano))
				return
			}
			l.merges = append(l.merges, s.listedMerge(input.Evaluation, entry, h, at, merged, squash, parent))
		}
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

// listingAnswer is the verdict the repository's source of Git answers gives q at base, looked up
// through the memo the entry-base questions read (gitReader.ask), or the reason none is read: a
// recorded Git gap that covers it, no source or no answer, or an error answer.
func listingAnswer(reader *gitReader, unknown unknownAnswers, base string, q bridge.Question) (bridge.Verdict, string, error) {
	switch {
	case unknown.conflict(q):
		return "", listCovered, nil
	case reader == nil:
		return "", listNoAnswer, nil
	}
	if err := reader.ask(base, []bridge.Question{q}, unknown); err != nil {
		return "", "", err
	}
	answer, held := reader.conflicts[bridge.ConflictKeyOf(base, q)]
	switch {
	case !held:
		return "", listNoAnswer, nil
	case answer.Verdict == bridge.VerdictError:
		return "", listErrorAnswer, nil
	}
	return answer.Verdict, "", nil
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

// squashOf is the squash commit of pull's recorded merge and when it merged: its merge commit where
// the record shows it merged, else the merge commit of its last stay that ended in a merge, with
// that stay's exit. The commit is "" where the record names none.
func squashOf(pull *window.PullRequest) (string, time.Time) {
	if pull == nil {
		return "", time.Time{}
	}
	if !pull.Merged.IsZero() && pull.MergeCommit != "" {
		return pull.MergeCommit, pull.Merged
	}
	for i := len(pull.QueueStays) - 1; i >= 0; i-- {
		if stay := pull.QueueStays[i]; stay.Merged && stay.MergeCommit != "" {
			return stay.MergeCommit, stay.Exited
		}
	}
	return "", pull.Merged
}

// parentOf is the parent of squash on branch: the commit before it among the record's base commits
// of branch, in their order, a commit that names no branch being one of every branch
// (window.BaseCommit.OnBranch). It is "" where those commits do not hold squash, or hold none
// before it.
func parentOf(record *window.Repository, branch, squash string) string {
	if record == nil {
		return ""
	}
	previous := ""
	for i := range record.BaseCommits {
		commit := &record.BaseCommits[i]
		if !commit.OnBranch(branch) {
			continue
		}
		if commit.SHA == squash {
			return previous
		}
		previous = commit.SHA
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
// recordBound or once the distinct set stops growing, since its file would then lose questions.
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

// report is the book's merge list as a run reports it: each slice its own copy, the unjudged pairs
// by reason in the order of their reasons, and complete only where no pair is unjudged.
func (l *listingBook) report() sim.ListingReport {
	out := sim.ListingReport{
		Considered: l.considered, Excluded: l.excluded, Qualified: l.qualified, Unjudged: make([]sim.ListingGap, 0, len(l.unjudged)),
		Answered: l.answered, Clean: l.clean, Listed: len(l.merges), Complete: len(l.unjudged) == 0,
		Asked: l.asked, Distinct: len(l.questions), DistinctCapped: l.capped, Overlap: l.overlap,
		Merges: make([]sim.ListedMerge, len(l.merges)), Bound: listedBound,
	}
	for _, reason := range slices.Sorted(maps.Keys(l.unjudged)) {
		out.Unjudged = append(out.Unjudged, sim.ListingGap{Reason: reason, Count: l.unjudged[reason]})
	}
	for i, merge := range l.merges {
		merge.MergeRanks, merge.HeadRanks, merge.Holders = slices.Clone(merge.MergeRanks), slices.Clone(merge.HeadRanks), slices.Clone(merge.Holders)
		out.Merges[i] = merge
	}
	return out
}
