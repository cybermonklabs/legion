package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) ResultsNow() time.Time {
	if s.ResultsClock != nil {
		return s.ResultsClock()
	}
	return time.Now()
}

// branchWrite is what a writer's results read records a repository's default branch through. The
// server holds the pool and the broker for the process; its Branches cache holds neither.
func (s *Server) BranchWrite() *delivery.BranchWrite {
	if s.Deps.Store == nil {
		return nil
	}
	return &delivery.BranchWrite{Pool: s.Deps.Store.Pool, Broker: s.Deps.Events}
}

type ComparisonReader struct {
	server            *Server
	closeDiscovery    *closeResultsDiscovery
	exactCommits      map[[3]string]delivery.BranchAnswer
	exactBranchFacts  map[[3]string]heldAnswer[delivery.BranchAnswer]
	words             CheckWordsMemo
	log               *slog.Logger
	causes            readCauses
	keyed             bool
	readsMisses       bool
	storedMergeProofs bool
	at                string
	repos             map[string]RepositoryAnswer
	defaults          map[string]defaultBranchAnswer
	bases             map[comparisonKey]comparison
	issueHeads        map[string][]delivery.AttributedHead
	docs              map[string]checkapply.Doc
	applying          map[applyKey][]string
	gateHeads         *GateOpenHeads
	linkedBases       map[[3]string]comparison
	linkedMerges      map[string]linkedMergesAnswer
	mergeSets         map[[2]string]mergeSet
	afterMerges       map[[2]string]afterMergeSelection
	containingMerges  map[[2]string][]workflowstore.ContainingMerge
	landingSets       map[[2]string]mergeSet
	merges            map[[3]string]mergeAnswer
	holdAnswers       map[[3]string]heldAnswer[delivery.HoldAnswer]
	commits           map[[3]string]comparedBranchCommit
	headCI            map[string]map[ciHeadKey]*model.CheckCI
	wholeReads        []delivery.CIWholeRead
	readOnly          bool
	deploys           map[string]currentDeploysAnswer
	spellings         map[string]string
	failedDiscoveries map[string]map[string][]readCause
	ciCauses          map[string][]readCause
	mergeCauses       map[[3]string][]readCause
	pullUnreads       map[pullUnreadKey]delivery.EarlierRead
	missing           []missedFact
	headProofs        map[headProof]struct{}
	storedPredicates  map[storedHeadScope][]delivery.StoredHead
}

type applyKey struct {
	issue, repo, branch string
}

type comparisonKey struct {
	issue, when, branches, repo string
}

const NoCommitNamed = ""

