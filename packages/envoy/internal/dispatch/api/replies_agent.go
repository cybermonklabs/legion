package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The Agent rows of GET /api/v1/me/replies and GET /api/v2/me/threads: the statements each state
// reads them through, the statement picker, and the row read.
// /api/v1 route's handler (v2_logs.go holds the /api/v2 one's), the Reply rows and everything both
// halves share - the kinds, the states, the paging, the cursor and readMyReplies, which merges the
// two - are api/replies.go's.
//
// It is a file of its own because the two halves share nothing but that read. A Reply row is a
// user_threads row read through one of three partial indexes; an Agent row is built from the
// posts themselves, one walk per root, under unread_replies.go's definition of an unread reply,
// and the pair of them in one file ran to twelve hundred lines of which no reader needed both.
// What the split costs is that a change to the answer's shape (displaymodel.MyReplyRow) touches two
// files, which is what the route's own comment on the two blocks already says of its two reads.

// The Agent half of every Inbox state, read one root at a time.
//
// An Agent row is one of the person's direct posts to an agent session holding a reply from that
// session. Those rows come from the posts themselves, since an Agent thread has no row of its own,
// so every read here starts from the roots its state names and then asks each root's own thread
// what the row shows:
//
//   - state=unread reads the roots holding a reply the person has not read;
//   - state=inbox reads the roots they have not dismissed;
//   - state=dismissed reads the dismissal marks themselves, in the order the view answers in, cut
//     to the page before any thread is walked, so a page costs the page.
//
// A root is a comment that starts a direct conversation (comments.direct_session_id), and a moved
// direct message's root is the comment with its id. Each read is one pass over its own roots with
// index probes per root: the person's roots (comments_direct_roots), the replies of one root's
// thread, every one stored against the root (comments_reply_to), the dismissal mark
// (user_agent_comment_thread_dismissed's primary key, or its login/dismissed_at index when the
// marks are what is read), the session's marks and the replies read by id. The shape this replaced
// built one recursive CTE over every one-off message the person had ever sent and then scanned
// that whole CTE once per root, which cost the Dismissed view's page read 433 ms and its count
// 7.4 s at 10,000 dismissed Agent threads (INFRA-450's a14).
//
// The definition of "a reply this login has not read in this session" is unread_replies.go's
// (unreadDirectRepliesCTE), which the Agents page's New replies badge and the conversation window
// read: a session's own reply under a root this person wrote to that session, newer than the
// later of their read mark (user_agent_read, keyed on the canonical login $1) and their Clear
// (user_agent_state, keyed on the raw actor id $2 - the asymmetry that file records), and not one
// they have read by its id (user_agent_reply_read). The reads here ask that question of one root
// at a time rather than of every root at once, and myAgentUnreadReplyTest is the one place this
// file spells it, so the two can differ in what they cost and not in what they mean.
//
// Parameters are unreadDirectRepliesCTE's own (unreadDirectRepliesArgs), so the first free one is
// $4, the number of rows a page read takes (null for every row), and a Dismissed page resumes from
// $5 and $6; a count read binds neither.

// agentThreadCTE reads one root's thread: every post stored against it, which is every reply of
// its conversation. root is the expression naming that root, so the read is per root and a read
// pays for the roots it answers.
func agentThreadCTE(root string) string {
	// The read's own alias is `written`, never `c`: root is an expression of the read above this
	// one, and an alias this CTE shared with that read would shadow it - `c.reply_to = c.id`,
	// which answers no row at all.
	return `
		with thread as (
			select written.id, written.author, written.created_at, written.body
			from comments written where written.reply_to = ` + root + `
		)`
}

// myAgentMarks is every session this person has a read mark or a Clear for, which is
// unreadDirectRepliesCTE's own direct_marks: the canonical login keys the read mark and the raw
// actor id the Clear, the asymmetry that file records. It is materialized and read once per
// statement rather than per root - a person has a row here per session they have ever read or
// cleared, a handful, where the roots are every direct post they ever sent.
const myAgentMarks = `
	with marks as materialized (
		select coalesce(marked.session_id, cleared.session_id) as session_id,
		       greatest(marked.read_through, cleared.cleared_before) as at
		from (select session_id, read_through from user_agent_read where login = $1) marked
		full join (select session_id, cleared_before from user_agent_state where login = $2) cleared
		  on cleared.session_id = marked.session_id
	),`

