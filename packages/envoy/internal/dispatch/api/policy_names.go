package api

// The policy types keep, as aliases, the names they had before they were exported, which the
// route files and the rest of package api, its tests included, write. Each exported type leaves
// package api for package routing through the carry, which rewrites none of those files.
type (
	routeAuth         = Auth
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

// The constants of the policy types keep the names the route files and this package's tests write,
// for the same reason.
const (
	authPublic = AuthPublic
	authAny    = AuthAny
	authBearer = AuthBearer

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
