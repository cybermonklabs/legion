package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/failpoint"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// GET /api/v1/me/replies and GET /api/v2/me/threads are the Inbox's thread read (readMyReplies),
// of two kinds of row. A Reply row is a thread the person wrote in - an ask's thread, a comment
// thread by its root, an issue message thread by its root - that somebody else has written in;
// user_threads (migration 0095) keeps one row per person per thread, maintained by the triggers
// 0095-0097 install, so the Reply reads touch only the person's own rows, each state through its
// own partial index: user_threads_unread (0095) under state=unread, user_threads_inbox
// (20261105093502) under state=inbox and user_threads_dismissed (20261105093503) under
// state=dismissed. An Agent row is one of the person's one-off messages to an agent session - a
// BTW, a broadcast's copy, or a Send or Aside the session did not take as a turn of its live
// conversation - holding a reply from that session; its dismissal is a row of
// user_agent_thread_dismissed (20261105093505), since an Agent row has no user_threads row to
// carry one.
//
// Marking a thread read changes its unread state, not its Inbox membership, and so does the
// person's own reply in it. Dismissing it removes it from the Inbox, whether the person presses
// Dismiss (inbox_dismiss.go) or answers or declines the ask the thread is about (own_dismiss.go).
// state=inbox lists threads still in the Inbox, state=dismissed lists threads taken out, and
// state=unread, the default, answers the unread rows the Inbox's count reads.
//
// The Agent half's statements and row scan are in replies_agent.go. This file holds the
// /api/v1 route's handler, listMyReplies (v2_logs.go holds /api/v2's listMyThreadsV2), the Reply
// half and what the two share.

// myRepliesOwner is the filter every Reply read shares: the caller's rows ($1, their canonical
// login), narrowed to one issue ($2, empty for any) or one project document ($3, null for any),
// less an open ask the Inbox already lists in Waiting on you, whose row there shows its reply
// (api/inbox.go). What that leaves out is an open ask on an open issue that waits on the caller,
// which askedOfPersonExpression decides: the explicit recipient, the assignee of its issue
// when no recipient is named, and its project's default assignee while the issue holds nobody.
// The issue is reached by a left join, deliberately, and so are the ask's own document and
// their project, so an ask on a project document is tested too: it waits on its explicit
// recipient, else on that project's default, and either way it is that person's Inbox row
// and not their Reply row. An ask on another person's issue is a Reply row here the same way. A
// close withdraws its issue's open asks, so an open ask on a closed issue is one a close by an
// older release left during a roll; it stays too.
//
// The ask is excluded by a test keyed on the thread's own id rather than by two left joins over
// the row's kind and issue, so every column this filter reads of user_threads is one the state's
// own index holds and the read above it can answer from that index alone (myRepliesPage). An ask's
// thread id is the ask's own id, which is what makes the id enough to key the test on. The ask is
// open as the Inbox picks it (askOpenOf: its row's state and its node's), so the two lists leave
// out and list the same asks.
//
// It and the statements built on it are vars, not consts, because askOpenOf builds its read of
// the ask's node from graphstore.CurrentTupleRead.
var myRepliesOwner = `
	from user_threads u
	where u.login = $1
	  and ($2::text = '' or u.issue_key = $2::text)
	  and ($3::uuid is null or u.artifact_id = $3::uuid)
	  and not exists (
		select 1 from asks a` + askedOfPersonJoins + `
		where a.id = u.thread_id and ` + askOpenOf("a") + ` and i.closed_at is null
		  and ` + askedOfPersonExpression + ` = $1
	  )`

// myRepliesUnread, myRepliesInbox and myRepliesDismissed are the three states of that filter,
// spelled as three statements over the one base above rather than as one bound parameter. A
// parameter defeats every partial index: `case when $n then u.dismissed_at is null else u.unread
// end` leaves the planner nothing to imply any index's predicate from, and on PostgreSQL 18
// `explain (generic_plan)` of that form reads user_threads_pkey with the state as a filter, while
// each statement below reads its own index. A prepared statement reaches a generic plan after five
// executions, so the parameter would cost every Inbox read a scan of every row of the caller's.
//
// "Dismissed" is exactly `dismissed_at is not null`, the predicate of user_threads_dismissed
// (migration 20261105093503): every thread the person dismissed, one nobody else has written in
// since they took part included, whose replied_at is still null. user_threads_record clears the
// mark when somebody else writes again (migration 20261105093501), so no read compares the two
// marks.
var (
	myRepliesUnread    = myRepliesOwner + ` and u.unread`
	myRepliesInbox     = myRepliesOwner + ` and u.replied_at is not null and u.dismissed_at is null`
	myRepliesDismissed = myRepliesOwner + ` and u.dismissed_at is not null`
)

// myRepliesDismissedCursor resumes a Dismissed page where the last one ended ($5 the dismissal
// time as the caller's own text, $6 the thread id), written as one row comparison so it is the
// index's own condition rather than a filter over it. It is a constant of its own, beside the
// first page's query, for the reason the states are: `($5 is null or ...)` would leave the
// planner a filter and read every dismissed row of the caller's to answer page two.
const myRepliesDismissedCursor = `
	  and (u.dismissed_at, u.thread_id) < ($5::text::timestamptz, $6::uuid)`

// myRepliesCount counts the caller's Reply rows in one state: the answer's total and the Inbox's
// unread-thread count. It reads them into a materialized set first, so the planner reads them
// through the state's partial index rather than misjudging the stored flag's selectivity.
const myRepliesCount = `
	with matched as materialized (
		select u.thread_id `
const myRepliesCountRest = `
	)
	select count(*) from matched`

var (
	myRepliesCountQuery      = myRepliesCount + myRepliesUnread + myRepliesCountRest
	myRepliesInboxCountQuery = myRepliesCount + myRepliesInbox + myRepliesCountRest
)

// myRepliesPage reads the caller's Reply rows in one state, newest reply first, and what a row
// shows: who wrote the newest write someone else made and its text (last_reply_id: a comment for
// an ask or a comment thread, a message for a message thread, or the ask itself when that write is
// its answer, which the statement only marks and answerReplyRows reads off the ask's node), what
// the thread is about (the ask's question, or its root's text) and who wrote it (the ask's asker,
// or its root's author, as stored), where it lives (the row's own owner columns, its issue's own
// priority and the one it resolves to, and its project), how far the caller has read it, whether
// it is still unread, how many writes in it they have not read, the document mark its root is
// anchored to, and the version a dismissal of the row is held to (user_threads.version, migration
// 20261105093500). Its ref always names the thread's root, never the reply: a reply carries no
// anchor, so a link to it would skip the document redirect an anchored root takes.
//
// $4 is the number of rows to read, null for every row; a Dismissed page resumes from $5 and $6
// (myRepliesDismissedCursor).
//
// The unread count is one lateral over the thread's own writes, so the read stays one statement:
// an ask's replies and its answer, a comment thread's root and replies (every reply is stored
// against its thread's head, so one level reaches them all), or a message thread's root and the
// walk of its replies, which message_replies makes once for every message row on the page rather
// than once per row. "Somebody else" is user_threads_login, the function the triggers key a row
// on, so the count and the row's own unread flag can never disagree about who wrote a write.
//
// It is read in two steps. The first picks the page's thread ids out of the state's own index and
// nothing else: every column that step reads of user_threads - the login it narrows by, the mark it
// orders by and the thread id - is one the state's partial index holds, and its only other test is
// keyed on the thread id too (myRepliesOwner), so the read is an index-only scan of that index in
// the order the state answers in, with no sort and no row of the table touched. The second fetches
// the rows the cut kept, by their primary key. One step would be neither: with the Inbox's own read
// taking every undismissed row, a plan that fetches each row as it walks the index costs more than
// one that scans the table, so the planner scans it - 101,540 rows read to answer 1,540 of them at
// INFRA-450's a14 seed - and sorts what it keeps.
//
// Neither step carries an order over the joins: readMyReplies sorts the two kinds of row together
// whatever order each half read them in, so an order here would be one sort for nothing.
const myRepliesPage = `
	with recursive picked as (
		select u.thread_id `

