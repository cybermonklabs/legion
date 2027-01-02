//go:build testhooks

package core

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

// These names go when their last user names them in platform/routing.
type (
	AuthorityRuleForTest  = routing.AuthorityRule
	AuthorityWhereForTest = routing.AuthorityWhere
	CallerKindForTest     = routing.CallerKind
	CallerRuleForTest     = routing.Caller
	CliBindingForTest     = routing.CLIBinding
	DataCheckForTest      = routing.DataCheck
	IdRouteForTest        = routing.IDRoute
	ListBoundsForTest     = routing.ListBounds
	ProjectPathForTest    = routing.ProjectPath
	ReadEntryForTest      = routing.Read
	RequestBodyForTest    = routing.RequestBody
	RouteAnswerForTest    = routing.StatusBody
	RouteScopeSetForTest  = routing.Scopes
	SightClassForTest     = routing.SightClass
	WriteScopeForTest     = routing.WriteScope
)

const (
	AsOfAnswersForTest                   = routing.AsOfAnswers
	AsOfCallerForTest                    = routing.AsOfCaller
	AsOfMemberReadsForTest               = routing.AsOfMemberReads
	AsOfNoHistoryForTest                 = routing.AsOfNoHistory
	BodyJSONForTest                      = routing.BodyJSON
	BodyKindUnionForTest                 = routing.BodyKindUnion
	BodyStateUnionForTest                = routing.BodyStateUnion
	BodyUploadForTest                    = routing.BodyUpload
	CallerAccessAccountForTest           = routing.CallerAccessAccount
	CallerAdminApproveForTest            = routing.CallerAdminApprove
	CallerAdminForTest                   = routing.CallerAdmin
	CallerAuthorForTest                  = routing.CallerAuthor
	CallerBearerForTest                  = routing.CallerBearer
	CallerBoxSessionForTest              = routing.CallerBoxSession
	CallerBrowserForTest                 = routing.CallerBrowser
	CallerBrowserSignInForTest           = routing.CallerBrowserSignIn
	CallerExclusionRosterReaderForTest   = routing.CallerExclusionRosterReader
	CallerFenceRaiserForTest             = routing.CallerFenceRaiser
	CallerFollowerForTest                = routing.CallerFollower
	CallerIssueCloserForTest             = routing.CallerIssueCloser
	CallerIssueCreatorForTest            = routing.CallerIssueCreator
	CallerIssuePlanForTest               = routing.CallerIssuePlan
	CallerLegionDaemonForTest            = routing.CallerLegionDaemon
	CallerNamedSessionForTest            = routing.CallerNamedSession
	CallerNoneForTest                    = routing.CallerNone
	CallerNoticeDaemonForTest            = routing.CallerNoticeDaemon
	CallerOwnSessionForTest              = routing.CallerOwnSession
	CallerPageOrBrokerTokenForTest       = routing.CallerPageOrBrokerToken
	CallerArtifactDeleteForTest          = routing.CallerArtifactDelete
	CallerPersonApproveForTest           = routing.CallerPersonApprove
	CallerPersonForTest                  = routing.CallerPerson
	CallerPersonalCredentialForTest      = routing.CallerPersonalCredential
	CallerPrivacyStoreForTest            = routing.CallerPrivacyStore
	CallerProjectControllerForTest       = routing.CallerProjectController
	CallerProjectDaemonForTest           = routing.CallerProjectDaemon
	CallerProjectRepositoryReaderForTest = routing.CallerProjectRepositoryReader
	CallerProvenSessionForTest           = routing.CallerProvenSession
	CallerReportDaemonForTest            = routing.CallerReportDaemon
	CallerReportSessionForTest           = routing.CallerReportSession
	CallerResultsTokenForTest            = routing.CallerResultsToken
	CallerRoleHolderDaemonForTest        = routing.CallerRoleHolderDaemon
	CallerServiceAloneForTest            = routing.CallerServiceAlone
	CallerSessionMoveConsumerForTest     = routing.CallerSessionMoveConsumer
	CallerSettingsForTest                = routing.CallerSettings
	CallerSettingsOrControllerForTest    = routing.CallerSettingsOrController
	CallerSignInApproveForTest           = routing.CallerSignInApprove
	CallerSignInPersonForTest            = routing.CallerSignInPerson
	CallerSignedInForTest                = routing.CallerSignedIn
	CallerStepWriterForTest              = routing.CallerStepWriter
	CallerSubscriptionRemoverForTest     = routing.CallerSubscriptionRemover
	CallerTaskExecutionDaemonForTest     = routing.CallerTaskExecutionDaemon
	CallerTaskReleaseForTest             = routing.CallerTaskRelease
	CallerThePersonForTest               = routing.CallerThePerson
	CallerUndeclaredForTest              = routing.CallerUndeclared
	CallerUnscopedForTest                = routing.CallerUnscoped
	CallerWorkflowWaitSessionForTest     = routing.CallerWorkflowWaitSession
	ControllerRuleForTest                = routing.ControllerRule
	DelegationIssueCommentForTest        = routing.DelegationIssueComment
	DelegationResolveForTest             = routing.DelegationResolve
	KindCollectionForTest                = routing.KindCollection
	KindComputationForTest               = routing.KindComputation
	KindItemForTest                      = routing.KindItem
	KindLogForTest                       = routing.KindLog
	KindStateForTest                     = routing.KindState
	KindStreamForTest                    = routing.KindStream
	OnlyV2ForTest                        = routing.OnlyV2
	PartBodyForTest                      = routing.PartBody
	PartQueryForTest                     = routing.PartQuery
	ProjectPathArtifactForTest           = routing.ProjectPathArtifact
	ProjectPathAskForTest                = routing.ProjectPathAsk
	ProjectPathCommentForTest            = routing.ProjectPathComment
	ProjectPathIssueForTest              = routing.ProjectPathIssue
	ProjectPathMessageForTest            = routing.ProjectPathMessage
	ProjectPathNoneForTest               = routing.ProjectPathNone
	ProjectPathProjectForTest            = routing.ProjectPathProject
	ProjectPathResultForTest             = routing.ProjectPathResult
	ProjectPathSessionForTest            = routing.ProjectPathSession
	ReadWritesNothingForTest             = routing.ReadWritesNothing
	ReadWritesStateForTest               = routing.ReadWritesState
	ScopeDeploymentForTest               = routing.ScopeDeployment
	ScopeProjectForTest                  = routing.ScopeProject
	ScopeProjectInBodyForTest            = routing.ScopeProjectInBody
	ScopeSessionForTest                  = routing.ScopeSession
	SightDeploymentForTest               = routing.SightDeployment
	SightFilteredForTest                 = routing.SightFiltered
	SightOpenOnlyForTest                 = routing.SightOpenOnly
	SightOwnForTest                      = routing.SightOwn
	SightPathForTest                     = routing.SightPath
	SightProjectSettingsForTest          = routing.SightProjectSettings
	SightUntilPrivateForTest             = routing.SightUntilPrivate
)
