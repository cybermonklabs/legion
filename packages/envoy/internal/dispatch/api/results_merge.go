package api

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (c *comparisonReader) mergeTimesKnown(ctx context.Context, rows []delivery.MergeTime) (bool, []readCause) {
	if len(rows) < 2 {
		return true, nil
	}
	for _, row := range rows {
		if row.MergedAt != nil {
			continue
		}
		key := causeKey{dependency: dependencyMergedPull, repo: row.Repo, number: row.Number}
		if row.AttributionRule < delivery.AttributionRuleVersion {
			return false, []readCause{*c.pullCause(key, row.Repo, row.Number, c.pullUnread(ctx, row.Repo, row.Number), errNoMergeTime)}
		}
		return false, []readCause{{key: key, err: c.noMergeTime(ctx, row.Repo, row.Number)}}
	}
	return true, nil
}

type pullUnreadKey struct {
	repo   string
	number int
}

// pullUnread is the unread row a writer left for the merge state of a merged pull request
// (pull_request_merge_unread), and the zero EarlierRead where none is stored or the read fails.
func (c *comparisonReader) pullUnread(ctx context.Context, repo string, number int) delivery.EarlierRead {
	key := pullUnreadKey{repo: strings.ToLower(repo), number: number}
	if unread, memoized := c.pullUnreads[key]; memoized {
		return unread
	}
	unread, found, err := delivery.StoredPullRequestMergeUnread(
		c.server.resultsReadOn(ctx, dependencyMergedPull), c.server.deps.Store.Pool, repo, number)
	if err != nil {
		c.log.Warn("dispatch: read whether a writer left a pull request's merge state unread",
			"repo", repo, "number", number, "error", err)
	}
	if err != nil || !found {
		unread = delivery.EarlierRead{}
	}
	c.pullUnreads[key] = unread
	return unread
}

