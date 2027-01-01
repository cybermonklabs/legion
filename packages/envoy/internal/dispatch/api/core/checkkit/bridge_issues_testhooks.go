//go:build testhooks

package checkkit

import (
	apicontext "context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswerCIForTest = answerCI

type CheckStateFormerForTest = checkStateFormer

type CheckStateOpenPullForTest = checkStateOpenPull

type CiFallbackAskFieldsForTest struct {
	Key ciSupersessionKey
}

type CiFallbackAskForTest = ciFallbackAsk

type CiFallbackMarkForTest = ciFallbackMark

type CiRecordAnswerForTest = ciRecordAnswer

type CiRecordKeyForTest = ciRecordKey

type CloseAnswersFieldsForTest struct {
	Merges map[MergeRow]mergeRefresh
}

type CloseCIFieldsForTest struct {
	Bucket   bool
	Formers  map[checkStateOpenPull][]checkStateFormer
	MapRepos map[string]bool
	Maps     []byte
	Marks    map[ciFallbackAsk][]ciFallbackMark
}

func CloseCIMapsForTest(v *CloseCI) []byte { return v.Maps }

func CloseCIRecordsForTest(v *CloseCI) *cievents.HeadRecords { return &v.Records }

func CloseCheckReadCopiesForTest(v *CloseCheckRead) closeCopies { return v.Copies }

type CloseCheckReadFieldsForTest struct {
	Authorize core.CloseAuthority
	Copies    closeCopies
	Run       *CloseRun
}

var CloseCheckReadRemoteForTest = (*CloseCheckRead).Remote

func CloseCheckReadRunForTest(v *CloseCheckRead) **CloseRun { return &v.Run }

var CloseCopiesOfForTest = CloseCopiesOf

func CloseInputsRowApprovalRequiredForTest(v *CloseInputsRow) bool { return v.ApprovalRequired }

type CloseKeySetForTest = CloseKeySet

func CloseKeySetLandingsForTest(v *CloseKeySet) map[delivery.CloseLandingQuery]bool {
	return v.landings
}

var CloseKeySetMergeForTest = (*CloseKeySet).merge

var CloseKeySetSizeForTest = CloseKeySet.Size

var CloseMissesAnyForTest = CloseMisses.Any

func CloseMissesBranchesForTest(v *CloseMisses) []delivery.CloseBranchQuery { return v.Branches }

type CloseMissesForTest = CloseMisses

func CloseMissesHoldsForTest(v *CloseMisses) []delivery.CloseHoldQuery { return v.Holds }

func CloseMissesKeysForTest(v *CloseMisses) *CloseKeySet { return &v.Keys }

func CloseMissesMergedForTest(v *CloseMisses) []delivery.CloseMergedQuery { return v.Merged }

func CloseMissesOtherForTest(v *CloseMisses) *bool { return &v.Other }

var CloseMissesStrictForTest = CloseMisses.Strict

func CloseDeploysForTest(read *CloseCheckRead, repo string) core.CloseDeploySampleForTest {
	return core.CloseDeploySampleForTestForAPI(read.Deploys, repo)
}

// CloseReadOfDeploysForTest is a passing close check read that holds samples by repository, where a
// sample that is not implicit names the program of each of its deploys.
func CloseReadOfDeploysForTest(samples map[string]core.CloseDeploySampleForTest) *CloseCheckRead {
	deploys := make(core.CloseDeployReads, len(samples))
	for repo, sample := range samples {
		read := core.CloseDeployRead{Implicit: sample.Implicit, Before: sample.Deploys}
		if !sample.Implicit {
			for _, deploy := range sample.Deploys {
				read.Programs = append(read.Programs, deploy.Program)
			}
		}
		deploys[repo] = read
	}
	return &CloseCheckRead{Deploys: deploys}
}

type CloseRemoteFieldsForTest struct {
	BranchRows       map[delivery.CloseBranchQuery]bool
	HoldRows         map[[3]string]delivery.HoldAnswer
	Holds            map[[3]string]delivery.HoldAnswer
	Observed         map[delivery.CloseBranchQuery]delivery.BranchAnswer
	Predicates       map[[2]string]PredicateAnswer
	Records          map[ciRecordKey]ciRecordAnswer
	Refreshed        map[MergeRow]bool
	StorageOnly      bool
	UnstoredBranches map[[3]string]delivery.BranchAnswer
	UnstoredMerges   map[MergeRow]bool
}

type CloseRemoteForTest = CloseRemote

type CloseRequestFieldsForTest struct {
	CloseAnswers *closeAnswers
}

var CloseRequestFlushWholeReadsForTest = (*closeRequest).FlushWholeReads

var CloseRequestKeepPullsForTest = (*closeRequest).keepPulls

var CloseRequestMergeOutcomesForTest = (*closeRequest).mergeOutcomes

var CloseRequestOfForTest = CloseRequestOf

var CloseRequestPendingWholeReadsForTest = (*closeRequest).pendingWholeReads

var CloseRequestPullsAtForTest = (*closeRequest).PullsAt

func CloseRunAnswersForTest(v *CloseRun) map[string]string { return v.Answers }

type CloseRunFieldsForTest struct {
	Live *liveFacts
}

func CloseRunKeysForTest(v *CloseRun) *CloseKeySet { return &v.Keys }

func CloseRunLiveForTest(v *CloseRun) **liveFacts { return &v.Live }

var CloseRunQueriesForTest = (*CloseRun).Queries

func CommitPullsAnswerErrForTest(v *commitPullsAnswer) error { return v.err }

func CommitPullsAnswerPullsForTest(v *commitPullsAnswer) delivery.CommitPulls { return v.Pulls }

var ComparisonReaderNewestAfterMergeForTest = (*ComparisonReader).newestAfterMerge

func CurrentDeploysAnswerDeploysForTest(v *CurrentDeploysAnswer) []model.Deploy {
	return v.Deploys
}

func CurrentDeploysAnswerErrForTest(v *CurrentDeploysAnswer) error { return v.Err }

var ErrCloseFactMissingForTest = ErrCloseFactMissing

var LiveFactsStorePullForCloseForTest = (*liveFacts).storePullForClose

func LiveFactsBranchRowsForTest(v *liveFacts) map[delivery.CloseBranchQuery]bool { return v.branchRows }

var LiveFactsFillOnBranchForTest = (*liveFacts).FillOnBranch

var LiveFactsMarkRefusedPullsUnreadForTest = (*liveFacts).MarkRefusedPullsUnread

var LiveFactsReadMissedCIForTest = (*liveFacts).ReadMissedCI

var LiveFactsRequestOfForTest = (*liveFacts).RequestOf

const MergeLandingsForTest = mergeLandings

const MergeLookupFailedForTest = mergeLookupFailed

type MergeOutcomeForTest = mergeOutcome

type MergeRefreshFieldsForTest struct {
	Outcome mergeOutcome
}

type MergeRefreshForTest = mergeRefresh

type MergeRowForTest = MergeRow

var MergeRowOfForTest = MergeRowOf

const MergeStoredForTest = mergeStored

const MergeUnstoredForTest = mergeUnstored

type MissedCIFieldsForTest struct {
	Attributed []delivery.AttributedHead
	Proved     []provedCI
}

type MissedCIForTest = missedCI

func NewCheckStateOpenPullForTest(f core.CheckStateOpenPullFieldsForTest) *checkStateOpenPull {
	return &checkStateOpenPull{Number: f.Number, Repo: f.Repo, RowRepo: f.RowRepo}
}

func NewCiFallbackAskForTest(f CiFallbackAskFieldsForTest) *ciFallbackAsk {
	return &ciFallbackAsk{key: f.Key}
}

func NewCiRecordAnswerForTest(f core.CiRecordAnswerFieldsForTest) *ciRecordAnswer {
	return &ciRecordAnswer{held: f.Held, state: f.State}
}

func NewCiRecordKeyForTest(f core.CiRecordKeyFieldsForTest) *ciRecordKey {
	return &ciRecordKey{number: f.Number, repo: f.Repo, sha: f.Sha}
}

func NewCiSupersessionKeyForTest(f core.CiSupersessionKeyFieldsForTest) *ciSupersessionKey {
	return &ciSupersessionKey{artifact: f.Artifact, block: f.Block, repo: f.Repo, sha: f.Sha}
}

func NewCloseAnswersForTest(f CloseAnswersFieldsForTest) *closeAnswers {
	return &closeAnswers{merges: f.Merges}
}

func NewCloseBlockForTest(f core.CloseBlockFieldsForTest) *CloseBlock {
	return &CloseBlock{Code: f.Code, Keys: f.Keys}
}

func NewCloseCIForTest(f CloseCIFieldsForTest) *CloseCI {
	return &CloseCI{Bucket: f.Bucket, Formers: f.Formers, MapRepos: f.MapRepos, Maps: f.Maps, Marks: f.Marks}
}

func NewCloseCheckReadForTest(f CloseCheckReadFieldsForTest) *CloseCheckRead {
	return &CloseCheckRead{Authorize: f.Authorize, Copies: f.Copies, Run: f.Run}
}

func NewCloseCopiesForTest(f core.CloseCopiesFieldsForTest) *closeCopies {
	return &closeCopies{Holds: core.HoldReadsForTest(f.Holds)}
}

func NewCloseMissesForTest(f core.CloseMissesFieldsForTest) *CloseMisses {
	return &CloseMisses{Holds: f.Holds}
}

func NewCloseRemoteForTest(f CloseRemoteFieldsForTest) *CloseRemote {
	return &CloseRemote{branchRows: f.BranchRows, holdRows: f.HoldRows, holds: core.HoldReadsForTest(f.Holds), observed: f.Observed, predicates: f.Predicates, records: f.Records, refreshed: f.Refreshed, StorageOnly: f.StorageOnly, unstoredBranches: f.UnstoredBranches, unstoredMerges: f.UnstoredMerges}
}

func NewCloseRequestForTest(f CloseRequestFieldsForTest) *closeRequest {
	return &closeRequest{closeShared: &closeShared{}, closeAnswers: f.CloseAnswers}
}

func NewCloseRunForTest(f CloseRunFieldsForTest) *CloseRun {
	return &CloseRun{Live: f.Live}
}

func NewCommitPullsAnswerForTest(f core.CommitPullsAnswerFieldsForTest) *commitPullsAnswer {
	return &commitPullsAnswer{Pulls: f.Pulls}
}

func NewLiveFactsForTest(f core.LiveFactsFieldsForTest) *liveFacts {
	return &liveFacts{ReadOnly: f.ReadOnly, server: f.Server}
}

func NewMergeRefreshForTest(f MergeRefreshFieldsForTest) *mergeRefresh {
	return &mergeRefresh{outcome: f.Outcome}
}

func NewMissedCIForTest(f MissedCIFieldsForTest) *missedCI {
	return &missedCI{attributed: f.Attributed, proved: f.Proved}
}

func NewPredicateAnswerForTest(f core.PredicateAnswerFieldsForTest) *PredicateAnswer {
	return &PredicateAnswer{failed: f.Failed, learned: f.Learned}
}

func NewProvedCIForTest(f core.ProvedCIFieldsForTest) *provedCI {
	return &provedCI{check: f.Check, heads: f.Heads, name: f.Name}
}

var NewReaderForTest = NewReader

func NewResultsViewForTest(f core.ResultsViewFieldsForTest) *ResultsView {
	return &ResultsView{CloseChecks: f.CloseChecks}
}

func NewStoredDecisionForTest(f core.StoredDecisionFieldsForTest) *StoredDecision {
	return &StoredDecision{Answers: f.Answers}
}

func NewViewCISourceForTest(f ViewCISourceFieldsForTest) *viewCISource {
	return &viewCISource{misses: f.Misses, remote: f.Remote, view: f.View}
}

func NewViewFactsForTest(f ViewFactsFieldsForTest) *ViewFacts {
	return &ViewFacts{Branches: f.Branches, Now: f.Now, Remote: f.Remote}
}

func PredicateAnswerFailedForTest(v *PredicateAnswer) bool { return v.failed }

type PredicateAnswerForTest = PredicateAnswer

type ProvedCIForTest = provedCI

func RefreshedMergePullForTest(v *refreshedMerge) delivery.MergedPullRequest { return v.pull }

var ServerDiscoverIssueChecksForTest = func(s *core.Server, ctx apicontext.Context, issueKey string, at string, readOnly bool, gate *CiGate, trees *texttrees.Reader, view ResultsView, projection *IssueStateVerification) (IssueCheckResults, *ComparisonReader, error) {
	return Of(s).DiscoverIssueChecks(ctx, issueKey, at, readOnly, gate, trees, view, projection)
}

var StoredDecisionAgreesForTest = StoredDecision.Agrees

func StoredDecisionAnswersForTest(v *StoredDecision) map[string]string { return v.Answers }

func StoredDecisionAnswersOfForTest(v StoredDecision) map[string]string { return v.Answers }

var StoredDecisionDecidesAsForTest = StoredDecision.DecidesAs

type StoredDecisionForTest = StoredDecision

func StoredDecisionMissesForTest(v *StoredDecision) *CloseMisses { return &v.Misses }

var StoredDecisionPassesForTest = StoredDecision.Passes

func StoredDecisionReasonsForTest(v *StoredDecision) map[string]string { return v.Reasons }

type ViewCISourceFieldsForTest struct {
	Misses *CloseMisses
	Remote *CloseRemote
	View   *CloseCI
}

func ViewCISourceMissedForTest(v *viewCISource) bool { return v.missed }

type ViewFactsFieldsForTest struct {
	Branches map[delivery.CloseBranchQuery]delivery.CloseBranchFact
	Now      time.Time
	Remote   *CloseRemote
}

type ViewFactsForTest = ViewFacts

func ViewFactsMissesForTest(v *ViewFacts) *CloseMisses { return &v.Misses }

func ViewFactsProposedForTest(v *ViewFacts) *bool { return &v.Proposed }

func ViewFactsUnstoredForTest(v *ViewFacts) *CloseMisses { return &v.Unstored }

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
