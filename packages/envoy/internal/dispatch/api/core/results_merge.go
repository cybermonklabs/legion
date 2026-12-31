package core

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const mergeLandings = 8

type mergeState int

const (
	mergeNotAsked mergeState = iota
	mergeHeld
	mergeAbsent
	mergeUnknown
)

type mergeAnswer struct {
	state  mergeState
	commit string
}

type mergeTimeFills struct {
	refreshed  map[mergeRow]refreshedMerge
	readOnly   bool
	answers    *delivery.HeadAnswers
	messages   *delivery.CommitMessageReads
	generation uint64
}

type mergeRow struct {
	repo   string
	number int
}

type refreshedMerge struct {
	pull  delivery.MergedPullRequest
	found bool
}

func (s *Server) fillMergeTimes(ctx context.Context, fills *mergeTimeFills, rows []delivery.MergeTime) (ordered bool) {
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

func mergeRowOf(repo string, number int) mergeRow {
	return mergeRow{repo: strings.ToLower(repo), number: number}
}

func (s *Server) refreshMerge(ctx context.Context, fills *mergeTimeFills, repo string, number int) refreshedMerge {
	key := mergeRowOf(repo, number)
	if learned, refreshed := fills.refreshed[key]; refreshed {
		return learned
	}
	var refreshErr error
	if fills.readOnly {
		pulls, err := s.Deps.Attributor.ReadPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), fills.messages, repo, number, s.ResultsNow(), *fills.answers)
		fills.answers.Add(pulls)
		refreshErr = err
	} else {
		refreshErr = s.Deps.Attributor.RefreshPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), s.Deps.Events, fills.messages, repo, number, s.ResultsNow())
	}
	if refreshErr != nil {
		slog.Warn("dispatch: refresh a merged pull request a results read orders", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(refreshErr)...)...)
	}
	var learned refreshedMerge
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.Deps.Store.Pool, repo, number, *fills.answers)
	if err != nil {
		slog.Warn("dispatch: read a refreshed merged pull request", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(err)...)...)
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

func (c *ComparisonReader) inMergeOrder(ctx context.Context, pulls []delivery.MergedPullRequest) bool {
	if len(pulls) < 2 {
		return true
	}
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	if !c.server.fillMergeTimes(ctx, &c.fills, times) {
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

func mergeRepoKey(repo string, linked bool) string {
	if !linked {
		return ""
	}
	return strings.ToLower(repo)
}

func (c *ComparisonReader) mergesIn(ctx context.Context, issueKey, repo string, linked bool) mergeSet {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if set, memoized := c.mergeSets[key]; memoized {
		return set
	}
	var pulls []delivery.MergedPullRequest
	var err error
	if linked {
		pulls, err = c.server.Deps.Attributor.MergeIn(ctx, c.server.Deps.Store.Pool, issueKey, repo, c.answers)
	} else {
		pulls, err = c.server.Deps.Attributor.MergeOfIssue(ctx, c.server.Deps.Store.Pool, issueKey, c.answers)
	}
	set := mergeSet{read: err == nil}
	if err != nil {
		slog.Warn("dispatch: read the merges of a result's issue", append([]any{"issue", issueKey, "repo", repo}, apirefusal.LogFields(err)...)...)
	} else {
		set.pulls = pulls
	}
	c.mergeSets[key] = set
	return set
}

// afterMergeSelection is the merge an after_merge check of an issue compares with in one repository.
// renamed is the name the read asks GitHub about the issue's own repository under where it is not
// the issue's name (mergeRepository.renamed).
type afterMergeSelection struct {
	renamed string
	branch  string
	merge   mergeAnswer
	unread  string
	failed  bool
}

func (c *ComparisonReader) afterMergeIn(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if selection, ok := c.afterMerges[key]; ok {
		return selection
	}
	selection := c.selectAfterMerge(ctx, issueKey, repo, linked)
	c.afterMerges[key] = selection
	return selection
}

func (c *ComparisonReader) selectAfterMerge(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	set := c.mergesIn(ctx, issueKey, repo, linked)
	if !set.read {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: model.ReasonReadFailed, failed: true}
	}
	if len(set.pulls) == 0 && !linked {
		pulls, unread := c.childContainingPulls(ctx, issueKey, repo)
		if unread != "" {
			return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: unread, failed: true}
		}
		set.pulls = pulls
	}
	absent := mergeAnswer{state: mergeAbsent}
	if len(set.pulls) == 0 {
		return afterMergeSelection{merge: absent}
	}
	target, idRead := c.mergeTargetOf(ctx, issueKey, repo, linked, set.pulls)
	if !idRead {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: model.ReasonReadFailed, failed: true}
	}
	if target.branch == noDefaultBranchNamed {
		return afterMergeSelection{renamed: target.at.renamed(), merge: mergeAnswer{state: mergeUnknown}, unread: branchReadReason(target.read)}
	}
	return afterMergeSelection{renamed: target.at.renamed(), branch: target.branch, merge: c.newestAfterMerge(ctx, target.at, target.branch, set.pulls)}
}

