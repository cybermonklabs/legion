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
	readOnly          bool
	at                string
	repos             map[string]repositoryAnswer
	defaults          map[string]defaultBranchAnswer
	bases             map[comparisonKey]comparison
	compared          map[string]comparison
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
	holdAnswers       map[[3]string]delivery.HoldAnswer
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
	askedPulls        map[[2]string]bool
	messages          delivery.CommitMessageReads
	failedDiscoveries map[string]map[string]bool
	completionMark    uint64
	answeredElsewhere map[[2]string]bool
	eventsArrive      *bool

	captureItemIdentities bool
	itemHeads             map[delivery.AttributedHead]bool
	itemMerges            map[delivery.MergedPullRequest]bool
	itemBases             map[resultItemBasis]bool
	itemCI                map[string]map[ciHeadKey]bool
	itemSubjects          map[string]resultItemSubjects
	itemNewest            map[string]resultItemNewest
	needItemSubjects      bool
	itemChecks            map[string]resultItemProjection
	itemReadErr           error

	facts         standingFacts
	hiddenDeploys map[[2]string]bool
	hiddenCI      map[ciHeadKey]bool
}

type applyKey struct {
	issue, repo, branch string
}

type comparisonKey struct {
	issue, when, branches, repo string
}

type resultItemBasis struct {
	issue string
	when  string
	basis model.CheckBasis
}

type resultItemSubjects struct {
	subjects []checkStateSubject
	hidden   map[ciHeadKey]bool
}

type resultItemNewest struct {
	head   delivery.NewestHead
	hidden bool
	found  bool
}

type resultItemProjection struct {
	bases         map[model.CheckBasis]bool
	ci            map[ciHeadKey]bool
	notCounted    map[string]bool
	hiddenResults int
	issueCI       bool
}

const noCommitNamed = ""

type comparison struct {
	bases        []model.CheckBasis
	branchMerge  mergeAnswer
	linked       []model.CheckBasis
	reason       string
	unread       string
	mergeUnread  string
	subjects     []headSubject
	unordered    bool
	headReadErr  error
	ci           map[ciHeadKey]*model.CheckCI
	live         bool
	program      string
	deploy       *displaymodel.CheckDeploy
	deployHolds  model.ResultCommitStands
	deployReason string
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
	basis      model.CheckBasis
	repo       string
	itemHidden bool
}

func noBases(reason string) comparison {
	return comparison{bases: []model.CheckBasis{}, reason: reason}
}

type repositoryAnswer struct {
	repo     *string
	answered bool
}

type defaultBranchAnswer struct {
	branch string
	read   delivery.RepositoryRead
}

type comparedBranchCommit struct {
	answer delivery.BranchAnswer
	stored delivery.StoredBranchObservation
	judged bool
}

func newComparisonReader(s *server, at string, readOnly bool, repos map[string]repositoryAnswer) *comparisonReader {
	reader := &comparisonReader{
		server: s, readOnly: readOnly,
		at: at, repos: repos, facts: standingFacts{server: s},
		defaults:       map[string]defaultBranchAnswer{},
		bases:          map[comparisonKey]comparison{},
		compared:       map[string]comparison{},
		issueHeads:     map[string][]delivery.AttributedHead{},
		docs:           map[string]checkapply.Doc{},
		applying:       map[applyKey][]string{},
		linkedBases:    map[[3]string]comparison{},
		linkedMerges:   map[string]linkedMergesAnswer{},
		mergeSets:      map[[2]string]mergeSet{},
		afterMerges:    map[[2]string]afterMergeSelection{},
		landingSets:    map[[2]string]mergeSet{},
		merges:         map[[3]string]mergeAnswer{},
		holdAnswers:    map[[3]string]delivery.HoldAnswer{},
		readThroughs:   map[[3]string]struct{}{},
		commits:        map[[3]string]comparedBranchCommit{},
		fills:          &mergeTimeFills{},
		askedPulls:     map[[2]string]bool{},
		spellings:      map[string]string{},
		completionMark: s.commitPulls.Completions(),
	}
	reader.fills.readOnly, reader.fills.answers, reader.fills.messages = reader.readOnly, &reader.answers, &reader.messages
	reader.fills.items = reader
	return reader
}

