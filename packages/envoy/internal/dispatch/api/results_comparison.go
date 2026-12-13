package api

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// results_comparison.go says what each check compares its results with and where each result's
// commit stands against that. The heads are results_head_bases.go's, the merges are
// results_merge.go's, and whether a pass stands is results_pass_stands.go's.
//
// Every comparison reads stored answers alone. A missing answer is unknown; a stale answer
// stands as stored. Both owe a background read where GitHub can answer the question, and each owe
// says which of the two the read found (delivery.OwedRead.Freshness): the delivery reconcile wakes
// the issue once an answer stands for a missing one, and only where the answer changed for a stale
// one. The reader folds those owes by the delivery queue's key and writes them once after the
// handler has built its answer (oweReads). A writer and a read-only caller read and owe the same
// things. The check-run read, outside this comparison (deriveCIResults), is the one read of GitHub
// the request makes.

// resultsNow is the moment a results read takes each of its moments from: server.resultsClock's,
// or time.Now's where that is nil, as it is on every server the deployment builds.
func (s *server) resultsNow() time.Time {
	if s.resultsClock != nil {
		return s.resultsClock()
	}
	return time.Now()
}

// comparisonReader answers one read of one issue's results: for each check the bases its
// results are compared with, and for each result where its commit stands among them.
//
// A `before_merge` check is compared with every pull request head Dispatch holds for the
// check's own issue (delivery.Attributor.HeadsAttributedTo), open or merged: the pull requests
// attributed to it, and those its external links name in a repository it does not resolve to,
// which the attribution can never give it. A check that names its repository in
// `ci_repo` is compared with the heads of that repository alone (headBases). The issue a
// result was recorded on counts for nothing here, so a child's pull request never answers for a
// check of its parent. A child carrying part of a parent's requirement proves it with a check of
// its own whose `serves` names that requirement.
//
// An `after_merge` check is compared with the branch the check's issue's newest merged pull
// request merged into, and with the repository's default branch where the work has reached it,
// and a result counts at a branch only at a commit whose history holds the merge of the work
// there (R36; branchBases, results_merge.go's mergeOn): on the branch the pull request merged
// into, its own merge commit, and on the default branch, where it merged into an integration
// branch, the merge commit of the pull request that landed that branch there. So a commit of the
// branch from before the merge is another commit. Each branch is named with that merge commit
// (model.CheckBasis.MergeCommit), and the default branch is named only once the work has reached
// it. A base branch GitHub no longer holds reads as "this commit is not on it" and never as
// unknown, and the next branch decides (onNamedBranch). An issue Dispatch holds no merge of at
// all, in its own repository or through a pull request it links, compares with nothing for
// model.ReasonNotMerged.
//
// The merge's own commit goes on standing at the base branch after the branch is gone, because
// Dispatch recorded it as on that branch when it recorded the merge
// (delivery.UpsertPullRequestHead) and a yes is kept for good. In a repository that merges by
// squash that commit never lands on the default branch at all, so without that record a result
// at the merge commit would stand at no basis for ever once the base branch was deleted.
//
// A `default_branch` check is compared with the default branch of the check's issue's resolved
// repository alone, whatever branch the pull request merged into, at the merge of the work there.
// That is the whole of the difference between the two `when`s, and it is why a check that must
// speak for the trunk is written `default_branch` rather than `after_merge`. Where the issue has
// no merged pull request anywhere, every commit of the default branch counts.
//
// An issue whose work spans two repositories links the pull request it has in the second one,
// and its merge there is the newest merged pull request its links name in that repository. Each
// linked repository where the issue has such a merge adds its own branches to what the check
// names (comparison.linked, each naming that repository, model.CheckBasis.Repo), whether or not a
// result of that repository exists. A branch check's result whose row names a linked repository as
// its commit's (displaymodel.CheckResult.CommitRepo, which the record route stores where
// refuseUnknownCommit takes the commit to be that repository's; results_linked.go) is walked
// against that repository's branches alone, and every other result against the issue's own
// repository's alone: asked of the issue's own repository, GitHub answers 404 for a commit only
// the linked one holds, and a merge commit of one repository asked of the other answers 404 too.
// Where the issue's only merges are linked, its own repository's branches are named with no merge,
// and a result at a commit of the issue's own repository is another commit with no read.
//
// A missing stored answer, or a read of Dispatch's own that failed, is
// model.ReasonReadFailed: it is no verdict about the work. A stored repository refusal is
// model.ReasonRepositoryUnreadable. A branch name kept in that row still lets a stored branch
// answer count while the App cannot read the repository. An issue resolving to no repository
// has nothing to compare with (model.ReasonNoPullRequestOrBranch); a repository whose default
// branch has not been read is not that fact, and is unknown instead.
//
// Where the reader was given a commit (?at=), that one commit is the only basis of every check
// of the issue and the comparison makes no read of GitHub at all: the reader asked what the
// results say about one commit, and nothing about that question turns on what GitHub holds now.
// The check runs of a check CI proves are read apart from this reader (deriveCIResults).
//
// Each stored answer is memoized for this request. Across requests the rows, and not this
// process, keep the answers and their spans (delivery's stored-answer reads).
type comparisonReader struct {
	server       *server
	issueKey     string
	at           string
	repos        map[string]repositoryAnswer
	attributed   map[string][]delivery.AttributedHead
	defaults     map[string]defaultBranchAnswer
	bases        map[[3]string]comparison
	linkedBases  map[[3]string]comparison
	linkedMerges map[string]linkedMergesAnswer
	mergeSets    map[[2]string]mergeSet
	merges       map[[3]string]mergeAnswer
	holdAnswers  map[[3]string]delivery.HoldAnswer
	pulls        map[[2]string]delivery.Freshness
	storedHeads  map[[2]string]bool
	commits      map[[3]string]delivery.BranchAnswer
	owes         map[delivery.OwedRead]struct{}
	headCI       map[string]map[ciHeadKey]*model.CheckCI
	deploys      map[string]currentDeploysAnswer
}

