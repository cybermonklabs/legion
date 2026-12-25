package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost, Pattern: "/api/v1/going/requests", Auth: authAny,
	Sight:       sightFiltered,
	Description: fmt.Sprintf("Ask a question of what Dispatch holds {words, project}: records the question and answers 201 with its run - {id, author, project, words, created_at, ends_at}, whose ends_at is the %s the run has to answer in - and answers it behind that, each frame of the answer stored for GET /api/v1/going/requests/{id}/stream to carry. A caller that sent Dispatch-Trees: 1 is also given words_tree, the words as the tree a reader is shown. words is required (400 GOING_INPUT when it is blank) and at most %d characters (400 CAP_EXCEEDED); project is the project key the question is asked of, empty asking of every project (400 INVALID_PROJECT when it is not a key), and a credential scoped to one project may ask of any project or of every project. Such a credential gets 404 PROJECT_NOT_FOUND, and records nothing, for a project that does not exist and for a private project that it does not name. The run belongs to the credential that asked it, which the stream compares its reader with, so a credential that names nobody - the deployment's shared token - is refused 403 %s and records nothing: no reader of that run could ever be served it. Each search the run makes finds only items of the projects that credential may read when the search runs. With no model configured the run is recorded all the same and its stream carries the error frame %s, so a reader learns that from the stream, where every other failure of a run is reported, and not from a status of this route's own.", contracts.GoingRunWindow, contracts.GoingWordsMax, apicode.GoingAskerNamesNobody.V1Name(), contracts.GoingErrorNoModelConfigured),
	Handler:     (*server).createGoingRequest,
	Successor:   successorIs(http.MethodPost, "/going-requests"),
	WriteClass:  scopeProjectInBody,
	Shape: routeShape{
		Status: http.StatusCreated, Response: goingRequest{}, Request: createGoingRequestInput{},
	},
})
