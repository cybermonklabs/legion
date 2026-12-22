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

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/poolguard"
)

// results_comparison.go says what each check compares its results with and where each result's
// commit stands against that; whether a pass of the check stands is results_pass_stands.go's, the
// heads a `before_merge` check compares with are results_head_bases.go's (headBases), and the merge
// of the work a branch check's commit must hold is results_merge.go's (mergeOn, holds). It holds
// no policy about GitHub: what is asked, how long an answer is believed and what is written back
// are delivery's (delivery/branch.go, delivery/merges.go, delivery/commit_pull_reads.go,
// delivery.Attributor.HeadsAttributedTo, delivery.Attributor.ReadThroughCommitPulls). What lives
// here is the choice of bases (comparedWith, branchBases, branchesIn) and one memo per read, so a
// tab listing twenty results against a handful of commits costs a handful of round trips.
//
// A read-only caller's read (model.Credential.ReadOnly) asks GitHub what a writer's read made at
// the same moment asks and answers what it answers, and stores nothing: no pull_request_heads or
// branch_commits row and no event, and no claim, hold, seen mark or default branch in this
// process's caches, so it keeps nothing it learned after its request (plan D32). Two things of the
// process change as they do for any read, since neither changes an answer or a GitHub call: the
// GitHub client's token cache fills as its calls mint installation tokens
// (githubapp.Client.RepositoryToken), and a lapsed hold it reads is deleted, as a writer's read
// deletes it (delivery.Branches' unseenHeld and isDefaultBranch). It reads what holds a commit's
// claim (server.commitPulls.Held) without taking one, and what GitHub answered its own
// read-throughs it passes to the rest of its own request: each read of the stored heads runs the
// writer's own statement over the stored rows with that request's answers laid on
// (comparisonReader.answers), and its branch reads carry the default branch and the pairs refused
// as unseen that its own reads found (comparisonReader.carried), at each place a writer's read
// reads a row or an entry its own read stored, in the writer's order and before the same exits,
// so the two make the same GitHub calls and give the same answer.
//
// A discovery of a result commit's pull requests that did not answer is a fact of the read
// (comparisonReader.failedDiscoveries), never a commit no pull request heads: checks whose
// required heads or branch merge requirements it could change read unknown for read_failed,
// while a `before_merge` head the check already names keeps its own state.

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
// Three answers the surface used to collapse into one are kept apart here. A check with nothing
// to compare with — an issue that resolves to no repository, and a `before_merge` check whose
// issue holds no pull request at all — names model.ReasonNoPullRequestOrBranch, and its
// results stand at no basis, so no pass of it stands. A check Dispatch can compare nothing of
// names model.ReasonRepositoryUnreadable, and every result of it is unknown: a `before_merge`
// check whose repository the App cannot read, where nothing can have taught Dispatch that
// commit's pull request, so "no head" is no evidence that the work has moved on; and a branch
// check of a repository no read of this process ever named a default branch for whose issue
// merged into no named branch either, where there is no branch at all to ask a stored answer
// about. A branch check Dispatch can name a branch for goes on comparing with it while the
// App cannot read the repository, since the stored answer is keyed by that name and a yes
// stands for good (branchBases). Dispatch's own failed read is model.ReasonReadFailed for the
// same reason: the read of the merges of an issue, the resolve of the repository the check's
// issue names at all (repositoryOf), and a read of the repository itself that failed for any
// reason but the App not seeing it, a 5xx or a rate limit (delivery.RepositoryReadFailed), among
// them. A database hiccup or a GitHub one must not make a reviewer refuse an approval.
//
// Where the reader was given a commit (?at=), that one commit is the only basis of every check
// of the issue and the comparison makes no read of GitHub at all: the reader asked what the
// results say about one commit, and nothing about that question turns on what GitHub holds now.
// The check runs of a check CI proves are read apart from this reader (deriveCIResults).
//
// The repository each issue resolves to, its default branch, the merged pull requests of each
// issue in each repository and the merge of its work on each branch, the pull request heads of
// each issue, the stored heads of each repository-and-commit pair and GitHub's answer about each
// repository, branch and commit, and about each commit holding each merge, are each read once per
// read of the results, and so are the repositories each issue links a merged pull request in. The
// branch is in the key of GitHub's answer about a commit, and not the repository and the commit
// alone, because one issue's Verification document may hold an `after_merge` check and a
// `default_branch` check with a result at the same commit: two questions, with two answers, that
// one key for both would collapse into whichever was asked first. Across reads, a repository's
// default branch, a commit's place on a branch, whether a commit holds a merge and the last
// read-through of a commit's pull requests are held by delivery (server.branches, branch_commits,
// commit_holds, server.commitPulls and, for every process, commit_pull_reads).
// A read-only caller's read writes none of those: it reads them as a
// writer's read does, and carries what a writer's read would write for the rest of its own
// request alone (answers, carried).
type comparisonReader struct {
	server *server
	// log is where the read's own code writes its lines, and where the attributions and stamps of
	// the reads its request memo runs write theirs (delivery.CommitMessageReads.Logger): the
	// server's logger naming the read's log_id, its request's (accesslog.LogID) or one of its own
	// where its context carries no request, as the merge bot gate's reads do (resultsLog). The lines
	// written through log are found by the read's id, and so never confused with those of a read
	// beside it; which other lines carry that id is
	// docs/site/src/content/docs/dispatch/server/access-log.md's.
	log *slog.Logger
	// causes is what the read's failed reads left its checks, and which of them it served
	// (results_causes.go).
	causes readCauses
	// readOnly is whether the request the reader reads for was made with a read-only credential
	// (model.Credential.ReadOnly), read once when the reader is made from the caller the read-only
	// gate put on the request's context (refuseLimitedToken): the gate puts every caller that can
	// be read-only there, a broker-issued token and a personal token alike, and a cookie, the
	// shared token and a service-account token never are. optionalActor answers the handler the
	// same caller, and it cannot change within one read.
	readOnly bool
	// at is the one commit the reader named, and noCommitNamed where it named none.
	at             string
	repos          map[string]repositoryAnswer
	defaults       map[string]defaultBranchAnswer
	bases          map[comparisonKey]comparison
	issueHeads     map[string][]delivery.AttributedHead
	gateHeads      *gateOpenHeads
	partBranches   map[string]model.CheckBranchSet
	headGeneration uint64
	linkedBases    map[[3]string]comparison
	linkedMerges   map[string]linkedMergesAnswer
	mergeSets      map[[2]string]mergeSet
	merges         map[[3]string]mergeAnswer
	holdAnswers    map[[3]string]heldAnswer[delivery.HoldAnswer]
	readThroughs   map[[3]string]struct{}
	commits        map[[3]string]heldAnswer[delivery.BranchAnswer]
	// branchFetches holds only unapplied pure fetches, never memoized branch answers. onBranch
	// consumes one through delivery's full serial read before adding an answer to commits.
	branchFetches map[[3]string]*delivery.BranchComparison
	// headCI is the read of each check CI proves at each head it was read at, by the check's block
	// id and then by the head's repository and commit (deriveCIResults), which answer gives each
	// subject of it.
	headCI map[string]map[ciHeadKey]*model.CheckCI
	// fills is the read's memo of the merged pull request rows it read again (fillMergeTimes,
	// refreshMerge, resolveUnproven), the one listCheckResults made before deriveCIResults, so the
	// reader refreshes no row twice.
	fills   *mergeTimeFills
	deploys map[string]currentDeploysAnswer
	// answers is what GitHub answered this read's own read-throughs where the read stored none
	// of it (readThroughHead): every answer of a read-only caller's read, and of a writer's read
	// the answers it holds no stored row for, one another read's claim kept it from storing or
	// one its store refused. Every read of the stored heads, of the merged branch, in the issue's
	// own repository and in a linked one, and of the newest head a check CI proves is derived at,
	// runs the writer's statement over the stored rows with these laid on
	// (delivery.Attributor.HeadsAttributedTo and the reads beside it), and a commit's branch
	// answer reads a merge among them as its yes (delivery.Branches.ApplyCommitOnBranch), which is
	// what a writer's read reads once its read-throughs have stored them. A writer's read that
	// stores all it finds leaves this empty, which reads the stored rows alone. It is dropped with
	// the read.
	answers delivery.HeadAnswers
	// carried is what a read-only caller's branch reads carry for this read alone in place of what
	// a writer's read writes on server.branches: the default branch its own read of a repository
	// found, and the pairs a compare read of its own was refused as unseen
	// (delivery.BranchCarry). It is dropped with the read.
	carried delivery.BranchCarry
	// spellings is the one spelling this read walks each linked repository by, by its name
	// lowercased: the first spelling of it the read met (spelledOnce, which commitRepositoryName,
	// commitRepositoryOf and linkedBranchBases name the repository through). Two results' rows can
	// spell one repository in two cases, which GitHub reads as one repository, while this read's
	// memos and delivery's caches (delivery.Branches, server.commitPulls) key a repository as it is
	// spelled. So every walk, memo and delivery call reached from a linked result names it by this
	// one spelling: each GitHub key is fetched once in a read, and delivery's caches see one name.
	// Each answer still names the repository as the result's own row does (commitRepository.named).
	spellings map[string]string
	// askedPulls is each repository-and-commit pair whose read-through discover finished at
	// application time, a refused claim included, with the causes discover answered for it, none
	// where it answered none; a failure readThroughHead's recheck finds after discover is not kept
	// here. Both credentials use it so two issues sharing a pair cannot spend the same fetched
	// answer twice or fetch it again after the first application. A second issue's read-through
	// first reads the stored heads for itself: where that read fails, its discovery fails for it;
	// where it finds rows at the commit and none is unattributed for that issue, it reads its bases
	// again and fails nothing; else its discovery fails for the first's causes where discover
	// answered any, and for each row unattributed for it where discover answered none.
	askedPulls map[[2]string][]readCause
	// messages is this read's memo of the commit-message reads its attributions make, shared by
	// its speculative reads, its walk and its merge-time refreshes (fills), so the read pages one
	// pull request's commits once however many of its commits name that pull request, and whether
	// or not a refresh of it named it first (delivery.CommitMessageReads). It is dropped with the
	// read. A writer's fills the process's memo of whole histories (CommitMessageReads.Writer); a
	// read-only caller's fills nothing.
	messages delivery.CommitMessageReads
	// scope is this read's memo of its own database work, beside messages: the facts of the row its
	// last store wrote for each pull request, its attributions' candidates and the branch_commits
	// rows it read, so it does not send again a statement whose outcome it already holds: a store
	// skips a write whose facts its last store of the pull request wrote, a candidates read takes an
	// earlier read of the same key, waiting while that one is under way, and a branch read takes a
	// row an earlier read answered, though two branch reads side by side can each read it
	// (delivery.ReadScope). A read that failed is read again, and a refresh writes past it
	// (delivery.Attributor.RefreshPullRequestHead). readIssueChecks carries it on the read's
	// context, and it is dropped with the read.
	scope delivery.ReadScope
	// recorded is whether the read recorded an answer for every process (recordAnswered), after
	// which it sweeps the expired records once (sweepAnswered).
	recorded bool
	// failedDiscoveries is, by check issue, the repositories, lowercased, where a discovery of a
	// result commit's pull requests failed in this read (discoveryFailed), each with the causes it
	// failed for: the read of the repository itself failed for a reason other than the App not
	// seeing it, the read of the commit's pull requests failed (GitHub's answer did not come, a page
	// passed its bounds, or a read of Dispatch's own database inside it failed), the read of the
	// stored heads failed, a claim's failed mark refused the read, GitHub named an open or merged
	// pull request headed past the commit whose attribution its read could not complete and which
	// credits another issue or none, or the commit still holds such a row whose attribution is
	// incomplete; beside such a cause, a store of GitHub's answer that failed is kept as one more
	// (dependencyStore). Checks whose heads or merge requirements the discovery could change compare
	// unread (headBases, branchBases).
	failedDiscoveries map[string]map[string][]readCause
	// unprovenCauses is, by pull request (mergeRowOf), the cause resolveUnproven left each
	// unproven head or merge it listed: its read again's error, GitHub's refusal of that read or of
	// one within the span (refusedRecently), naming the refused read where the row holds its stamp,
	// its history read's error, or errStillUnproven where it holds none of these, a row the
	// request's end or the pool guard passed over among them. A not-known answer taken from such a
	// row names it (unprovenCause).
	unprovenCauses map[mergeRow]readCause
	// ciCauses is, by check block id, the causes deriveCIResults left the check's CI or a subject of
	// it unread for: what the read of its heads met where it could not order them, a head whose
	// credit no whole read proved (unprovenCause), or a failed read of a head's check runs. answer
	// serves them where the check's answer rests on a read that did not answer
	// (restsOnNotKnownRead).
	ciCauses map[string][]readCause
	// mergeCauses is the causes each answer of merges met (mergeOn), by its key.
	mergeCauses map[[3]string][]readCause
	// completionMark is how many claims had completed when the reader was made, before it read any
	// bases (delivery.CommitPullReads.Completions): a pair another read's claim completed after it
	// may hold a stored head those bases lack, and one completed at or before it holds none
	// (readThroughHead, discover).
	completionMark uint64
	// answeredElsewhere is each repository-and-commit pair, by its repository lowercased, whose
	// stored answer from GitHub a writer's read of any process recorded as still standing
	// (delivery.AnsweredCommitPulls), read once before this read read any heads (learn), and
	// whether that record is a held answer (delivery.AnsweredCommitPulls tells). Such a pair is
	// held off GitHub as a completion at or before completionMark is, and its store is in this
	// read's bases already (answeredElsewhereHolds, discover).
	answeredElsewhere map[[2]string]bool
	// eventsArrive is whether the delivery intake applied a GitHub pull_request delivery within the
	// last delivery.CommitPullHeldMost (delivery.PullRequestEventsArrive), read once where a writer's
	// read first asks it (holdsUntilHeadMoves), and nil before it and after a read the request's end cut short.
	eventsArrive *bool
}

