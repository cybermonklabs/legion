package inbox

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/inbox", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: meInboxAtACut},
		Description: "The caller's whole Inbox (the person scope) in one read: each open ask that waits on them, with " +
			"its thread, as GET /api/v1/inbox answers it (kind ask); each thread they take part in and each " +
			"conversation of theirs with an agent, in the form of GET /api/v2/me/threads (kind thread); each plan of " +
			"their command-bar runs that waits for their approval (kind plan, type plan): its run, conversation, title " +
			"(the first line of their words), words, the page they asked on (context), the plan's number and version, " +
			"its number of changes, how many of them wait and how many issues they name, which they approve or reject " +
			"with PUT /api/v2/going-runs/{run}/plan-review and read with GET /api/v2/going-runs/{run}/plan; and the " +
			"counts of the Inbox number, which are the caller's whole Inbox whatever the query narrows: asks_waiting " +
			"(the asks waiting on them whose turn it is and that they have not snoozed past now), threads_unread " +
			"(agent conversations included), plans_waiting, needs_you (their sum) and by_type. state is inbox (the " +
			"default), every thread in the Inbox, or unread; it narrows the thread entries and keeps every ask and " +
			"plan entry. waiting_on decides whose " +
			"asks: me (the default), one person's email (400 ASSIGNEE_NOT_ALLOWED where nobody signed in with it), or " +
			"anyone. An entry of a project that the caller does not read, and a conversation with an agent of one, is " +
			"left out, of the counts too. type keeps the entries of the types it names (question, decision, approval, " +
			"thread, plan), and issue=<key> or artifact=<document id> one owner's entries, an agent conversation and a " +
			"plan then in no answer; both " +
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
		Handler:  (&Server{Server: s}).listMyInboxV2,
		Resource: "inbox", Kind: routing.KindReport,
		Query: meInboxQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: MeInbox{},
		},
		AbsentFields: slices.Concat([]asof.AbsentField{
			{Pointer: "/items/*/ask/snoozed_until", Reason: asof.ReasonNoEvent, StillRequired: requiredByInboxRow},
			{Pointer: "/items/*/priority_rank", Reason: asof.ReasonPriorityRank},
			{Pointer: "/items/*/thread", Reason: asof.ReasonThreadMarks},
			{Pointer: "/items/*/plan", Reason: asof.ReasonCommandBarRuns},
			{Pointer: "/total", Reason: asof.ReasonThreadMarks},
			{Pointer: "/counts/asks_waiting", Reason: asof.ReasonNoEvent},
			{Pointer: "/counts/threads_unread", Reason: asof.ReasonThreadMarks, StillRequired: readByTheWebApp},
			{Pointer: "/counts/plans_waiting", Reason: asof.ReasonCommandBarRuns},
			{Pointer: "/counts/needs_you", Reason: asof.ReasonThreadMarks, StillRequired: readByTheWebApp},
			{Pointer: "/counts/by_type", Reason: asof.ReasonThreadMarks},
		}, asof.StillRequiring(requiredByInboxRow, asof.AskFields("/items/*/ask"),
			"/items/*/ask/approval/documents", "/items/*/ask/anchor/block_id", "/items/*/ask/question",
			"/items/*/ask/options", "/items/*/ask/multiple", "/items/*/ask/urgency",
		), asof.StillRequiring(requiredByInboxRow, asof.RouteReachFields("/items/*/ask/thread"),
			"/items/*/ask/thread/route_status", "/items/*/ask/thread/route_holder", "/items/*/ask/thread/route_status_reason",
		), asof.StillRequiring(requiredByInboxRow, asof.CommentFields("/items/*/ask/thread/replies/*"),
			"/items/*/ask/thread/replies/*/body", "/items/*/ask/thread/replies/*/reply_block/text",
			"/items/*/ask/thread/replies/*/reply_block/removed", "/items/*/ask/thread/replies/*/anchor/orphaned",
			"/items/*/ask/thread/replies/*/anchor/block_id", "/items/*/ask/thread/replies/*/deliveries/*/state",
			"/items/*/ask/thread/replies/*/deliveries/*/reply_id", "/items/*/ask/thread/replies/*/deliveries/*/envelope_id",
			"/items/*/ask/thread/replies/*/deliveries/*/resolve_error", "/items/*/ask/thread/replies/*/deliveries/*/created_at",
			"/items/*/ask/thread/replies/*/deliveries/*/delivery", "/items/*/ask/thread/replies/*/deliveries/*/session_id",
		), asof.DocumentFields("/items/*/ask/approval_gate/*")),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AssigneeNotSignedInRefusal,
			{Condition: apicode.QueryOwnersConflict, Code: apicode.InvalidQuery},
		},
	}
})

const meInboxAtACut = "At a cut the read answers the ask entries open at the cut, by the rule GET /api/v1/inbox " +
	"applies at a cut. It answers no thread entry, no plan entry, no total and no count: user_threads, the agent " +
	"marks, the command-bar runs and the snoozes keep no history, and Dispatch-As-Of-Absent names each member it " +
	"leaves out."

const requiredByInboxRow = "packages/envoy-client reads each ask of the Inbox as an InboxRow of packages/contracts, whose type requires this member."

const readByTheWebApp = "The web app reads this count of the present Inbox as a number, and asks for no past time."
