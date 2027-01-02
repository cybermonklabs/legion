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

// The states that the receiver of a delivery gives one of its attempts.
const (
	StateAccepted = "accepted"
	StateSaved    = "saved"
	StateFailed   = "failed"
)

// DeliveryChange is the new state of one attempt of a delivery.
type DeliveryChange struct {
	State                   string                             `json:"state" required:"true" enum:"accepted,saved,failed"`
	Attempt                 int                                `json:"attempt" required:"true" minimum:"1" maximum:"2147483647" description:"The number of the attempt that the session got."`
	Actor                   *model.Actor                       `json:"actor" description:"The session, where its credential proves none."`
	EnvoyStoredAt           *string                            `json:"envoy_stored_at" description:"Of accepted and saved: when Envoy stored the envelope, an RFC 3339 time. It goes into the metrics alone, and a time that does not read is left out of them."`
	PluginReceiptToAcceptMS *float64                           `json:"plugin_receipt_to_accept_ms" description:"Of accepted and saved: how long the plugin held the text. It goes into the metrics alone."`
	FirstHandling           *string                            `json:"first_handling" description:"Of accepted: the token of the listener's record of the first handoff of this attempt. It lets a session take an attempt that is older than a minute. With saved, it is not read."`
	Error                   *string                            `json:"error" description:"Of failed, and required there: why the session could not take the comment."`
	CommandOutcome          *model.SessionAnswerCommandOutcome `json:"command_outcome" enum:"ran,refused,not_sent" description:"Of failed: what became of the command, of a direct command that the session accepted."`
}

type ChangeInput struct {
	routing.Chain
	ID     string `path:"id" description:"The id of the delivery: the id of the comment, a colon and the target. For the side question of a definition, the id of the definition stands in the comment's place."`
	Prefer string `header:"Prefer" description:"wait=N says that the session still waits N whole seconds for the answer. An accept that needs the listener's record waits for it until one second before that time ends, counted from the arrival of the request."`
	Body   DeliveryChange
}

// ChangedDelivery is the delivery after the change, with what a session needs of a text that it took.
type ChangedDelivery struct {
	displaymodel.DeliveryItem
	Body            *string `json:"body,omitempty" description:"Of accepted and saved: the text that the session runs as its turn."`
	AlreadyAccepted bool    `json:"already_accepted,omitempty" description:"True where an earlier request of this session accepted the attempt. A caller that got that request's answer carries nothing out. Left out otherwise."`
}

type ChangeAnswer struct{ Body ChangedDelivery }

var Change = routing.Declare(Operations, routing.Operation[ChangeInput, ChangeAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch, Path: "/deliveries/{id}",
		Description: "The session that got an attempt says what became of it, and gets the delivery with its attempts in order. " +
			"accepted: the session takes a text that a person sent straight to it as its turn, and body is that text. A text is taken " +
			"once, within a minute of the attempt, or later under the Idempotency-Key and the first_handling of the listener's record. " +
			"Each 409 ACCEPT_* says why an attempt gives no turn: a comment on an issue or a document never does (409 ACCEPT_NOT_DIRECT). " +
			"saved: the same, for a text that the session's conversation already holds, with no limit of time. " +
			"failed: the session could not take the comment, and error says why. An attempt that is answered or failed stays as it is. " +
			"The live holder of a role and a session that took another's place may report failed too; 503 ENVOY_UNAVAILABLE where the " +
			"listener does not say who that is. For the side question of a definition, failed stores nothing and answers no attempts. " +
			"A member that belongs to another state is 400 INVALID_INPUT. 403 ACTOR_SESSION_MISMATCH for an attempt of another session. " +
			"404 DELIVERY_NOT_FOUND for an id that names no comment, no receiver of it, no such attempt, or a comment that the caller may not read.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.ActorSessionMismatch}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, Scope: routing.ScopeSession, KeptAnswer: routing.KeptNoProject, SessionOwnsKey: true,
		Resource: "deliveries", Kind: routing.KindItem, Key: "{id}",
		IDs: &routing.IDRoute{Reason: "a delivery id"},
		Refusals: []apicode.Refusal{
			core.ValueInvalidRefusal, core.OwnerBusyRefusal, core.EnvoyUnreachableRefusal,
			{Condition: apicode.DeliveryMissing, Code: apicode.DeliveryNotFound},
			{Condition: apicode.CommentWithdrawn, Code: apicode.CommentDeleted},
			{Condition: apicode.AcceptOfIndirectMessage, Code: apicode.AcceptNotDirect},
			{Condition: apicode.AcceptOfMessageNoPersonWrote, Code: apicode.AcceptNotWrittenByPerson},
			{Condition: apicode.AcceptOfAgentWrittenMessage, Code: apicode.AcceptWrittenByAgent},
			{Condition: apicode.AcceptOfOtherMode, Code: apicode.AcceptNotAsideOrSteer},
			{Condition: apicode.AcceptOfOlderAttempt, Code: apicode.AcceptSuperseded},
			{Condition: apicode.AcceptAfterAccept, Code: apicode.AcceptAlreadyAccepted},
			{Condition: apicode.AcceptOfAttemptNoPersonAsked, Code: apicode.AcceptNotRequestedByPerson},
			{Condition: apicode.AcceptOfAttemptAnotherAsked, Code: apicode.AcceptNotRequestedByAuthor},
			{Condition: apicode.AcceptOfFailedAttempt, Code: apicode.AcceptFailed},
			{Condition: apicode.AcceptOfStaleAttempt, Code: apicode.AcceptStale},
			{Condition: apicode.AcceptOfWithdrawnAttempt, Code: apicode.AcceptWithdrawn},
			{Condition: apicode.DefinitionAnsweredLate, Code: apicode.DefinitionAnswerLate},
		},
	},
})
