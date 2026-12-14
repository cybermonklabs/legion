package api

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type questionMapAnswer struct {
	Document  string             `json:"document"`
	Questions []questionMapEntry `json:"questions"`
}

type questionMapEntry struct {
	BlockID   string `json:"block_id"`
	Ask       string `json:"ask"`
	Reference string `json:"reference"`
}

// threeQuestionBlocks are the three question blocks the cost test's spec declares, by block id,
// each as a person writes it: a copy of one of them, uploaded as another document of the same
// issue, asks exactly what its source asks, so settlement makes it a copy of that source's ask
// (copied_from) rather than an ask of its own.
var threeQuestionBlocks = []struct{ id, question string }{
	{"q1", "Which region goes first?"},
	{"q2", "Which owner holds the rollout?"},
	{"q3", "Ship on Monday?"},
}

func questionBlockText(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
}

// GET /api/v1/references/questions reads the question map of a document with one statement to
// Postgres: whether the reader may see the document, its latest version and the asks of its
// blocks the reader may see. It sends a second statement only for a block copied from another
// document, whose ask it reads there, and the read of a comment's map adds the one statement that
// finds the comment's document. Each read answers the questions of its document the reader may
// see: alice may see every ask, and q2's ask is reserved for its author, so bob's map holds no q2,
// nor the copy of it.
func TestAQuestionMapOfADocumentCostsOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tracer := &questionMapTracer{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{
		store: traced,
		// The caller's identity is resolved on the untraced pool, so the count is the read's own
		// statements and not the sign-in lookup every request makes on the request's context.
		identity: headerIdentity(database),
	})

	spec := "# Spec\n\nThe rollout plan.\n\n"
	for _, block := range threeQuestionBlocks {
		spec += "\n" + questionBlockText(block.id, block.question)
	}
	issue := createInteractionIssue(t, handler, "QMAP", "Three questions", spec)
	asks := map[string]string{}
	for _, block := range threeQuestionBlocks {
		awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, block.id, block.question)
		asks[block.id] = blockAskID(t, handler, issue.Key, block.id)
	}

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "QMAP", "title": "No question", "spec": "# Spec\n\nNo question block here, though it names #q1.\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue with no question block: status=%d body=%s", created.Code, created.Body.String())
	}
	plain := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID

	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "rollout-record.md", "content": questionBlockText("q2", threeQuestionBlocks[1].question),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy of q2: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	awaitDocumentText(t, handler, copied, "the copy of q2", contains(`copied_from="`+asks["q2"]+`"`), nil)

	commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Settle #q2 before #6224 lands.",
	}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment on the issue: status=%d body=%s", commented.Code, commented.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID

	reserveAskForItsAuthor(t, database, asks["q2"], privateNodeAuthor())
	awaitSettled(t, database, issue.PrimaryArtifactID, plain, copied)

	ask := func(block string) questionMapEntry {
		return questionMapEntry{BlockID: block, Ask: asks[block], Reference: "dispatch://" + issue.Key + "/ask/" + asks[block]}
	}
	everyAsk := []questionMapEntry{ask("q1"), ask("q2"), ask("q3")}
	withoutQ2 := []questionMapEntry{ask("q1"), ask("q3")}
	// Each read's statements are those its own request ran (countedQuestionMapRead), a batch's
	// included, so the setup's statements and the server's own work count for none of them.
	for _, read := range []struct {
		name, kind, id string
		statements     int
		document       string
		alice, bob     []questionMapEntry
	}{
		{"a document with no question block", "artifact", plain, 1, plain, nil, nil},
		{"a document with three settled question blocks", "artifact", issue.PrimaryArtifactID, 1, issue.PrimaryArtifactID, everyAsk, withoutQ2},
		// A document source sends its map statement alone first; only when it sees a copy does it
		// open a RepeatableRead transaction and re-read map + copy in one snapshot.
		{"a document with a copied block", "artifact", copied, 3, copied, []questionMapEntry{ask("q2")}, nil},
		// Non-artifact sources run scope + map inside a RepeatableRead read-only transaction.
		{"a comment that names its document", "comment", comment, 2, issue.PrimaryArtifactID, everyAsk, withoutQ2},
	} {
		t.Run(read.name, func(t *testing.T) {
			for _, reader := range []struct {
				login string
				want  []questionMapEntry
			}{{"alice", read.alice}, {"bob", read.bob}} {
				response, counted := countedQuestionMapRead(handler, reader.login, read.kind, read.id)
				rawStatements := counted.sql()
				if response.Code != http.StatusOK {
					t.Fatalf("%s reads the question map of %s %s: status=%d body=%s", reader.login, read.kind, read.id, response.Code, response.Body.String())
				}
				var statements []string
				for _, sql := range rawStatements {
					if read.statements > 1 && transactionControl(sql) {
						continue
					}
					statements = append(statements, sql)
				}
				if len(statements) != read.statements {
					t.Errorf("%s's read of the question map of %s %s sent %d statements, want %d: %q",
						reader.login, read.kind, read.id, len(statements), read.statements, rawStatements)
				}
				answer := decodeBody[questionMapAnswer](t, response)
				want := reader.want
				if want == nil {
					want = []questionMapEntry{}
				}
				if answer.Document != read.document || !slices.Equal(answer.Questions, want) {
					t.Errorf("%s reads the question map of %s %s as %+v, want document %s with questions %+v",
						reader.login, read.kind, read.id, answer, read.document, want)
				}
			}
		})
	}
}