// noCommitNamed is the `at` of a read that named no commit, which is every read but the one a
// reader pins to a commit of its own.
const noCommitNamed = ""

// comparison is what one check's results are compared with: the bases, in the order they are
// asked about, and the reason there are none where the list is empty. Exactly one of the two
// is filled in, and bases is never nil, so the answer carries an empty list rather than a
// null. unread is set beside bases alone: the reason the head of a branch a CI job pushed could
// not be read, while the list holds other bases. A commit none of them names may be that head,
// so it is unknown for that reason and never another commit (commitStands).
//
// merges is set for a check compared with branches (branchesIn): the merge of the work on each
// branch of bases, at the same index, which a result's commit there must hold (onNamedBranch).
// linked is the branches of each linked repository where the issue has a merged linked pull
// request (linkedBranchBases), each naming its repository: the check names them after bases
// (served), and only a result of that repository walks them, never a result of the issue's own.
//
// subjects is set for a `before_merge` check compared with heads (headBases): the heads a pass
// must stand at, each of them, for the gate's answer to be yes (passStandsOf). Every subject is a
// basis; a merged pull request's head beside an open pull request, and a merged one older than
// the newest, is a basis and no subject. unordered is set for a `before_merge` check of an issue
// none of whose pull requests is open where Dispatch cannot tell which merged one merged last
// (headBases): it names no subject, and passStandsOf answers unknown.
//
// ci is set on one check's copy alone (answer), for a check CI proves: its read at each head, by
// the head's repository and commit, which the subject of that repository at that commit carries
// (subjectState).
type comparison struct {
	bases        []model.CheckBasis
	merges       []mergeAnswer
	linked       []model.CheckBasis
	reason       string
	unread       string
	subjects     []headSubject
	unordered    bool
	ci           map[ciHeadKey]*model.CheckCI
	live         bool
	program      string
	deploy       *displaymodel.CheckDeploy
	deployHolds  model.ResultCommitStands
	deployReason string
}

// served is what the check names as its bases (displaymodel.CheckBlock.ComparedWith): the bases of the
// issue's own repository, and after them each linked repository's (contract line 4).
func (c comparison) served() []model.CheckBasis {
	if len(c.linked) == 0 {
		return c.bases
	}
	return slices.Concat(c.bases, c.linked)
}

