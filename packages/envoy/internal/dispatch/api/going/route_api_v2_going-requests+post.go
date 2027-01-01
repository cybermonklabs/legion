package going

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/going-requests", Caller: routing.Caller{Kind: routing.CallerAuthor}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered,
		Going: goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Description: fmt.Sprintf("Ask a question of what Dispatch holds: records the question and "+
			"answers 201 with its run - whose ends_at is the end of the run's lease, which the server answering "+
			"it renews while the run works, so a run has no time limit - and answers it behind that, each frame of the answer stored for GET "+
			"/api/v2/going-requests/{id}/stream to carry. A caller that sent Dispatch-Trees: 1 is also given "+
			"words_tree, the words as the tree a reader is shown. words is required (400 GOING_INPUT when it is blank) and at "+
			"most %d characters (400 CAP_EXCEEDED); project is the project key the question is asked of, empty "+
			"asking of every project (400 INVALID_PROJECT when it is not a key), and a credential scoped to one "+
			"project may ask of any project or of every project. Such a credential gets 404 PROJECT_NOT_FOUND, and "+
			"records nothing, for a project that does not exist and for a private project that it does not name or that the person it acts for does not see. "+
			"Once a project is private, every caller gets the same for a project that does not exist or that they do not see. "+
			"A limited member, also by a token, is held to this while every project is public too. The run belongs to the credential that asked it, which the stream "+
			"compares its reader with, so a credential that names nobody - the deployment's shared token - is "+
			"refused 403 %s and records nothing. Each search the run makes finds only items of the projects that "+
			"credential may read when the search runs. With no model configured the run is recorded all the same and its "+
			"stream carries the error frame %s.", contracts.GoingWordsMax,
			apicode.GoingAskerNamesNobody.Name(), contracts.GoingErrorNoModelConfigured),
		Handler:  (&Server{Server: s}).CreateGoingRequestV2,
		Resource: "going-requests", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: createGoingRequestInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: GoingRequest{}},
		Scope: routing.ScopeProjectInBody,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, goingAskerNamesNobodyRefusal, goingWordsBlankRefusal,
			core.ValuePastBoundRefusal, bodyProjectMalformedRefusal,
			apicode.Refusal{Condition: apicode.GoingProjectOutOfReach, Code: apicode.ProjectNotFound}},
	}
})
