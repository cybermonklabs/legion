package asks

import (
	"net/http"
	"net/url"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Read reads one ask.
var Read = routing.Declare(Operations, routing.Operation[ReadInput, ReadAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/asks/{id}",
		Description: "Read one ask, as the lists of asks answer it, with the block position of its anchor. " + RowText +
			" Its thread's claimant is the session holding its issue's claim and route its issue's route, whom a person's " +
			"answer and replies also reach, and route_holder the session that route reaches now, live or one that has " +
			"missed its heartbeats (route_status holder_unresponsive): the session itself or " +
			"the role's holder; each is null when absent, route_holder also when nobody holds the route or the caller " +
			"may not see who does or the role's project, or when the Envoy listener did not answer, and all are null on a project document's ask. 404 ASK_NOT_FOUND for an id no ask has.",
	},
	Policy: routing.Policy{
		Resource: "asks", Kind: routing.KindItem, Key: "{id}", Versions: routing.OnlyV2,
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightPath,
		IDs:    ids,
		Judge:  &routing.JudgeAdmission{Queries: []url.Values{{}}},
		Read: routing.Read{
			Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers,
			AtACut: "At a cut the route reads the ask at its newest state event at or before the cut, with its newest reply then, " +
				"and include=thread the replies, the edits, the answers and the followers that it had then. An ask opened after the cut is 404 ASK_NOT_FOUND.",
			WriteNote: "The ask's anchor block is read through the document service, whose queue compacts a document after a cold read of it.",
		},
		AbsentFields: append(absent.AskV2Fields(""), absent.Field{Pointer: "/anchor_block", Reason: absent.ReasonAnchorBlock}),
		Authorities:  []routing.AuthorityRule{MarkAuthority},
		Refusals:     []apicode.Refusal{queryKeyUnknown, askMissing, actingSessionMismatch},
	},
})

type ReadInput struct {
	routing.Chain
	ID string `path:"id"`
	routing.PastTime
	Include []string `query:"include" enum:"thread,mark"`
}

type ReadAnswer struct{ Body displaymodel.AskV2 }
