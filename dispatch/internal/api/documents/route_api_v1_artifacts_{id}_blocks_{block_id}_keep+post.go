package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/blocks/{block_id}/keep",
	Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
	Sight:       routing.SightPath,
	Description: "Record that the caller agrees with a decision, as the text they read it at: {text_sha256}, the sum of the decision's own text as they read it. The block is an agent's decision, a decision block of any document of an issue. A decision's text sum covers its own words and none of the readings it closes with. A decision whose text changed since is 409 DECISION_CHANGED with nothing written, and a body without the sum is 400 INVALID_KEEP. Each person's agreement stands until they take it back, beside those of others and, once the text changes, beside their own with the new text; the person's own agreement replaces one that their agent made, and no agent's replaces the person's own. A decision marked replaced and any other block are 404 TARGET_NOT_FOUND. Answers the caller's agreement and appends decision.kept, which wakes nobody, also where that agreement stands already and stays as it is.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).keepDecision(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPut, "/issues/{key}/decisions/{block_id}/state"),
	WriteClass:  routing.ScopeProject,
	ID:          &routing.IDRoute{Kind: "artifact", Blocks: true, NotFound: apicode.ArtifactNotFound, BlockNotFound: apicode.BlockNotFound},
	ApproveOnly: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.DecisionKeep{}, Request: keepDecisionInput{},
	},
})
