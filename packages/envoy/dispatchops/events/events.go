// Package events declares the read of Dispatch's event log, which holds one event for each write:
// the whole log, or the events of one issue or of one document.
package events

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("events", routing.Policy{})

// MaxPage is the most events that a page of the whole log holds, and MaxOwnerPage the most of a page of
// one issue or one document. Each is also the limit of a request that gives none.
const (
	MaxPage      = 1000
	MaxOwnerPage = 200
)

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/events",
		Description: "The events of the whole log, or with issue or artifact those of one issue or one document. " +
			"An event's position is its id. A reader that waits for later events sends the id of its last one as after.\n\n" +
			"The whole log is for full members: a limited member gets 403 RESTRICTED_MEMBER. A page of it stops before the oldest event " +
			"whose write is still open, so that a reader by after misses none. With ids it does not stop, and leaves such an event out as it does an " +
			"unknown id. It leaves out each event of a project that the caller does not see, each event that names an issue of such a project " +
			"as its second issue, and each mark on an agent that they do not see, unless the caller made it. It leaves out each event of a direct conversation with the session of another person where the " +
			"caller's credential names a person and lacks the person scope, unless their own session took part. It leaves out controller.feed events for every caller. An event that it keeps names no issue, " +
			"document or check result of a project that the caller does not see.\n\n" +
			"An issue's events hold a row of type event.withheld, with an empty payload, in the place of each event of a child issue in a project that " +
			"the caller does not see, and of each that tells what became of a delivery to a role of such a project, unless it reached the caller. The limit counts it, and " +
			"types and exclude_types take it under that type. A document of an issue has its events in the issue's: with artifact it is 400 ARTIFACT_LINKED.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyV2,
		Resource: "events",
		Kind:     routing.KindLog,
		Position: routing.PositionField{Field: "id", Type: routing.PositionInteger},
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightFiltered,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers,
			AtACut: "At a cut the list holds only the events written at or before the cut. An after above the newest of them gives an empty page, however far above it is, since a refusal would say how far the log reaches now."},
		AbsentFields: asof.EventLogFields("/items/*"),
		List:         routing.ListBounds{Default: MaxPage, Max: MaxPage},
		Refusals: []apicode.Refusal{
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
			{Condition: apicode.PositionMalformed, Code: apicode.PositionInvalid},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.WholeEventLogRestricted, Code: apicode.RestrictedMember},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
			{Condition: apicode.DocumentOfIssue, Code: apicode.ArtifactLinked},
			{Condition: apicode.DocumentOfConversation, Code: apicode.ArtifactAgentOwned},
		},
	},
})

// ListInput takes each position as text, since one that is no number is POSITION_INVALID and no fault of
// the query.
type ListInput struct {
	routing.Chain
	routing.PastTime
	Issue        routing.Optional[string] `query:"issue" allowEmptyValue:"false" doc:"Keeps the events of the issue with this key. Not with artifact."`
	Artifact     routing.Optional[string] `query:"artifact" allowEmptyValue:"false" doc:"Keeps the events of the document with this id, or whose id begins so."`
	After        routing.Optional[string] `query:"after" doc:"Keeps the events above this id. Without issue and artifact, one above the newest event is POSITION_INVALID, and with as_of an empty page."`
	AfterSeq     routing.Optional[string] `query:"after_seq" allowEmptyValue:"false" doc:"Keeps the events above this seq, an event's place among the events of its issue or document. At most 2147483647, the largest that the store holds. Only with issue or artifact, and not with after."`
	Before       routing.Optional[string] `query:"before" doc:"Keeps the events below this id. With after or after_seq it makes a window."`
	IDs          []int64                  `query:"ids" doc:"Keeps the events with these ids, at most 50."`
	Types        []string                 `query:"types" allowEmptyValue:"false" doc:"Keeps the events of these types, at most 50. Only with issue or artifact."`
	ExcludeTypes []string                 `query:"exclude_types" allowEmptyValue:"true" doc:"Leaves out the events of these types, at most 50. Empty leaves out none. Only with issue or artifact."`
	Sort         string                   `query:"sort" enum:"id,-id" default:"id" doc:"id is oldest first. Without sort, before alone reads down from it, newest first."`
	Limit        int                      `query:"limit" minimum:"1" maximum:"1000" default:"1000" doc:"The most events of the page. With issue or artifact at most 200, which is then also the default."`
	Offset       int                      `query:"offset" minimum:"0" default:"0" doc:"How many events to pass over first. Only without issue and artifact."`
}

// ListAnswer holds an EventList, or the bytes of one that the server kept.
type ListAnswer = routing.RawOrJSON[EventList]

type EventList struct {
	Items  []model.ScopedEvent `json:"items"`
	Total  *int                `json:"total" doc:"Always null: to count the log costs far more than a page of it."`
	Limit  int                 `json:"limit"`
	Offset int                 `json:"offset"`
	Next   *string             `json:"next" doc:"The address of the next page, to be sent as it stands, or null on the last page."`
}
