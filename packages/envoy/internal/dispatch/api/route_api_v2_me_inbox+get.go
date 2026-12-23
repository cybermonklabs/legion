package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/inbox", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: meInboxAtACut},
		Description: "The caller's whole Inbox (the person scope) in one read: each open ask that waits on them, with " +
			"its thread, as GET /api/v1/inbox answers it (kind ask); each thread they take part in and each " +
			"conversation of theirs with an agent, as GET /api/v2/me/threads answers it (kind thread); and the counts " +
			"of the Inbox number, which are the caller's whole Inbox whatever the query narrows: asks_waiting (the asks " +
			"waiting on them whose turn it is and that they have not snoozed past now), threads_unread (agent " +
			"conversations included), needs_you (their sum) and by_type. state is inbox (the default), every thread in " +
			"the Inbox, or unread; it narrows the thread entries and keeps every ask entry. waiting_on decides whose " +
			"asks: me (the default), one person's email (400 ASSIGNEE_NOT_ALLOWED where nobody signed in with it), or " +
			"anyone. type keeps the entries of the types it names (question, decision, approval, thread), and " +
			"issue=<key> or artifact=<document id> one owner's entries, an agent conversation then in no answer; both " +
			"are 400 INVALID_QUERY. The answer is a report, not a list: it holds every entry the query keeps, with no " +
			"limit and no offset. shape is list (the default) or counts, which answers the counts alone, read by " +
			"statements that build no entry. Each entry names its kind, its type (an ask's thread keeps the ask's " +
			"type, every other thread is thread), at (the time it is ordered by), and priority_rank, the highest-ranked " +
			"live priority its issue advances, own or inherited, which an entry of no priority leaves out. Entries " +
			"are newest first by at, ids breaking ties; total counts the entries the query keeps. Dispatch-As-Of " +
			"gives the time of the answer. as_of reads " +
			"the Inbox at a past time (400 INVALID_AS_OF for one it cannot read, a repeat, or a time later than now). " +
			meInboxAtACut,
		Handler:  s.listMyInboxV2,
		Resource: "inbox", Kind: kindReport,
		Query: meInboxQuery{},
		Shape: routeShape{
			Status: http.StatusOK, Response: meInbox{},
		},
		OAuthScopes: routeScopeSet{model.ScopePerson},
		// The one Inbox read answers each ask entry as GET /api/v1/inbox answers it, under
		// /items/<n>/ask, and no thread entry at a cut: user_threads and the agent marks keep no history
		// (inbox.AbsentAtACut).
		AbsentFields: slices.Concat([]asof.AbsentField{
			{Pointer: "/items/*/ask/snoozed_until", Reason: asof.ReasonNoEvent},
			{Pointer: "/items/*/priority_rank", Reason: asof.ReasonPriorityRank},
			{Pointer: "/items/*/thread", Reason: asof.ReasonThreadMarks},
			{Pointer: "/total", Reason: asof.ReasonThreadMarks},
			// The ask counts count only asks the reader has not snoozed past now, and snoozes keep no
			// history; the thread counts rest on the thread marks.
			{Pointer: "/counts/asks_waiting", Reason: asof.ReasonNoEvent},
			{Pointer: "/counts/threads_unread", Reason: asof.ReasonThreadMarks},
			{Pointer: "/counts/needs_you", Reason: asof.ReasonThreadMarks},
			{Pointer: "/counts/by_type", Reason: asof.ReasonThreadMarks},
		}, asof.AskFields("/items/*/ask"), asof.RouteReachFields("/items/*/ask/thread"), asof.CommentFields("/items/*/ask/thread/replies/*"),
			asof.DocumentFields("/items/*/ask/approval_gate/*")),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, assigneeNotSignedInRefusal,
			{Condition: apicode.QueryOwnersConflict, Code: apicode.InvalidQuery},
			{Condition: apicode.AsOfUnreadable, Code: apicode.InvalidAsOf},
		},
	}
})

// meInboxAtACut is what GET /api/v2/me/inbox answers at a cut, the read class's AtACut, which its
// description repeats (TestEveryAnswersRouteDeclaresAsOfInTheOpenAPIDocument).
const meInboxAtACut = "At a cut the read answers the ask entries open at the cut, by the rule GET /api/v1/inbox " +
	"applies at a cut. It answers no thread entry, no total and no count: user_threads, the agent marks and the " +
	"snoozes keep no history, and Dispatch-As-Of-Absent names each member it leaves out."
