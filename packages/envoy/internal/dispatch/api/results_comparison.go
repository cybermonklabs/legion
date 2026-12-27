package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *server) resultsNow() time.Time {
	if s.resultsClock != nil {
		return s.resultsClock()
	}
	return time.Now()
}

type comparisonReader struct {
	server            *server
	words             checkWordsMemo
	log               *slog.Logger
	causes            readCauses
	readOnly          bool
	at                string
	repos             map[string]repositoryAnswer
	defaults          map[string]defaultBranchAnswer
	bases             map[comparisonKey]comparison
	issueHeads        map[string][]delivery.AttributedHead
	docs              map[string]checkapply.Doc
	applying          map[applyKey][]string
	gateHeads         *gateOpenHeads
	headGeneration    uint64
	linkedBases       map[[3]string]comparison
	linkedMerges      map[string]linkedMergesAnswer
	mergeSets         map[[2]string]mergeSet
	afterMerges       map[[2]string]afterMergeSelection
	landingSets       map[[2]string]mergeSet
	merges            map[[3]string]mergeAnswer
	holdAnswers       map[[3]string]heldAnswer[delivery.HoldAnswer]
	readThroughs      map[[3]string]struct{}
	commits           map[[3]string]comparedBranchCommit
	branchFetches     map[[3]string]*delivery.BranchComparison
	headCI            map[string]map[ciHeadKey]*model.CheckCI
	wholeReads        []delivery.CIWholeRead
	fills             *mergeTimeFills
	deploys           map[string]currentDeploysAnswer
	answers           delivery.HeadAnswers
	carried           delivery.BranchCarry
	spellings         map[string]string
	askedPulls        map[[2]string][]readCause
	messages          delivery.CommitMessageReads
	scope             delivery.ReadScope
	recorded          bool
	failedDiscoveries map[string]map[string][]readCause
	unprovenCauses    map[mergeRow]readCause
	ciCauses          map[string][]readCause
	mergeCauses       map[[3]string][]readCause
	completionMark    uint64
	answeredElsewhere map[[2]string]bool
	eventsArrive      *bool
	headProofs        map[headProof]struct{}
	storedPredicates  map[storedHeadScope][]delivery.StoredHead
	historyCauses     map[historyRowKey]readCause
}

type applyKey struct {
	issue, repo, branch string
}

type comparisonKey struct {
	issue, when, branches, repo string
}

const noCommitNamed = ""

type comparison struct {
	bases               []model.CheckBasis
	branchMerge         mergeAnswer
	linked              []model.CheckBasis
	reason              string
	unread              string
	ruledOutOn          string
	mergeUnread         string
	subjects            []headSubject
	unordered           bool
	headReadErr         error
	ci                  map[ciHeadKey]*model.CheckCI
	headBases           []headSubject
	unproven            map[basisKey]delivery.EarlierRead
	unprovenNonSubjects map[string]bool
	live                bool
	program             string
	deploy              *displaymodel.CheckDeploy
	deployHolds         model.ResultCommitStands
	deployReason        string
	causes              []readCause
}

func (c comparison) served() []model.CheckBasis {
	if len(c.linked) == 0 {
		return c.bases
	}
	return slices.Concat(c.bases, c.linked)
}

func (c comparison) namedCommit() (model.CheckBasis, bool) {
	if len(c.bases) == 1 && c.bases[0].Kind == model.CheckBasisNamed {
		return c.bases[0], true
	}
	return model.CheckBasis{}, false
}

type headSubject struct {
	basis model.CheckBasis
	repo  string
}

type storedHeadScope struct {
	issue, repo, commit string
}

func noBases(reason string) comparison {
	return comparison{bases: []model.CheckBasis{}, reason: reason}
}

type repositoryAnswer struct {
	repo  *string
	cause *readCause
}

type defaultBranchAnswer struct {
	branch string
	read   delivery.RepositoryRead
	err    error
}

func (a defaultBranchAnswer) cause(repo string) readCause {
	err := a.err
	if err == nil && a.read == delivery.RepositoryUnseen {
		err = errRepositoryUnseen
	}
	return readCause{key: causeKey{dependency: dependencyDefaultBranch, repo: repo}, err: cmp.Or(err, errRepositoryReadFailed)}
}

type comparedBranchCommit struct {
	answer delivery.BranchAnswer
	stored delivery.StoredBranchObservation
	cause  *readCause
}

type readOnlyCheckDiscoveryKey struct{}

func newComparisonReader(ctx context.Context, s *server, at string, repos map[string]repositoryAnswer, log *slog.Logger) *comparisonReader {
	reader := &comparisonReader{
		server: s, log: log, readOnly: ctx.Value(readOnlyCheckDiscoveryKey{}) == true || readOnlyCredential(ctx) != nil,
		at: at, repos: repos,
		defaults:         map[string]defaultBranchAnswer{},
		bases:            map[comparisonKey]comparison{},
		issueHeads:       map[string][]delivery.AttributedHead{},
		docs:             map[string]checkapply.Doc{},
		applying:         map[applyKey][]string{},
		linkedBases:      map[[3]string]comparison{},
		linkedMerges:     map[string]linkedMergesAnswer{},
		mergeSets:        map[[2]string]mergeSet{},
		afterMerges:      map[[2]string]afterMergeSelection{},
		landingSets:      map[[2]string]mergeSet{},
		merges:           map[[3]string]mergeAnswer{},
		mergeCauses:      map[[3]string][]readCause{},
		holdAnswers:      map[[3]string]heldAnswer[delivery.HoldAnswer]{},
		readThroughs:     map[[3]string]struct{}{},
		commits:          map[[3]string]comparedBranchCommit{},
		fills:            &mergeTimeFills{log: log},
		askedPulls:       map[[2]string][]readCause{},
		spellings:        map[string]string{},
		unprovenCauses:   map[mergeRow]readCause{},
		ciCauses:         map[string][]readCause{},
		headProofs:       map[headProof]struct{}{},
		storedPredicates: map[storedHeadScope][]delivery.StoredHead{},
		historyCauses:    map[historyRowKey]readCause{},
		completionMark:   s.commitPulls.Completions(),
	}
	reader.messages.Writer, reader.messages.Logger = !reader.readOnly, log
	reader.fills.readOnly, reader.fills.answers, reader.fills.messages = reader.readOnly, &reader.answers, &reader.messages
	return reader
}

const noMergedBranch = ""

const noDefaultBranchNamed = ""

