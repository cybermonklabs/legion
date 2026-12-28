package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	threadScaleIssueThreads    = 250
	threadScaleDocumentThreads = 12
	threadScaleGrowth          = 10
	threadScaleRowsPerThread   = 4
	threadScaleReader          = "alice"
	threadScaleThreadsPerWrite = 5
	threadScaleWriters         = 6
)

const threadScaleSlack = 32

const threadScaleControlGrowth = 4

var threadScaleTables = []string{"comments", "comment_mentions", "comment_deliveries", "messages", "message_deliveries"}

type threadScaleShape struct {
	handler         http.Handler
	database        *store.Store
	trace           *dismissedScaleTrace
	issue           string
	document        string
	issueThreads    int
	documentThreads int
}

type threadScaleSize struct {
	name            string
	issueThreads    int
	documentThreads int
}

type threadScaleRead struct {
	name   string
	target string
	answer func(t *testing.T, name string, response *httptest.ResponseRecorder, size threadScaleSize)
}

type threadScaleCounted struct {
	sql     string
	tables  []string
	held    bool
	custom  speedWork
	generic speedWork
	plan    string
}

type threadScaleTree struct {
	root    string
	b       string
	replies []string
	underB  []string
}

func TestAThreadReadStaysFlatAsItsOwnersOtherThreadsGrowTenfold(t *testing.T) {
	t.Parallel()
	shape := seedThreadScaleShape(t)
	issueThread := seedThreadScaleTree(t, shape, shape.commentOnIssue(t))
	documentThread := seedThreadScaleTree(t, shape, shape.commentOnDocument(t))
	conversation, conversationReplies := seedThreadScaleConversation(t, shape)

	reads := []threadScaleRead{
		{"the issue thread's root", "/api/v1/comments/" + issueThread.root,
			threadScaleMembers(issueThread.root, issueThread.replies)},
		{"the issue thread's reply B an older build stored", "/api/v1/comments/" + issueThread.b,
			threadScaleMembers(issueThread.b, issueThread.underB)},
		{"the document thread's root", "/api/v1/comments/" + documentThread.root,
			threadScaleMembers(documentThread.root, documentThread.replies)},
		{"the document thread's reply B an older build stored", "/api/v1/comments/" + documentThread.b,
			threadScaleMembers(documentThread.b, documentThread.underB)},
		{"the issue message thread", "/api/v1/issues/" + shape.issue + "/messages/" + conversation,
			threadScaleMembers(conversation, conversationReplies)},
	}
	control := threadScaleRead{"the issue's whole comment list", "/api/v1/issues/" + shape.issue + "/comments",
		threadScaleListed(1 + len(issueThread.replies))}

	sizes := []threadScaleSize{
		{"the base", threadScaleIssueThreads, threadScaleDocumentThreads},
		{"ten times the history", threadScaleGrowth * threadScaleIssueThreads, threadScaleGrowth * threadScaleDocumentThreads},
	}
	measured := append(slices.Clone(reads), control)
	counted := map[string][][]threadScaleCounted{}
	for _, size := range sizes {
		shape.grow(t, size)
		sent := make([][]dismissedScaleSent, len(measured))
		for index, read := range measured {
			sent[index] = sendThreadScaleRead(t, shape, read, size)
			if read.name != control.name {
				checkThreadScaleTrees(t, shape.handler, read, size)
			}
		}
		// The reads write nothing, so each read's statements count the same once every read is sent.
		works := make([][]threadScaleCounted, len(measured))
		if !t.Run("count at "+size.name, func(t *testing.T) {
			for index, read := range measured {
				t.Run(read.name, func(t *testing.T) {
					t.Parallel()
					works[index] = countThreadScaleRead(t, shape, read, size, sent[index])
				})
			}
		}) {
			t.FailNow()
		}
		for index, read := range measured {
			counted[read.name] = append(counted[read.name], works[index])
		}
	}

	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			holdThreadScaleRead(t, counted[read.name][0], counted[read.name][1])
		})
	}
	t.Run(control.name, func(t *testing.T) {
		holdThreadScaleControl(t, counted[control.name][0], counted[control.name][1])
	})
}