type comparison struct {
	bases               []model.CheckBasis
	branchMerge         mergeAnswer
	linked              []model.CheckBasis
	reason              string
	unread              string
	ruledOutOn          string
	mergeUnread         string
	notKnown            string
	subjects            []headSubject
	unordered           bool
	headReadErr         error
	ci                  map[ciHeadKey]*model.CheckCI
	headBases           []headSubject
	unproven            map[basisKey]readCause
	unprovenNonSubjects map[string]bool
	live                bool
	program             string
	deploy              *displaymodel.CheckDeploy
	deployHolds         model.ResultCommitStands
	deployReason        string
	exactRefs           map[[3]string]bool
	missingExactPairs   map[string]bool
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

func (c comparison) withReasonOf(causes []readCause) comparison {
	reason := reasonOf(causes)
	if reason == "" || reason == model.ReasonReadFailed {
		return c
	}
	c.notKnown = reason
	for _, field := range []*string{&c.reason, &c.unread, &c.mergeUnread} {
		if *field == model.ReasonReadFailed {
			*field = reason
		}
	}
	return c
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

type RepositoryAnswer struct {
	Repo     *string `json:"-" dispatch:"private"`
	answered bool
	cause    *readCause
}

type defaultBranchAnswer struct {
	branch  string
	read    delivery.RepositoryRead
	refused bool
	cause   *readCause
	missed  *missedFact
}

type comparedBranchCommit struct {
	answer   delivery.BranchAnswer
	stored   storedBranchAnswer
	observed *delivery.StoredBranchObservation
	cause    *readCause
}

type storedBranchAnswer struct {
	branch string
	fact   delivery.OnBranchFact
	read   bool
}

// StillCurrent is whether the store still holds the answer this read took, read on q, which the
// close transaction runs: it compares stored facts, and reads GitHub for none of them.
func (a storedBranchAnswer) StillCurrent(ctx context.Context, q store.Queryer, repo, sha string) (bool, error) {
	if !a.read {
		return true, nil
	}
	fact, _, err := delivery.StoredOnBranch(ctx, q, repo, a.branch, sha)
	if err != nil {
		return false, err
	}
	return fact == a.fact, nil
}

func NewComparisonReader(s *Server, at string, readOnly bool, repos map[string]RepositoryAnswer) *ComparisonReader {
	if repos == nil {
		repos = make(map[string]RepositoryAnswer)
	}
	return &ComparisonReader{
		server: s, log: slog.New(slog.DiscardHandler), keyed: s.Deps.ResultsGitHubForAPI() != nil, at: at, repos: repos,
		readOnly:         readOnly,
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
		commits:          map[[3]string]comparedBranchCommit{},
		exactCommits:     map[[3]string]delivery.BranchAnswer{},
		exactBranchFacts: map[[3]string]heldAnswer[delivery.BranchAnswer]{},
		spellings:        map[string]string{},
		ciCauses:         map[string][]readCause{},
		pullUnreads:      map[pullUnreadKey]delivery.EarlierRead{},
		headProofs:       map[headProof]struct{}{},
	}
}

const noMergedBranch = ""

const noDefaultBranchNamed = ""

func (c *ComparisonReader) answer(ctx context.Context, check *displaymodel.CheckBlock) error {
	var err error
	causes := c.capture(func() {
		if repo, answered := c.RepositoryOf(ctx, check.IssueKey); answered && repo != nil {
			check.Repo = *repo
		}
		compared := c.comparedWith(ctx, *check)
		compared.ci = c.headCI[check.BlockID]
		compared.exactRefs = c.supersessionBranchCommits(ctx, *check, compared.live)
		if len(compared.exactRefs) != 0 {
			compared.missingExactPairs = make(map[string]bool)
		}
		if c.closeDiscovery != nil {
			c.closeDiscovery.prefetchDefaultBranch(ctx, *check, compared)
		}
		for _, subject := range compared.subjects {
			if compared.unprovenAt(subject.repo, subject.basis) != "" {
				c.met(compared.unprovenRead(subject.repo, subject.basis))
			}
		}
		check.ComparedWith = compared.served()
		check.ComparedNothing = compared.reason
		if err = c.words.Annotate(ctx, c.server.Deps.Store.Pool, check); err != nil {
			return
		}
		for index := range check.Results {
			result := &check.Results[index]
			stands, unprovenNonSubject := c.resultStanding(ctx, *check, compared, *result)
			result.CommitStands = &stands
			if unprovenNonSubject {
				if compared.unprovenNonSubjects == nil {
					compared.unprovenNonSubjects = map[string]bool{}
				}
				compared.unprovenNonSubjects[result.ID] = true
			}
		}
		markNotCounted(check, compared)
		check.PassStands = passStandsOf(*check, compared)
		check.CIUnread = ciUnread(*check, compared)
	})
	if err != nil {
		return err
	}
	if restsOnNotKnownRead(*check) {
		c.serve(slices.Concat(causes, c.ciCauses[check.BlockID]), check.BlockID)
	}
	return nil
}

func (c *ComparisonReader) comparedWith(ctx context.Context, check displaymodel.CheckBlock) comparison {
	if c.at != NoCommitNamed {
		return comparison{bases: []model.CheckBasis{{Kind: model.CheckBasisNamed, Commit: c.at}}}
	}
	scope := ciRepoScope(check)
	key := comparisonKeyFor(check, scope)
	for {
		c.clearMovedCloseComparisons()
		if compared, held := c.bases[key]; held {
			c.met(compared.causes...)
			return c.withLiveDeploy(ctx, check, compared)
		}
		generation := c.mergeGeneration()
		var compared comparison
		causes := c.capture(func() {
			if check.When == docs.CheckWhenBeforeMerge {
				compared = c.headBases(ctx, check, scope)
			} else {
				compared = c.branchBases(ctx, check)
			}
		})
		if generation != c.mergeGeneration() {
			continue
		}
		compared = compared.withReasonOf(causes)
		compared.causes = causes
		c.bases[key] = compared
		return c.withLiveDeploy(ctx, check, compared)
	}
}

func (c *ComparisonReader) clearHeadComparisons() {
	if c.closeDiscovery != nil {
		c.closeDiscovery.headGeneration = c.mergeGeneration()
		clear(c.headProofs)
	}
	clear(c.bases)
	clear(c.issueHeads)
	clear(c.linkedBases)
	clear(c.linkedMerges)
	clear(c.mergeSets)
	clear(c.afterMerges)
	clear(c.landingSets)
	clear(c.merges)
	clear(c.mergeCauses)
}

func (c *ComparisonReader) branchBases(ctx context.Context, check displaymodel.CheckBlock) comparison {
	repo, answered := c.RepositoryOf(ctx, check.IssueKey)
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
	if check.When == CheckWhenAfterMerge {
		return c.afterMergeBases(ctx, check, *repo)
	}
	own := c.mergesIn(ctx, check.IssueKey, *repo, false)
	linked := c.linkedMergeCandidates(ctx, check.IssueKey)
	if !own.read || len(own.pulls) == 0 && !linked.read || c.mergedNotKnown(own, linked.repos) {
		compared := noBases(model.ReasonReadFailed)
		compared.mergeUnread = c.discoveryReason(check.IssueKey, "")
		return compared
	}
	merged := len(own.pulls) > 0 || len(linked.repos) > 0
	missed := ""
	if !merged {
		missed = c.discoveryReason(check.IssueKey, "")
	}
	compared := c.branchesIn(ctx, check, *repo, false, merged)
	if len(compared.bases) == 0 {
		compared = noBases(c.nothingReason(ctx, check.IssueKey))
	} else {
		for _, repo := range linked.repos {
			compared.linked = append(compared.linked, c.linkedBranchBases(ctx, check, repo).bases...)
		}
	}
	if missed != "" {
		compared.mergeUnread = missed
	}
	return compared
}

func (c *ComparisonReader) afterMergeBases(ctx context.Context, check displaymodel.CheckBlock, repo string) comparison {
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
	missed := ""
	if !known {
		missed = c.discoveryReason(check.IssueKey, "")
	}
	if len(compared.bases) == 0 && len(compared.linked) == 0 {
		compared.reason = cmp.Or(missed, unread, model.ReasonNotMerged)
	} else {
		compared.reason = ""
		if own.merge.state == mergeAbsent {
			branch, _ := c.defaultBranchIn(ctx, repo)
			if branch != noDefaultBranchNamed {
				compared.bases = branchComparison(branch, own.merge).bases
				compared.branchMerge = own.merge
			} else {
				compared.unread = c.branchReadReason(ctx, repo)
			}
		} else {
			compared.unread = own.unread
		}
		if reason := c.discoveryReason(check.IssueKey, strings.ToLower(repo)); reason != "" {
			compared.unread = reason
		}
	}
	if missed != "" {
		compared.mergeUnread = missed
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

func (c *ComparisonReader) repositoryBranchBases(ctx context.Context, check displaymodel.CheckBlock, repo string, linked bool) comparison {
	if check.When == CheckWhenAfterMerge {
		selection := c.afterMergeIn(ctx, check.IssueKey, repo, linked)
		compared := selection.comparison()
		if reason := c.discoveryReason(check.IssueKey, strings.ToLower(repo)); reason != "" {
			if len(compared.bases) == 0 {
				compared.reason = reason
			} else {
				compared.unread = reason
			}
			if selection.merge.state != mergeHeld {
				compared.mergeUnread = reason
			}
		}
		return compared
	}
	set := c.mergesIn(ctx, check.IssueKey, repo, linked)
	if !set.read || c.mergedNotKnown(set, nil) {
		compared := noBases(model.ReasonReadFailed)
		compared.mergeUnread = c.discoveryReason(check.IssueKey, strings.ToLower(repo))
		return compared
	}
	merged := len(set.pulls) > 0
	missed := ""
	if !merged {
		missed = c.discoveryReason(check.IssueKey, strings.ToLower(repo))
	}
	compared := c.branchesIn(ctx, check, repo, linked, merged)
	if len(compared.bases) == 0 && compared.reason == "" {
		compared = noBases(c.branchNothingReason(ctx, repo))
	}
	if missed != "" {
		compared.mergeUnread = missed
	}
	return compared
}

func (c *ComparisonReader) branchesIn(ctx context.Context, check displaymodel.CheckBlock, repo string, linked, merged bool) comparison {
	set := c.mergesIn(ctx, check.IssueKey, repo, linked)
	if !set.read {
		return noBases(model.ReasonReadFailed)
	}
	defaultBranch, _ := c.defaultBranchIn(ctx, repo)
	if defaultBranch == noDefaultBranchNamed {
		c.namedUnproven(c.unprovenMerges(set.pulls))
		return comparison{}
	}
	missed := ""
	if merged {
		missed = c.discoveryReason(check.IssueKey, strings.ToLower(repo))
	}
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
	if missed != "" {
		compared.unread = missed
	}
	return compared
}

func branchComparison(branch string, merge mergeAnswer) comparison {
	return comparison{
		bases:       []model.CheckBasis{{Kind: model.CheckBasisBranch, Branch: branch, MergeCommit: merge.commit}},
		branchMerge: merge,
	}
}

func (c *ComparisonReader) nothingReason(ctx context.Context, issueKey string) string {
	repo, answered := c.RepositoryOf(ctx, issueKey)
	if !answered {
		return model.ReasonReadFailed
	}
	if repo == nil {
		return model.ReasonNoPullRequestOrBranch
	}
	return c.branchNothingReason(ctx, *repo)
}

func (c *ComparisonReader) branchNothingReason(ctx context.Context, repo string) string {
	if branch, _ := c.defaultBranchIn(ctx, repo); branch != noDefaultBranchNamed {
		return model.ReasonNoPullRequestOrBranch
	}
	return c.branchReadReason(ctx, repo)
}

func (c *ComparisonReader) branchReadReason(ctx context.Context, repo string) string {
	_, read := c.defaultBranchIn(ctx, repo)
	switch read {
	case delivery.RepositoryUnseen:
		return model.ReasonRepositoryUnreadable
	case delivery.RepositoryReadFailed:
		if cause := c.defaults[repo].cause; cause != nil {
			return cmp.Or(reasonOf([]readCause{*cause}), model.ReasonReadFailed)
		}
		return model.ReasonReadFailed
	}
	return model.ReasonNoPullRequestOrBranch
}

func (c *ComparisonReader) learn(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != NoCommitNamed {
		return
	}
	if c.closeDiscovery != nil {
		c.closeDiscovery.learn(ctx, checks)
		return
	}
	c.learnDocs(checks)
	if !c.keyed {
		return
	}
	asked := map[[3]string]bool{}
	var groups [][2]string
	commits := map[[2]string][]string{}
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
			if asked[key] {
				continue
			}
			asked[key] = true
			repo, readable := c.commitPullsRepository(ctx, result)
			if !readable {
				continue
			}
			group := [2]string{repo, result.CheckIssueKey}
			if _, held := commits[group]; !held {
				groups = append(groups, group)
			}
			if !slices.Contains(commits[group], result.CommitSHA) {
				commits[group] = append(commits[group], result.CommitSHA)
			}
		}
	}
	learned := false
	for _, group := range groups {
		learned = c.learnStoredAt(ctx, group[0], group[1], commits[group]) || learned
	}
	if learned {
		c.clearHeadComparisons()
	}
}

func (c *ComparisonReader) learnStoredAt(ctx context.Context, repo, issue string, shas []string) bool {
	pool := c.server.Deps.Store.Pool
	heads, err := delivery.HeadsStoredAt(c.server.resultsReadOn(ctx, dependencyStoredHeads), pool, repo, shas, issue, delivery.HeadAnswers{})
	if err != nil {
		c.log.Warn("dispatch: read the stored pull request heads of a result's commits", "repo", repo, "error", err)
		for _, sha := range shas {
			c.discoveryFailed(issue, repo, storedHeadsCause(repo, sha, err))
		}
		return true
	}
	learned := false
	var uncovered []string
	for _, sha := range shas {
		at, stored := heads[sha]
		if c.storedPredicates != nil {
			c.storedPredicates[storedHeadScope{issue: issue, repo: strings.ToLower(repo), commit: sha}] = at
		}
		if !stored {
			uncovered = append(uncovered, sha)
			continue
		}
		if causes := c.unattributedCauses(sha, at); len(causes) > 0 {
			c.discoveryFailed(issue, repo, causes...)
			learned = true
		}
	}
	if len(uncovered) == 0 {
		return learned
	}
	coverage, err := delivery.StoredCommitPullCoverage(c.server.resultsReadOn(ctx, dependencyCommitPulls), pool, repo, uncovered)
	for _, sha := range uncovered {
		key := causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha}
		fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: repo, Commit: sha}
		covered, held := coverage[sha]
		switch {
		case err != nil:
			c.discoveryFailed(issue, repo, readCause{key: key, err: err})
		case held && covered.Read:
			continue
		case held:
			c.discoveryFailed(issue, repo, *c.storedUnread(key, fact, covered.Unread))
		default:
			c.discoveryFailed(issue, repo, *c.notRecorded(key, fact, errNotRecorded))
		}
		learned = true
	}
	return learned
}

