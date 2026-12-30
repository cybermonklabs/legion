package api

import (
	"cmp"
	"context"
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
	*headComparisons
	server            *server
	words             checkWordsMemo
	readOnly          bool
	at                string
	repos             map[string]repositoryAnswer
	defaults          map[string]defaultBranchAnswer
	docs              map[string]checkapply.Doc
	applying          map[applyKey][]string
	gateHeads         *gateOpenHeads
	headGeneration    uint64
	views             map[string]*headComparisons
	view              []string
	ownCut            map[string]ownCutRead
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
	askedPulls        map[[2]string]bool
	messages          delivery.CommitMessageReads
	failedDiscoveries map[string]map[string]bool
	completionMark    uint64
	answeredElsewhere map[[2]string]bool
	eventsArrive      *bool
	log               *slog.Logger
	causes            readCauses
	failedCauses      map[string]map[string][]readCause
	pairCauses        map[[2]string][]readCause
	led               []ledFlight
	ciCauses          map[string][]readCause
}

type headComparisons struct {
	bases        map[comparisonKey]comparison
	baseCauses   map[comparisonKey][]readCause
	issueHeads   map[string][]delivery.AttributedHead
	linkedBases  map[[3]string]linkedComparison
	linkedMerges map[string]linkedMergesAnswer
	mergeSets    map[[2]string]mergeSet
	afterMerges  map[[2]string]afterMergeSelection
	landingSets  map[[2]string]mergeSet
	merges       map[[3]string]mergeAnswer
	mergeCauses  map[[3]string][]readCause
}

func newHeadComparisons() *headComparisons {
	return &headComparisons{
		bases:        map[comparisonKey]comparison{},
		baseCauses:   map[comparisonKey][]readCause{},
		issueHeads:   map[string][]delivery.AttributedHead{},
		linkedBases:  map[[3]string]linkedComparison{},
		linkedMerges: map[string]linkedMergesAnswer{},
		mergeSets:    map[[2]string]mergeSet{},
		afterMerges:  map[[2]string]afterMergeSelection{},
		landingSets:  map[[2]string]mergeSet{},
		merges:       map[[3]string]mergeAnswer{},
		mergeCauses:  map[[3]string][]readCause{},
	}
}

func (h *headComparisons) clear() {
	clear(h.bases)
	clear(h.baseCauses)
	clear(h.issueHeads)
	clear(h.linkedBases)
	clear(h.linkedMerges)
	clear(h.mergeSets)
	clear(h.afterMerges)
	clear(h.landingSets)
	clear(h.merges)
	clear(h.mergeCauses)
}

type ownCutRead struct {
	pulls  delivery.CommitPulls
	causes []readCause
}

type ledFlight struct {
	key    commitPullFlightKey
	flight *commitPullFlight
}

type applyKey struct {
	issue, repo, branch string
}

type comparisonKey struct {
	issue, when, branches, repo string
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
	basis model.CheckBasis
	repo  string
}

func noBases(reason string) comparison {
	return comparison{bases: []model.CheckBasis{}, reason: reason}
}

type repositoryAnswer struct {
	repo     *string
	answered bool
	cause    *readCause
}

type defaultBranchAnswer struct {
	branch string
	read   delivery.RepositoryRead
	cause  *readCause
}

type comparedBranchCommit struct {
	answer delivery.BranchAnswer
	stored delivery.StoredBranchObservation
	cause  *readCause
}

func newComparisonReader(s *server, at string, readOnly bool, repos map[string]repositoryAnswer, log *slog.Logger) *comparisonReader {
	if log == nil {
		log = s.log()
	}
	view := newHeadComparisons()
	reader := &comparisonReader{
		headComparisons: view,
		server:          s, readOnly: readOnly,
		at: at, repos: repos,
		defaults:       map[string]defaultBranchAnswer{},
		docs:           map[string]checkapply.Doc{},
		applying:       map[applyKey][]string{},
		views:          map[string]*headComparisons{"": view},
		ownCut:         map[string]ownCutRead{},
		holdAnswers:    map[[3]string]heldAnswer[delivery.HoldAnswer]{},
		readThroughs:   map[[3]string]struct{}{},
		commits:        map[[3]string]comparedBranchCommit{},
		fills:          &mergeTimeFills{},
		askedPulls:     map[[2]string]bool{},
		spellings:      map[string]string{},
		completionMark: s.commitPulls.Completions(),
		log:            log,
		pairCauses:     map[[2]string][]readCause{},
	}
	reader.fills.readOnly, reader.fills.answers, reader.fills.messages, reader.fills.log = reader.readOnly, &reader.answers, &reader.messages, log
	return reader
}

