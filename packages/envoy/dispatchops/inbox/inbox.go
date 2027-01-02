// Package inbox declares the read of a person's whole Inbox: the asks that wait on them, the threads
// that they take part in, and the counts of the Inbox number.
package inbox

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("inbox", routing.Policy{})

var Read = routing.Declare(Operations, routing.Operation[ReadInput, ReadOutput]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/me/inbox",
		Description: "The caller's whole Inbox (the person scope) in one read: each open ask that waits on them, with " +
			"its thread, as GET /api/v1/inbox answers it (kind ask); each thread they take part in and each " +
			"conversation of theirs with an agent, in the form of GET /api/v2/me/threads (kind thread); and the counts " +
			"of the Inbox number, which are the caller's whole Inbox whatever the query narrows: asks_waiting (the asks " +
			"waiting on them whose turn it is and that they have not snoozed past now), threads_unread (agent " +
			"conversations included), needs_you (their sum) and by_type. state is inbox (the default), every thread in " +
			"the Inbox, or unread; it narrows the thread entries and keeps every ask entry. waiting_on decides whose " +
			"asks: me (the default), one person's email (400 ASSIGNEE_NOT_ALLOWED where nobody signed in with it), or " +
			"anyone. An entry of a project that the caller does not read, and a conversation with an agent of one, is " +
			"left out, of the counts too. type keeps the entries of the types it names (question, decision, approval, thread), and " +
			"issue=<key> or artifact=<document id> one owner's entries, an agent conversation then in no answer; both " +
			"are 400 INVALID_QUERY. check_ins=true is the Check-ins filter, which answers threads alone, each with a " +
			"check-in that is not removed: the caller's rows of those threads, dismissed rows and rows with no reply " +
			"included; state=unread keeps the unread rows. Every thread row with a check-in that " +
			"is not removed carries check_in, with or without the filter: its id, state, " +
			"next_due_at and mark, judged by Dispatch's check-in clock as GET /api/v2/issues/{key}?include=check_in judges it. " +
			"The answer is a report, not a list: it holds every entry the query keeps, with no " +
			"limit and no offset. shape is list (the default) or counts, which answers the counts alone, read by " +
			"statements that build no entry. Each entry names its kind, its type (an ask's thread keeps the ask's " +
			"type, every other thread is thread), at (the time it is ordered by), and priority_rank, the highest-ranked " +
			"live priority its issue advances, its own or one inherited through issues that the caller reads, which an " +
			"entry of no priority leaves out, and labels, the labels its issue carries now (at a cut, as it carried them " +
			"then), which is empty for an entry with no issue, such as a conversation with an agent or an ask on a " +
			"project document. Entries are newest first by at, ids breaking ties; total counts the " +
			"entries the query keeps. Dispatch-As-Of gives the time of the answer.",
	},
	Policy: routing.Policy{
		Caller:       routing.Caller{Kind: routing.CallerPerson},
		Versions:     routing.OnlyV2,
		Sight:        routing.SightOpenOnly,
		Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: atACut},
		Resource:     "inbox",
		Kind:         routing.KindReport,
		AbsentFields: absentAtACut(),
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.AssigneeNotSignedIn, Code: apicode.AssigneeNotAllowed},
			{Condition: apicode.QueryOwnersConflict, Code: apicode.InvalidQuery},
		},
	},
})

const atACut = "At a cut the read answers the ask entries open at the cut, by the rule GET /api/v1/inbox " +
	"applies at a cut. It answers no thread entry, no total and no count: user_threads, the agent marks and the " +
	"snoozes keep no history, and Dispatch-As-Of-Absent names each member it leaves out."

