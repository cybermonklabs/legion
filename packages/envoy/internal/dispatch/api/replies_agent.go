package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The Agent rows of GET /api/v1/me/replies and GET /api/v2/me/threads: the statements each state
// reads them through, the statement picker, and the row read.
// /api/v1 route's handler (v2_logs.go holds the /api/v2 one's), the Reply rows and everything both
// halves share - the kinds, the states, the paging, the cursor and readMyReplies, which merges the
// two - are api/replies.go's.
//
// It is a file of its own because the two halves share nothing but that read. A Reply row is a
// user_threads row read through one of three partial indexes; an Agent row is built from the
// messages themselves, one walk per root, under unread_replies.go's definition of an unread reply,
// and the pair of them in one file ran to twelve hundred lines of which no reader needed both.
// What the split costs is that a change to the answer's shape (displaymodel.MyReplyRow) touches two
// files, which is what the route's own comment on the two blocks already says of its two reads.

// myAgentRootIsDirect applies inboxsql.MyAgentRootFilter to the root a dismissal mark names,
// read by the message's primary key. The outer `offset 0` stops the planner pulling the test
// into a join, which would drive the read from messages_direct_roots - every direct message the
// person ever sent - rather than from the marks the page is cut from. The inner one leaves the
// lookup with one condition, the id, so it is a primary-key read: given the author test as well,
// the planner reads messages_direct_roots and filters it by id instead, which walks that index to
// wherever the root sits - 0.6 ms a root 50,000 marks deep, against 0.02 ms by key.
var myAgentRootIsDirect = `
		exists (
			select 1 from (
				select m.id, m.issue_key, m.in_reply_to, m.target, m.author, m.body
				from messages m where m.id = d.message_id
				offset 0
			) root
			where ` + inboxsql.MyAgentRootFilter("root") + `
			offset 0
		)`

// The roots the Dismissed view reads, each carrying the root and its dismissal mark.
var (
	// The Dismissed view's roots are the marks themselves, in the order the view answers in, so
	// one index scan answers the narrowing, the order and the cursor
	// (user_agent_thread_dismissed_login_dismissed_at). Every test a mark has to pass to be a row
	// is above the cut, so the page the index cuts is the page the read answers.
	myAgentDismissedRootsHead = inboxsql.MyAgentMarks + `
	roots as (
		select d.message_id as root_id, d.dismissed_at
		from user_agent_thread_dismissed d
		where d.login = $1
		  and ` + myAgentRootIsDirect
	myAgentDismissedCursor = `
		  and (d.dismissed_at, d.message_id) < ($5::text::timestamptz, $6::uuid)`
	// The list's own cut. A write route over the same marks appends a narrowing of its own
	// instead, its $4 being a mark or a list of ids rather than a page size.
	myAgentDismissedPageCut = `
		order by d.dismissed_at desc, d.message_id desc
		limit $4
	)`
	myAgentDismissedRootsEnd = `
	)`
	myAgentDismissedRoots = myAgentDismissedRootsHead + myAgentDismissedRootsEnd
	myAgentDismissedPage  = myAgentDismissedRootsHead + myAgentDismissedPageCut
	myAgentDismissedFrom  = myAgentDismissedRootsHead + myAgentDismissedCursor + myAgentDismissedPageCut
)

// myAgentRowsOrder is the order the Inbox's own two states answer in.
const myAgentRowsOrder = `
	order by agent.replied_at desc, r.root_id desc
	limit $4`

// myAgentCountedColumns adds the state's own total to each row, for a paged read of the Inbox's
// own two states: both already read every root the state holds in order to order them, so the
// count over that set is the window's and costs no second pass over the person's agent threads -
// one of the two reads a badge refresh used to make, and the more expensive of them at a14's seed.
// The Dismissed view is counted by no statement (readMyReplies): /api/v1 answers the length of its
// page as its total and /api/v2 answers null (listMyThreadsV2), which is what leaves its page free
// to stop at the rows it answers.
const myAgentCountedColumns = inboxsql.MyAgentRowColumns + `,
	       count(*) over ()::int as total`

var myAgentCountedRowsSelect = myAgentCountedColumns + inboxsql.MyAgentRootsWithFacts

