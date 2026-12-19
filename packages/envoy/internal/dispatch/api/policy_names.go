package api

// The policy types keep the names the route files write. Each exported type leaves package api for
// package routing through the carry, which rewrites no route file, so the route files keep
// naming these.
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
	positionType      = PositionType
	positionField     = PositionField
	listBounds        = ListBounds
	bodyKind          = BodyKind
	requestBody       = RequestBody
	routeBodyLimit    = BodyLimit
	requestPart       = RequestPart
	authorityWhere    = AuthorityWhere
	authorityRule     = AuthorityRule
	projectPath       = ProjectPath
	documentOwnerKind = DocumentOwnerKind
	cliBinding        = CLIBinding
	dataCheck         = DataCheck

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

	bothVersions = BothVersions
	onlyV2       = OnlyV2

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

	projectPathNone     = ProjectPathNone
	projectPathIssue    = ProjectPathIssue
	projectPathProject  = ProjectPathProject
	projectPathArtifact = ProjectPathArtifact
	projectPathAsk      = ProjectPathAsk
	projectPathComment  = ProjectPathComment
	projectPathMessage  = ProjectPathMessage
	projectPathResult   = ProjectPathResult

	documentOwnerNone    = DocumentOwnerNone
	documentOwnerIssue   = DocumentOwnerIssue
	documentOwnerProject = DocumentOwnerProject
)