// An empty branches key means a whole-issue check for before_merge comparisons, and an empty repo
// key a check that names no repository in `ci_repo` (ciRepoScope).
type comparisonKey struct {
	issue, when, branches, repo string
}

// noCommitNamed is the `at` of a read that named no commit, which is every read but the one a
// reader pins to a commit of its own.
const noCommitNamed = ""

// comparison is what one check's results are compared with: the bases, in the order they are
// asked about, and the reason there are none where the list is empty. Exactly one of the two
// is filled in, and bases is never nil, so the answer carries an empty list rather than a
// null. unread records a discovery of a result commit's pull requests that failed
// (comparisonReader.failedDiscoveries) in a repository this comparison reads. For a
// `before_merge` check, a commit no basis names is unknown and no gate answer stands, since a
// head may be missing (headBases, commitStands). For a branch comparison of an issue with a
// known merge, it concerns this comparison's repository alone: that repository's results are
// unknown and the results of other repositories keep their answers (branchesIn, onNamedBranch).
//
// mergeUnread is set, beside the bases and reasons the comparison names anyway, for a branch
// check of an issue Dispatch knows no merge of where this read's discovery of a result commit's
// pull requests failed (branchBases, linkedBranchBases): the
// pull request the discovery missed may be the issue's first merge, which would give every basis
// a merge requirement and an `after_merge` check a branch to compare with. So every result is
// unknown for that reason (commitStands), and so is the gate's answer, also where the check holds
// no result (newestResultStands, liveResultStands). It is kept apart from unread because the two
// answer apart: unread leaves another repository's results and the newest-result order as they
// are, and mergeUnread leaves no result and no aggregate known.
//
// Which repositories count depends on the check's scope: a check scoped to the issue's own
// repository reads that repository's merges and failed discoveries alone, and every other branch
// check reads every repository's.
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
//
// unproven is the bases of a `before_merge` check compared with heads whose credit no whole read
// proved, as they stand after the read's own read of them where it made one (results_unproven.go),
// each by the repository its basis names, its commit and its number (basisKey): each stays a basis,
// and a result resultBasisAt places at it and the subject it is read unknown for read_failed.
//
// causes is what computing the comparison met (comparedWith, linkedBranchBases), which each later
// answer of the memo meets again, so every check it serves whose answer rests on a read that did
// not answer names them (answer, restsOnNotKnownRead).
type comparison struct {
	bases        []model.CheckBasis
	merges       []mergeAnswer
	linked       []model.CheckBasis
	reason       string
	unread       string
	mergeUnread  string
	subjects     []headSubject
	unordered    bool
	headReadErr  error
	ci           map[ciHeadKey]*model.CheckCI
	unproven     map[basisKey]bool
	live         bool
	program      string
	deploy       *displaymodel.CheckDeploy
	deployHolds  model.ResultCommitStands
	deployReason string
	causes       []readCause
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
// nil where it resolves to none, and the cause of a resolve that did not answer, nil where it
// answered (checkIssueRepository). The resolve that did not answer is kept apart from the issue
// that resolves to no repository because the two part every answer below: nothing to compare
// with is a fact about the work and leaves no pass standing, while a read Dispatch could not
// make is model.ReasonReadFailed and leaves the gate's question open. One nil for both is how
// a database hiccup came to read as "this work has moved on" (dispatch://INFRA-1522).
type repositoryAnswer struct {
	repo  *string
	cause *readCause
}

// defaultBranchAnswer is what the App last said about one repository: the name of its default
// branch, what that read said of Dispatch's access to it (delivery.Branches.DefaultBranchOf), and
// the error of a read that named none, nil where it named one or none was made. The name is kept
// beside the access because the surface names the branch it compared against, and the walk asks
// about it under that name.
type defaultBranchAnswer struct {
	branch string
	read   delivery.RepositoryRead
	err    error
}

// cause is why the read of repo answered no branch to compare with: the App not seeing it, or a
// read that failed.
func (a defaultBranchAnswer) cause(repo string) readCause {
	err := a.err
	if err == nil && a.read == delivery.RepositoryUnseen {
		err = errRepositoryUnseen
	}
	return readCause{key: causeKey{dependency: dependencyDefaultBranch, repo: repo}, err: cmp.Or(err, errRepositoryReadFailed)}
}

// newComparisonReader is the reader of one read of the results on ctx, which writes the lines of
// its own code through log (resultsLog), and gives log to its request memo (messages.Logger), which
// the attributions and stamps of its reads write through.
func newComparisonReader(ctx context.Context, s *server, at string, log *slog.Logger) *comparisonReader {
	reader := &comparisonReader{
		server: s, log: log, readOnly: readOnlyCredential(ctx) != nil, at: at, repos: map[string]repositoryAnswer{},
		defaults:       map[string]defaultBranchAnswer{},
		bases:          map[comparisonKey]comparison{},
		issueHeads:     map[string][]delivery.AttributedHead{},
		partBranches:   map[string]model.CheckBranchSet{},
		linkedBases:    map[[3]string]comparison{},
		linkedMerges:   map[string]linkedMergesAnswer{},
		mergeSets:      map[[2]string]mergeSet{},
		merges:         map[[3]string]mergeAnswer{},
		mergeCauses:    map[[3]string][]readCause{},
		holdAnswers:    map[[3]string]heldAnswer[delivery.HoldAnswer]{},
		readThroughs:   map[[3]string]struct{}{},
		commits:        map[[3]string]heldAnswer[delivery.BranchAnswer]{},
		fills:          &mergeTimeFills{log: log},
		askedPulls:     map[[2]string][]readCause{},
		spellings:      map[string]string{},
		unprovenCauses: map[mergeRow]readCause{},
		ciCauses:       map[string][]readCause{},
		// Taken before any bases are read, so a completion it counts is in every one of them.
		completionMark: s.commitPulls.Completions(),
	}
	reader.messages.Writer, reader.messages.Logger = !reader.readOnly, log
	reader.fills.readOnly, reader.fills.answers, reader.fills.messages = reader.readOnly, &reader.answers, &reader.messages
	return reader
}

// noMergedBranch is the base branch of a merged pull request row whose base_ref is empty: no
// branch to compare with, and no branch a merge of the work is on (mergeOn). It is spelled like
// delivery.DefaultBranch and means the opposite of it — "there is nothing here to ask about"
// rather than "ask about the repository's own default branch" — so each is named where it is
// used, and naming both is what makes that a decision of this file's rather than an agreement
// between two packages that either could end without a compiler saying so.
const noMergedBranch = ""

// noDefaultBranchNamed is what delivery.Branches.DefaultBranchOf answers for a repository no
// read of this process ever named a default branch for, which a deployment holding no App key
// makes of every repository: that branch is no branch to compare with, and none to ask a
// stored answer about either, since a branch_commits row is keyed by a name. The branch an
// issue merged into is named from the database and stands in its place where there is one
// (branchesIn). It is spelled like delivery.DefaultBranch and means the opposite of it, as
// noMergedBranch does, so each is named where it is used.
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
//
// Where the check's answer rests on a read that did not answer (restsOnNotKnownRead), the causes
// its answer met, and those its read of the check runs met (ciCauses), are served to it, which the
// read names once every check is answered (writeCauses).
func (c *comparisonReader) answer(ctx context.Context, check *displaymodel.CheckBlock) {
	causes := c.capture(func() {
		compared := c.comparedWith(ctx, *check)
		compared.ci = c.headCI[check.BlockID]
		check.ComparedWith = compared.served()
		check.ComparedNothing = compared.reason
		c.prefetchDefaultBranch(ctx, *check, compared)
		for index := range check.Results {
			result := &check.Results[index]
			moved := checkWordsMoved(check, result)
			result.CheckWordsMoved = &moved
			stands := c.commitStands(ctx, *check, compared, *result)
			result.CommitStands = &stands
		}
		markNotCounted(check, compared)
		check.PassStands = passStandsOf(*check, compared)
	})
	if restsOnNotKnownRead(*check) {
		c.serve(slices.Concat(causes, c.ciCauses[check.BlockID]), check.BlockID)
	}
}

// prefetchDefaultBranch covers the independent historical walk: exactly one relevant basis,
// already resolved as this repository's default branch. Multiple bases, a basis of a linked
// repository (a check `ci_repo` scopes to one) and linked results stay serial, so no comparison
// is speculated past an early exit or a non-default branch's unseen hold. Workers write indexed
// outcomes only; all reader maps and delivery state stay serial.
func (c *comparisonReader) prefetchDefaultBranch(ctx context.Context, check displaymodel.CheckBlock, compared comparison) {
	c.branchFetches = nil
	if c.at != noCommitNamed || check.When == docs.CheckWhenBeforeMerge || compared.reason != "" ||
		compared.unread != "" || compared.mergeUnread != "" ||
		len(compared.bases) != 1 || compared.merges[0].state == mergeAbsent {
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
	fetchSideBySide(ctx, c.server.callSlots(), len(keys), nil, func(fetchCtx context.Context, index int) {
		key := keys[index]
		reads[index] = c.server.branches.PrefetchDefaultBranchCommit(
			fetchCtx, c.server.deps.Store.Pool, c.server.deps.GitHub,
			c.answers, carry, key[0], key[1], key[2], c.server.resultsNow())
	}, nil)
	c.branchFetches = make(map[[3]string]*delivery.BranchComparison, len(keys))
	for index, key := range keys {
		if reads[index] != nil {
			c.branchFetches[key] = reads[index]
		}
	}
}

// fetchSideBySide runs fetch for each index below count, at most limit at once, the computation's
// cap of calls (server.callSlots), each on a hold mark of its own. It fetches no index refused
// answers true for, which it asks at the index's start, before the pool guard; none the pool guard
// refuses; and none once ctx has ended. Where ended is not nil, it is called for each index once
// its fetch has returned or the index was passed over, so a caller can use each fetch as it lands.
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

// checkWordsMoved reports whether check's words moved after result was recorded: both the digest
// and the changed version differ, so a check that another renderer version spelled and whose
// version stayed (refs.BlockIndexing.KeepRespelled) reads false. A read at a cut leaves it out
// (checksAtTheCut).
func checkWordsMoved(check *displaymodel.CheckBlock, result *displaymodel.CheckResult) bool {
	return check.SHA256 != result.CheckSHA256 && check.Version != result.CheckVersion
}

// comparedWith returns a check's bases, memoized by issue, when, repository scope and, for a
// before_merge check, its branch scope.
//
// The repository scope is the repository a check names in `ci_repo`, lower-cased (ciRepoScope),
// or "" where it names none. Ordinary and CI-derived checks share this applicability rule and memo.
//
// A reader that named a commit is answered that commit and nothing else, for every check of
// the issue and whatever its `when`, and no read of GitHub is made for it.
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
			// A refresh can remove a head from this issue or change the row ordering. Re-read
			// the whole head set; patching only the old slice's merge time keeps stale subjects.
			continue
		}
		c.bases[key] = compared
		return answer
	}
}