func (c *comparisonReader) answer(ctx context.Context, check *displaymodel.CheckBlock) error {
	var err error
	causes := c.capture(func() {
		if repo, answered := c.repositoryOf(ctx, check.IssueKey); answered && repo != nil {
			check.Repo = *repo
		}
		compared := c.comparedWith(ctx, *check)
		compared.ci = c.headCI[check.BlockID]
		for _, subject := range compared.subjects {
			if compared.unprovenAt(subject.repo, subject.basis) {
				c.met(c.unprovenCause(subject.repo, *subject.basis.PullRequest, compared.unprovenRead(subject.repo, subject.basis)))
			}
		}
		check.ComparedWith = compared.served()
		check.ComparedNothing = compared.reason
		c.prefetchDefaultBranch(ctx, *check, compared)
		if err = c.words.annotate(ctx, c.server.deps.Store.Pool, check); err != nil {
			return
		}
		for index := range check.Results {
			result := &check.Results[index]
			stands := c.commitStands(ctx, *check, compared, *result)
			result.CommitStands = &stands
			if result.Verdict == "pass" && stands.Answer == model.CommitUnknown && stands.Reason == model.ReasonReadFailed &&
				compared.unread == "" && compared.mergeUnread == "" {
				if basis, repo := c.resultBasisAt(ctx, check.IssueKey, compared, *result); basis != nil &&
					compared.unprovenNonSubject(repo, *basis) && !c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
					if compared.unprovenNonSubjects == nil {
						compared.unprovenNonSubjects = map[string]bool{}
					}
					compared.unprovenNonSubjects[result.ID] = true
				}
			}
		}
		markNotCounted(check, compared)
		check.PassStands = passStandsOf(*check, compared)
	})
	if err != nil {
		return err
	}
	if restsOnNotKnownRead(*check) {
		c.serve(slices.Concat(causes, c.ciCauses[check.BlockID]), check.BlockID)
	}
	return nil
}

func (c *comparisonReader) prefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison) {
	c.branchFetches = nil
	if c.at != noCommitNamed || check.When == docs.CheckWhenBeforeMerge || compared.reason != "" ||
		compared.unread != "" || compared.mergeUnread != "" ||
		len(compared.bases) != 1 || compared.branchMerge.state == mergeAbsent {
		return
	}
	own := c.repos[check.IssueKey]
	if own.cause != nil || own.repo == nil {
		return
	}
	repo := *own.repo
	basis := compared.bases[0]
	if named := c.defaults[repo]; basis.Repo != "" || named.read != delivery.RepositoryReadable || named.branch != basis.Branch {
		return
	}
	var keys [][3]string
	planned := map[[3]string]bool{}
	for _, result := range check.Results {
		key := [3]string{repo, basis.Branch, result.CommitSHA}
		if result.CommitRepo != nil || planned[key] {
			continue
		}
		if _, answered := c.commits[key]; answered {
			continue
		}
		planned[key] = true
		keys = append(keys, key)
	}
	if len(keys) < 2 {
		return
	}
	var carry *delivery.BranchCarry
	if c.readOnly {
		carry = &c.carried
	}
	reads := make([]*delivery.BranchComparison, len(keys))
	fetchSideBySide(ctx, c.server.callSlots(), len(keys), nil, func(fetchCtx context.Context, index int) {
		key := keys[index]
		reads[index] = c.server.branches.PrefetchDefaultBranchCommit(
			fetchCtx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(),
			c.answers, carry, key[0], key[1], key[2], c.server.resultsNow())
	}, nil)
	c.branchFetches = make(map[[3]string]*delivery.BranchComparison, len(keys))
	for index, key := range keys {
		if reads[index] != nil {
			c.branchFetches[key] = reads[index]
		}
	}
}

func fetchSideBySide(ctx context.Context, limit, count int, refused func(index int) bool, fetch func(ctx context.Context, index int), ended func(index int)) {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(limit)
	next := 0
	for ; next < count && groupCtx.Err() == nil; next++ {
		index := next
		group.Go(func() error {
			if ended != nil {
				defer ended(index)
			}
			if refused != nil && refused(index) {
				return nil
			}
			if fetchCtx, err := poolguard.ForConcurrentRead(groupCtx); err == nil && fetchCtx.Err() == nil {
				fetch(fetchCtx, index)
			}
			return nil
		})
	}
	for ; ended != nil && next < count; next++ {
		ended(next)
	}
	_ = group.Wait()
}

func (c *comparisonReader) comparedWith(ctx context.Context, check displaymodel.CheckBlock) comparison {
	if c.at != noCommitNamed {
		return comparison{bases: []model.CheckBasis{{Kind: model.CheckBasisNamed, Commit: c.at}}}
	}
	scope := ciRepoScope(check)
	key := comparisonKeyFor(check, scope)
	for {
		if c.headGeneration != c.fills.generation {
			c.clearHeadComparisons()
		}
		generation := c.fills.generation
		compared, held := c.bases[key]
		if held {
			c.met(compared.causes...)
		} else {
			causes := c.capture(func() {
				if check.When == docs.CheckWhenBeforeMerge {
					compared = c.headBases(ctx, check, scope)
				} else {
					compared = c.branchBases(ctx, check)
				}
			})
			compared.causes = causes
		}
		answer := c.withLiveDeploy(ctx, check, compared)
		if generation != c.fills.generation {
			continue
		}
		c.bases[key] = compared
		return answer
	}
}

func (c *comparisonReader) clearHeadComparisons() {
	clear(c.bases)
	clear(c.issueHeads)
	clear(c.linkedBases)
	clear(c.linkedMerges)
	clear(c.mergeSets)
	clear(c.afterMerges)
	clear(c.landingSets)
	clear(c.merges)
	clear(c.mergeCauses)
	c.headGeneration = c.fills.generation
}

func (c *comparisonReader) branchBases(ctx context.Context, check displaymodel.CheckBlock) comparison {
	repo, answered := c.repositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return noBases(c.nothingReason(ctx, check.IssueKey))
	}
	if scope := ciRepoScope(check); scope != "" {
		if _, _, err := refs.SplitGitHubRepo(scope); err != nil {
			return noBases(model.ReasonNoPullRequestOrBranch)
		}
		if !strings.EqualFold(scope, *repo) {
			return c.linkedBranchBases(ctx, check, scope)
		}
		return c.repositoryBranchBases(ctx, check, *repo, false)
	}
	if check.When == checkWhenAfterMerge {
		return c.afterMergeBases(ctx, check, *repo)
	}
	own := c.mergesIn(ctx, check.IssueKey, *repo, false)
	linked := c.linkedMergeCandidates(ctx, check.IssueKey)
	if !own.read || len(own.pulls) == 0 && !linked.read || c.mergedNotKnown(own, linked.repos) {
		compared := noBases(model.ReasonReadFailed)
		if c.discoveryFailedFor(check.IssueKey, "") {
			compared.mergeUnread = model.ReasonReadFailed
		}
		return compared
	}
	merged := len(own.pulls) > 0 || len(linked.repos) > 0
	missed := !merged && c.discoveryFailedFor(check.IssueKey, "")
	compared := c.branchesIn(ctx, check, *repo, false, merged)
	if len(compared.bases) == 0 {
		compared = noBases(c.nothingReason(ctx, check.IssueKey))
	} else {
		for _, repo := range linked.repos {
			compared.linked = append(compared.linked, c.linkedBranchBases(ctx, check, repo).bases...)
		}
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	return compared
}