// myRepliesPageRows is the second step: the rows the cut kept, each read by the thread id the cut
// answered. The `offset 0` is load-bearing: without it the planner flattens the lateral into a
// join, and the cheapest join over a table one login owns is a scan of it - 101,540 rows read to
// answer 1,540 at a14's seed, which is the scan the first step was restructured to avoid. Fenced,
// the fetch is one index read per row the page answers and costs the same time (228 ms against
// 222 ms on that seed), for a plan that reads nothing it does not answer.
const myRepliesPageRows = `
	),
	page as (
		select p.thread_id, kept.kind, kept.replied_at, kept.dismissed_at, kept.last_reply_id,
		       kept.issue_key, kept.artifact_id, kept.read_through, kept.project_key, kept.unread,
		       kept.version
		from picked p
		join lateral (
			select u.kind, u.replied_at, u.dismissed_at, u.last_reply_id, u.issue_key,
			       u.artifact_id, u.read_through, u.project_key, u.unread, u.version
			from user_threads u
			where u.login = $1 and u.thread_id = p.thread_id
			offset 0
		) kept on true
	),`

// myRepliesPageCut and myRepliesDismissedCut are the two orders a state is read in, which are the
// two the states' indexes answer in: newest reply first for the Inbox's own states, newest
// dismissal first for the Dismissed view. Each cuts the read to $4 rows before any row of the
// table is fetched, so a page costs one primary-key read and one set of joins per row it answers.
const myRepliesPageCut = `
		order by u.replied_at desc, u.thread_id desc
		limit $4`
const myRepliesDismissedCut = `
		order by u.dismissed_at desc, u.thread_id desc
		limit $4`

// askThreadTypeOf is the type an ask's thread row carries (displaymodel.MyReplyRow.AskType) for the ask
// aliased alias, by the rule the Inbox types the ask's own row with (rowType and isDecisionAsk in
// the web app's features/inbox): a decision is an ask written as a document's ask block, which
// names its block and that block's document; else an approval request is an approval; else it is
// a question. The two write routes over these rows narrow by the same expression
// (inboxReplyMatchQuery, api/inbox_read.go), so a narrowing to one type takes the rows the list
// draws as that type.
func askThreadTypeOf(alias string) string {
	return `case when ` + alias + `.block_id is not null and ` + alias + `.block_artifact_id is not null then 'decision'
		when ` + alias + `.kind = 'approval' then 'approval' else 'question' end`
}

// myRepliesPageRest is what every state selects over the rows the cut kept. The unread count
// reads an ask's answer as a write in its thread as the ask's node holds it (asks.NodeAnswererOf,
// asks.NodeAnsweredAtOf), as every read of an answer reads it (R3). A row carries the priority its
// issue resolves to and its source beside the issue's own (refs.IssuePriorityTerms), climbed once
// for the page from the issues of its rows (`subjects`), never once per row. The subjects keep the
// issue of every row, an issue twice where two of its threads are on the page: the terms answer
// one row per issue whatever they start from, and a distinct here is a sort the planner may put
// over the page, which no Reply read may make (replies_plan_test.go). An ask's thread carries its
// ask's type (askThreadTypeOf). It is a variable, as the terms are, so the four page reads below
// it are too.
var myRepliesPageRest = `
	subjects as (
		select p.issue_key as key from page p where p.issue_key is not null
	), ` + refs.IssuePriorityTerms + `,
	message_replies as (
		select p.thread_id as root_id, m.id, m.created_at, m.author
		from page p join messages m on m.in_reply_to = p.thread_id
		where p.kind = 'message'
		union all
		select r.root_id, m.id, m.created_at, m.author
		from message_replies r join messages m on m.in_reply_to = r.id
	)
	select p.thread_id::text, p.kind,
	       case p.kind
	         when 'ask' then ` + askItemRefExpression + `
	         when 'comment' then case
	           when i.key is not null then '/issues/' || i.key || '/comments/' || p.thread_id::text
	           else '/projects/' || ar.project_key || '/documents/' || ar.slug || '?comment=' || p.thread_id::text
	         end
	         else '/issues/' || i.key || '/messages/' || p.thread_id::text
	       end,
	       i.key, i.title, ar.project_key, ar.slug, ar.name,
	       coalesce(a.question, root.body, mroot.body, ''),
	       coalesce(root.edited_at, mroot.edited_at),
	       coalesce(root.deleted_at, mroot.deleted_at), coalesce(root.deleted_by, mroot.deleted_by),
	       p.last_reply_id::text, coalesce(p.last_reply_id = a.id, false),
	       coalesce(rc.author, rm.author),
	       coalesce(rc.body, rm.body, ''),
	       coalesce(rc.deleted_at, rm.deleted_at), coalesce(rc.deleted_by, rm.deleted_by),
	       coalesce(rc.created_at, rm.created_at, p.replied_at, a.created_at, root.created_at, mroot.created_at),
	       i.priority, ` + refs.IssuePriorityColumns + `, p.project_key, p.read_through, p.unread,
	       coalesce(counted.unread_count, 0), coalesce(root.anchor, a.anchor), p.dismissed_at,
	       p.version, coalesce(a.author, root.author, mroot.author), a.ask_type
	from page p
	-- The thread's own root and the reply the row shows, each read by its id. They are laterals
	-- with an offset-0 fence rather than joins because a join leaves the planner free to hash the
	-- whole of comments and messages against the page: at a14's seed that is two scans of 203,080
	-- comments and two of 20,120 messages, 100 ms of the Inbox read's 154, to answer 1,540 rows
	-- whose ids it already holds.
	--
	-- The root's created_at is the reply's time on a row of a thread nobody else has written in,
	-- which has no reply and no replied_at: only the Dismissed view holds such a row, since a
	-- person may dismiss any thread they wrote in (PATCH /api/v2/me/marks/thread/{id} under the
	-- version GET of that mark answers), and a row's reply time is never null.
	left join lateral (
		select a.id, a.question, a.anchor, a.created_at, a.author, ` + askThreadTypeOf("a") + ` as ask_type
		from asks a where p.kind = 'ask' and a.id = p.thread_id
		offset 0
	) a on true
	left join lateral (
		select root.body, root.anchor, root.created_at, root.edited_at, root.deleted_at, root.deleted_by, root.author
		from comments root where p.kind = 'comment' and root.id = p.thread_id
		offset 0
	) root on true
	left join lateral (
		select mroot.body, mroot.created_at, mroot.edited_at, mroot.deleted_at, mroot.deleted_by, mroot.author
		from messages mroot where p.kind = 'message' and mroot.id = p.thread_id
		offset 0
	) mroot on true
	left join lateral (
		select rc.author, rc.body, rc.created_at, rc.deleted_at, rc.deleted_by
		from comments rc where p.kind <> 'message' and rc.id = p.last_reply_id
		offset 0
	) rc on true
	left join lateral (
		select rm.author, rm.body, rm.created_at, rm.deleted_at, rm.deleted_by
		from messages rm where p.kind = 'message' and rm.id = p.last_reply_id
		offset 0
	) rm on true
	left join lateral (
		select count(*)::int as unread_count
		from (
			select c.created_at, c.author from comments c
			where p.kind = 'ask' and c.ask_id = p.thread_id
			union all
			select ` + asks.NodeAnsweredAtOf("ac") + `,
			       jsonb_build_object('kind', 'user', 'id', ` + asks.NodeAnswererOf("ac") + `)
			from asks ac
			where p.kind = 'ask' and ac.id = p.thread_id and ` + asks.NodeAnswererOf("ac") + ` is not null
			union all
			select c.created_at, c.author from comments c
			where p.kind = 'comment' and (c.id = p.thread_id or c.reply_to = p.thread_id)
			union all
			select m.created_at, m.author from messages m
			where p.kind = 'message' and m.id = p.thread_id
			union all
			select r.created_at, r.author from message_replies r where r.root_id = p.thread_id
		) w(created_at, author)
		where w.created_at > p.read_through
		  and not (w.author->>'kind' = 'user' and user_threads_login(w.author->>'id') = $1)
	) counted on true
	left join issues i on i.key = p.issue_key
	` + refs.IssuePriorityJoin + `
	left join artifacts ar on ar.id = p.artifact_id`

