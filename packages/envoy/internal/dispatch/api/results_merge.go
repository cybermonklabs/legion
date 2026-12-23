package api

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_merge.go holds what one results read knows of the merge of an issue's work: the merge on
// each branch a check compared with a branch is compared with (mergeOn), whether a result's commit
// holds it (holds), and whether a set of merged pull request rows can be ordered by when each
// merged (fillMergeTimes), each over a memo of the read. The store and GitHub reads behind them
// are delivery's (delivery/merges.go, delivery.Attributor.RefreshPullRequestHead); the bases
// they make are results_comparison.go's (branchBases, branchesIn) and results_linked.go's
// (linkedBranchBases).

// mergeLandings bounds the depth of a proof through successive landing pull requests.
const mergeLandings = 8

// mergeState is what a branch basis of a check compared with a branch asks of a result's commit.
type mergeState int

const (
	// mergeNotAsked is the default branch of a `default_branch` check of an issue Dispatch holds
	// no merged pull request of anywhere: every commit of it counts.
	mergeNotAsked mergeState = iota
	// mergeHeld is a branch whose merge of the work Dispatch holds (mergeAnswer.commit): a commit
	// of it counts where its history holds that merge (holds).
	mergeHeld
	// mergeAbsent is a branch no commit of which can count: the work has not reached it, or the
	// branch is of a repository Dispatch holds no merge of the work in while it holds one in
	// another. The walk asks GitHub nothing about it.
	mergeAbsent
	// mergeUnknown is a branch whose merge Dispatch cannot learn or order now: a result at a commit
	// the branch carries is not known, for read_failed, and never another commit.
	mergeUnknown
)

// mergeAnswer is the merge of the work on one branch (mergeOn): its state, and the merge commit
// where the state is mergeHeld.
type mergeAnswer struct {
	state  mergeState
	commit string
}

// mergeTimeFills is one results read's memo of the merged pull request rows it refreshed from
// GitHub (refreshMerge), by the row's repository, lowercased, and number: listCheckResults makes it
// before deriveCIResults, and the comparisonReader holds the same one (comparisonReader.fills), so
// the read refreshes no row twice, whichever reader asked first. messages is the read's memo of
// its commit-message reads (comparisonReader.messages), which a refresh pages a pull request's
// commits through, so a refresh and a discovery of one read that name one pull request page its
// commits once.
type mergeTimeFills struct {
	refreshed map[mergeRow]refreshedMerge
	readOnly  bool
	answers   *delivery.HeadAnswers
	messages  *delivery.CommitMessageReads
	// generation changes after each once-per-row refresh, which may also change attribution.
	generation uint64
}

// mergeRow is one pull request row's key in mergeTimeFills.
type mergeRow struct {
	repo   string
	number int
}

// refreshedMerge is a row as the store held it after a refresh: found is false where it holds no
// merged row of it, a failed read of it included.
type refreshedMerge struct {
	pull  delivery.MergedPullRequest
	found bool
}

// fillMergeTimes reports whether rows, the merged pull request rows one read orders by when each
// merged, can be ordered (ordered), and gives each row the time of its merge the read learned. A
// set of fewer than two rows needs no order. A row with no time of merge is refreshed once
// (refreshMerge) where the rule that last judged it is below this build's
// (delivery.AttributionRuleVersion), since the reconcile will still offer it; a row the current rule
// already offered and GitHub did not answer (delivery.MarkPullRequestHeadChecked) is not asked
// again. A set holding a row that still has no time after that cannot be ordered, since the row
// ordered last may have merged last, so no read names an older merge as the newest: the fill
// stops there and refreshes no row after it.
func (s *server) fillMergeTimes(ctx context.Context, fills *mergeTimeFills, rows []delivery.MergeTime) (ordered bool) {
	if len(rows) < 2 {
		return true
	}
	for index := range rows {
		row := &rows[index]
		if row.MergedAt == nil {
			if _, refreshed := fills.refreshed[mergeRowOf(row.Repo, row.Number)]; refreshed || row.AttributionRule < delivery.AttributionRuleVersion {
				row.MergedAt = s.refreshMerge(ctx, fills, row.Repo, row.Number).pull.MergedAt
			}
		}
		if row.MergedAt == nil {
			return false
		}
	}
	return true
}