func (c *comparisonReader) afterMergeBases(ctx context.Context, check displaymodel.CheckBlock, repo string) comparison {
	own := c.afterMergeIn(ctx, check.IssueKey, repo, false)
	if own.storeFailed {
		return noBases(model.ReasonReadFailed)
	}
	compared := own.comparison()
	known, unread := own.merge.state == mergeHeld, own.unread
	linked := c.linkedMergeCandidates(ctx, check.IssueKey)
	for _, name := range linked.repos {
		branch := c.linkedBranchBases(ctx, check, name)
		known = known || branch.branchMerge.state == mergeHeld
		compared.linked = append(compared.linked, branch.bases...)
		if branch.reason == model.ReasonReadFailed || unread == "" && branch.reason == model.ReasonRepositoryUnreadable {
			unread = branch.reason
		}
	}
	if !known && !linked.read {
		return noBases(model.ReasonReadFailed)
	}
	missed := !known && c.discoveryFailedFor(check.IssueKey, "")
	if len(compared.bases) == 0 && len(compared.linked) == 0 {
		reason := cmp.Or(unread, model.ReasonNotMerged)
		if missed {
			reason = model.ReasonReadFailed
		}
		compared.reason = reason
	} else {
		compared.reason = ""
		if own.merge.state == mergeAbsent {
			branch, read := c.defaultBranchIn(ctx, repo)
			if branch != noDefaultBranchNamed {
				compared.bases = branchComparison(branch, own.merge).bases
				compared.branchMerge = own.merge
			} else {
				compared.unread = branchReadReason(read)
			}
		} else {
			compared.unread = own.unread
		}
		if c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
			compared.unread = model.ReasonReadFailed
		}
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	return compared
}

func (selection afterMergeSelection) comparison() comparison {
	if selection.branch == noDefaultBranchNamed || selection.merge.state == mergeAbsent {
		compared := noBases(cmp.Or(selection.unread, model.ReasonNotMerged))
		compared.ruledOutOn = selection.uncertainOn
		return compared
	}
	return branchComparison(selection.branch, selection.merge)
}

func (c *comparisonReader) repositoryBranchBases(ctx context.Context, check displaymodel.CheckBlock, repo string, linked bool) comparison {
	if check.When == checkWhenAfterMerge {
		selection := c.afterMergeIn(ctx, check.IssueKey, repo, linked)
		compared := selection.comparison()
		if c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
			if len(compared.bases) == 0 {
				compared.reason = model.ReasonReadFailed
			} else {
				compared.unread = model.ReasonReadFailed
			}
			if selection.merge.state != mergeHeld {
				compared.mergeUnread = model.ReasonReadFailed
			}
		}
		return compared
	}
	set := c.mergesIn(ctx, check.IssueKey, repo, linked)
	if !set.read || c.mergedNotKnown(set, nil) {
		compared := noBases(model.ReasonReadFailed)
		if c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
			compared.mergeUnread = model.ReasonReadFailed
		}
		return compared
	}
	merged := len(set.pulls) > 0
	missed := !merged && c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo))
	compared := c.branchesIn(ctx, check, repo, linked, merged)
	if len(compared.bases) == 0 && compared.reason == "" {
		compared = noBases(c.branchNothingReason(ctx, repo))
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	return compared
}

func (c *comparisonReader) branchesIn(ctx context.Context, check displaymodel.CheckBlock, repo string, linked, merged bool) comparison {
	set := c.mergesIn(ctx, check.IssueKey, repo, linked)
	if !set.read {
		return noBases(model.ReasonReadFailed)
	}
	defaultBranch, _ := c.defaultBranchIn(ctx, repo)
	if defaultBranch == noDefaultBranchNamed {
		c.metUnproven(c.unprovenMerges(set.pulls))
		return comparison{}
	}
	missed := merged && c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo))
	merge := mergeAnswer{state: mergeAbsent}
	switch {
	case !merged:
		merge.state = mergeNotAsked
	case len(set.pulls) == 0:
	default:
		merge = c.mergeOn(ctx, check.IssueKey, repo, defaultBranch, linked)
	}
	compared := branchComparison(defaultBranch, merge)
	if linked {
		compared.bases[0].Repo = repo
	}
	if missed {
		compared.unread = model.ReasonReadFailed
	}
	return compared
}

func branchComparison(branch string, merge mergeAnswer) comparison {
	return comparison{
		bases:       []model.CheckBasis{{Kind: model.CheckBasisBranch, Branch: branch, MergeCommit: merge.commit}},
		branchMerge: merge,
	}
}

func (c *comparisonReader) nothingReason(ctx context.Context, issueKey string) string {
	repo, answered := c.repositoryOf(ctx, issueKey)
	if !answered {
		return model.ReasonReadFailed
	}
	if repo == nil {
		return model.ReasonNoPullRequestOrBranch
	}
	return c.branchNothingReason(ctx, *repo)
}

func (c *comparisonReader) branchNothingReason(ctx context.Context, repo string) string {
	_, read := c.defaultBranchIn(ctx, repo)
	return branchReadReason(read)
}

func branchReadReason(read delivery.RepositoryRead) string {
	switch read {
	case delivery.RepositoryUnseen:
		return model.ReasonRepositoryUnreadable
	case delivery.RepositoryReadFailed:
		return model.ReasonReadFailed
	}
	return model.ReasonNoPullRequestOrBranch
}

func (c *comparisonReader) learn(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != noCommitNamed {
		return
	}
	c.learnDocs(checks)
	if c.server.deps.resultsGitHub() != nil {
		c.readAnsweredElsewhere(ctx, checks)
	}
	c.resolveUnproven(ctx, checks)
	fetches := c.prefetchCommitPulls(ctx, checks)
	defer func() {
		fetches.wait()
		c.server.commitPullFlights.leave(fetches.reads)
	}()
	if c.server.resultsPrefetched != nil {
		c.server.resultsPrefetched()
	}
	if len(fetches.reads) > 0 {
		c.clearHeadComparisons()
	}
	learned := false
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if basis, _ := c.resultBasisAt(ctx, check.IssueKey, compared, result); basis != nil {
				continue
			}
			key := c.readThroughKey(ctx, result)
			if _, asked := c.readThroughs[key]; asked {
				continue
			}
			c.readThroughs[key] = struct{}{}
			if ctx.Err() == nil && c.readThroughHead(ctx, result, fetches) {
				learned = true
			}
		}
	}
	if learned {
		c.clearHeadComparisons()
	}
	fetches.wait()
	if ctx.Err() != nil {
		c.keepFetched(ctx, fetches.reads)
	}
	c.sweepAnswered(ctx)
}