const noMergedBranch = ""

const noDefaultBranchNamed = ""

func (c *comparisonReader) answer(ctx context.Context, check *displaymodel.CheckBlock) error {
	if repo, answered := c.repositoryOf(ctx, check.IssueKey); answered && repo != nil {
		check.Repo = *repo
	}
	compared := c.comparedWith(ctx, *check)
	compared.ci = c.headCI[check.BlockID]
	c.compared[check.BlockID] = compared
	check.ComparedWith = compared.served()
	check.ComparedNothing = compared.reason
	c.prefetchDefaultBranch(ctx, *check, compared)
	if err := c.words.annotate(ctx, c.server.deps.Store.Pool, check); err != nil {
		return err
	}
	for index := range check.Results {
		result := &check.Results[index]
		stands := c.commitStands(ctx, *check, compared, *result)
		result.CommitStands = &stands
	}
	markNotCounted(check, compared)
	check.PassStands = passStandsOf(*check, compared)
	c.withholdHiddenDeploy(ctx, check, compared)
	if c.captureItemIdentities {
		c.captureItemProjection(*check)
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
	if !own.answered || own.repo == nil {
		return
	}
	repo := *own.repo
	basis := compared.bases[0]
	if named := c.defaults[repo]; basis.Repo != "" || named.read != delivery.RepositoryReadable || named.branch != basis.Branch {
		return
	}
	shas := make([]string, 0, len(check.Results))
	for _, result := range check.Results {
		shas = append(shas, result.CommitSHA)
	}
	c.learnBranchCommits(ctx, repo, basis.Branch, shas)
	var keys [][3]string
	planned := map[[3]string]bool{}
	for _, result := range check.Results {
		key := [3]string{repo, basis.Branch, result.CommitSHA}
		if result.CommitRepo != nil || compared.derivedAt(result) != nil || planned[key] {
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
	fetchSideBySide(ctx, len(keys), func(fetchCtx context.Context, index int) {
		key := keys[index]
		reads[index] = c.server.branches.PrefetchDefaultBranchCommit(
			fetchCtx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(),
			c.answers, carry, key[0], key[1], key[2], c.server.resultsNow())
	})
	c.branchFetches = make(map[[3]string]*delivery.BranchComparison, len(keys))
	for index, key := range keys {
		if reads[index] != nil {
			c.branchFetches[key] = reads[index]
		}
	}
}

func fetchSideBySide(ctx context.Context, count int, fetch func(ctx context.Context, index int)) {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(resultsReadConcurrency)
	for index := range count {
		if groupCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			if fetchCtx, err := poolguard.ForConcurrentRead(groupCtx); err == nil && fetchCtx.Err() == nil {
				fetch(fetchCtx, index)
			}
			return nil
		})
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
		if !held {
			if check.When == docs.CheckWhenBeforeMerge {
				compared = c.headBases(ctx, check, scope)
			} else {
				compared = c.branchBases(ctx, check)
			}
		}
		c.judgeLiveDeploys(ctx, check)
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
	c.headGeneration = c.fills.generation
	clear(c.itemHeads)
	clear(c.itemSubjects)
	clear(c.itemNewest)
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
	if !own.read || len(own.pulls) == 0 && !linked.read {
		return noBases(model.ReasonReadFailed)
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
	c.rememberItemBranch(check.IssueKey, check.When, repo, compared.bases, own.merge)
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
		return noBases(cmp.Or(selection.unread, model.ReasonNotMerged))
	}
	return branchComparison(selection.branch, selection.merge)
}

func (c *comparisonReader) repositoryBranchBases(ctx context.Context, check displaymodel.CheckBlock, repo string, linked bool) comparison {
	if check.When == checkWhenAfterMerge {
		selection := c.afterMergeIn(ctx, check.IssueKey, repo, linked)
		compared := selection.comparison()
		c.rememberItemBranch(check.IssueKey, check.When, repo, compared.bases, selection.merge)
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
	if !set.read {
		return noBases(model.ReasonReadFailed)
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
	c.rememberItemBranch(check.IssueKey, check.When, repo, compared.bases, merge)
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
	if c.captureItemIdentities {
		c.needItemSubjects = slices.ContainsFunc(checks, func(check displaymodel.CheckBlock) bool {
			return slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool { return result.CIAbsent })
		})
	}
	if c.at != noCommitNamed {
		return
	}
	c.learnDocs(checks)
	reads := c.prefetchCommitPulls(ctx, checks)
	if c.server.resultsPrefetched != nil {
		c.server.resultsPrefetched()
	}
	if len(reads) > 0 {
		c.clearHeadComparisons()
	}
	learned := false
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) != nil {
				continue
			}
			key := c.readThroughKey(ctx, result)
			if _, asked := c.readThroughs[key]; asked {
				continue
			}
			c.readThroughs[key] = struct{}{}
			if ctx.Err() == nil && c.readThroughHead(ctx, result, reads) {
				learned = true
			}
		}
	}
	if learned {
		c.clearHeadComparisons()
	}
	if ctx.Err() != nil {
		c.keepFetched(ctx, reads)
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

func (c *comparisonReader) keepFetched(ctx context.Context, reads map[[2]string]commitPullRead) {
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
		stored, unattributed, err := c.headStoredAt(keeping, pair[0], pair[1], read.issue)
		if err != nil || (stored && !unattributed) {
			continue
		}
		claimed := c.server.resultsNow()
		if !c.server.commitPulls.Claim(pair[0], pair[1], claimed) {
			continue
		}
		if c.storeClaimed(keeping, keeping, pair[0], pair[1], read.issue, claimed, read).cancelled {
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
	pulls            delivery.CommitPulls
	err              error
	fetched, whole   bool
}

func (c *comparisonReader) prefetchCommitPulls(ctx context.Context, checks []displaymodel.CheckBlock) map[[2]string]commitPullRead {
	if c.server.deps.resultsGitHub() == nil {
		return nil
	}
	c.readAnsweredElsewhere(ctx, checks)
	var reads []commitPullRead
	planned := map[[2]string]bool{}
	walked := map[[3]string]bool{}
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) != nil {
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
			if c.server.commitPulls.Refuses(repo, result.CommitSHA, c.server.resultsNow()) || c.answeredElsewhereHolds(repo, result.CommitSHA) {
				continue
			}
			held, err := c.facts.headStoredAt(c.server.storedHeadsReadOn(ctx, repo, result.CommitSHA),
				c.server.deps.Store.Pool, repo, result.CommitSHA, result.CheckIssueKey, c.answers)
			if err == nil && (!held.stored || held.unattributed) {
				reads = append(reads, commitPullRead{repo: repo, sha: result.CommitSHA, issue: result.CheckIssueKey, order: len(reads)})
			}
		}
	}
	if len(reads) == 0 {
		return nil
	}
	fetchSideBySide(ctx, len(reads), func(fetchCtx context.Context, index int) {
		read := &reads[index]
		read.pulls, read.err = c.server.deps.Attributor.ReadCommitPulls(
			fetchCtx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), &c.messages, read.repo, read.sha, c.server.resultsNow())
		read.fetched, read.whole = true, fetchCtx.Err() == nil
	})
	fetched := make(map[[2]string]commitPullRead, len(reads))
	for _, read := range reads {
		if read.fetched {
			fetched[[2]string{read.repo, read.sha}] = read
		}
	}
	return fetched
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
	answered, err := c.facts.answeredCommitPulls(ctx, c.server.deps.Store.Pool, slices.Compact(shas), c.server.resultsNow())
	if err != nil {
		slog.Warn("dispatch: read which result commits' pull requests a read of any process stored", "error", err)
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
	if basis := compared.derivedAt(result); basis != nil {
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}
	}
	if basis := c.resultBasisAt(ctx, check.IssueKey, compared.bases, result); basis != nil {
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}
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

func (c comparison) derivedAt(result displaymodel.CheckResult) *model.CheckBasis {
	for _, subject := range c.subjects {
		if read := c.ci[ciHeadKeyOf(subject.repo, subject.basis.Commit)]; read != nil && read.Result != "" && read.Result == result.ID {
			basis := subject.basis
			return &basis
		}
	}
	return nil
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

func (c *comparisonReader) resultBasisAt(ctx context.Context, issueKey string, bases []model.CheckBasis, result displaymodel.CheckResult) *model.CheckBasis {
	found := basisAt(bases, result.CommitSHA)
	if found == nil || found.Kind == model.CheckBasisNamed {
		return found
	}
	if own, answered := c.repositoryOf(ctx, issueKey); !answered || own == nil {
		return found
	}
	repo := c.commitRepositoryName(ctx, issueKey, result.CommitRepo)
	for _, basis := range bases {
		against := basis.Repo
		if basis.HeadRepo != "" {
			against = c.commitRepositoryName(ctx, issueKey, &basis.HeadRepo)
		}
		if basis.Commit == result.CommitSHA && strings.EqualFold(against, repo) {
			return &basis
		}
	}
	return nil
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
			if compared.reason == model.ReasonNotMerged {
				return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.named}
			}
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason, Repo: owner.named}
		}
		walked, named = owner.linked, owner.named
	}
	if compared.unread != "" {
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

func (c *comparisonReader) readThroughHead(ctx context.Context, result displaymodel.CheckResult, reads map[[2]string]commitPullRead) bool {
	if c.server.deps.resultsGitHub() == nil {
		return false
	}
	issue, sha := result.CheckIssueKey, result.CommitSHA
	repo, read := c.readThroughRepository(ctx, result)
	switch read {
	case delivery.RepositoryReadFailed:
		c.discoveryFailed(issue, repo)
		return true
	case delivery.RepositoryUnseen:
		return false
	}
	if c.server.resultsReadingThrough != nil {
		c.server.resultsReadingThrough(ctx, repo, sha)
	}
	stored, unattributed, err := c.headStoredAt(ctx, repo, sha, issue)
	switch {
	case err != nil:
		c.discoveryFailed(issue, repo)
		return true
	case stored && !unattributed:
		return true
	}
	pair := [2]string{repo, sha}
	if failed, asked := c.askedPulls[pair]; asked {
		if failed || unattributed {
			c.discoveryFailed(issue, repo)
			return true
		}
		return false
	}
	if c.server.resultsClaiming != nil {
		c.server.resultsClaiming(ctx, repo, sha)
	}
	discovered := c.discover(ctx, repo, sha, issue, reads[pair])
	if discovered.cancelled {
		return false
	}
	c.askedPulls[pair] = discovered.failed
	failed := discovered.failed
	if !failed && (unattributed || discovered.recheck) {
		_, stillUnattributed, err := c.headStoredAt(ctx, repo, sha, issue)
		failed = err != nil || stillUnattributed
	}
	if failed {
		c.discoveryFailed(issue, repo)
	}
	return discovered.learned || failed
}

type commitDiscovery struct {
	learned, failed, cancelled, recheck bool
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
		return commitDiscovery{failed: true}
	}
	return c.answerAlone(ctx, repo, sha, issue, now, read)
}