var (
	// myAgentRowsQuery reads the direct roots holding a reply the caller has not read, and
	// myAgentCountedRowsQuery the same rows with the state's own total beside each.
	myAgentRowsQuery        = inboxsql.MyAgentUnreadRoots + inboxsql.MyAgentRowsSelect + myAgentRowsOrder
	myAgentCountedRowsQuery = inboxsql.MyAgentUnreadRoots + myAgentCountedRowsSelect + myAgentRowsOrder
	// myAgentInboxRowsQuery reads every undismissed direct root holding a session reply, read or
	// not, and myAgentDismissedRowsQuery the dismissed ones, newest dismissal first, from the
	// cursor in myAgentDismissedFromQuery's case.
	myAgentInboxRowsQuery        = inboxsql.MyAgentInboxRoots + inboxsql.MyAgentRowsSelect + myAgentRowsOrder
	myAgentCountedInboxRowsQuery = inboxsql.MyAgentInboxRoots + myAgentCountedRowsSelect + myAgentRowsOrder
	myAgentDismissedRowsQuery    = myAgentDismissedPage + inboxsql.MyAgentRowsSelect
	myAgentDismissedFromQuery    = myAgentDismissedFrom + inboxsql.MyAgentRowsSelect
)

// myAgentPageQuery is the statement one state reads its Agent rows through: the cursor's own query
// when a Dismissed page resumes from one, and the form that answers the state's total beside each
// row when the read is counted. The Dismissed view is never counted, so it has no counted form.
func myAgentPageQuery(state string, from *myRepliesCursor, counted bool) string {
	switch state {
	case myRepliesStateInbox:
		if counted {
			return myAgentCountedInboxRowsQuery
		}
		return myAgentInboxRowsQuery
	case myRepliesStateDismissed:
		if from != nil {
			return myAgentDismissedFromQuery
		}
		return myAgentDismissedRowsQuery
	default:
		if counted {
			return myAgentCountedRowsQuery
		}
		return myAgentRowsQuery
	}
}

// readMyAgentRows reads one state's Agent rows under the parameters myRepliesPageArgs built, and
// the state's own total when the query carries it (counted), which is the same number for every
// row of the page and 0 when the page holds none - the read having matched no root at all, since
// the route cuts the offset itself and the statement takes none. readMyReplies names the sessions
// once the merged page is cut.
func (s *server) readMyAgentRows(
	ctx context.Context, tx pgx.Tx, query string, args []any, counted bool,
) ([]displaymodel.MyReplyRow, int, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list my agent threads: %w", err)
	}
	defer rows.Close()
	read := []displaymodel.MyReplyRow{}
	total := 0
	for rows.Next() {
		var extra []any
		if counted {
			extra = append(extra, &total)
		}
		row, err := scanMyAgentRow(rows, s.deps.Origins, extra...)
		if err != nil {
			return nil, 0, err
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list my agent threads: %w", err)
	}
	return read, total, nil
}

// scanMyAgentRow reads one Agent row (inboxsql.MyAgentRowColumns), its subject and its reply's
// first line cut against origins; extra receives the columns after them.
func scanMyAgentRow(scanned pgx.Row, origins text.Origins, extra ...any) (displaymodel.MyReplyRow, error) {
	row := displaymodel.MyReplyRow{Kind: myReplyKindAgent, Reply: displaymodel.MyReplyReply{Kind: "reply"}}
	var session, subject, body string
	var author []byte
	var repliedAt time.Time
	if err := scanned.Scan(append([]any{
		&row.ThreadID, &session, &repliedAt, &row.DismissedAt, &subject,
		&row.Reply.ID, &author, &body, &row.Reply.CreatedAt,
		&row.UnreadCount, &row.UnreadReplyIDs,
	}, extra...)...); err != nil {
		return displaymodel.MyReplyRow{}, fmt.Errorf("scan my agent thread: %w", err)
	}
	if err := json.Unmarshal(author, &row.Reply.Author); err != nil {
		return displaymodel.MyReplyRow{}, fmt.Errorf("decode my agent reply author: %w", err)
	}
	row.Ref = "/agents/" + session + "/live"
	row.Subject, row.SubjectPiece = refs.FirstLine(subject, origins)
	row.Reply.FirstLine, _ = refs.FirstLine(body, origins)
	// Direct agent messages have no issue and resolve against no document for any reader.
	row.NamedDocument = model.NamedDocumentOf(model.TextScope{Named: true})
	row.Reply.NamedDocument = row.NamedDocument
	row.Unread = row.UnreadCount > 0
	row.Session = &model.MyReplySession{ID: session}
	return row, nil
}