// namedCommit is the one basis of a read at a commit a reader named (`?at=`), which comparedWith
// makes the only basis of every check, and false for every other read.
func (c comparison) namedCommit() (model.CheckBasis, bool) {
	if len(c.bases) == 1 && c.bases[0].Kind == model.CheckBasisNamed {
		return c.bases[0], true
	}
	return model.CheckBasis{}, false
}

// headSubject is one subject of a check compared with heads (comparison.subjects): its basis, as
// the answer names it, and repo, the repository it is a head of, the pull request row's own. The
// basis names a repository only where it is another than the issue's (headBasis), so the read of
// a check CI proves at the subject is keyed by repo and the commit (ciHeadKey): two repositories
// at one commit are two subjects, each carrying the read of its own repository.
type headSubject struct {
	basis model.CheckBasis
	repo  string
}

// noBases is a check comparing with nothing, for the one reason given: the empty list is the
// invariant comparison states, and writing it out at each of its call sites is how one of them
// comes to answer a null.
func noBases(reason string) comparison {
	return comparison{bases: []model.CheckBasis{}, reason: reason}
}

// repositoryAnswer is what one resolve of a check's issue said: the repository it resolves to,
// nil where it resolves to none, and whether the resolve answered at all
// (checkIssueRepository). The resolve that did not answer is kept apart from the issue
// that resolves to no repository because the two part every answer below: nothing to compare
// with is a fact about the work and leaves no pass standing, while a read Dispatch could not
// make is model.ReasonReadFailed and leaves the gate's question open.
type repositoryAnswer struct {
	repo     *string
	answered bool
}

// defaultBranchAnswer keeps a missing stored answer apart from a repository the App cannot
// read. A failed database read answers as missing but owes no read of GitHub.
type defaultBranchAnswer struct {
	branch    string
	readable  bool
	freshness delivery.Freshness
	failed    bool
}

// known is whether an answer is stored: a missing row is unknown, not a repository refusal.
func (a defaultBranchAnswer) known() bool { return a.freshness != delivery.AnswerMissing }

// unreadable is whether the stored answer says the App cannot read the repository.
func (a defaultBranchAnswer) unreadable() bool { return a.known() && !a.readable }

// permitsOwe is whether the answer lets a read of the repository be owed: the database read
// answered, and the stored answer does not say unreadable.
func (a defaultBranchAnswer) permitsOwe() bool { return !a.failed && !a.unreadable() }

func newComparisonReader(s *server, issueKey, at string) *comparisonReader {
	return &comparisonReader{
		server: s, issueKey: issueKey, at: at, repos: map[string]repositoryAnswer{},
		defaults: map[string]defaultBranchAnswer{}, bases: map[[3]string]comparison{},
		linkedBases: map[[3]string]comparison{}, linkedMerges: map[string]linkedMergesAnswer{},
		mergeSets: map[[2]string]mergeSet{}, merges: map[[3]string]mergeAnswer{},
		holdAnswers: map[[3]string]delivery.HoldAnswer{}, pulls: map[[2]string]delivery.Freshness{},
		storedHeads: map[[2]string]bool{}, commits: map[[3]string]delivery.BranchAnswer{},
		owes: map[delivery.OwedRead]struct{}{}, attributed: map[string][]delivery.AttributedHead{},
	}
}

// owe folds a read by the key comparison_reads_owed uses and what the read found of it, missing or
// stale; the write keeps a key this read found both ways as missing (delivery.OweComparisonReads).
// A named-commit comparison and a deployment holding no App key owe nothing.
func (c *comparisonReader) owe(read delivery.OwedRead) {
	if c.at != noCommitNamed || c.server.deps.GitHub == nil {
		return
	}
	read.Repo, read.IssueKey = strings.ToLower(read.Repo), c.issueKey
	c.owes[read] = struct{}{}
}

// oweReads writes the request's owes in one statement after its answer is built. A failed write
// changes no answer: the next read owes the missing answers again. At a cut there is no reader.
func (c *comparisonReader) oweReads(ctx context.Context) {
	if c == nil || len(c.owes) == 0 {
		return
	}
	reads := slices.Collect(maps.Keys(c.owes))
	if err := delivery.OweComparisonReads(ctx, c.server.deps.Store.Pool, reads); err != nil {
		slog.Warn("dispatch: owe comparison reads", "issue", c.issueKey, "error", err)
	}
}