var (
	myRepliesPageQuery      = myRepliesPage + myRepliesUnread + myRepliesPageCut + myRepliesPageRows + myRepliesPageRest
	myRepliesInboxPageQuery = myRepliesPage + myRepliesInbox + myRepliesPageCut + myRepliesPageRows + myRepliesPageRest
	// The Dismissed view's first page and the page that follows a cursor, two statements for the
	// reason the states are three: a cursor behind a parameter is a filter, not an index
	// condition.
	myRepliesDismissedPageQuery = myRepliesPage + myRepliesDismissed +
		myRepliesDismissedCut + myRepliesPageRows + myRepliesPageRest
	myRepliesDismissedFromQuery = myRepliesPage + myRepliesDismissed + myRepliesDismissedCursor +
		myRepliesDismissedCut + myRepliesPageRows + myRepliesPageRest
)

// The Dismissed view read forward from an after, which /api/v2's GET /me/threads alone names (a
// log takes after and before, R5 of dispatch://INFRA-4071/spec): the rows dismissed above that
// position, and below a before where one is given too, oldest dismissal first, so a reader that
// passes the position of the newest row it holds reads what was dismissed since. Each statement
// is its before-only form with one more row comparison, the index's own condition as the cursor's
// is, and the cut ascending; the after binds the two parameters behind every other one the
// statement binds.
const (
	myRepliesDismissedForwardCut = `
		order by u.dismissed_at, u.thread_id
		limit $4`
	myAgentDismissedForwardCut = `
		order by d.dismissed_at, d.message_id
		limit $4
	)`
)

// dismissedAbove keeps the marks above an after: markColumn and idColumn are the mark and the id
// the Dismissed view is ordered by, and first the parameter the after's time binds, its id the
// one after it.
func dismissedAbove(markColumn, idColumn string, first int) string {
	return fmt.Sprintf(`
	  and (%s, %s) > ($%d::text::timestamptz, $%d::uuid)`, markColumn, idColumn, first, first+1)
}

// myRepliesDismissedForwardQuery is the Reply half's page of the Dismissed view read forward from
// an after, below before where it is given.
func myRepliesDismissedForwardQuery(before *myRepliesCursor) string {
	query, next := myRepliesPage+myRepliesDismissed, 5
	if before != nil {
		query, next = query+myRepliesDismissedCursor, 7
	}
	return query + dismissedAbove("u.dismissed_at", "u.thread_id", next) + myRepliesDismissedForwardCut +
		myRepliesPageRows + myRepliesPageRest
}

// myAgentDismissedForwardQuery is the Agent half's page of the Dismissed view read forward from an
// after, below before where it is given.
func myAgentDismissedForwardQuery(before *myRepliesCursor) string {
	query, next := myAgentDismissedRootsHead, 5
	if before != nil {
		query, next = query+myAgentDismissedCursor, 7
	}
	return query + dismissedAbove("d.dismissed_at", "d.message_id", next) + myAgentDismissedForwardCut + myAgentRowsSelect
}

// myDismissedReachesQuery answers whether the caller has dismissed a thread at or above one
// position ($2 the time as the caller's own text, $3 the id), among the Reply rows and the Agent
// roots both: an after above every mark is above the log's last written position, which R5
// refuses (dismissedAfterWritten).
const myDismissedReachesQuery = `
	select exists (
		select 1 from user_threads u
		where u.login = $1 and u.dismissed_at is not null
		  and (u.dismissed_at, u.thread_id) >= ($2::text::timestamptz, $3::uuid)
	) or exists (
		select 1 from user_agent_thread_dismissed d
		where d.login = $1 and (d.dismissed_at, d.message_id) >= ($2::text::timestamptz, $3::uuid)
	)`

// parseThreadOwner reads the owner that narrows an Inbox read to one thread owner: an issue key
// or a project document's id, the read a mounted thread makes to learn whether it is unread.
// Both together are refused, as is a document that is not a uuid. The list route reads the two
// off its query (parseMyRepliesOwner) and the mark-all route off its body (parseInboxReadScope),
// and both refuse the same input with the same words.
func parseThreadOwner(rawIssue, rawArtifact string) (issue string, artifact *string, err error) {
	issue = strings.TrimSpace(rawIssue)
	rawArtifact = strings.TrimSpace(rawArtifact)
	if issue != "" && rawArtifact != "" {
		return "", nil, errorf(apicode.InvalidQuery, "name issue or artifact, not both")
	}
	if rawArtifact != "" {
		parsed, err := uuid.Parse(rawArtifact)
		if err != nil {
			return "", nil, errorf(apicode.InvalidQuery, "artifact must be a document id")
		}
		canonical := parsed.String()
		artifact = &canonical
	}
	return issue, artifact, nil
}

// parseMyRepliesOwner reads the optional ?issue= or ?artifact= of GET /api/v1/me/replies.
// kept for one release: inbox-old-reads
func parseMyRepliesOwner(r *http.Request) (issue string, artifact *string, err error) {
	query := r.URL.Query()
	return parseThreadOwner(query.Get("issue"), query.Get("artifact"))
}

// The kinds of row GET /api/v1/me/replies and GET /api/v2/me/threads answer, as ?kind= names
// them, and the states each reads them in. kind defaults to reply alone, so a caller that names
// none reads what it read before the Inbox took the Agent rows; state defaults to unread, the
// state the Inbox's count reads.
const (
	myReplyKindReply = "reply"
	myReplyKindAgent = "agent"
	// myRepliesStateUnread answers the rows somebody else has written in since the caller read
	// them, myRepliesStateInbox every row still in their Inbox, read or unread, with the ones
	// they have dismissed left out, and myRepliesStateDismissed those (api/inbox_dismiss.go).
	myRepliesStateUnread    = "unread"
	myRepliesStateInbox     = "inbox"
	myRepliesStateDismissed = "dismissed"
)

// myRepliesDismissedPage is how many rows one state=dismissed read answers, and the page the
// Dismissed view's Show more reads again from the cursor.
const myRepliesDismissedPage = 200

// parseThreadKinds reads the kinds of row an Inbox read names: reply and agent, a value named
// twice counting once, and any other value refused, the empty one included. Both false is a
// request that named none - an empty list - which each route defaults for itself: reply alone
// for the list, both for the mark-all.
func parseThreadKinds(values []string) (reply, agent bool, err error) {
	for _, value := range values {
		switch strings.TrimSpace(value) {
		case myReplyKindReply:
			reply = true
		case myReplyKindAgent:
			agent = true
		default:
			return false, false, errorf(apicode.InvalidQuery,
				"kind takes %s and %s", myReplyKindReply, myReplyKindAgent)
		}
	}
	return reply, agent, nil
}