// clearHeadComparisons keeps every head-derived memo on the same learned head generation.
func (c *comparisonReader) clearHeadComparisons() {
	clear(c.bases)
	clear(c.issueHeads)
	clear(c.linkedBases)
	clear(c.linkedMerges)
	clear(c.mergeSets)
	clear(c.merges)
	clear(c.mergeCauses)
	c.headGeneration = c.fills.generation
}

// branchBases names the own branches and the merged linked repositories' branches. Placement
// walks only the bases of the result's repository, not this served union (onNamedBranch).
// With no known merge in the repositories the check counts, a failed discovery in one of them
// marks the whole comparison (mergeUnread) and keeps every basis it names: the missed pull
// request could be the merge that changes every branch's merge requirement. A check scoped to
// the issue's own repository counts that repository alone, and every other check counts every
// repository. An `after_merge` check of such an issue has no basis to keep, and reads
// read_failed for the not_merged the missed merge could change.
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
		missed := !merged && c.discoveryFailedFor(check.IssueKey, scope)
		var compared comparison
		switch {
		case !merged && check.When == checkWhenAfterMerge && missed:
			compared = noBases(model.ReasonReadFailed)
		case !merged && check.When == checkWhenAfterMerge:
			compared = noBases(model.ReasonNotMerged)
		default:
			compared = c.branchesIn(ctx, check, *repo, false, merged)
			if len(compared.bases) == 0 {
				compared = noBases(c.nothingReason(ctx, check.IssueKey))
			}
		}
		if missed {
			compared.mergeUnread = model.ReasonReadFailed
		}
		return compared
	}
	own := c.mergesIn(ctx, check.IssueKey, *repo, false)
	linked := c.linkedMerged(ctx, check.IssueKey)
	if !own.read || len(own.pulls) == 0 && !linked.read {
		return noBases(model.ReasonReadFailed)
	}
	merged := len(own.pulls) > 0 || len(linked.repos) > 0
	missed := !merged && c.discoveryFailedFor(check.IssueKey, "")
	var compared comparison
	switch {
	case !merged && check.When == checkWhenAfterMerge && missed:
		compared = noBases(model.ReasonReadFailed)
	case !merged && check.When == checkWhenAfterMerge:
		compared = noBases(model.ReasonNotMerged)
	default:
		compared = c.branchesIn(ctx, check, *repo, false, merged)
		if len(compared.bases) == 0 {
			compared = noBases(c.nothingReason(ctx, check.IssueKey))
			break
		}
		for _, repo := range linked.repos {
			compared.linked = append(compared.linked, c.linkedBranchBases(ctx, check, repo).bases...)
		}
	}
	if missed {
		compared.mergeUnread = model.ReasonReadFailed
	}
	return compared
}

