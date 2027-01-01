package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/limits",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: "The bounds a write is held to: how long one block of a body may be and how many blocks a body may hold, how many options an ask may have and how long its question and options are together, how long a body an event carries whole may be, and the bytes a request, a document and a handoff body may hold." +
		" The response takes each limit from the constant that the server uses to enforce it. block_units is " +
		"the maximum length of one block in an item body, in UTF-16 code units. item_blocks is the maximum " +
		"number of blocks in one item body. ask_options is the maximum number of options in an ask. ask_units " +
		"is the maximum combined length of the question and all option labels and descriptions, in UTF-16 " +
		"code units. ask_question_units is the maximum length of a new ask's question, and " +
		"approval_summary_units is the maximum length of an approval request's summary, both in UTF-16 code units. " +
		"event_body_units is the maximum length of a body that an event includes in full, in " +
		"UTF-16 code units. request_bytes is the maximum size of a JSON request body without a route-specific " +
		"limit, in UTF-8 bytes. document_bytes is the maximum size of a Markdown document, in UTF-8 bytes. " +
		"handoff_bytes is the maximum size of the decoded handoff body, in UTF-8 bytes. The dispatch limits " +
		"command prints these values so clients do not need to copy the server's limits.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getLimits(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/limit-set"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: model.DispatchLimits{}},
})
