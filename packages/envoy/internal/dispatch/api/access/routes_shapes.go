// routes_shapes.go declares the query parameters of this package's routes and those of routes that
// other subjects serve.
// How a route states its shape is in core's routes_shapes.go.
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
	Since            string `query:"since"`
	MaxChars         int    `query:"max_chars"`
	CommandOutcomes  bool   `query:"command_outcomes"`
	TargetedComments bool   `query:"targeted_comments"`
	After            string `query:"after"`
	AsOf             string `query:"as_of"`
}

type knownSessionsQuery struct {
	ID []string `query:"id"`
}

type credentialApproverQuery struct {
	Approver string `query:"approver"`
}