// branchesIn chooses bases and their merge requirements in one repository. A default-branch
// check with no merge anywhere needs no merge. A repository with only linked work has no own
// merge to hold. An unordered set names its branches but never guesses their merge commits.
// Where the issue holds a known merge, a failed discovery in this repository leaves its
// requirements unread, without discarding the known bases or changing the results of another
// repository (onNamedBranch); with no known merge the caller marks the whole comparison instead.
func (c *comparisonReader) branchesIn(ctx context.Context, check displaymodel.CheckBlock, repo string, linked, merged bool) comparison {
	set := c.mergesIn(ctx, check.IssueKey, repo, linked)
	if !set.read {
		return noBases(model.ReasonReadFailed)
	}
	defaultBranch, _ := c.defaultBranchIn(ctx, repo)
	compared := comparison{bases: []model.CheckBasis{}}
	if merged && c.discoveryFailedFor(check.IssueKey, strings.ToLower(repo)) {
		compared.unread = model.ReasonReadFailed
	}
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

// nothingReason tells the four kinds of nothing apart for a check that named no basis: a
// resolve of the issue's repository that did not answer, an issue resolving to no repository,
// which has no pull request and no branch to compare with, one whose repository the App cannot
// see, which has a comparison Dispatch cannot make, and one whose repository's read failed for
// another reason (delivery.RepositoryReadFailed). The second leaves a pass standing at nothing,
// which is a no. The other three are unknown, and a reviewer reads each as a question Dispatch
// could not answer rather than as a verdict about the work: the App is the one to give the
// repository to, and a read that failed, Dispatch's own or GitHub's, is one to make again.
//
// The resolve is read before the App's own read because an issue whose repository Dispatch
// cannot name has no repository for the App to be asked about, and a failed resolve read as the
// App's refusal would be model.ReasonRepositoryUnreadable.
func (c *comparisonReader) nothingReason(ctx context.Context, issueKey string) string {
	repo, answered := c.repositoryOf(ctx, issueKey)
	if !answered {
		return model.ReasonReadFailed
	}
	if repo == nil {
		return model.ReasonNoPullRequestOrBranch
	}
	switch _, read := c.defaultBranchIn(ctx, *repo); read {
	case delivery.RepositoryUnseen:
		return model.ReasonRepositoryUnreadable
	case delivery.RepositoryReadFailed:
		return model.ReasonReadFailed
	}
	return model.ReasonNoPullRequestOrBranch
}

// learn teaches Dispatch the pull requests GitHub names for every result commit of the
// document that heads none of the pull requests it already holds, and, where any read-through
// stored or learned a head, found a stored head its bases lack at a result's commit, found that
// another read's claim on a result's commit completed after this read began, whose store its bases
// may lack (delivery.CommitPullReads.CompletedSince), or found a discovery failed
// (readThroughHead), reads the bases of every check again: such a head is
// now a row, and so a basis, a merge is now the branch an `after_merge` check compares with, and a
// failed discovery leaves the checks whose heads or merge requirements it could change unknown
// (headBases, branchBases). A read-only caller's read stores no pull request head: it reads the
// bases again as they would stand had it stored what GitHub named (answers), so the same heads
// are its bases too. Every check is answered on the heads as they stand after this read's
// read-throughs, both callers alike.
//
// It is what stops a result recorded at a commit before any pull request carried it from
// standing at no basis for ever (dispatch://INFRA-1240). It runs over the whole document
// before any check is answered, so a head learned from one check's result can be
// a basis of another check or make a whole-issue check not yet due. CI derives
// only after learning has finished.
//
// A reader that named a commit asks GitHub nothing at all, and learns nothing here.
//
// Before it reads any heads, where Dispatch holds a GitHub App, it reads which result commits a
// writer's read of any process recorded as answered (readAnsweredElsewhere), so each store such a
// record stands for is in every heads read after it. Before any read-through it reads again, where
// it can, each head and merge of the checks' issues whose credit no whole read proved and that the
// issue's heads read lists (resolveUnproven): none whose stamp records a read GitHub refused within
// the span (refusedRecently), and none where Dispatch has no GitHub App, the issue's heads read
// fails, or the request's end or the pool guard passes it over. So the bases it plans and walks by
// are the corrected ones wherever that read proved or moved a row.
//
// It then plans which result commits' pull requests to ask GitHub about and starts those fetches in
// the background (prefetchCommitPulls), and walks the results while they run: the walk applies a
// planned commit's answer once that commit's fetch has landed, in the planning order and under the
// decisions it makes for an answer it asks for itself (readThroughHead), so its stores run while
// later fetches are still under way. It waits for every fetch before it keeps the answers of a
// request cut short (keepFetched) and before it returns, so none of its fetches runs on into the
// answer phase. An installation lookup or a grant read a fetch started is the GitHub client's
// shared fetch (githubapp's ttlCache.get), which runs on after it, under a bound of its own, for
// its other callers.
//
// Only a `before_merge` check reaches GitHub this way, since a check compared with branches
// is compared with no head. The memo is readThroughKey's: a result read through once in this read
// is never read through again, whichever check holds it and whenever it was recorded, while a
// result of the issue's own repository and one of a linked repository at one commit are each read
// through their own repository. A result at a head an earlier read-through of this read learned,
// or another read stored, is held off GitHub by that head (readThroughHead's stored-heads check).
//
// Where its walk, or keepFetched where the request ended, recorded an answer for every process, it
// then sweeps the expired records once (sweepAnswered).
func (c *comparisonReader) learn(ctx context.Context, checks []displaymodel.CheckBlock) {
	if c.at != noCommitNamed {
		return
	}
	c.learnPartBranches(checks)
	if c.server.deps.GitHub != nil {
		c.readAnsweredElsewhere(ctx, checks)
	}
	c.resolveUnproven(ctx, checks)
	fetches := c.prefetchCommitPulls(ctx, checks)
	if c.server.resultsPrefetched != nil {
		c.server.resultsPrefetched()
	}
	if len(fetches.reads) > 0 {
		// Planning read every check's bases before any application. The serial read computes a
		// comparison only when its walk reaches it, after the applications before it, so the head
		// memos go back to the state the walk starts from.
		c.clearHeadComparisons()
	}
	learned := false
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		compared := c.comparedWith(ctx, check)
		for _, result := range check.Results {
			if c.resultBasisAt(ctx, check.IssueKey, compared, result) != nil {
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

// sweepAnswered drops, once the walk, and keepFetched where the request ended, have recorded this
// read's answers for every process, the commit_pull_reads rows whose hold has ended and that no
// other transaction holds (delivery.SweepCommitPullReads): once for the read, where it recorded
// any. It runs on the request's values without its cancellation, bounded by recordAnsweredBound,
// as each record the walk makes is (keepFetched's records share keepFetchedBound), since the
// request may have ended. A sweep that fails is logged: the rows it left refuse nothing, and the
// sweep of the next read that records an answer drops them.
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

// keepFetchedBound bounds the stores of the answers a read cut short had in hand. A database that
// stops answering cannot hold the read's slot (takeResultsRead) for ever; a pass the bound cuts
// keeps what it applied before it.
const keepFetchedBound = 30 * time.Second

// keepFetched keeps, for a writer's read whose request ended under learn, once every fetch has
// returned, each answer its speculative reads (prefetchCommitPulls) had from GitHub before the
// request ended, for a pair whose read-through the walk did not finish (askedPulls). It follows the
// planning order, discarding an answer at a head an earlier application already stored as the walk
// does. It applies each remaining answer whose claim it is granted under that claim
// (storeClaimed), and passes over a pair another read's claim holds or whose stored heads it cannot
// read. A stored answer completes or settles the claim, and where the claim accepts that, the read
// records the pair as answered for every process (delivery.RecordCommitPullAnswered); a record
// that fails is logged. A read of the commit's pull requests that failed (GitHub's failure, a
// failed token mint, the database's inside it, or the read's own GitHub deadline), or an answer
// naming an open or merged pull request past the commit whose attribution its read left
// incomplete (unattributedPast), fails the claim, but where the read's own GitHub deadline cut
// every read behind those causes it releases it (cutByTheDeadline). A store that fails releases
// the claim, or fails it where such a cause stands, and a store keepFetchedBound cuts releases it
// and ends keepFetched. So the next read on this process asks GitHub about the rest of the commits
// alone; a read on another process does the same, but for a pair whose claim failed or whose
// record did not commit, which only this process holds (delivery.CommitPullReads lives in its
// memory). A read that needs longer than its caller waits so finishes after a few asks rather than
// asking GitHub again from the first commit at each. It asks GitHub nothing: a fetch the request's
// end reached before it returned (commitPullRead.whole) was cut short rather than answered, and
// nothing is applied for it, nor for a fetch passed over unfetched. It runs on the request's
// values without its cancellation, bounded by keepFetchedBound, since the request that would have
// bounded it has ended. A read-only caller's read keeps nothing, as it stores nothing.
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

// readThroughKey is learn's memo key of a result, which prefetchCommitPulls plans by too: the
// result's issue, the repository its commit is taken to be of as commitRepositoryName names it
// without reading GitHub ("" for the issue's own), and the commit. Two rows that spell one linked
// repository in two cases share a key, since commitRepositoryName names it by the one spelling
// this read walks it by (spellings). A result of the issue's own repository and one of a linked
// repository at one commit have two keys, since each is read through its own repository and each
// repository's discovery can fail apart. GitHub's own keys are the repository and the commit, so
// each is still fetched once (askedPulls, planned).
func (c *comparisonReader) readThroughKey(ctx context.Context, result displaymodel.CheckResult) [3]string {
	return [3]string{result.CheckIssueKey, c.commitRepositoryName(ctx, result.CheckIssueKey, result.CommitRepo), result.CommitSHA}
}

// commitPullRead is one planned pure fetch and its outcome. Only learn's walk may apply it, and
// keepFetched where the request ended before the walk finished its read-through of the pair
// (askedPulls): before the walk reached it, while the walk waited for it to land, or while the
// walk's store of it was under way. issue is the issue of the result the fetch was planned for,
// whose read-through the walk would have applied it to first; order is that fetch's place in the
// plan; and whole is whether the fetch returned while its request stood, so no part of it was cut
// short by the request's end. landed is closed once the fetch has written pulls, err, fetched and
// whole, or was passed over unfetched, and none of the four is read before.
type commitPullRead struct {
	repo, sha, issue string
	order            int
	landed           chan struct{}
	pulls            delivery.CommitPulls
	err              error
	fetched, whole   bool
}

// commitPullFetches is what prefetchCommitPulls planned: each planned read by its repository and
// commit, whose fetch runs in the background, and done, closed once every fetch has returned. Its
// zero value plans nothing.
type commitPullFetches struct {
	reads map[[2]string]*commitPullRead
	done  chan struct{}
}

// landed is the read planned for pair once its fetch has landed, or the zero read where pair was not
// planned, and false where ctx ended first.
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

// wait returns once every fetch has returned.
func (f commitPullFetches) wait() {
	if f.done != nil {
		<-f.done
	}
}

// prefetchCommitPulls plans, from the state the walk starts from (after resolveUnproven) and
// without claiming, which result commits' pull requests to fetch from GitHub ahead of the walk,
// and starts those fetches in the background. A head present now can move away by the time an
// answer is applied, and an absent one can be learned by an earlier application: the walk in learn
// still owns both decisions, and applies an answer only once its fetch has landed (readThroughHead).
// A discarded answer costs its whole fetch, including attribution's commit-message reads, which
// the read's memo shares with the walk (messages). A commit a stored head names is fetched only
// where that row is unattributed for the result's issue, as the walk reads it through. Nor is a
// pair fetched that a writer's read of any process recorded as answered (answeredElsewhere), which
// learn reads before any heads.
// Two requests planning before either claims can both fetch a pair; only apply takes the claim.
// A result is planned once, by learn's memo key (readThroughKey).
//
// The fetches run side by side under the read's call slots (fetchSideBySide), which the walk's own
// asks share. They run on a hold mark of their own, taken from the request's context as
// deliverBroadcast takes one, so a connection the walk holds on the request's mark while they run
// never refuses a fetch (poolguard.ForConcurrentRead). A mark of their own is sound because the walk
// holds no connection while it waits on a fetch, so no fetch waits for a connection the walk keeps
// from the pool while the walk waits for it. That mark keeps the request's values, so the fetches'
// statements and GitHub calls still count on the request's line. They read the read's answers as
// planning left them (delivery.HeadAnswers.Clone), since the walk adds to those while they run. A
// fetch the pool guard refuses, that a test refuses at its start (resultsFetchRefused), or that
// the request's end passes over lands unfetched, and the walk reads its commit through as one
// planning did not plan (readThroughHead), asking GitHub itself where nothing holds the pair off.
func (c *comparisonReader) prefetchCommitPulls(ctx context.Context, checks []displaymodel.CheckBlock) commitPullFetches {
	if c.server.deps.GitHub == nil {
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
			if c.resultBasisAt(ctx, check.IssueKey, compared, result) != nil {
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
			candidates = append(candidates, commitPullRead{repo: repo, sha: result.CommitSHA, issue: result.CheckIssueKey})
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
	var refused func(index int) bool
	if hook := c.server.resultsFetchRefused; hook != nil {
		refused = func(index int) bool { return hook(reads[index].repo, reads[index].sha) }
	}
	fetching, answers := poolguard.ForConcurrentWorker(ctx), c.answers.Clone()
	go func() {
		defer close(fetches.done)
		fetchSideBySide(fetching, c.server.callSlots(), len(reads), refused, func(fetchCtx context.Context, index int) {
			read := &reads[index]
			read.pulls, read.err = c.server.deps.Attributor.ReadCommitPulls(
				fetchCtx, c.server.deps.Store.Pool, c.server.deps.GitHub, &c.messages, answers, read.repo, read.sha, c.server.resultsNow())
			read.fetched, read.whole = true, fetchCtx.Err() == nil
			if c.server.resultsFetched != nil {
				c.server.resultsFetched(read.repo, read.sha)
			}
		}, func(index int) { close(reads[index].landed) })
	}()
	return fetches
}

// plannedHeads is the heads stored at the commits of reads (delivery.HeadsStoredAt), read once
// for each repository and issue, with this request's answers laid on: by the repository and the
// issue, each commit's rows. A repository and issue whose read failed is absent, so none of its
// commits is fetched ahead of the walk, whose own read of each commit decides it, as one that
// fails decides it (readThroughHead). It reads on the read's own context, not a commit's
// (server.storedHeadsReadOn), since it reads many commits at once.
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

// readAnsweredElsewhere reads which of the document's before_merge result commits a writer's read
// of any process recorded as answered and still standing (answeredElsewhere). learn runs it before
// the read reads any heads, and a record is written once its store has committed, so every store
// such a record stands for is in the read's bases. A read of the records that fails is logged and
// holds nothing off GitHub.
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

// answeredElsewhereHolds is whether a writer's read of any process recorded the pair as answered,
// still standing when this read read the records, before it read any heads (answeredElsewhere), in
// a record this read takes.
// A claim's span and a settle hold every read, as this process's own would. A held answer holds
// only while the repository this request read keeps its name: a hold recorded before a rename ends
// at no head write, since a pull request's events then write its heads under the current name
// (delivery.UpsertPullRequestHead), which the stored heads under the name read do not show, so the
// read asks GitHub under that name as before the hold. A renamed repository records no held answer
// of its own (holdsUntilHeadMoves), and the first writer that asks after the rename replaces the
// hold with its short record (recordAnswered), which then holds every process. In the hold's last
// delivery.CommitPullSettledFor it reads as a settle and holds the read, as main's settle would.
// Each caller reads the repository first (readThroughRepository).
func (c *comparisonReader) answeredElsewhereHolds(repo, sha string) bool {
	held, answered := c.answeredElsewhere[[2]string{strings.ToLower(repo), sha}]
	if !answered {
		return false
	}
	return !held || !c.server.branches.RepositoryFacts(c.branchCarry(), repo).Renamed
}

// branchCarry is where this read's repository reads put what GitHub answered (defaultBranchIn):
// a read-only caller's carry, and nil for a writer's, whose reads put it in the process's cache.
func (c *comparisonReader) branchCarry() *delivery.BranchCarry {
	if c.readOnly {
		return &c.carried
	}
	return nil
}

// commitStands is where one result's commit stands: at one of the bases its check named, at
// another commit, or not known with the reason. It says nothing about the check's words, which
// answer carries beside it.
//
// A commit one of the bases names is the whole answer, whatever Dispatch can read now, but where
// resultBasisAt places it at a head whose credit no whole read proved, as it does only where no
// proven head it can place it at names the commit: such a result reads unknown for read_failed
// (comparison.unproven, results_unproven.go). A result a head's check run derived stands at that
// head's basis (derivedAt), so where two repositories are open at one commit, each one's derived
// result names its own pull request. Where the check named no basis, the reason it named none
// decides: nothing to compare with leaves the commit at another commit, while a repository
// Dispatch could not read leaves it unknown.
// Where the check named bases and none is this commit, a `before_merge` result turns on
// whether the repository the commit is taken to be of can be read at all, and a branch check
// walks the branches of that repository (onNamedBranch). Those two, beside learn's read-through
// of a `before_merge` result's pull requests (readThroughHead), are the only places here the
// repository a result's row takes its commit to be of is read, each through the one resolver
// (commitRepositoryOf): a check that named no basis of its own leaves such a result where its
// reason leaves every other, as passStandsOf leaves the check. An `other_commit` or `unknown`
// answer a linked repository decided names it as the result's own row spells it
// (model.ResultCommitStands.Repo, commitRepository.named), so a reader can tell it from one about
// the issue's own repository, and a read gives each row the answer a read of that row alone gives.
//
// A `before_merge` result whose commit is taken to be of a linked repository
// (commitRepositoryOf) is decided by that repository, as its record and its read-through are:
// unknown with model.ReasonRepositoryUnreadable where the App cannot see it, unknown for
// model.ReasonReadFailed naming it where its read failed for another reason, which the
// read-through records as a failed discovery in it (readThroughHead), and another commit
// otherwise, since a read-through of that repository would have taught Dispatch a pull request
// headed at the commit (commitRepository.read, the answer readThroughRepository reads for
// readThroughHead too). The issue's own repository has nothing to say about a commit of another
// repository: read through it, a result there would stand unknown for good wherever the App
// cannot read the issue's own.
//
// An issue that resolves to no repository is never unknown, whatever the check's `when`, but
// for a `before_merge` result whose row names a linked repository, which that repository decides
// as above, unknown where the App cannot read it. Dispatch holds every head it will ever hold for
// such an issue, since there is no repository to read one from, so a commit none of them names is
// another commit and not a question left open. A check compared with branches names no branch of
// such an issue either, whatever branch a merged row of it still carries (branchBases), so it is
// answered by the reason above and never by a walk.
//
// An issue whose resolve did not answer is unknown everywhere instead, and for the opposite
// reason: Dispatch cannot say whether there is a repository to read a head from, so a commit
// no head names is no evidence that the work moved on. Both nils were one answer here before
// dispatch://INFRA-1522, and a failed resolve read as the fact about the work.
//
// A `before_merge` check whose discovery of a result commit's pull requests failed this read
// (comparison.unread) leaves every result at a commit no basis names unknown for that reason,
// whether or not the check named a basis, since the pull request the discovery missed may head
// that commit; a result a basis names stands at it. The unknown answer names the linked
// repository a result is of only where this read's discovery failed in that repository
// (failedDiscoveries), since a reader takes the repository it names as the one whose read did
// not answer: a linked result left unknown by a failed discovery of another repository names none.
//
// A branch check with no known merge in the repositories it counts whose discovery failed in
// one of them (comparison.mergeUnread) is answered by the same arm, whatever bases it names:
// every result is unknown, naming a linked repository only where its discovery failed, with
// repository_unreadable taking precedence as above. With a known merge, the walk applies each
// repository's unread reason only to that repository's results (onNamedBranch).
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
	if basis := c.resultBasisAt(ctx, check.IssueKey, compared, result); basis != nil {
		if compared.unprovenAt(*basis) {
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
		}
		return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: basis}
	}
	if compared.unread == "" && compared.mergeUnread == "" {
		// A comparison left unread is answered below, whether or not it named a basis, so its
		// unknown answer can name the linked repository whose discovery failed.
		switch compared.reason {
		case model.ReasonNoPullRequestOrBranch, model.ReasonNotMerged, model.ReasonNoPullRequestOnBranches, model.ReasonNotYetDue:
			return model.ResultCommitStands{Answer: model.CommitOtherCommit}
		case model.ReasonRepositoryUnreadable, model.ReasonReadFailed:
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason}
		}
	}
	if c.at != noCommitNamed {
		return model.ResultCommitStands{Answer: model.CommitOtherCommit}
	}
	if check.When == docs.CheckWhenBeforeMerge || compared.mergeUnread != "" {
		// No basis names this commit. A discovery may have missed a required head or the merge a
		// branch result must hold, so an unread comparison stays unknown. An unreadable linked
		// repository takes precedence, since its result cannot be placed even if other reads
		// answer. Otherwise the repository the commit is of decides: a linked one's own read,
		// or nothingReason for the issue's own, which tells a failed read from an issue resolving
		// to no repository, whose stored heads are every head Dispatch will ever hold.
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

// resultBasisAt is the basis naming result's commit among compared's bases that is of the
// repository the commit is taken to be of (commitRepositoryName), and nil where none is: a basis
// naming no repository is of the issue's own, and one naming a repository is of that one
// (headBasis). So a result of the issue's own repository never stands at the head of a pull request
// of a linked one, nor a linked result at a head of the issue's own, whatever commit the two heads
// share. A commit no basis names reads nothing, and a basis a read names (`?at=`) is of every
// repository. Where the issue resolves to no repository, or its resolve did not answer, no basis
// can be told for the issue's own from a linked one, and the commit alone decides (basisAt). Of two
// such bases at the commit, a head whose credit is proven wins over one no whole read proved
// (comparison.unproven), which reads the result not known only where no proven head names it.
func (c *comparisonReader) resultBasisAt(ctx context.Context, issueKey string, compared comparison, result displaymodel.CheckResult) *model.CheckBasis {
	found := basisAt(compared.bases, result.CommitSHA)
	if found == nil || found.Kind == model.CheckBasisNamed {
		return found
	}
	ofRepository := func(model.CheckBasis) bool { return true }
	if own, answered := c.repositoryOf(ctx, issueKey); answered && own != nil {
		repo := c.commitRepositoryName(ctx, issueKey, result.CommitRepo)
		ofRepository = func(basis model.CheckBasis) bool { return strings.EqualFold(basis.Repo, repo) }
	}
	var unproven *model.CheckBasis
	for _, basis := range compared.bases {
		if basis.Commit != result.CommitSHA || !ofRepository(basis) {
			continue
		}
		if !compared.unprovenAt(basis) {
			return &basis
		}
		if unproven == nil {
			unproven = &basis
		}
	}
	return unproven
}

// onNamedBranch walks only the bases of the result's repository, even though the check serves
// the union of its own and linked bases. A branch counts the commit only if its merge requirement
// is met: no merge is needed for unmerged default-branch work, an absent merge cannot count,
// and a held merge must be in the commit's history. Equality holds without asking GitHub.
//
// A failed discovery in this repository leaves its merge requirements unread and the result
// unknown before any branch can place it; another repository's discovery changes nothing.
// A carried commit with an unknown merge or a failed containment read is unknown. A later
// branch can still place it. A failed branch read or a missing final branch leaves the answer
// unknown if none places it; branches with known absent merges are not asked about at all.
// Stored branch and containment answers remain usable when the App cannot read the repository.
// Unknown names repository_unreadable where the App cannot see the repository, and read_failed
// otherwise, a read of the repository that failed for another reason among them.
//
// A linked result is walked under the one spelling this read walks its repository by
// (commitRepository.linked), and its answer names the repository as the result's own row does
// (commitRepository.named), as a read of that row alone names it: the repository an `unknown` or
// `other_commit` answer names, and the branch it stands at where the check does not name that
// branch's repository among its bases (comparison.served) and only this walk asks about it. A
// branch the check names keeps the name the check gives it, the spelling of the link it comes
// from (branchBases), which a read of that row alone gives it too.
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
			return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.reason, Repo: owner.named}
		}
		walked, named = owner.linked, owner.named
	}
	if compared.unread != "" {
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: compared.unread, Repo: named}
	}
	defaultBranch, read := c.defaultBranchIn(ctx, walked)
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
			if rowNamed {
				carried.Repo = named
			}
			return model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &carried}
		}
		unknown = unknown || answer == delivery.BranchUnknown
	}
	if asked && (unknown || answer == delivery.BranchUnseen || defaultBranch == noDefaultBranchNamed) {
		reason := model.ReasonReadFailed
		if read == delivery.RepositoryUnseen && !unknown {
			reason = model.ReasonRepositoryUnreadable
		}
		return model.ResultCommitStands{Answer: model.CommitUnknown, Reason: reason, Repo: named}
	}
	return model.ResultCommitStands{Answer: model.CommitOtherCommit, Repo: named}
}