func (c *comparisonReader) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		return c.server.deps.Attributor.ReadCommitPulls(
			ctx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), &c.messages, repo, sha, now)
	}
	for index := range read.pulls.Heads {
		if read.pulls.Heads[index].CheckedAt != nil {
			read.pulls.Heads[index].CheckedAt = &now
		}
	}
	return read.pulls, read.err
}

func (c *comparisonReader) storeClaimed(ctx, recordOn context.Context, repo, sha, issue string, claimed time.Time, read commitPullRead) commitDiscovery {
	claims := &c.server.commitPulls
	pulls, readErr := c.pullsOf(ctx, repo, sha, claimed, read)
	if ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	written, storeErr := delivery.StoreCommitPulls(ctx, c.server.deps.Store.Pool, c.server.deps.Events, pulls)
	if storeErr != nil && ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	if storeErr == nil && c.server.resultsStored != nil {
		c.server.resultsStored(ctx, repo, sha)
	}
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
	}
	failed := readErr != nil || unattributedPast(pulls, sha, issue)
	switch {
	case storeErr != nil:
		slog.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			"repo", repo, "commit", sha, "error", storeErr)
		c.answers.Add(pulls)
		if failed {
			claims.Fail(repo, sha, claimed)
			return commitDiscovery{learned: true, failed: true}
		}
		claims.Release(repo, sha, claimed)
		return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha)}
	case failed:
		claims.Fail(repo, sha, claimed)
		return commitDiscovery{learned: written > 0, failed: true}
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
	return commitDiscovery{learned: written > 0, recheck: unattributedAt(pulls, sha)}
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
			slog.Warn("dispatch: read whether GitHub's pull request deliveries arrive", "error", err)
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
		slog.Warn("dispatch: record for every process that a result commit's pull requests are stored",
			"repo", repo, "commit", sha, "error", err)
	}
}