// mergeRepositoryID is GitHub's id of the repository a read takes an issue's merges in, for
// mergedIn: the one the issue's project recorded for the issue's own repository
// (ownRepositoryID), and 0 for a linked repository, whose merges are the ones the issue's links
// name there. read is false where the store did not answer.
func (c *ComparisonReader) mergeRepositoryID(ctx context.Context, issueKey string, linked bool) (id int64, read bool) {
	if linked {
		return 0, true
	}
	return c.ownRepositoryID(ctx, issueKey)
}

// mergeRepository is the repository a read takes an issue's merges in: name, the issue's name for
// it; id, GitHub's id of it, 0 where the read knows none (mergeRepositoryID); and walked, the name
// the read asks GitHub about its branches and commits under (walkedRepository).
type mergeRepository struct {
	name, walked string
	id           int64
}

// mergeRepositoryOf is the repository a read takes issueKey's merges in repo in, of which pulls are
// the merges. read is false where the store did not answer.
func (c *ComparisonReader) mergeRepositoryOf(ctx context.Context, issueKey, repo string, linked bool, pulls []delivery.MergedPullRequest) (mergeRepository, bool) {
	id, read := c.mergeRepositoryID(ctx, issueKey, linked)
	return mergeRepository{name: repo, walked: walkedRepository(repo, id, pulls), id: id}, read
}

// renamed is at's walked name where it is not at's own name, and "" otherwise.
func (at mergeRepository) renamed() string {
	if at.walked == at.name {
		return ""
	}
	return at.walked
}

// mergeTarget is where a read takes an issue's merges: at, the repository; branch, its default
// branch under at's walked name, or noDefaultBranchNamed; and read, how that branch was read.
type mergeTarget struct {
	at     mergeRepository
	branch string
	read   delivery.RepositoryRead
}

// mergeTargetOf is the repository a read takes issueKey's merges in repo in, of which pulls are the
// merges, with its default branch. Where the read knows GitHub's id of the repository, the walked
// name is the newest name a row of that id is stored under among pulls, the merges they merged
// through and the landings of those that merged into another branch (mergeRows): a repository that
// GitHub renamed between a merge and its landing is asked about under its new name, so one that
// later took the old name, with a default branch and a history of its own, hides no landing. Each
// new name reads the default branch again, at most twice. read is false where the store did not
// answer the id.
func (c *ComparisonReader) mergeTargetOf(ctx context.Context, issueKey, repo string, linked bool, pulls []delivery.MergedPullRequest) (mergeTarget, bool) {
	at, idRead := c.mergeRepositoryOf(ctx, issueKey, repo, linked, pulls)
	if !idRead {
		return mergeTarget{at: at}, false
	}
	target := mergeTarget{at: at}
	target.branch, target.read = c.defaultBranchIn(ctx, at.walked)
	for range 2 {
		walked := walkedRepository(repo, at.id, c.mergeRows(ctx, target, pulls))
		if strings.EqualFold(walked, target.at.walked) {
			break
		}
		target.at.walked = walked
		target.branch, target.read = c.defaultBranchIn(ctx, walked)
	}
	return target, true
}

// mergeRows is pulls, with, for each that merged in target's repository, the merge it merged through
// and, where it merged into another branch than target's default branch, the landings of its branch
// (landingsFrom): the rows whose names tell what GitHub calls the repository now. The walk that
// follows reads the same landings first, so they cost it no query.
func (c *ComparisonReader) mergeRows(ctx context.Context, target mergeTarget, pulls []delivery.MergedPullRequest) []delivery.MergedPullRequest {
	if target.at.id <= 0 {
		return pulls
	}
	rows := slices.Clone(pulls)
	for _, pull := range pulls {
		if !mergedIn(pull, target.at) {
			continue
		}
		sources := []delivery.MergedPullRequest{pull}
		if landed, known := pull.LandedMerge(); known && pull.MergedThrough {
			rows = append(rows, landed)
			sources = append(sources, landed)
		}
		for _, source := range sources {
			if source.BaseRef != noMergedBranch && source.BaseRef != target.branch {
				rows = append(rows, c.landingsFrom(ctx, source.Repo, source.BaseRef, target.at.id).pulls...)
			}
		}
	}
	return rows
}