func seedThreadScaleShape(t *testing.T) *threadScaleShape {
	t.Helper()
	trace := &dismissedScaleTrace{}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: trace})
	issue := createInteractionIssue(t, handler, "THREADS", "A thread among many", "A spec")
	document := createProjectDocument(t, handler, "THREADS", "Runbook", "# Runbook\n\nStep one.\n")
	return &threadScaleShape{handler: handler, database: database, trace: trace, issue: issue.Key, document: document.ID}
}

func (shape *threadScaleShape) commentOnIssue(t *testing.T) func(body, replyTo, login string) model.Comment {
	return func(body, replyTo, login string) model.Comment {
		t.Helper()
		return createThreadComment(t, shape.handler, shape.issue, threadScaleInput(body, replyTo), login)
	}
}

func (shape *threadScaleShape) commentOnDocument(t *testing.T) func(body, replyTo, login string) model.Comment {
	return func(body, replyTo, login string) model.Comment {
		t.Helper()
		response := dispatchRequest(t, shape.handler, http.MethodPost, "/api/v1/artifacts/"+shape.document+"/comments",
			threadScaleInput(body, replyTo), login)
		if response.Code != http.StatusCreated {
			t.Fatalf("comment on the document as %s: status=%d body=%s", login, response.Code, response.Body.String())
		}
		return decodeBody[model.Comment](t, response)
	}
}

func threadScaleInput(body, replyTo string) map[string]any {
	input := map[string]any{"body": body}
	if replyTo != "" {
		input["reply_to"] = replyTo
	}
	return input
}

func seedThreadScaleTree(t *testing.T, shape *threadScaleShape, post func(body, replyTo, login string) model.Comment) threadScaleTree {
	t.Helper()
	root := post("The thread the Inbox opens.", "", "alice")
	first := post("A first answer.", root.ID, "bob")
	second := post("An answer to the first answer.", first.ID, "alice")
	b := threadScaleOlderReply(t, shape, root.ID, root.ID, "B, as an older build stored it.", "carol", 1)
	c := threadScaleOlderReply(t, shape, root.ID, b, "C, an answer to B.", "dana", 2)
	e := threadScaleOlderReply(t, shape, root.ID, root.ID, "E, another branch an older build stored.", "erin", 3)
	f := threadScaleOlderReply(t, shape, root.ID, e, "F, an answer to E.", "carol", 4)
	d := post("D, today's answer to B.", b, "bob")
	g := post("G, today's answer to C.", c, "alice")
	for _, climbed := range []struct {
		what    string
		reply   model.Comment
		answers string
	}{{"the answer to the first answer", second, first.ID}, {"D", d, b}, {"G", g, c}} {
		reply := climbed.reply
		if reply.ReplyTo == nil || *reply.ReplyTo != root.ID || reply.Answers == nil || *reply.Answers != climbed.answers {
			t.Fatalf("%s stored reply_to %v and answers %v, want the root %s and %s: the seed is not the thread the reads are checked against",
				climbed.what, reply.ReplyTo, reply.Answers, root.ID, climbed.answers)
		}
	}
	return threadScaleTree{
		root: root.ID, b: b,
		replies: []string{first.ID, second.ID, b, c, d.ID, e, f, g.ID},
		underB:  []string{c, d.ID, g.ID},
	}
}