// noMergedBranch is a merged pull request row's empty base_ref: no branch to compare with.
const noMergedBranch = ""

// noDefaultBranchNamed is a missing default branch name, including a deployment with no App key.
// A merge's named base branch can still answer where this names none (branchesIn).
const noDefaultBranchNamed = ""

// answer fills in what one check compared its results with, where each of its results stands,
// and whether a pass of it stands. The check's results are already in place, newest first,
// each carrying its retraction where one stands against it (loadCheckResultRetractions).
//
// The two facts a result states are kept apart and read apart. Where its commit stands is one
// question, answered against the bases, and whether the check's words moved is another,
// answered by the digest and the changed version the result recorded beside those the check
// carries now: the words moved when the digests differ and the versions differ too. A check's
// changed version moves with every change of its words. The one case where its digest moves
// while its changed version stays is refs.BlockIndexing.KeepRespelled keeping a block whose text
// recorded at that version another renderer version spelled and which reads as its text now, the
// same words in a new spelling. A result at the compared commit under an older wording is both,
// and one word for both would hide which of the two a reader is looking at.
func (c *comparisonReader) answer(ctx context.Context, check *displaymodel.CheckBlock) {
	compared := c.comparedWith(ctx, *check)
	compared.ci = c.headCI[check.BlockID]
	check.ComparedWith = compared.served()
	check.ComparedNothing = compared.reason
	for index := range check.Results {
		result := &check.Results[index]
		moved := checkWordsMoved(check, result)
		result.CheckWordsMoved = &moved
		stands := c.commitStands(ctx, *check, compared, *result)
		result.CommitStands = &stands
	}
	markNotCounted(check, compared)
	check.PassStands = passStandsOf(*check, compared)
}

// checkWordsMoved reports whether check's words moved after result was recorded: both the digest
// and the changed version differ, so a check that another renderer version spelled and whose
// version stayed (refs.BlockIndexing.KeepRespelled) reads false. A read at a cut leaves it out
// (checksAtTheCut).
func checkWordsMoved(check *displaymodel.CheckBlock, result *displaymodel.CheckResult) bool {
	return check.SHA256 != result.CheckSHA256 && check.Version != result.CheckVersion
}

// comparedWith is the bases of one check, read once per issue, `when` and repository scope. The
// stored heads do not change as a consequence of this request, so no read needs to repeat them.
//
// The scope is the repository a check names in `ci_repo`, lower-cased (ciRepoScope), or ""
// where it names none. Ordinary and CI-derived checks share this applicability rule and memo.
//
// A reader that named a commit is answered that commit and nothing else, for every check of
// the issue and whatever its `when`, and no read of GitHub is made for it.
func (c *comparisonReader) comparedWith(ctx context.Context, check displaymodel.CheckBlock) comparison {
	if c.at != noCommitNamed {
		return comparison{bases: []model.CheckBasis{{Kind: model.CheckBasisNamed, Commit: c.at}}}
	}
	scope := ciRepoScope(check)
	key := [3]string{check.IssueKey, check.When, scope}
	compared, held := c.bases[key]
	if !held {
		if check.When == docs.CheckWhenBeforeMerge {
			compared = c.headBases(ctx, check.IssueKey, scope)
		} else {
			compared = c.branchBases(ctx, check)
		}
		c.bases[key] = compared
	}
	return c.withLiveDeploy(ctx, check, compared)
}

// branchBases names the own branches and the merged linked repositories' branches. Placement
// walks only the bases of the result's repository, not this served union (onNamedBranch).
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
		set := c.mergesIn(ctx, check.IssueKey, *repo, false)
		if !set.read {
			return noBases(model.ReasonReadFailed)
		}
		merged := len(set.pulls) > 0
		if !merged && check.When == checkWhenAfterMerge {
			return noBases(model.ReasonNotMerged)
		}
		compared := c.branchesIn(ctx, check, *repo, false, merged)
		if len(compared.bases) == 0 {
			return noBases(c.nothingReason(ctx, check.IssueKey))
		}
		return compared
	}
	own := c.mergesIn(ctx, check.IssueKey, *repo, false)
	linked := c.linkedMerged(ctx, check.IssueKey)
	if !own.read || len(own.pulls) == 0 && !linked.read {
		return noBases(model.ReasonReadFailed)
	}
	merged := len(own.pulls) > 0 || len(linked.repos) > 0
	if !merged && check.When == checkWhenAfterMerge {
		return noBases(model.ReasonNotMerged)
	}
	compared := c.branchesIn(ctx, check, *repo, false, merged)
	if len(compared.bases) == 0 {
		return noBases(c.nothingReason(ctx, check.IssueKey))
	}
	for _, repo := range linked.repos {
		compared.linked = append(compared.linked, c.linkedBranchBases(ctx, check, repo).bases...)
	}
	return compared
}