func (c *comparisonReader) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead) commitDiscovery {
	pulls, readErr := c.pullsOf(ctx, repo, sha, now, read)
	if ctx.Err() != nil {
		return commitDiscovery{cancelled: true}
	}
	c.answers.Add(pulls)
	learned := len(pulls.Heads) > 0
	if readErr != nil {
		logFailedDiscovery(repo, sha, readErr)
		return commitDiscovery{learned: learned, failed: true}
	}
	if unattributedPast(pulls, sha, issue) {
		return commitDiscovery{learned: learned, failed: true}
	}
	return commitDiscovery{learned: learned, recheck: unattributedAt(pulls, sha)}
}

func unattributedAt(pulls delivery.CommitPulls, sha string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return (head.State == "open" || head.State == "merged") && head.HeadSHA == sha && !head.AttributionComplete
	})
}

func unattributedPast(pulls delivery.CommitPulls, sha, issueKey string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return (head.State == "open" || head.State == "merged") && head.HeadSHA != sha &&
			!head.AttributionComplete && (head.IssueKey == nil || *head.IssueKey != issueKey)
	})
}

func logFailedDiscovery(repo, sha string, err error) {
	slog.Info("dispatch: GitHub did not answer the pull requests of a result's commit",
		"repo", repo, "commit", sha, "error", err)
}

