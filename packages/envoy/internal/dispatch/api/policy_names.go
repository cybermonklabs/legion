package api

type (
	callerRule        = Caller
	callerKind        = CallerKind
	writeScope        = WriteScope
	idRoute           = IDRoute
	routeScopeSet     = Scopes
	readWrites        = ReadWrites
	asOfKind          = AsOfKind
	readEntry         = Read
	routeVersions     = Versions
	resourceKind      = ResourceKind
	positionField     = PositionField
	listBounds        = ListBounds
	bodyKind          = BodyKind
	requestBody       = RequestBody
	routeBodyLimit    = BodyLimit
	requestPart       = RequestPart
	authorityWhere    = AuthorityWhere
	authorityRule     = AuthorityRule
	projectPath       = ProjectPath
	sightClass        = SightClass
	documentOwnerKind = DocumentOwnerKind
	cliBinding        = CLIBinding
	dataCheck         = DataCheck
	delegationWrite   = DelegationWrite
	scopeRule         = ScopeRule

	routeIndexPosition = RouteIndexPosition
	routeAnswer        = StatusBody
)

const (
	callerUndeclared              = CallerUndeclared
	callerNone                    = CallerNone
	callerSignedIn                = CallerSignedIn
	callerBearer                  = CallerBearer
	callerBrowser                 = CallerBrowser
	callerPerson                  = CallerPerson
	callerPersonApprove           = CallerPersonApprove
	callerOwnSession              = CallerOwnSession
	callerLegionDaemon            = CallerLegionDaemon
	callerFenceRaiser             = CallerFenceRaiser
	callerRoleHolderDaemon        = CallerRoleHolderDaemon
	callerNoticeDaemon            = CallerNoticeDaemon
	callerResultsToken            = CallerResultsToken
	callerAuthor                  = CallerAuthor
	callerFollower                = CallerFollower
	callerProjectRepositoryReader = CallerProjectRepositoryReader
	callerAccessAccount           = CallerAccessAccount
	callerServiceAlone            = CallerServiceAlone
	callerSubscriptionRemover     = CallerSubscriptionRemover
	callerUnscoped                = CallerUnscoped
	callerProjectController       = CallerProjectController
	callerIssueCreator            = CallerIssueCreator
	callerStepWriter              = CallerStepWriter
	callerProjectDaemon           = CallerProjectDaemon
	callerPageOrBrokerToken       = CallerPageOrBrokerToken
	callerExclusionRosterReader   = CallerExclusionRosterReader
	callerThePerson               = CallerThePerson
	callerPersonalCredential      = CallerPersonalCredential
	callerAdmin                   = CallerAdmin
	callerAdminApprove            = CallerAdminApprove
	callerSettings                = CallerSettings
	callerSettingsOrController    = CallerSettingsOrController
	callerBoxSession              = CallerBoxSession
	callerSessionMoveConsumer     = CallerSessionMoveConsumer
	callerBrowserSignIn           = CallerBrowserSignIn
	callerProvenSession           = CallerProvenSession
	callerPrivacyStore            = CallerPrivacyStore
	callerSignInPerson            = CallerSignInPerson
	callerSignInApprove           = CallerSignInApprove
	callerReportSession           = CallerReportSession
	callerReportDaemon            = CallerReportDaemon
	callerNamedSession            = CallerNamedSession
	callerIssuePlan               = CallerIssuePlan
	callerTaskExecutionDaemon     = CallerTaskExecutionDaemon
	callerTaskRelease             = CallerTaskRelease
	callerWorkflowWaitSession     = CallerWorkflowWaitSession
	callerIssueCloser             = CallerIssueCloser

	scopeProject       = ScopeProject
	scopeSession       = ScopeSession
	scopeDeployment    = ScopeDeployment
	scopeProjectInBody = ScopeProjectInBody
	scopeNoWrite       = ScopeNoWrite

	readWritesNothing = ReadWritesNothing
	readWritesState   = ReadWritesState

	asOfUnset       = AsOfUnset
	asOfAnswers     = AsOfAnswers
	asOfNoHistory   = AsOfNoHistory
	asOfCaller      = AsOfCaller
	asOfMemberReads = AsOfMemberReads

	onlyV2 = OnlyV2

	kindCollection  = KindCollection
	kindLog         = KindLog
	kindItem        = KindItem
	kindSingleton   = KindSingleton
	kindState       = KindState
	kindReport      = KindReport
	kindComputation = KindComputation
	kindBytes       = KindBytes
	kindStream      = KindStream

	defaultListLimit = DefaultListLimit
	maxListLimit     = MaxListLimit
	includedPageMax  = IncludedPageMax

	bodyNone       = BodyNone
	bodyJSON       = BodyJSON
	bodyUpload     = BodyUpload
	bodyStateUnion = BodyStateUnion
	bodyKindUnion  = BodyKindUnion

	partBody  = PartBody
	partQuery = PartQuery

	projectPathNone           = ProjectPathNone
	projectPathIssue          = ProjectPathIssue
	projectPathProject        = ProjectPathProject
	projectPathArtifact       = ProjectPathArtifact
	projectPathAsk            = ProjectPathAsk
	projectPathComment        = ProjectPathComment
	projectPathMessage        = ProjectPathMessage
	projectPathResult         = ProjectPathResult
	projectPathSession        = ProjectPathSession
	projectPathMarkedDocument = ProjectPathMarkedDocument

	noScopeRule          = NoScopeRule
	controllerRule       = ControllerRule
	sightUnset           = SightUnset
	sightPath            = SightPath
	sightFiltered        = SightFiltered
	sightUntilPrivate    = SightUntilPrivate
	sightOpenOnly        = SightOpenOnly
	sightOwn             = SightOwn
	sightDeployment      = SightDeployment
	sightProjectSettings = SightProjectSettings

	documentOwnerNone    = DocumentOwnerNone
	documentOwnerIssue   = DocumentOwnerIssue
	documentOwnerProject = DocumentOwnerProject

	delegationIssueComment    = DelegationIssueComment
	delegationDocumentComment = DelegationDocumentComment
	delegationCommentReply    = DelegationCommentReply
	delegationIssueMessage    = DelegationIssueMessage
	delegationMessageReply    = DelegationMessageReply
	delegationResolve         = DelegationResolve
)