// readThroughHead teaches this read the pull requests GitHub names for a result's commit, and
// reports whether the read must read its bases again (learn): it stored or learned a head, a
// stored head its bases lack names the commit, another read's claim on the commit completed after
// this read began, so the head that read stored may be missing from this read's bases
// (delivery.CommitPullReads.CompletedSince), or the commit's discovery failed (discoveryFailed). A
// writer's read stores what GitHub named under
// server.commitPulls' claim, taken when the answer is applied, and ends the claim by what came of
// it. A read-only caller's read stores nothing and takes no claim, and passes GitHub's
// answer to the rest of its own request (answers). The read error, where there is one, is logged
// here once.
//
// Where planning fetches the commit's pull requests (prefetchCommitPulls), it waits for that fetch
// to land, or for the request's end, before it reads the stored heads and before it takes the
// claim, so the stored heads it reads follow the fetch and the claim is held only while the answer
// is applied. It holds no connection while it waits, which the fetches' own mark relies on. A pair
// planning did not plan, or whose fetch was passed over unfetched, it asks GitHub about itself where
// nothing holds it off (its repository unseen or its read failed, a stored head, another read's
// claim or record, an earlier issue's read-through of the pair, or the request's end), under the
// same call slots.
//
// It asks GitHub only where GitHub's answer can repair the result, since listCheckResults
// places every result of every check and the Verification tab reads them all again on every
// result.recorded. Two conditions rule out the commits no answer of GitHub's can repair, and
// each is a fact about the repository and the commit, never about the result that is being
// answered:
//
//   - The commit heads an open or merged pull request Dispatch holds (headStoredAt), whatever
//     issue that row is attributed to and whether it is attributed at all, unless the row is
//     unattributed for the result's issue (below): an incomplete write left its attribution,
//     crediting another issue or none. Such a row is one Dispatch keeps
//     current itself — the pull request's own `pull_request` events write it, the reconcile
//     reads it whenever a write leaves it unread, and offers it once per attribution rule
//     (delivery.ListStalePullRequestHeads) — so a read from here repairs nothing. This is a
//     child's result on its parent's tab: the row is the child's own pull request, attributed to
//     the child, and no answer of GitHub's puts that commit among the parent's heads, since the
//     issue a result was recorded on counts for nothing here. A closed-unmerged row is counted
//     for nothing, because the reconcile keeps none and a pull request closed at a commit does
//     not stop another opening from the same head. A row at the commit is a head this read's
//     bases lack, since no basis names the commit, and another read may have stored it after this
//     read took its bases, so the read reads them again.
//   - Or a writer's read has asked GitHub about that repository and commit and been told of no
//     pull request headed at it: of none at all, or of pull requests whose heads are other
//     commits, every such pull request read from every source of its attribution or credited to
//     the result's issue. A result there moves only once an open or merged head at the commit is
//     stored, and a `pull_request` event writes such a head, which ends the hold
//     (delivery.UpsertPullRequestHead). So where Dispatch hears those events
//     (holdsUntilHeadMoves), the answer holds every process until a head is written at the commit
//     or a backstop of at most delivery.CommitPullHeldMost passes (delivery.CommitPullHeldUntil),
//     which bounds what a lost delivery costs. Where it may hear of none, the answer naming a pull
//     request headed elsewhere is held for delivery.CommitPullSettledFor
//     (delivery.CommitPullReads.Settle, a completed hold Claim refuses from), and one naming none
//     for the claim's span alone, since a pull request may open at the commit a moment later. A
//     writer's read records each such hold for every process on the database
//     (delivery.RecordCommitPullAnswered), and a read of any process takes a pair recorded before
//     it read any bases as this process's own completion (answeredElsewhere, discover).
//
// What holds the pair decides what a read refused its claim answers the commit with, a writer's
// and a read-only caller's alike (discover):
//
//   - in flight: another read holds the claim and has not stored what GitHub answered it, so this
//     read answers the commit for its own request alone, from its own speculative read where it
//     made one and else from one ask of its own, adds the answer to answers, stores nothing and
//     waits on no other read: it never answers without the head the other read is finding;
//   - completed: another read stored GitHub's answer, or settled the commit. Where that read
//     completed after this one began (CompletedSince), this read reads the stored rows and its
//     bases again; else its bases and its first read of the stored heads hold that store already,
//     so it reads nothing again but a row left unattributed;
//   - failed: another read of this process failed its claim inside the claim's span (its read of
//     the commit's pull requests failed, or its answer named a pull request past the commit it
//     could not attribute: storeClaimed), so this read's discovery failed, and it asks GitHub
//     nothing.
//
// A read-only caller's read that nothing holds answers the commit for its own request alone, as
// one refused by a claim in flight does. A writer's read granted the claim stores GitHub's answer
// and completes the claim, recording a held answer's backstop for every process, or settles it
// where GitHub named a pull request whose head is another commit and Dispatch may hear of no event
// that moves it (storeClaimed). A read of the commit's pull requests that fails (GitHub's failure,
// the token mint's, or the database's inside it), after the part attributed before the failure is
// stored, fails the claim (Fail), which holds every read of this process inside the span off
// GitHub with the discovery failed, while a read on another process asks GitHub again; and so does
// an answer naming an open or merged pull request headed past the commit whose attribution its
// read could not complete and which credits another issue or none (unattributedPast): that pull
// request may be the issue's, and neither a settle nor a held answer may stand on it. Where the
// read's own GitHub deadline cut every read behind such a failure (cutByTheDeadline), which is no
// answer of GitHub's, the claim is released instead, and the discovery still fails. A store that
// fails after GitHub answered leaves the answer in answers, so this request answers as though it
// had stored it, and releases the claim where no such cause stands beside it, so the next read
// asks GitHub at once, or fails it where one does; what the store wrote before it failed stands.
// A request that ends before the walk finishes storing an answer releases its claim and leaves no
// terminal hold; heads StoreCommitPulls already committed remain. A successful store completes its
// claim and records the shared answer even if the request then ends (recordAnswered). Separately,
// keepFetched applies the speculative answers the walk had not applied under claims of its own.
//
// A discovery fails where the read of the repository failed for a reason other than the App not
// seeing it (delivery.RepositoryReadFailed, readThroughRepository), the read of the commit's pull
// requests failed (GitHub's answer did not come: a 5xx or a timeout after its retries, a refusal, a
// rate limit or the client's hold of one, a failed token mint, or the read's GitHub deadline; a
// page passed its bounds; or a read of Dispatch's own database inside it failed, which names its
// own dependency: failedInTheStore), the stored-heads read failed, a failed claim refused it,
// GitHub's answer named an open or merged pull request headed past the commit whose attribution
// its read could not complete and which credits another issue or none, or, after the read-through,
// the commit still holds such a row unattributed for the result's issue
// (delivery.StoredHead.Unattributed). The causes of that last are the history read of each pull
// request GitHub's answer holds at the commit whose attribution this read left incomplete
// (commitDiscovery.incomplete), or, where there is none, each such row, naming the read that left
// it so where the row holds its stamp (unattributedCauses). Checks whose heads or merge
// requirements the discovery could change then compare unread (failedDiscoveries, headBases,
// branchBases); a cancelled request is no failed discovery.
//
// Two tests cost nothing and bound the rest. A deployment holding no App key can ask nothing.
// A repository Dispatch cannot see is the unknown answer whatever GitHub would say, and the
// read of its default branch is the test (readThroughRepository), made once per repository per
// read of the results (defaultBranchIn's memo): for the issue's own repository it is the test
// commitStands makes next, so it decides here first and costs nothing twice. A read of it that
// failed for another reason is a failed discovery in that repository, recorded here with no ask
// of the commit's pull requests, since the pull request the read would have taught Dispatch may
// be one of the issue's heads. An issue resolving to no repository and a resolve that did not
// answer have no repository to read, and readThroughRepository answers them as one the App cannot
// see, which nothingReason then tells apart.
//
// The read is against the repository the result's commit is taken to be of (commitRepositoryOf):
// a linked repository the result's row names, and else the repository the check's issue resolves
// to (repositoryOf), the same issue headBases asks the stored rows about. Asked of the issue's own
// repository, a commit only a linked repository holds answers 422 on every read, and a linked
// pull request whose head reaches that commit after the record would never be learned. The read
// of the repository is that repository's own.
func (c *comparisonReader) readThroughHead(ctx context.Context, result displaymodel.CheckResult, fetches commitPullFetches) bool {
	if c.server.deps.GitHub == nil {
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
	unattributed := unattributedCauses(repo, sha, heads)
	switch {
	case err != nil:
		c.discoveryFailed(issue, repo, storedHeadsCause(repo, sha, err))
		return true
	case len(heads) > 0 && len(unattributed) == 0:
		// A stored head this read's bases lack names the commit, since no basis names it: another
		// read may have stored it after this read took its bases, so the bases are read again.
		return true
	}
	if failed, asked := c.askedPulls[pair]; asked {
		// Another issue's read-through of the pair applied what came of it already, and the
		// stored-heads read above reads what it applied.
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
	if len(causes) == 0 && (len(unattributed) > 0 || discovered.recheck) {
		heads, err := c.headStoredAt(ctx, repo, sha, issue)
		stillUnattributed := unattributedCauses(repo, sha, heads)
		switch {
		case err != nil:
			causes = []readCause{storedHeadsCause(repo, sha, err)}
		case len(stillUnattributed) > 0:
			causes = discovered.incomplete
			if len(causes) == 0 {
				causes = stillUnattributed
			}
		}
	}
	if len(causes) > 0 {
		c.discoveryFailed(issue, repo, causes...)
	}
	return discovered.learned || len(causes) > 0
}

// commitDiscovery is what one read-through of a commit came to (discover): whether the read must
// read its bases again (learned), the causes discover found the commit's discovery failed for,
// none where it found none (a failure readThroughHead's recheck finds after it is not among them),
// whether the request ended under it (cancelled), and whether what it applied can leave a row at
// the commit unattributed for the issue, so the stored heads are read again before the read
// trusts it (recheck), with the history read of each pull request GitHub's answer holds at the
// commit whose attribution this read left incomplete (incomplete), which readThroughHead names in
// place of the rows its recheck finds unattributed.
type commitDiscovery struct {
	learned, cancelled, recheck bool
	causes, incomplete          []readCause
}

// discover reads one commit's pull requests through for issue's result once nothing stored holds
// it off GitHub: under the claim a writer's read is granted (storeClaimed), and else as what holds
// the pair says (readThroughHead). A pair a writer's read of any process recorded as answered
// before this read read any bases (answeredElsewhere) is held as a completion at or before this
// read's mark is: its store is in this read's bases and its first read of the stored heads.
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
		// A completion counted at or before this read's mark is in its bases and its first read of
		// the stored heads already, so only a later one can teach it anything.
		if !c.server.commitPulls.CompletedSince(repo, sha, now, c.completionMark) {
			return commitDiscovery{}
		}
		return commitDiscovery{learned: true, recheck: true}
	case delivery.CommitPullFailed:
		failed, _ := c.server.commitPulls.FailedBy(repo, sha, now)
		return commitDiscovery{causes: []readCause{{key: causeKey{dependency: dependencyCommitPulls, repo: repo, commit: sha}, err: earlierReadErr(errClaimFailed, failed)}}}
	}
	// A claim in flight, or nothing: a read-only caller's read takes no claim, and a claim that
	// refused a writer's read can have ended between the two reads of it.
	return c.answerAlone(ctx, repo, sha, issue, now, read)
}