// walkedRepository is the name a read asks GitHub about the repository named name, whose GitHub id
// is id, under: the name the newest merge of rows that carries that id and is stored under another
// name is stored under, which is the name of a repository that GitHub renamed, and else name. A
// repository that later takes the old name has another id, and GitHub answers for it under that
// name, so the read does not ask about the renamed repository's branches and commits there.
func walkedRepository(name string, id int64, rows []delivery.MergedPullRequest) string {
	walked, found := name, false
	var newest *time.Time
	if id <= 0 {
		return name
	}
	for _, row := range rows {
		if row.RepositoryID != id || strings.EqualFold(row.Repo, name) {
			continue
		}
		if !found || row.MergedAt != nil && (newest == nil || row.MergedAt.After(*newest)) {
			walked, newest, found = row.Repo, row.MergedAt, true
		}
	}
	return walked
}

// mergedIn answers whether pull merged in at, the repository a read takes merges in. Where the read
// knows GitHub's id of it and pull's row carries its own, the ids decide: GitHub keeps a
// repository's id across a rename, so a merge stored under the new name is at's, and a repository
// that later takes the old name has another id, so its merge is not. Where either id is missing, as
// on a row written before Dispatch kept GitHub's ids, the names decide, so such a row under at's name
// counts even where a repository that later took the name wrote it: no record of Dispatch tells the
// two apart.
func mergedIn(pull delivery.MergedPullRequest, at mergeRepository) bool {
	if at.id > 0 && pull.RepositoryID > 0 {
		return pull.RepositoryID == at.id
	}
	return strings.EqualFold(pull.Repo, at.name)
}

// childContainingMerges is the protected merges of issue's parent that carry issue's work in
// repository (workflowstore.ChildContainingMerges), told by the GitHub repository id that issue's
// project recorded where the records carry ids, so a merge stored under a renamed repository's new
// name still counts.
func childContainingMerges(ctx context.Context, q Queryer, issue, repository string) ([]workflowstore.ContainingMerge, error) {
	project, _, err := IssueProject(ctx, q, issue)
	if err != nil || project == "" {
		return nil, err
	}
	id, err := delivery.IssueRepositoryID(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	return workflowstore.ChildContainingMerges(TaskDependencyContext(ctx, TiedTo(project)), q, issue, repository, id)
}

func (c *ComparisonReader) childContainingPulls(ctx context.Context, issue, repo string) ([]delivery.MergedPullRequest, string) {
	q := c.server.Deps.Store.Pool
	candidates, err := childContainingMerges(ctx, q, issue, repo)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: read protected containing merges", append([]any{"issue", issue}, apirefusal.LogFields(err)...)...)
		return nil, model.ReasonReadFailed
	}
	if len(candidates) == 0 {
		return nil, ""
	}
	var pulls []delivery.MergedPullRequest
	for _, candidate := range candidates {
		// The merge is read under the name its finalization holds, which is the new one for a merge in
		// a renamed repository.
		pull, held, err := delivery.MergedPullRequestOf(ctx, q, cmp.Or(candidate.Finalized.Repository, repo), candidate.Pull, c.answers)
		if err != nil || !held || pull.HeadSHA != candidate.Head || pull.MergeCommitSHA != candidate.Finalized.Revision {
			return nil, model.ReasonReadFailed
		}
		carries := true
		for _, input := range candidate.Inputs {
			switch read := c.holdOf(ctx, pull.Repo, pull.MergeCommitSHA, input.Revision); read.answer {
			case delivery.HoldUnknown:
				if read.noReader {
					return nil, model.ReasonNoGitHubReader
				}
				return nil, model.ReasonReadFailed
			case delivery.DoesNotHold:
				carries = false
			}
		}
		if carries {
			pulls = append(pulls, pull)
		}
	}
	if len(pulls) != 0 {
		if c.containingMerges == nil {
			c.containingMerges = make(map[[2]string][]workflowstore.ContainingMerge)
		}
		c.containingMerges[[2]string{issue, repo}] = candidates
	}
	return pulls, ""
}

