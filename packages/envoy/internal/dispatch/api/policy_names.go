package api

type (
	//go:fix inline
	callerRule = Caller
	//go:fix inline
	callerKind = CallerKind
	//go:fix inline
	writeScope = WriteScope
	//go:fix inline
	idRoute = IDRoute
	//go:fix inline
	routeScopeSet = Scopes
	//go:fix inline
	readWrites = ReadWrites
	//go:fix inline
	readEntry = Read
	//go:fix inline
	routeVersions = Versions
	//go:fix inline
	resourceKind = ResourceKind
	//go:fix inline
	positionField = PositionField
	//go:fix inline
	listBounds = ListBounds
	//go:fix inline
	bodyKind = BodyKind
	//go:fix inline
	requestBody = RequestBody
	//go:fix inline
	routeBodyLimit = BodyLimit
	//go:fix inline
	requestPart = RequestPart
	//go:fix inline
	authorityWhere = AuthorityWhere
	//go:fix inline
	authorityRule = AuthorityRule
	//go:fix inline
	projectPath = ProjectPath
	//go:fix inline
	sightClass = SightClass
	//go:fix inline
	documentOwnerKind = DocumentOwnerKind
	//go:fix inline
	cliBinding = CLIBinding
	//go:fix inline
	dataCheck = DataCheck
	//go:fix inline
	delegationWrite = DelegationWrite
	//go:fix inline
	scopeRule = ScopeRule

	//go:fix inline
	routeIndexPosition = RouteIndexPosition
	//go:fix inline
	routeAnswer = StatusBody
)