// parseMyRepliesKinds reads ?kind=, a comma-separated list of reply and agent. A request that
// named none reads reply alone, what it read before the Inbox took the Agent rows. An absent
// ?kind= splits into one empty string, which is how this route names none, so the empties are
// dropped here rather than skipped by the parser: the mark-all reads its kinds off a JSON list,
// where "" is a value the caller wrote and the route refuses.
// kept for one release: inbox-old-reads
func parseMyRepliesKinds(r *http.Request) (reply, agent bool, err error) {
	named := []string{}
	for _, value := range strings.Split(r.URL.Query().Get("kind"), ",") {
		if strings.TrimSpace(value) != "" {
			named = append(named, value)
		}
	}
	reply, agent, err = parseThreadKinds(named)
	if err != nil {
		return false, false, err
	}
	if !reply && !agent {
		reply = true
	}
	return reply, agent, nil
}

// parseMyRepliesState reads ?state=: unread, the default, inbox or dismissed.
// kept for one release: inbox-old-reads
func parseMyRepliesState(r *http.Request) (state string, err error) {
	switch value := strings.TrimSpace(r.URL.Query().Get("state")); value {
	case "":
		return myRepliesStateUnread, nil
	case myRepliesStateUnread, myRepliesStateInbox, myRepliesStateDismissed:
		return value, nil
	default:
		return "", errorf(apicode.InvalidQuery, "state is %s, %s or %s",
			myRepliesStateUnread, myRepliesStateInbox, myRepliesStateDismissed)
	}
}

// myRepliesCursor is where a Dismissed page resumes: the dismissal mark and thread id of the last
// row the page before it answered, which is the pair both kinds of row are ordered by, so one
// cursor cuts both. The mark is carried on as the caller's own text, which the statements cast, as
// every mark on these routes is.
type myRepliesCursor struct {
	at     string
	thread string
}

// myRepliesCursorOf is the cursor a page answers for the row it ended on.
// kept for one release: inbox-old-reads
func myRepliesCursorOf(row displaymodel.MyReplyRow) string {
	return row.DismissedAt.UTC().Format(time.RFC3339Nano) + "," + row.ThreadID
}

// parseMyRepliesCursor reads one ?cursor=, which is a cursor this route answered: the dismissal
// mark and the thread id it names, as myRepliesCursorOf writes them.
// kept for one release: inbox-old-reads
func parseMyRepliesCursor(raw string) (*myRepliesCursor, error) {
	at, thread, found := strings.Cut(raw, ",")
	refusal := errorf(apicode.InvalidQuery, "cursor is one this route answered in next_cursor")
	if !found {
		return nil, refusal
	}
	if _, err := time.Parse(time.RFC3339, at); err != nil {
		return nil, refusal
	}
	if _, err := uuid.Parse(thread); err != nil {
		return nil, refusal
	}
	return &myRepliesCursor{at: at, thread: thread}, nil
}

// parseMyRepliesPage reads the paging of one state. unread and inbox page with ?limit= and
// ?offset=: an absent limit is every row, which is what the Inbox reads, since it sorts, groups,
// filters and counts over all of them, and a limit the caller names keeps the rules
// GET /api/v1/me/answers has (1 to 200, so limit=0 is refused). dismissed pages with ?cursor=
// alone, myRepliesDismissedPage rows at a time, because its order is the dismissal mark and an
// offset over a list that moves as rows are dismissed and restored would serve one row twice and
// another never.
//
// Each state refuses the other's parameters rather than ignoring them, as GET /api/v1/issues
// refuses a cursor (parseIssuePage): answering a cursor request with the first page, or a limit
// request with 200 rows, would hand the caller rows it cannot tell from the ones it asked for.
// kept for one release: inbox-old-reads
func parseMyRepliesPage(r *http.Request, state string) (limit *int, offset int, cursor *myRepliesCursor, err error) {
	query := r.URL.Query()
	if state == myRepliesStateDismissed {
		for _, name := range []string{"limit", "offset"} {
			if query.Has(name) {
				return nil, 0, nil, errorf(apicode.InvalidQuery,
					"%s is not a query parameter of state=%s, which pages with cursor, %d rows at a time",
					name, myRepliesStateDismissed, myRepliesDismissedPage)
			}
		}
		page := myRepliesDismissedPage
		if raw := strings.TrimSpace(query.Get("cursor")); raw != "" {
			cursor, err = parseMyRepliesCursor(raw)
			if err != nil {
				return nil, 0, nil, err
			}
		}
		return &page, 0, cursor, nil
	}
	if query.Has("cursor") {
		return nil, 0, nil, errorf(apicode.InvalidQuery,
			"cursor is a query parameter of state=%s alone; this state pages with limit and offset",
			myRepliesStateDismissed)
	}
	if limit, offset, err = parseLimitOffset(query); err != nil {
		return nil, 0, nil, err
	}
	return limit, offset, nil, nil
}

// parseLimitOffset reads ?limit= and ?offset=, the paging of GET /api/v1/me/replies' unread and
// inbox states and of GET /api/v1/me/inbox: an absent limit is nil, which each caller reads as
// every row but GET /api/v1/me/inbox under state=dismissed, which reads it as one page
// (parseMeInboxRequest), a limit the caller names keeps the rules GET /api/v1/me/answers has (1 to
// myAnswersMaxLimit, so limit=0 is refused), and an offset is one non-negative integer, 0 when
// absent.
func parseLimitOffset(query url.Values) (limit *int, offset int, err error) {
	if value, present, valid := parseQueryInt(query, "limit", 1, myAnswersMaxLimit); present {
		if !valid {
			return nil, 0, errorf(apicode.InvalidQuery, "limit must be one integer from 1 to %d", myAnswersMaxLimit)
		}
		limit = &value
	}
	if value, present, valid := parseQueryInt(query, "offset", 0, math.MaxInt); present {
		if !valid {
			return nil, 0, errorf(apicode.InvalidQuery, "offset must be one non-negative integer")
		}
		offset = value
	}
	return limit, offset, nil
}