func (c *comparisonReader) discoveryFailed(issueKey, repo string) {
	if c.failedDiscoveries == nil {
		c.failedDiscoveries = map[string]map[string]bool{}
	}
	repos := c.failedDiscoveries[issueKey]
	if repos == nil {
		repos = map[string]bool{}
		c.failedDiscoveries[issueKey] = repos
	}
	repos[strings.ToLower(repo)] = true
}

func (c *comparisonReader) discoveryFailedFor(issueKey, scope string) bool {
	repos := c.failedDiscoveries[issueKey]
	if scope == "" {
		return len(repos) > 0
	}
	return repos[scope]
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

func (c *comparisonReader) headStoredAt(ctx context.Context, repo, sha, issueKey string) (stored, unattributed bool, err error) {
	held, err := c.facts.headStoredAt(c.server.storedHeadsReadOn(ctx, repo, sha), c.server.deps.Store.Pool, repo, sha, issueKey, c.answers)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			"repo", repo, "commit", sha, "error", err)
	}
	return held.stored, held.unattributed, err
}

func (c *comparisonReader) repositoryOf(ctx context.Context, issueKey string) (*string, bool) {
	if memoized, held := c.repos[issueKey]; held {
		return memoized.repo, memoized.answered
	}
	answer := checkIssueRepository(ctx, c.server.deps.Store.Pool, issueKey)
	c.repos[issueKey] = answer
	return answer.repo, answer.answered
}