const (
	//go:fix inline
	callerUndeclared = CallerUndeclared
	//go:fix inline
	callerNone = CallerNone
	//go:fix inline
	callerSignedIn = CallerSignedIn
	//go:fix inline
	callerBearer = CallerBearer
	//go:fix inline
	callerBrowser = CallerBrowser
	//go:fix inline
	callerPerson = CallerPerson
	//go:fix inline
	callerArtifactDelete = CallerArtifactDelete
	//go:fix inline
	callerPersonApprove = CallerPersonApprove
	//go:fix inline
	callerOwnSession = CallerOwnSession
	//go:fix inline
	callerLegionDaemon = CallerLegionDaemon
	//go:fix inline
	callerRoleHolderDaemon = CallerRoleHolderDaemon
	//go:fix inline
	callerNoticeDaemon = CallerNoticeDaemon
	//go:fix inline
	callerResultsToken = CallerResultsToken
	//go:fix inline
	callerAuthor = CallerAuthor
	//go:fix inline
	callerFollower = CallerFollower
	//go:fix inline
	callerProjectRepositoryReader = CallerProjectRepositoryReader
	//go:fix inline
	callerAccessAccount = CallerAccessAccount
	//go:fix inline
	callerServiceAlone = CallerServiceAlone
	//go:fix inline
	callerSubscriptionRemover = CallerSubscriptionRemover
	//go:fix inline
	callerUnscoped = CallerUnscoped
	//go:fix inline
	callerProjectController = CallerProjectController
	//go:fix inline
	callerIssueCreator = CallerIssueCreator
	//go:fix inline
	callerStepWriter = CallerStepWriter
	//go:fix inline
	callerProjectDaemon = CallerProjectDaemon
	//go:fix inline
	callerPageOrBrokerToken = CallerPageOrBrokerToken
	//go:fix inline
	callerExclusionRosterReader = CallerExclusionRosterReader
	//go:fix inline
	callerThePerson = CallerThePerson
	//go:fix inline
	callerPersonalCredential = CallerPersonalCredential
	//go:fix inline
	callerAdmin = CallerAdmin
	//go:fix inline
	callerAdminApprove = CallerAdminApprove
	//go:fix inline
	callerSettings = CallerSettings
	//go:fix inline
	callerSettingsOrController = CallerSettingsOrController
	//go:fix inline
	callerBoxSession = CallerBoxSession
	//go:fix inline
	callerSessionMoveConsumer = CallerSessionMoveConsumer
	//go:fix inline
	callerBrowserSignIn = CallerBrowserSignIn
	//go:fix inline
	callerProvenSession = CallerProvenSession
	//go:fix inline
	callerPrivacyStore = CallerPrivacyStore
	//go:fix inline
	callerSignInPerson = CallerSignInPerson
	//go:fix inline
	callerSignInApprove = CallerSignInApprove
	//go:fix inline
	callerReportSession = CallerReportSession
	//go:fix inline
	callerReportDaemon = CallerReportDaemon
	//go:fix inline
	callerNamedSession = CallerNamedSession
	//go:fix inline
	callerIssuePlan = CallerIssuePlan
	//go:fix inline
	callerTaskExecutionDaemon = CallerTaskExecutionDaemon
	//go:fix inline
	callerTaskRelease = CallerTaskRelease
	//go:fix inline
	callerWorkflowWaitSession = CallerWorkflowWaitSession
	//go:fix inline
	callerIssueCloser = CallerIssueCloser

	//go:fix inline
	scopeProject = ScopeProject
	//go:fix inline
	scopeSession = ScopeSession
	//go:fix inline
	scopeDeployment = ScopeDeployment
	//go:fix inline
	scopeProjectInBody = ScopeProjectInBody
	//go:fix inline
	scopeNoWrite = ScopeNoWrite

	//go:fix inline
	readWritesNothing = ReadWritesNothing
	//go:fix inline
	readWritesState = ReadWritesState

	//go:fix inline
	asOfUnset = AsOfUnset
	//go:fix inline
	asOfAnswers = AsOfAnswers
	//go:fix inline
	asOfNoHistory = AsOfNoHistory
	//go:fix inline
	asOfCaller = AsOfCaller
	//go:fix inline
	asOfMemberReads = AsOfMemberReads

	//go:fix inline
	onlyV2 = OnlyV2

	//go:fix inline
	kindCollection = KindCollection
	//go:fix inline
	kindLog = KindLog
	//go:fix inline
	kindItem = KindItem
	//go:fix inline
	kindSingleton = KindSingleton
	//go:fix inline
	kindState = KindState
	//go:fix inline
	kindReport = KindReport
	//go:fix inline
	kindComputation = KindComputation
	//go:fix inline
	kindBytes = KindBytes
	//go:fix inline
	kindStream = KindStream

	//go:fix inline
	defaultListLimit = DefaultListLimit
	//go:fix inline
	maxListLimit = MaxListLimit
	//go:fix inline
	includedPageMax = IncludedPageMax

	//go:fix inline
	bodyNone = BodyNone
	//go:fix inline
	bodyJSON = BodyJSON
	//go:fix inline
	bodyUpload = BodyUpload
	//go:fix inline
	bodyStateUnion = BodyStateUnion
	//go:fix inline
	bodyKindUnion = BodyKindUnion

	//go:fix inline
	partBody = PartBody
	//go:fix inline
	partQuery = PartQuery

	//go:fix inline
	projectPathNone = ProjectPathNone
	//go:fix inline
	projectPathIssue = ProjectPathIssue
	//go:fix inline
	projectPathProject = ProjectPathProject
	//go:fix inline
	projectPathArtifact = ProjectPathArtifact
	//go:fix inline
	projectPathAsk = ProjectPathAsk
	//go:fix inline
	projectPathComment = ProjectPathComment
	//go:fix inline
	projectPathMessage = ProjectPathMessage
	//go:fix inline
	projectPathResult = ProjectPathResult
	//go:fix inline
	projectPathSession = ProjectPathSession
	//go:fix inline
	projectPathMarkedDocument = ProjectPathMarkedDocument

	//go:fix inline
	controllerRule = ControllerRule
	//go:fix inline
	documentDeleteRule = DocumentDeleteRule
	//go:fix inline
	sightUnset = SightUnset
	//go:fix inline
	sightPath = SightPath
	//go:fix inline
	sightFiltered = SightFiltered
	//go:fix inline
	sightUntilPrivate = SightUntilPrivate
	//go:fix inline
	sightOpenOnly = SightOpenOnly
	//go:fix inline
	sightOwn = SightOwn
	//go:fix inline
	sightDeployment = SightDeployment
	//go:fix inline
	sightProjectSettings = SightProjectSettings

	//go:fix inline
	documentOwnerNone = DocumentOwnerNone
	//go:fix inline
	documentOwnerIssue = DocumentOwnerIssue
	//go:fix inline
	documentOwnerProject = DocumentOwnerProject

	//go:fix inline
	delegationIssueComment = DelegationIssueComment
	//go:fix inline
	delegationDocumentComment = DelegationDocumentComment
	//go:fix inline
	delegationCommentReply = DelegationCommentReply
	//go:fix inline
	delegationIssueMessage = DelegationIssueMessage
	//go:fix inline
	delegationMessageReply = DelegationMessageReply
	//go:fix inline
	delegationResolve = DelegationResolve
)