func (c *ComparisonReader) commitPullsRepository(ctx context.Context, result displaymodel.CheckResult) (string, bool) {
	repo := ""
	if owner := c.commitRepositoryOf(ctx, result.CheckIssueKey, result.CommitRepo); owner.linked != "" {
		repo = owner.linked
	} else if own, answered := c.RepositoryOf(ctx, result.CheckIssueKey); answered && own != nil {
		repo = *own
	}
	if repo == "" {
		return "", false
	}
	return repo, !c.storedDefaultBranch(ctx, repo).refused
}

func (c *ComparisonReader) learnDocs(checks []displaymodel.CheckBlock) {
	grouped := make(map[string][]checkapply.Check)
	converted := CheckapplyChecks(checks)
	for i, check := range checks {
		grouped[check.IssueKey] = append(grouped[check.IssueKey], converted[i])
	}
	for issue, blocks := range grouped {
		c.docs[issue] = checkapply.DocOf(blocks)
	}
}

func (c *ComparisonReader) appliesTo(issueKey, repo, branch string) []string {
	key := applyKey{issue: issueKey, repo: strings.ToLower(repo), branch: branch}
	if checks, ok := c.applying[key]; ok {
		return checks
	}
	checks := checkapply.ChecksForPR(c.docs[issueKey], repo, branch)
	c.applying[key] = checks
	return checks
}