// branchesIn chooses bases and their merge requirements in one repository. A default-branch
// check with no merge anywhere needs no merge. A repository with only linked work has no own
// merge to hold. An unordered set names its branches but never guesses their merge commits.
func (c *comparisonReader) branchesIn(ctx context.Context, check displaymodel.CheckBlock, repo string, linked, merged bool) comparison {
	set := c.mergesIn(ctx, check.IssueKey, repo, linked)
	if !set.read {
		return noBases(model.ReasonReadFailed)
	}
	defaultBranch := c.defaultBranchIn(ctx, repo).branch
	compared := comparison{bases: []model.CheckBasis{}}
	add := func(branch string, merge mergeAnswer) {
		if branch == "" || slices.ContainsFunc(compared.bases, func(b model.CheckBasis) bool { return b.Branch == branch }) {
			return
		}
		basis := model.CheckBasis{Kind: model.CheckBasisBranch, Branch: branch}
		if linked {
			basis.Repo = repo
		}
		if merge.state == mergeHeld {
			basis.MergeCommit = merge.commit
		}
		compared.bases = append(compared.bases, basis)
		compared.merges = append(compared.merges, merge)
	}
	switch {
	case !merged:
		add(defaultBranch, mergeAnswer{state: mergeNotAsked})
	case len(set.pulls) == 0:
		add(defaultBranch, mergeAnswer{state: mergeAbsent})
	case !set.ordered:
		if check.When == checkWhenAfterMerge {
			for _, pull := range set.pulls {
				add(pull.BaseRef, mergeAnswer{state: mergeUnknown})
			}
		}
		add(defaultBranch, mergeAnswer{state: mergeUnknown})
	default:
		if check.When == checkWhenAfterMerge {
			branch := set.pulls[0].BaseRef
			add(branch, c.mergeOn(ctx, check.IssueKey, repo, branch, linked))
		}
		if defaultBranch != "" {
			merge := c.mergeOn(ctx, check.IssueKey, repo, defaultBranch, linked)
			if check.When != checkWhenAfterMerge || merge.state != mergeAbsent {
				add(defaultBranch, merge)
			}
		}
	}
	return compared
}

// nothingReason separates no repository or pull request from an unknown stored answer and a
// stored refusal. Resolving no repository is a fact; a missing default branch is not.
func (c *comparisonReader) nothingReason(ctx context.Context, issueKey string) string {
	repo, answered := c.repositoryOf(ctx, issueKey)
	if !answered {
		return model.ReasonReadFailed
	}
	if repo == nil {
		return model.ReasonNoPullRequestOrBranch
	}
	branch := c.defaultBranchIn(ctx, *repo)
	if !branch.known() {
		return model.ReasonReadFailed
	}
	if !branch.readable {
		return model.ReasonRepositoryUnreadable
	}
	return model.ReasonNoPullRequestOrBranch
}

// oweUnplacedPulls reads each before-merge check's bases once and owes the pull requests of each
// result commit they do not name (owePulls); a later read places that commit at what the delivery
// reconcile stored. A named-commit comparison needs none of these reads.
func (c *comparisonReader) oweUnplacedPulls(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != noCommitNamed {
		return
	}
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if c.resultBasisAt(ctx, check.IssueKey, compared.bases, result) == nil {
				c.owePulls(ctx, result)
			}
		}
	}
}