func (c *comparisonReader) sweepAnswered(ctx context.Context) {
	if !c.recorded {
		return
	}
	sweeping, cancel := c.server.clock().WithTimeout(context.WithoutCancel(ctx), recordAnsweredBound)
	defer cancel()
	if err := delivery.SweepCommitPullReads(sweeping, c.server.deps.Store.Pool, c.server.resultsNow()); err != nil {
		c.log.Warn("dispatch: sweep the expired records of result commits' answered reads", "error", err)
	}
}

func (c *comparisonReader) learnDocs(checks []displaymodel.CheckBlock) {
	grouped := make(map[string][]checkapply.Check)
	converted := checkapplyChecks(checks)
	for i, check := range checks {
		grouped[check.IssueKey] = append(grouped[check.IssueKey], converted[i])
	}
	for issue, blocks := range grouped {
		c.docs[issue] = checkapply.DocOf(blocks)
	}
}

func (c *comparisonReader) appliesTo(issueKey, repo, branch string) []string {
	key := applyKey{issue: issueKey, repo: strings.ToLower(repo), branch: branch}
	if checks, ok := c.applying[key]; ok {
		return checks
	}
	checks := checkapply.ChecksForPR(c.docs[issueKey], repo, branch)
	c.applying[key] = checks
	return checks
}

const keepFetchedBound = 30 * time.Second

func (c *comparisonReader) keepFetched(ctx context.Context, reads map[[2]string]*commitPullRead) {
	if c.readOnly || len(reads) == 0 {
		return
	}
	keeping, cancel := c.server.clock().WithTimeout(context.WithoutCancel(ctx), keepFetchedBound)
	defer cancel()
	pairs := slices.SortedFunc(maps.Keys(reads), func(a, b [2]string) int {
		return cmp.Compare(reads[a].order, reads[b].order)
	})
	for _, pair := range pairs {
		read := reads[pair]
		if _, asked := c.askedPulls[pair]; asked || !read.whole {
			continue
		}
		if keeping.Err() != nil {
			return
		}
		heads, err := c.headStoredAt(keeping, pair[0], pair[1], read.issue)
		if err != nil || (len(heads) > 0 && !slices.ContainsFunc(heads, storedUnattributed)) {
			continue
		}
		claimed := c.server.resultsNow()
		if !c.server.commitPulls.Claim(pair[0], pair[1], claimed) {
			continue
		}
		if c.storeClaimed(keeping, keeping, pair[0], pair[1], read.issue, claimed, *read).cancelled {
			return
		}
	}
}

func (c *comparisonReader) readThroughKey(ctx context.Context, result displaymodel.CheckResult) [3]string {
	return [3]string{result.CheckIssueKey, c.commitRepositoryName(ctx, result.CheckIssueKey, result.CommitRepo), result.CommitSHA}
}

type commitPullRead struct {
	repo, sha, issue string
	order            int
	landed           chan struct{}
	pulls            delivery.CommitPulls
	err              error
	fetched, whole   bool
	joinOnly         bool
	flight           *commitPullFlight
	leader           delivery.EarlierRead
	earlier          map[pullHistoryKey]delivery.EarlierRead
}

type commitPullFetches struct {
	reads map[[2]string]*commitPullRead
	done  chan struct{}
}

func (f commitPullFetches) landed(ctx context.Context, pair [2]string) (commitPullRead, bool) {
	read, planned := f.reads[pair]
	if !planned {
		return commitPullRead{}, true
	}
	select {
	case <-read.landed:
		return *read, true
	case <-ctx.Done():
		return commitPullRead{}, false
	}
}

func (f commitPullFetches) wait() {
	if f.done != nil {
		<-f.done
	}
}

func (c *comparisonReader) prefetchCommitPulls(ctx context.Context, checks []displaymodel.CheckBlock) commitPullFetches {
	if c.server.deps.resultsGitHub() == nil {
		return commitPullFetches{}
	}
	var candidates []commitPullRead
	planned := map[[2]string]bool{}
	walked := map[[3]string]bool{}
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if basis, _ := c.resultBasisAt(ctx, check.IssueKey, compared, result); basis != nil {
				continue
			}
			walk := c.readThroughKey(ctx, result)
			if walked[walk] {
				continue
			}
			walked[walk] = true
			repo, read := c.readThroughRepository(ctx, result)
			key := [2]string{repo, result.CommitSHA}
			if read != delivery.RepositoryReadable || planned[key] {
				continue
			}
			planned[key] = true
			refused := c.server.commitPulls.Refuses(repo, result.CommitSHA, c.server.resultsNow())
			if refused && !c.server.commitPullFlights.stands(key) || c.answeredElsewhereHolds(repo, result.CommitSHA) {
				continue
			}
			candidates = append(candidates, commitPullRead{repo: repo, sha: result.CommitSHA, issue: result.CheckIssueKey, joinOnly: refused})
		}
	}
	stored := c.plannedHeads(ctx, candidates)
	var reads []commitPullRead
	for _, read := range candidates {
		heads, answered := stored[[2]string{read.repo, read.issue}]
		if answered && (len(heads[read.sha]) == 0 || slices.ContainsFunc(heads[read.sha], storedUnattributed)) {
			read.order, read.landed = len(reads), make(chan struct{})
			reads = append(reads, read)
		}
	}
	if len(reads) == 0 {
		return commitPullFetches{}
	}
	fetches := commitPullFetches{reads: make(map[[2]string]*commitPullRead, len(reads)), done: make(chan struct{})}
	for index := range reads {
		fetches.reads[[2]string{reads[index].repo, reads[index].sha}] = &reads[index]
	}
	hook := c.server.resultsFetchRefused
	refused := func(index int) bool {
		return ctx.Err() != nil || hook != nil && hook(reads[index].repo, reads[index].sha)
	}
	fetching, end := poolguard.ForConcurrentWorker(ctx), context.CancelFunc(func() {})
	if !c.readOnly {
		fetching, end = c.server.clock().WithTimeout(context.WithoutCancel(fetching), c.server.gitHubDeadline()+keepFetchedBound)
	}
	answers := c.answers.Clone()
	go func() {
		defer close(fetches.done)
		defer end()
		fetchSideBySide(fetching, c.server.callSlots(), len(reads), refused, func(fetchCtx context.Context, index int) {
			c.fetchPair(ctx, fetchCtx, &reads[index], answers)
		}, func(index int) {
			if flight := reads[index].flight; flight != nil {
				close(flight.landed)
			}
			close(reads[index].landed)
		})
	}()
	return fetches
}