// listMyReplies answers GET /api/v1/me/replies: the caller's Inbox threads of the kinds ?kind=
// names, in the state ?state= names, and how many there are in all, read as readMyReplies reads
// them once this route has read its query.
// kept for one release: inbox-old-reads
func (s *server) listMyReplies(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	wantReply, wantAgent, err := parseMyRepliesKinds(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	state, err := parseMyRepliesState(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	limit, offset, from, err := parseMyRepliesPage(r, state)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	issue, artifact, err := parseMyRepliesOwner(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	response, err := s.readMyReplies(r.Context(), caller, myRepliesRead{
		reply: wantReply, agent: wantAgent, state: state,
		limit: limit, offset: offset, from: from, issue: issue, artifact: artifact, trees: wantsDisplayTrees(r),
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	noteInboxRead(r.Context(), state, from != nil || offset > 0, response.Rows)
	WriteJSON(w, http.StatusOK, response)
}

// noteInboxRead names on a replies read's request line the state it read, whether its page is
// past the top of that state (a cursor, or an offset above 0; an empty cursor= is the top), and
// how many of the rows it answered carry an approval gate or are comments anchored to document
// text, the rows the Inbox opens in their document, orphaned or not. GET /api/v2/me/threads,
// which reads through readMyReplies too, names none of them.
func noteInboxRead(ctx context.Context, state string, past bool, rows []displaymodel.MyReplyRow) {
	switch state {
	case myRepliesStateUnread:
		accesslog.NoteInboxState(ctx, accesslog.InboxStateUnread)
	case myRepliesStateInbox:
		accesslog.NoteInboxState(ctx, accesslog.InboxStateInbox)
	case myRepliesStateDismissed:
		accesslog.NoteInboxState(ctx, accesslog.InboxStateDismissed)
	}
	page := accesslog.InboxPageFirst
	if past {
		page = accesslog.InboxPageNext
	}
	accesslog.NoteInboxPage(ctx, page)
	gated, quoted := 0, 0
	for index := range rows {
		row := &rows[index]
		if len(row.ApprovalGate) > 0 {
			gated++
		}
		if row.Kind == "comment" && row.Anchor != nil {
			quoted++
		}
	}
	accesslog.NoteInboxGated(ctx, gated)
	accesslog.NoteInboxQuoted(ctx, quoted)
}

// myRepliesRead is one read of the caller's Inbox threads, as a route has read it off its own
// query: the kinds of row, the state, the page, where a Dismissed page resumes and the one thread
// owner it is narrowed to. GET /api/v1/me/replies (listMyReplies) and GET /api/v2/me/threads
// (listMyThreadsV2) each read their own query into one and answer what readMyReplies reads.
type myRepliesRead struct {
	reply, agent bool
	state        string
	// limit is the page's size, nil for every row; offset is where the page starts.
	limit  *int
	offset int
	// from is where a Dismissed page resumes, nil for its first page: the rows below it.
	from *myRepliesCursor
	// after is where a Dismissed page reads forward from, the rows above it, oldest dismissal
	// first; nil for none. Only GET /api/v2/me/threads names one.
	after    *myRepliesCursor
	issue    string
	artifact *string
	// trees is what the request asked for (wantsDisplayTrees): each row's subject_tree.
	trees bool
}

// readMyReplies reads the caller's Inbox threads of the kinds read names, in the state it names,
// and how many there are in all.
//
// Every read runs in one read-only repeatable-read transaction, and as_of is that snapshot's
// database time. A mark-all passes as_of back as its read mark, so that time has to be one at
// which every row in the answer was already committed; two reads in two snapshots would leave a
// row committed between them marked read without ever having been shown.
//
// The two kinds come from unrelated tables, so they are merged in Go rather than unioned in SQL:
// each read answers in the merge's own order (the state's own - newest reply first, or newest
// dismissal first under state=dismissed - ties by thread id descending), and the page is cut from
// the merged list. Each read is asked for no more rows than the cut can reach, since a row past
// offset+limit of its own order cannot be inside the merged page, and the total is then counted by
// a statement of its own. An unpaged read needs neither: in the same snapshot over the same filter
// it reads every matching row, so what it read is the total. The Agent rows' sessions are named
// after the cut (delivery.QueueSessionTitles, in the page's one details batch), so a row the page
// throws away costs no title.
//
// The two kinds' blocks below stay two blocks. They share a shape - count when the read is
// paged, then read the rows - but every line of it differs: a pair of queries each, a login
// with an owner narrowing against a session read's own arguments, a row read of its own, and an
// error of its own to report. One block over a per-kind callback would hide four differences
// behind one parameter list to save six lines. The unpaged total is the one line the two would
// have shared, and it is taken once, after both.
func (s *server) readMyReplies(ctx context.Context, caller model.Actor, read myRepliesRead) (displaymodel.MyRepliesResponse, error) {
	limit, offset, from, after, state := read.limit, read.offset, read.from, read.after, read.state
	// A Dismissed read with an after reads forward, oldest dismissal first; every other read
	// answers the state's own order, newest first.
	forward := state == myRepliesStateDismissed && after != nil
	if !forward {
		after = nil
	}
	// An Agent row has no issue and no document, so a read narrowed to one owner holds none.
	wantReply, wantAgent := read.reply, read.agent && read.issue == "" && read.artifact == nil

	login := model.CanonicalLogin(caller.ID)
	response := displaymodel.MyRepliesResponse{Rows: []displaymodel.MyReplyRow{}, Offset: offset}
	if limit != nil {
		response.Limit = *limit
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return displaymodel.MyRepliesResponse{}, fmt.Errorf("read my replies: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, "select now()").Scan(&response.AsOf); err != nil {
		return displaymodel.MyRepliesResponse{}, fmt.Errorf("read my replies: %w", err)
	}

	rows := []displaymodel.MyReplyRow{}
	// How many rows a paged read asks each kind for: a row past offset+limit of its own order
	// cannot be inside the merged page, so neither half reads one. An unpaged read asks for every
	// row (null). The offset is the caller's, up to math.MaxInt (parseMyRepliesPage), so the sum
	// stops at math.MaxInt rather than wrapping to a negative LIMIT: each half then reads every
	// row, and the offset cut below answers an empty page, with the total counted as for any page.
	var reach *int
	if limit != nil {
		through := math.MaxInt
		if offset <= math.MaxInt-*limit {
			through = offset + *limit
		}
		reach = &through
	}
	// Every state but the Dismissed view counts its rows when the read is paged, since the page it
	// answers is a cut of a list the caller is told the length of. The Dismissed view is not
	// counted: it answers a page at a time from a position, and a count of it is a count of every
	// thread the person has ever dismissed - 110,000 rows at INFRA-450's a14 seed, 8 s of the 9.4 s
	// that read took. Its total is the page it answers (contracts' MyRepliesResponse), which GET
	// /api/v2/me/threads answers as null (listMyThreadsV2).
	counted := limit != nil && state != myRepliesStateDismissed
	if wantReply {
		countQuery, pageQuery := myRepliesQueries(state, from)
		if forward {
			pageQuery = myRepliesDismissedForwardQuery(from)
		}
		countArgs := []any{login, read.issue, read.artifact}
		if counted {
			var total int
			if err := tx.QueryRow(ctx, countQuery, countArgs...).Scan(&total); err != nil {
				return displaymodel.MyRepliesResponse{}, fmt.Errorf("count my replies: %w", err)
			}
			response.Total += total
		}
		replyRows, err := s.readMyReplyRows(ctx, tx, pageQuery, withAfter(myRepliesPageArgs(countArgs, reach, from), after))
		if err != nil {
			return displaymodel.MyRepliesResponse{}, err
		}
		rows = append(rows, replyRows...)
	}
	if wantAgent {
		// The Agent half answers its own total beside its rows when the read is counted, rather
		// than in a second statement: it reads every root the state holds either way.
		args := unreadDirectRepliesArgs(caller.ID, nil)
		pageQuery := myAgentPageQuery(state, from, counted)
		if forward {
			pageQuery = myAgentDismissedForwardQuery(from)
		}
		agentRows, total, err := s.readMyAgentRows(ctx, tx,
			pageQuery, withAfter(myRepliesPageArgs(args, reach, from), after), counted)
		if err != nil {
			return displaymodel.MyRepliesResponse{}, err
		}
		response.Total += total
		rows = append(rows, agentRows...)
	}
	// An unpaged read of either kind read every matching row, so the rows in hand are the total,
	// taken before the offset cut below throws any away. The Dismissed view's total is the page it
	// answers, so it is taken after that cut, below.
	if limit == nil {
		response.Total = len(rows)
	}

	slices.SortFunc(rows, func(left, right displaymodel.MyReplyRow) int {
		if forward {
			left, right = right, left
		}
		if order := myRepliesOrderOf(state, right).Compare(myRepliesOrderOf(state, left)); order != 0 {
			return order
		}
		return strings.Compare(right.ThreadID, left.ThreadID)
	})
	if offset < len(rows) {
		rows = rows[offset:]
	} else {
		rows = nil
	}
	if limit != nil && *limit < len(rows) {
		rows = rows[:*limit]
	}
	// The Dismissed view's own total: the page it answers, counted once the cut has taken it.
	if state == myRepliesStateDismissed {
		response.Total = len(rows)
	}
	// A Dismissed page that filled answers the cursor the next one resumes from. A page that did
	// not fill is the last one, and following a cursor off the end of the list answers no row. A
	// page read forward answers none: only /api/v1's cursor resumes, and it reads backward.
	if state == myRepliesStateDismissed && !forward && limit != nil && len(rows) == *limit {
		response.NextCursor = myRepliesCursorOf(rows[len(rows)-1])
	}
	// Enrich only the rows on the cut page, in the same snapshot as the reads that picked it.
	showGates := state == myRepliesStateInbox || state == myRepliesStateDismissed
	var issueKeys, sessions []string
	for index := range rows {
		row := &rows[index]
		if showGates && row.Issue != nil {
			issueKeys = append(issueKeys, row.Issue.Key)
		}
		if row.Session != nil {
			sessions = append(sessions, row.Session.ID)
		}
	}
	if len(issueKeys) != 0 || len(sessions) != 0 {
		var batch pgx.Batch
		gates := queueApprovalGates(ctx, &batch, issueKeys)
		titles := delivery.QueueSessionTitles(&batch, sessions)
		if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
			return displaymodel.MyRepliesResponse{}, fmt.Errorf("read my replies' page details: %w", err)
		}
		for index := range rows {
			row := &rows[index]
			if issue := row.Issue; issue != nil && gates != nil {
				row.ApprovalGate = gates[issue.Key]
			}
			if session := row.Session; session != nil {
				session.Name = delivery.SessionTitle(titles, session.ID)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return displaymodel.MyRepliesResponse{}, fmt.Errorf("read my replies: %w", err)
	}
	response.Rows = append(response.Rows, rows...)
	// Each row's subject carries the reading of its own line, for the caller that asked for the
	// trees. The Inbox draws that line through the one renderer every body is drawn with
	// (web/src/features/inbox/ThreadTitle.tsx), so the reading goes out beside it and no browser
	// parses it. A subject is read in the mode of the text it was cut from (texttrees.ModeOfKind),
	// an Agent row's being an agent's comment, and by the rule it was cut by (SubjectPiece): as the
	// whole text it starts where it starts the root's text, and as a piece of it otherwise
	// (firstLineIn). A subject is the thread root's first line cut by refs.FirstLine, which no
	// writer stores a tree of, so each is read where it stands (shapeBuilt), neither asked of the
	// table nor stored in it.
	shapeBuilt(read.trees, func(reader *displayTreeReader) {
		for index := range response.Rows {
			row := &response.Rows[index]
			kind := row.Kind
			if kind == myReplyKindAgent {
				kind = "comment"
			}
			reader.firstLineIn(texttrees.ModeOfKind(kind), &row.SubjectTree, row.Subject, row.SubjectPiece)
		}
	})
	return response, nil
}

// withAfter is a Dismissed page read's parameters with the after its statement reads forward
// from bound last, and args itself where after is nil.
func withAfter(args []any, after *myRepliesCursor) []any {
	if after == nil {
		return args
	}
	return append(args, after.at, after.thread)
}

// myRepliesQueries is the statements one state reads its Reply rows through: the page itself,
// which is the cursor's own query when a Dismissed page resumes from one, and the count the
// answer's total needs when the read is paged. The Dismissed view has no count - its total is the
// page it answers on /api/v1 (readMyReplies) and null on /api/v2 (listMyThreadsV2) - so it answers
// an empty count for that state, which that read never asks for. The Agent half's own statements
// are myAgentPageQuery's (api/replies_agent.go).
func myRepliesQueries(state string, from *myRepliesCursor) (count, page string) {
	switch state {
	case myRepliesStateInbox:
		return myRepliesInboxCountQuery, myRepliesInboxPageQuery
	case myRepliesStateDismissed:
		if from != nil {
			return "", myRepliesDismissedFromQuery
		}
		return "", myRepliesDismissedPageQuery
	default:
		return myRepliesCountQuery, myRepliesPageQuery
	}
}

// myRepliesPageArgs is one page read's parameters: the count read's own, then the rows to read
// (null for every row) and the cursor the page resumes from, which only a Dismissed page binds.
func myRepliesPageArgs(countArgs []any, reach *int, from *myRepliesCursor) []any {
	args := append(slices.Clone(countArgs), reach)
	if from != nil {
		args = append(args, from.at, from.thread)
	}
	return args
}

// myRepliesOrderOf is the time a row is ordered by in one state: the newest write somebody else
// made in the thread, or, in the Dismissed view, the moment it was dismissed. A row of either kind
// in that state carries a mark, since each half reads only its dismissed rows.
func myRepliesOrderOf(state string, row displaymodel.MyReplyRow) time.Time {
	if state == myRepliesStateDismissed && row.DismissedAt != nil {
		return *row.DismissedAt
	}
	return row.Reply.CreatedAt
}

// readMyReplyRows reads one state's Reply rows under the parameters myRepliesPageArgs built, then
// the answer of each row whose newest write by somebody else is its ask's answer
// (answerReplyRows).
func (s *server) readMyReplyRows(
	ctx context.Context, tx pgx.Tx, query string, args []any,
) ([]displaymodel.MyReplyRow, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list my replies: %w", err)
	}
	defer rows.Close()
	read := []displaymodel.MyReplyRow{}
	var answered []int
	for rows.Next() {
		row, answerWrite, err := scanMyReplyRow(rows, s.deps.Origins)
		if err != nil {
			return nil, err
		}
		if answerWrite {
			answered = append(answered, len(read))
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list my replies: %w", err)
	}
	rows.Close()
	if err := answerReplyRows(ctx, tx, read, answered, s.deps.Origins); err != nil {
		return nil, err
	}
	return read, nil
}

// scanMyReplyRow decodes one Reply row myRepliesPageRest selects: the row listMyReplies answers,
// and the thread row of an entry GET /api/v1/me/inbox answers. Its subject and its reply's first
// line are cut against origins, this server's web origins (refs.FirstLine). answerWrite says the
// row's newest write by somebody else is its ask's answer, which the statement only marks: its
// caller sets that reply from the answer as the ask's node holds it (answerReply).
func scanMyReplyRow(scanned pgx.Row, origins text.Origins) (displaymodel.MyReplyRow, bool, error) {
	var row displaymodel.MyReplyRow
	var issueKey, issueTitle, project, slug, name, replyID, askType *string
	var subject, body string
	var author, rootAuthor, anchor, subjectDeletedBy, replyDeletedBy []byte
	var subjectEditedAt, subjectDeletedAt, replyDeletedAt *time.Time
	var answerWrite bool
	var readThrough time.Time
	var projectKey string
	// The version is a Reply row's alone, so this scan is the one place that sets it: an
	// Agent row carries none and sends none (displaymodel.MyReplyRow.Version).
	var version int64
	if err := scanned.Scan(
		&row.ThreadID, &row.Kind, &row.Ref,
		&issueKey, &issueTitle, &project, &slug, &name,
		&subject, &subjectEditedAt, &subjectDeletedAt, &subjectDeletedBy,
		&replyID, &answerWrite, &author, &body, &replyDeletedAt, &replyDeletedBy, &row.Reply.CreatedAt,
		&row.Priority, &row.ResolvedPriority, &row.PriorityFrom, &projectKey, &readThrough, &row.Unread, &row.UnreadCount, &anchor,
		&row.DismissedAt, &version, &rootAuthor, &askType,
	); err != nil {
		return displaymodel.MyReplyRow{}, false, fmt.Errorf("scan my reply: %w", err)
	}
	if askType != nil {
		row.AskType = *askType
	}
	// The thread's root post carries the time its author last edited it, and the root and the
	// reply the row shows each carry the mark of a delete, so a row whose text a delete cleared
	// says that the post is deleted and not an empty line.
	row.EditedAt = subjectEditedAt
	var err error
	if row.DeletedAt, row.DeletedBy, err = model.DeletedPostMark(subjectDeletedAt, subjectDeletedBy); err != nil {
		return displaymodel.MyReplyRow{}, false, err
	}
	if row.Reply.DeletedAt, row.Reply.DeletedBy, err = model.DeletedPostMark(replyDeletedAt, replyDeletedBy); err != nil {
		return displaymodel.MyReplyRow{}, false, err
	}
	row.Reply.Kind = "reply"
	if issueKey != nil {
		row.Issue = &model.OpenAskIssue{Key: *issueKey, Title: *issueTitle}
	} else if project != nil {
		row.Document = &model.OpenAskDocument{Project: *project, Slug: *slug, Name: *name}
	}
	row.Project = &projectKey
	row.ReadThrough = &readThrough
	row.Version = &version
	row.Subject, row.SubjectPiece = refs.FirstLine(subject, origins)
	if replyID != nil {
		row.Reply.ID = *replyID
	}
	if author != nil {
		if err := json.Unmarshal(author, &row.Reply.Author); err != nil {
			return displaymodel.MyReplyRow{}, false, fmt.Errorf("decode my reply author: %w", err)
		}
	}
	if rootAuthor != nil {
		row.RootAuthor = &model.Actor{}
		if err := json.Unmarshal(rootAuthor, row.RootAuthor); err != nil {
			return displaymodel.MyReplyRow{}, false, fmt.Errorf("decode my reply root author: %w", err)
		}
	}
	if len(anchor) > 0 {
		var value model.Anchor
		if err := model.DecodeAnchor(anchor, &value); err != nil {
			return displaymodel.MyReplyRow{}, false, fmt.Errorf("decode my reply anchor: %w", err)
		}
		row.Anchor = &value
	}
	row.Reply.FirstLine, _ = refs.FirstLine(body, origins)
	return row, answerWrite, nil
}

// myReplyAnswersStatement reads the asks in $1 as answerReply sets a Reply row's reply from one:
// each ask's row state and answer and its node's answer (asks.NodeAnswerColumn), which
// scanMyReplyAnswer lays over the row (asks.ReadAnswer). It is a var, not a const, because
// asks.NodeAnswerColumn builds its read of the node from graphstore.CurrentTupleRead.
var myReplyAnswersStatement = `select a.id::text, a.state, a.answer, ` + asks.NodeAnswerColumn("a") + ` from asks a where a.id = any($1::uuid[])`

// answerReplyRows sets the reply of each row of read that answered names, a row whose newest write
// by somebody else is its ask's answer, from that answer as the ask's node holds it
// (answerReply), as every read of an answer reads it (R3): kind answer, the answerer as its
// author, and the answer's options and then its text, joined by " - ", as its first line, cut as
// the page cuts every other first line (refs.FirstLine), so no reference is cut in half. A row
// whose ask holds no answer as its node holds it keeps the reply the page's statement read for it,
// a reply with no author and no line. It is a statement of its own, over the asks of those rows
// alone, rather than a lateral of the page's: the node's facts are read through one text
// (asks.NodeAnswerTuples), whose relations and values no one index orders, and the page's plan is
// held to sorting nothing (TestMyRepliesQueriesReadTheirStatesIndex). It runs in the page's
// transaction, so it reads the snapshot the page read. GET /api/v1/me/inbox reads the same
// statement inside its own one statement, over its page's Reply rows (meInboxPageReads).
func answerReplyRows(ctx context.Context, tx pgx.Tx, read []displaymodel.MyReplyRow, answered []int, origins text.Origins) error {
	if len(answered) == 0 {
		return nil
	}
	ids := make([]string, len(answered))
	rowOf := make(map[string]int, len(answered))
	for index, row := range answered {
		ids[index] = read[row].ThreadID
		rowOf[read[row].ThreadID] = row
	}
	rows, err := tx.Query(ctx, myReplyAnswersStatement, ids)
	if err != nil {
		return fmt.Errorf("read the answers of my replies: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		ask, err := scanMyReplyAnswer(rows)
		if err != nil {
			return err
		}
		answerReply(&read[rowOf[ask.ID]].Reply, ask, origins)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the answers of my replies: %w", err)
	}
	return nil
}

// scanMyReplyAnswer decodes one myReplyAnswersStatement row: the ask's state and answer as every
// ask read shows them (asks.ReadAnswer).
func scanMyReplyAnswer(row pgx.Row) (model.Ask, error) {
	var id, state string
	var answer, nodeAnswer []byte
	if err := row.Scan(&id, &state, &answer, &nodeAnswer); err != nil {
		return model.Ask{}, fmt.Errorf("scan the answer of my reply: %w", err)
	}
	return asks.ReadAnswer(id, state, answer, nodeAnswer)
}

// answerReply sets reply, the newest write by somebody else on a Reply row whose newest such write
// is its ask's answer, from ask's answer as the ask's node holds it (scanMyReplyAnswer), as every
// read of an answer reads it (R3): kind answer, the answerer as its author, and the answer's
// options and then its text, joined by " - ", as its first line, cut against origins as every
// line of the row is (scanMyReplyRow). Where the ask holds no answer as its node holds it, reply
// keeps what the page's statement read for it, a reply with no author and no line.
func answerReply(reply *model.MyReplyReply, ask model.Ask, origins text.Origins) {
	if ask.Answer == nil {
		return
	}
	reply.Kind = "answer"
	reply.Author = model.Actor{Kind: "user", ID: ask.Answer.User}
	var line []string
	if selected := strings.Join(ask.Answer.Selected, ", "); selected != "" {
		line = append(line, selected)
	}
	if ask.Answer.Text != nil && *ask.Answer.Text != "" {
		line = append(line, *ask.Answer.Text)
	}
	reply.FirstLine, _ = refs.FirstLine(strings.Join(line, " - "), origins)
}

// threadReadInput is the body of PUT /api/v1/me/threads/{id}/read.
type threadReadInput struct {
	ReadThrough *string `json:"read_through" required:"true"`
}

// threadReadMoves is the predicate a thread mark moves the caller's row by: login $1's row of
// thread $2, read short of least($3, now()), $3 being the caller's read_through cast by Postgres
// from its own text and now() the transaction's own start. putThreadRead's read of whether the
// mark moves and its update both write it, so the two judge the row by one rule.
const threadReadMoves = `login = $1 and thread_id = $2 and read_through < least($3::text::timestamptz, now())`

// putThreadRead answers PUT /api/v1/me/threads/{id}/read: it moves the caller's read mark on one
// thread forward to read_through (stored as no later than now, as the Agents page's read mark is),
// so a row a tab read less of a moment ago never comes back. A thread the caller has no row for
// writes nothing.
//
// A mark that moved is a tuple from the caller's person node too (R6): read_through to the
// thread's root at the moment the row now holds, appended through graphstore.QueueFromPerson under
// the event the move appends, in that event's batch, so the tuple is caused by the write that
// made it. The row keeps the login and the marker it holds: user_threads' marker is the one writer
// of a thread's and the backfill's (inboxwrite.PlanRecord, migration 20261116160000).
//
// It runs in the two phases every write route runs in (INFRA-636): a read phase holding no
// transaction id, which takes the thread's owner lock and then the project's and reads the row
// under them, and a write phase of the row's update and the event's append, back to back. The
// project is what the event is owned by, so its lock is the one the append would otherwise be
// the first to take (events' lockEventOwner), after the update had already given this
// transaction a transaction id to wait on it with.
//
// The owner is taken exclusively (store.LockOwnerAndRead), where this route once took it in
// shared mode, and that is what lets the project be taken before the row. Why that order closes
// no cycle with any other writer of the row, the Inbox's Mark all read and its dismissal among
// them, is written once, on markInboxReadThreads (api/inbox_read.go), with the rest of the
// read-mark lock order.
func (s *server) putThreadRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if !requireUUIDPath(w, r, "thread", apicode.ThreadIDInput) {
		return
	}
	var input threadReadInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.ReadThrough == nil {
		writeError(w, r, apicode.InvalidState, "read_through is required")
		return
	}
	if _, err := parseAgentStateCutoff(s.clock().Now(), "read_through", input.ReadThrough); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, at, err := s.moveThreadReadIn(r.Context(), tx, actor, r.PathValue("id"), *input.ReadThrough)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event != nil {
		// The event, and under it the mark's tuple, in one batch, with the failure point between
		// the row moveThreadReadIn wrote and the tuple (failpoint.ThreadRead).
		fails := failpoint.Planned(r.Context(), failpoint.ThreadRead)
		written, err := s.appendEventThen(r.Context(), tx, event.event, func(b *store.WriteBatch) error {
			failpoint.Queue(b, fails)
			graphstore.QueueFromPerson(b, at, event.marks)
			return nil
		})
		if err == nil {
			err = tx.Commit(r.Context())
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.publish(r.Context(), written)
	}
	w.WriteHeader(http.StatusNoContent)
}

// moveThreadReadIn moves, in tx, actor's read mark on one thread forward to readThrough, the
// caller's own RFC3339 text, already checked, and answers, where it moved, the event that
// announces it with the mark's tuple it causes (inboxEvent), for its caller to append with that
// tuple under it (graphstore.QueueFromPerson), and the transaction's now(), which the tuple is
// stated at: the work of PUT /api/v1/me/threads/{id}/read and of a thread mark's write under
// /api/v2. A thread the caller has no row for writes nothing, and neither does a mark already at
// or past readThrough; each answers a nil event.
//
// The two lock orders differ. PUT /api/v1/me/threads/{id}/read takes the thread's owner here and
// then, only once the mark moves, its project. Under /api/v2 the write of every mark has taken the
// thread's owner and the thread's project before this runs, whether or not the mark moves
// (writeMarksIn's steps 2 and 4), and calls this only for a thread it took (markHeld), so both
// locks below are taken again and wait on nothing.
func (s *server) moveThreadReadIn(ctx context.Context, tx pgx.Tx, actor model.Actor, threadID, readThrough string) (*inboxEvent, time.Time, error) {
	login := model.CanonicalLogin(actor.ID)
	// On PUT /api/v1/me/threads/{id}/read the read phase holds no transaction id; under /api/v2
	// the row locks of writeMarksIn's step 2 already gave it one. The caller's row is read first
	// and plainly, for the owners it names: the thread's, which the lock below takes, and the
	// project, which the event's append takes. Neither ever changes on a row that stands - the
	// trigger writes them when it inserts the row and moves only its marks afterwards
	// (user_threads_record, migration 20261105093501) - so they are read before any lock and used
	// after it.
	var project string
	var issueKey, artifactID *string
	err := tx.QueryRow(ctx, `
		select project_key, issue_key, artifact_id::text from user_threads where login = $1 and thread_id = $2
	`, login, threadID).Scan(&project, &issueKey, &artifactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	// A closed issue is not refused: reading a thread on a closed issue is reading it. The lock
	// is the one every reader and writer of the thread's rows takes (store.OwnerOf), and it is
	// advisory, so this route waits for it holding no transaction id. Every row names an owner:
	// user_threads_record returns before its insert when the thread's issue or document names no
	// project, so every row read above names an issue or a document. A row naming neither is
	// refused rather than marked: a mark that went on without the thread's lock would hold the
	// project while it waited for a row the Inbox's Mark all read may hold while it waits for that
	// project, the cycle markInboxReadThreads rules out.
	owner := store.OwnerOf(issueKey, artifactID)
	if owner == nil {
		return nil, time.Time{}, fmt.Errorf("the caller's user_threads row of thread %s names no issue and no document", threadID)
	}
	// Whether the mark moves at all, read under that lock in the statement after it
	// (store.LockOwnerAndRead) and by the predicate the update below writes by, against the same
	// now(), which is this transaction's own start. Nothing can move the row between the read and
	// the update: every writer of it holds the owner this transaction now holds exclusively.
	//
	// On PUT /api/v1/me/threads/{id}/read a revisit that moves nothing stops here, having taken no
	// project lock and no transaction id: the thread on screen marks itself on every visit, and a
	// mark that announced one would refetch the count in every tab the viewer has open, and would
	// queue every such visit behind every write of events in that project. Under /api/v2 such a
	// revisit announces nothing either, but writeMarksIn took the project and the caller's row
	// before this ran, so there it has already waited behind that project's event writes: the cost
	// of taking every project of a write of marks in one sorted order before its first item write.
	var moves bool
	if err := store.LockOwnerAndRead(ctx, tx, *owner,
		`select exists (select 1 from user_threads where `+threadReadMoves+`)`,
		[]any{login, threadID, readThrough}, &moves); err != nil {
		return nil, time.Time{}, err
	}
	if !moves {
		return nil, time.Time{}, nil
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
		return nil, time.Time{}, err
	}
	// The write phase: the row, and then the event its caller appends with the mark's tuple under
	// it, back to back, and the COMMIT behind them.
	//
	// read_through is cast by Postgres from the caller's own text rather than bound as a parsed
	// time: an answer's time carries nanoseconds, which the trigger's cast of the answer rounds to
	// the microsecond while pgx truncates a bound time, so a mark through the answer's own time
	// would otherwise fall a microsecond short of the answer and leave the thread unread. The
	// predicate is written on the update as well as on the read, because this is the statement
	// that must never move a mark back, whatever was read before it; under the owner's lock it
	// moves the row the read said it would, so the event answered is appended for a mark that
	// moved. The row answers the mark it now holds and its root's kind, which the mark's tuple
	// states, and the transaction's now(), which the person node a mark makes is made at.
	var kind, root string
	var marked, at time.Time
	if err := tx.QueryRow(ctx, `
		update user_threads set read_through = least($3::text::timestamptz, now())
		where `+threadReadMoves+`
		returning kind, thread_id::text, read_through, now()
	`, login, threadID, readThrough).Scan(&kind, &root, &marked, &at); err != nil {
		return nil, time.Time{}, err
	}
	return &inboxEvent{
		event: projectOwner(project).event(
			"user_thread_state.updated", actor, model.UserThreadStateEventPayload{Login: login, ThreadID: threadID},
		),
		marks: []graphstore.Tuple{
			personMark(actor, graphstore.TupleReadThrough, kind, root, marked, true, graphstore.LatestEvent),
		},
	}, at, nil
}
