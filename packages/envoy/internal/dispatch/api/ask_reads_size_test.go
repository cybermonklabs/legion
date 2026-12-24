package api

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestAskReadsAtProductionSize explains the SQL from the route stages, not another version
// of the reads. Statements that yield arguments for the next stage are explained before the
// untimed read that obtains those arguments. The bare and threaded forms share measurements
// up to the point where their statements or page sizes differ.
// CI leaves DISPATCH_BENCH_DATABASE_URL unset, so the test skips there
// (database-skips.sh's EXPECTED_SKIPS names it).
//
//nolint:paralleltest // it times statement planning and execution on the database openReadSize opens; another test could compete for CPU and PostgreSQL's shared buffers.
func TestAskReadsAtProductionSize(t *testing.T) {
	b := openReadSize(t)
	askIDs := b.ids("ask subjects", `
		with recursive replies(ask_id, id) as (
			select ask_id, id from comments where ask_id is not null
			union select r.ask_id, c.id from replies r join comments c on c.reply_to = r.id
		), scores as (
			select 'replies' as metric, ask_id::text as id, count(*) as n from replies group by ask_id
			union all
			select 'rewordings', payload->>'id', count(*) from events
			where type = 'ask.edited' group by payload->>'id'
			union all
			select 'answers', id, count(*) from (`+
		answerEventsQuery(`e.payload->>'id' as id`, `events e`, `true`)+`
			) answers group by id
			union all
			select 'backlinks', to_id, count(*) from graph_edges
			where to_kind = 'ask' and not (kind = any($1)) group by to_id
		), ranked as (
			select s.id, row_number() over (partition by metric order by n desc, md5(s.id), s.id) as rank
			from scores s join asks a on a.id::text = s.id
		), heavy as (select distinct id from ranked where rank <= 20), sampled as (
			select id::text from asks where id::text not in (select id from heavy) order by md5(id::text), id limit 200
		)
		select id from (select 0 as cohort, id from heavy union all select 1, id from sampled) s
		order by cohort, md5(id), id`, refs.AskBacklinkExclusions)
	issueKeys := b.ids("issue ask-list subjects", `
		with heavy as (
			select issue_key as id from asks where issue_key is not null group by issue_key
			order by count(*) desc, md5(issue_key), issue_key limit 20
		), sampled as (
			select key as id from issues where key not in (select id from heavy) order by md5(key), key limit 200
		)
		select id from (select 0 as cohort, id from heavy union all select 1, id from sampled) s
		order by cohort, md5(id), id`)
	commentIDs := b.ids("comment thread subjects", `
		with recursive threads(root, id) as (
			select id, id from comments where reply_to is null
			union select t.root, c.id from threads t join comments c on c.reply_to = t.id
		), heavy as (
			select root as id from threads group by root having count(*) > 1
			order by count(*) desc, md5(root::text), root limit 20
		), sampled as (
			select id from comments where reply_to is null and id not in (select id from heavy)
			order by md5(id::text), id limit 200
		)
		select id::text from (select 0 as cohort, id from heavy union all select 1, id from sampled) s
		order by cohort, md5(id::text), id`)
	const inboxSize = 158
	open := b.ids("open Inbox asks", `select a.id::text `+inboxsql.AskReadFrom+`
		where `+askStateCondition("open", true)+` order by md5(a.id::text), a.id limit $1`, inboxSize)
	var project string
	if err := b.conn.QueryRow(t.Context(), `select coalesce(i.project_key, ar.project_key) `+inboxsql.AskReadFrom+`
		where `+askStateCondition("open", true)+` and coalesce(i.project_key, ar.project_key) is not null
		group by 1 order by abs(count(*) - $1::bigint), 1 limit 1`, inboxSize).Scan(&project); err != nil {
		t.Fatalf("find the Inbox project nearest %d open asks: %v", inboxSize, err)
	}
	if len(askIDs) == 0 || len(issueKeys) == 0 || len(commentIDs) == 0 || len(open) == 0 {
		t.Fatalf("need a seed with asks, issues, comment threads and open asks; found %d, %d, %d and %d", len(askIDs), len(issueKeys), len(commentIDs), len(open))
	}
	for _, id := range askIDs {
		for _, reader := range readSizeReaders {
			b.singleAsk(askSizeCall{singleAskRoute, id, reader.name, reader.actor})
		}
	}
	for _, key := range issueKeys {
		for _, reader := range readSizeReaders {
			b.issueAskLists(askSizeCall{issueAsksRoute, key, reader.name, reader.actor})
		}
	}
	for _, reader := range readSizeReaders {
		b.inboxReads(askSizeCall{inboxRoute, project, reader.name, reader.actor}, open)
		b.personalReplies(askSizeCall{myRepliesRoute, reader.actor.ID, reader.name, reader.actor})
	}
	for _, id := range commentIDs {
		for _, reader := range readSizeReaders {
			b.commentThread(askSizeCall{v1CommentRoute, id, reader.name, reader.actor})
		}
	}
	b.finish()
}