const noMergedBranch = ""

const noDefaultBranchNamed = ""

func (c *comparisonReader) answer(ctx context.Context, check *displaymodel.CheckBlock) error {
	var err error
	causes := c.capture(func() { err = c.answerCheck(ctx, check) })
	if err == nil && restsOnNotKnownRead(*check) {
		c.serve(causes, check.BlockID)
	}
	return err
}

func (c *comparisonReader) answerCheck(ctx context.Context, check *displaymodel.CheckBlock) error {
	c.met(c.ciCauses[check.BlockID]...)
	defer c.useView(c.ownCommitsOf(*check))()
	if repo, answered := c.repositoryOf(ctx, check.IssueKey); answered && repo != nil {
		check.Repo = *repo
	}
	compared := c.comparedWith(ctx, *check)
	compared.ci = c.headCI[check.BlockID]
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
	fetchSideBySide(ctx, c.server.callSlots(), len(keys), func(fetchCtx context.Context, index int) {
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

func fetchSideBySide(ctx context.Context, limit, count int, fetch func(ctx context.Context, index int)) {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(limit)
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
	own := c.ownCommitsOf(check)
	if causes := c.ownReadsDisagree(own); len(causes) > 0 {
		c.met(causes...)
		return notKnownComparison()
	}
	defer c.useView(own)()
	for {
		generation := c.fills.generation
		compared := c.viewComparison(ctx, check)
		changed := c.ownRowsChange(ctx, check, own, compared)
		if generation != c.fills.generation {
			continue
		}
		if len(changed) > 0 {
			c.met(changed...)
			return notKnownComparison()
		}
		return compared
	}
}

func (c *comparisonReader) viewComparison(ctx context.Context, check displaymodel.CheckBlock) comparison {
	scope := ciRepoScope(check)
	key := comparisonKeyFor(check, scope)
	for {
		if c.headGeneration != c.fills.generation {
			c.clearHeadComparisons()
		}
		generation := c.fills.generation
		compared, held := c.bases[key]
		if held {
			c.met(c.baseCauses[key]...)
		} else {
			causes := c.capture(func() {
				if check.When == docs.CheckWhenBeforeMerge {
					compared = c.headBases(ctx, check, scope)
				} else {
					compared = c.branchBases(ctx, check)
				}
			})
			c.met(causes...)
			c.baseCauses[key] = causes
		}
		answer := c.withLiveDeploy(ctx, check, compared)
		if generation != c.fills.generation {
			continue
		}
		c.bases[key] = compared
		return answer
	}
}

func notKnownComparison() comparison {
	compared := noBases(model.ReasonReadFailed)
	compared.unread = model.ReasonReadFailed
	return compared
}

func (c *comparisonReader) ownCommitsOf(check displaymodel.CheckBlock) []string {
	if len(c.ownCut) == 0 {
		return nil
	}
	var own []string
	for _, result := range check.Results {
		if _, cut := c.ownCut[result.CommitSHA]; cut && !slices.Contains(own, result.CommitSHA) {
			own = append(own, result.CommitSHA)
		}
	}
	slices.Sort(own)
	return own
}

func (c *comparisonReader) ownReadsDisagree(own []string) []readCause {
	for index, first := range own {
		for _, second := range own[index+1:] {
			if c.ownCut[first].pulls.Ledger().DisagreesWith(c.ownCut[second].pulls.Ledger()) {
				return slices.Concat(c.ownCut[first].causes, c.ownCut[second].causes)
			}
		}
	}
	return nil
}

func (c *comparisonReader) ownRowsChange(ctx context.Context, check displaymodel.CheckBlock, own []string, compared comparison) []readCause {
	var changed []readCause
	for _, sha := range slices.Sorted(maps.Keys(c.ownCut)) {
		if slices.Contains(own, sha) {
			continue
		}
		frames := c.causes.frames
		c.causes.frames = nil
		restore := c.useView(slices.Sorted(slices.Values(append(slices.Clone(own), sha))))
		laid := c.viewComparison(ctx, check)
		restore()
		c.causes.frames = frames
		if !sameSelection(compared, laid) {
			changed = append(changed, c.ownCut[sha].causes...)
		}
	}
	return changed
}

func sameSelection(a, b comparison) bool {
	return slices.EqualFunc(a.served(), b.served(), sameBasis) && a.branchMerge == b.branchMerge &&
		a.reason == b.reason && a.unread == b.unread && a.mergeUnread == b.mergeUnread
}

func sameBasis(a, b model.CheckBasis) bool {
	return a.Kind == b.Kind && a.Repo == b.Repo && a.HeadRepo == b.HeadRepo && a.Commit == b.Commit &&
		a.Branch == b.Branch && a.MergeCommit == b.MergeCommit && a.Merged == b.Merged &&
		(a.PullRequest == nil) == (b.PullRequest == nil) && (a.PullRequest == nil || *a.PullRequest == *b.PullRequest)
}

func (c *comparisonReader) useView(own []string) func() {
	held, heldOwn := c.headComparisons, c.view
	key := strings.Join(own, " ")
	view, found := c.views[key]
	if !found {
		view = newHeadComparisons()
		c.views[key] = view
	}
	c.headComparisons, c.view = view, own
	return func() { c.headComparisons, c.view = held, heldOwn }
}

func (c *comparisonReader) viewAnswers() delivery.HeadAnswers {
	return c.answersAt(c.view...)
}

func (c *comparisonReader) answersAt(shas ...string) delivery.HeadAnswers {
	var reads []delivery.CommitPulls
	for _, sha := range shas {
		if own, cut := c.ownCut[sha]; cut {
			reads = append(reads, own.pulls)
		}
	}
	if len(reads) == 0 {
		return c.answers
	}
	return c.answers.WithOwn(reads...)
}

func (c *comparisonReader) clearHeadComparisons() {
	for _, view := range c.views {
		view.clear()
	}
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
	defer c.leaveFlights()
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
	flight           *commitPullFlight
	leads, landed    bool
	joined           delivery.EarlierRead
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
			stored, unattributed, err := delivery.HeadStoredAt(c.server.storedHeadsReadOn(ctx, repo, result.CommitSHA),
				c.server.deps.Store.Pool, repo, result.CommitSHA, result.CheckIssueKey, c.answersAt(result.CommitSHA))
			if err == nil && (!stored || unattributed) {
				reads = append(reads, commitPullRead{repo: repo, sha: result.CommitSHA, issue: result.CheckIssueKey, order: len(reads)})
			}
		}
	}
	if len(reads) == 0 {
		return nil
	}
	started := c.server.resultsNow()
	for index := range reads {
		read := &reads[index]
		key := flightKeyOf(read.repo, read.sha)
		if c.readOnly {
			read.flight = c.server.commitPullFlights.find(key)
			continue
		}
		read.flight, read.leads = c.server.commitPullFlights.lead(key)
		if read.leads {
			c.led = append(c.led, ledFlight{key: key, flight: read.flight})
		}
	}
	fetchSideBySide(ctx, c.server.callSlots(), len(reads), func(fetchCtx context.Context, index int) {
		read := &reads[index]
		if read.flight != nil && !read.leads {
			c.join(fetchCtx, read)
			return
		}
		read.pulls, read.err = c.server.deps.Attributor.ReadCommitPulls(
			fetchCtx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), &c.messages, read.repo, read.sha, c.server.resultsNow())
		read.fetched = true
		read.whole = fetchCtx.Err() == nil && !read.pulls.Ledger().Cut()
		if read.leads {
			c.server.commitPullFlights.land(fetchCtx, flightKeyOf(read.repo, read.sha), read.flight, started, read.pulls, read.err, read.whole)
			read.landed = true
		}
	})
	fetched := make(map[[2]string]commitPullRead, len(reads))
	for _, read := range reads {
		if read.leads && !read.landed {
			c.server.commitPullFlights.land(ctx, flightKeyOf(read.repo, read.sha), read.flight, started, delivery.CommitPulls{}, nil, false)
		}
		if read.fetched {
			fetched[[2]string{read.repo, read.sha}] = read
		}
	}
	return fetched
}