// agentMarkOf is the later of the person's read mark and their Clear for one session, which a
// reply is unread after. A session they have neither for reads as -infinity, so every reply in it
// is unread, exactly as the full join above leaves it.
func agentMarkOf(session string) string {
	return `coalesce((select at from marks where marks.session_id = ` + session + `),
			  '-infinity'::timestamptz)`
}

// myAgentUnreadReplyTest is this file's one spelling of "a reply the person has not read": newer
// than the mark for its session, and not read by its id. reply names the reply and mark the mark,
// both as expressions, since each read asks it of a row of its own walk - and each read takes the
// mark once per root rather than once per reply, which is two index reads a reply saved.
func myAgentUnreadReplyTest(reply, mark string) string {
	return `created_at > ` + mark + `
			  and not exists (
				select 1 from user_agent_reply_read
				where user_agent_reply_read.login = $1 and user_agent_reply_read.reply_id = ` + reply + `
			  )`
}

// myAgentRootFilter is what makes a comment one of the person's direct posts to a session: a post
// of theirs that starts a direct conversation, excluding a command the session took as a turn,
// whose receipt the live conversation already shows. Its first line is comments_direct_roots'
// predicate (20261222013552), whose key the author test reads, so the Inbox's own states read the
// person's roots through that index. row names the relation it reads the comment from, since the
// Dismissed view reads that comment by its primary key (myAgentRootIsDirect) and the write
// recipients read the root of a session's write.
func myAgentRootFilter(row string) string {
	return row + `.direct_session_id is not null and ` + row + `.reply_to is null and ` + row + `.author->>'kind' = 'user'
		  and lower(` + row + `.author->>'id') = $1
		  and ($3::text is null or ` + row + `.direct_session_id = $3::text)
		  and not (left(` + row + `.body, 1) in ('/', '!') and exists (
			select 1 from comment_deliveries delivered
			where delivered.comment_id = ` + row + `.id and delivered.accepted_as = 'user_turn'
		  ))`
}

// myAgentRootIsDirect asks that of the root a dismissal mark names, read by the comment's primary
// key. Two fences, both load-bearing. The outer `offset 0` stops the planner pulling the test up
// into a join, which would drive the read from comments_direct_roots - every direct post the
// person ever sent - rather than from the marks the page is cut from. The inner one leaves the
// lookup with one condition, the id, so it is a primary-key read: given the author test as well,
// the planner can read comments_direct_roots and filter it by id instead, which walks that index
// to wherever the root sits - 0.6 ms a root 50,000 marks deep, against 0.02 ms by key.
var myAgentRootIsDirect = `
		exists (
			select 1 from (
				select c.id, c.direct_session_id, c.reply_to, c.author, c.body
				from comments c where c.id = d.comment_id
				offset 0
			) root
			where ` + myAgentRootFilter("root") + `
			offset 0
		)`

// myAgentDismissedRootSet is the person's own dismissal marks, read once per statement as the set
// the Inbox's own two states test their roots against, and myAgentDismissedRoot is that test. What
// "dismissed" means on the Agent half is a mark existing, with no comparison of two times: the
// trigger of migration 20261221163012 clears the mark in the transaction the session's reply is
// written in, as user_threads_record clears a Reply thread's (20261105093501), so a thread that
// came back carries no mark to find.
//
// The set is read once and hashed rather than probed per root, which is the difference between
// reading the person's marks and reading one index entry for every thread they have ever
// dismissed: the probe was 66 ms of the Inbox read's 69 at 10,000 of them (INFRA-450's a14), and
// the set is one index-only scan of the same marks. `not in` over a materialized set is what asks
// the planner for the hash; a correlated `not exists` leaves it free to loop, and with the roots
// estimated at one row it does.
const myAgentDismissedRootSet = `
	dismissed_roots as materialized (
		select comment_id from user_agent_comment_thread_dismissed where login = $1
	),`