type askSizeCall struct {
	route, subject, reader string
	who                    model.Actor
}

func (b *readSize) stage(call askSizeCall, name, sql string, args ...any) {
	b.t.Helper()
	b.measure(call.route, call.subject, call.reader, name, sql, args...)
}

func (b *readSize) ids(what, sql string, args ...any) []string {
	b.t.Helper()
	rows, err := b.conn.Query(b.t.Context(), sql, args...)
	if err != nil {
		b.t.Fatalf("read %s: %v", what, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		b.t.Fatalf("read %s: %v", what, err)
	}
	return values
}

func (b *readSize) singleAsk(call askSizeCall) {
	ctx := b.t.Context()
	id := call.subject
	ids := []string{id}
	b.stage(call, "askRowStatement", askRowStatement(ctx), id)
	b.askCountsAndParts(call, ids)
	sql := fmt.Sprintf(replyChainQuery, "ask_id")
	b.stage(call, "replyChainQuery(ask_id)", sql, id)
	b.stage(call, "askEditsAndRewriteStatement", askEditsAndRewriteStatement, id)
	b.stage(call, "askAnswersStatement", askAnswersStatement(ctx), ids)
	var followers pgx.Batch
	asks.QueueFollowers(&followers, id, nil)
	q := followers.QueuedQueries[0]
	b.stage(call, "asks.FollowersQuery", q.SQL, q.Arguments...)
	b.stage(call, "inboxsql.AskReaches", inboxsql.AskReaches, ids)
	b.replySides(call, b.replyRows(sql, false, id))

	call.route = v2AskRoute
	read := askV2Read{order: "a.id"}
	read.where("a.id = " + read.argument(id))
	sql, args := askV2RowsQuery(read, nil)
	b.stage(call, "askV2RowsQuery(by id)", sql, args...)
}

func (b *readSize) issueAskLists(call askSizeCall) {
	key := call.subject
	b.stage(call, "listIssueAsksQueryAll", listIssueAsksQueryAll, key)
	ids := b.ids("the issue's ask IDs", `select id::text from asks where issue_key = $1 order by created_at, id`, key)
	b.askDetails(call, ids)
	call.route = issueAsksRoute + "?thread=1"
	b.listedAskThreads(call, ids, true)

	call.route = issueAsksRoute + "?thread=1&order=activity"
	page, err := parseThreadPage(url.Values{"order": {"activity"}})
	if err != nil {
		b.t.Fatal(err)
	}
	b.stage(call, "askThreadPageQueryAll", askThreadPageQueryAll, page.args(key)...)
	selected, err := selectThreads(b.t.Context(), b.conn, askThreadPageQueryAll, page.args(key)...)
	if err != nil {
		b.t.Fatalf("read activity page of %s: %v", key, err)
	}
	if ids := selected.ids(); len(ids) > 0 {
		b.stage(call, "askThreadRowsQuery", askThreadRowsQuery, ids)
		b.askDetails(call, ids)
		b.listedAskThreads(call, ids, true)
	}

	call.route = v2IssueAsksRoute
	b.stage(call, "issueHeldV2Query", issueHeldV2Query, key)
	read := askV2Read{order: "a.created_at, a.id"}
	read.where("a.issue_key = " + read.argument(key))
	b.stage(call, "askV2Read.ownerCountQuery(issue)", read.ownerCountQuery(), read.arguments...)
	_, fallback, _ := v2AskList.limits()
	for _, form := range []struct {
		thread bool
		limit  int
	}{{false, fallback}, {true, includedPageDefault(v2AskList)}} {
		call.route = v2IssueAsksRoute
		if form.thread {
			call.route += "?include=thread"
		}
		ids := b.v2AskPage(call, "issue", read, form.limit)
		b.askDetails(call, ids)
		if form.thread {
			b.listedAskThreads(call, ids, true)
		}
	}
}

func (b *readSize) v2AskPage(call askSizeCall, form string, read askV2Read, limit int) []string {
	b.t.Helper()
	page := pageQuery{Limit: limit}
	sql, args := askV2RowsQuery(read, &page)
	b.stage(call, "askV2RowsQuery("+form+")", sql, args...)
	rows, err := (&server{}).askV2Rows(b.t.Context(), b.conn, read, &page)
	if err != nil {
		b.t.Fatalf("read %s ask page of %s: %v", form, call.subject, err)
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

func (b *readSize) askDetails(call askSizeCall, ids []string) {
	if len(ids) == 0 {
		return // No detail stage until the row read has drawn an ask.
	}
	var batch pgx.Batch
	events.QueueOpenedEventIDs(b.t.Context(), &batch, ids, nil)
	q := batch.QueuedQueries[0]
	b.stage(call, "openedEventIDsStatement", q.SQL, q.Arguments...)
	b.askCountsAndParts(call, ids)
	b.stage(call, "inboxsql.AskRewrites", inboxsql.AskRewrites, ids, intervalOf(askRewriteBound()))
}

func (b *readSize) askCountsAndParts(call askSizeCall, ids []string) {
	var batch pgx.Batch
	if err := refs.QueueAskBacklinkCounts(b.t.Context(), &batch, call.who, ids, nil); err != nil {
		b.t.Fatal(err)
	}
	refs.QueueAskPartRows(&batch, ids)
	// The count's statement_timeout save, set and restore around it read no table and take no
	// argument; the count and the part rows are the statements with arguments, in that order.
	read := slices.DeleteFunc(slices.Clone(batch.QueuedQueries), func(q *pgx.QueuedQuery) bool { return len(q.Arguments) == 0 })
	for i, name := range []string{"refs.QueueAskBacklinkCounts", "refs.AskPartRowsStatement"} {
		q := read[i]
		b.stage(call, name, q.SQL, q.Arguments...)
	}
}

func (b *readSize) listedAskThreads(call askSizeCall, ids []string, answers bool) {
	if len(ids) == 0 {
		return
	}
	ctx := b.t.Context()
	b.stage(call, "inboxsql.AskReplyChains", inboxsql.AskReplyChains, ids)
	b.stage(call, "inboxsql.AskEdits", inboxsql.AskEdits(ctx), ids)
	b.stage(call, "inboxsql.AskFollowers", inboxsql.AskFollowers, ids)
	b.stage(call, "inboxsql.AskReaches", inboxsql.AskReaches, ids)
	if answers {
		b.stage(call, "askAnswersStatement", askAnswersStatement(ctx), ids)
	}
	b.replySides(call, b.replyRows(inboxsql.AskReplyChains, true, ids))
}

func (b *readSize) replyRows(sql string, listed bool, arg any) []model.Comment {
	b.t.Helper()
	rows, err := b.conn.Query(b.t.Context(), sql, arg)
	if err != nil {
		b.t.Fatalf("read reply rows: %v", err)
	}
	replies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) {
		if listed {
			var askID string
			return scanComment(row, &askID)
		}
		return scanComment(row)
	})
	if err != nil {
		b.t.Fatalf("scan reply rows: %v", err)
	}
	return replies
}

func (b *readSize) replySides(call askSizeCall, replies []model.Comment) {
	if len(replies) == 0 {
		return
	}
	ids := make([]string, len(replies))
	blocks := map[refs.ItemKind][]string{refs.ItemAsk: {}, refs.ItemComment: {}}
	for i, reply := range replies {
		ids[i] = reply.ID
		if reply.RepliesToBlock != nil {
			owner := replyBlockOwner(*reply.RepliesToBlock)
			blocks[owner] = append(blocks[owner], reply.ID)
		}
	}
	b.stage(call, "inboxsql.CommentSideTablesAtCut", inboxsql.CommentSideTablesAtCut, ids, (*time.Time)(nil))
	var batch pgx.Batch
	for _, kind := range []refs.ItemKind{refs.ItemAsk, refs.ItemComment} {
		if err := refs.QueueReplyBlocks(&batch, call.who, kind, blocks[kind], nil, nil); err != nil {
			b.t.Fatal(err)
		}
		q := batch.QueuedQueries[batch.Len()-1]
		b.stage(call, "refs.ReplyBlocksStatement("+string(kind)+")", q.SQL, q.Arguments...)
	}
}

// credential is call.who's credential argument as a request binds it (requestCredentialArgument),
// a credential that lists no project.
func (b *readSize) credential(call askSizeCall) []byte {
	b.t.Helper()
	who := call.who
	who.Credential = &model.Credential{}
	credential, err := access.CredentialArgument(who)
	if err != nil {
		b.t.Fatalf("bind the credential of %s: %v", call.reader, err)
	}
	return credential
}

func (b *readSize) inboxReads(call askSizeCall, open []string) {
	login := model.CanonicalLogin(call.who.ID)
	credential := b.credential(call)
	b.stage(call, "inboxRowsQuery", inboxRowsQuery(false), call.subject, "", "", string(credential), login)
	if call.reader == "person" {
		filtered := call
		filtered.route += "?assignee=me"
		b.stage(filtered, "inboxRowsQuery", inboxRowsQuery(false), call.subject, "login", login, string(credential), login)
	}
	// The census size is independent of the selected project's exact count. A small smoke
	// seed uses all its open asks; a production-size seed supplies all 158.
	call.subject = fmt.Sprintf("%d sampled open asks", len(open))
	b.askDetails(call, open)
	b.listedAskThreads(call, open, false)
	// The Inbox reads the approval gates of its rows' issues in the same stage.
	keys := b.ids("the open asks' issues",
		`select distinct issue_key from asks where id = any($1::uuid[]) and issue_key is not null`, open)
	var gates pgx.Batch
	queueApprovalGates(b.t.Context(), &gates, keys)
	gateNames := map[string]string{
		inboxsql.GateReviews: "inboxsql.GateReviews", inboxsql.GateOpenAsks: "inboxsql.GateOpenAsks",
		inboxsql.GateVersions: "inboxsql.GateVersions",
	}
	for _, q := range gates.QueuedQueries {
		name, named := gateNames[q.SQL]
		if !named {
			b.t.Fatalf("the Inbox's gate queued a statement this test does not name: %s", q.SQL)
		}
		b.stage(call, name, q.SQL, q.Arguments...)
	}
	// The roster is optional and shared by all threads. Bind a cold server's empty cached stamp.
	b.stage(call, "routeRosterQuery", routeRosterQuery, (*time.Time)(nil))

	for _, mode := range []string{"all", "me"} {
		if mode == "me" && call.reader != "person" {
			continue // waiting_on=me requires the person scope.
		}
		call.route = v2AsksRoute + "?state=open&include=thread"
		call.subject = "first page"
		read := askV2Read{order: askListOrder(querySort{})}
		read.where(askStateCondition("open", true))
		if mode == "me" {
			call.route += "&waiting_on=me"
			read.where(inboxsql.AskedOfPersonExpression + " = " + read.argument(call.who.ID))
		}
		read.where(inboxsql.InboxAskVisible(access.ResolveArgumentSQL(read.argument(string(credential)))))
		b.stage(call, "askSnapshotV2Query", askSnapshotV2Query)
		b.stage(call, "askV2Read.countsQuery("+mode+")", read.countsQuery(), read.arguments...)
		ids := b.v2AskPage(call, mode, read, includedPageDefault(v2AskList))
		b.askDetails(call, ids)
		b.listedAskThreads(call, ids, true)
	}
}

func (b *readSize) commentThread(call askSizeCall) {
	id := call.subject
	b.stage(call, "commentRowQuery", commentRowQuery, id)
	b.stage(call, "commentThreadRepliesQuery", commentThreadRepliesQuery, id)
	root, err := scanComment(b.conn.QueryRow(b.t.Context(), commentRowQuery, id))
	if err != nil {
		b.t.Fatalf("read comment %s: %v", id, err)
	}
	b.replySides(call, append([]model.Comment{root}, b.replyRows(commentThreadRepliesQuery, false, id)...))

	call.route = v2CommentRoute + "?include=blocks"
	kind := refs.ItemComment
	b.stage(call, "itemBlockRowsQueries(comment)", itemBlockRowsQueries[kind], id)
	capture := new(referenceLoadCapture)
	if _, _, err := refs.Node(b.t.Context(), capture, call.who, string(kind), id, false); err != nil {
		b.t.Fatalf("get the comment node loader: %v", err)
	}
	if len(capture.loads) != 1 {
		b.t.Fatalf("get the comment node loader: got %d statements, want 1", len(capture.loads))
	}
	q := capture.loads[0]
	b.stage(call, "refs.loadCommentNodes", q.SQL, q.Args...)
	var batch pgx.Batch
	refs.QueueBlockEmbeddingStates(&batch, kind.WindowKind(), kind.WindowOwnerKey(id), nil)
	embedding := batch.QueuedQueries[0]
	b.stage(call, "refs.BlockEmbeddingStatesQuery", embedding.SQL, embedding.Arguments...)
}

// Personal reads normally require a person. The statement benchmark also binds a session
// and nobody as the negative controls, which have no personal rows in the seed.
func (b *readSize) personalReplies(call askSizeCall) {
	s := &server{}
	ctx := b.t.Context()
	b.stage(call, "clock", selectNowQuery)
	who := call.who
	who.Credential = &model.Credential{}
	viewer, err := access.Resolve(ctx, b.conn, who)
	if err != nil {
		b.t.Fatalf("resolve what %s sees: %v", call.reader, err)
	}
	countArgs := []any{model.CanonicalLogin(call.who.ID), "", (*string)(nil), access.VisibilityArgument(viewer)}
	b.stage(call, "myRepliesCountQuery", myRepliesCountQuery, countArgs...)
	// The unpaged v1 form binds a NULL limit; the paged v1 and v2 forms bind 50 (offset 0).
	b.stage(call, "myRepliesPageQuery", myRepliesPageQuery, myRepliesPageArgs(countArgs, nil, nil)...)
	reach := 50
	call.route += "?kind=reply,agent&limit=50"
	replyArgs := myRepliesPageArgs(countArgs, &reach, nil)
	b.stage(call, "myRepliesPageQuery", myRepliesPageQuery, replyArgs...)
	replyRows, err := b.conn.Query(ctx, myRepliesPageQuery, replyArgs...)
	if err != nil {
		b.t.Fatalf("query personal replies for %s: %v", call.reader, err)
	}
	rows, answered, err := s.scanMyReplyRows(replyRows)
	replyRows.Close()
	if err != nil {
		b.t.Fatalf("read personal replies for %s: %v", call.reader, err)
	}
	args := myRepliesPageArgs(unreadDirectRepliesArgs(call.who.ID, nil), &reach, nil)
	agentQuery := myAgentPageQuery(myRepliesStateUnread, nil, true)
	b.stage(call, "myAgentPageQuery", agentQuery, args...)
	agentRows, err := b.conn.Query(ctx, agentQuery, args...)
	if err != nil {
		b.t.Fatalf("query agent replies for %s: %v", call.reader, err)
	}
	agent, _, err := s.scanMyAgentRows(agentRows, true)
	agentRows.Close()
	if err != nil {
		b.t.Fatalf("read agent replies for %s: %v", call.reader, err)
	}
	rows = append(rows, agent...)
	slices.SortFunc(rows, func(left, right displaymodel.MyReplyRow) int {
		return cmp.Or(right.Reply.CreatedAt.Compare(left.Reply.CreatedAt), cmp.Compare(right.ThreadID, left.ThreadID))
	})
	page := rows[:min(reach, len(rows))]
	var batch pgx.Batch
	queueMyReplyPageDetails(ctx, &batch, page, answered, false, s.deps.Origins)
	for _, q := range batch.QueuedQueries {
		if len(q.Arguments[0].([]string)) == 0 {
			continue
		}
		switch q.SQL {
		case inboxsql.MyReplyAnswers:
			b.stage(call, "inboxsql.MyReplyAnswers", q.SQL, q.Arguments...)
		case delivery.ResolveSessionTitlesQuery:
			b.stage(call, "resolveSessionTitlesQuery", q.SQL, q.Arguments...)
		default:
			b.t.Fatalf("the page's second stage queued a statement this test does not name: %s", q.SQL)
		}
	}
}
