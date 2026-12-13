package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// What opening one thread costs as the rest of its owner grows (LINUX-3826, R3): the comment
// read of a thread's root, of a reply an older build stored, and of a document thread's root, and
// the read of an issue message thread. Each request's statements are recorded as the server sends
// them (dismissedScaleTrace) and each read among them is counted by Postgres's own count
// (countDismissedScale, speedWork), once with the owners' other threads at a base size and once at
// ten times it. Counts rather than times, for the reason a14 gives (inbox_dismissed_scale_test.go):
// a busy box makes the same plan take longer, never do more work.
//
// The requests carry no Dispatch-Trees header: the trees read is answered first from a cache the
// whole test process shares (pmdoc.HeldDisplayTree), so whether it sends a statement at all would
// depend on what the tests beside this one read, not on this owner.

const (
	// The issue's other comment threads and message threads at the base. At ten times it each
	// table holds ten thousand of the issue's rows, so a plan that scans one, or reads the issue's
	// rows to find a thread's, reads thousands of rows the thread does not need.
	threadScaleIssueThreads = 250
	// The document's other comment threads at the base, written through its comment route, which
	// admits each write against the document's margin; ten times it stays a few hundred short
	// comments, none of them anchored, so none of them is projected into that margin.
	threadScaleDocumentThreads = 12
	threadScaleGrowth          = 10
	// A seeded issue thread is a root and three replies.
	threadScaleRowsPerThread = 4
	threadScaleReader        = "alice"
)

// threadScaleSlack is how many rows, and how many buffer accesses, a read of the thread's tables
// may count at ten times the history above its count at the base. With the thread and the plan
// unchanged a count repeats exactly, since the thread's rows are written once before either size
// is counted; what moves it is the indexes growing around the thread's entries, where a descent
// can meet its key one leaf page further on or one level deeper, and a plan that takes the same
// rows by a bitmap rather than an index scan, which counts each row twice. That is at most one
// access, or one row, for each descent and each row of the thread, about twenty for the largest
// walk here. A read of the history moves the count by hundreds or thousands: ten times the
// history is 9,000 more comments and 9,000 more messages on the issue, and 324 more comments on
// the document.
const threadScaleSlack = 32

// threadScaleControlGrowth is the least the issue's whole comment list may grow between the two
// sizes, in rows and in buffer accesses, under each plan. It reads every comment of the issue,
// 1,009 at the base and 10,009 at ten times, so a measurement that saw it grow less than four
// times could not see the history, and the holds of the thread reads would prove nothing.
const threadScaleControlGrowth = 4

// threadScaleTables are the tables a thread's comments or messages are selected and hydrated
// from. A read whose plan reads one of them, or no table at all, is held to threadScaleSlack; a
// read of other tables alone is the request's metadata or its caller's authorization, which may
// read more as an owner grows, and is reported by the tables it read.
var threadScaleTables = []string{"comments", "comment_mentions", "comment_deliveries", "messages", "message_deliveries"}

// threadScaleShape is the server the reads go to, the trace of what a marked request sends, and
// the two owners whose other threads grow, with how many each holds now.
type threadScaleShape struct {
	handler         http.Handler
	database        *store.Store
	trace           *dismissedScaleTrace
	issue           string
	document        string
	issueThreads    int
	documentThreads int
}

// threadScaleSize is one size of the owners' other threads.
type threadScaleSize struct {
	name            string
	issueThreads    int
	documentThreads int
}

// threadScaleRead is one request the test counts, and the check of its answer at a size.
type threadScaleRead struct {
	name   string
	target string
	answer func(t *testing.T, name string, response *httptest.ResponseRecorder, size threadScaleSize)
}

// threadScaleCounted is one read a request sent, counted at one size: the tables its plan read,
// whether it is held, its work under both plans, and, for a held read, the plan made for its
// arguments, which a failed hold prints.
type threadScaleCounted struct {
	sql     string
	tables  []string
	held    bool
	custom  speedWork
	generic speedWork
	plan    string
}

// threadScaleTree is one comment thread: its root, B, and the comments a read of each answers.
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
		{"the reply B an older build stored", "/api/v1/comments/" + issueThread.b,
			threadScaleMembers(issueThread.b, issueThread.underB)},
		{"the document thread's root", "/api/v1/comments/" + documentThread.root,
			threadScaleMembers(documentThread.root, documentThread.replies)},
		{"the issue message thread", "/api/v1/issues/" + shape.issue + "/messages/" + conversation,
			threadScaleMembers(conversation, conversationReplies)},
	}
	control := threadScaleRead{"the issue's whole comment list", "/api/v1/issues/" + shape.issue + "/comments",
		threadScaleListed(1 + len(issueThread.replies))}

	sizes := []threadScaleSize{
		{"the base", threadScaleIssueThreads, threadScaleDocumentThreads},
		{"ten times the history", threadScaleGrowth * threadScaleIssueThreads, threadScaleGrowth * threadScaleDocumentThreads},
	}
	counted := map[string][][]threadScaleCounted{}
	for _, size := range sizes {
		shape.grow(t, size)
		for _, read := range append(slices.Clone(reads), control) {
			counted[read.name] = append(counted[read.name], measureThreadScaleRead(t, shape, read, size))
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

// seedThreadScaleTree writes one thread on post's owner. B, C, E and F are stored as a build
// before replies climbed to the head of their thread stored every reply - reply_to the comment
// it answers, answers null - which no route writes now: B and E answer the root, C answers B and
// F answers E. The rest go through the route: a first answer and an answer to it, and D and G,
// today's answers to B and C, which climb to the root and keep what they answer in answers.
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
		replies: []string{first.ID, second.ID, b, c, d, e, f, g},
		underB:  []string{c, d, g},
	}
}