func (c *ComparisonReader) readThroughKey(ctx context.Context, result displaymodel.CheckResult) [3]string {
	return [3]string{result.CheckIssueKey, c.commitRepositoryName(ctx, result.CheckIssueKey, result.CommitRepo), result.CommitSHA}
}

func (c *ComparisonReader) commitStands(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	stands, _ := c.resultStanding(ctx, check, compared, result)
	return stands
}

type unprovenPlacement struct {
	basis *model.CheckBasis
	repo  string
}

func (c *ComparisonReader) resultStanding(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) (model.ResultCommitStands, bool) {
	var stands model.ResultCommitStands
	var unproven unprovenPlacement
	causes := c.capture(func() { stands = c.placeCommit(ctx, check, compared, result, &unproven) })
	if unproven.basis != nil {
		c.met(compared.unprovenRead(unproven.repo, *unproven.basis))
		return stands, result.Verdict == "pass" && !result.CIAbsent && len(causes) == 0 &&
			compared.unread == "" && compared.mergeUnread == "" &&
			compared.unprovenNonSubject(unproven.repo, *unproven.basis) &&
			c.discoveryReason(check.IssueKey, strings.ToLower(unproven.repo)) == ""
	}
	if stands.Answer == model.CommitUnknown && stands.Reason == model.ReasonReadFailed {
		stands.Reason = cmp.Or(reasonOf(causes), compared.notKnown, stands.Reason)
	}
	return stands, false
}