// pullsOf is GitHub's answer for sha's pull requests in repo as the read applies it at now: its
// speculative read where it made one, each head read at the application's moment, and else one
// ask of its own, through the read's commit-message memo.
func (c *comparisonReader) pullsOf(ctx context.Context, repo, sha string, now time.Time, read commitPullRead) (delivery.CommitPulls, error) {
	if !read.fetched {
		return c.server.deps.Attributor.ReadCommitPulls(
			ctx, c.server.deps.Store.Pool, c.server.deps.GitHub, &c.messages, c.answers, repo, sha, now)
	}
	// The fetch stamps its heads, but application is the serial read's observation moment.
	for index := range read.pulls.Heads {
		if read.pulls.Heads[index].CheckedAt != nil {
			read.pulls.Heads[index].CheckedAt = &now
		}
	}
	return read.pulls, read.err
}

// storeClaimed applies GitHub's answer for sha's pull requests in repo under the claim a writer's
// read was granted at claimed, and ends the claim by what came of it for issue's result
// (readThroughHead): an ask of GitHub that failed, GitHub's failure or the database's inside it
// (discoveryCauses), and an answer holding a head past the commit
// that may be the issue's pull request (unattributedPast), each fail it, but where the read's own
// GitHub deadline cut every read behind those causes (cutByTheDeadline), which says nothing of
// GitHub, it releases the claim so the next read asks again, and the discovery fails for those
// causes all the same. A claim it completes or settles it records for every process too, with the
// same moment, or with the backstop for a held answer (recordAnswered). recordOn is keepFetched's
// existing bounded context, or nil for the walk's separately bounded shared record.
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
	causes := c.discoveryCauses(repo, sha, issue, pulls, readErr)
	switch {
	case storeErr != nil:
		c.log.Warn("dispatch: store the pull requests GitHub named for a result's commit",
			"repo", repo, "commit", sha, "error", storeErr)
		c.answers.Add(pulls)
		if len(causes) > 0 {
			claims.Fail(repo, sha, claimed, delivery.ReadIDOf(ctx), causesErr(causes))
			stored := readCause{key: causeKey{dependency: dependencyStore, repo: repo, commit: sha}, err: storeErr}
			return commitDiscovery{learned: true, causes: append(causes, stored)}
		}
		claims.Release(repo, sha, claimed)
		return commitDiscovery{learned: true, recheck: unattributedAt(pulls, sha), incomplete: c.incompleteAt(repo, sha, pulls)}
	case len(causes) > 0:
		if cutByTheDeadline(causes) {
			claims.Release(repo, sha, claimed)
		} else {
			claims.Fail(repo, sha, claimed, delivery.ReadIDOf(ctx), causesErr(causes))
		}
		return commitDiscovery{learned: written > 0, causes: causes}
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
	return commitDiscovery{learned: written > 0, recheck: unattributedAt(pulls, sha), incomplete: c.incompleteAt(repo, sha, pulls)}
}