func (c *comparisonReader) join(ctx context.Context, read *commitPullRead) {
	if c.server.resultsJoined != nil {
		c.server.resultsJoined(ctx, read.repo, read.sha)
	}
	select {
	case <-read.flight.done:
	case <-ctx.Done():
		return
	}
	if !read.flight.whole {
		return
	}
	read.pulls, read.err = read.flight.taken(), read.flight.err
	read.fetched, read.whole, read.joined = true, true, read.flight.leader
}

func (c *comparisonReader) leaveFlights() {
	for _, led := range c.led {
		c.server.commitPullFlights.leave(led.key, led.flight)
	}
	c.led = nil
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
		var causes []readCause
		if answer, held := c.defaults[repo]; held && answer.cause != nil {
			causes = []readCause{*answer.cause}
		} else {
			causes = []readCause{{key: causeKey{dependency: dependencyDefaultBranch, repo: repo}, err: errRepositoryReadFailed}}
		}
		c.discoveryFailed(issue, repo, causes...)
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
		c.discoveryFailed(issue, repo, readCause{key: causeKey{dependency: dependencyStoredHeads, repo: repo, commit: sha}, err: err})
		return true
	case stored && !unattributed:
		return true
	}
	pair := [2]string{repo, sha}
	if failed, asked := c.askedPulls[pair]; asked {
		if failed || unattributed {
			c.discoveryFailed(issue, repo, c.storedIncomplete(repo, sha, c.pairCauses[pair])...)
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
	c.pairCauses[pair] = discovered.causes
	failed := discovered.failed
	if !failed && (unattributed || discovered.recheck) {
		_, stillUnattributed, err := c.headStoredAt(ctx, repo, sha, issue)
		failed = err != nil || stillUnattributed
		if err != nil {
			discovered.causes = append(discovered.causes, readCause{key: causeKey{dependency: dependencyStoredHeads, repo: repo, commit: sha}, err: err})
		}
	}
	if failed {
		c.discoveryFailed(issue, repo, c.storedIncomplete(repo, sha, discovered.causes)...)
	}
	return discovered.learned || failed
}

type commitDiscovery struct {
	learned, failed, cancelled, recheck bool
	causes                              []readCause
}

func (c *comparisonReader) storedIncomplete(repo, sha string, causes []readCause) []readCause {
	if len(causes) > 0 {
		return causes
	}
	return []readCause{{key: causeKey{dependency: dependencyStoredHeads, repo: repo, commit: sha}, err: errStoredHeadIncomplete}}
}

func (c *comparisonReader) discoveryCauses(repo, sha string, pulls delivery.CommitPulls, read commitPullRead) []readCause {
	earlier := func(err error) error {
		if read.joined == (delivery.EarlierRead{}) {
			return err
		}
		return &delivery.EarlierReadError{Err: err, Read: read.joined.Failing(err)}
	}
	var causes []readCause
	for _, entry := range pulls.Ledger().Entries() {
		if entry.Outcome == delivery.ReadWhole {
			continue
		}
		key := causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha}
		if entry.History && entry.Pull != nil {
			key = causeKey{dependency: dependencyHistory, repo: entry.Pull.Repo, number: entry.Pull.Number, commit: entry.Head}
		}
		causes = append(causes, readCause{key: key, err: earlier(entry.Err)})
	}
	return causes
}