// commitStands places a result at a stored basis before asking what Dispatch does not know.
// A before-merge commit whose pull requests were never answered is unknown, not another commit.
// An answered read past its span still answers as the stored heads leave it. A linked result is
// decided in its own repository and names that repository in an unknown or other-commit answer.
func (c *comparisonReader) commitStands(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	if scope := ciRepoScope(check); scope != "" {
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
	if c.at != noCommitNamed {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if check.When == docs.CheckWhenBeforeMerge {
		if compared.unread != "" {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.unread}
		}
		owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo)
		reason := compared.reason
		if owner.linked != "" {
			reason = model.ReasonNoPullRequestOrBranch
			switch {
			case !owner.repository.known():
				reason = model.ReasonReadFailed
			case !owner.repository.readable:
				reason = model.ReasonRepositoryUnreadable
			}
		} else if reason == "" {
			reason = c.nothingReason(ctx, check.IssueKey)
		}
		if reason == model.ReasonRepositoryUnreadable || reason == model.ReasonReadFailed {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason, Repo: owner.linked}
		}
		if c.pullsUnread(ctx, result) {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed, Repo: owner.linked}
		}
		return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: owner.linked}
	}
	switch compared.reason {
	case model.ReasonNoPullRequestOrBranch, model.ReasonNotMerged:
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	case model.ReasonRepositoryUnreadable, model.ReasonReadFailed:
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason}
	}
	return c.onNamedBranch(ctx, check, compared, result)
}

// derivedAt is the basis of the subject whose read of a check CI proves derived result, the head
// its run was read at, and nil for every other result.
func (c comparison) derivedAt(result displaymodel.CheckResult) *model.CheckBasis {
	for _, subject := range c.subjects {
		if read := c.ci[ciHeadKeyOf(subject.repo, subject.basis.Commit)]; read != nil && read.Result != "" && read.Result == result.ID {
			basis := subject.basis
			return &basis
		}
	}
	return nil
}

// basisAt is the basis naming that commit, and nil where none does. A branch basis names no
// commit, so it is never the answer here: a branch that carries the commit is the walk's
// (onNamedBranch).
func basisAt(bases []model.CheckBasis, sha string) *model.CheckBasis {
	for _, basis := range bases {
		if basis.Commit == sha {
			found := basis
			return &found
		}
	}
	return nil
}

// resultBasisAt is the basis naming result's commit among bases that is of the repository the
// commit is taken to be of (commitRepositoryName), and nil where none is: a basis naming no
// repository is of the issue's own, and one naming a repository is of that one (headBasis). So a
// result of the issue's own repository never stands at the head of a pull request of a linked
// one, nor a linked result at a head of the issue's own, whatever commit the two heads share. A
// commit no basis names reads nothing, and a basis a read names (`?at=`) is of every repository.
// Where the issue resolves to no repository, or its resolve did not answer, no basis can be told
// for the issue's own from a linked one, and the commit alone decides (basisAt).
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
		if basis.Commit == result.CommitSHA && strings.EqualFold(basis.Repo, repo) {
			return &basis
		}
	}
	return nil
}

// onNamedBranch walks only the bases of the result's repository, even though the check serves
// the union of its own and linked bases. A branch counts the commit only if its merge requirement
// is met: no merge is needed for unmerged default-branch work, an absent merge cannot count,
// and a held merge must be in the commit's history. Equality holds without asking GitHub.
//
// A carried commit with an unknown merge or a failed containment read is unknown. A later
// branch can still place it. A failed branch read or a missing final branch leaves the answer
// unknown if none places it; branches with known absent merges are not asked about at all.
// Stored branch and containment answers remain usable when the App cannot read the repository.
// Unknown names repository_unreadable where the App lacks access, and read_failed otherwise.
func (c *comparisonReader) onNamedBranch(
	ctx context.Context, check displaymodel.CheckBlock, compared comparison, result displaymodel.CheckResult,
) model.ResultCommitStands {
	repo, answered := c.repositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
	}
	walked, named := *repo, ""
	if owner := c.commitRepositoryOf(ctx, check.IssueKey, result.CommitRepo); owner.linked != "" {
		compared = c.linkedBranchBases(ctx, check, owner.linked)
		if len(compared.bases) == 0 {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason, Repo: owner.linked}
		}
		walked, named = owner.linked, owner.linked
	}
	defaultBranch := c.defaultBranchIn(ctx, walked)
	unknown, asked := false, false
	answer := delivery.BranchDoesNotCarry
	for index, basis := range compared.bases {
		merge := compared.merges[index]
		if merge.state == mergeAbsent {
			continue
		}
		asked = true
		answer = c.onBranch(ctx, walked, basis.Branch, result.CommitSHA)
		if answer == delivery.BranchCarries {
			switch merge.state {
			case mergeUnknown:
				unknown = true
				continue
			case mergeHeld:
				switch c.holds(ctx, walked, result.CommitSHA, merge.commit) {
				case delivery.DoesNotHold:
					answer = delivery.BranchDoesNotCarry
					continue
				case delivery.HoldUnknown:
					unknown = true
					continue
				}
			}
			carried := basis
			return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &carried}
		}
		unknown = unknown || answer == delivery.BranchUnknown
	}
	if asked && (unknown || answer == delivery.BranchUnseen || defaultBranch.branch == noDefaultBranchNamed) {
		reason := model.ReasonReadFailed
		if defaultBranch.unreadable() && !unknown {
			reason = model.ReasonRepositoryUnreadable
		}
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason, Repo: named}
	}
	return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
}

