package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/comment-threads", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: core.ThreadLogText(
			"List an issue's comment threads by their last activity. A comment thread is a comment with no reply_to and no ask_id, and "+
				"each comment whose reply_to names it; a comment with an ask_id is an entry of its ask's thread on GET "+
				"/api/v2/issues/{key}/ask-threads, and of no comment thread. Each item is the thread's first comment, its own fields at "+
				"top level, with replies, oldest first, and last_activity_at.",
			"artifact=<document id> keeps each thread whose first comment is anchored in that document, with all its replies, one that "+
				"names another reply included. person=in keeps each thread with an entry a person wrote or that names a person, and each "+
				"thread on text, whoever wrote it: its first comment has an anchor, or one of its comments is a reply that stores a "+
				"quote. It also keeps each thread whose first comment was a message (moved is true) that a session wrote to nobody, "+
				"whatever mention an edit added, or is one that an agent wrote for the issue's people (note is true). person=none keeps "+
				"each other thread. Neither value holds a thread whose first comment has no anchor and was written by the Legion daemon "+
				"of the issue's project, the session legion-daemon:<PROJECT> (legion-daemon:ACME on an ACME issue), whoever wrote its "+
				"other comments, so each other thread is on the pages of exactly one of the two. The answer carries an "+
				"ETag, which moves for every write that a page can show, a delivery attempt that appends no event included, and for every "+
				"parameter; If-None-Match answers 304.",
			threadLogLimitText),
		Handler:  (&Server{Server: s}).listIssueCommentThreadsV2,
		Resource: "comment-threads", Kind: routing.KindLog, Position: core.ThreadPosition,
		Query:    commentThreadsV2Query{},
		List:     core.ThreadList,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[commentThreadLogItemV2]{}},
		Refusals: documentkit.ThreadLogRefusals(),
	}
})
