package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type myRepliesWithApprovalQuery struct {
	Kind              string `query:"kind"`
	State             string `query:"state" enum:"unread,inbox,dismissed"`
	Limit             int    `query:"limit"`
	Offset            int    `query:"offset"`
	Cursor            string `query:"cursor"`
	Issue             string `query:"issue"`
	Artifact          string `query:"artifact"`
	ApprovalDocuments bool   `query:"approval_documents" description:"When true, include approval document identities with addresses the caller can read."`
}

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/me/replies",
	Caller:  core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:   core.SightUntilPrivateForAPI,
	Description: "The caller's Inbox threads, of the kinds ?kind= names: reply (the default) lists the threads they take part in by writing or being mentioned, in projects they can read. It leaves out an open ask already listed as waiting on them. " +
		"agent lists their direct messages to an agent session holding a reply, including those taken as a turn except / or ! commands taken as a turn; reply,agent lists both in one order. " +
		"?state= is unread (the default), which lists the rows somebody else has written in since they read them, newest reply first; inbox, every row in their Inbox, read or not, dismissed ones aside, newest reply first; or dismissed, what they have dismissed out of it, newest dismissal first, 200 rows at a time from ?cursor= (the next_cursor of the page before it; limit and offset are 400 INVALID_QUERY there, and cursor is 400 INVALID_QUERY under any other state). " +
		"Each row names the thread, its owner, its issue's own priority (priority, left out where it sets none), the priority that issue resolves to (resolved_priority: its own, else that of the nearest issue above it that has one) and the key of the issue that comes from (priority_from, null where it is the issue's own), those two always present and null on a row with no issue, its project, the thread's subject, its root's deep link (an agent row's is the session's live view), root_author, the actor who wrote the thread's root in the shape of the reply's author (the ask's asker, the root comment's author or the root message's author, as stored, so a root the Legion daemon wrote reads as its session legion-daemon:<PROJECT>; an agent row carries none), the newest write's author, first line and time, the caller's read mark, whether it is unread and how many writes in it they have not read, the root's document anchor when it has one, its dismissal mark when it has been dismissed, and, on an agent row, the session and the ids of its unread replies. " +
		"?issue= or ?artifact= narrows to one owner (both is 400 INVALID_QUERY), and an agent row, which has neither, is then in no answer. An absent limit answers every row, as the Inbox reads them; a named limit is 1-200 (limit=0 is 400 INVALID_QUERY) from ?offset=. {rows, total (both kinds, and under state=dismissed the page the read answers rather than the whole pile, which nothing counts), limit (0 when none was named), offset, as_of, next_cursor (a dismissed page that filled)}: as_of is the database time of the one read-only repeatable-read snapshot every row was read in, which is what a mark-all passes back as its read mark." +
		" unread is the default. The dashboard uses it for the Inbox count. It lists threads with unread " +
		"writes from another person or session, newest first. The inbox state also lists threads the caller read. With state=inbox or " +
		"state=dismissed, an issue thread also carries approval_gate in the same shape as an Inbox ask: " +
		"configured steps in order, or one primary-document line when no steps apply, with step when " +
		"configured, artifact_id and approval, the latter two null for a missing document. state=unread, " +
		"Agent rows and project-document rows do not carry the gate. An ask's thread row carries ask_type: " +
		"decision for a document ask block, approval for an approval request, otherwise question. The " +
		"Inbox Type filter draws the thread by that type. approval_documents=true includes approval " +
		"document identities with addresses the caller can read.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).listMyReplies(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/me/threads"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: displaymodel.MyRepliesResponse{}, Params: myRepliesWithApprovalQuery{}},
})
