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
)