// countedQuestionMapRead reads the question map of the source kind and id as login, on a request
// questionMapTracer counts, and answers what that read ran.
func countedQuestionMapRead(handler http.Handler, login, kind, id string) (*httptest.ResponseRecorder, *questionMapRead) {
	return countedMapRequest(context.Background(), handler, login, questionMapTarget(kind, id))
}

func questionMapTarget(kind, id string) string {
	return "/api/v1/references/questions?kind=" + url.QueryEscape(kind) + "&id=" + url.QueryEscape(id)
}

// countedMapRequest sends a GET of target as login, with each of ifNoneMatch as an If-None-Match,
// on a request derived from ctx that questionMapTracer counts (questionMapReadKey), and answers
// what the request ran.
func countedMapRequest(ctx context.Context, handler http.Handler, login, target string, ifNoneMatch ...string) (*httptest.ResponseRecorder, *questionMapRead) {
	read := &questionMapRead{}
	request := httptest.NewRequestWithContext(context.WithValue(ctx, questionMapReadKey{}, read), http.MethodGet, target, nil)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	for _, tag := range ifNoneMatch {
		request.Header.Add("If-None-Match", tag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response, read
}

// reserveAskForItsAuthor moves the store's node of ask to visibility author, as
// TestAPersonPageDecidesAndListsInOneSnapshot reserves a comment. The store's writers take no ask
// reserved for its author (graphstore.ErrVisibilityNotAdmitted), so the move is seeded straight
// into the store as such a write would store it (graphseedtest.SeedAuthorOnly). The node must be
// author's own, or no reader would see the ask and the read of the reader who may see it would
// prove nothing.
func reserveAskForItsAuthor(t *testing.T, database *store.Store, ask string, author model.Actor) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindAsk, ask)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the store holds no node of ask %s", ask)
		}
		if node.MadeBy.Kind != author.Kind || node.MadeBy.ID != author.ID {
			return fmt.Errorf("the node of ask %s was made by %+v, not by %+v", ask, node.MadeBy, author)
		}
		return graphseedtest.SeedAuthorOnly(ctx, tx, node)
	}); err != nil {
		t.Fatalf("reserve ask %s for its author: %v", ask, err)
	}
}

// sentQuestionMapServer is a test server whose store records every statement on the wire
// (storetest.SentStatements, with the bytes of the rows each answered) and counts, for each counted
// read, its statements, the connections it takes and the round trips they send (questionMapTracer,
// questionMapWire), with the caller's identity read on an uncounted pool, so the statements of a
// read are its own and not the sign-in lookup.
type sentQuestionMapServer struct {
	handler  http.Handler
	database *store.Store
	sent     *storetest.SentStatements
}

func newSentQuestionMapServer(t *testing.T) sentQuestionMapServer {
	t.Helper()
	database := storetest.Open(t)
	sent := &storetest.SentStatements{}
	recorded := storetest.SentStore(t, database, sent)
	counted := storetest.Reopened(t, recorded, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = &questionMapTracer{}
		dialQuestionMapWires(config)
	})
	handler, _, _ := newTestServer(t, testServerOptions{store: counted, identity: headerIdentity(database)})
	return sentQuestionMapServer{handler: handler, database: database, sent: sent}
}

// read is one counted read of the question map of the source kind and id by login, and the
// statements it sent as the server ran them (SentStatements), each with the bytes of the rows it
// answered. A transaction's begin and its end read no row of the map and are left out, so a read
// inside a transaction counts the statements a read outside one counts.
func (s sentQuestionMapServer) read(t *testing.T, login, kind, id string) (*httptest.ResponseRecorder, []storetest.SentStatement) {
	t.Helper()
	response, cost := s.readCost(t, login, kind, id, false)
	return response, cost.data
}