func (c *comparisonReader) ownCauses(repo, sha string, read commitPullRead) []readCause {
	if !read.fetched || read.joined != (delivery.EarlierRead{}) {
		return nil
	}
	return c.discoveryCauses(repo, sha, read.pulls, read)
}

func (c *comparisonReader) failedRead(ctx context.Context, claimed time.Time, failing error, read commitPullRead) delivery.EarlierRead {
	if read.joined != (delivery.EarlierRead{}) {
		return read.joined.Failing(failing)
	}
	return delivery.EarlierReadOf(ctx, claimed, failing)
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
		return commitDiscovery{learned: true, recheck: true, causes: c.ownCauses(repo, sha, read)}
	case delivery.CommitPullFailed:
		if own := c.ownCauses(repo, sha, read); len(own) > 0 {
			return commitDiscovery{failed: true, causes: own}
		}
		failedBy, _ := c.server.commitPulls.FailedBy(repo, sha, now)
		return commitDiscovery{failed: true, causes: []readCause{{
			key: causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha},
			err: &delivery.EarlierReadError{Err: errClaimFailed, Read: failedBy},
		}}}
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
	pulls, _ := c.pullsOf(ctx, repo, sha, claimed, read)
	if ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	failing := pulls.Ledger().Failing(issue)
	causes := c.discoveryCauses(repo, sha, pulls, read)
	storable, whole := pulls.Storable()
	if !whole {
		c.answers.Add(pulls)
		c.endAnsweredHold(ctx, recordOn, repo, sha)
		if failing != nil {
			claims.Fail(repo, sha, claimed, c.failedRead(ctx, claimed, failing, read))
		} else {
			claims.Release(repo, sha, claimed)
		}
		return c.cutDiscovery(sha, pulls, failing, causes)
	}
	written, storeErr := delivery.StoreCommitPulls(ctx, c.server.deps.Store.Pool, c.server.deps.Events, storable)
	if storeErr != nil && ctx.Err() != nil {
		claims.Release(repo, sha, claimed)
		return commitDiscovery{cancelled: true}
	}
	if storeErr == nil && c.server.resultsStored != nil {
		c.server.resultsStored(ctx, repo, sha)
	}
	switch {
	case storeErr != nil:
		slog.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			"repo", repo, "commit", sha, "error", storeErr)
		c.answers.Add(pulls)
		if failing != nil {
			claims.Fail(repo, sha, claimed, c.failedRead(ctx, claimed, failing, read))
			causes = append(causes, readCause{key: causeKey{dependency: dependencyStore, repo: repo, commit: sha}, err: storeErr})
			return commitDiscovery{learned: true, failed: true, causes: causes}
		}
		claims.Release(repo, sha, claimed)
		return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha), causes: causes}
	case failing != nil:
		claims.Fail(repo, sha, claimed, c.failedRead(ctx, claimed, failing, read))
		return commitDiscovery{learned: written > 0, failed: true, causes: causes}
	case !pulls.AtHead && c.holdsUntilHeadMoves(ctx, repo, pulls):
		if _, accepted := claims.Complete(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, storable, repo, sha, delivery.CommitPullHeldUntil(sha, claimed))
		}
	case written > 0 && !pulls.AtHead:
		if until, accepted := claims.Settle(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, storable, repo, sha, until)
		}
	default:
		if until, accepted := claims.Complete(repo, sha, claimed); accepted {
			c.recordAnswered(ctx, recordOn, storable, repo, sha, until)
		}
	}
	return commitDiscovery{learned: written > 0, recheck: unattributedAt(pulls, sha), causes: causes}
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