func threadScaleOlderReply(t *testing.T, shape *threadScaleShape, root, replyTo, body, login string, moment int) string {
	t.Helper()
	var id string
	if err := shape.database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, artifact_id, author, body, reply_to, created_at)
		select issue_key, artifact_id, jsonb_build_object('kind', 'user', 'id', $3::text), $4::text, $2::uuid,
		       created_at + $5::int * interval '1 millisecond'
		from comments where id = $1::uuid
		returning id::text
	`, root, replyTo, login, body, moment).Scan(&id); err != nil {
		t.Fatalf("store %q as an older build stored it: %v", body, err)
	}
	return id
}

func seedThreadScaleConversation(t *testing.T, shape *threadScaleShape) (string, []string) {
	t.Helper()
	post := func(body, inReplyTo, login string) string {
		input := map[string]any{"body": body}
		if inReplyTo != "" {
			input["in_reply_to"] = inReplyTo
		}
		return createIssueMessage(t, shape.handler, shape.issue, input, login).ID
	}
	root := post("The conversation the Inbox opens.", "", "alice")
	first := post("A reply.", root, "bob")
	nested := post("A reply to the reply.", first, "alice")
	beside := post("Another reply to the conversation.", root, "carol")
	return root, []string{first, nested, beside}
}

type threadScaleWrite struct {
	what, statement string
	from, to        int
	written         int64
	err             error
}

func (shape *threadScaleShape) grow(t *testing.T, size threadScaleSize) {
	t.Helper()
	ctx := context.Background()
	// The watermark trigger bumps the issue's one comment_watermarks row for each comment, and each bump
	// leaves a version of that row the later bumps pass over: the issue's thousands of comments made the
	// writes quadratic. The bumps are counted here and added to the row once.
	if _, err := shape.database.Pool.Exec(ctx, "alter table comments disable trigger comments_watermark"); err != nil {
		t.Fatalf("hold the comment watermark trigger: %v", err)
	}
	writes := []*threadScaleWrite{}
	for _, seed := range []struct{ what, statement string }{
		{"comment threads", threadScaleIssueComments},
		{"message threads", threadScaleIssueMessages},
	} {
		for first := shape.issueThreads + 1; first <= size.issueThreads; first += threadScaleThreadsPerWrite {
			writes = append(writes, &threadScaleWrite{what: seed.what, statement: seed.statement,
				from: first, to: min(first+threadScaleThreadsPerWrite-1, size.issueThreads)})
		}
	}
	var next atomic.Int64
	var writers sync.WaitGroup
	for range threadScaleWriters {
		writers.Go(func() {
			for at := next.Add(1) - 1; at < int64(len(writes)); at = next.Add(1) - 1 {
				write := writes[at]
				write.err = shape.database.Pool.QueryRow(ctx, write.statement, shape.issue, write.from, write.to).Scan(&write.written)
			}
		})
	}
	writers.Wait()
	if _, err := shape.database.Pool.Exec(ctx, "alter table comments enable trigger comments_watermark"); err != nil {
		t.Fatalf("restore the comment watermark trigger: %v", err)
	}
	var comments int64
	for _, write := range writes {
		if write.err != nil {
			t.Fatalf("write the issue's other %s %d to %d: %v", write.what, write.from, write.to, write.err)
		}
		if want := int64(threadScaleRowsPerThread * (write.to - write.from + 1)); write.written != want {
			t.Fatalf("wrote %d rows of the issue's other %s %d to %d, want %d", write.written, write.what, write.from, write.to, want)
		}
		if write.statement == threadScaleIssueComments {
			comments += write.written
		}
	}
	bumped, err := shape.database.Pool.Exec(ctx, `
		update comment_watermarks set seq = seq + $2 where issue_key = $1`, shape.issue, comments)
	if err != nil || bumped.RowsAffected() != 1 {
		t.Fatalf("add the issue's %d new comments to its watermark: %d rows, %v", comments, bumped.RowsAffected(), err)
	}
	// Each post moves the document's and the project's last_seq. Beside an open transaction the
	// versions it leaves could not be pruned, and the artifacts table the issue's reads scan would
	// grow pages the base did not have.
	t.Logf("DIAG %s before the posts: %s; holders %s", size.name, threadScaleArtifacts(shape), threadScaleHolders(shape))
	post := shape.commentOnDocument(t)
	authors := []string{"bob", "carol", "dana", "erin"}
	for g := shape.documentThreads + 1; g <= size.documentThreads; g++ {
		root := post(fmt.Sprintf("Remark %d on the runbook.", g), "", authors[g%len(authors)])
		answer := post(fmt.Sprintf("An answer to remark %d.", g), root.ID, authors[(g+1)%len(authors)])
		post(fmt.Sprintf("An answer to that answer on remark %d.", g), answer.ID, authors[(g+2)%len(authors)])
		if holders := threadScaleHolders(shape); holders != "" {
			t.Logf("DIAG %s post %d: holders %s", size.name, g, holders)
		}
	}
	t.Logf("DIAG %s before vacuum: %s; holders %s", size.name, threadScaleArtifacts(shape), threadScaleHolders(shape))
	shape.issueThreads, shape.documentThreads = size.issueThreads, size.documentThreads
	if _, err := shape.database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("analyze at %s: %v", size.name, err)
	}
	t.Logf("DIAG %s after vacuum: %s; holders %s", size.name, threadScaleArtifacts(shape), threadScaleHolders(shape))
}

func threadScaleHolders(shape *threadScaleShape) string {
	rows, err := shape.database.Pool.Query(context.Background(), `
		select coalesce(backend_type, ''), coalesce(state, ''), coalesce(wait_event, ''),
		       coalesce(age(backend_xmin), -1), coalesce(extract(epoch from clock_timestamp() - xact_start), -1)::float8,
		       left(regexp_replace(coalesce(query, ''), '\s+', ' ', 'g'), 100)
		from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid()
		  and (backend_xmin is not null or backend_xid is not null)`)
	if err != nil {
		return "error " + err.Error()
	}
	defer rows.Close()
	held := []string{}
	for rows.Next() {
		var kind, state, wait, query string
		var age int32
		var open float64
		if err := rows.Scan(&kind, &state, &wait, &age, &open, &query); err != nil {
			return "error " + err.Error()
		}
		held = append(held, fmt.Sprintf("[%s|%s|%s|xmin-age=%d|open=%.2fs|%s]", kind, state, wait, age, open, query))
	}
	if err := rows.Err(); err != nil {
		return "error " + err.Error()
	}
	return strings.Join(held, " ")
}

func threadScaleArtifacts(shape *threadScaleShape) string {
	var pages, dead, live int64
	var ctids string
	if err := shape.database.Pool.QueryRow(context.Background(), `
		select pg_relation_size('artifacts') / 8192,
		       (select coalesce(string_agg(ctid::text, ' '), '') from artifacts),
		       coalesce((select n_dead_tup from pg_stat_user_tables where schemaname = 'public' and relname = 'artifacts'), -1),
		       coalesce((select n_live_tup from pg_stat_user_tables where schemaname = 'public' and relname = 'artifacts'), -1)`,
	).Scan(&pages, &ctids, &dead, &live); err != nil {
		return "error " + err.Error()
	}
	return fmt.Sprintf("artifacts pages=%d ctids=[%s] dead=%d live=%d", pages, ctids, dead, live)
}

const threadScaleIssueComments = `
	with roots as (
		insert into comments (issue_key, author, body, created_at)
		select $1, jsonb_build_object('kind', 'user', 'id', 'reader-' || g % 7), 'Another thread, ' || g || '.',
		       now() - (g + 60) * interval '1 minute'
		from generate_series($2::int, $3::int) g
		returning id, created_at
	), answered as (
		insert into comments (issue_key, author, body, reply_to, answers, created_at)
		select $1, '{"kind": "user", "id": "reader-a"}'::jsonb, 'An answer.', id, id, created_at + interval '1 second'
		from roots
		returning id, reply_to, created_at
	), nested as (
		insert into comments (issue_key, author, body, reply_to, answers, created_at)
		select $1, '{"kind": "user", "id": "reader-b"}'::jsonb, 'An answer to the answer.', reply_to, id, created_at + interval '1 second'
		from answered
		returning id, created_at
	), older as (
		insert into comments (issue_key, author, body, reply_to, created_at)
		select $1, '{"kind": "user", "id": "reader-c"}'::jsonb, 'An answer an older build stored.', id, created_at + interval '1 second'
		from nested
		returning id
	)
	select (select count(*) from roots) + (select count(*) from answered) + (select count(*) from nested) + (select count(*) from older)`

const threadScaleIssueMessages = `
	with roots as (
		insert into messages (issue_key, author, body, created_at)
		select $1, jsonb_build_object('kind', 'user', 'id', 'reader-' || g % 7), 'Another conversation, ' || g || '.',
		       now() - (g + 60) * interval '1 minute'
		from generate_series($2::int, $3::int) g
		returning id, created_at
	), replied as (
		insert into messages (issue_key, author, body, in_reply_to, created_at)
		select $1, '{"kind": "user", "id": "reader-a"}'::jsonb, 'A reply.', id, created_at + interval '1 second'
		from roots
		returning id, in_reply_to, created_at
	), nested as (
		insert into messages (issue_key, author, body, in_reply_to, created_at)
		select $1, '{"kind": "user", "id": "reader-b"}'::jsonb, 'A reply to the reply.', id, created_at + interval '1 second'
		from replied
		returning id
	), beside as (
		insert into messages (issue_key, author, body, in_reply_to, created_at)
		select $1, '{"kind": "user", "id": "reader-c"}'::jsonb, 'Another reply.', in_reply_to, created_at + interval '2 seconds'
		from replied
		returning id
	)
	select (select count(*) from roots) + (select count(*) from replied) + (select count(*) from nested) + (select count(*) from beside)`

type threadScalePost struct {
	ID       string          `json:"id"`
	Body     string          `json:"body"`
	BodyTree json.RawMessage `json:"body_tree"`
}

type threadScaleThread struct {
	Comment *threadScalePost  `json:"comment"`
	Message *threadScalePost  `json:"message"`
	Replies []threadScalePost `json:"replies"`
}

func threadScaleMembers(selected string, replies []string) func(*testing.T, string, *httptest.ResponseRecorder, threadScaleSize) {
	want := slices.Clone(replies)
	slices.Sort(want)
	return func(t *testing.T, name string, response *httptest.ResponseRecorder, size threadScaleSize) {
		t.Helper()
		answer := decodeBody[threadScaleThread](t, response)
		got := ""
		switch {
		case answer.Comment != nil:
			got = answer.Comment.ID
		case answer.Message != nil:
			got = answer.Message.ID
		}
		ids := make([]string, 0, len(answer.Replies))
		for _, reply := range answer.Replies {
			ids = append(ids, reply.ID)
		}
		slices.Sort(ids)
		if got != selected || !slices.Equal(ids, want) {
			t.Errorf("%s at %s answered %q with replies %v, want %q with exactly %v", name, size.name, got, ids, selected, want)
		}
	}
}

func checkThreadScaleTrees(t *testing.T, handler http.Handler, read threadScaleRead, size threadScaleSize) {
	t.Helper()
	response := treesRequest(t, handler, read.target, true)
	read.answer(t, read.name+" with display trees", response, size)
	requireThreadScaleTrees(t, read.name, size, decodeBody[threadScaleThread](t, response))
}

func requireThreadScaleTrees(t *testing.T, name string, size threadScaleSize, answer threadScaleThread) {
	t.Helper()
	selected := answer.Comment
	if selected == nil {
		selected = answer.Message
	}
	if selected == nil {
		t.Fatalf("%s at %s with display trees answered no selected post", name, size.name)
	}
	for _, post := range append(answer.Replies, *selected) {
		if post.Body != "" && (len(post.BodyTree) == 0 || string(post.BodyTree) == "null") {
			t.Errorf("%s at %s with display trees: post %s carries no body_tree", name, size.name, post.ID)
		}
	}
}

func threadScaleListed(selected int) func(*testing.T, string, *httptest.ResponseRecorder, threadScaleSize) {
	return func(t *testing.T, name string, response *httptest.ResponseRecorder, size threadScaleSize) {
		t.Helper()
		listed := decodeBody[[]threadScalePost](t, response)
		if want := selected + threadScaleRowsPerThread*size.issueThreads; len(listed) != want {
			t.Errorf("%s at %s answered %d comments, want %d", name, size.name, len(listed), want)
		}
	}
}

func measureThreadScaleRead(t *testing.T, shape *threadScaleShape, read threadScaleRead, size threadScaleSize) []threadScaleCounted {
	t.Helper()
	return countThreadScaleRead(t, shape, read, size, sendThreadScaleRead(t, shape, read, size))
}

func sendThreadScaleRead(t *testing.T, shape *threadScaleShape, read threadScaleRead, size threadScaleSize) []dismissedScaleSent {
	t.Helper()
	shape.trace.take()
	ctx := context.WithValue(context.Background(), dismissedScaleTraced{}, true)
	request := newDispatchRequest(t, http.MethodGet, read.target, nil, threadScaleReader).WithContext(ctx)
	response := httptest.NewRecorder()
	shape.handler.ServeHTTP(response, request)
	sent := shape.trace.take()
	if response.Code != http.StatusOK {
		t.Fatalf("%s at %s: status=%d body=%s", read.name, size.name, response.Code, response.Body.String())
	}
	read.answer(t, read.name, response, size)
	if len(sent) == 0 {
		t.Fatalf("%s at %s sent no statement the trace saw: nothing was measured", read.name, size.name)
	}
	return sent
}

func countThreadScaleRead(
	t *testing.T, shape *threadScaleShape, read threadScaleRead, size threadScaleSize, sent []dismissedScaleSent,
) []threadScaleCounted {
	t.Helper()
	connection, err := shape.database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire a connection to count %s: %v", read.name, err)
	}
	defer connection.Release()
	counted := []threadScaleCounted{}
	for index, statement := range sent {
		name := fmt.Sprintf("%s at %s / statement %d", read.name, size.name, index+1)
		if statement.err != nil {
			t.Fatalf("%s failed in the route: %v\n%s", name, statement.err, statement.sql)
		}
		kind, known := dismissedScaleKind(statement.sql)
		if !known {
			t.Fatalf("%s is a statement this test can count neither as a read nor as a change:\n%s", name, statement.sql)
		}
		if kind == dismissedScaleEffect {
			t.Logf("%s, not a read: %d rows changed or locked: %s", name, statement.rows, dismissedScaleFirstLine(statement.sql))
			continue
		}
		custom, plan := countDismissedScale(t, connection.Conn(), name, statement.sql, statement.args, false)
		generic, _ := countDismissedScale(t, connection.Conn(), name+", generic plan", statement.sql, statement.args, true)
		for _, work := range []speedWork{custom, generic} {
			if int64(work.answered) != statement.rows {
				t.Fatalf("%s answered %.0f rows counted and %d rows in the route: the count did not read what the route read\n%s",
					work.name, work.answered, statement.rows, statement.sql)
			}
		}
		tables := threadScaleRelations(t, plan)
		entry := threadScaleCounted{
			sql: statement.sql, tables: tables, custom: custom, generic: generic,
			held: len(tables) == 0 || slices.ContainsFunc(tables, func(table string) bool {
				return slices.Contains(threadScaleTables, table)
			}),
		}
		if entry.held {
			entry.plan = explainDismissedScaleText(t, connection.Conn(), name, statement.sql, statement.args)
			t.Logf("%s, held: %s; under the generic plan %.0f rows and %.0f buffer accesses (%s)",
				name, custom, generic.rows, generic.buffers, dismissedScalePlanNodes(t, plan))
		} else {
			t.Logf("%s, a read of %s alone, which no thread is selected or hydrated from, so not held: %s; under the generic plan %.0f rows and %.0f buffer accesses",
				name, strings.Join(tables, ", "), custom, generic.rows, generic.buffers)
		}
		counted = append(counted, entry)
	}
	return counted
}

func threadScaleRelations(t *testing.T, plan json.RawMessage) []string {
	t.Helper()
	tables := []string{}
	for _, scan := range explaintest.Scans(t, plan) {
		if !slices.Contains(tables, scan.Relation) {
			tables = append(tables, scan.Relation)
		}
	}
	slices.Sort(tables)
	return tables
}

func holdThreadScaleRead(t *testing.T, base, grown []threadScaleCounted) {
	t.Helper()
	for _, generic := range []bool{false, true} {
		t.Logf("held reads under %s: %s at the base, %s at ten times the history",
			threadScalePlanName(generic), threadScaleTotal(base, generic), threadScaleTotal(grown, generic))
	}
	before := map[string][]threadScaleCounted{}
	for _, counted := range base {
		before[counted.sql] = append(before[counted.sql], counted)
	}
	seen := map[string]int{}
	for _, counted := range grown {
		place := seen[counted.sql]
		seen[counted.sql]++
		if !counted.held {
			continue
		}
		if place >= len(before[counted.sql]) {
			t.Errorf("at ten times the history the request sent a read of %s it did not send at the base:\n%s",
				strings.Join(counted.tables, ", "), counted.sql)
			continue
		}
		was := before[counted.sql][place]
		for _, generic := range []bool{false, true} {
			at, then := counted.custom, was.custom
			if generic {
				at, then = counted.generic, was.generic
			}
			if at.rows > then.rows+threadScaleSlack || at.buffers > then.buffers+threadScaleSlack {
				t.Errorf("a read of %s under %s counted %.0f rows and %.0f buffer accesses at ten times the history against %.0f and %.0f at the base, more than %d over: its work follows the owner's history, not the thread\n%s\nthe plan made for its arguments at the base:\n%s\nat ten times the history:\n%s",
					strings.Join(counted.tables, ", "), threadScalePlanName(generic), at.rows, at.buffers, then.rows, then.buffers,
					threadScaleSlack, counted.sql, was.plan, counted.plan)
			}
		}
	}
}

func holdThreadScaleControl(t *testing.T, base, grown []threadScaleCounted) {
	t.Helper()
	for _, generic := range []bool{false, true} {
		was, at := threadScaleTotal(base, generic), threadScaleTotal(grown, generic)
		if was.rows == 0 || was.buffers == 0 {
			t.Fatalf("the list under %s counted %s at the base: a count of nothing is a read this test could not see", threadScalePlanName(generic), was)
		}
		rows, buffers := at.rows/was.rows, at.buffers/was.buffers
		t.Logf("the list under %s: %s at the base, %s at ten times the history: %.2fx the rows and %.2fx the buffer accesses",
			threadScalePlanName(generic), was, at, rows, buffers)
		if rows < threadScaleControlGrowth || buffers < threadScaleControlGrowth {
			t.Errorf("the list under %s grew %.2fx in rows and %.2fx in buffer accesses, want at least %dx in both: the counts do not see the owner's history, so the thread reads' holds prove nothing",
				threadScalePlanName(generic), rows, buffers, threadScaleControlGrowth)
		}
	}
}

func threadScaleTotal(counted []threadScaleCounted, generic bool) dismissedScaleCount {
	var total dismissedScaleCount
	for _, read := range counted {
		switch {
		case !read.held:
		case generic:
			total.add(read.generic)
		default:
			total.add(read.custom)
		}
	}
	return total
}

func threadScalePlanName(generic bool) string {
	if generic {
		return "the generic plan"
	}
	return "the plan made for its arguments"
}