// readCost is read with the rest of what the read cost (questionMapReadCost). An ordinary read
// runs under a request context that carries a commit step (store.WithBeforeCommit), which every
// transaction of the shared pool takes, so its snapshot is a transaction of the pool's existing
// path, its begin, each statement and its end sent on their own.
func (s sentQuestionMapServer) readCost(t *testing.T, login, kind, id string, ordinary bool) (*httptest.ResponseRecorder, questionMapReadCost) {
	t.Helper()
	ctx := context.Background()
	if ordinary {
		ctx = store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { return nil })
	}
	before := len(s.sent.Statements())
	response, read := countedMapRequest(ctx, s.handler, login, questionMapTarget(kind, id))
	var cost questionMapReadCost
	for _, statement := range ranStatements(t, s.sent, before, read) {
		if transactionControl(statement.SQL) {
			cost.control++
		} else {
			cost.data = append(cost.data, statement)
		}
	}
	read.mu.Lock()
	defer read.mu.Unlock()
	cost.trips, cost.prepares, cost.acquires, cost.held = read.trips, read.prepares, read.acquires, read.held
	return response, cost
}

// ranStatements is every statement read ran, as the server ran it: each statement the read's trace
// names, a batch's included, matched by its SQL to one statement sent recorded from before on. The
// server's own workers send statements on the same store while the read runs, so the trace says
// which are the read's. A statement the recorder could not read, one the trace names that the
// recorder did not see run, and one the server refused fail the test: any of them would leave the
// read's count wrong.
func ranStatements(t *testing.T, sent *storetest.SentStatements, before int, read *questionMapRead) []storetest.SentStatement {
	t.Helper()
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("the recorder could not read %q, so a statement of the read may be missing", blind)
	}
	recorded := sent.Statements()[before:]
	matched := make([]bool, len(recorded))
	var statements []storetest.SentStatement
	for _, sql := range read.sql() {
		found := false
		for index, statement := range recorded {
			if matched[index] || statement.SQL != sql {
				continue
			}
			if statement.Failed {
				t.Fatalf("the server refused the read's statement with %s: %s", statement.Code, sql)
			}
			matched[index], found = true, true
			statements = append(statements, statement)
			break
		}
		if !found {
			t.Fatalf("the read sent a statement the recorder did not see run: %s", sql)
		}
	}
	return statements
}

// transactionControl is whether sql opens or ends a transaction.
func transactionControl(sql string) bool {
	sql = strings.ToLower(strings.TrimSpace(sql))
	return strings.HasPrefix(sql, "begin") || sql == "commit" || sql == "rollback"
}

// resultBytes is the bytes of the rows statements answered, in all.
func resultBytes(statements []storetest.SentStatement) int {
	total := 0
	for _, statement := range statements {
		total += statement.ResultBytes
	}
	return total
}

// replyChain writes, by raw SQL, a thread of issueKey's comments depth replies deep: its root,
// anchored to anchor where anchor is not empty and else naming no document, then each reply to the
// one before, none naming a document. The comment route stores every reply under its thread's
// head, so no route writes such a chain; a reply's scope is its parent's all the same, up to the
// root. It answers the comments by their depth, the root at 0.
func replyChain(t testing.TB, database *store.Store, issueKey, anchor string, depth int) []string {
	t.Helper()
	ctx := context.Background()
	chain := make([]string, depth+1)
	var anchorDocument any
	if anchor != "" {
		anchorDocument = anchor
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, anchor)
		values ($1, '{"kind":"user","id":"alice"}', 'The root of a deep thread.',
		        case when $2::text is not null then jsonb_build_object('artifact_id', $2::text, 'mark_id', 'deep') end)
		returning id::text
	`, issueKey, anchorDocument).Scan(&chain[0]); err != nil {
		t.Fatalf("write the root of the thread: %v", err)
	}
	for index := 1; index <= depth; index++ {
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body, reply_to)
			values ($1, '{"kind":"user","id":"alice"}', $2, $3::uuid)
			returning id::text
		`, issueKey, fmt.Sprintf("Reply %d of a deep thread.", index), chain[index-1]).Scan(&chain[index]); err != nil {
			t.Fatalf("write reply %d of the thread: %v", index, err)
		}
	}
	return chain
}