// mergeRowOf is the key of pull request number of repo in mergeTimeFills.
func mergeRowOf(repo string, number int) mergeRow {
	return mergeRow{repo: strings.ToLower(repo), number: number}
}

// refreshMerge is pull request number of repo as the store holds it after one refresh from GitHub
// in this read (delivery.Attributor.RefreshPullRequestHead), read back by its number
// (delivery.MergedPullRequestOf) under the name the refresh writes it under, since the refresh
// answers only whether it failed. A second ask in the same read answers from fills and asks GitHub
// nothing. A refresh that failed leaves the row as it was, and a read that failed answers no row.
func (s *server) refreshMerge(ctx context.Context, fills *mergeTimeFills, repo string, number int) refreshedMerge {
	key := mergeRowOf(repo, number)
	if learned, refreshed := fills.refreshed[key]; refreshed {
		return learned
	}
	var refreshErr error
	if fills.readOnly {
		pulls, err := s.deps.Attributor.ReadPullRequestHead(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), fills.messages, repo, number, s.resultsNow(), *fills.answers)
		fills.answers.Add(pulls)
		refreshErr = err
	} else {
		refreshErr = s.deps.Attributor.RefreshPullRequestHead(ctx, s.deps.Store.Pool, s.deps.resultsGitHub(), s.deps.Events, fills.messages, repo, number, s.resultsNow())
	}
	if refreshErr != nil {
		slog.Warn("dispatch: refresh a merged pull request a results read orders", "repo", repo, "number", number, "error", refreshErr)
	}
	var learned refreshedMerge
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.deps.Store.Pool, repo, number, *fills.answers)
	if err != nil {
		slog.Warn("dispatch: read a refreshed merged pull request", "repo", repo, "number", number, "error", err)
	} else {
		learned = refreshedMerge{pull: pull, found: found}
	}
	if fills.refreshed == nil {
		fills.refreshed = map[mergeRow]refreshedMerge{}
	}
	fills.refreshed[key] = learned
	fills.generation++
	return learned
}

// newerMerge orders merged pull requests newest merge first, as delivery lists them: the later
// time of merge first, a row holding no time after every row that holds one, and the higher number
// first between two of one time or of none. Rows of one time and one number keep delivery's
// order (delivery.NewestMergeFirst) through inMergeOrder's stable sort.
func newerMerge(a, b delivery.MergeTime) int {
	switch {
	case a.MergedAt != nil && b.MergedAt != nil && !a.MergedAt.Equal(*b.MergedAt):
		return b.MergedAt.Compare(*a.MergedAt)
	case a.MergedAt != nil && b.MergedAt == nil:
		return -1
	case a.MergedAt == nil && b.MergedAt != nil:
		return 1
	}
	return b.Number - a.Number
}

// inMergeOrder gives pulls the times of merge the read can learn (fillMergeTimes) and orders them
// newest merge first by those times, and reports whether they can be ordered; pulls that cannot
// keep the order they came in.
func (c *comparisonReader) inMergeOrder(ctx context.Context, pulls []delivery.MergedPullRequest) bool {
	if len(pulls) < 2 {
		return true
	}
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	if !c.server.fillMergeTimes(ctx, c.fills, times) {
		return false
	}
	for index := range pulls {
		pulls[index].MergedAt = times[index].MergedAt
	}
	slices.SortStableFunc(pulls, func(a, b delivery.MergedPullRequest) int { return newerMerge(a.MergeTime(), b.MergeTime()) })
	return true
}