func (c *comparisonReader) noMergeTime(ctx context.Context, repo string, number int) error {
	pull, found, err := delivery.MergedPullRequestOf(ctx, c.server.deps.Store.Pool, repo, number, delivery.HeadAnswers{})
	if err != nil {
		c.log.Warn("dispatch: read a merged pull request with no time of merge", "repo", repo, "number", number, "error", err)
	}
	if err != nil || !found {
		return errNoMergeTime
	}
	if pull.Incomplete != (delivery.EarlierRead{}) {
		return earlierReadErr(errNoMergeTime, pull.Incomplete)
	}
	return earlierReadErr(errNoMergeTime, c.pullUnread(ctx, repo, number))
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

func (c *comparisonReader) inMergeOrder(ctx context.Context, pulls []delivery.MergedPullRequest) bool {
	if len(pulls) < 2 {
		return true
	}
	times := make([]delivery.MergeTime, len(pulls))
	for index, pull := range pulls {
		times[index] = pull.MergeTime()
	}
	ordered, causes := c.mergeTimesKnown(ctx, times)
	if !ordered {
		c.met(causes...)
		return false
	}
	slices.SortStableFunc(pulls, func(a, b delivery.MergedPullRequest) int { return newerMerge(a.MergeTime(), b.MergeTime()) })
	return true
}

type mergeSet struct {
	pulls  []delivery.MergedPullRequest
	read   bool
	causes []readCause
}

func mergeRepoKey(repo string, linked bool) string {
	if !linked {
		return ""
	}
	return strings.ToLower(repo)
}

func (c *comparisonReader) mergesIn(ctx context.Context, issueKey, repo string, linked bool) mergeSet {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if set, memoized := c.mergeSets[key]; memoized {
		c.met(set.causes...)
		return set
	}
	var set mergeSet
	set.causes = c.capture(func() {
		var pulls []delivery.MergedPullRequest
		var err error
		merges := c.server.resultsReadOn(ctx, dependencyIssueMerges)
		if linked {
			pulls, err = c.server.deps.Attributor.MergeIn(merges, c.server.deps.Store.Pool, issueKey, repo, delivery.HeadAnswers{})
		} else {
			pulls, err = c.server.deps.Attributor.MergeOfIssue(merges, c.server.deps.Store.Pool, issueKey, delivery.HeadAnswers{})
		}
		if err != nil {
			c.log.Warn("dispatch: read the merges of a result's issue", "issue", issueKey, "repo", repo, "error", err)
			c.met(readCause{key: causeKey{dependency: dependencyIssueMerges, issue: issueKey, repo: repo}, err: err})
			return
		}
		set.pulls, set.read = pulls, true
	})
	c.mergeSets[key] = set
	scope := headProofScope{issue: issueKey, origin: headProofDirectMerge}
	if linked {
		scope.origin, scope.repo = headProofLinkedMerge, strings.ToLower(repo)
	}
	for _, pull := range set.pulls {
		c.rememberHeadProof(scope, pull.Repo, pull.HeadSHA, pull.Number, pull.Proven)
	}
	return set
}

func (c *comparisonReader) unprovenMerges(pulls []delivery.MergedPullRequest) []delivery.MergedPullRequest {
	if c.at != noCommitNamed {
		return nil
	}
	var unproven []delivery.MergedPullRequest
	for _, pull := range pulls {
		if !pull.Proven {
			unproven = append(unproven, pull)
		}
	}
	return unproven
}

func (c *comparisonReader) metUnproven(pulls []delivery.MergedPullRequest) {
	for _, pull := range pulls {
		c.met(c.unprovenCause(pull.Repo, pull.Number, pull.Incomplete, false))
	}
}

// namedUnproven names each unproven credit of pulls among the causes of a read whose answer no
// answer of the credit could change. It lists no pull request among the facts the answer rests on,
// so a writer settling the answer reads none.
func (c *comparisonReader) namedUnproven(pulls []delivery.MergedPullRequest) {
	for _, pull := range pulls {
		key := causeKey{dependency: dependencyHistory, repo: pull.Repo, number: pull.Number}
		c.met(*c.unlistedPullCause(key, pull.Incomplete, errStillUnproven))
	}
}

func provenMerges(pulls []delivery.MergedPullRequest) []delivery.MergedPullRequest {
	return slices.DeleteFunc(slices.Clone(pulls), func(pull delivery.MergedPullRequest) bool { return !pull.Proven })
}

func (c *comparisonReader) mergedNotKnown(set mergeSet, linkedRepos []string) bool {
	unproven := c.unprovenMerges(set.pulls)
	if len(linkedRepos) > 0 || len(unproven) == 0 || len(unproven) < len(set.pulls) {
		return false
	}
	c.metUnproven(unproven)
	return true
}

type afterMergeSelection struct {
	branch      string
	uncertainOn string
	merge       mergeAnswer
	unread      string
	storeFailed bool
	causes      []readCause
}

func (c *comparisonReader) afterMergeIn(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	key := [2]string{issueKey, mergeRepoKey(repo, linked)}
	if selection, ok := c.afterMerges[key]; ok {
		c.met(selection.causes...)
		return selection
	}
	var selection afterMergeSelection
	causes := c.capture(func() { selection = c.selectAfterMerge(ctx, issueKey, repo, linked) })
	selection.causes = causes
	c.afterMerges[key] = selection
	return selection
}

func (c *comparisonReader) selectAfterMerge(ctx context.Context, issueKey, repo string, linked bool) afterMergeSelection {
	unknown := mergeAnswer{state: mergeUnknown}
	set := c.mergesIn(ctx, issueKey, repo, linked)
	if !set.read {
		return afterMergeSelection{merge: unknown, unread: model.ReasonReadFailed, storeFailed: true}
	}
	if len(set.pulls) == 0 {
		return afterMergeSelection{merge: mergeAnswer{state: mergeAbsent}}
	}
	unproven := c.unprovenMerges(set.pulls)
	branch, _ := c.defaultBranchIn(ctx, repo)
	if branch == noDefaultBranchNamed {
		// With a proven merge beside them, no answer about an unproven credit changes this read:
		// the branch decides it. Where every merge is unproven, a credit answered away empties the
		// set, and the check reads not merged in place of this unread branch, so a writer reads it.
		if len(provenMerges(set.pulls)) == 0 {
			c.metUnproven(unproven)
		} else {
			c.namedUnproven(unproven)
		}
		return afterMergeSelection{merge: unknown, unread: c.branchReadReason(ctx, repo)}
	}
	merge, _ := c.newestAfterMerge(ctx, repo, branch, set.pulls)
	if len(unproven) > 0 {
		proven, latestProven := c.newestAfterMerge(ctx, repo, branch, provenMerges(set.pulls))
		if proven != merge {
			for _, pull := range unproven {
				if !strings.EqualFold(pull.Repo, repo) {
					continue
				}
				candidate := []delivery.MergedPullRequest{pull}
				if pull.BaseRef == branch && proven.state == mergeHeld && pull.MergedAt != nil && latestProven.MergedAt != nil &&
					newerMerge(pull.MergeTime(), latestProven) >= 0 {
					continue
				}
				answer, latest := mergeAnswer{state: mergeHeld, commit: pull.MergeCommitSHA}, pull.MergeTime()
				if pull.BaseRef != branch || pull.MergeCommitSHA == "" {
					answer, latest = c.newestAfterMerge(ctx, repo, branch, candidate)
				}
				if answer == proven || answer.state == mergeAbsent ||
					proven.state == mergeHeld && answer.state == mergeHeld && latest.MergedAt != nil && latestProven.MergedAt != nil &&
						newerMerge(latest, latestProven) >= 0 {
					continue
				}
				c.metUnproven(candidate)
			}
			return afterMergeSelection{merge: unknown, unread: model.ReasonReadFailed, uncertainOn: branch}
		}
	}
	return afterMergeSelection{branch: branch, merge: merge}
}

type afterMergeStep struct {
	pull  delivery.MergedPullRequest
	depth int
}

func (c *comparisonReader) newestAfterMerge(ctx context.Context, repo, branch string, pulls []delivery.MergedPullRequest) (mergeAnswer, delivery.MergeTime) {
	unknown := mergeAnswer{state: mergeUnknown}
	var first [1]delivery.MergedPullRequest
	candidates := first[:0]
	var sideMerges []afterMergeStep
	for _, pull := range pulls {
		if !strings.EqualFold(pull.Repo, repo) {
			continue
		}
		if !c.mergeBaseKnown(ctx, pull) {
			return unknown, delivery.MergeTime{}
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
			return unknown, delivery.MergeTime{}
		}
	}
	if len(candidates) == 0 {
		return mergeAnswer{state: mergeAbsent}, delivery.MergeTime{}
	}
	if !c.inMergeOrder(ctx, candidates) {
		return unknown, delivery.MergeTime{}
	}
	commit, learned := c.mergeCommitOf(ctx, candidates[0])
	if !learned {
		return unknown, delivery.MergeTime{}
	}
	return mergeAnswer{state: mergeHeld, commit: commit}, candidates[0].MergeTime()
}

func (c *comparisonReader) mergeBaseKnown(ctx context.Context, pull delivery.MergedPullRequest) bool {
	if pull.BaseRef != noMergedBranch {
		return true
	}
	key := causeKey{dependency: dependencyMergedPull, repo: pull.Repo, number: pull.Number}
	c.met(*c.pullCause(key, pull.Repo, pull.Number, c.pullUnread(ctx, pull.Repo, pull.Number), errNoBaseBranch))
	return false
}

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
			if !c.mergeBaseKnown(ctx, landing) {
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

func (c *comparisonReader) mergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	key := [3]string{issueKey, mergeRepoKey(repo, linked), branch}
	if answer, memoized := c.merges[key]; memoized {
		c.met(c.mergeCauses[key]...)
		return answer
	}
	var answer mergeAnswer
	causes := c.capture(func() { answer = c.readMergeOn(ctx, issueKey, repo, branch, linked) })
	c.merges[key], c.mergeCauses[key] = answer, causes
	return answer
}

func (c *comparisonReader) readMergeOn(ctx context.Context, issueKey, repo, branch string, linked bool) mergeAnswer {
	unknown := mergeAnswer{state: mergeUnknown}
	set := c.mergesIn(ctx, issueKey, repo, linked)
	if !set.read {
		return unknown
	}
	pulls := slices.Clone(set.pulls)
	if !c.inMergeOrder(ctx, pulls) {
		return unknown
	}
	if len(pulls) == 0 {
		return mergeAnswer{state: mergeAbsent}
	}
	candidates := pulls
	if c.at == noCommitNamed {
		for index, pull := range candidates {
			if pull.Proven {
				candidates = candidates[:index+1]
				break
			}
		}
	}
	first := c.followMergeAnswer(ctx, repo, branch, candidates[0])
	if c.at != noCommitNamed || candidates[0].Proven {
		return first
	}
	for _, pull := range candidates[1:] {
		if c.followMergeAnswer(ctx, repo, branch, pull) != first {
			c.metUnproven(c.unprovenMerges(candidates))
			return unknown
		}
		if pull.Proven {
			return first
		}
	}
	if first != (mergeAnswer{state: mergeAbsent}) {
		c.metUnproven(c.unprovenMerges(candidates))
		return unknown
	}
	return first
}

func (c *comparisonReader) followMergeAnswer(ctx context.Context, repo, branch string, pull delivery.MergedPullRequest) mergeAnswer {
	landed, state := c.followMerge(ctx, repo, branch, pull)
	return mergeAnswer{state: state, commit: landed.MergeCommitSHA}
}

func (c *comparisonReader) followMerge(ctx context.Context, repo, branch string, pull delivery.MergedPullRequest) (delivery.MergedPullRequest, mergeState) {
	for landed := 0; ; landed++ {
		merge, learned := c.mergeCommitOf(ctx, pull)
		switch {
		case !learned:
			return delivery.MergedPullRequest{}, mergeUnknown
		case !c.mergeBaseKnown(ctx, pull):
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
		c.met(set.causes...)
		return set
	}
	var set mergeSet
	set.causes = c.capture(func() {
		pulls, err := delivery.LandingOf(c.server.resultsReadOn(ctx, dependencyLanding), c.server.deps.Store.Pool, repo, branch, delivery.HeadAnswers{})
		if err != nil {
			c.log.Warn("dispatch: read the landing of a branch", "repo", repo, "branch", branch, "error", err)
			c.met(readCause{key: causeKey{dependency: dependencyLanding, repo: repo, branch: branch}, err: err})
		}
		set.pulls, set.read = pulls, err == nil
	})
	c.landingSets[key] = set
	return set
}

func (c *comparisonReader) mergeCommitOf(ctx context.Context, pull delivery.MergedPullRequest) (string, bool) {
	if pull.MergeCommitSHA != "" {
		return pull.MergeCommitSHA, true
	}
	key := causeKey{dependency: dependencyMergedPull, repo: pull.Repo, number: pull.Number}
	c.met(*c.pullCause(key, pull.Repo, pull.Number, c.pullUnread(ctx, pull.Repo, pull.Number), errNoMergeCommit))
	return "", false
}

func (c *comparisonReader) holds(ctx context.Context, repo, commit, merge string) delivery.HoldAnswer {
	if commit == merge {
		return delivery.Holds
	}
	key := [3]string{strings.ToLower(repo), commit, merge}
	held, memoized := c.holdAnswers[key]
	if !memoized {
		held = c.storedHolds(ctx, repo, commit, merge)
		c.holdAnswers[key] = held
	}
	if held.cause != nil {
		c.met(*held.cause)
	}
	return held.answer
}

func (c *comparisonReader) storedHolds(ctx context.Context, repo, commit, merge string) heldAnswer[delivery.HoldAnswer] {
	key := causeKey{dependency: dependencyHolds, repo: repo, commit: commit, merge: merge}
	if c.readsMisses && c.keyed {
		if forced, yes := c.resultsHoldOverride(ctx, repo, commit, merge, key); yes {
			return forced
		}
	}
	fact := delivery.MissingFact{Kind: delivery.FactHolds, Repo: repo, Commit: commit, Merge: merge}
	unknown := heldAnswer[delivery.HoldAnswer]{answer: delivery.HoldUnknown}
	pool := c.server.deps.Store.Pool
	answer, found, err := delivery.StoredCommitHolds(c.server.resultsReadOn(ctx, dependencyHolds), pool, repo, commit, merge)
	switch {
	case err != nil:
		unknown.cause = &readCause{key: key, err: err}
		return unknown
	case found:
		return heldAnswer[delivery.HoldAnswer]{answer: answer}
	case !c.keyed:
		unknown.cause = &readCause{key: key, err: errRepositoryUnseen}
		return unknown
	}
	unread, stale, held, err := delivery.StoredHoldsUnread(c.server.resultsReadOn(ctx, dependencyHolds), pool, repo, commit, merge)
	switch {
	case err != nil:
		unknown.cause = &readCause{key: key, err: err}
		return unknown
	case stale:
		unknown.cause = c.notRecorded(key, fact, earlierReadErr(errStaleRefusal, unread))
		return unknown
	case held && fact.Repo == "":
		unknown.cause = c.storedUnread(key, fact, unread)
		return unknown
	case !c.readsMisses:
		unknown.cause = c.notRecorded(key, fact, errNotRecorded)
		return unknown
	}
	answer, err = c.server.holdMisses().Answer(ctx, repo, commit, merge)
	var heldRefusal *delivery.HeldRefusalError
	switch {
	case errors.As(err, &heldRefusal):
		unknown.cause = c.storedUnread(key, fact, heldRefusal.Read)
		return unknown
	case err != nil:
		unknown.cause = c.holdsMissCause(key, err)
		return unknown
	}
	return heldAnswer[delivery.HoldAnswer]{answer: answer}
}