type afterMergeStep struct {
	pull  delivery.MergedPullRequest
	depth int
}

func (c *ComparisonReader) newestAfterMerge(ctx context.Context, at mergeRepository, branch string, pulls []delivery.MergedPullRequest) mergeAnswer {
	unknown := mergeAnswer{state: mergeUnknown}
	var first [1]delivery.MergedPullRequest
	candidates := first[:0]
	var sideMerges []afterMergeStep
	for _, pull := range pulls {
		if !mergedIn(pull, at) {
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
		candidates, complete = c.afterMergeLandings(ctx, at, branch, sideMerges, candidates)
		if !complete {
			return unknown
		}
	}
	pull, state := c.selectMergeCandidate(ctx, at, candidates)
	if state != mergeHeld {
		return mergeAnswer{state: state}
	}
	pull, learned := c.mergeCommitOf(ctx, pull)
	if !learned || pull.BaseRef != branch {
		return unknown
	}
	return mergeAnswer{state: mergeHeld, commit: pull.MergeCommitSHA}
}

func (c *ComparisonReader) selectMergeCandidate(ctx context.Context, at mergeRepository, pulls []delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState) {
	var candidates []delivery.MergedPullRequest
	seen := make(map[mergeRow]struct{}, len(pulls))
	for _, pull := range pulls {
		if !mergedIn(pull, at) {
			continue
		}
		landed, known := pull.LandedMerge()
		if !known {
			return delivery.MergedPullRequest{}, mergeUnknown
		}
		key := mergeRowOf(landed.Repo, landed.Number)
		if _, duplicate := seen[key]; !duplicate {
			seen[key] = struct{}{}
			candidates = append(candidates, landed)
		}
	}
	candidates, err := delivery.WithoutContainedMerges(ctx, c.server.Deps.Store.Pool, at.walked, candidates)
	if err != nil {
		slog.Warn("dispatch: read stored containment of branch merge candidates", append([]any{"repo", at.walked}, apirefusal.LogFields(err)...)...)
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	if len(candidates) == 0 {
		return delivery.MergedPullRequest{}, mergeAbsent
	}
	if !c.inMergeOrder(ctx, candidates) {
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	return candidates[0], mergeHeld
}

func (c *ComparisonReader) afterMergePullBase(ctx context.Context, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.BaseRef != noMergedBranch {
		return pull, true
	}
	learned := c.server.refreshMerge(ctx, &c.fills, pull.Repo, pull.Number)
	return learned.pull, learned.found && learned.pull.BaseRef != noMergedBranch
}

func (c *ComparisonReader) afterMergeLandings(ctx context.Context, at mergeRepository, branch string, queue []afterMergeStep, candidates []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, bool) {
	states := make(map[int]mergeState, len(queue)+len(candidates))
	for _, step := range queue {
		states[step.pull.Number] = mergeHeld
	}
	for _, pull := range candidates {
		states[pull.Number] = mergeHeld
	}
	for index := 0; index < len(queue); index++ {
		step := &queue[index]
		// Under the name the merge is stored under and by the GitHub id, as landingOf reads them.
		set := c.landingsFrom(ctx, step.pull.Repo, step.pull.BaseRef, at.id)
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
				landed, _ := c.mergeCommitOf(ctx, step.pull)
				source = landed.MergeCommitSHA
				sourceRead = true
			}
			if source == "" {
				states[landing.Number] = mergeUnknown
				continue
			}
			switch c.holds(ctx, at.walked, landing.HeadSHA, source) {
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

func (c *ComparisonReader) mergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	key := [3]string{issueKey, mergeRepoKey(repo, linked), branch}
	if answer, memoized := c.merges[key]; memoized {
		return answer
	}
	answer := c.readMergeOn(ctx, issueKey, repo, branch, linked)
	c.merges[key] = answer
	return answer
}

func (c *ComparisonReader) readMergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	set := c.mergesIn(ctx, issueKey, repo, linked)
	if !set.read {
		return mergeAnswer{state: mergeUnknown}
	}
	target, idRead := c.mergeTargetOf(ctx, issueKey, repo, linked, set.pulls)
	at := target.at
	if !idRead {
		return mergeAnswer{state: mergeUnknown}
	}
	pull, state := c.selectMergeCandidate(ctx, at, set.pulls)
	if state != mergeHeld {
		return mergeAnswer{state: state}
	}
	pull, state = c.followMerge(ctx, at, branch, pull)
	return mergeAnswer{state: state, commit: pull.MergeCommitSHA}
}

func (c *ComparisonReader) followMerge(ctx context.Context, at mergeRepository, branch string, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState) {
	for landed := 0; ; landed++ {
		var learned bool
		pull, learned = c.mergeCommitOf(ctx, pull)
		switch {
		case !learned || pull.BaseRef == noMergedBranch:
			return delivery.MergedPullRequest{}, mergeUnknown
		case pull.BaseRef == branch:
			return pull, mergeHeld
		case landed == mergeLandings:
			return delivery.MergedPullRequest{}, mergeAbsent
		}
		var state mergeState
		if pull, state = c.landingOf(ctx, at, pull); state != mergeHeld {
			return delivery.MergedPullRequest{}, state
		}
	}
}

// landingOf is the newest pull request that landed pull's base branch with a head that holds pull's
// merge, in at: a merge and its landing are in one repository. The landings are read under the name
// pull's row is stored under and by at's GitHub id (landingsFrom), so one stored under either name
// of a repository that GitHub renamed counts, and one that carries another id does not (mergedIn);
// whether a head holds the merge is asked under at's walked name (walkedRepository).
func (c *ComparisonReader) landingOf(ctx context.Context, at mergeRepository, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState) {
	set := c.landingsFrom(ctx, pull.Repo, pull.BaseRef, at.id)
	pulls := set.pulls
	if !set.read || !c.inMergeOrder(ctx, pulls) {
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	for _, landing := range pulls {
		switch c.holds(ctx, at.walked, landing.HeadSHA, pull.MergeCommitSHA) {
		case delivery.Holds:
			return landing, mergeHeld
		case delivery.HoldUnknown:
			return delivery.MergedPullRequest{}, mergeUnknown
		}
	}
	return delivery.MergedPullRequest{}, mergeAbsent
}

type landingKey struct {
	repo, branch string
	id           int64
}

// landingsFrom is every merged pull request whose head was branch in repo or in the repository
// whose GitHub id is id (delivery.LandingOf), less each whose row carries another id, which is a
// repository that took repo's name after a rename.
func (c *ComparisonReader) landingsFrom(ctx context.Context, repo, branch string, id int64) mergeSet {
	key := landingKey{repo: strings.ToLower(repo), branch: branch, id: id}
	if set, ok := c.landingSets[key]; ok {
		return set
	}
	pulls, err := delivery.LandingOf(ctx, c.server.Deps.Store.Pool, repo, branch, id, c.answers)
	if err != nil {
		slog.Warn("dispatch: read the landing of a branch", append([]any{"repo", repo, "branch", branch}, apirefusal.LogFields(err)...)...)
	}
	pulls = slices.DeleteFunc(pulls, func(pull delivery.MergedPullRequest) bool {
		return id > 0 && pull.RepositoryID > 0 && pull.RepositoryID != id
	})
	set := mergeSet{pulls: pulls, read: err == nil}
	c.landingSets[key] = set
	return set
}

func (c *ComparisonReader) mergeCommitOf(ctx context.Context, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.MergeCommitSHA == "" {
		learned := c.server.refreshMerge(ctx, &c.fills, pull.Repo, pull.Number)
		if !learned.found || learned.pull.MergeCommitSHA == "" {
			return delivery.MergedPullRequest{}, false
		}
		pull = learned.pull
	}
	return pull.LandedMerge()
}

type holdRead struct {
	answer   delivery.HoldAnswer
	noReader bool
}

func (c *ComparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	return c.holdOf(ctx, repo, commit, merge).answer
}

func (c *ComparisonReader) holdOf(ctx context.Context, repo, commit, merge string) holdRead {
	if commit == merge {
		return holdRead{answer: delivery.Holds}
	}
	key := [3]string{strings.ToLower(repo), commit, merge}
	if read, memoized := c.holdAnswers[key]; memoized {
		return read
	}
	answer, err := c.server.Branches.CommitHolds(ctx, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(), repo, commit, merge, c.server.ResultsNow(), c.readOnly)
	read := holdRead{answer: answer, noReader: errors.Is(err, githubapp.ErrNoAppKey)}
	c.holdAnswers[key] = read
	return read
}