// holdsUntilHeadMoves is whether a writer's answer about a commit of repo that names no pull
// request headed at it can be held until a head is written at the commit: whether Dispatch hears
// every change that can move it. A result at the commit moves only where an open or merged head
// at it is stored, and a `pull_request` event writes such a head, which ends the hold
// (delivery.UpsertPullRequestHead). Dispatch may hear of no such event where no GitHub
// pull_request delivery reached its intake within the last delivery.CommitPullHeldMost
// (delivery.PullRequestEventsArrive: a listener that publishes no GitHub lane, or a Dispatch with
// no intake), where repo is a fork, whose parent's pull requests can take a head at the commit and
// whose events reach the parent's name, where GitHub names repo otherwise than the name read, whose
// events reach its current name, and where GitHub named a pull request of another repository,
// whose later heads reach that one. Each of those keeps the short spans. Every caller reaches it
// only after this process's DefaultBranchOf answered RepositoryReadable for repo
// (readThroughRepository), and that read put the facts it reads (delivery.Branches.RepositoryFacts).
// A read of the evidence that fails is logged and counts as none for the rest of the read, so a
// database that refuses it costs one query and one warning a read; one that failed because the
// request ended counts for that answer alone, so keepFetched, which runs on a context of its own,
// reads the evidence itself.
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

// recordAnsweredBound bounds a shared record after its answer is stored, so a stalled database
// cannot hold the results-read slot indefinitely after its caller has left.
const recordAnsweredBound = 5 * time.Second

// recordAnswered records for every process that GitHub's answer about sha's pull requests in repo
// is stored and holds every read of the pair off GitHub before notBefore
// (delivery.RecordCommitPullAnswered). A writer whose read of the repository found it renamed
// replaces a held answer recorded before the rename. The walk records on a fresh bound the request
// cannot cancel; keepFetched gives recordOn its existing detached bound so the recovery's total
// bound stands. A record that fails is logged: this process's own claim still holds the pair, and
// another process asks GitHub about it. A record that commits leaves the read one sweep of the
// expired records to run (sweepAnswered).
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

// answerAlone answers sha's pull requests in repo for issue's result for this request alone
// (readThroughHead): it adds GitHub's answer to answers, stores nothing and takes no claim, and a
// read of GitHub that fails, or an answer holding a head past the commit that may be the issue's
// pull request (unattributedPast), is a failed discovery that records nothing in the claims.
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
	if causes := c.discoveryCauses(repo, sha, issue, pulls, readErr); len(causes) > 0 {
		return commitDiscovery{learned: learned, causes: causes}
	}
	return commitDiscovery{learned: learned, recheck: unattributedAt(pulls, sha), incomplete: c.incompleteAt(repo, sha, pulls)}
}

// unattributedAt is whether pulls holds an open or merged head at sha whose attribution its read
// could not complete, the one answer that can leave a row at the commit unattributed
// (delivery.HeadStoredAt). The stored row decides such a head after the read (readThroughHead),
// since a row an earlier complete write credited to the issue stays its basis whatever an
// incomplete write lays on it.
func unattributedAt(pulls delivery.CommitPulls, sha string) bool {
	return slices.ContainsFunc(pulls.Heads, func(head delivery.PullRequestHead) bool { return incompleteHeadAt(head, sha) })
}

// incompleteHeadAt is whether head is open or merged at sha with an attribution its read could not
// complete (unattributedAt).
func incompleteHeadAt(head delivery.PullRequestHead, sha string) bool {
	return (head.State == "open" || head.State == "merged") && head.HeadSHA == sha && !head.AttributionComplete
}

// unattributedPast is whether head is open or merged past sha, at another commit than the one
// asked about, with an attribution its read could not complete, not crediting issueKey. Such a
// pull request may be the issue's, since the unread source may name the issue, and then its head
// is one the issue's checks compare with and the commit is behind it: a result there is no other
// commit but an answer Dispatch could not read. No stored row at the commit stands for it
// (HeadStoredAt reads the rows at sha alone), so the commit's discovery fails (readThroughHead),
// and a writer's claim on the pair fails rather than settles or holds the answer until a head
// moves (storeClaimed), holding every read of this process inside its span off GitHub with the
// discovery failed, unless the read's own GitHub deadline cut every read behind the discovery's
// causes, which releases the claim (cutByTheDeadline).
func unattributedPast(head delivery.PullRequestHead, sha, issueKey string) bool {
	return (head.State == "open" || head.State == "merged") && head.HeadSHA != sha &&
		!head.AttributionComplete && (head.IssueKey == nil || *head.IssueKey != issueKey)
}