// threadScaleOlderReply stores one reply on the root's owner, a moment after the root, with
// reply_to naming the comment it answers and no answers.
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

// seedThreadScaleConversation writes one issue message thread through the route: a root, a reply
// to it, a reply to that reply, and a second reply to the root.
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

// grow writes the owners' other threads up to size, by other authors than the selected threads':
// the issue's in SQL, as a14's seed writes its pile, and the document's through its comment route.
// Every table is then vacuumed and analysed, so each size is counted on statistics of its own.
func (shape *threadScaleShape) grow(t *testing.T, size threadScaleSize) {
	t.Helper()
	ctx := context.Background()
	from, to := shape.issueThreads+1, size.issueThreads
	for _, seed := range []struct{ what, statement string }{
		{"comment threads", threadScaleIssueComments},
		{"message threads", threadScaleIssueMessages},
	} {
		var written int64
		if err := shape.database.Pool.QueryRow(ctx, seed.statement, shape.issue, from, to).Scan(&written); err != nil {
			t.Fatalf("write the issue's other %s %d to %d: %v", seed.what, from, to, err)
		}
		if want := int64(threadScaleRowsPerThread * (to - from + 1)); written != want {
			t.Fatalf("wrote %d rows of the issue's other %s %d to %d, want %d", written, seed.what, from, to, want)
		}
	}
	post := shape.commentOnDocument(t)
	authors := []string{"bob", "carol", "dana", "erin"}
	for g := shape.documentThreads + 1; g <= size.documentThreads; g++ {
		root := post(fmt.Sprintf("Remark %d on the runbook.", g), "", authors[g%len(authors)])
		answer := post(fmt.Sprintf("An answer to remark %d.", g), root.ID, authors[(g+1)%len(authors)])
		post(fmt.Sprintf("An answer to that answer on remark %d.", g), answer.ID, authors[(g+2)%len(authors)])
	}
	shape.issueThreads, shape.documentThreads = size.issueThreads, size.documentThreads
	if _, err := shape.database.Pool.Exec(ctx, "vacuum analyze"); err != nil {
		t.Fatalf("analyze at %s: %v", size.name, err)
	}
}

// threadScaleIssueComments writes the issue's comment threads $2 to $3, each a root and three
// replies: two as today's writer stores them, under the root and naming what they answer, and one
// as an older build stored it, under the comment it answers.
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

// threadScaleIssueMessages writes the issue's message threads $2 to $3, each a root, a reply to
// it, a reply to that reply and a second reply to the root.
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
	ID string `json:"id"`
}

// threadScaleThread is a thread read's answer: the post it was asked for, under the member its
// route names it by, and every reply under it.
type threadScaleThread struct {
	Comment *threadScalePost  `json:"comment"`
	Message *threadScalePost  `json:"message"`
	Replies []threadScalePost `json:"replies"`
}

// threadScaleMembers checks that a thread read answers selected and exactly replies under it.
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

// threadScaleListed checks that the issue's comment list answers every comment of the issue:
// the selected thread's and the other threads'.
func threadScaleListed(selected int) func(*testing.T, string, *httptest.ResponseRecorder, threadScaleSize) {
	return func(t *testing.T, name string, response *httptest.ResponseRecorder, size threadScaleSize) {
		t.Helper()
		listed := decodeBody[[]threadScalePost](t, response)
		if want := selected + threadScaleRowsPerThread*size.issueThreads; len(listed) != want {
			t.Errorf("%s at %s answered %d comments, want %d", name, size.name, len(listed), want)
		}
	}
}

// measureThreadScaleRead sends read once with its statements recorded, checks its answer, and
// counts each read it sent under both plans, on a connection the trace does not record.
func measureThreadScaleRead(t *testing.T, shape *threadScaleShape, read threadScaleRead, size threadScaleSize) []threadScaleCounted {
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

// threadScaleRelations is every table an analysed plan reads, by name.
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

// holdThreadScaleRead holds each held read a request sent at ten times the history to the same
// read at the base, matched by its text and its place among the reads of that text, under each
// plan.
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

// holdThreadScaleControl holds the issue's whole comment list to growing at least
// threadScaleControlGrowth times between the two sizes, in rows and in buffer accesses, under
// each plan.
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

// threadScaleTotal is the work of every held read under one plan, summed.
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