// owePulls owes a read only where a read of a commit's pull requests can repair its answer:
// there is a repository, its stored default branch does not say unreadable (with no App key every
// repository's does: storedDefaultBranch), no stored open or merged head is at the commit, and no
// answered read stands within its span. The owe carries what the read found: no answered read
// (missing) or one past its span (stale). Missing and stale default branches do not refuse this
// owe. A database failure owes nothing.
func (c *comparisonReader) owePulls(ctx context.Context, result displaymodel.CheckResult) {
	repo, readable := c.pullsRepository(ctx, result)
	if !readable {
		return
	}
	key := [2]string{strings.ToLower(repo), result.CommitSHA}
	if _, held := c.pulls[key]; held || c.headStoredAt(ctx, repo, result.CommitSHA) {
		return
	}
	freshness, err := delivery.ReadStoredCommitPulls(ctx, c.server.deps.Store.Pool, repo, result.CommitSHA, c.server.resultsNow())
	c.pulls[key] = freshness
	if err != nil {
		slog.Warn("dispatch: read a commit's answered pull request read", "repo", repo, "commit", result.CommitSHA, "error", err)
		return
	}
	if freshness != delivery.AnswerFresh {
		c.owe(delivery.OwedRead{Kind: delivery.OwedCommitPulls, Repo: repo, SHA: result.CommitSHA, Freshness: freshness})
	}
}

// pullsRepository is the repository the record took result's commit to be of, and whether its
// stored answer permits an owed read: a linked repository first, else the issue's resolved one.
func (c *comparisonReader) pullsRepository(ctx context.Context, result displaymodel.CheckResult) (string, bool) {
	if linked := c.commitRepositoryName(ctx, result.CheckIssueKey, result.CommitRepo); linked != "" {
		answer := c.defaultBranchIn(ctx, linked)
		return linked, answer.permitsOwe()
	}
	repo, answered := c.repositoryOf(ctx, result.CheckIssueKey)
	if !answered || repo == nil {
		return "", false
	}
	answer := c.defaultBranchIn(ctx, *repo)
	return *repo, answer.permitsOwe()
}

// pullsUnread is true only where oweUnplacedPulls needed a commit's pull requests and no answered
// read of that commit has ever been stored. A stale answered read still answers as its stored rows
// stand.
func (c *comparisonReader) pullsUnread(ctx context.Context, result displaymodel.CheckResult) bool {
	repo, permitted := c.pullsRepository(ctx, result)
	if !permitted {
		return false
	}
	answer, read := c.pulls[[2]string{strings.ToLower(repo), result.CommitSHA}]
	return read && answer == delivery.AnswerMissing
}

// headStoredAt is whether a stored open or merged head names this commit, memoized per request.
// A failed database read answers that one may exist, so it owes no GitHub read.
func (c *comparisonReader) headStoredAt(ctx context.Context, repo, sha string) bool {
	memo := [2]string{repo, sha}
	if stored, memoized := c.storedHeads[memo]; memoized {
		return stored
	}
	stored, err := delivery.HeadStoredAt(ctx, c.server.deps.Store.Pool, repo, sha)
	if err != nil {
		slog.Warn("dispatch: read the stored pull request heads of a commit",
			"repo", repo, "commit", sha, "error", err)
		stored = true
	}
	c.storedHeads[memo] = stored
	return stored
}

