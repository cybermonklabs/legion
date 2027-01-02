package inboxsql

import "github.com/cybermonklabs/legion/dispatch/internal/access"

// The Agent half of every Inbox state, read one root at a time.
//
// An Agent row is one of the person's direct messages to an agent session holding a reply from
// that session. Those rows come from the messages themselves, since an Agent thread has no row
// of its own, so every read starts from the roots its state names and asks each root's thread
// what the row shows:
//
//   - state=unread reads the roots holding a reply the person has not read;
//   - state=inbox reads the roots they have not dismissed;
//   - state=dismissed reads the dismissal marks themselves, in the order the view answers in, cut
//     to the page, so a page costs the page. For a viewer that a row can be hidden from, the cut walks
//     the thread of each root down to its last row, for one reply that they may read.
//
// Each read is one pass over its own roots with index probes per root: the walk of one root's
// thread (messages_in_reply_to), the dismissal mark (user_agent_thread_dismissed's primary key, or
// its login/dismissed_at index when the marks are what is read), the session's marks and the
// replies read by id.
//
// The definition of "a reply this login has not read in this session" is unread_replies.go's
// (UnreadDirectRepliesCTE), which the Agents page's New replies badge and the conversation window
// read: a session's own reply under a root this person targeted at that session, newer than the
// later of their read mark (user_agent_read, keyed on the canonical login $1) and their Clear
// (user_agent_state, keyed on the raw actor id $2 - the asymmetry that file records), and not one
// they have read by its id (user_agent_reply_read). The reads here ask that question of one root
// at a time rather than of every root at once, and myAgentUnreadReplyTest is the one place this
// file spells it, so the two can differ in what they cost and not in what they mean.
//
// Parameters are UnreadDirectRepliesCTE's own (UnreadDirectRepliesArgs), so the first free one is
// $4, the number of rows a page read takes (null for every row), and a Dismissed page resumes from
// $5 and $6; a count read binds neither.

// agentThreadCTE walks one root's thread: every message under it, at any depth, through
// messages_in_reply_to. root is the expression naming that root, so the walk is per root and a
// read pays for the roots it answers.
func agentThreadCTE(root string) string {
	// The walk's own alias is `written`, never `m`: root is an expression of the read above this
	// one, and an alias this CTE shared with that read would shadow it - `m.in_reply_to = m.id`,
	// which answers no row at all.
	return `
		with recursive thread as (
			select written.id, written.author, written.created_at, written.body
			from messages written where written.in_reply_to = ` + root + `
			union all
			select written.id, written.author, written.created_at, written.body
			from messages written join thread on written.in_reply_to = thread.id
		)`
}

// agentSessionOf reads the session a root was targeted at out of its target, as
// UnreadDirectRepliesCTE reads it.
func agentSessionOf(target string) string {
	return `substr(` + target + `, length('session:') + 1)`
}

// MyAgentMarks is every session this person has a read mark or a Clear for, which is
// UnreadDirectRepliesCTE's own direct_marks: the canonical login keys the read mark and the raw
// actor id the Clear, the asymmetry that file records. It is materialized and read once per
// statement rather than per root - a person has a row here per session they have ever read or
// cleared, a handful, where the roots are every direct message they ever sent.
const MyAgentMarks = `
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

// ReplyRead passes a reply of a person's conversation with an agent where viewer may read it. The one
// that addressed wrote, the agent that the conversation is with, is read with the conversation, so a
// statement asks access.ConversationClause or whether viewer may read that agent too. Any other is
// judged as the direct message it is. Both hold the reply back from a viewer who is not open where it stands in a project that they
// do not see. reply names the row of the reply, with its id and author.
func ReplyRead(reply, addressed, viewer string) string {
	return `case when ` + reply + `.author->>'id' = ` + addressed + ` or ` + access.EveryRowSeen(viewer) + ` then ` + access.DirectProjectClause("messages", reply+`.id::text`, viewer) + `
			else ` + access.DirectMessageClause(reply+`.id::text`, viewer) + ` end`
}

// ReplyFound passes the row reply where viewer finds it in the Inbox, under the root of the row root.
func ReplyFound(root, reply, viewer string) string {
	return `(` + access.EveryRowSeen(viewer) + ` or ` + access.ConversationClause(root, viewer) + `
			and ` + ReplyRead(reply, agentSessionOf(root+".target"), viewer) + `)`
}

// MyAgentRootFilter identifies a person's direct message to a session, excluding a command the
// session took as a turn: its receipt is already shown in the live conversation. row names the
// relation read by each Inbox state and its recipient snapshot.
func MyAgentRootFilter(row string) string {
	return row + `.issue_key is null and ` + row + `.in_reply_to is null
		  and ` + row + `.target like 'session:%'
		  and ` + row + `.author->>'kind' = 'user' and lower(` + row + `.author->>'id') = $1
		  and ($3::text is null or ` + row + `.target = 'session:' || $3::text)
		  and not (left(` + row + `.body, 1) in ('/', '!') and exists (
			select 1 from message_deliveries delivered
			where delivered.message_id = ` + row + `.id and delivered.accepted_as = 'user_turn'
		  ))`
}

// myAgentDismissedRootSet is the person's own dismissal marks, read once per statement as the set
// the Inbox's own two states test their roots against, and MyAgentDismissedRoot is that test. What
// "dismissed" means on the Agent half is a mark existing, with no comparison of two times: the
// trigger of migration 20261105093507 clears the mark in the transaction the session's reply is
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
		select message_id from user_agent_thread_dismissed where login = $1
	),`

