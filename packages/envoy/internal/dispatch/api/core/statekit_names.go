package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/statekit"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// These names go when their last user names them in core/statekit.
type (
	AgentPublisher           = statekit.AgentPublisher
	AgentsDeps               = statekit.AgentsDeps
	ArchitectureDeps         = statekit.ArchitectureDeps
	CIStamp                  = statekit.CIStamp
	CIStamps                 = statekit.CIStamps
	CheckStatesHooks         = statekit.CheckStatesHooks
	CheckStatesSchedule      = statekit.CheckStatesSchedule
	ChecksDeps               = statekit.ChecksDeps
	DeliveryDeps             = statekit.DeliveryDeps
	DeploysDeps              = statekit.DeploysDeps
	GitHubSnippetFile        = statekit.GitHubSnippetFile
	GithubDeps               = statekit.GithubDeps
	GraphDeps                = statekit.GraphDeps
	IdentityDeps             = statekit.IdentityDeps
	MeaningFilteredBudget    = statekit.MeaningFilteredBudget
	MeaningFilteredOutcome   = statekit.MeaningFilteredOutcome
	MeaningFilteredPath      = statekit.MeaningFilteredPath
	MeaningItemKind          = statekit.MeaningItemKind
	MeaningRole              = statekit.MeaningRole
	MeaningSetting           = statekit.MeaningSetting
	MeaningSlots             = statekit.MeaningSlots
	MeaningVectorArms        = statekit.MeaningVectorArms
	PostsDeps                = statekit.PostsDeps
	PriorityShares           = statekit.PriorityShares
	ProjectsDeps             = statekit.ProjectsDeps
	SearchDeps               = statekit.SearchDeps
	SearchReranking          = statekit.SearchReranking
	ServerAgentsState        = statekit.ServerAgentsState
	ServerAuthState          = statekit.ServerAuthState
	ServerBroadcastState     = statekit.ServerBroadcastState
	ServerCommentsState      = statekit.ServerCommentsState
	ServerDocumentsState     = statekit.ServerDocumentsState
	ServerEventState         = statekit.ServerEventState
	ServerFenceState         = statekit.ServerFenceState
	ServerGitHubState        = statekit.ServerGitHubState
	ServerIssueListState     = statekit.ServerIssueListState
	ServerIssueMapsState     = statekit.ServerIssueMapsState
	ServerNoticeState        = statekit.ServerNoticeState
	ServerPrioritiesState    = statekit.ServerPrioritiesState
	ServerQuestionsState     = statekit.ServerQuestionsState
	ServerReadWorkersState   = statekit.ServerReadWorkersState
	ServerResultsState       = statekit.ServerResultsState
	ServerSearchState        = statekit.ServerSearchState
	ServerSessionsState      = statekit.ServerSessionsState
	ServerSourceMapsState    = statekit.ServerSourceMapsState
	ServerWriteState         = statekit.ServerWriteState
	WriteDestinationResolver = statekit.WriteDestinationResolver
	documentsTestHooks       = statekit.DocumentsTestHooks
	fenceTestHooks           = statekit.FenceTestHooks
	issueListTestHooks       = statekit.IssueListTestHooks
	issueMapsTestHooks       = statekit.IssueMapsTestHooks
	issuesTestHooks          = statekit.IssuesTestHooks
	prioritiesTestHooks      = statekit.PrioritiesTestHooks
	questionsTestHooks       = statekit.QuestionsTestHooks
	readWorkersTestHooks     = statekit.ReadWorkersTestHooks
	resultsReadLimit         = statekit.ResultsReadLimit
	resultsTestHooks         = statekit.ResultsTestHooks
	searchTestHooks          = statekit.SearchTestHooks
	writesTestHooks          = statekit.WritesTestHooks
)

const (
	DefaultMeaningSlots           = statekit.DefaultMeaningSlots
	DefaultStreamHeartbeat        = statekit.DefaultStreamHeartbeat
	LiveSocketPattern             = statekit.LiveSocketPattern
	MeaningFilteredComplete       = statekit.MeaningFilteredComplete
	MeaningFilteredIndexesMissing = statekit.MeaningFilteredIndexesMissing
	MeaningFilteredRowBound       = statekit.MeaningFilteredRowBound
	MeaningFilteredTimedOut       = statekit.MeaningFilteredTimedOut
	MeaningSlotWait               = statekit.MeaningSlotWait
	MinMeaningSlots               = statekit.MinMeaningSlots
	SearchBusyRetryAfterSeconds   = statekit.SearchBusyRetryAfterSeconds
	SearchOutcomeCanceled         = statekit.SearchOutcomeCanceled
	SearchOutcomeFailed           = statekit.SearchOutcomeFailed
	SearchOutcomeOK               = statekit.SearchOutcomeOK
	SearchOutcomeTimedOut         = statekit.SearchOutcomeTimedOut
)

var (
	ErrGitHubSnippetUndrawable = statekit.ErrGitHubSnippetUndrawable
	ErrMeaningSlotsBusy        = statekit.ErrMeaningSlotsBusy
)

func GitHubReaderReadKey(key github.ReaderKey) string {
	return statekit.GitHubReaderReadKey(key)
}

func GitHubSnippetPublication(claim github.ReadClaim, generation int64, reader github.Reader, as githubapp.Credential, repo githubapp.Repository, err error) github.Publication {
	return statekit.GitHubSnippetPublication(claim, generation, reader, as, repo, err)
}

func ReadReviewCIEvidence(ctx context.Context, q store.Queryer, repo string, head string) (workflowstore.ReviewCIEvidence, error) {
	return statekit.ReadReviewCIEvidence(ctx, q, repo, head)
}

func ReleaseGitHubSnippetClaim(ctx context.Context, pool *store.Pool, claim github.ReadClaim) {
	statekit.ReleaseGitHubSnippetClaim(ctx, pool, claim)
}