func (c *ComparisonReader) placeCommit(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult, unproven *unprovenPlacement,
) model.ResultCommitStands {
	scope, valid := checkapply.RepoScope(check.CIRepo)
	if !valid {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if scope != "" {
		repo := c.commitRepositoryName(ctx, check.IssueKey, result.CommitRepo)
		if repo == "" {
			own, answered := c.RepositoryOf(ctx, check.IssueKey)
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
	if basis, repo := c.resultBasisAt(ctx, check.IssueKey, compared, result); basis != nil {
		if reason := compared.unprovenAt(repo, *basis); reason != "" {
			*unproven = unprovenPlacement{basis: basis, repo: repo}
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason}
		}
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}
	}
	if compared.unread == "" && compared.mergeUnread == "" && compared.reason == model.ReasonReadFailed {
		if own, answered := c.RepositoryOf(ctx, check.IssueKey); answered && own != nil &&
			c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo).linked == "" &&
			c.rulesOutOnBranch(ctx, check.IssueKey, *own, compared, result.CommitSHA) {
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}
		}
	}
	if compared.unread == "" && compared.mergeUnread == "" {
		switch {
		case compared.reason == model.ReasonNoPullRequestOrBranch, compared.reason == model.ReasonNotMerged, compared.reason == model.ReasonNoPullRequestOnBranches:
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}
		case notKnownReason(compared.reason):
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason}
		}
	}
	if c.at != NoCommitNamed {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if check.When == docs.CheckWhenBeforeMerge || compared.mergeUnread != "" {
		owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo)
		if owner.linked != "" && owner.read == delivery.RepositoryUnseen {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonRepositoryUnreadable, Repo: owner.named}
		}
		if unread := cmp.Or(compared.mergeUnread, compared.unread); unread != "" {
			stands := model.ResultCommitStands{Answer: model.CommitUnknown, Reason: unread}
			if owner.linked != "" && c.discoveryReason(check.IssueKey, strings.ToLower(owner.linked)) != "" {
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
		if read := c.ci[ciHeadKeyOf(subject.repo, subject.basis.Commit)]; read != nil && read.Result != "" && read.Result == result.ID &&
			c.unprovenAt(subject.repo, subject.basis) == "" {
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

func (c *ComparisonReader) resultBasisAt(ctx context.Context, issueKey string, compared comparison, result displaymodel.CheckResult) (*model.CheckBasis, string) {
	found := basisAt(compared.bases, result.CommitSHA)
	if found == nil || found.Kind == model.CheckBasisNamed {
		return found, ""
	}
	repo := c.commitRepositoryName(ctx, issueKey, result.CommitRepo)
	if own, answered := c.RepositoryOf(ctx, issueKey); repo == "" && answered && own != nil {
		repo = *own
	}
	var matching []headSubject
	for _, candidate := range compared.headBases {
		if candidate.basis.Commit == result.CommitSHA && (repo == "" || strings.EqualFold(candidate.repo, repo)) {
			matching = append(matching, candidate)
		}
	}
	slices.SortFunc(matching, func(a, b headSubject) int {
		if aUnproven, bUnproven := compared.unprovenAt(a.repo, a.basis) != "", compared.unprovenAt(b.repo, b.basis) != ""; aUnproven != bUnproven {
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

func (c *ComparisonReader) onNamedBranch(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	repo, answered := c.RepositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
	}
	exactRefs, missingExactPairs := compared.exactRefs, compared.missingExactPairs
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
	var answer delivery.BranchAnswer
	if exactRefs[[3]string{strings.ToLower(walked), basis.Branch, result.CommitSHA}] {
		var missingPair bool
		answer, missingPair = c.onExactBranch(ctx, walked, basis.Branch, result.CommitSHA)
		if missingPair {
			missingExactPairs[result.ID] = true
		}
	} else {
		answer = c.onBranch(ctx, walked, basis.Branch, result.CommitSHA)
	}
	if check.When == CheckWhenAfterMerge && read == delivery.RepositoryUnseen &&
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

func (c *ComparisonReader) rulesOutOnBranch(ctx context.Context, issue, repo string, compared comparison, sha string) bool {
	return compared.ruledOutOn != "" && c.discoveryReason(issue, strings.ToLower(repo)) == "" &&
		c.onBranch(ctx, repo, compared.ruledOutOn, sha) == delivery.BranchDoesNotCarry
}

func (c *ComparisonReader) discoveryFailed(issueKey, repo string, causes ...readCause) {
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

func (c *ComparisonReader) discoveryReason(issueKey, scope string) string {
	var causes []readCause
	for repo, failed := range c.failedDiscoveries[issueKey] {
		if scope == "" || repo == scope {
			causes = append(causes, failed...)
		}
	}
	c.met(causes...)
	return reasonOf(causes)
}

func (c *ComparisonReader) RepositoryOf(ctx context.Context, issueKey string) (*string, bool) {
	answer, memoized := c.repos[issueKey]
	if !memoized {
		answer = CheckIssueRepository(c.server.resultsReadOn(ctx, dependencyIssueRepository), c.server.Deps.Store.Pool, issueKey)
		c.repos[issueKey] = answer
	}
	if answer.cause != nil {
		c.met(*answer.cause)
		return nil, false
	}
	return answer.Repo, answer.answered
}

func (c *ComparisonReader) storedDefaultBranch(ctx context.Context, repo string) defaultBranchAnswer {
	if answer, memoized := c.defaults[repo]; memoized {
		return answer
	}
	key := causeKey{dependency: dependencyDefaultBranch, repo: repo}
	fact := delivery.MissingFact{Kind: delivery.FactDefaultBranch, Repo: repo}
	stored, held, err := delivery.StoredDefaultBranch(c.server.resultsReadOn(ctx, dependencyDefaultBranch), c.server.Deps.Store.Pool, repo)
	var answer defaultBranchAnswer
	switch {
	case err != nil:
		answer = defaultBranchAnswer{read: delivery.RepositoryReadFailed, cause: &readCause{key: key, err: err}}
	case held && stored.Branch != "":
		answer = defaultBranchAnswer{branch: stored.Branch, read: delivery.RepositoryReadable}
	case held && stored.RefusedCause != "":
		answer = defaultBranchAnswer{read: delivery.RepositoryUnseen, refused: true, cause: &readCause{key: key,
			err: notKnownErr(model.ReasonRepositoryUnreadable, fmt.Errorf("%w: %s", errRepositoryRefused, stored.RefusedCause))}}
	case held:
		answer = defaultBranchAnswer{read: delivery.RepositoryReadFailed, cause: unreadCause(key, stored.Unread),
			missed: &missedFact{fact: fact, unread: true}}
	case !c.keyed:
		answer = defaultBranchAnswer{read: delivery.RepositoryUnseen, cause: &readCause{key: key, err: errRepositoryUnseen}}
	default:
		answer = defaultBranchAnswer{read: delivery.RepositoryReadFailed, cause: notRecordedCause(key, errNotRecorded),
			missed: &missedFact{fact: fact}}
	}
	c.defaults[repo] = answer
	return answer
}

func (c *ComparisonReader) defaultBranchIn(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	if c.closeDiscovery != nil {
		return c.closeDiscovery.defaultBranchIn(ctx, repo)
	}
	answer := c.storedDefaultBranch(ctx, repo)
	if answer.missed != nil {
		c.miss(answer.missed.fact, answer.missed.unread)
	}
	if answer.cause != nil {
		c.met(*answer.cause)
	}
	return answer.branch, answer.read
}

func (c *ComparisonReader) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	if c.closeDiscovery != nil {
		return c.closeDiscovery.onBranch(ctx, repo, branch, sha)
	}
	memo := [3]string{repo, branch, sha}
	held, memoized := c.commits[memo]
	if !memoized {
		held = c.storedOnBranch(ctx, repo, branch, sha)
		c.commits[memo] = held
	}
	if held.cause != nil {
		c.met(*held.cause)
	}
	return held.answer
}

func (c *ComparisonReader) storedOnBranch(ctx context.Context, repo, branch, sha string) comparedBranchCommit {
	key := causeKey{dependency: dependencyOnBranch, repo: repo, branch: branch, commit: sha}
	fact := delivery.MissingFact{Kind: delivery.FactOnBranch, Repo: repo, Branch: branch, Commit: sha}
	stored, unread, err := delivery.StoredOnBranch(c.server.resultsReadOn(ctx, dependencyOnBranch), c.server.Deps.Store.Pool, repo, branch, sha)
	if err != nil {
		return comparedBranchCommit{answer: delivery.BranchUnknown, cause: &readCause{key: key, err: err}}
	}
	proof := storedBranchAnswer{branch: branch, fact: stored, read: true}
	switch {
	case stored == delivery.OnBranchYes:
		return comparedBranchCommit{answer: delivery.BranchCarries, stored: proof}
	case stored == delivery.OnBranchNo:
		return comparedBranchCommit{answer: delivery.BranchDoesNotCarry, stored: proof}
	case stored == delivery.OnBranchUnread:
		return comparedBranchCommit{answer: delivery.BranchUnknown, stored: proof, cause: c.storedUnread(key, fact, unread)}
	case !c.keyed:
		return comparedBranchCommit{answer: delivery.BranchUnseen, stored: proof, cause: &readCause{key: key, err: errRepositoryUnseen}}
	case stored == delivery.OnBranchStale:
		return comparedBranchCommit{answer: delivery.BranchUnknown, stored: proof, cause: c.notRecorded(key, fact, errStaleNo)}
	}
	return comparedBranchCommit{answer: delivery.BranchUnknown, stored: proof, cause: c.notRecorded(key, fact, errNotRecorded)}
}

func (c *ComparisonReader) holdsMissCause(key causeKey, err error) *readCause {
	switch {
	case errors.Is(err, delivery.ErrComparisonShareSpent):
		return &readCause{key: key, err: notKnownErr(model.ReasonComparisonBudgetSpent, err)}
	case delivery.RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrCompareNotFound):
		return &readCause{key: key, err: notKnownErr(model.ReasonRepositoryUnreadable, err)}
	}
	return &readCause{key: key, err: err}
}

func (c *ComparisonReader) supersessionBranchCommits(ctx context.Context, check displaymodel.CheckBlock, live bool) map[[3]string]bool {
	if live || check.When != CheckWhenAfterMerge && check.When != CheckWhenDefaultBranch {
		return nil
	}
	var commits map[[3]string]bool
	for _, result := range check.Results {
		if result.Supersession == nil || result.Retracted != nil {
			continue
		}
		if commits == nil {
			commits = make(map[[3]string]bool)
		}
		repo := cmp.Or(c.rowRepository(ctx, check.IssueKey, result.CommitRepo), check.Repo)
		commits[[3]string{strings.ToLower(repo), result.Supersession.LaterContext.Branch, result.CommitSHA}] = true
	}
	return commits
}
