// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
package access

type ProjectArtifactsQuery struct {
	Unlinked       bool   `query:"unlinked"`
	IncludeDeleted bool   `query:"include_deleted"`
	AsOf           string `query:"as_of"`
}

type RelatedQuery struct {
	Title         string   `query:"title"`
	Text          string   `query:"text"`
	ExcludeIssue  string   `query:"exclude_issue"`
	ExcludeIssues []string `query:"exclude_issues"`
	KeywordsOnly  bool     `query:"keywords_only"`
}

type ProjectPlansQuery struct {
	Since          string `query:"since"`
	Until          string `query:"until"`
	PlannedOrRated bool   `query:"planned_or_rated"`
	Limit          int    `query:"limit"`
}

type PrioritiesQuery struct {
	Project []string `query:"project"`
	Summary bool     `query:"summary"`
}

type eventLogQuery struct {
	After int    `query:"after"`
	Limit int    `query:"limit"`
	AsOf  string `query:"as_of"`
}

type MyAnswersQuery struct {
	Limit  int `query:"limit"`
	Offset int `query:"offset"`
}

type MyAgreementsQuery struct {
	Ask    string `query:"ask"`
	Limit  int    `query:"limit"`
	Offset int    `query:"offset"`
}

type MyRepliesQuery struct {
	Kind     string `query:"kind"`
	State    string `query:"state" enum:"unread,inbox,dismissed"`
	Limit    int    `query:"limit"`
	Offset   int    `query:"offset"`
	Cursor   string `query:"cursor"`
	Issue    string `query:"issue"`
	Artifact string `query:"artifact"`
}

type SessionAnswersQuery struct {
	Since           string `query:"since"`
	MaxChars        int    `query:"max_chars"`
	CommandOutcomes bool   `query:"command_outcomes"`
	After           string `query:"after"`
	AsOf            string `query:"as_of"`
}

type knownSessionsQuery struct {
	ID []string `query:"id"`
}

type credentialApproverQuery struct {
	Approver string `query:"approver"`
}

type publishFrameQuery struct {
	As     string `query:"as"`
	Before string `query:"before"`
}
