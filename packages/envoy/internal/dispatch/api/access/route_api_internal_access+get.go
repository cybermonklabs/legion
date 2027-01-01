package access

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type accessQuery struct {
	Person  string `query:"person" description:"The login of the person. A request without project must name one."`
	Project string `query:"project" description:"The key of the project."`
	Include string `query:"include" enum:"repositories" description:"Answer the repositories of the project alone, for the readers of that list."`
}

type accessAnswer struct {
	Project                string     `json:"project,omitempty"`
	Visibility             string     `json:"visibility,omitempty" enum:"public,private"`
	Owner                  *string    `json:"owner,omitempty"`
	Person                 *string    `json:"person,omitempty"`
	MemberKind             string     `json:"member_kind,omitempty" enum:"full,restricted,none"`
	Visible                *bool      `json:"visible,omitempty"`
	SlackChannels          []string   `json:"slack_channels,omitempty" nullable:"true"`
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at,omitempty" nullable:"true"`
	Holder                 *bool      `json:"holder,omitempty"`
	Held                   *bool      `json:"held,omitempty"`
	AsOf                   *time.Time `json:"as_of,omitempty"`
	NotHeldUntil           *time.Time `json:"not_held_until,omitempty"`
	Repositories           []string   `json:"repositories,omitempty" description:"Each repository of the project as owner/name in lower case, once each and sorted."`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/access", Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.SecretsBroker}},
		Description: "Read what a person may see, for the secrets broker. With person alone, the answer holds the kind of member that the person is, and the time of the read. " +
			"With project, it holds whether the person may see that project, its owner, its visibility and its Slack channels. Without a person, visible tells whether the project is public. " +
			"Only the service accounts of DISPATCH_ACCESS_ACCOUNTS read these two. " +
			"With project and include=repositories, it holds the repositories that the project may use, and nothing else. Only the service accounts of DISPATCH_PROJECT_REPOSITORY_READERS read them. " +
			"A caller on one list alone gets the parts of that list alone.",
		Resource: "access", Kind: core.KindReportForAPI,
		Query: accessQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: accessAnswer{},
			NoETag: "The answer for a person alone holds the database's now() of its own statement."},
		By: core.CaseChoice{
			Fields: []string{"project", "include"}, Names: []string{"person", "membership", "repositories"},
			Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
				switch {
				case sent.Has("include") && !sent.Has("project"):
					return "", sent.Refuse("include", "the repositories are read for one project, and this request names none")
				case sent.Has("include"):
					return sent.Text("include"), nil
				case sent.Has("project"):
					return "membership", nil
				}
				return "person", nil
			},
		},
		Cases: core.Cases{
			"person":       {Entry: personAccessRow(s)},
			"membership":   {Path: map[string]string{"key": "project"}, Entry: projectAccessRow(s)},
			"repositories": {Path: map[string]string{"key": "project"}, Entry: projectRepositoriesRow(s), Takes: []string{"include"}},
		},
		RefusalForm: core.RefusalProblem,
	}
})