func (c *comparisonReader) recordAnswered(ctx, recordOn context.Context, answered delivery.Storable, repo, sha string, notBefore time.Time) {
	if recordOn == nil {
		var cancel context.CancelFunc
		recordOn, cancel = c.server.clock().WithTimeout(context.WithoutCancel(ctx), recordAnsweredBound)
		defer cancel()
	}
	renamed := c.server.branches.RepositoryFacts(c.branchCarry(), repo).Renamed
	if err := delivery.RecordCommitPullAnswered(recordOn, c.server.deps.Store.Pool, answered, repo, sha, notBefore, c.server.resultsNow(), renamed); err != nil {
		slog.Warn("dispatch: record for every process that a result commit's pull requests are stored",
			"repo", repo, "commit", sha, "error", err)
	}
}

func (c *comparisonReader) endAnsweredHold(ctx, recordOn context.Context, repo, sha string) {
	if recordOn == nil {
		var cancel context.CancelFunc
		recordOn, cancel = c.server.clock().WithTimeout(context.WithoutCancel(ctx), recordAnsweredBound)
		defer cancel()
	}
	if err := delivery.EndCommitPullReads(recordOn, c.server.deps.Store.Pool, repo, sha); err != nil {
		slog.Warn("dispatch: end the answered holds of a commit whose read the GitHub deadline cut",
			"repo", repo, "commit", sha, "error", err)
	}
}

func (c *comparisonReader) answerAlone(ctx context.Context, repo, sha, issue string, now time.Time, read commitPullRead) commitDiscovery {
	pulls, _ := c.pullsOf(ctx, repo, sha, now, read)
	if ctx.Err() != nil {
		return commitDiscovery{cancelled: true}
	}
	c.answers.Add(pulls)
	failing := pulls.Ledger().Failing(issue)
	causes := c.discoveryCauses(repo, sha, pulls, read)
	if pulls.Ledger().Cut() {
		if !c.readOnly {
			c.endAnsweredHold(ctx, nil, repo, sha)
		}
		return c.cutDiscovery(sha, pulls, failing, causes)
	}
	learned := len(pulls.Heads) > 0
	if failing != nil {
		return commitDiscovery{learned: learned, failed: true, causes: causes}
	}
	return commitDiscovery{learned: learned, recheck: unattributedAt(pulls, sha), causes: causes}
}