func myAgentDismissedRoot(root string) string {
	return root + ` in (select comment_id from dismissed_roots)`
}

// myAgentRowFacts is what one root's own thread says about its row, read in one walk of it: the
// session it is in and the root's text as the subject, the newest reply the session wrote there -
// the row's reply, and the time the Inbox's order reads - and the replies the person has not
// read, how many and their ids, which a dismissal and a mark-all write by id. It is an inner
// lateral, so a root no session ever answered is no Agent row, as it was when these rows were
// read from the replies themselves.
//
// `newest` - `order by created_at desc, id desc limit 1` - and unread_reply_ids are what the
// page draws of an Agent row and what a dismissal of that row carries back
// (inboxDismissCheckAgentRoots, api/inbox_dismiss.go). That check reads them out of this same
// lateral rather than spelling the walk again, so the reply the page drew and the reply the
// check reads are one reply by construction: a second spelling that named another would refuse
// every dismissal this page's own answer asks for.
var myAgentRowFacts = `
	join lateral (` + agentThreadCTE("r.root_id") + `,
		root as (
			select c.body, c.direct_session_id as session_id
			from comments c where c.id = r.root_id
		),
		mark as (
			select ` + agentMarkOf("(select session_id from root)") + ` as at
		),
		replies as (
			select t.id, t.author, t.created_at, t.body,
			       t.` + myAgentUnreadReplyTest("t.id", "(select at from mark)") + ` as unread
			from thread t where t.author->>'kind' = 'session'
		)
		select (select session_id from root) as session_id, (select body from root) as subject,
		       (select max(created_at) from replies) as replied_at,
		       (select count(*) from replies where unread)::int as unread_count,
		       coalesce((select array_agg(id::text order by created_at, id) from replies where unread),
		                '{}'::text[]) as unread_reply_ids,
		       newest.id as reply_id, newest.author as reply_author, newest.body as reply_body,
		       newest.created_at as reply_at
		from (select id, author, body, created_at from replies order by created_at desc, id desc limit 1) newest
	) agent on true`

// myAgentRootsWithFacts is what every read over a state's roots selects from: the roots, and per
// root its own thread's facts.
var myAgentRootsWithFacts = `
	from roots r` + myAgentRowFacts

// The roots each state reads, one `roots` set per state, each carrying the root and the dismissal
// mark, which only the Dismissed view's rows have.
var (
	// The Inbox's own two states leave a dismissed root out before they read anything of its
	// thread: the mark alone says it is dismissed (myAgentDismissedRoot), so the test is one
	// anti-join against the person's own marks rather than a walk of every thread they ever
	// dismissed. The unread state leaves them out too, and may: a dismissal marks every reply in
	// the thread read by id, and a reply written since cleared the mark in its own transaction, so
	// a root that still carries one holds nothing unread.
	myAgentUnreadRoots = myAgentMarks + myAgentDismissedRootSet + `
	roots as (
		select c.id as root_id, null::timestamptz as dismissed_at
		from comments c
		cross join lateral (select ` + agentMarkOf("c.direct_session_id") + ` as at) mark
		where ` + myAgentRootFilter("c") + `
		  and not ` + myAgentDismissedRoot("c.id") + `
		  and exists (` + agentThreadCTE("c.id") + `
			select 1 from thread t
			where t.author->>'kind' = 'session'
			  and t.` + myAgentUnreadReplyTest("t.id", "mark.at") + `
		  )
	)`
	myAgentInboxRoots = myAgentMarks + myAgentDismissedRootSet + `
	roots as (
		select c.id as root_id, null::timestamptz as dismissed_at
		from comments c
		where ` + myAgentRootFilter("c") + `
		  and not ` + myAgentDismissedRoot("c.id") + `
	)`
	// The Dismissed view's roots are the marks themselves, in the order the view answers in, so
	// one index scan answers the narrowing, the order and the cursor
	// (user_agent_comment_thread_dismissed_login_dismissed_at). Every test a mark has to pass to be
	// a row is above the cut, so the page the index cuts is the page the read answers.
	myAgentDismissedRootsHead = myAgentMarks + `
	roots as (
		select d.comment_id as root_id, d.dismissed_at
		from user_agent_comment_thread_dismissed d
		where d.login = $1
		  and ` + myAgentRootIsDirect
	myAgentDismissedCursor = `
		  and (d.dismissed_at, d.comment_id) < ($5::text::timestamptz, $6::uuid)`
	// The list's own cut. A write route over the same marks appends a narrowing of its own
	// instead, its $4 being a mark or a list of ids rather than a page size.
	myAgentDismissedPageCut = `
		order by d.dismissed_at desc, d.comment_id desc
		limit $4
	)`
	myAgentDismissedRootsEnd = `
	)`
	myAgentDismissedRoots = myAgentDismissedRootsHead + myAgentDismissedRootsEnd
	myAgentDismissedPage  = myAgentDismissedRootsHead + myAgentDismissedPageCut
	myAgentDismissedFrom  = myAgentDismissedRootsHead + myAgentDismissedCursor + myAgentDismissedPageCut
)