// repositoryOf is checkIssueRepository read once per read of the results: the repository the
// check's issue resolves to, and whether the resolve answered at all. The memo keeps the three
// states apart as the resolve states them, so an issue that resolves to none, a resolve that
// failed and a repository each cost one resolve rather than one per result — and the failed
// one is never read again as an issue that resolves to no repository.
func (c *comparisonReader) repositoryOf(ctx context.Context, issueKey string) (*string, bool) {
	if memoized, held := c.repos[issueKey]; held {
		return memoized.repo, memoized.answered
	}
	repo, answered := checkIssueRepository(ctx, c.server.deps.Store.Pool, issueKey)
	c.repos[issueKey] = repositoryAnswer{repo: repo, answered: answered}
	return repo, answered
}

// storedDefaultBranch reads a repository's row without owing its default branch. The merged-pull
// and hold reads use it only to refuse other owes where the repository is stored unreadable. With
// no App key it reads no row and answers unreadable with no name, so it permits no owe of the
// repository (permitsOwe) and leaves every missing branch answer unseen (onBranch).
func (c *comparisonReader) storedDefaultBranch(ctx context.Context, repo string) defaultBranchAnswer {
	key := strings.ToLower(repo)
	if answer, held := c.defaults[key]; held {
		return answer
	}
	answer := defaultBranchAnswer{freshness: delivery.AnswerFresh}
	if c.server.deps.GitHub != nil {
		stored, err := delivery.ReadStoredDefaultBranch(ctx, c.server.deps.Store.Pool, repo, c.server.resultsNow())
		answer = defaultBranchAnswer{branch: stored.Branch, readable: stored.Readable, freshness: stored.Freshness, failed: err != nil}
		if err != nil {
			slog.Warn("dispatch: read the stored default branch", "repo", repo, "error", err)
		}
	}
	c.defaults[key] = answer
	return answer
}

// defaultBranchIn answers the stored row, including a stale one, and owes a missing or stale
// read, as the owe says. A missing row is unknown, not a repository refusal. With no App key it is
// unreadable with no name (storedDefaultBranch) and owes nothing.
func (c *comparisonReader) defaultBranchIn(ctx context.Context, repo string) defaultBranchAnswer {
	answer := c.storedDefaultBranch(ctx, repo)
	if !answer.failed && answer.freshness != delivery.AnswerFresh {
		c.owe(delivery.OwedRead{Kind: delivery.OwedDefaultBranch, Repo: repo, Freshness: answer.freshness})
	}
	return answer
}

// onBranch answers the stored commit/branch pair and owes its read where stale or missing, as the
// owe says. A stored unreadable repository owes no comparison; its missing default-branch answer
// is unknown and any other missing branch is unseen. With no App key every repository answers
// unreadable with no default branch named (storedDefaultBranch), so a missing answer is unseen.
func (c *comparisonReader) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	memo := [3]string{strings.ToLower(repo), branch, sha}
	if answer, held := c.commits[memo]; held {
		return answer
	}
	answer, freshness, err := delivery.ReadStoredCommitOnBranch(ctx, c.server.deps.Store.Pool, repo, branch, sha, c.server.resultsNow())
	if err != nil {
		slog.Warn("dispatch: read a commit's stored branch answer", "repo", repo, "branch", branch, "commit", sha, "error", err)
	}
	repository := c.storedDefaultBranch(ctx, repo)
	if freshness == delivery.AnswerMissing && repository.unreadable() {
		answer = delivery.BranchUnseen
		if branch == repository.branch {
			answer = delivery.BranchUnknown
		}
	}
	if err == nil && repository.permitsOwe() && freshness != delivery.AnswerFresh {
		c.owe(delivery.OwedRead{Kind: delivery.OwedCommitOnBranch, Repo: repo, Ref: branch, SHA: sha, Freshness: freshness})
	}
	c.commits[memo] = answer
	return answer
}
