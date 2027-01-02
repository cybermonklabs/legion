package deliveries

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DeliveryAttemptInput asks for one more attempt of a delivery.
type DeliveryAttemptInput struct {
	Delivery string       `json:"delivery" required:"true" enum:"btw,aside,steer" description:"The mode of the new attempt."`
	Actor    *model.Actor `json:"actor"`
}

type SendAgainInput struct {
	routing.Chain
	ID   string `path:"id" description:"The id of the delivery: the id of the comment, a colon and the target."`
	Body DeliveryAttemptInput
}

type SendAgainAnswer struct{ Body displaymodel.DeliveryItem }

var SendAgain = routing.Declare(Operations, routing.Operation[SendAgainInput, SendAgainAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/deliveries/{id}/attempts", DefaultStatus: http.StatusCreated,
		Description: "Send a comment to one of its receivers again, in the mode that delivery names. A session names itself in actor " +
			"where its credential proves none; a person names nothing. Answers 201 the delivery with its attempts in order: the new one " +
			"is the last, as the relay settled it within a second, or pending. Of a text sent straight to an agent, an attempt that a " +
			"stopped send left owed in the same mode is taken up again and keeps its number; one that is owed in another mode is " +
			"recorded as failed, and the new attempt follows it. For a text to an agent that the caller may not see, the answer holds " +
			"the first attempt alone, as it was stored, and write_recipients with known false and no item. 410 COMMENT_DELETED for a " +
			"deleted comment. 404 DELIVERY_NOT_FOUND for an id that names no comment, no receiver of it, or a comment that the caller " +
			"may not read.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, Scope: routing.ScopeSession, KeptAnswer: routing.KeptNoProject,
		Resource: "attempts", Kind: routing.KindCollection, Key: "{attempt}",
		IDs: &routing.IDRoute{Reason: "a delivery id"},
		Refusals: []apicode.Refusal{
			core.ValueInvalidRefusal, core.OwnerBusyRefusal,
			{Condition: apicode.DeliveryMissing, Code: apicode.DeliveryNotFound},
			{Condition: apicode.CommentWithdrawn, Code: apicode.CommentDeleted},
		},
	},
})