// The question map of a comment costs the same statements at every reply depth: one that finds
// the document the comment's text belongs to, however far up its thread that is, and one that reads
// that document's map, plus the one that reads the asks of copied blocks where the map holds a copy.
// Here two threads 50 replies deep, one whose root names no document, so its replies belong to the
// issue's spec, and one whose root is anchored to a document copying q2; the map of the reply at
// depth 1, 5 and 50 of each answers the root's document and its questions, from the same number of
// statements. The test reads only the statements the server ran and the route's answers, so a copy
// of it runs at an earlier commit, where each reply hop costs one more statement (c-map-cost's
// negative control).
func TestAQuestionMapReadForACommentSendsTheSameStatementsAtEveryDepth(t *testing.T) {
	t.Parallel()
	server := newSentQuestionMapServer(t)
	spec := "# Spec\n\nThe rollout plan.\n\n"
	for _, block := range threeQuestionBlocks {
		spec += "\n" + questionBlockText(block.id, block.question)
	}
	issue := createInteractionIssue(t, server.handler, "QDEEP", "Three questions", spec)
	asks := map[string]string{}
	for _, block := range threeQuestionBlocks {
		awaitIndexedAskBlock(t, server.handler, issue.PrimaryArtifactID, block.id, block.question)
		asks[block.id] = blockAskID(t, server.handler, issue.Key, block.id)
	}
	uploaded := sessionRequest(t, server.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "rollout-record.md", "content": questionBlockText("q2", threeQuestionBlocks[1].question),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the copy of q2: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	copied := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	awaitDocumentText(t, server.handler, copied, "the copy of q2", contains(`copied_from="`+asks["q2"]+`"`), nil)
	awaitSettled(t, server.database, issue.PrimaryArtifactID, copied)

	ask := func(block string) questionMapEntry {
		return questionMapEntry{BlockID: block, Ask: asks[block], Reference: "dispatch://" + issue.Key + "/ask/" + asks[block]}
	}
	depths := []int{1, 5, 50}
	for _, thread := range []struct {
		name       string
		anchor     string
		document   string
		questions  []questionMapEntry
		statements int
	}{
		{"a thread whose root names no document", "", issue.PrimaryArtifactID, []questionMapEntry{ask("q1"), ask("q2"), ask("q3")}, 2},
		{"a thread whose root is anchored to a document holding a copy", copied, copied, []questionMapEntry{ask("q2")}, 3},
	} {
		t.Run(thread.name, func(t *testing.T) {
			chain := replyChain(t, server.database, issue.Key, thread.anchor, depths[len(depths)-1])
			counts := make([]int, len(depths))
			for index, depth := range depths {
				response, statements := server.read(t, "alice", "comment", chain[depth])
				if response.Code != http.StatusOK {
					t.Fatalf("read the question map of the reply at depth %d: status=%d body=%s", depth, response.Code, response.Body.String())
				}
				answer := decodeBody[questionMapAnswer](t, response)
				if answer.Document != thread.document || !slices.Equal(answer.Questions, thread.questions) {
					t.Errorf("the question map of the reply at depth %d is %+v, want document %s with questions %+v",
						depth, answer, thread.document, thread.questions)
				}
				counts[index] = len(statements)
			}
			for _, count := range counts {
				if count != thread.statements {
					t.Fatalf("the question maps of the replies at depths %v sent %v statements, want %d at every depth",
						depths, counts, thread.statements)
				}
			}
		})
	}
}

// A second read of a document's question map at one version reads none of the version's markdown:
// here the production shape's spec of 45,793 bytes with three settled question blocks
// (productionSpec), read twice through the route. Both reads answer the same three questions, and
// the rows the second read's statements answer are under 1 KiB in all, where the markdown alone is
// 45,793 bytes. The test reads only the statements the server ran, with the bytes of their rows,
// and the route's answers.
func TestASecondReadOfAMapAtOneVersionReadsNoMarkdown(t *testing.T) {
	t.Parallel()
	server := newSentQuestionMapServer(t)
	issue := createInteractionIssue(t, server.handler, "QBYTES", "A spec of the production shape", productionSpec(len(productionQuestionBlocks)))
	ctx := context.Background()
	testwait.Until(t, "the spec to owe no settlement, hold its three asks and stand at the production shape's size", func() (string, bool) {
		var pending, asks, stored int
		if err := server.database.Pool.QueryRow(ctx, `
			select (select count(*) from doc_settlements_pending where artifact_id = $1::uuid),
			       (select count(*) from asks where block_artifact_id = $1::uuid),
			       coalesce((select octet_length(markdown) from artifact_versions
			                 where artifact_id = $1::uuid and markdown is not null order by number desc limit 1), 0)
		`, issue.PrimaryArtifactID).Scan(&pending, &asks, &stored); err != nil {
			t.Fatalf("read the settlement of the spec: %v", err)
		}
		return fmt.Sprintf("%d settlements pending, %d asks, latest version %d bytes", pending, asks, stored),
			pending == 0 && asks == len(productionQuestionBlocks) && stored == productionSpecBytes
	})

	var answers [2]questionMapAnswer
	var statements [2][]storetest.SentStatement
	for index := range answers {
		var response *httptest.ResponseRecorder
		response, statements[index] = server.read(t, "alice", "artifact", issue.PrimaryArtifactID)
		if response.Code != http.StatusOK {
			t.Fatalf("read %d of the spec's question map: status=%d body=%s", index+1, response.Code, response.Body.String())
		}
		answers[index] = decodeBody[questionMapAnswer](t, response)
	}
	if len(answers[0].Questions) != len(productionQuestionBlocks) || !slices.Equal(answers[0].Questions, answers[1].Questions) {
		t.Fatalf("the two reads answered the questions %+v and %+v, want the spec's three both times", answers[0].Questions, answers[1].Questions)
	}
	if second := resultBytes(statements[1]); len(statements[1]) == 0 || second >= 1024 {
		t.Fatalf("the second read's %d statements answered %d bytes of rows (the first read's %d answered %d), want under 1 KiB with the spec's %d-byte markdown unread",
			len(statements[1]), second, len(statements[0]), resultBytes(statements[0]), productionSpecBytes)
	}
}

// questionMapRead is what one counted read of a question map ran (questionMapTracer): the SQL of
// every statement it sent, on its own or in a batch, the round trips of the connections it held
// that ran a statement and those that only prepared one, how many connections it took, and how
// long it held them.
type questionMapRead struct {
	mu                        sync.Mutex
	statements                []string
	trips, prepares, acquires int
	held                      time.Duration
}

type questionMapReadKey struct{}

func questionMapReadOf(ctx context.Context) *questionMapRead {
	read, _ := ctx.Value(questionMapReadKey{}).(*questionMapRead)
	return read
}

func (r *questionMapRead) sql() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements)
}