// myAgentRowColumns is what a list read answers for one row, and myAgentRowsOrder the order the
// Inbox's own two states answer in. The Dismissed view needs no order of its own: its roots are cut
// in the order it answers in, and readMyReplies sorts the two kinds of row together whatever order
// each half read them in.
const myAgentRowColumns = `
	select r.root_id::text, agent.session_id, agent.replied_at, r.dismissed_at, agent.subject,
	       agent.reply_id::text, agent.reply_author, agent.reply_body, agent.reply_at,
	       agent.unread_count, agent.unread_reply_ids`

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
const myAgentCountedColumns = myAgentRowColumns + `,
	       count(*) over ()::int as total`

var (
	myAgentRowsSelect        = myAgentRowColumns + myAgentRootsWithFacts
	myAgentCountedRowsSelect = myAgentCountedColumns + myAgentRootsWithFacts
)

var (
	// myAgentRowsQuery reads the direct roots holding a reply the caller has not read, and
	// myAgentCountedRowsQuery the same rows with the state's own total beside each.
	myAgentRowsQuery        = myAgentUnreadRoots + myAgentRowsSelect + myAgentRowsOrder
	myAgentCountedRowsQuery = myAgentUnreadRoots + myAgentCountedRowsSelect + myAgentRowsOrder
	// myAgentInboxRowsQuery reads every undismissed direct root holding a session reply, read or
	// not, and myAgentDismissedRowsQuery the dismissed ones, newest dismissal first, from the
	// cursor in myAgentDismissedFromQuery's case.
	myAgentInboxRowsQuery        = myAgentInboxRoots + myAgentRowsSelect + myAgentRowsOrder
	myAgentCountedInboxRowsQuery = myAgentInboxRoots + myAgentCountedRowsSelect + myAgentRowsOrder
	myAgentDismissedRowsQuery    = myAgentDismissedPage + myAgentRowsSelect
	myAgentDismissedFromQuery    = myAgentDismissedFrom + myAgentRowsSelect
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
		row := displaymodel.MyReplyRow{Kind: myReplyKindAgent, Reply: model.MyReplyReply{Kind: "reply"}}
		var session, subject, body string
		var author []byte
		var repliedAt time.Time
		scanned := []any{
			&row.ThreadID, &session, &repliedAt, &row.DismissedAt, &subject,
			&row.Reply.ID, &author, &body, &row.Reply.CreatedAt,
			&row.UnreadCount, &row.UnreadReplyIDs,
		}
		if counted {
			scanned = append(scanned, &total)
		}
		if err := rows.Scan(scanned...); err != nil {
			return nil, 0, fmt.Errorf("scan my agent thread: %w", err)
		}
		if err := json.Unmarshal(author, &row.Reply.Author); err != nil {
			return nil, 0, fmt.Errorf("decode my agent reply author: %w", err)
		}
		row.Ref = "/agents/" + session + "/live"
		row.Subject, row.SubjectPiece = refs.FirstLine(subject, s.deps.Origins)
		row.Reply.FirstLine, _ = refs.FirstLine(body, s.deps.Origins)
		row.Unread = row.UnreadCount > 0
		row.Session = &model.MyReplySession{ID: session}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list my agent threads: %w", err)
	}
	return read, total, nil
}
