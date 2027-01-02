package checkkit

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// fillMergeTimes fills the time of merge of each of rows that carries none, from a refresh of its row
// as at's read takes it (refreshMerge), and answers whether every row then carries one.
func (s *Server) fillMergeTimes(ctx context.Context, fills *core.MergeTimeFills, rows []delivery.MergeTime, at mergeRepository) (ordered bool) {
	if len(rows) < 2 {
		return true
	}
	for index := range rows {
		row := &rows[index]
		if row.MergedAt == nil {
			if refreshed := fills.Refreshed[mergeRowOf(at.asked(row.Repo), row.Number)]; refreshed || row.AttributionRule < delivery.AttributionRuleVersion {
				row.MergedAt = s.refreshMerge(ctx, fills, row.Repo, row.Number, at).Pull.MergedAt
			}
		}
		if row.MergedAt == nil {
			return false
		}
	}
	return true
}

func mergeRowOf(repo string, number int) core.MergeRow {
	return core.MergeRow{Repo: strings.ToLower(repo), Number: number}
}

// refreshMerge refreshes the pull request number that a row stored under repo names, once a read,
// and reads its row as at's walk takes it, with the pull requests it merged through
// (delivery.MergedPullRequestOf). GitHub is asked under at.asked(repo), which a read that crosses
// names makes the repository's current name; the refresh stores the row under the name it asked.
func (s *Server) refreshMerge(ctx context.Context, fills *core.MergeTimeFills, repo string, number int, at mergeRepository) core.RefreshedMerge {
	repo = at.asked(repo)
	key := mergeRowOf(repo, number)
	from := at.walk()
	from.Source = strings.ToLower(from.Source)
	read := core.RefreshedRead{Row: key, From: from}
	if learned, held := fills.Learned[read]; held {
		return learned
	}
	if !fills.Refreshed[key] {
		var refreshErr error
		if fills.ReadOnly {
			pulls, err := s.Deps.Attributor.ReadPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), fills.Messages, repo, number, s.ResultsNow(), *fills.Answers)
			fills.Answers.Add(pulls)
			refreshErr = err
		} else {
			refreshErr = s.Deps.Attributor.RefreshPullRequestHead(ctx, s.Deps.Store.Pool, s.Deps.ResultsGitHubForAPI(), s.Deps.Events, fills.Messages, repo, number, s.ResultsNow())
		}
		if refreshErr != nil {
			slog.Warn("dispatch: refresh a merged pull request a results read orders", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(refreshErr)...)...)
		}
		if fills.Refreshed == nil {
			fills.Refreshed = map[core.MergeRow]bool{}
		}
		fills.Refreshed[key] = true
		fills.Generation++
	}
	var learned core.RefreshedMerge
	pull, found, err := delivery.MergedPullRequestOf(ctx, s.Deps.Store.Pool, repo, number, from, *fills.Answers)
	if err != nil {
		slog.Warn("dispatch: read a refreshed merged pull request", append([]any{"repo", repo, "number", number}, apirefusal.LogFields(err)...)...)
	} else {
		learned = core.RefreshedMerge{Pull: pull, Found: found}
	}
	if fills.Learned == nil {
		fills.Learned = map[core.RefreshedRead]core.RefreshedMerge{}
	}
	fills.Learned[read] = learned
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