func (c *comparisonReader) defaultBranchIn(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	if answer, memoized := c.defaults[repo]; memoized {
		return answer.branch, answer.read
	}
	var branch string
	var read delivery.RepositoryRead
	if c.readOnly {
		branch, read = c.server.branches.ReadDefaultBranchOf(ctx, c.server.deps.resultsGitHub(), &c.carried, repo, c.server.resultsNow())
	} else {
		branch, read = c.server.branches.DefaultBranchOf(ctx, c.server.deps.resultsGitHub(), repo, c.server.resultsNow())
	}
	c.defaults[repo] = defaultBranchAnswer{branch: branch, read: read}
	return branch, read
}

func (c *comparisonReader) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	memo := [3]string{repo, branch, sha}
	if _, memoized := c.commits[memo]; !memoized {
		c.learnBranchCommits(ctx, repo, branch, []string{sha})
	}
	if compared, held := c.commits[memo]; held {
		// A read-only request can have learned from GitHub a merge that the stored no predates.
		if compared.judged && delivery.MergeLearnedOnBranch(c.answers, repo, branch, sha) {
			return delivery.BranchCarries
		}
		return compared.answer
	}
	var carry *delivery.BranchCarry
	if c.readOnly {
		carry = &c.carried
	}
	answer, stored := c.server.branches.ObserveCommitOnBranch(
		ctx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), c.answers,
		carry, repo, branch, sha, c.server.resultsNow(), c.branchFetches[memo])
	delete(c.branchFetches, memo)
	c.commits[memo] = comparedBranchCommit{answer: answer, stored: stored}
	return answer
}

func (c *comparisonReader) rememberItemBasis(issue, when, repo string, basis model.CheckBasis, hidden bool) {
	if !c.captureItemIdentities {
		return
	}
	key := resultItemBasisKey(issue, when, repo, basis)
	if c.itemBases == nil {
		c.itemBases = make(map[resultItemBasis]bool)
	}
	c.itemBases[key] = hidden
}

func (c *comparisonReader) rememberItemBranch(issue, when, repo string, bases []model.CheckBasis, merge mergeAnswer) {
	for _, basis := range bases {
		if basis.MergeCommit != "" {
			c.rememberItemBasis(issue, when, repo, basis, merge.itemHidden)
		}
	}
}

func resultItemBasisKey(issue, when, repo string, basis model.CheckBasis) resultItemBasis {
	if basis.Kind == model.CheckBasisPullRequest {
		basis.Repo = ""
	} else {
		if basis.Repo != "" {
			repo = basis.Repo
		}
		basis.Repo = strings.ToLower(repo)
	}
	return resultItemBasis{issue: issue, when: when, basis: basis}
}

func (c *comparisonReader) itemBasisHidden(issue, when, repo string, basis model.CheckBasis) bool {
	if basis.Kind == model.CheckBasisNamed || basis.PullRequest == nil && basis.MergeCommit == "" {
		return false
	}
	hidden, found := c.itemBases[resultItemBasisKey(issue, when, repo, basis)]
	if !found && c.itemReadErr == nil {
		c.itemReadErr = errors.New("result comparison basis has no captured item decision")
	}
	return !found || hidden
}

