package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
<<<<<<< 05a4f6ee
		OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph, store.OwnerReadsRepositoryReferences},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		OwnerRules: []store.OwnerRule{store.OwnerFillsCopiedSources, store.OwnerReadsSearchCandidates, store.OwnerStatesDerivedGraph},
=======
		OwnerRules: []store.OwnerRule{store.OwnerFillsCopiedSources, store.OwnerFindsCopiedProjects, store.OwnerReadsSearchCandidates, store.OwnerStatesDerivedGraph},
>>>>>>> origin/legion/i19-e812
		Method:     http.MethodPost, Pattern: "/going-requests", Auth: authAny, Versions: onlyV2,
		Sight: sightFiltered,
		Description: fmt.Sprintf("Ask a question of what Dispatch holds: records the question and "+
			"answers 201 with its run - whose ends_at is the %s "+
			"the run has to answer in - and answers it behind that, each frame of the answer stored for GET "+
			"/api/v2/going-requests/{id}/stream to carry. A caller that sent Dispatch-Trees: 1 is also given "+
			"words_tree, the words as the tree a reader is shown. words is required (400 GOING_INPUT when it is blank) and at "+
			"most %d characters (400 CAP_EXCEEDED); project is the project key the question is asked of, empty "+
			"asking of every project (400 INVALID_PROJECT when it is not a key), and a credential scoped to one "+
			"project may ask of any project or of every project. Such a credential gets 404 PROJECT_NOT_FOUND, and "+
			"records nothing, for a project that does not exist and for a private project that it does not name. The run belongs to the credential that asked it, which the stream "+
			"compares its reader with, so a credential that names nobody - the deployment's shared token - is "+
			"refused 403 %s and records nothing. Each search the run makes finds only items of the projects that "+
			"credential may read when the search runs. With no model configured the run is recorded all the same and its "+
			"stream carries the error frame %s.", contracts.GoingRunWindow, contracts.GoingWordsMax,
			apicode.GoingAskerNamesNobody.Name(), contracts.GoingErrorNoModelConfigured),
		Handler:  s.createGoingRequestV2,
		Resource: "going-requests", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: createGoingRequestInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: goingRequest{}},
		Scope: scopeProjectInBody,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, goingAskerNamesNobodyRefusal, goingWordsBlankRefusal,
			valuePastBoundRefusal, bodyProjectMalformedRefusal,
			apicode.Refusal{Condition: apicode.GoingProjectOutOfReach, Code: apicode.ProjectNotFound}},
	}
})