type mergeSet struct {
	pulls []delivery.MergedPullRequest
	read  bool
}

// mergeRepoKey is the repository part of a memo key of the merges of an issue: "" for the
// repository it resolves to, whose merges are read by the issue alone
// (delivery.Attributor.MergeOfIssue), and a linked repository lowercased.
func mergeRepoKey(repo string, linked bool) string {
	if !linked {
		return ""
	}
	return strings.ToLower(repo)
}

// mergesIn is the merged pull requests of issueKey in repo, read once per read of the results: for
// the repository the issue resolves to, the ones attributed to it
// (delivery.Attributor.MergeOfIssue), and for a linked one, the ones its external links name there
// (delivery.Attributor.MergeIn). The two check kinds order different subsets of these rows.
func (c *comparisonReader) mergesIn(ctx context.Context, issueKey, repo string, linked bool) mergeSet {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if set, memoized := c.mergeSets[key]; memoized {
		return set
	}
	var pulls []delivery.MergedPullRequest
	var err error
	if linked {
		pulls, err = c.server.deps.Attributor.MergeIn(ctx, c.server.deps.Store.Pool, issueKey, repo, c.answers)
	} else {
		pulls, err = c.server.deps.Attributor.MergeOfIssue(ctx, c.server.deps.Store.Pool, issueKey, c.answers)
	}
	set := mergeSet{read: err == nil}
	if err != nil {
		slog.Warn("dispatch: read the merges of a result's issue", "issue", issueKey, "repo", repo, "error", err)
	} else {
		set.pulls = pulls
	}
	c.mergeSets[key] = set
	return set
}

type afterMergeSelection struct {
	branch      string
	merge       mergeAnswer
	unread      string
	storeFailed bool
}

func (c *comparisonReader) afterMergeIn(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if selection, ok := c.afterMerges[key]; ok {
		return selection
	}
	selection := c.selectAfterMerge(ctx, issueKey, repo, linked)
	c.afterMerges[key] = selection
	return selection
}

func (c *comparisonReader) selectAfterMerge(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	set := c.mergesIn(ctx, issueKey, repo, linked)
	if !set.read {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: model.ReasonReadFailed, storeFailed: true}
	}
	absent := mergeAnswer{state: mergeAbsent}
	if len(set.pulls) == 0 {
		return afterMergeSelection{merge: absent}
	}
	branch, read := c.defaultBranchIn(ctx, repo)
	if branch == noDefaultBranchNamed {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: branchReadReason(read)}
	}
	return afterMergeSelection{branch: branch, merge: c.newestAfterMerge(ctx, repo, branch, set.pulls)}
}

type afterMergeStep struct {
	pull  delivery.MergedPullRequest
	depth int
}

func (c *comparisonReader) newestAfterMerge(ctx context.Context, repo, branch string, pulls []delivery.MergedPullRequest) mergeAnswer {
	unknown := mergeAnswer{state: mergeUnknown}
	var first [1]delivery.MergedPullRequest
	candidates := first[:0]
	var sideMerges []afterMergeStep
	for _, pull := range pulls {
		if !strings.EqualFold(pull.Repo, repo) {
			continue
		}
		pull, known := c.afterMergePullBase(ctx, pull)
		if !known {
			return unknown
		}
		if pull.BaseRef == branch {
			candidates = append(candidates, pull)
			continue
		}
		sideMerges = append(sideMerges, afterMergeStep{pull: pull})
	}
	if len(sideMerges) != 0 {
		var complete bool
		candidates, complete = c.afterMergeLandings(ctx, repo, branch, sideMerges, candidates)
		if !complete {
			return unknown
		}
	}
	if len(candidates) == 0 {
		return mergeAnswer{state: mergeAbsent}
	}
	if !c.inMergeOrder(ctx, candidates) {
		return unknown
	}
	commit, learned := c.mergeCommitOf(ctx, candidates[0])
	if !learned {
		return unknown
	}
	return mergeAnswer{state: mergeHeld, commit: commit}
}