func (c *ComparisonReader) inMergeOrder(ctx context.Context, at mergeRepository, pulls []delivery.MergedPullRequest) bool {
	if len(pulls) < 2 {
		return true
	}
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	if !Of(c.server).fillMergeTimes(ctx, &c.Fills, times, at) {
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

// mergeSetKey is a read of an issue's merges in a repository (mergesFrom).
type mergeSetKey struct {
	issue, repo string
	crossed     bool
}

// mergesIn is issueKey's merges in repo, each with the pull requests it merged through as the walk of
// a read that does not cross names takes them (mergesFrom). The rows are every merge attributed to
// the issue, under any name: a read takes each by mergedIn.
func (c *ComparisonReader) mergesIn(ctx context.Context, issueKey, repo string, linked bool) mergeSet {
	return c.mergesFrom(ctx, issueKey, repo, linked, false)
}

// mergesFrom is issueKey's merges in repo, each with the pull requests it merged through as the walk
// of a read that crosses names where crossed is true, and does not where it is false, takes them
// (mergeRepository.walk). Where the store did not answer GitHub's id of the repository, the walk takes
// rows by the name alone, and the read that takes a merge in the repository answers unknown
// (mergeTargetOf).
func (c *ComparisonReader) mergesFrom(ctx context.Context, issueKey, repo string, linked, crossed bool) mergeSet {
	key := mergeSetKey{issue: issueKey, repo: mergeRepoKey(repo, linked), crossed: crossed}
	if set, memoized := c.mergeSets[key]; memoized {
		return set
	}
	id, _ := c.mergeRepositoryID(ctx, issueKey, linked)
	walk := mergeRepository{name: repo, id: id, crossed: crossed}.walk()
	var pulls []delivery.MergedPullRequest
	var err error
	if linked {
		pulls, err = c.server.Deps.Attributor.MergeIn(ctx, c.server.Deps.Store.Pool, issueKey, repo, walk, c.Answers)
	} else {
		pulls, err = c.server.Deps.Attributor.MergeOfIssue(ctx, c.server.Deps.Store.Pool, issueKey, walk, c.Answers)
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
// at is the repository as the read took it (mergeTargetOf): whether the read crossed names, and the
// name it asks GitHub under.
type afterMergeSelection struct {
	at       mergeRepository
	branch   string
	merge    mergeAnswer
	recorded []core.RecordedBase
	unread   string
	failed   bool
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

// defaultBranchMerge is the merge a default_branch check compares with in target: the newest of the
// issue's merges that target's walk takes where it landed on target's default branch itself, and
// else the after_merge selection's merge, which target's read decided too (mergeTargetOf).
func (c *ComparisonReader) defaultBranchMerge(ctx context.Context, issueKey, repo string, linked bool, target mergeTarget) mergeAnswer {
	branch := target.branch
	if newest, state := c.selectMergeCandidate(ctx, target.at, target.pulls); state == mergeHeld && newest.BaseRef == branch {
		if landed, learned := c.mergeCommitOf(ctx, target.at, newest); learned && landed.BaseRef == branch {
			return mergeAnswer{state: mergeHeld, commit: landed.MergeCommitSHA}
		}
	}
	return c.afterMergeIn(ctx, issueKey, repo, linked).merge
}

func (c *ComparisonReader) selectAfterMerge(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	target, unread := c.mergeTargetOf(ctx, issueKey, repo, linked, true)
	if unread != "" {
		return afterMergeSelection{merge: mergeAnswer{state: mergeUnknown}, unread: unread, failed: true}
	}
	if len(target.pulls) == 0 {
		return afterMergeSelection{merge: mergeAnswer{state: mergeAbsent}}
	}
	if target.branch == noDefaultBranchNamed {
		return afterMergeSelection{at: target.at, merge: mergeAnswer{state: mergeUnknown}, unread: branchReadReason(target.read)}
	}
	selection := c.newestAfterMerge(ctx, target.at, target.branch, target.pulls)
	selection.at = target.at
	if c.resultBases && selection.merge.state == mergeUnknown {
		selection.recorded = exactRecordedBases(target.at, target.branch, target.pulls)
	}
	return selection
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
// it; id, GitHub's id of it, 0 where the read knows none (mergeRepositoryID); crossed, whether the
// read crosses names, which the read decides once, at its start (mergeTargetOf); and walked, the name
// the read asks GitHub about its branches and commits under: the issue's name in a read that does not
// cross names, and in one that does, the repository's current name (currentName), "" where GitHub
// did not give it.
type mergeRepository struct {
	name, walked string
	id           int64
	crossed      bool
}

// walk is how every lookup of a read in at takes rows (store.RepositoryWalk): the issue's merges,
// the pull requests they merged through, the landings of their branches, and each row a refresh reads
// again. A read that does not cross names takes every row under the issue's name, as main does; a
// read that crosses names takes only a row that carries at's id.
func (at mergeRepository) walk() store.RepositoryWalk {
	return store.RepositoryWalk{Source: at.name, Expected: at.id, Crossed: at.crossed}
}

// asked is the name the read asks GitHub about a row stored under stored by: in a read that crosses
// names, the repository's current name, whatever name the row is stored under, since GitHub keeps a
// repository's id and its pull requests' numbers across a rename, and a repository that later takes
// an old name answers for it with its own; and in a read that does not, stored, as main asks.
func (at mergeRepository) asked(stored string) string {
	if at.crossed {
		return at.walked
	}
	return stored
}

// mergeTarget is where a read takes an issue's merges: at, the repository and how the read takes its
// rows; pulls, the issue's merges as at's walk takes the pull requests they merged through; branch,
// the default branch under at's walked name, or noDefaultBranchNamed; and read, how that branch was
// read.
type mergeTarget struct {
	at     mergeRepository
	pulls  []delivery.MergedPullRequest
	branch string
	read   delivery.RepositoryRead
}

// mergeTargetKey is a read's start (mergeTargetOf).
type mergeTargetKey struct {
	issue, repo string
	children    bool
}

// mergeTargetRead is a read's start as mergeTargetOf decided it.
type mergeTargetRead struct {
	target mergeTarget
	unread string
}

// mergeTargetOf is where a read takes issueKey's merges in repo, decided once for the read, so that
// every lookup of the read, and the branch it compares with, agree. children is whether the read
// takes the protected merges of the issue's parent that carry its work where the issue has no merge
// (sourcesOf). unread is why the read could not be decided, and "" where it was.
func (c *ComparisonReader) mergeTargetOf(ctx context.Context, issueKey, repo string, linked, children bool) (mergeTarget, string) {
	key := mergeTargetKey{issue: issueKey, repo: mergeRepoKey(repo, linked), children: children}
	if read, memoized := c.mergeTargets[key]; memoized {
		return read.target, read.unread
	}
	target, unread := c.readMergeTarget(ctx, issueKey, repo, linked, children)
	c.mergeTargets[key] = mergeTargetRead{target: target, unread: unread}
	return target, unread
}

// readMergeTarget decides whether the read crosses names. Where the read knows GitHub's id of the
// repository, it reads the rows a read that crosses names would take, which each carry the id: the
// issue's merges, the pull requests they merged through, and the landings of their branches, and of
// the branches those landings merged into, to mergeLandings branches deep, up to the default branch
// (mergeRows). Where one of those rows is stored under another name than the issue's, GitHub renamed
// the repository, so the read crosses names: it takes rows by GitHub's id alone, and asks GitHub only
// under the repository's current name (currentName), never under a name a row is stored under, so a
// repository that later took an old name, with a default branch and a history of its own, hides no
// landing and lends none. Where GitHub does not give the current name, the read that crosses names
// answers unknown. Where no row is under another name, and where the read knows no id, the read does
// not cross names: it takes rows under the issue's name, as main does, and none under another name.
func (c *ComparisonReader) readMergeTarget(ctx context.Context, issueKey, repo string, linked, children bool) (mergeTarget, string) {
	id, idRead := c.mergeRepositoryID(ctx, issueKey, linked)
	pulls, unread := c.sourcesOf(ctx, issueKey, repo, linked, children, mergeRepository{name: repo, walked: repo, id: id})
	if unread != "" {
		return mergeTarget{}, unread
	}
	target := mergeTarget{at: mergeRepository{name: repo, walked: repo, id: id}, pulls: pulls}
	if !idRead {
		return target, model.ReasonReadFailed
	}
	if id > 0 {
		crossing := mergeRepository{name: repo, id: id, crossed: true}
		// The crossed read takes the parent's merges only where the issue has no merge of its own as
		// the read that does not cross names takes them, as that read does, so a read with the
		// parent's merges and one without decide alike wherever the issue has a merge
		// (defaultBranchMerge). While crossing.walked is "", the parent's merges are not yet asked
		// whether they hold the issue's work (childContainingPulls): they only decide whether the read
		// crosses names.
		withChildren := children && len(c.mergesIn(ctx, issueKey, repo, linked).pulls) == 0
		sources, unread := c.sourcesOf(ctx, issueKey, repo, linked, withChildren, crossing)
		if unread != "" {
			return target, unread
		}
		if len(pulls) == 0 && len(sources) == 0 {
			return target, ""
		}
		issueBranch, _ := c.defaultBranchIn(ctx, repo)
		rows, complete := c.mergeRows(ctx, crossing, issueBranch, sources)
		if !complete {
			return target, model.ReasonReadFailed
		}
		if slices.ContainsFunc(rows, func(row delivery.MergedPullRequest) bool { return row.OtherName }) {
			current, branch, read := c.currentName(ctx, repo, id, rows)
			crossing.walked = current
			if current == "" {
				return mergeTarget{at: crossing, pulls: sources, branch: noDefaultBranchNamed, read: read}, ""
			}
			if sources, unread = c.sourcesOf(ctx, issueKey, repo, linked, withChildren, crossing); unread != "" {
				return target, unread
			}
			return mergeTarget{at: crossing, pulls: sources, branch: branch, read: read}, ""
		}
	}
	if len(pulls) > 0 {
		target.branch, target.read = c.defaultBranchIn(ctx, repo)
	}
	return target, ""
}

// currentName is the name GitHub gives the repository whose GitHub id is id now, with its default
// branch and how it was read: the full name GitHub answers, where its answer carries id, for repo,
// the issue's name for the repository, or else for a name one of rows, which each carry id, is stored
// under. GitHub answers an old name of a renamed repository with the repository it now names, under
// its new name and with its id, and a name that another repository later took with that repository's
// id, which no read takes for id's. Each name is read from GitHub once per reader whatever the
// metadata cache holds (repositoryNow): a cached answer can be one from before a rename. The name is
// "" where no answer carries id; read is then how repo was read, and RepositoryUnseen where GitHub
// answered for repo with another id.
func (c *ComparisonReader) currentName(ctx context.Context, repo string, id int64, rows []delivery.MergedPullRequest) (string, string, delivery.RepositoryRead) {
	names := []string{repo}
	for _, row := range rows {
		if !slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, row.Repo) }) {
			names = append(names, row.Repo)
		}
	}
	issueRead := delivery.RepositoryUnseen
	for index, name := range names {
		answer := c.repositoryNow(ctx, name)
		read := answer.read
		if read == delivery.RepositoryReadable {
			if answer.facts.ID == id && answer.facts.FullName != "" {
				return answer.facts.FullName, answer.branch, read
			}
			read = delivery.RepositoryUnseen
		}
		if index == 0 {
			issueRead = read
		}
	}
	return "", noDefaultBranchNamed, issueRead
}

// repositoryAnswer is a read of a repository's metadata that GitHub answered (repositoryNow).
type repositoryAnswer struct {
	branch string
	read   delivery.RepositoryRead
	facts  delivery.RepositoryFacts
}

// repositoryNow is GitHub's answer for repo, read once per reader whatever the metadata cache holds
// (delivery.Branches.FreshRepositoryFacts). It keeps the answer as defaultBranchIn keeps one, so the
// reader's later reads of repo, and a close's confirmation of the default branches a read used
// (core.UsedAnswers.Defaults), see the same answer.
func (c *ComparisonReader) repositoryNow(ctx context.Context, repo string) repositoryAnswer {
	if answer, memoized := c.currentNames[repo]; memoized {
		c.Used.Defaults[repo] = core.DefaultBranchAnswer{Branch: answer.branch, Read: answer.read}
		return answer
	}
	carry, write := (*delivery.BranchCarry)(nil), Of(c.server).BranchWrite()
	if c.ReadOnly {
		carry, write = &c.Carried, nil
	}
	var answer repositoryAnswer
	answer.branch, answer.read, answer.facts = c.server.Branches.FreshRepositoryFacts(ctx, c.server.Deps.ResultsGitHubForAPI(),
		write, carry, repo, Of(c.server).ResultsNow())
	c.Defaults[repo] = core.DefaultBranchAnswer{Branch: answer.branch, Read: answer.read}
	c.Used.Defaults[repo] = c.Defaults[repo]
	if c.currentNames == nil {
		c.currentNames = map[string]repositoryAnswer{}
	}
	c.currentNames[repo] = answer
	return answer
}

// sourcesOf is the merges a read of issueKey's merges in repo starts from, with the pull requests
// each merged through as at's walk takes them: the issue's own merges (mergesFrom), or, where
// children is true and the issue has none, the protected merges of its parent that carry its work
// (childContainingPulls). unread is why they could not be read.
func (c *ComparisonReader) sourcesOf(ctx context.Context, issueKey, repo string, linked, children bool, at mergeRepository) ([]delivery.MergedPullRequest, string) {
	set := c.mergesFrom(ctx, issueKey, repo, linked, at.crossed)
	if !set.read {
		return nil, model.ReasonReadFailed
	}
	if len(set.pulls) == 0 && children && !linked {
		return c.childContainingPulls(ctx, issueKey, repo, at)
	}
	return set.pulls, ""
}

// mergeRows is the rows at's walk takes from pulls on: each of pulls it takes, the merge each merged
// through, the landings of the branch each merged into where that is not branch (landingsFrom), and
// theirs in turn, to mergeLandings branches deep. complete is false where a landing read failed.
func (c *ComparisonReader) mergeRows(ctx context.Context, at mergeRepository, branch string, pulls []delivery.MergedPullRequest) (rows []delivery.MergedPullRequest, complete bool) {
	seen := map[string]bool{branch: true, noMergedBranch: true}
	var queue []string
	take := func(pull delivery.MergedPullRequest) {
		rows = append(rows, pull)
		if landed, known := pull.LandedMerge(); known && pull.MergedThrough {
			rows = append(rows, landed)
		}
		if !seen[pull.BaseRef] {
			seen[pull.BaseRef] = true
			queue = append(queue, pull.BaseRef)
		}
	}
	for _, pull := range pulls {
		if mergedIn(pull, at) {
			take(pull)
		}
	}
	for depth := 0; depth < mergeLandings && len(queue) > 0; depth++ {
		branches := queue
		queue = nil
		for _, from := range branches {
			set := c.landingsFrom(ctx, at, from)
			if !set.read {
				return nil, false
			}
			for _, landing := range set.pulls {
				take(landing)
			}
		}
	}
	return rows, true
}

// mergedIn answers whether the read takes pull's row as at's (mergeRepository.walk). In a read that
// crosses names, GitHub's ids decide: GitHub keeps a repository's id across a rename, so a merge
// stored under the new name is at's, and a repository that later takes the old name has another id,
// so its merge is not, nor is a row without an id. In a read that does not cross names, every row
// under at's name counts, as main counts it: such a read found no row that shows a rename.
func mergedIn(pull delivery.MergedPullRequest, at mergeRepository) bool {
	return at.walk().Takes(pull.Repo, pull.RepositoryID)
}

// ChildContainingMerges is the protected merges of issue's parent that carry issue's work in
// repository (workflowstore.ChildContainingMerges), told by the GitHub repository id that issue's
// project recorded. crossed is whether the read that takes them crosses names (mergeTargetOf): such a
// read takes a work's placement and a pull request by GitHub's ids alone, so a merge stored under a
// renamed repository's new name still counts and one without an id does not.
func ChildContainingMerges(ctx context.Context, q core.Queryer, issue, repository string, crossed bool) ([]workflowstore.ContainingMerge, error) {
	project, _, err := core.IssueProject(ctx, q, issue)
	if err != nil || project == "" {
		return nil, err
	}
	id, err := delivery.IssueRepositoryID(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	return workflowstore.ChildContainingMerges(legionkit.TaskDependencyContext(ctx, core.TiedTo(project)), q, issue, repository, id, crossed)
}

// childContainingPulls is the merges of ChildContainingMerges that carry issue's work, read as at's
// walk takes them. A read that does not cross names takes none stored under another name than repo.
// A read that crosses names asks GitHub whether a merge holds the work only under at.walked, the
// repository's current name (currentName); where at.walked is "", the read has not yet decided that
// it crosses names (readMergeTarget), and the merges are every candidate's, asked nothing, which only
// decide whether it does.
func (c *ComparisonReader) childContainingPulls(ctx context.Context, issue, repo string, at mergeRepository) ([]delivery.MergedPullRequest, string) {
	q := c.server.Deps.Store.Pool
	candidates, err := ChildContainingMerges(ctx, q, issue, repo, at.crossed)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: read protected containing merges", append([]any{"issue", issue}, apirefusal.LogFields(err)...)...)
		return nil, model.ReasonReadFailed
	}
	if len(candidates) == 0 {
		return nil, ""
	}
	deciding := at.crossed && at.walked == ""
	var pulls []delivery.MergedPullRequest
	for _, candidate := range candidates {
		// The merge's row is looked up under the name its finalization holds, which is the new one
		// for a merge in a renamed repository, and taken as at's walk takes a row: by GitHub's id
		// alone in a read that crosses names.
		named := cmp.Or(candidate.Finalized.Repository, repo)
		if !at.crossed && !strings.EqualFold(named, repo) {
			continue
		}
		pull, held, err := delivery.MergedPullRequestOf(ctx, q, named, candidate.Pull, at.walk(), c.Answers)
		if err != nil || !held || pull.HeadSHA != candidate.Head || pull.MergeCommitSHA != candidate.Finalized.Revision {
			return nil, model.ReasonReadFailed
		}
		carries := true
		for _, input := range candidate.Inputs {
			if deciding {
				// The read asks GitHub nothing until it knows the one name to ask under.
				break
			}
			switch read := c.holdOf(ctx, at.asked(pull.Repo), pull.MergeCommitSHA, input.Revision); read.Answer {
			case delivery.HoldUnknown:
				if read.NoReader {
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
	if len(pulls) != 0 && !deciding {
		c.Used.Containing[core.ContainingRead{Issue: issue, Repository: repo, Crossed: at.crossed}] = candidates
	}
	return pulls, ""
}

type afterMergeStep struct {
	pull  delivery.MergedPullRequest
	depth int
}

func (c *ComparisonReader) newestAfterMerge(ctx context.Context, at mergeRepository, branch string, pulls []delivery.MergedPullRequest) afterMergeSelection {
	unknown := afterMergeSelection{branch: branch, merge: mergeAnswer{state: mergeUnknown}}
	var first [1]delivery.MergedPullRequest
	candidates := first[:0]
	var sideMerges []afterMergeStep
	for _, pull := range pulls {
		if !mergedIn(pull, at) {
			continue
		}
		pull, known := c.afterMergePullBase(ctx, at, pull)
		if !known {
			return unknown
		}
		if pull.BaseRef == branch {
			candidates = append(candidates, pull)
			continue
		}
		sideMerges = append(sideMerges, afterMergeStep{pull: pull})
	}
	var visits map[int]landingVisit
	if len(sideMerges) != 0 {
		candidates, visits = c.afterMergeLandings(ctx, at, branch, sideMerges, candidates)
		if visits == nil {
			return unknown
		}
	}
	pull, state := c.selectMergeCandidate(ctx, at, candidates)
	if state == mergeUnknown {
		return unknown
	}
	if state == mergeAbsent {
		selection := afterMergeSelection{branch: branch, merge: mergeAnswer{state: mergeAbsent}}
		if c.resultBases && len(sideMerges) != 0 {
			side := make([]delivery.MergedPullRequest, 0, len(sideMerges))
			for _, step := range sideMerges {
				side = append(side, step.pull)
			}
			newest, state := c.selectMergeCandidate(ctx, at, side)
			if state != mergeHeld {
				selection.recorded = exactRecordedBases(at, branch, side)
			} else {
				landed, _ := c.mergeCommitOf(ctx, at, newest)
				selection.recorded = []core.RecordedBase{{Branch: newest.BaseRef, Commit: landed.MergeCommitSHA}}
			}
		}
		return selection
	}
	pull, learned := c.mergeCommitOf(ctx, at, pull)
	if !learned || pull.BaseRef != branch {
		return unknown
	}
	selection := afterMergeSelection{branch: branch, merge: mergeAnswer{state: mergeHeld, commit: pull.MergeCommitSHA}}
	if c.resultBases {
		selection.recorded = sourcesOfLanding(at, visits, pull, candidates, sideMerges)
	}
	return selection
}

func (c *ComparisonReader) selectMergeCandidate(ctx context.Context, at mergeRepository, pulls []delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState) {
	var candidates []delivery.MergedPullRequest
	seen := make(map[core.MergeRow]struct{}, len(pulls))
	for _, pull := range pulls {
		if !mergedIn(pull, at) {
			continue
		}
		landed, known := pull.LandedMerge()
		if !known {
			return delivery.MergedPullRequest{}, mergeUnknown
		}
		// In a read that crosses names every row carries at's id, so a pull request's number names
		// it under whichever name its row is stored.
		key := mergeRowOf(at.asked(landed.Repo), landed.Number)
		if _, duplicate := seen[key]; !duplicate {
			seen[key] = struct{}{}
			candidates = append(candidates, landed)
		}
	}
	c.mergesCompared = c.mergesCompared || len(candidates) > 1
	candidates, err := delivery.WithoutContainedMerges(ctx, c.server.Deps.Store.Pool, at.walked, candidates)
	if err != nil {
		slog.Warn("dispatch: read stored containment of branch merge candidates", append([]any{"repo", at.walked}, apirefusal.LogFields(err)...)...)
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	candidates = c.withoutHeldMerges(at.walked, candidates)
	if len(candidates) == 0 {
		return delivery.MergedPullRequest{}, mergeAbsent
	}
	if !c.inMergeOrder(ctx, at, candidates) {
		return delivery.MergedPullRequest{}, mergeUnknown
	}
	return candidates[0], mergeHeld
}

// withoutHeldMerges is pulls without each whose merge this request learned that another one's holds.
// delivery.WithoutContainedMerges reads what is stored, and a read-only request stores nothing.
func (c *ComparisonReader) withoutHeldMerges(repo string, pulls []delivery.MergedPullRequest) []delivery.MergedPullRequest {
	var held []string
	for _, pull := range pulls {
		if slices.ContainsFunc(pulls, func(other delivery.MergedPullRequest) bool {
			return c.HoldAnswers[holdKeyOf(repo, other.MergeCommitSHA, pull.MergeCommitSHA)].Answer == delivery.Holds
		}) {
			held = append(held, pull.MergeCommitSHA)
		}
	}
	return slices.DeleteFunc(pulls, func(pull delivery.MergedPullRequest) bool {
		return slices.Contains(held, pull.MergeCommitSHA)
	})
}

// afterMergePullBase is pull with the branch it merged into, refreshed from GitHub where its row
// names none, and read again as at's walk takes it (refreshMerge).
func (c *ComparisonReader) afterMergePullBase(ctx context.Context, at mergeRepository, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.BaseRef != noMergedBranch {
		return pull, true
	}
	learned := Of(c.server).refreshMerge(ctx, &c.Fills, pull.Repo, pull.Number, at)
	return learned.Pull, learned.Found && learned.Pull.BaseRef != noMergedBranch
}

func (c *ComparisonReader) afterMergeLandings(ctx context.Context, at mergeRepository, branch string, queue []afterMergeStep, candidates []delivery.MergedPullRequest) ([]delivery.MergedPullRequest, map[int]landingVisit) {
	visits := make(map[int]landingVisit, len(queue)+len(candidates))
	for _, step := range queue {
		visits[step.pull.Number] = landingVisit{state: mergeHeld, commit: step.pull.MergeCommitSHA}
	}
	for _, pull := range candidates {
		visits[pull.Number] = landingVisit{state: mergeHeld, commit: pull.MergeCommitSHA}
	}
	for index := 0; index < len(queue); index++ {
		step := &queue[index]
		// The landings the read's walk takes (landingsFrom); whether a head holds the merge is asked
		// under at's walked name, the current name in a read that crosses names (currentName).
		set := c.landingsFrom(ctx, at, step.pull.BaseRef)
		if !set.read {
			return nil, nil
		}
		depth := step.depth + 1
		var source string
		var sourceRead bool
		for _, landing := range set.pulls {
			visit := visits[landing.Number]
			if landing.Number == step.pull.Number || visit.state == mergeHeld && !c.resultBases ||
				depth == mergeLandings && landing.BaseRef != branch && landing.BaseRef != noMergedBranch {
				continue
			}
			if landing.MergedAt != nil && step.pull.MergedAt != nil && landing.MergedAt.Before(*step.pull.MergedAt) {
				continue
			}
			if !sourceRead {
				landed, _ := c.mergeCommitOf(ctx, at, step.pull)
				source = landed.MergeCommitSHA
				original := visits[step.pull.Number]
				original.commit = source
				visits[step.pull.Number] = original
				sourceRead = true
			}
			held := delivery.HoldUnknown
			if source != "" {
				held = c.holds(ctx, at.walked, landing.HeadSHA, source)
			}
			switch held {
			case delivery.DoesNotHold:
				continue
			case delivery.HoldUnknown:
				if c.resultBases {
					visit.unreadParents = append(visit.unreadParents, step.pull.Number)
				}
				if visit.state != mergeHeld {
					visit.state = mergeUnknown
				}
				visits[landing.Number] = visit
				continue
			}
			if c.resultBases {
				visit.parents = append(visit.parents, step.pull.Number)
			}
			if visit.state == mergeHeld {
				visits[landing.Number] = visit
				continue
			}
			landing, known := c.afterMergePullBase(ctx, at, landing)
			if !known {
				return nil, nil
			}
			visit.state = mergeHeld
			visits[landing.Number] = visit
			if landing.BaseRef == branch {
				candidates = append(candidates, landing)
			} else if depth < mergeLandings {
				queue = append(queue, afterMergeStep{pull: landing, depth: depth})
			}
		}
	}
	for _, visit := range visits {
		if visit.state == mergeUnknown {
			return nil, nil
		}
	}
	return candidates, visits
}

type landingKey struct {
	walk   store.RepositoryWalk
	branch string
}

// landingsFrom is every merged pull request whose head was branch that at's walk takes
// (delivery.LandingOf).
func (c *ComparisonReader) landingsFrom(ctx context.Context, at mergeRepository, branch string) mergeSet {
	walk := at.walk()
	walk.Source = strings.ToLower(walk.Source)
	key := landingKey{walk: walk, branch: branch}
	if set, ok := c.landingSets[key]; ok {
		return set
	}
	pulls, err := delivery.LandingOf(ctx, c.server.Deps.Store.Pool, walk, branch, c.Answers)
	if err != nil {
		slog.Warn("dispatch: read the landing of a branch", append([]any{"repo", walk.Source, "branch", branch}, apirefusal.LogFields(err)...)...)
	}
	set := mergeSet{pulls: pulls, read: err == nil}
	c.landingSets[key] = set
	return set
}

// mergeCommitOf is the merge that landed pull's work on its base (MergedPullRequest.LandedMerge),
// with pull refreshed from GitHub first where its row carries no merge commit, and read again as at's
// walk takes it (refreshMerge).
func (c *ComparisonReader) mergeCommitOf(ctx context.Context, at mergeRepository, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, bool) {
	if pull.MergeCommitSHA == "" {
		learned := Of(c.server).refreshMerge(ctx, &c.Fills, pull.Repo, pull.Number, at)
		if !learned.Found || learned.Pull.MergeCommitSHA == "" {
			return delivery.MergedPullRequest{}, false
		}
		pull = learned.Pull
	}
	return pull.LandedMerge()
}

func (c *ComparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	return c.holdOf(ctx, repo, commit, merge).Answer
}

func holdKeyOf(repo, commit, merge string) [3]string {
	return [3]string{strings.ToLower(repo), commit, merge}
}

func (c *ComparisonReader) holdStore(ctx context.Context) *delivery.StoreReads {
	if c.storeReads == nil {
		c.storeReads = delivery.NewStoreReads(ctx, c.server.Deps.ConflictWorker)
	}
	return c.storeReads
}

func (c *ComparisonReader) holdOf(ctx context.Context, repo, commit, merge string) core.HoldRead {
	if commit == merge {
		return core.HoldRead{Answer: delivery.Holds}
	}
	key := holdKeyOf(repo, commit, merge)
	if read, memoized := c.HoldAnswers[key]; memoized {
		return read
	}
	fetched := c.holdFetches[key]
	if fetched == nil {
		fetched = delivery.ReadStoredHold(ctx, c.server.Deps.Store.Pool, c.holdStore(ctx), repo, commit, merge)
	}
	delete(c.holdFetches, key)
	answer, err := fetched.Answer(ctx, c.server.Deps.Store.Pool, c.server.Deps.ResultsGitHubForAPI(), Of(c.server).ResultsNow(), c.ReadOnly)
	read := core.HoldRead{Answer: answer, NoReader: errors.Is(err, githubapp.ErrNoAppKey)}
	c.HoldAnswers[key] = read
	return read
}