func (r *questionMapRead) ran(sql string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, sql)
}

// sent counts the round trips of one write of a held connection: each Sync and each simple query
// of a write that runs a statement (an Execute, or a simple query), and each Sync of a write that
// only prepares statements, which a connection sends once for each statement it has not seen.
// pgconn writes everything it has buffered, whole messages, in one write, so p begins a message.
func (r *questionMapRead) sent(p []byte) {
	var syncs, queries int
	runs := false
	for len(p) >= 5 {
		switch p[0] {
		case 'S':
			syncs++
		case 'Q':
			queries++
			runs = true
		case 'E':
			runs = true
		}
		p = p[min(1+int(binary.BigEndian.Uint32(p[1:5])), len(p)):]
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if runs {
		r.trips += syncs + queries
	} else {
		r.prepares += syncs
	}
}

// questionMapTracer counts each counted read of a question map (questionMapReadKey): the statements
// it sends, on their own and in batches, each connection the pool hands it and how long it holds
// it. pgx hands a statement's tracer and the pool's acquire tracer the context of the call, the
// request's, so the work of a settlement or of another request on the same pool counts nowhere.
// The pool's release tracer has no context, so the connection names the read that holds it.
type questionMapTracer struct {
	mu    sync.Mutex
	holds map[*pgx.Conn]questionMapHold
}

type questionMapHold struct {
	read *questionMapRead
	at   time.Time
}

func (q *questionMapTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if read := questionMapReadOf(ctx); read != nil {
		read.ran(data.SQL)
	}
	return ctx
}

func (q *questionMapTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (q *questionMapTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

// TraceBatchQuery runs as pgx reads each statement's result, with the context TraceBatchStart
// returned: the request's.
func (q *questionMapTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if read := questionMapReadOf(ctx); read != nil {
		read.ran(data.SQL)
	}
}

func (q *questionMapTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (q *questionMapTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

func (q *questionMapTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	read := questionMapReadOf(ctx)
	if read == nil || data.Conn == nil {
		return
	}
	read.mu.Lock()
	read.acquires++
	read.mu.Unlock()
	if wire, ok := data.Conn.PgConn().Conn().(*questionMapWire); ok {
		wire.read.Store(read)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.holds == nil {
		q.holds = map[*pgx.Conn]questionMapHold{}
	}
	q.holds[data.Conn] = questionMapHold{read: read, at: time.Now()}
}

func (q *questionMapTracer) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	released := time.Now()
	q.mu.Lock()
	hold, held := q.holds[data.Conn]
	delete(q.holds, data.Conn)
	q.mu.Unlock()
	if !held {
		return
	}
	if wire, ok := data.Conn.PgConn().Conn().(*questionMapWire); ok {
		wire.read.Store(nil)
	}
	hold.read.mu.Lock()
	defer hold.read.mu.Unlock()
	hold.read.held += released.Sub(hold.at)
}

// questionMapWire is a connection of a pool dialQuestionMapWires configures, which counts the round
// trips it sends while a counted read holds it (questionMapRead.sent): from the end of the pool's
// acquire, after any ping of an idle connection, to the start of its release. The read's tracer
// points the connection at its counter for that span (questionMapTracer, cookieMapTracer).
type questionMapWire struct {
	net.Conn
	read atomic.Pointer[questionMapRead]
}

func (w *questionMapWire) Write(p []byte) (int, error) {
	if read := w.read.Load(); read != nil {
		read.sent(p)
	}
	return w.Conn.Write(p)
}

func dialQuestionMapWires(config *pgxpool.Config) {
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &questionMapWire{Conn: conn}, nil
	}
}

// questionMapReadCost is what one read of a question map cost (sentQuestionMapServer.readCost): the
// statements it ran other than its transaction's begin and end, as the server ran them, the count
// of those begins and ends, its round trips that ran a statement and those that only prepared one,
// the connections it took and how long it held them.
type questionMapReadCost struct {
	data                      []storetest.SentStatement
	control                   int
	trips, prepares, acquires int
	held                      time.Duration
}

func (c questionMapReadCost) shape() questionMapReadShape {
	return questionMapReadShape{data: len(c.data), control: c.control, trips: c.trips, acquires: c.acquires}
}

func (c questionMapReadCost) dataSQL() []string {
	statements := make([]string, len(c.data))
	for index, statement := range c.data {
		statements[index] = statement.SQL
	}
	slices.Sort(statements)
	return statements
}

// questionMapReadShape is the counts of a read that the read's source, its document and its reader
// fix: its data statements, its transaction's begin and end, the round trips that ran them, and the
// connections it took. Neither the parsed-block cache nor what a connection has prepared moves any
// of them.
type questionMapReadShape struct {
	data, control, trips, acquires int
}

// questionMapReadShapes is the shape of a read of the source of kind on a document that holds a
// copied block or not, by a reader who may see that document or not: read the ordinary way, its
// transaction's begin, each statement and its end each a round trip, and batched, where the begin
// goes with the snapshot's first statement and the end with its last. A document is its own scope,
// and a map that holds no copy, or one the reader may not see, is its one statement on the pool. A
// copy is read again in a snapshot, which adds that statement and the copy's, batched as the begin
// and the map, then the copy and the commit. Any other source reads its scope and its map, and their
// copies, in a snapshot, batched as the begin and the scope, the map, then the copies and the commit
// or the commit alone, and a reader who may not see the document ends it after the scope.
func questionMapReadShapes(kind string, copied, visible bool) (ordinary, batched questionMapReadShape) {
	switch {
	case kind == "artifact" && copied && visible:
		return questionMapReadShape{data: 3, control: 2, trips: 5, acquires: 2}, questionMapReadShape{data: 3, control: 2, trips: 3, acquires: 2}
	case kind == "artifact":
		return questionMapReadShape{data: 1, control: 0, trips: 1, acquires: 1}, questionMapReadShape{data: 1, control: 0, trips: 1, acquires: 1}
	case !visible:
		return questionMapReadShape{data: 1, control: 2, trips: 3, acquires: 1}, questionMapReadShape{data: 1, control: 2, trips: 2, acquires: 1}
	case copied:
		return questionMapReadShape{data: 3, control: 2, trips: 5, acquires: 1}, questionMapReadShape{data: 3, control: 2, trips: 3, acquires: 1}
	default:
		return questionMapReadShape{data: 2, control: 2, trips: 4, acquires: 1}, questionMapReadShape{data: 2, control: 2, trips: 3, acquires: 1}
	}
}

// questionMapInventoryDocument is one document of the batching inventory, the spec of an issue of
// its own, with the ask on one of its blocks, and the sources whose text belongs to it by kind.
type questionMapInventoryDocument struct {
	name, issue, spec, markdown, ask string
	copied                           bool
	questions                        []questionMapEntry
	sources                          map[string][]questionMapInventorySource
}

type questionMapInventorySource struct {
	depth int
	id    string
}

// Every kind of source the route reads is read the ordinary way and batched, cold and warm, on a
// document that holds a copied block and one that holds none, by the reader who may see the document
// and by one who may not: a document version, an ask, a comment at reply depths 1, 5 and 50, and an
// issue message, each on the spec of an issue of its own. Each read answers the body, the document
// and the validator its case answers, both ways; the two ways run the same data statements with the
// same rows, and the batched way the round trips questionMapReadShapes gives. A read is cold when its
// document has a version the parsed-block cache has not seen, so its map statement carries the
// version's markdown, and warm when the same read comes again; the counts are the same, and the rows
// of a reader who may see the document carry the markdown only cold. A kind the route reads with
// no source here fails the test, and so does a source of a kind it does not read.
func TestQuestionMapBatchingCoversEverySourceKind(t *testing.T) {
	t.Parallel()
	server := newSentQuestionMapServer(t)
	handler, db := server.handler, server.database
	plain := qmCreateIssue(t, handler, db, "QINV", "No copy", "# No copy")
	copying := qmCreateIssue(t, handler, db, "QINV", "A copy", "# A copy")
	q1, q2, k1 := uuid.NewString(), uuid.NewString(), uuid.NewString()
	entry := func(block, issue, ask string) questionMapEntry {
		return questionMapEntry{BlockID: block, Ask: ask, Reference: "dispatch://" + issue + "/ask/" + ask}
	}
	documents := []*questionMapInventoryDocument{
		{
			name: "a document holding no copy", issue: plain.Key, spec: plain.PrimaryArtifactID, ask: q1,
			markdown:  "# No copy\n\n" + questionBlockText("q1", "Q1?") + "\n" + questionBlockText("q2", "Q2?"),
			questions: []questionMapEntry{entry("q1", plain.Key, q1), entry("q2", plain.Key, q2)},
		},
		{
			name: "a document holding a copy", issue: copying.Key, spec: copying.PrimaryArtifactID, ask: k1, copied: true,
			markdown:  "# A copy\n\n" + questionBlockText("c1", "Q1?") + "\n" + questionBlockText("k1", "K1?"),
			questions: []questionMapEntry{entry("c1", plain.Key, q1), entry("k1", copying.Key, k1)},
		},
	}
	for _, document := range documents {
		qmInsertVersion(t, db, document.spec, document.markdown)
	}
	for _, ask := range []struct{ id, issue, document, block string }{
		{q1, plain.Key, plain.PrimaryArtifactID, "q1"},
		{q2, plain.Key, plain.PrimaryArtifactID, "q2"},
		{k1, copying.Key, copying.PrimaryArtifactID, "k1"},
	} {
		seedExec(t, db, "the ask of block "+ask.block, `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Which?', $3::uuid, $4)
		`, ask.id, ask.issue, ask.document, ask.block)
	}
	qmSeedBlockAndCopyTuple(t, db, copying.PrimaryArtifactID, "c1", "ask", qmArtifactRefKey(t, db, copying.PrimaryArtifactID)+"#c1", q1, true)
	for _, document := range documents {
		chain := replyChain(t, db, document.issue, "", 50)
		message := uuid.NewString()
		seedExec(t, db, "a message of "+document.issue, `
			insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'A message.')
		`, message, document.issue)
		document.sources = map[string][]questionMapInventorySource{
			"artifact": {{id: document.spec}},
			"ask":      {{id: document.ask}},
			"comment":  {{depth: 1, id: chain[1]}, {depth: 5, id: chain[5]}, {depth: 50, id: chain[50]}},
			"message":  {{id: message}},
		}
		for kind := range document.sources {
			if !slices.Contains(questionSourceKinds, kind) {
				t.Fatalf("the inventory holds a source of kind %q, which the route does not read (%v)", kind, questionSourceKinds)
			}
		}
		qmSetNodeVisibility(t, db, graphstore.KindArtifact, qmArtifactRefKey(t, db, document.spec), graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
	}

	var held [2][]time.Duration
	for _, document := range documents {
		for _, kind := range questionSourceKinds {
			sources := document.sources[kind]
			if len(sources) == 0 {
				t.Fatalf("the inventory holds no source of kind %q on %s, which the route reads", kind, document.name)
			}
			for _, source := range sources {
				for _, reader := range []struct {
					login   string
					visible bool
				}{{"alice", true}, {"bob", false}} {
					name := fmt.Sprintf("%s of %s read by %s", kind, document.name, reader.login)
					if source.depth > 0 {
						name = fmt.Sprintf("%s at depth %d of %s read by %s", kind, source.depth, document.name, reader.login)
					}
					// Sequential: the subtests share the server, its parsed-block cache and the documents.
					t.Run(name, func(t *testing.T) {
						ordinary, batched := questionMapReadShapes(kind, document.copied, reader.visible)
						var reads [2][2]struct {
							response *httptest.ResponseRecorder
							cost     questionMapReadCost
						}
						for way, shape := range []questionMapReadShape{ordinary, batched} {
							for warmth := range 2 {
								if warmth == 0 {
									qmInsertVersion(t, db, document.spec, document.markdown)
								}
								response, cost := server.readCost(t, reader.login, kind, source.id, way == 0)
								reads[way][warmth].response, reads[way][warmth].cost = response, cost
								what := fmt.Sprintf("%s read %s", []string{"the ordinary", "the batched"}[way], []string{"cold", "warm"}[warmth])
								t.Logf("%s: %d data statements, %d begins and ends, %d round trips running them and %d preparing, %d connections held %s, %d bytes of rows",
									what, len(cost.data), cost.control, cost.trips, cost.prepares, cost.acquires, cost.held, resultBytes(cost.data))
								if got := cost.shape(); got != shape {
									t.Errorf("%s cost %+v, want %+v: %q", what, got, shape, cost.dataSQL())
								}
								requireInventoryAnswer(t, what, response, kind, document, reader.visible)
								if warmth == 1 && reader.visible {
									held[way] = append(held[way], cost.held)
								}
							}
						}
						for warmth := range 2 {
							ordinaryRead, batchedRead := reads[0][warmth], reads[1][warmth]
							if ordinaryRead.response.Body.String() != batchedRead.response.Body.String() {
								t.Errorf("read %s, the ordinary way answered %s and the batched way %s", []string{"cold", "warm"}[warmth], ordinaryRead.response.Body.String(), batchedRead.response.Body.String())
							}
							if !slices.Equal(ordinaryRead.cost.dataSQL(), batchedRead.cost.dataSQL()) {
								t.Errorf("read %s, the ordinary way ran %q and the batched way %q", []string{"cold", "warm"}[warmth], ordinaryRead.cost.dataSQL(), batchedRead.cost.dataSQL())
							}
							if ordinaryBytes, batchedBytes := resultBytes(ordinaryRead.cost.data), resultBytes(batchedRead.cost.data); ordinaryBytes != batchedBytes {
								t.Errorf("read %s, the ordinary way's rows were %d bytes and the batched way's %d", []string{"cold", "warm"}[warmth], ordinaryBytes, batchedBytes)
							}
						}
						for way := range 2 {
							cold, warm := resultBytes(reads[way][0].cost.data), resultBytes(reads[way][1].cost.data)
							if markdown := reader.visible && reads[way][0].cost.shape().data > 0 && reads[way][0].response.Code == http.StatusOK; markdown && cold < warm+len(document.markdown) {
								t.Errorf("the %s read's rows were %d bytes cold and %d warm, want the %d bytes of the version's markdown read cold alone", []string{"ordinary", "batched"}[way], cold, warm, len(document.markdown))
							} else if !markdown && cold != warm {
								t.Errorf("the %s read's rows were %d bytes cold and %d warm, want the same, since it reads no markdown", []string{"ordinary", "batched"}[way], cold, warm)
							}
						}
						if tag := reads[1][1].response.Header().Get("ETag"); tag != "" {
							if polled, _ := countedMapRequest(context.Background(), handler, reader.login, questionMapTarget(kind, source.id), tag); polled.Code != http.StatusNotModified {
								t.Errorf("a poll holding the batched read's tag answered %d %s, want 304", polled.Code, polled.Body.String())
							}
						}
					})
				}
			}
		}
	}
	for way := range held {
		slices.Sort(held[way])
	}
	t.Logf("warm reads by the reader who may see each document held their connections a median of %s the ordinary way and %s batched, over %d reads each",
		held[0][len(held[0])/2], held[1][len(held[1])/2], len(held[1]))
}

// requireInventoryAnswer holds a read of the map of a source of kind on document to its body,
// document and validator: the reader who may see the document reads its questions, with a tag; one
// who may not reads a document version's map as no row's, an empty list with no tag, and any other
// source's as a source on no document, 404 with no tag.
func requireInventoryAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, kind string, document *questionMapInventoryDocument, visible bool) {
	t.Helper()
	tag := response.Header().Get("ETag")
	if !visible && kind != "artifact" {
		if response.Code != http.StatusNotFound || tag != "" {
			t.Errorf("%s answered %d with ETag %q: %s, want 404 with none", what, response.Code, tag, response.Body.String())
		}
		return
	}
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d: %s, want 200", what, response.Code, response.Body.String())
	}
	want := document.questions
	if !visible {
		want = []questionMapEntry{}
	}
	if answer := decodeBody[questionMapAnswer](t, response); answer.Document != document.spec || !slices.Equal(answer.Questions, want) {
		t.Errorf("%s answered %+v, want document %s with questions %+v", what, answer, document.spec, want)
	}
	if (tag != "") != visible {
		t.Errorf("%s answered ETag %q, want one only where the reader may see the document", what, tag)
	}
}