func (c *comparisonReader) afterMergePullBase(ctx context.Context, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.BaseRef != noMergedBranch {
		return pull, true
	}
	learned := c.server.refreshMerge(ctx, c.fills, pull.Repo, pull.Number)
	return learned.pull, learned.found && learned.pull.BaseRef != noMergedBranch
}

// A pull request advances the work if its final head contains any merge already reached.
// Walk in depth order so the first proof of each merge leaves the most room to follow it.
// A known earlier landing cannot hold the source merge; missing times leave that to ancestry.
func (c *comparisonReader) afterMergeLandings(ctx context.Context, repo, branch string, queue []afterMergeStep, candidates []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, bool) {
	states := make(map[int]mergeState, len(queue)+len(candidates))
	for _, step := range queue {
		states[step.pull.Number] = mergeHeld
	}
	for _, pull := range candidates {
		states[pull.Number] = mergeHeld
	}
	for index := 0; index < len(queue); index++ {
		step := &queue[index]
		set := c.landingsFrom(ctx, repo, step.pull.BaseRef)
		if !set.read {
			return nil, false
		}
		depth := step.depth + 1
		var source string
		var sourceRead bool
		for _, landing := range set.pulls {
			if states[landing.Number] == mergeHeld ||
				depth == mergeLandings && landing.BaseRef != branch && landing.BaseRef != noMergedBranch {
				continue
			}
			if landing.MergedAt != nil && step.pull.MergedAt != nil && landing.MergedAt.Before(*step.pull.MergedAt) {
				continue
			}
			if !sourceRead {
				source, _ = c.mergeCommitOf(ctx, step.pull)
				sourceRead = true
			}
			if source == "" {
				states[landing.Number] = mergeUnknown
				continue
			}
			switch c.holds(ctx, repo, landing.HeadSHA, source) {
			case delivery.DoesNotHold:
				continue
			case delivery.HoldUnknown:
				states[landing.Number] = mergeUnknown
				continue
			}
			landing, known := c.afterMergePullBase(ctx, landing)
			if !known {
				return nil, false
			}
			states[landing.Number] = mergeHeld
			if landing.BaseRef == branch {
				candidates = append(candidates, landing)
			} else if depth < mergeLandings {
				queue = append(queue, afterMergeStep{pull: landing, depth: depth})
			}
		}
	}
	for _, state := range states {
		if state == mergeUnknown {
			return nil, false
		}
	}
	return candidates, true
}

// mergeOn is the merge of issueKey's work on branch of repo, the issue's own repository or, where
// linked, one it links a merged pull request in (C6), read once per issue, repository and branch
// per read of the results. On the branch the issue's newest merged pull request there merged into,
// it is that pull request's merge commit. On another branch it is the merge commit of the pull
// request that landed that branch there: the newest merged pull request of repo whose head was
// the branch the merge is on and whose final head holds that merge (landingOf), followed through
// at most mergeLandings such pull requests. A branch the chain does not reach holds no merge of the
// work (mergeAbsent). Where the merges cannot be read or ordered, or a merge commit cannot be
// learned, the merge is not known (mergeUnknown), and a basis names none.
func (c *comparisonReader) mergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	key := [3]string{issueKey, mergeRepoKey(repo, linked), branch}
	if answer, memoized := c.merges[key]; memoized {
		return answer
	}
	answer := c.readMergeOn(ctx, issueKey, repo, branch, linked)
	c.merges[key] = answer
	return answer
}

// readMergeOn is mergeOn's read, which the memo holds.
func (c *comparisonReader) readMergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	set := c.mergesIn(ctx, issueKey, repo, linked)
	switch {
	case !set.read || !c.inMergeOrder(ctx, set.pulls):
		return mergeAnswer{state: mergeUnknown}
	case len(set.pulls) == 0:
		return mergeAnswer{state: mergeAbsent}
	}
	pull, state := c.followMerge(ctx, repo, branch, set.pulls[0])
	return mergeAnswer{state: state, commit: pull.MergeCommitSHA}
}