func absentAtACut() []absent.Field {
	const (
		requiredByInboxRow = "packages/envoy-client reads each ask of the Inbox as an InboxRow of packages/contracts, whose type requires this member."
		readByTheWebApp    = "The web app reads this count of the present Inbox as a number, and asks for no past time."
	)
	return slices.Concat([]absent.Field{
		{Pointer: "/items/*/ask/snoozed_until", Reason: absent.ReasonNoEvent, StillRequired: requiredByInboxRow},
		{Pointer: "/items/*/priority_rank", Reason: absent.ReasonPriorityRank},
		{Pointer: "/items/*/thread", Reason: absent.ReasonThreadMarks},
		{Pointer: "/total", Reason: absent.ReasonThreadMarks},
		{Pointer: "/counts/asks_waiting", Reason: absent.ReasonNoEvent},
		{Pointer: "/counts/threads_unread", Reason: absent.ReasonThreadMarks, StillRequired: readByTheWebApp},
		{Pointer: "/counts/needs_you", Reason: absent.ReasonThreadMarks, StillRequired: readByTheWebApp},
		{Pointer: "/counts/by_type", Reason: absent.ReasonThreadMarks},
	}, absent.StillRequiring(requiredByInboxRow, absent.AskFields("/items/*/ask"),
		"/items/*/ask/approval/documents", "/items/*/ask/anchor/block_id", "/items/*/ask/question",
		"/items/*/ask/options", "/items/*/ask/multiple", "/items/*/ask/urgency",
	), absent.StillRequiring(requiredByInboxRow, absent.RouteReachFields("/items/*/ask/thread"),
		"/items/*/ask/thread/route_status", "/items/*/ask/thread/route_holder", "/items/*/ask/thread/route_status_reason",
	), absent.StillRequiring(requiredByInboxRow, absent.CommentFields("/items/*/ask/thread/replies/*"),
		"/items/*/ask/thread/replies/*/body", "/items/*/ask/thread/replies/*/reply_block/text",
		"/items/*/ask/thread/replies/*/reply_block/removed", "/items/*/ask/thread/replies/*/anchor/orphaned",
		"/items/*/ask/thread/replies/*/anchor/block_id", "/items/*/ask/thread/replies/*/deliveries/*/state",
		"/items/*/ask/thread/replies/*/deliveries/*/reply_id", "/items/*/ask/thread/replies/*/deliveries/*/envelope_id",
		"/items/*/ask/thread/replies/*/deliveries/*/resolve_error", "/items/*/ask/thread/replies/*/deliveries/*/created_at",
		"/items/*/ask/thread/replies/*/deliveries/*/delivery", "/items/*/ask/thread/replies/*/deliveries/*/session_id",
	), absent.DocumentFields("/items/*/ask/approval_gate/*"))
}

// ShapeCounts is the shape that answers the counts alone.
const ShapeCounts = "counts"

type ReadInput struct {
	routing.Chain
	routing.PastTime
	Shape     string   `query:"shape" enum:"list,counts" default:"list"`
	State     string   `query:"state" enum:"inbox,unread" default:"inbox"`
	WaitingOn string   `query:"waiting_on"`
	Type      []string `query:"type,explode" enum:"question,decision,approval,thread"`
	Issue     string   `query:"issue"`
	Artifact  string   `query:"artifact"`
	CheckIns  bool     `query:"check_ins"`
	Trees     string   `header:"Dispatch-Trees" doc:"1 gives beside each text the document that a reader is shown."`
}

// ReadOutput is the Inbox, or a 304 where the request names the answer's ETag. Body is the encoded
// answer where it has an ETag, which is a hash of those bytes, and an empty []byte at a 304: Huma gives
// a Content-Type to every other body, nil too, and a 304 has none.
type ReadOutput struct {
	routing.JSONOf[MeInbox]
	Status      int
	ContentType string `header:"Content-Type" hidden:"true"`
	ETag        string `header:"ETag"`
	AsOf        string `header:"Dispatch-As-Of"`
	Body        any
}

type MeInbox struct {
	Items  []MeInboxEntry `json:"items"`
	Counts MeInboxCounts  `json:"counts"`
	Total  *int           `json:"total,omitempty"`
}

type MeInboxEntry struct {
	Kind         string                   `json:"kind" enum:"ask,thread"`
	Type         string                   `json:"type" enum:"question,decision,approval,thread"`
	At           string                   `json:"at"`
	Ask          *MeInboxAsk              `json:"ask,omitempty"`
	Thread       *displaymodel.MyReplyRow `json:"thread,omitempty"`
	PriorityRank *MeInboxPriorityRank     `json:"priority_rank,omitempty"`
	Labels       []string                 `json:"labels" nullable:"false"`
}

type MeInboxAsk struct {
	InboxAsk      `dispatch:"private"`
	OpenedEventID int64 `json:"opened_event_id"`
}

type MeInboxPriorityRank struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Rank string `json:"rank"`
}

type MeInboxCounts struct {
	AsksWaiting   int            `json:"asks_waiting"`
	ThreadsUnread int            `json:"threads_unread"`
	NeedsYou      int            `json:"needs_you"`
	ByType        map[string]int `json:"by_type"`
}

// InboxAsk is an open ask as the Inbox lists it. GET /api/v1/inbox answers it too.
type InboxAsk struct {
	displaymodel.ShapedAsk
	Issue            *displaymodel.InboxIssue        `json:"issue,omitempty"`
	Document         *displaymodel.InboxDocument     `json:"document,omitempty"`
	Priority         *int                            `json:"priority"`
	ResolvedPriority *int                            `json:"resolved_priority"`
	PriorityFrom     *string                         `json:"priority_from"`
	LastReply        *model.AskLastReply             `json:"last_reply"`
	ApprovalGate     []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	SnoozedUntil     *string                         `json:"snoozed_until"`
	Thread           displaymodel.AskThread          `json:"thread"`
}