func (c *comparisonReader) plannedHeads(ctx context.Context, reads []commitPullRead) map[[2]string]map[string][]delivery.StoredHead {
	var groups [][2]string
	commits := map[[2]string][]string{}
	for _, read := range reads {
		group := [2]string{read.repo, read.issue}
		if _, held := commits[group]; !held {
			groups = append(groups, group)
		}
		commits[group] = append(commits[group], read.sha)
	}
	stored := make(map[[2]string]map[string][]delivery.StoredHead, len(groups))
	for _, group := range groups {
		heads, err := delivery.HeadsStoredAt(ctx, c.server.deps.Store.Pool, group[0], commits[group], group[1], c.answers)
		if err != nil {
			continue
		}
		stored[group] = heads
	}
	return stored
}

func (c *comparisonReader) readAnsweredElsewhere(ctx context.Context, checks []displaymodel.CheckBlock) {
	var shas []string
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		for _, result := range check.Results {
			shas = append(shas, result.CommitSHA)
		}
	}
	if len(shas) == 0 {
		return
	}
	slices.Sort(shas)
	answered, err := delivery.AnsweredCommitPulls(ctx, c.server.deps.Store.Pool, slices.Compact(shas), c.server.resultsNow())
	if err != nil {
		c.log.Warn("dispatch: read which result commits' pull requests a read of any process stored", "error", err)
		return
	}
	c.answeredElsewhere = answered
}

func (c *comparisonReader) answeredElsewhereHolds(repo, sha string) bool {
	held, answered := c.answeredElsewhere[[2]string{strings.ToLower(repo), sha}]
	if !answered {
		return false
	}
	return !held || !c.server.branches.RepositoryFacts(c.branchCarry(), repo).Renamed
}

func (c *comparisonReader) branchCarry() *delivery.BranchCarry {
	if c.readOnly {
		return &c.carried
	}
	return nil
}

func (c *comparisonReader) commitStands(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	scope, valid := checkapply.RepoScope(check.CIRepo)
	if !valid {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if scope != "" {
		repo := c.commitRepositoryName(ctx, check.IssueKey, result.CommitRepo)
		if repo == "" {
			own, answered := c.repositoryOf(ctx, check.IssueKey)
			if !answered {
				return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
			}
			if own != nil {
				repo = *own
			}
		}
		if !strings.EqualFold(scope, repo) {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}
		}
	}
	if basis, repo := c.resultBasisAt(ctx, check.IssueKey, compared, result); basis != nil {
		if compared.unprovenAt(repo, *basis) {
			c.met(c.unprovenCause(repo, *basis.PullRequest, compared.unprovenRead(repo, *basis)))
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
		}
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}
	}
	if compared.unread == "" && compared.mergeUnread == "" && compared.reason == model.ReasonReadFailed {
		if own, answered := c.repositoryOf(ctx, check.IssueKey); answered && own != nil &&
			c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo).linked == "" &&
			c.rulesOutOnBranch(ctx, check.IssueKey, *own, compared, result.CommitSHA) {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}
		}
	}
	if compared.unread == "" && compared.mergeUnread == "" {
		switch compared.reason {
		case model.ReasonNoPullRequestOrBranch, model.ReasonNotMerged, model.ReasonNoPullRequestOnBranches:
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}
		case model.ReasonRepositoryUnreadable, model.ReasonReadFailed:
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason}
		}
	}
	if c.at != noCommitNamed {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if check.When == docs.CheckWhenBeforeMerge || compared.mergeUnread != "" {
		owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo)
		if owner.linked != "" && owner.read == delivery.RepositoryUnseen {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonRepositoryUnreadable, Repo: owner.named}
		}
		if unread := cmp.Or(compared.mergeUnread, compared.unread); unread != "" {
			stands := model.ResultCommitStands{Answer: model.CommitUnknown, Reason: unread}
			if owner.linked != "" && c.discoveryFailedFor(check.IssueKey, strings.ToLower(owner.linked)) {
				stands.Repo = owner.named
			}
			return stands
		}
		if owner.linked != "" {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.named}
		}
		if reason := c.nothingReason(ctx, check.IssueKey); reason != model.ReasonNoPullRequestOrBranch {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason}
		}
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	return c.onNamedBranch(ctx, check, compared, result)
}

func basisAt(bases []model.CheckBasis, sha string) *model.CheckBasis {
	for _, basis := range bases {
		if basis.Commit == sha {
			found := basis
			return &found
		}
	}
	return nil
}

func (c *comparisonReader) resultBasisAt(ctx context.Context, issueKey string, compared comparison, result displaymodel.CheckResult) (*model.CheckBasis, string) {
	found := basisAt(compared.bases, result.CommitSHA)
	if found == nil || found.Kind == model.CheckBasisNamed {
		return found, ""
	}
	repo := c.commitRepositoryName(ctx, issueKey, result.CommitRepo)
	if own, answered := c.repositoryOf(ctx, issueKey); repo == "" && answered && own != nil {
		repo = *own
	}
	var matching []headSubject
	for _, candidate := range compared.headBases {
		if candidate.basis.Commit == result.CommitSHA && (repo == "" || strings.EqualFold(candidate.repo, repo)) {
			matching = append(matching, candidate)
		}
	}
	slices.SortFunc(matching, func(a, b headSubject) int {
		if aUnproven, bUnproven := compared.unprovenAt(a.repo, a.basis), compared.unprovenAt(b.repo, b.basis); aUnproven != bUnproven {
			if aUnproven {
				return 1
			}
			return -1
		}
		if aSubject, bSubject := !compared.unprovenNonSubject(a.repo, a.basis), !compared.unprovenNonSubject(b.repo, b.basis); aSubject != bSubject {
			if aSubject {
				return -1
			}
			return 1
		}
		if byRepo := strings.Compare(strings.ToLower(a.repo), strings.ToLower(b.repo)); byRepo != 0 {
			return byRepo
		}
		return *a.basis.PullRequest - *b.basis.PullRequest
	})
	if len(matching) == 0 {
		return nil, ""
	}
	return &matching[0].basis, matching[0].repo
}

