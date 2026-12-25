package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerManagesProjectAccess},
		Method:     http.MethodGet, Pattern: "/projects/{key}/access", Auth: authAny,
		Sight: sightPath, AdminsReach: true,
		Description: "Read who may see the project and who changes that: its owner, its visibility (public or private), " +
			"the people and groups its list names, the people it names who have not signed in, and its Slack channels. " +
			"A restricted member reads only their own entry and the owner's: `people` names at most the two of them, " +
			"and `groups`, `not_signed_in` and `slack_channels` are empty. `slack_channels_changed_at` is null. " +
			"A project the caller does not see is 404 PROJECT_NOT_FOUND, as a key no project holds. An administrator " +
			"(DISPATCH_ADMINS) signed in as themselves reads every project's record; an agent credential acting for one " +
			"reads the record of a project its own list names, and of any public project, as every full member's " +
			"credential does. The record is not the content: an administrator reads none of a private project's issues, " +
			"documents or sessions unless its list names them.",
		Handler:     s.getProjectAccess,
		Read:        readNoHistory,
		Shape:       routeShape{Status: http.StatusOK, Response: model.ProjectAccess{}},
		OAuthScopes: v2PersonScope,
		Resource:    "access", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal},
	}
})
