package inbox

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/inbox", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Read:  core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: meInboxAtACut},
		Description: "The caller's whole Inbox (the person scope) in one read: each open ask that waits on them, with " +
			"its thread, as GET /api/v1/inbox answers it (kind ask); each thread they take part in and each " +
			"conversation of theirs with an agent, as GET /api/v2/me/threads answers it (kind thread); each plan of " +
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
			"anyone. type keeps the entries of the types it names (question, decision, approval, thread, plan), and " +
			"issue=<key> or artifact=<document id> one owner's entries, an agent conversation and a plan then in no " +
			"answer; both " +
			"are 400 INVALID_QUERY. The answer is a report, not a list: it holds every entry the query keeps, with no " +
			"limit and no offset. shape is list (the default) or counts, which answers the counts alone, read by " +
			"statements that build no entry. Each entry names its kind, its type (an ask's thread keeps the ask's " +
			"type, every other thread is thread), at (the time it is ordered by), and priority_rank, the highest-ranked " +
			"live priority its issue advances, own or inherited, which an entry of no priority leaves out. Entries " +
			"are newest first by at, ids breaking ties; total counts the entries the query keeps. Dispatch-As-Of " +
			"gives the time of the answer. as_of reads " +
			"the Inbox at a past time (400 INVALID_AS_OF for one it cannot read, a repeat, or a time later than now). " +
			meInboxAtACut,
		Handler:  (&Server{Server: s}).listMyInboxV2,
		Resource: "inbox", Kind: core.KindReportForAPI,
		Query: meInboxQuery{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: MeInbox{},
		},
		AbsentFields: slices.Concat([]asof.AbsentField{
			{Pointer: "/items/*/ask/snoozed_until", Reason: asof.ReasonNoEvent},
			{Pointer: "/items/*/priority_rank", Reason: asof.ReasonPriorityRank},
			{Pointer: "/items/*/thread", Reason: asof.ReasonThreadMarks},
			{Pointer: "/items/*/plan", Reason: asof.ReasonCommandBarRuns},
			{Pointer: "/total", Reason: asof.ReasonThreadMarks},
			{Pointer: "/counts/asks_waiting", Reason: asof.ReasonNoEvent},
			{Pointer: "/counts/threads_unread", Reason: asof.ReasonThreadMarks},
			{Pointer: "/counts/plans_waiting", Reason: asof.ReasonCommandBarRuns},
			{Pointer: "/counts/needs_you", Reason: asof.ReasonThreadMarks},
			{Pointer: "/counts/by_type", Reason: asof.ReasonThreadMarks},
		}, asof.AskFields("/items/*/ask"), asof.RouteReachFields("/items/*/ask/thread"), asof.CommentFields("/items/*/ask/thread/replies/*"),
			asof.DocumentFields("/items/*/ask/approval_gate/*")),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AssigneeNotSignedInRefusal,
			{Condition: apicode.QueryOwnersConflict, Code: apicode.InvalidQuery},
			{Condition: apicode.AsOfUnreadable, Code: apicode.InvalidAsOf},
		},
		RefusalForm: core.RefusalProblem,
	}
})

const meInboxAtACut = "At a cut the read answers the ask entries open at the cut, by the rule GET /api/v1/inbox " +
	"applies at a cut. It answers no thread entry, no plan entry, no total and no count: user_threads, the agent " +
	"marks, the command-bar runs and the snoozes keep no history, and Dispatch-As-Of-Absent names each member it " +
	"leaves out."