func (c *comparisonReader) onNamedBranch(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	repo, answered := c.repositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
	}
	walked, named, rowNamed := *repo, "", false
	if owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo); owner.linked != "" {
		namesRepository := func(basis model.CheckBasis) bool {
			return strings.EqualFold(basis.Repo, owner.named)
		}
		rowNamed = !slices.ContainsFunc(compared.bases, namesRepository) &&
			!slices.ContainsFunc(compared.linked, namesRepository)
		compared = c.linkedBranchBases(ctx, check, owner.linked)
		if len(compared.bases) == 0 {
			if compared.reason == model.ReasonNotMerged ||
				c.rulesOutOnBranch(ctx, check.IssueKey, owner.linked, compared, result.CommitSHA) {
				return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.named}
			}
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason, Repo: owner.named}
		}
		walked, named = owner.linked, owner.named
	}
	if compared.unread != "" {
		if c.rulesOutOnBranch(ctx, check.IssueKey, walked, compared, result.CommitSHA) {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
		}
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.unread, Repo: named}
	}
	merge := compared.branchMerge
	if len(compared.bases) == 0 || merge.state == mergeAbsent {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
	}
	defaultBranch, read := c.defaultBranchIn(ctx, walked)
	basis := compared.bases[0]
	answer := c.onBranch(ctx, walked, basis.Branch, result.CommitSHA)
	if check.When == checkWhenAfterMerge && read == delivery.RepositoryUnseen &&
		answer == delivery.BranchUnknown && merge.state != mergeUnknown {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonRepositoryUnreadable, Repo: named}
	}
	if answer == delivery.BranchCarries {
		switch merge.state {
		case mergeUnknown:
			answer = delivery.BranchUnknown
		case mergeHeld:
			switch c.holds(ctx, walked, result.CommitSHA, merge.commit) {
			case delivery.DoesNotHold:
				answer = delivery.BranchDoesNotCarry
			case delivery.HoldUnknown:
				answer = delivery.BranchUnknown
			}
		}
		if answer == delivery.BranchCarries {
			if rowNamed {
				basis.Repo = named
			}
			return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &basis}
		}
	}
	if answer == delivery.BranchUnknown || answer == delivery.BranchUnseen || defaultBranch == noDefaultBranchNamed {
		reason := model.ReasonReadFailed
		if read == delivery.RepositoryUnseen && answer != delivery.BranchUnknown {
			reason = model.ReasonRepositoryUnreadable
		}
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason, Repo: named}
	}
	return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
}

func (c *comparisonReader) rulesOutOnBranch(ctx context.Context, issue, repo string, compared comparison, sha string) bool {
	return compared.ruledOutOn != "" && !c.discoveryFailedFor(issue, strings.ToLower(repo)) &&
		c.onBranch(ctx, repo, compared.ruledOutOn, sha) == delivery.BranchDoesNotCarry
}

func (c *comparisonReader) readThroughHead(ctx context.Context, result displaymodel.CheckResult, fetches commitPullFetches) bool {
	if c.server.deps.resultsGitHub() == nil {
		return false
	}
	issue, sha := result.CheckIssueKey, result.CommitSHA
	repo, read := c.readThroughRepository(ctx, result)
	switch read {
	case delivery.RepositoryReadFailed:
		c.discoveryFailed(issue, repo, c.defaults[repo].cause(repo))
		return true
	case delivery.RepositoryUnseen:
		return false
	}
	if c.server.resultsReadingThrough != nil {
		c.server.resultsReadingThrough(ctx, repo, sha)
	}
	pair := [2]string{repo, sha}
	planned, landed := fetches.landed(ctx, pair)
	if !landed {
		return false
	}
	heads, err := c.headStoredAt(ctx, repo, sha, issue)
	unattributed := c.unattributedCauses(ctx, sha, heads)
	switch {
	case err != nil:
		c.discoveryFailed(issue, repo, storedHeadsCause(repo, sha, err))
		return true
	case len(heads) > 0 && len(unattributed) == 0:
		return true
	}
	if failed, asked := c.askedPulls[pair]; asked {
		if len(failed) == 0 {
			failed = unattributed
		}
		if len(failed) > 0 {
			c.discoveryFailed(issue, repo, failed...)
			return true
		}
		return false
	}
	if c.server.resultsClaiming != nil {
		c.server.resultsClaiming(ctx, repo, sha)
	}
	discovered := c.discover(ctx, repo, sha, issue, planned)
	if discovered.cancelled {
		return false
	}
	c.askedPulls[pair] = discovered.causes
	causes := discovered.causes
	if len(unattributed) > 0 || discovered.recheck {
		heads, err := c.headStoredAt(ctx, repo, sha, issue)
		stillUnattributed := c.unattributedCauses(ctx, sha, heads)
		switch {
		case err != nil:
			causes = append(causes, storedHeadsCause(repo, sha, err))
			causes = append(causes, discovered.incomplete...)
		case len(stillUnattributed) > 0:
			causes = append(causes, reconcileIncompleteCauses(sha, stillUnattributed, discovered.incomplete)...)
		}
	}
	if len(causes) > 0 {
		c.discoveryFailed(issue, repo, causes...)
	}
	return discovered.learned || len(causes) > 0
}

type commitDiscovery struct {
	learned, cancelled, recheck bool
	causes, incomplete          []readCause
}

func (c *comparisonReader) discover(ctx context.Context, repo, sha, issue string, read commitPullRead) commitDiscovery {
	if c.answeredElsewhereHolds(repo, sha) {
		return commitDiscovery{}
	}
	now := c.server.resultsNow()
	if !c.readOnly && c.server.commitPulls.Claim(repo, sha, now) {
		if c.server.resultsClaimed != nil {
			c.server.resultsClaimed(ctx, repo, sha)
		}
		return c.storeClaimed(ctx, nil, repo, sha, issue, now, read)
	}
	switch c.server.commitPulls.Held(repo, sha, now) {
	case delivery.CommitPullCompleted:
		if !c.server.commitPulls.CompletedSince(repo, sha, now, c.completionMark) {
			return commitDiscovery{}
		}
		return commitDiscovery{learned: true, recheck: true}
	case delivery.CommitPullFailed:
		failed, _ := c.server.commitPulls.FailedBy(repo, sha, now)
		if read.fetched {
			return c.answerAlone(ctx, repo, sha, issue, now, read)
		}
		return commitDiscovery{causes: []readCause{{key: causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha}, err: earlierReadErr(errClaimFailed, failed)}}}
	}
	return c.answerAlone(ctx, repo, sha, issue, now, read)
}

func (c *comparisonReader) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		pulls, err := c.server.deps.Attributor.ReadCommitPulls(
			ctx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), &c.messages, c.answers, repo, sha, now)
		c.rememberHistoryCauses(pulls, nil)
		return pulls, err
	}
	for index := range read.pulls.Heads {
		if read.pulls.Heads[index].CheckedAt != nil {
			read.pulls.Heads[index].CheckedAt = &now
		}
	}
	c.rememberHistoryCauses(read.pulls, read.earlier)
	return read.pulls, read.err
}

