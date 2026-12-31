package core

type (
	//go:fix inline
	CallerRule = Caller
	//go:fix inline
	callerKind = CallerKind
	//go:fix inline
	writeScope = WriteScope
	//go:fix inline
	IdRoute = IDRoute
	//go:fix inline
	RouteScopeSet = Scopes

	//go:fix inline
	ReadEntry = Read
	//go:fix inline
	routeVersions = Versions
	//go:fix inline
	resourceKind = ResourceKind
	//go:fix inline
	PositionFieldForAPI = PositionField
	//go:fix inline
	ListBoundsForAPI = ListBounds

	//go:fix inline
	RequestBodyForAPI = RequestBody
	//go:fix inline
	RouteBodyLimit = BodyLimit

	//go:fix inline
	AuthorityWhereForAPI = AuthorityWhere
	//go:fix inline
	AuthorityRuleForAPI = AuthorityRule
	//go:fix inline
	ProjectPathForAPI = ProjectPath
	//go:fix inline
	SightClassForAPI = SightClass
	//go:fix inline
	documentOwnerKind = DocumentOwnerKind
	//go:fix inline
	CliBinding = CLIBinding
	//go:fix inline
	dataCheck = DataCheck
	//go:fix inline
	DelegationWriteForAPI = DelegationWrite
	//go:fix inline
	scopeRule = ScopeRule

	//go:fix inline
	RouteAnswer = StatusBody
)