// discoveryCauses is why GitHub's answer pulls, read with readErr, fails the discovery of sha in
// repo for issueKey's result, none where it does not: the read's error, GitHub's
// (dependencyCommitPulls) or that of a read of Dispatch's own database inside it
// (dependencyAttributionRows, failedInTheStore), and the history read of each pull request headed
// past sha whose attribution it left incomplete (unattributedPast).
func (c *comparisonReader) discoveryCauses(repo, sha, issueKey string, pulls delivery.CommitPulls, readErr error) []readCause {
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
			causes = append(causes, c.historyCause(repo, head.Number))
		}
	}
	return causes
}

// incompleteAt is the history read of each pull request pulls holds at sha whose attribution it
// left incomplete (incompleteHeadAt), which readThroughHead names, where there are any, in place
// of the rows its recheck finds unattributed.
func (c *comparisonReader) incompleteAt(repo, sha string, pulls delivery.CommitPulls) []readCause {
	var causes []readCause
	for _, head := range pulls.Heads {
		if incompleteHeadAt(head, sha) {
			causes = append(causes, c.historyCause(repo, head.Number))
		}
	}
	return causes
}

// historyCause is the cause of pull request number of repo whose attribution this read left
// incomplete: its history read's error, as the read's memo holds it
// (delivery.CommitMessageReads.ReadError), or errAttributionIncomplete where it holds none.
func (c *comparisonReader) historyCause(repo string, number int) readCause {
	return readCause{key: causeKey{dependency: dependencyHistory, repo: repo, number: number},
		err: cmp.Or(c.messages.ReadError(repo, number), errAttributionIncomplete)}
}

const (
	discoveryGitHubMessage   = "dispatch: GitHub did not answer the pull requests of a result's commit"
	discoveryDatabaseMessage = "dispatch: the database failed a read of the pull requests of a result's commit"
)

// failedInTheStore is whether err, a commit-pulls read's, is a read of Dispatch's own database
// that failed inside it (delivery.StoreReadError), and not GitHub's answer.
func failedInTheStore(err error) bool {
	var stored *delivery.StoreReadError
	return errors.As(err, &stored)
}

// logFailedDiscovery logs a read of sha's pull requests in repo that failed: GitHub not answering,
// with GitHub's status and message as the error carries them, or the database failing a read
// inside it (failedInTheStore).
func (c *comparisonReader) logFailedDiscovery(repo, sha string, err error) {
	message := discoveryGitHubMessage
	if failedInTheStore(err) {
		message = discoveryDatabaseMessage
	}
	c.log.Info(message, "repo", repo, "commit", sha, "error", err)
}

// discoveryFailed records that the discovery of a result commit's pull requests in repo failed for
// issueKey's checks, for causes (failedDiscoveries). readThroughHead reports a read that records
// one as one whose bases are read again, so learn clears every comparison and each is read again
// with the failure in it (headBases, branchBases, linkedBranchBases).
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

// discoveryFailedFor reports whether a discovery failed in scope for issueKey: any repository
// where scope is empty, and otherwise that repository, lowercased. A `before_merge` check reads
// every repository unless ci_repo scopes it to one (headBases). A branch check scoped to the
// issue's own repository reads that repository alone. Every other branch check with no known merge
// reads every repository; with a known merge, each repository's results read that repository alone
// (branchBases, branchesIn). commitStands also uses it to decide whether an unknown names a linked
// repository. Where one did, the causes it failed for are met (met).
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

// readThroughRepository is the repository readThroughHead reads a result's commit through, and
// what the read of that repository said (delivery.RepositoryRead), by whose the commit is taken
// to be (commitRepositoryOf): a linked repository (commitRepository.read, the one answer
// commitStands decides a `before_merge` result by as well), and else the repository the check's
// issue resolves to, its default branch read through the memo commitStands reads next
// (defaultBranchIn). An issue resolving to no repository and a resolve that did not answer name
// no repository, and answer delivery.RepositoryUnseen, since there is none to read; nothingReason
// tells both from a repository the App cannot see.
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

// headStoredAt is delivery.HeadStoredAt of one commit for issueKey's result, with this request's
// answers laid on, read on the context a test may give it (server.storedHeadsReadOn): each open or
// merged pull request row headed there, with whether it is unattributed for the issue and the
// stamp of the read that left it incomplete. A read that fails is logged here; readThroughHead
// reads it as a failed discovery, never as a commit no pull request heads, and keepFetched keeps
// no answer for that pair.
//
// It reads the caller's request's answers as headBases does: a head a read-only caller's own
// read-through of another commit learned a moment ago holds it off this commit, as the row that
// writer's read-through stored holds the writer's off.
func (c *comparisonReader) headStoredAt(ctx context.Context, repo, sha, issueKey string) ([]delivery.StoredHead, error) {
	heads, err := delivery.HeadStoredAt(c.server.storedHeadsReadOn(ctx, repo, sha), c.server.deps.Store.Pool, repo, sha, issueKey, c.answers)
	if err != nil {
		c.log.Warn("dispatch: read the stored pull request heads of a commit",
			"repo", repo, "commit", sha, "error", err)
	}
	return heads, err
}

// storedUnattributed is whether head, a row headStoredAt read, is unattributed for the asking issue.
func storedUnattributed(head delivery.StoredHead) bool {
	return head.Unattributed
}

// repositoryOf is checkIssueRepository read once per read of the results: the repository the
// check's issue resolves to, and whether the resolve answered at all. The memo keeps the three
// states apart as the resolve states them, so an issue that resolves to none, a resolve that
// failed and a repository each cost one resolve rather than one per result — and the failed
// one is never read again as an issue that resolves to no repository. A resolve that failed is
// met as a cause at each answer of it.
func (c *comparisonReader) repositoryOf(ctx context.Context, issueKey string) (*string, bool) {
	answer, memoized := c.repos[issueKey]
	if !memoized {
		repo, err := checkIssueRepository(c.server.resultsReadOn(ctx, dependencyIssueRepository), c.server.deps.Store.Pool, issueKey)
		answer = repositoryAnswer{repo: repo}
		if err != nil {
			answer.cause = &readCause{key: causeKey{dependency: dependencyIssueRepository, issue: issueKey}, err: err}
		}
		c.repos[issueKey] = answer
	}
	if answer.cause != nil {
		c.met(*answer.cause)
		return nil, false
	}
	return answer.repo, true
}

// defaultBranchIn is the default branch of repo and what the App's read of it said of Dispatch's
// access to it (delivery.Branches.DefaultBranchOf), read once per repository per read of the
// results: nothingReason and readThroughRepository name the repository the check's issue resolves
// to, once its resolve has answered, and commitRepositoryOf, onNamedBranch and linkedBranchBases
// name a linked repository by the one spelling this read walks it by (spellings). The memo is the
// same for all of them and keys repo as it is spelled, so each repository is read once, a linked
// one whichever case its results' rows spell it in, and delivery learns the default branch under
// the name every branch read of the repository in this read asks by, the name it tells that
// branch from every other by (delivery.Branches.ApplyCommitOnBranch). A read of it that failed
// holds no later read of the repository off GitHub: delivery asks the repository again at the
// next read. A writer's read puts what GitHub answered in the process's cache
// (delivery.Branches.DefaultBranchOf); a read-only caller's read carries it for the rest of its
// own request instead (carried, delivery.Branches.ReadDefaultBranchOf), where its branch reads
// read it as a writer's read their cache entry. A read that named no branch is met as a cause at
// each answer of it (defaultBranchAnswer.cause).
func (c *comparisonReader) defaultBranchIn(ctx context.Context, repo string) (string, delivery.RepositoryRead) {
	answer, memoized := c.defaults[repo]
	if !memoized {
		if c.readOnly {
			answer.branch, answer.read, answer.err = c.server.branches.ReadDefaultBranchOf(ctx, c.server.deps.GitHub, &c.carried, repo, c.server.resultsNow())
		} else {
			answer.branch, answer.read, answer.err = c.server.branches.DefaultBranchOf(ctx, c.server.deps.GitHub, repo, c.server.resultsNow())
		}
		c.defaults[repo] = answer
	}
	if answer.read != delivery.RepositoryReadable {
		c.met(answer.cause(repo))
	}
	return answer.branch, answer.read
}

// onBranch is delivery's answer about one commit of one branch, read once per read of the
// results. The branch is named, since branchBases resolved the repository's default branch
// before it named the bases, and the name is in the memo's key as any other branch's is: one
// commit has as many answers as the branches asked about it — the two an `after_merge` and a
// `default_branch` check of one issue ask, and the two an `after_merge` check itself asks of a
// commit its base branch does not carry.
//
// The memo holds the answer's own kind, so a branch the App cannot see and a read that failed
// reach the walk as the different things they are: one is "not on that branch", the other is
// no answer at all (onNamedBranch).
//
// A writer's read and a read-only caller's read both ask delivery.Branches.ApplyCommitOnBranch.
// The writer's passes no carry and writes what a compare read answers to branch_commits. The
// read-only caller's passes its own (carried) and writes nothing: it reads a merge its own
// read-throughs learned as the yes a writer's store would have written, and the default branch
// and the unseen pairs it carries where a writer's read reads its cache entry and its holds.
// This memo is where it answers a compare read's answer for the rest of its request, where a
// writer's later read in the same request reads the row its own read wrote; after the request it
// keeps none of it, so a writer's read after it still asks and writes the row. An answer that is
// no verdict about the commit, BranchUnknown and BranchUnseen, is met as a cause at each answer of
// it, with the error delivery answered beside it.
func (c *comparisonReader) onBranch(ctx context.Context, repo, branch, sha string) delivery.BranchAnswer {
	memo := [3]string{repo, branch, sha}
	held, memoized := c.commits[memo]
	if !memoized {
		var carry *delivery.BranchCarry
		if c.readOnly {
			carry = &c.carried
		}
		answer, err := c.server.branches.ApplyCommitOnBranch(
			c.server.resultsReadOn(ctx, dependencyOnBranch), c.server.deps.Store.Pool, c.server.deps.GitHub, c.answers,
			carry, repo, branch, sha, c.server.resultsNow(), c.branchFetches[memo])
		delete(c.branchFetches, memo)
		held = heldAnswer[delivery.BranchAnswer]{answer: answer}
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