func (c *comparisonReader) rememberHistoryCauses(pulls delivery.CommitPulls, earlier map[pullHistoryKey]delivery.EarlierRead) {
	for _, head := range pulls.Heads {
		if !head.AttributionComplete {
			c.historyCauses[historyRowKey{repo: strings.ToLower(head.Repo), number: head.Number, head: head.HeadSHA}] = c.pullHistoryCause(head, earlier)
		}
	}
}

func (c *comparisonReader) storeClaimed(ctx, recordOn context.Context, repo, sha, issue string, claimed time.Time, read commitPullRead) commitDiscovery {
	claims := &c.server.commitPulls
	pulls, readErr := c.pullsOf(ctx, repo, sha, claimed, read)
	if ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	written, storeErr := delivery.StoreCommitPulls(ctx, c.server.deps.Store.Pool, c.server.deps.Events, pulls, &c.scope)
	if storeErr != nil && ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	if storeErr == nil && c.server.resultsStored != nil {
		c.server.resultsStored(ctx, repo, sha)
	}
	if readErr != nil {
		c.logFailedDiscovery(repo, sha, readErr)
	}
	causes := c.discoveryCauses(repo, sha, issue, pulls, readErr, read.earlier)
	incomplete := c.incompleteAt(sha, pulls, read.earlier)
	claimCauses := slices.Concat(causes, incomplete)
	switch {
	case storeErr != nil:
		c.log.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			"repo", repo, "commit", sha, "error", storeErr)
		if c.readOnly {
			c.answers.Add(pulls)
		}
		if len(causes) > 0 || slices.ContainsFunc(incomplete, cutByItsDeadline) {
			c.endClaim(ctx, repo, sha, claimed, claimCauses, read)
		} else {
			claims.Release(repo, sha, claimed)
		}
		if len(claimCauses) > 0 {
			stored := readCause{key: causeKey{dependency: dependencyStore, repo: repo, commit: sha}, err: storeErr}
			return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha), causes: append(causes, stored), incomplete: incomplete}
		}
		return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha), incomplete: incomplete}
	case len(causes) > 0 || slices.ContainsFunc(incomplete, cutByItsDeadline):
		c.endClaim(ctx, repo, sha, claimed, claimCauses, read)
		if len(causes) > 0 {
			return commitDiscovery{learned: written > 0, recheck: unattributedAt(pulls, sha), causes: causes, incomplete: incomplete}
		}
	case !pulls.AtHead && c.holdsUntilHeadMoves(ctx, repo, pulls):
		if _, accepted := claims.Complete(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, delivery.CommitPullHeldUntil(sha, claimed))
		}
	case written > 0 && !pulls.AtHead:
		if until, accepted := claims.Settle(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	default:
		if until, accepted := claims.Complete(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, repo, sha, until)
		}
	}
	return commitDiscovery{learned: written > 0, recheck: unattributedAt(pulls, sha), incomplete: incomplete}
}

func (c *comparisonReader) endClaim(ctx context.Context, repo, sha string, claimed time.Time, causes []readCause, read commitPullRead) {
	if cutByTheDeadline(causes) {
		c.server.commitPulls.Release(repo, sha, claimed)
		return
	}
	failed, err := read.failedMark(ctx, claimed, causes)
	c.server.commitPulls.Fail(repo, sha, claimed, failed, err)
}

func (r commitPullRead) failedMark(ctx context.Context, claimed time.Time, causes []readCause) (delivery.EarlierRead, error) {
	own := delivery.EarlierRead{By: delivery.ReadIDOf(ctx), At: claimed}
	if r.leader.By == "" || len(causes) == 0 {
		return own, causesErr(causes)
	}
	errs := make([]error, len(causes))
	for index, cause := range causes {
		var earlier *delivery.EarlierReadError
		if !errors.As(cause.err, &earlier) || earlier.Read.By != r.leader.By || !earlier.Read.At.Equal(r.leader.At) {
			return own, causesErr(causes)
		}
		errs[index] = errors.New(earlier.Read.Cause)
	}
	return r.leader, errors.Join(errs...)
}

func (c *comparisonReader) holdsUntilHeadMoves(ctx context.Context, repo string, pulls delivery.CommitPulls) bool {
	if pulls.OtherBase {
		return false
	}
	if facts := c.server.branches.RepositoryFacts(c.branchCarry(), repo); facts.Fork || facts.Renamed {
		return false
	}
	if c.eventsArrive == nil {
		arrive, err := delivery.PullRequestEventsArrive(ctx, c.server.deps.Store.Pool)
		if err != nil {
			c.log.Warn("dispatch: read whether GitHub's pull request deliveries arrive", "error", err)
			if ctx.Err() != nil {
				return false
			}
		}
		c.eventsArrive = &arrive
	}
	return *c.eventsArrive
}

const recordAnsweredBound = 5 * time.Second

func (c *comparisonReader) recordAnswered(ctx, recordOn context.Context, repo, sha string, notBefore time.Time) {
	if recordOn == nil {
		var cancel context.CancelFunc
		recordOn, cancel = c.server.clock().WithTimeout(context.WithoutCancel(ctx), recordAnsweredBound)
		defer cancel()
	}
	renamed := c.server.branches.RepositoryFacts(c.branchCarry(), repo).Renamed
	if err := delivery.RecordCommitPullAnswered(recordOn, c.server.deps.Store.Pool, repo, sha, notBefore, c.server.resultsNow(), renamed); err != nil {
		c.log.Warn("dispatch: record for every process that a result commit's pull requests are stored",
			"repo", repo, "commit", sha, "error", err)
		return
	}
	c.recorded = true
}

func (c *comparisonReader) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead) commitDiscovery {
	pulls, readErr := c.pullsOf(ctx, repo, sha, now, read)
	if ctx.Err() != nil {
		return commitDiscovery{cancelled: true}
	}
	c.answers.Add(pulls)
	learned := len(pulls.Heads) > 0
	if readErr != nil {
		c.logFailedDiscovery(repo, sha, readErr)
	}
	causes := c.discoveryCauses(repo, sha, issue, pulls, readErr, read.earlier)
	return commitDiscovery{learned: learned, recheck: unattributedAt(pulls, sha), causes: causes, incomplete: c.incompleteAt(sha, pulls, read.earlier)}
}

func unattributedAt(pulls delivery.CommitPulls, sha string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool { return incompleteHeadAt(head, sha) })
}

func incompleteHeadAt(head delivery.PullRequestHead, sha string) bool {
	return (head.State == "open" || head.State == "merged") && head.HeadSHA == sha && !head.AttributionComplete
}

func unattributedPast(head delivery.PullRequestHead, sha, issueKey string) bool {
	return (head.State == "open" || head.State == "merged") && head.HeadSHA != sha &&
		!head.AttributionComplete && (head.IssueKey == nil || *head.IssueKey != issueKey)
}

