package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/access", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, AdminsReach: true,
		Description: "Read who may see the project and who changes that: its owner, its visibility (public or private), " +
			"the people and groups its list names, the people it names who have not signed in, and its Slack channels. " +
			"A restricted member reads only their own entry and the owner's: `people` names at most the two of them, " +
			"and `groups`, `not_signed_in` and `slack_channels` are empty. `slack_channels_changed_at` is null. " +
			"A project the caller does not see is 404 PROJECT_NOT_FOUND, as a key no project holds. An administrator " +
			"(DISPATCH_ADMINS) signed in as themselves reads every project's record; an agent credential acting for one " +
			"reads the record of a project its own list names, and of any public project, as every full member's " +
			"credential does. The record is not the content: an administrator reads none of a private project's issues, " +
			"documents or sessions unless its list names them.",
		Handler:  (&Server{Server: s}).getProjectAccess,
		Read:     core.ReadNoHistory,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		Resource: "access", Kind: routing.KindSingleton,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