func MyAgentDismissedRoot(root string) string {
	return root + ` in (select message_id from dismissed_roots)`
}

// MyAgentRootAnswered passes the root of the row root where viewer may read a reply under it
// (ReplyRead), which is a root that MyAgentRowFacts has a row for. A read that cuts a page of roots
// asks it before the cut, so that a page short of its limit is the last one.
func MyAgentRootAnswered(root, viewer string) string {
	return `exists (` + agentThreadCTE(root+".id") + `
			select 1 from thread t
			where t.author->>'kind' = 'session'` + AndReplyRead("t", agentSessionOf(root+".target"), viewer) + `
		  )`
}

// MyAgentRowFacts is what one root's own thread says about its row, read in one walk of it: the
// session it is in and the root's text as the subject, the newest reply the session wrote there -
// the row's reply, and the time the Inbox's order reads - and the replies the person has not
// read, how many and their ids, which a dismissal and a mark-all write by id. It is an inner
// lateral, so a root no session ever answered is no Agent row, as it was when these rows were
// read from the replies themselves.
//
// `newest` - `order by created_at desc, id desc limit 1` - and unread_reply_ids are what the
// page draws of an Agent row and what a dismissal of that row carries back
// (inboxDismissCheckAgentRoots, api/inbox/inbox_dismiss.go). That check reads them out of this same
// lateral rather than spelling the walk again, so the reply the page drew and the reply the
// check reads are one reply by construction: a second spelling that named another would refuse
// every dismissal this page's own answer asks for.
//
// A reply that viewer may not read is none of them (ReplyRead), so a root with no other is no row.
func MyAgentRowFacts(viewer string) string {
	return `
	join lateral (` + agentThreadCTE("r.root_id") + `,
		root as (
			select m.body, ` + agentSessionOf("m.target") + ` as session_id
			from messages m where m.id = r.root_id
		),
		mark as (
			select ` + agentMarkOf("(select session_id from root)") + ` as at
		),
		replies as (
			select t.id, t.author, t.created_at, t.body,
			       t.` + myAgentUnreadReplyTest("t.id", "(select at from mark)") + ` as unread
			from thread t where t.author->>'kind' = 'session'` + AndReplyRead("t", "(select session_id from root)", viewer) + `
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
}

// AndReplyRead is ReplyRead as one more condition of a where clause. A statement of a person who sees
// every row names no viewer, and is the statement without the condition.
func AndReplyRead(reply, addressed, viewer string) string {
	if viewer == "" {
		return ""
	}
	return `
			  and ` + ReplyRead(reply, addressed, viewer)
}

// MyAgentRootsWithFacts is what every read over a state's roots selects from: the roots, and per
// root its own thread's facts.
func MyAgentRootsWithFacts(viewer string) string {
	return `
	from roots r` + MyAgentRowFacts(viewer)
}

// MyAgentUnreadRoots and MyAgentInboxRoots are the roots the Inbox's own two states read, one `roots`
// set per state, each carrying the root and the dismissal mark, which only the Dismissed view's rows
// have. They leave a dismissed root out before they read anything of its thread: the mark alone says
// it is dismissed (MyAgentDismissedRoot), so the test is one anti-join against the person's own marks
// rather than a walk of every thread they ever dismissed. The unread state leaves them out too, and
// may: a dismissal marks every reply in the thread read by id that the person may read then, and a
// reply written since cleared the mark in its own transaction, so a root that still carries one holds
// nothing unread but a reply that they could not read when they dismissed it. Of an unread
// root, one reply that viewer may read is unread (ReplyRead). A statement that takes nothing of a root
// but its unread replies names no viewer: they are the facts' (MyAgentRowFacts), which leave the rest out.
func MyAgentUnreadRoots(viewer string) string {
	return MyAgentMarks + myAgentDismissedRootSet + `
	roots as (
		select m.id as root_id, null::timestamptz as dismissed_at
		from messages m
		cross join lateral (select ` + agentMarkOf(agentSessionOf("m.target")) + ` as at) mark
		where ` + MyAgentRootFilter("m") + `
		  and not ` + MyAgentDismissedRoot("m.id") + `
		  and exists (` + agentThreadCTE("m.id") + `
			select 1 from thread t
			where t.author->>'kind' = 'session'
			  and t.` + myAgentUnreadReplyTest("t.id", "mark.at") + AndReplyRead("t", agentSessionOf("m.target"), viewer) + `
		  )
	)`
}

// MyAgentInboxRoots is the Inbox state's set (MyAgentUnreadRoots).
var MyAgentInboxRoots = MyAgentMarks + myAgentDismissedRootSet + `
	roots as (
		select m.id as root_id, null::timestamptz as dismissed_at
		from messages m
		where ` + MyAgentRootFilter("m") + `
		  and not ` + MyAgentDismissedRoot("m.id") + `
	)`

// MyAgentRowColumns is what a list read answers for one row. The Dismissed view needs no order of
// its own: its roots are cut in the order it answers in, and readMyReplies sorts the two kinds of
// row together whatever order each half read them in.
const MyAgentRowColumns = `
	select r.root_id::text, agent.session_id, agent.replied_at, r.dismissed_at, agent.subject,
	       agent.reply_id::text, agent.reply_author, agent.reply_body, agent.reply_at,
	       agent.unread_count, agent.unread_reply_ids`

// MyAgentRowsSelect is what a list read selects over a state's roots.
func MyAgentRowsSelect(viewer string) string {
	return MyAgentRowColumns + MyAgentRootsWithFacts(viewer)
}
