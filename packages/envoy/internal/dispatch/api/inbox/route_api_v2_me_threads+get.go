package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var myThreadsPositionRefusal = apicode.Refusal{Condition: apicode.MyThreadsPositionOutsideDismissed, Code: apicode.InvalidQuery}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/threads", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/me/replies"),
		Description: "The caller's Inbox threads (the person scope), of the kinds kind=<kind>,<kind> names: reply (the " +
			"default) lists the threads they take part in by writing or being mentioned, in projects they can read. It includes " +
			"threads somebody else wrote in and, under state=dismissed, threads they dismissed even if nobody else wrote in them. " +
			"It leaves out an open ask that GET /api/v2/asks?waiting_on=me lists, except that state=dismissed keeps its " +
			"muted thread so the caller can restore it. agent lists their direct messages to an agent session holding a reply, in conversations they can read, including those taken as a turn " +
			"except / or ! commands taken as a turn; reply,agent lists " +
			"both in one order. state is unread (the default), the rows somebody else has written in since they read them, " +
			"newest reply first; inbox, the rows in their Inbox, read or not, dismissed ones aside, newest reply first; or " +
			"dismissed, what they have dismissed out of it, newest dismissal first. Position, of state=dismissed alone: " +
			"dismissed_at,thread_id, each bound <RFC3339 time>,<thread id>, the position of a row a page answered: " +
			"after keeps the rows dismissed after that row, oldest dismissal first, and before the rows dismissed before " +
			"it, newest first where no after is given (an after or a before that is no time and thread id, and an after " +
			"above the newest dismissal that this list shows the caller under any filter, are 400 POSITION_INVALID " +
			"naming the parameter and dismissed_at,thread_id). " +
			"issue=<key> or artifact=<document id> narrows to one owner, and an agent row, which has neither, is then in " +
			"no answer; both, and an after or a before under a state other than dismissed, are 400 INVALID_QUERY. " +
			"label=, repeatable, keeps the threads whose issue carries every label named, whatever its case, so an agent " +
			"row or a thread of a document of no issue is then in no answer; an empty or too long label, or too many, is " +
			"400 LABELS_INPUT. Each row carries labels, the labels its issue carries now, and an empty list on a row " +
			"with no issue. " +
			"limit 1 to 200 (default 50) and offset; total the exact " +
			"count the filters keep, and null under state=dismissed, which is read a page at a time from a " +
			"position, as the global event log is, rather than counted; as_of the database time of the one read-only " +
			"repeatable-read snapshot " +
			"the rows were read in, which is what a mark-all passes back as its read mark. Each row names the thread, its " +
			"owner, its issue's own priority (priority, left out where it sets none), the priority that issue resolves " +
			"to (resolved_priority: its own, else that of the nearest issue above it that has one) and the key of the " +
			"issue that comes from (priority_from, null where it is the issue's own or one of a project that the " +
			"caller does not read), those two always present and null on a row with no issue, its project, the " +
			"thread's subject, its root's deep link (an agent row's is the " +
			"session's live view), root_author, the actor who wrote the thread's root in the shape of the reply's author " +
			"(the ask's asker, the root comment's author or the root message's author, as stored, so a root the Legion " +
			"daemon wrote reads as its session legion-daemon:<PROJECT>; an agent row carries none), the newest reply's " +
			"author, first line and time, the caller's read mark, whether it is " +
			"unread and how many writes in it they have not read, the root's document anchor when it has one, its dismissal " +
			"mark when it has been dismissed, muted, true where the caller muted the thread or the conversation, and, on an agent row, the session " +
			"and the ids of its unread replies. " +
			"An ask's thread row carries ask_type: decision for a document ask block, approval for an approval " +
			"request, otherwise question. A thread with a check-in that is not removed carries it as check_in.",
		Handler:  (&Server{Server: s}).listMyThreadsV2,
		Resource: "threads", Kind: routing.KindLog, Position: dismissedPosition,
		Query: myThreadsV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: myThreadsV2{},
			NoETag: "Its as_of is the read's now(), the time of the snapshot it reads in (readMyReplies, which " +
				"listMyThreadsV2 calls).",
		},
		Refusals: core.ListRefusals(core.PositionRefusal, myThreadsPositionRefusal, core.LabelsInvalidRefusal),
	}
})