func (p resultItemProjection) projectBasis(basis model.CheckBasis) (model.CheckBasis, bool) {
	if !p.bases[basis] {
		return basis, true
	}
	if basis.Kind == model.CheckBasisBranch {
		basis.MergeCommit = ""
		return basis, true
	}
	return basis, false
}

func (p resultItemProjection) projectBases(bases []model.CheckBasis) []model.CheckBasis {
	for index, basis := range bases {
		projected, visible := p.projectBasis(basis)
		if visible && projected == basis {
			continue
		}
		kept := make([]model.CheckBasis, index, len(bases))
		copy(kept, bases[:index])
		if visible {
			kept = append(kept, projected)
		}
		for _, rest := range bases[index+1:] {
			if projected, visible := p.projectBasis(rest); visible {
				kept = append(kept, projected)
			}
		}
		return kept
	}
	return bases
}

func (p resultItemProjection) ciHidden(ci *model.CheckCI) bool {
	if ci == nil {
		return false
	}
	if ci.Case == ciCaseNotDerivedAt {
		return p.issueCI
	}
	if ci.Commit == "" {
		return false
	}
	return p.ci[ciHeadKeyOf(ci.Repo, ci.Commit)]
}

func (c *comparisonReader) captureItemProjection(check displaymodel.CheckBlock) {
	projection := resultItemProjection{}
	decisions := c.itemCI[check.BlockID]
	if check.CI != nil && check.CI.Case == ciCaseNotDerivedAt {
		for _, hidden := range decisions {
			projection.issueCI = projection.issueCI || hidden
		}
	}
	captureBasis := func(basis model.CheckBasis) {
		if !c.itemBasisHidden(check.IssueKey, check.When, check.Repo, basis) {
			return
		}
		if projection.bases == nil {
			projection.bases = make(map[model.CheckBasis]bool)
		}
		projection.bases[basis] = true
	}
	captureCI := func(ci *model.CheckCI) {
		if ci == nil || ci.Commit == "" || ci.Case == ciCaseNotDerivedAt {
			return
		}
		key := ciHeadKeyOf(ci.Repo, ci.Commit)
		hidden, found := decisions[key]
		if !found {
			if ci.Case != ciCaseNoHead && c.itemReadErr == nil {
				c.itemReadErr = errors.New("result CI head has no captured item decision")
			}
			return
		}
		if hidden || c.hiddenCI[key] {
			if projection.ci == nil {
				projection.ci = make(map[ciHeadKey]bool)
			}
			projection.ci[key] = true
		}
	}
	for _, basis := range check.ComparedWith {
		captureBasis(basis)
	}
	for _, subject := range check.PassStands.Subjects {
		captureBasis(subject.Basis)
		captureCI(subject.CI)
	}
	for _, result := range check.Results {
		if result.CommitStands != nil && result.CommitStands.Basis != nil {
			captureBasis(*result.CommitStands.Basis)
		}
		if strings.HasPrefix(result.ID, ciResultIDPrefix) {
			repo := check.Repo
			if result.CommitRepo != nil {
				repo = *result.CommitRepo
			}
			captureCI(&model.CheckCI{Repo: repo, Commit: result.CommitSHA})
			if projection.ci[ciHeadKeyOf(repo, result.CommitSHA)] {
				projection.hiddenResults++
			}
		}
		if result.CIAbsent && result.NotCounted != "" && result.CommitRepo != nil {
			key := ciHeadKeyOf(*result.CommitRepo, result.CommitSHA)
			read := c.headCI[check.BlockID][key]
			if (decisions[key] || c.hiddenCI[key]) && read != nil && read.State == model.CIStateUnread && result.NotCounted == read.Detail {
				if projection.notCounted == nil {
					projection.notCounted = make(map[string]bool)
				}
				projection.notCounted[result.ID] = true
			}
		}
	}
	captureCI(check.CI)
	if c.itemChecks == nil {
		c.itemChecks = make(map[string]resultItemProjection)
	}
	c.itemChecks[check.BlockID] = projection
}