func (c *comparisonReader) cutDiscovery(sha string, pulls delivery.CommitPulls, failing error, causes []readCause) commitDiscovery {
	if failing != nil || !pulls.Ledger().CutHeadsClosedUnmerged() {
		return commitDiscovery{failed: true, causes: causes}
	}
	c.ownCut[sha] = ownCutRead{pulls: pulls, causes: causes}
	c.clearHeadComparisons()
	return commitDiscovery{learned: len(pulls.Heads) > 0, recheck: unattributedAt(pulls, sha), causes: causes}
}

func unattributedAt(pulls delivery.CommitPulls, sha string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool {
		return (head.State == "open" || head.State == "merged") && head.HeadSHA == sha && !head.AttributionComplete
	})
}

func (c *comparisonReader) discoveryFailed(issueKey, repo string, causes ...readCause) {
	if c.failedDiscoveries == nil {
		c.failedDiscoveries = map[string]map[string]bool{}
		c.failedCauses = map[string]map[string][]readCause{}
	}
	repos := c.failedDiscoveries[issueKey]
	if repos == nil {
		repos = map[string]bool{}
		c.failedDiscoveries[issueKey] = repos
		c.failedCauses[issueKey] = map[string][]readCause{}
	}
	scope := strings.ToLower(repo)
	repos[scope] = true
	c.failedCauses[issueKey][scope] = append(c.failedCauses[issueKey][scope], causes...)
	c.met(causes...)
}

func (c *comparisonReader) discoveryFailedFor(issueKey, scope string) bool {
	repos := c.failedDiscoveries[issueKey]
	if scope == "" {
		for _, causes := range c.failedCauses[issueKey] {
			c.met(causes...)
		}
		return len(repos) > 0
	}
	if repos[scope] {
		c.met(c.failedCauses[issueKey][scope]...)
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
	stored, unattributed, err = delivery.HeadStoredAt(c.server.storedHeadsReadOn(ctx, repo, sha), c.server.deps.Store.Pool, repo, sha, issueKey, c.answersAt(sha))
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			"repo", repo, "commit", sha, "error", err)
	}
	return stored, unattributed, err
}

func (c *comparisonReader) repositoryOf(ctx context.Context, issueKey string) (*string, bool) {
	answer, held := c.repos[issueKey]
	if !held {
		answer = checkIssueRepository(ctx, c.server.deps.Store.Pool, issueKey)
		c.repos[issueKey] = answer
	}
	if answer.cause != nil {
		c.met(*answer.cause)
	}
	return answer.repo, answer.answered
}

func (c *comparisonReader) defaultBranchIn(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	answer, memoized := c.defaults[repo]
	if !memoized {
		var branch string
		var read delivery.RepositoryRead
		var err error
		if c.readOnly {
			branch, read, err = c.server.branches.ReadDefaultBranchOf(ctx, c.server.deps.resultsGitHub(), &c.carried, repo, c.server.resultsNow())
		} else {
			branch, read, err = c.server.branches.DefaultBranchOf(ctx, c.server.deps.resultsGitHub(), repo, c.server.resultsNow())
		}
		answer = defaultBranchAnswer{branch: branch, read: read}
		if read != delivery.RepositoryReadable {
			if err == nil {
				if read == delivery.RepositoryUnseen {
					err = errRepositoryUnseen
				} else {
					err = errRepositoryReadFailed
				}
			}
			answer.cause = &readCause{key: causeKey{dependency: dependencyDefaultBranch, repo: repo}, err: err}
		}
		c.defaults[repo] = answer
	}
	if answer.cause != nil {
		c.met(*answer.cause)
	}
	return answer.branch, answer.read
}

func (c *comparisonReader) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	memo := [3]string{repo, branch, sha}
	compared, memoized := c.commits[memo]
	if !memoized {
		var carry *delivery.BranchCarry
		if c.readOnly {
			carry = &c.carried
		}
		answer, stored, err := c.server.branches.ObserveCommitOnBranch(
			ctx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), c.answers,
			carry, repo, branch, sha, c.server.resultsNow(), c.branchFetches[memo])
		delete(c.branchFetches, memo)
		compared = comparedBranchCommit{answer: answer, stored: stored}
		if err != nil {
			compared.cause = &readCause{key: causeKey{dependency: dependencyOnBranch, repo: repo, branch: branch, commit: sha}, err: err}
		}
		c.commits[memo] = compared
	}
	if compared.cause != nil {
		c.met(*compared.cause)
	}
	return compared.answer
}