func (c *comparisonReader) followMerge(ctx context.Context, repo, branch string, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState) {
	for landed := 0; ; landed++ {
		merge, learned := c.mergeCommitOf(ctx, pull)
		switch {
		case !learned || pull.BaseRef == noMergedBranch:
			return delivery.MergedPullRequest{}, mergeUnknown
		case pull.BaseRef == branch:
			pull.MergeCommitSHA = merge
			return pull, mergeHeld
		case landed == mergeLandings:
			return delivery.MergedPullRequest{}, mergeAbsent
		}
		var state mergeState
		if pull, state = c.landingOf(ctx, repo, pull.BaseRef, merge); state != mergeHeld {
			return delivery.MergedPullRequest{}, state
		}
	}
}

// landingOf is the pull request that landed branch of repo on its own base with merge in it: of the
// merged pull requests whose head was branch (delivery.LandingOf), newest merge first, the first
// whose final head holds merge (holds). It answers mergeAbsent where none does, and mergeUnknown
// where the landings cannot be read or ordered, or where whether a newer one's final head holds
// merge cannot be read, since that one may be the landing.
func (c *comparisonReader) landingOf(ctx context.Context, repo, branch, merge string) (delivery.MergedPullRequest, mergeState) {
	set := c.landingsFrom(ctx, repo, branch)
	pulls := set.pulls
	if !set.read || !c.inMergeOrder(ctx, pulls) {
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	for _, pull := range pulls {
		switch c.holds(ctx, repo, pull.HeadSHA, merge) {
		case delivery.Holds:
			return pull, mergeHeld
		case delivery.HoldUnknown:
			return delivery.MergedPullRequest{}, mergeUnknown
		}
	}
	return delivery.MergedPullRequest{}, mergeAbsent
}

func (c *comparisonReader) landingsFrom(ctx context.Context, repo, branch string) mergeSet {
	key := [2]string{strings.ToLower(repo), branch}
	if set, ok := c.landingSets[key]; ok {
		return set
	}
	pulls, err := delivery.LandingOf(ctx, c.server.deps.Store.Pool, repo, branch, c.answers)
	if err != nil {
		slog.Warn("dispatch: read the landing of a branch", "repo", repo, "branch", branch, "error", err)
	}
	set := mergeSet{pulls: pulls, read: err == nil}
	c.landingSets[key] = set
	return set
}

// mergeCommitOf is pull's merge commit, and whether Dispatch holds one: a row that holds none is
// refreshed from GitHub once per read (refreshMerge), and one GitHub's answer still names none for,
// or whose refresh failed, has none.
func (c *comparisonReader) mergeCommitOf(ctx context.Context, pull delivery.MergedPullRequest) (string, bool) {
	if pull.MergeCommitSHA != "" {
		return pull.MergeCommitSHA, true
	}
	learned := c.server.refreshMerge(ctx, c.fills, pull.Repo, pull.Number)
	return learned.pull.MergeCommitSHA, learned.found && learned.pull.MergeCommitSHA != ""
}

// holds is whether commit's history holds merge in repo, the repository of the commit, read once
// per read of the results. A commit holds itself, and that costs no read; every other pair is
// delivery's (delivery.Branches.CommitHolds), which keeps GitHub's answer for good.
func (c *comparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	if commit == merge {
		return delivery.Holds
	}
	key := [3]string{strings.ToLower(repo), commit, merge}
	if answer, memoized := c.holdAnswers[key]; memoized {
		return answer
	}
	answer := c.server.branches.CommitHolds(ctx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), repo, commit, merge, c.server.resultsNow(), c.readOnly)
	c.holdAnswers[key] = answer
	return answer
}
