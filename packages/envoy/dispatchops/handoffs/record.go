package handoffs

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RequestLimit is the size of the largest request that holds a handoff: each byte of its text can be sent
// as an escape of six.
const RequestLimit = 6*contracts.DispatchHandoffBodyMax + 4<<10

// BodyLimit is RequestLimit with its refusal.
var BodyLimit = routing.BodyLimit{
	Bytes: RequestLimit,
	Code:  apicode.CapExceededTooLarge,
	Message: fmt.Sprintf("request body exceeds %d bytes: a handoff body is at most %d bytes",
		RequestLimit, contracts.DispatchHandoffBodyMax),
}

// Record writes the next version of a phase's handoff.
var Record = routing.Declare(Operations, routing.Operation[RecordInput, RecordOutput]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/handoffs",
		DefaultStatus: http.StatusCreated,
		Description: "Record a session's handoff for one phase of an open issue, as the phase's next version, from 1. The event " +
			"handoff.recorded names it and never carries its text, only the text's waits_for where that is a list of texts that is not empty.",
	},
	Policy: routing.Policy{
		Versions:  routing.OnlyV2,
		Caller:    routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.HandoffForbidden},
		Sight:     routing.SightOwner,
		Owner:     routing.OwnerKeys{In: routing.PartBody, Keys: []routing.OwnerKey{{Name: "issue", Of: routing.ProjectPathIssue}}},
		Scope:     routing.ScopeOwner,
		Resource:  "handoffs",
		Kind:      routing.KindCollection,
		Key:       "{id}",
		BodyLimit: BodyLimit,
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.HandoffFromCookie, Code: apicode.HandoffForbidden},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceededTooLarge},
		},
	},
})

// RecordInput is what a session sends to record a handoff.
type RecordInput struct {
	routing.Chain
	Body NewHandoff
}

// RecordOutput is the answer to it, without the text.
type RecordOutput struct{ Body model.HandoffSummary }

// NewHandoff is one handoff as a session writes it.
type NewHandoff struct {
	Issue       string       `json:"issue" required:"true" doc:"The open issue that the handoff is for."`
	Phase       string       `json:"phase" required:"true" doc:"The phase that ends, a lowercase slug."`
	Body        string       `json:"body" required:"true" doc:"One JSON object as text. It is stored as sent, with each line end of its whitespace as a line feed."`
	Actor       *model.Actor `json:"actor" doc:"The session that writes, for a caller whose credential proves none."`
	StepSession *string      `json:"step_session" doc:"The session of the step that the handoff reports. Only the Legion daemon of the issue's project names one."`
}