func (c *comparisonReader) discoveryCauses(repo, sha, issueKey string, pulls delivery.CommitPulls, readErr error, earlier map[pullHistoryKey]delivery.EarlierRead) []readCause {
	var causes []readCause
	if readErr != nil {
		dependency := dependencyCommitPulls
		if failedInTheStore(readErr) {
			dependency = dependencyAttributionRows
		}
		causes = append(causes, readCause{key: causeKey{dependency: dependency, repo: repo, commit: sha}, err: readErr})
	}
	for _, head := range pulls.Heads {
		if unattributedPast(head, sha, issueKey) {
			causes = append(causes, c.pullHistoryCause(head, earlier))
		}
	}
	return causes
}

func (c *comparisonReader) incompleteAt(sha string, pulls delivery.CommitPulls, earlier map[pullHistoryKey]delivery.EarlierRead) []readCause {
	var causes []readCause
	for _, head := range pulls.Heads {
		if incompleteHeadAt(head, sha) {
			causes = append(causes, c.pullHistoryCause(head, earlier))
		}
	}
	return causes
}

func (c *comparisonReader) pullHistoryCause(head delivery.PullRequestHead, earlier map[pullHistoryKey]delivery.EarlierRead) readCause {
	read := head.HistoryRead()
	repo := cmp.Or(read.Repo, head.HistoryRepository())
	return historyReadCause(repo, head.Repo, head.Number, head.HeadSHA, read.Base, read.Via, read.Err, earlier[pullHistoryOf(head)])
}

func historyReadCause(repo, rowRepo string, number int, head, base, via string, err error, earlier delivery.EarlierRead) readCause {
	if err == nil {
		err = errAttributionIncomplete
	}
	err = earlierReadErr(err, earlier)
	return readCause{key: causeKey{dependency: dependencyHistory, repo: repo, number: number, commit: head, base: base, via: via}, err: err, rowRepo: rowRepo}
}

const (
	discoveryGitHubMessage   = "dispatch: a read of the pull requests of a result's commit failed"
	discoveryDatabaseMessage = "dispatch: the database failed a read of the pull requests of a result's commit"
)

func failedInTheStore(err error) bool {
	var stored *delivery.StoreReadError
	return errors.As(err, &stored)
}

func (c *comparisonReader) logFailedDiscovery(repo, sha string, err error) {
	message := discoveryGitHubMessage
	if failedInTheStore(err) {
		message = discoveryDatabaseMessage
	}
	c.log.Info(message, "repo", repo, "commit", sha, "error", err)
}

func (c *comparisonReader) discoveryFailed(issueKey, repo string, causes ...readCause) {
	if c.failedDiscoveries == nil {
		c.failedDiscoveries = map[string]map[string][]readCause{}
	}
	repos := c.failedDiscoveries[issueKey]
	if repos == nil {
		repos = map[string][]readCause{}
		c.failedDiscoveries[issueKey] = repos
	}
	repo = strings.ToLower(repo)
	repos[repo] = append(repos[repo], causes...)
}

func (c *comparisonReader) discoveryFailedFor(issueKey, scope string) bool {
	var causes []readCause
	for repo, failed := range c.failedDiscoveries[issueKey] {
		if scope == "" || repo == scope {
			causes = append(causes, failed...)
		}
	}
	c.met(causes...)
	return len(causes) > 0
}

func (c *comparisonReader) readThroughRepository(ctx context.Context, result displaymodel.CheckResult) (string, delivery.RepositoryRead) {
	if owner := c.commitRepositoryOf(ctx, result.CheckIssueKey, result.CommitRepo); owner.linked != "" {
		return owner.linked, owner.read
	}
	repo, answered := c.repositoryOf(ctx, result.CheckIssueKey)
	if !answered || repo == nil {
		return "", delivery.RepositoryUnseen
	}
	_, read := c.defaultBranchIn(ctx, *repo)
	return *repo, read
}

func (c *comparisonReader) headStoredAt(ctx context.Context, repo, sha, issueKey string) ([]delivery.StoredHead, error) {
	heads, err := delivery.HeadStoredAt(c.server.storedHeadsReadOn(ctx, repo, sha), c.server.deps.Store.Pool, repo, sha, issueKey, c.answers)
	if err != nil {
		c.log.Warn("dispatch: read the stored pull request heads of a commit",
			"repo", repo, "commit", sha, "error", err)
	}
	if err == nil {
		c.storedPredicates[storedHeadScope{issue: issueKey, repo: strings.ToLower(repo), commit: sha}] = heads
	}
	return heads, err
}

func storedUnattributed(head delivery.StoredHead) bool {
	return head.Unattributed
}

func (c *comparisonReader) repositoryOf(ctx context.Context, issueKey string) (*string, bool) {
	answer, memoized := c.repos[issueKey]
	if !memoized {
		answer = checkIssueRepository(c.server.resultsReadOn(ctx, dependencyIssueRepository), c.server.deps.Store.Pool, issueKey)
		c.repos[issueKey] = answer
	}
	if answer.cause != nil {
		c.met(*answer.cause)
		return nil, false
	}
	return answer.repo, true
}

func (c *comparisonReader) defaultBranchIn(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	answer, memoized := c.defaults[repo]
	if !memoized {
		if c.readOnly {
			answer.branch, answer.read, answer.err = c.server.branches.ReadDefaultBranchOf(ctx, c.server.deps.resultsGitHub(), &c.carried, repo, c.server.resultsNow())
		} else {
			answer.branch, answer.read, answer.err = c.server.branches.DefaultBranchOf(ctx, c.server.deps.resultsGitHub(), repo, c.server.resultsNow())
		}
		c.defaults[repo] = answer
	}
	if answer.read != delivery.RepositoryReadable {
		c.met(answer.cause(repo))
	}
	return answer.branch, answer.read
}

func (c *comparisonReader) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	memo := [3]string{repo, branch, sha}
	held, memoized := c.commits[memo]
	if !memoized {
		var carry *delivery.BranchCarry
		if c.readOnly {
			carry = &c.carried
		}
		answer, stored, err := c.server.branches.ObserveCommitOnBranch(
			c.server.resultsReadOn(ctx, dependencyOnBranch), c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), c.answers,
			carry, repo, branch, sha, c.server.resultsNow(), c.branchFetches[memo])
		delete(c.branchFetches, memo)
		held = comparedBranchCommit{answer: answer, stored: stored}
		if err != nil {
			held.cause = &readCause{key: causeKey{dependency: dependencyOnBranch, repo: repo, branch: branch, commit: sha}, err: err}
		}
		c.commits[memo] = held
	}
	if held.cause != nil {
		c.met(*held.cause)
	}
	return held.answer
}