func (c *comparisonReader) projectItemIdentities(ctx context.Context, checks []displaymodel.CheckBlock) error {
	if !c.captureItemIdentities {
		return nil
	}
	if c.itemReadErr != nil {
		return c.itemReadErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for index := range checks {
		check := &checks[index]
		projection := c.itemChecks[check.BlockID]
		compared := check.ComparedWith
		check.ComparedWith = projection.projectBases(compared)
		if len(compared) != 0 && len(check.ComparedWith) == 0 {
			check.ComparedNothing = model.ReasonNoPullRequestOrBranch
		}
		if projection.ciHidden(check.CI) {
			check.CI = nil
		}
		if check.ResultCount != nil && projection.hiddenResults != 0 {
			count := *check.ResultCount - projection.hiddenResults
			check.ResultCount = &count
		}
		var removed map[string]bool
		resultsCopied := false
		for i := range check.Results {
			result := check.Results[i]
			if strings.HasPrefix(result.ID, ciResultIDPrefix) {
				repo := check.Repo
				if result.CommitRepo != nil {
					repo = *result.CommitRepo
				}
				if projection.ci[ciHeadKeyOf(repo, result.CommitSHA)] {
					if removed == nil {
						removed = make(map[string]bool)
					}
					removed[result.ID] = true
					continue
				}
			}
			if projection.notCounted[result.ID] {
				if !resultsCopied {
					check.Results = slices.Clone(check.Results)
					resultsCopied = true
				}
				check.Results[i].NotCounted = "this read has no verified evidence for the result's repository and commit"
			}
			if result.CommitStands == nil || result.CommitStands.Basis == nil {
				continue
			}
			basis := *result.CommitStands.Basis
			projected, visible := projection.projectBasis(basis)
			if visible && projected == basis {
				continue
			}
			if !resultsCopied {
				check.Results = slices.Clone(check.Results)
				resultsCopied = true
			}
			stands := *result.CommitStands
			stands.Basis = nil
			if visible {
				stands.Basis = &projected
			}
			check.Results[i].CommitStands = &stands
		}
		if len(removed) != 0 {
			if !resultsCopied {
				check.Results = slices.Clone(check.Results)
			}
			check.Results = slices.DeleteFunc(check.Results, func(result displaymodel.CheckResult) bool { return removed[result.ID] })
			check.PassStands.Results = withoutItemResults(check.PassStands.Results, removed)
			if len(check.PassStands.Results) == 0 {
				check.PassStands.Commit = ""
			}
		}
		subjectsCopied := false
		for i, subject := range check.PassStands.Subjects {
			projected, visible := projection.projectBasis(subject.Basis)
			hideCI := projection.ciHidden(subject.CI)
			results := withoutItemResults(subject.Results, removed)
			if visible && projected == subject.Basis && !hideCI && len(results) == len(subject.Results) {
				continue
			}
			if !subjectsCopied {
				check.PassStands.Subjects = slices.Clone(check.PassStands.Subjects)
				subjectsCopied = true
			}
			if !visible {
				check.PassStands.Subjects[i].Basis = model.CheckBasis{}
				continue
			}
			check.PassStands.Subjects[i].Basis = projected
			check.PassStands.Subjects[i].Results = results
			if hideCI {
				check.PassStands.Subjects[i].CI = nil
			}
		}
		if subjectsCopied {
			check.PassStands.Subjects = slices.DeleteFunc(check.PassStands.Subjects, func(subject model.PassStandsSubject) bool {
				return subject.Basis.Kind == ""
			})
		}
	}
	return c.itemReadErr
}

func withoutItemResults(ids []string, removed map[string]bool) []string {
	if !slices.ContainsFunc(ids, func(id string) bool { return removed[id] }) {
		return ids
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return removed[id] })
}