const (
	//go:fix inline
	CallerUndeclaredForAPI = CallerUndeclared
	//go:fix inline
	CallerNoneForAPI = CallerNone
	//go:fix inline
	CallerSignedInForAPI = CallerSignedIn
	//go:fix inline
	CallerBearerForAPI = CallerBearer
	//go:fix inline
	CallerBrowserForAPI = CallerBrowser
	//go:fix inline
	CallerPersonForAPI = CallerPerson
	//go:fix inline
	CallerArtifactDeleteForAPI = CallerArtifactDelete
	//go:fix inline
	CallerPersonApproveForAPI = CallerPersonApprove
	//go:fix inline
	CallerOwnSessionForAPI = CallerOwnSession
	//go:fix inline
	CallerLegionDaemonForAPI = CallerLegionDaemon
	//go:fix inline
	CallerFenceRaiserForAPI = CallerFenceRaiser
	//go:fix inline
	CallerRoleHolderDaemonForAPI = CallerRoleHolderDaemon
	//go:fix inline
	CallerNoticeDaemonForAPI = CallerNoticeDaemon
	//go:fix inline
	CallerResultsTokenForAPI = CallerResultsToken
	//go:fix inline
	CallerAuthorForAPI = CallerAuthor
	//go:fix inline
	CallerFollowerForAPI = CallerFollower
	//go:fix inline
	CallerProjectRepositoryReaderForAPI = CallerProjectRepositoryReader
	//go:fix inline
	CallerAccessAccountForAPI = CallerAccessAccount
	//go:fix inline
	CallerServiceAloneForAPI = CallerServiceAlone
	//go:fix inline
	CallerSubscriptionRemoverForAPI = CallerSubscriptionRemover
	//go:fix inline
	CallerUnscopedForAPI = CallerUnscoped
	//go:fix inline
	CallerProjectControllerForAPI = CallerProjectController
	//go:fix inline
	CallerIssueCreatorForAPI = CallerIssueCreator
	//go:fix inline
	CallerStepWriterForAPI = CallerStepWriter
	//go:fix inline
	CallerProjectDaemonForAPI = CallerProjectDaemon
	//go:fix inline
	callerPageOrBrokerToken = CallerPageOrBrokerToken
	//go:fix inline
	CallerExclusionRosterReaderForAPI = CallerExclusionRosterReader
	//go:fix inline
	CallerThePersonForAPI = CallerThePerson
	//go:fix inline
	CallerPersonalCredentialForAPI = CallerPersonalCredential
	//go:fix inline
	CallerAdminForAPI = CallerAdmin
	//go:fix inline
	CallerAdminApproveForAPI = CallerAdminApprove
	//go:fix inline
	CallerSettingsForAPI = CallerSettings
	//go:fix inline
	CallerSettingsOrControllerForAPI = CallerSettingsOrController
	//go:fix inline
	CallerBoxSessionForAPI = CallerBoxSession
	//go:fix inline
	CallerSessionMoveConsumerForAPI = CallerSessionMoveConsumer
	//go:fix inline
	CallerBrowserSignInForAPI = CallerBrowserSignIn
	//go:fix inline
	CallerProvenSessionForAPI = CallerProvenSession
	//go:fix inline
	CallerPrivacyStoreForAPI = CallerPrivacyStore
	//go:fix inline
	CallerSignInPersonForAPI = CallerSignInPerson
	//go:fix inline
	CallerSignInApproveForAPI = CallerSignInApprove
	//go:fix inline
	CallerReportSessionForAPI = CallerReportSession
	//go:fix inline
	CallerReportDaemonForAPI = CallerReportDaemon
	//go:fix inline
	CallerNamedSessionForAPI = CallerNamedSession
	//go:fix inline
	CallerIssuePlanForAPI = CallerIssuePlan
	//go:fix inline
	CallerTaskExecutionDaemonForAPI = CallerTaskExecutionDaemon
	//go:fix inline
	CallerTaskReleaseForAPI = CallerTaskRelease
	//go:fix inline
	CallerWorkflowWaitSessionForAPI = CallerWorkflowWaitSession
	//go:fix inline
	CallerIssueCloserForAPI = CallerIssueCloser

	//go:fix inline
	ScopeProjectForAPI = ScopeProject
	//go:fix inline
	ScopeSessionForAPI = ScopeSession
	//go:fix inline
	ScopeDeploymentForAPI = ScopeDeployment
	//go:fix inline
	ScopeProjectInBodyForAPI = ScopeProjectInBody
	//go:fix inline
	ScopeNoWriteForAPI = ScopeNoWrite

	//go:fix inline
	ReadWritesNothingForAPI = ReadWritesNothing
	//go:fix inline
	ReadWritesStateForAPI = ReadWritesState

	//go:fix inline
	AsOfAnswersForAPI = AsOfAnswers
	//go:fix inline
	AsOfNoHistoryForAPI = AsOfNoHistory
	//go:fix inline
	AsOfCallerForAPI = AsOfCaller
	//go:fix inline
	AsOfMemberReadsForAPI = AsOfMemberReads

	//go:fix inline
	OnlyV2ForAPI = OnlyV2

	//go:fix inline
	KindCollectionForAPI = KindCollection
	//go:fix inline
	KindLogForAPI = KindLog
	//go:fix inline
	KindItemForAPI = KindItem
	//go:fix inline
	KindSingletonForAPI = KindSingleton
	//go:fix inline
	KindStateForAPI = KindState
	//go:fix inline
	KindReportForAPI = KindReport
	//go:fix inline
	KindComputationForAPI = KindComputation
	//go:fix inline
	KindBytesForAPI = KindBytes
	//go:fix inline
	KindStreamForAPI = KindStream

	//go:fix inline
	DefaultListLimitForAPI = DefaultListLimit
	//go:fix inline
	MaxListLimitForAPI = MaxListLimit

	//go:fix inline
	BodyJSONForAPI = BodyJSON
	//go:fix inline
	BodyUploadForAPI = BodyUpload
	//go:fix inline
	BodyStateUnionForAPI = BodyStateUnion
	//go:fix inline
	BodyKindUnionForAPI = BodyKindUnion

	//go:fix inline
	PartBodyForAPI = PartBody
	//go:fix inline
	PartQueryForAPI = PartQuery

	//go:fix inline
	ProjectPathNoneForAPI = ProjectPathNone
	//go:fix inline
	ProjectPathIssueForAPI = ProjectPathIssue
	//go:fix inline
	ProjectPathProjectForAPI = ProjectPathProject
	//go:fix inline
	ProjectPathArtifactForAPI = ProjectPathArtifact
	//go:fix inline
	ProjectPathAskForAPI = ProjectPathAsk
	//go:fix inline
	ProjectPathCommentForAPI = ProjectPathComment
	//go:fix inline
	ProjectPathMessageForAPI = ProjectPathMessage
	//go:fix inline
	ProjectPathResultForAPI = ProjectPathResult
	//go:fix inline
	ProjectPathSessionForAPI = ProjectPathSession

	//go:fix inline
	ControllerRuleForAPI = ControllerRule
	//go:fix inline
	DocumentDeleteRuleForAPI = DocumentDeleteRule

	//go:fix inline
	SightPathForAPI = SightPath
	//go:fix inline
	SightFilteredForAPI = SightFiltered
	//go:fix inline
	SightUntilPrivateForAPI = SightUntilPrivate
	//go:fix inline
	SightOpenOnlyForAPI = SightOpenOnly
	//go:fix inline
	SightOwnForAPI = SightOwn
	//go:fix inline
	SightDeploymentForAPI = SightDeployment
	//go:fix inline
	SightProjectSettingsForAPI = SightProjectSettings

	//go:fix inline
	DocumentOwnerIssueForAPI = DocumentOwnerIssue
	//go:fix inline
	DocumentOwnerProjectForAPI = DocumentOwnerProject

	//go:fix inline
	DelegationIssueCommentForAPI = DelegationIssueComment
	//go:fix inline
	DelegationDocumentCommentForAPI = DelegationDocumentComment
	//go:fix inline
	DelegationCommentReplyForAPI = DelegationCommentReply
	//go:fix inline
	DelegationIssueMessageForAPI = DelegationIssueMessage
	//go:fix inline
	DelegationMessageReplyForAPI = DelegationMessageReply
	//go:fix inline
	DelegationResolveForAPI = DelegationResolve
)
