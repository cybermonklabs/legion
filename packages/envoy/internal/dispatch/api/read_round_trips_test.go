package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	singleAskRoute      = "/api/v1/asks/{id}"
	v2AskRoute          = "/api/v2/asks/{id}"
	issueAsksRoute      = "/api/v1/issues/{key}/asks"
	v2IssueAsksRoute    = "/api/v2/issues/{key}/asks"
	artifactAsksRoute   = "/api/v1/artifacts/{id}/asks"
	v2ArtifactAsksRoute = "/api/v2/artifacts/{id}/asks"
	myRepliesRoute      = "/api/v1/me/replies"
	myThreadsRoute      = "/api/v2/me/threads"
	openAsksRoute       = "/api/v1/asks/open"
	v2AsksRoute         = "/api/v2/asks"
	inboxRoute          = "/api/v1/inbox"
	v1CommentRoute      = "/api/v1/comments/{id}"
	v2CommentRoute      = "/api/v2/comments/{id}"
	activityForm        = "thread=1&order=activity"
	missingReadID       = "00000000-0000-4000-8000-000000000000"
	beginRead           = "begin read only"
	beginSnapshot       = "begin isolation level repeatable read read only"
	commitRead          = "commit"
	rollbackRead        = "rollback"
	clockRead           = "clock"
)

type readStage []string

type roundTripRoute struct {
	method, pattern, query string
	gates                  bool
	stages                 []readStage
}

func (r roundTripRoute) label() string {
	if r.query == "" {
		return r.method + " " + r.pattern
	}
	return r.method + " " + r.pattern + "?" + r.query
}

func (r roundTripRoute) target(c threadCorpus) string {
	id := c.ask
	switch r.pattern {
	case artifactAsksRoute, v2ArtifactAsksRoute:
		id = c.artifact
	case v1CommentRoute, v2CommentRoute:
		id = c.comment
	}
	target := strings.NewReplacer("{key}", c.issue, "{id}", id).Replace(r.pattern)
	if r.query != "" {
		target += "?" + r.query
	}
	return target
}

// sightGateStages are what the sight gate in front of every row's route reads before the handler
// runs (holdToSight), in an exchange of its own and as it stands now whatever cut the request reads
// at: the projects the caller sees (requestViewerOf, access.VisibleProjectsSQL). On an ask-by-id
// route the hidden-target check (withinSeenTarget) makes that read and the gate carries it. These
// rows' caller sees every row, so neither reads the row its path names.
var sightGateStages = []readStage{{"access.VisibleProjectsSQL"}}

var (
	askCountsStage         = readStage{"store.SaveStatementTimeout", "store.StatementTimeoutConfig", "refs.QueueAskBacklinkCounts", "store.RestoreStatementTimeout", "refs.AskPartRowsStatement"}
	askDetailsStage        = slices.Concat(readStage{"openedEventIDsStatement"}, askCountsStage)
	askListDetailsStage    = slices.Concat(askDetailsStage, readStage{"inboxsql.AskRewrites"})
	singleAskThreadStage   = readStage{"replyChainQuery(ask_id)", "askEditsAndRewriteStatement", "askAnswersStatement", "asks.FollowersQuery", "inboxsql.AskReaches"}
	listedAskThreadStage   = readStage{"inboxsql.AskReplyChains", "inboxsql.AskEdits", "inboxsql.AskFollowers", "inboxsql.AskReaches"}
	approvalGateStage      = readStage{"inboxsql.GateReviews", "inboxsql.GateOpenAsks", "inboxsql.GateVersions"}
	readReplySides         = readStage{"inboxsql.CommentSideTablesAtCut", "refs.ReplyBlocksStatement(ask)", "refs.ReplyBlocksStatement(comment)"}
	readDocumentStage      = readStage{"artifactByIDStatement"}
	readCommentStage       = readStage{"commentRowQuery", "commentThreadRepliesQuery"}
	readCommentBlocksStage = readStage{"itemBlockRowsQueries(comment)", "refs.loadCommentNodes"}
	commentAbsenceStage    = readStage{"asof.CommentAnchorsOrphanedNotGivenStatement", "asof.CommentAnchorBlocksNotGivenStatement", "asof.CommentBodiesNotGivenStatement"}
)

var roundTripRoutes = []roundTripRoute{
	{http.MethodGet, singleAskRoute, "", true, []readStage{slices.Concat(readStage{"askRowStatement"}, askCountsStage, singleAskThreadStage), readReplySides}},
	{http.MethodGet, v2AskRoute, "", true, []readStage{slices.Concat(readStage{"askV2RowsQuery(by id)"}, askDetailsStage, readStage{"inboxsql.AskRewrites"})}},
	{http.MethodGet, v2AskRoute, "include=thread", true, []readStage{slices.Concat(readStage{"askV2RowsQuery(by id)"}, askDetailsStage, singleAskThreadStage), readReplySides}},
	{http.MethodGet, issueAsksRoute, "", true, []readStage{{"listIssueAsksQueryAll"}, askListDetailsStage}},
	{http.MethodGet, issueAsksRoute, "thread=1", true, []readStage{{"listIssueAsksQueryAll"}, slices.Concat(askListDetailsStage, listedAskThreadStage, readStage{"askAnswersStatement"}), readReplySides}},
	{http.MethodGet, issueAsksRoute, activityForm, true, []readStage{{"askThreadPageQueryAll"}, slices.Concat(readStage{"askThreadRowsQuery"}, askListDetailsStage, listedAskThreadStage, readStage{"askAnswersStatement"}), readReplySides}},
	{http.MethodGet, v2IssueAsksRoute, "", true, []readStage{{"issueHeldV2Query", "askV2Read.ownerCountQuery(issue)", "askV2RowsQuery(issue)"}, askListDetailsStage}},
	{http.MethodGet, v2IssueAsksRoute, "include=thread", true, []readStage{{"issueHeldV2Query", "askV2Read.ownerCountQuery(issue)", "askV2RowsQuery(issue)"}, slices.Concat(askListDetailsStage, listedAskThreadStage, readStage{"askAnswersStatement"}), readReplySides}},
	{http.MethodGet, artifactAsksRoute, "", false, []readStage{readDocumentStage, {"listArtifactAsksQueryAll"}, askListDetailsStage}},
	{http.MethodGet, v2ArtifactAsksRoute, "", false, []readStage{slices.Concat(readDocumentStage, readStage{"askV2Read.ownerCountQuery(artifact)", "askV2RowsQuery(artifact)"}), askListDetailsStage}},
	{http.MethodGet, v2ArtifactAsksRoute, "include=thread", false, []readStage{slices.Concat(readDocumentStage, readStage{"askV2Read.ownerCountQuery(artifact)", "askV2RowsQuery(artifact)"}), slices.Concat(askListDetailsStage, listedAskThreadStage, readStage{"askAnswersStatement"}), readReplySides}},
	{http.MethodGet, myRepliesRoute, "", true, myRepliesStages(false, false)},
	{http.MethodGet, myRepliesRoute, "limit=50", true, myRepliesStages(true, false)},
	{http.MethodGet, myRepliesRoute, "kind=reply,agent&limit=50", true, myRepliesStages(true, true)},
	{http.MethodGet, myRepliesRoute, "kind=reply,agent&limit=50&offset=10000", false, myRepliesStages(true, true)},
	{http.MethodGet, myThreadsRoute, "", true, myRepliesStages(true, false)},
	{http.MethodGet, myThreadsRoute, "kind=reply,agent", true, myRepliesStages(true, true)},
	{http.MethodGet, openAsksRoute, "project=RINB", true, []readStage{{"openAsksStatement"}}},
	{http.MethodGet, openAsksRoute, "author_session=session-0123456789abcdef", true, []readStage{{"openAsksStatement"}}},
	{http.MethodGet, v2AsksRoute, "state=open&include=thread", true, v2InboxStages("all")},
	{http.MethodGet, v2AsksRoute, "state=open&include=thread&waiting_on=me", true, v2InboxStages("me")},
	{http.MethodGet, inboxRoute, "", true, inboxStages()},
	{http.MethodGet, inboxRoute, "assignee=me", true, inboxStages()},
	{http.MethodGet, inboxRoute, "project=RINB", true, inboxStages()},
	{http.MethodGet, inboxRoute, "project=RDOC", true, inboxStages()},
	{http.MethodGet, v1CommentRoute, "", true, []readStage{readCommentStage, readReplySides}},
	{http.MethodGet, v2CommentRoute, "", true, []readStage{readCommentStage, readReplySides}},
	{http.MethodGet, v2CommentRoute, "include=blocks", true, []readStage{{beginSnapshot}, slices.Concat(readCommentStage, readCommentBlocksStage), slices.Concat(readReplySides, readStage{"refs.BlockEmbeddingStatesQuery"}), {commitRead}}},
}

func myRepliesStages(count, agent bool) []readStage {
	page := readStage{clockRead}
	if count {
		page = append(page, "myRepliesCountQuery")
	}
	page = append(page, "myRepliesPageQuery")
	if agent {
		page = append(page, "myAgentPageQuery")
	}
	return []readStage{{beginSnapshot}, {"access.VisibleProjectsSQL"}, page, {"inboxsql.MyReplyAnswers", "resolveSessionTitlesQuery"}, {commitRead}}
}

func v2InboxStages(filter string) []readStage {
	return []readStage{{beginSnapshot}, {"askSnapshotV2Query", "askV2Read.countsQuery(" + filter + ")", "askV2RowsQuery(" + filter + ")"},
		slices.Concat(askListDetailsStage, listedAskThreadStage, readStage{"askAnswersStatement"}), readReplySides, {commitRead}}
}

func inboxStages() []readStage {
	return []readStage{{beginSnapshot}, {"inboxRowsQuery"}, slices.Concat(askListDetailsStage, listedAskThreadStage, approvalGateStage), readReplySides, {commitRead}}
}

func TestEachAskThreadAndInboxReadHasARoundTripRow(t *testing.T) {
	t.Parallel()
	// List the routes that must send a fixed number of round trips independently of the
	// measurement table, so deleting a measurement row cannot shorten the list.
	want := map[string][]string{
		singleAskRoute: {""}, v2AskRoute: {"", "include=thread"},
		issueAsksRoute: {"", "thread=1", activityForm}, v2IssueAsksRoute: {"", "include=thread"},
		myRepliesRoute: {"", "limit=50", "kind=reply,agent&limit=50"}, myThreadsRoute: {"", "kind=reply,agent"},
		openAsksRoute: {"project=RINB", "author_session=session-0123456789abcdef"},
		v2AsksRoute:   {"state=open&include=thread", "state=open&include=thread&waiting_on=me"},
		inboxRoute:    {"", "assignee=me", "project=RINB", "project=RDOC"}, v1CommentRoute: {""}, v2CommentRoute: {"", "include=blocks"},
	}
	declared := map[string]bool{}
	for _, route := range (&server{}).routes() {
		declared[route.Method+" "+route.Pattern] = true
	}
	seen := map[string]bool{}
	for _, row := range roundTripRoutes {
		if !declared[row.method+" "+row.pattern] {
			t.Errorf("no route declares %s %s", row.method, row.pattern)
		}
		query, err := url.ParseQuery(row.query)
		if err != nil {
			t.Errorf("%s: %v", row.label(), err)
		}
		key := row.method + " " + row.pattern + "?" + query.Encode()
		if seen[key] {
			t.Errorf("duplicate round-trip row: %s", row.label())
		}
		seen[key] = true
		if row.gates != (row.method == http.MethodGet && slices.Contains(want[row.pattern], row.query)) {
			t.Errorf("%s: gates fixed round trips = %t, disagrees with the required route list", row.label(), row.gates)
		}
	}
	for pattern, forms := range want {
		for _, form := range forms {
			query, _ := url.ParseQuery(form)
			if !seen[http.MethodGet+" "+pattern+"?"+query.Encode()] {
				t.Errorf("no round-trip row for GET %s?%s", pattern, form)
			}
		}
	}
}

// statementProbe reads statements from existing loader entry points that keep their SQL private.
// It refuses the query before any scan, never connects to a database, and checks that the loader
// really did reach its statement.
type statementProbe struct {
	sql string
}

var errStatementProbe = errors.New("round-trip test captured the SQL")

func (p *statementProbe) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	p.sql = sql
	return nil, errStatementProbe
}

func (p *statementProbe) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	p.sql = sql
	return p
}

func (*statementProbe) Scan(...any) error { return errStatementProbe }

// SendBatch makes the probe a queryer for a loader that takes one; no probed loader sends a batch.
func (*statementProbe) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	panic("round-trip test: a probed loader sent a batch")
}

func roundTripStatementNames(t *testing.T, cut asof.Cut) (names map[string]string, descriptions map[string]bool) {
	t.Helper()
	names, descriptions = map[string]string{}, map[string]bool{}
	add := func(name, sql string) {
		if sql == "" {
			t.Fatalf("%s did not provide a statement", name)
		}
		if prior := names[sql]; prior != "" && prior != name {
			t.Fatalf("%s and %s name the same SQL", name, prior)
		}
		names[sql] = name
		if !cut.Time().IsZero() {
			if bound, err := asof.Bind(sql, cut); err == nil && bound != sql {
				names[bound] = name
				descriptions[bound] = true
			}
		}
	}
	for name, sql := range map[string]string{
		"askEditsAndRewriteStatement": askEditsAndRewriteStatement, "inboxsql.AskRewrites": inboxsql.AskRewrites,
		"inboxsql.AskReaches":     inboxsql.AskReaches,
		"inboxsql.AskFollowers":   inboxsql.AskFollowers,
		"inboxsql.AskReplyChains": inboxsql.AskReplyChains, "routeRosterQuery": routeRosterQuery,
		"replyChainQuery(ask_id)":         fmt.Sprintf(replyChainQuery, "ask_id"),
		"commentThreadRepliesQuery":       commentThreadRepliesQuery,
		"commentRowQuery":                 commentRowQuery,
		"inboxsql.CommentSideTablesAtCut": inboxsql.CommentSideTablesAtCut,
		"inboxsql.GateReviews":            inboxsql.GateReviews, "inboxsql.GateVersions": inboxsql.GateVersions,
		"inboxsql.GateOpenAsks": inboxsql.GateOpenAsks, "inboxsql.GateOpenAsksAtCut": inboxsql.GateOpenAsksAtCut,
		"itemBlockRowsQueries(comment)": itemBlockRowsQueries[refs.ItemComment],
		"listIssueAsksQueryAll":         listIssueAsksQueryAll, "listArtifactAsksQueryAll": listArtifactAsksQueryAll,
		"askThreadPageQueryAll": askThreadPageQueryAll, "askThreadRowsQuery": askThreadRowsQuery,
		"issueHeldV2Query":    issueHeldV2Query,
		"askSnapshotV2Query":  askSnapshotV2Query,
		"myRepliesCountQuery": myRepliesCountQuery, "myRepliesPageQuery": myRepliesPageQuery,
		"myAgentPageQuery": myAgentPageQuery(myRepliesStateUnread, nil, true), "inboxsql.MyReplyAnswers": inboxsql.MyReplyAnswers,
		"artifactByIDStatement":                        artifactByIDStatement,
		"asof.AsksWordingUnknownStatement":             asof.AsksWordingUnknownStatement,
		"asof.AskAnchorBlocksNotGivenStatement":        asof.AskAnchorBlocksNotGivenStatement,
		"asof.CommentBodiesNotGivenStatement":          asof.CommentBodiesNotGivenStatement,
		"asof.CommentAnchorsOrphanedNotGivenStatement": asof.CommentAnchorsOrphanedNotGivenStatement,
		"asof.CommentAnchorBlocksNotGivenStatement":    asof.CommentAnchorBlocksNotGivenStatement,
		"texttrees.ReadStatement":                      texttrees.ReadStatement,
	} {
		add(name, sql)
	}
	add(clockRead, selectNowQuery)
	for _, sql := range []string{beginRead, beginSnapshot, commitRead, rollbackRead} {
		add(sql, sql)
	}
	// pgx retains at most 64 argument slots per connection. Name the release-time overwrite
	// for every possible slot count so the base report identifies it, rather than losing it
	// among unknown SQL. It belongs to no stage and fails any row that still sends it.
	for slots := 1; slots <= 64; slots++ {
		sql, _ := store.OverwriteArguments(slots)
		add("store.OverwriteArguments", sql)
	}
	add("openAsksStatement", openAsksStatement(false))
	add("openAsksStatement", openAsksStatement(true))
	add("inboxRowsQuery", inboxRowsQuery(true))
	add("inboxRowsQuery", inboxRowsQuery(false))
	var batch pgx.Batch
	for _, kind := range []refs.ItemKind{refs.ItemAsk, refs.ItemComment} {
		if err := refs.QueueReplyBlocks(&batch, model.Actor{}, kind, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		add("refs.ReplyBlocksStatement("+string(kind)+")", batch.QueuedQueries[batch.Len()-1].SQL)
	}
	ids := []string{missingReadID}
	asks.QueueFollowers(&batch, missingReadID, nil)
	add("asks.FollowersQuery", batch.QueuedQueries[batch.Len()-1].SQL)
	kind := refs.ItemComment
	refs.QueueBlockEmbeddingStates(&batch, kind.WindowKind(), kind.WindowOwnerKey(missingReadID), nil)
	add("refs.BlockEmbeddingStatesQuery", batch.QueuedQueries[batch.Len()-1].SQL)
	ctxs := []context.Context{t.Context()}
	if !cut.Time().IsZero() {
		ctxs = append(ctxs, asof.WithCut(t.Context(), cut))
	}
	for _, ctx := range ctxs {
		add("askRowStatement", askRowStatement(ctx))
		add("inboxsql.AskEdits", inboxsql.AskEdits(ctx))
		add("askAnswersStatement", askAnswersStatement(ctx))
		events.QueueOpenedEventIDs(ctx, &batch, ids, nil)
		add("openedEventIDsStatement", batch.QueuedQueries[batch.Len()-1].SQL)
	}
	refs.QueueAskPartRows(&batch, ids)
	add("refs.AskPartRowsStatement", batch.QueuedQueries[batch.Len()-1].SQL)
	for _, ids := range [][]string{ids, {missingReadID, missingReadID}} {
		from := batch.Len()
		if err := refs.QueueAskBacklinkCounts(t.Context(), &batch, model.Actor{}, ids, nil); err != nil {
			t.Fatal(err)
		}
		for _, queued := range batch.QueuedQueries[from:] {
			if bound := statementBoundName(queued.SQL); bound != "" {
				add(bound, queued.SQL)
			} else {
				add("refs.QueueAskBacklinkCounts", queued.SQL)
			}
		}
	}
	probe := new(statementProbe)
	_, _, _ = refs.Node(t.Context(), probe, model.Actor{}, "comment", missingReadID, false)
	add("refs.loadCommentNodes", probe.sql)
	probe = new(statementProbe)
	_, _ = delivery.ResolveSessionTitles(t.Context(), probe, ids)
	add("resolveSessionTitlesQuery", probe.sql)
	add("access.VisibleProjectsSQL", access.VisibleProjectsSQL)

	byID := askV2Read{order: "a.id", conditions: []string{"a.id = $1"}, arguments: []any{missingReadID}}
	sql, _ := askV2RowsQuery(byID, nil)
	add("askV2RowsQuery(by id)", sql)
	for _, owner := range []string{"issue", "artifact"} {
		read := askV2Read{order: "a.created_at, a.id", conditions: []string{"a." + owner + "_" + map[string]string{"issue": "key", "artifact": "id"}[owner] + " = $1"}, arguments: []any{missingReadID}}
		sql, _ := askV2RowsQuery(read, &pageQuery{})
		add("askV2RowsQuery("+owner+")", sql)
		add("askV2Read.ownerCountQuery("+owner+")", read.ownerCountQuery())
	}
	for _, filter := range []string{"all", "me"} {
		read := askV2Read{order: askListOrder(querySort{}), conditions: []string{askStateCondition("open", true)}}
		if filter == "me" {
			read.where(inboxsql.AskedOfPersonExpression + " = " + read.argument("alice"))
		}
		// listAsksV2 adds the caller's visibility after every filter.
		read.where(inboxsql.InboxAskVisible(access.ResolveArgumentSQL(read.argument(""))))
		sql, _ := askV2RowsQuery(read, &pageQuery{})
		add("askV2RowsQuery("+filter+")", sql)
		add("askV2Read.countsQuery("+filter+")", read.countsQuery())
	}
	return names, descriptions
}

type readWireRig struct {
	handler     http.Handler
	database    *store.Store
	pool        *store.Pool
	sent        *storetest.SentStatements
	application string
}

func newReadWireRig(t *testing.T, database *store.Store, maxConns int32, options testServerOptions) readWireRig {
	t.Helper()
	sent := new(storetest.SentStatements)
	recorded := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(maxConns), func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
	})
	options.store, options.identity, options.settle = recorded, headerIdentity(database), time.Hour
	handler, _, _, served := newRegisteredTestServer(t, options)
	// newTestServer uses this same constructor. Wait for its asynchronous boot mark before
	// counting: the event horizon's separate pool inherits the request pool's startup name.
	testwait.Receive(t, "the recorded server's boot mark", served.bootMark)
	return readWireRig{handler: handler, database: database, pool: recorded.Pool, sent: sent,
		application: recorded.Pool.Config().ConnConfig.RuntimeParams["application_name"]}
}

func (r readWireRig) acquire(t *testing.T) *pgxpool.Conn {
	t.Helper()
	conn, err := r.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire a request connection: %v", err)
	}
	return conn
}

func (r readWireRig) request(t *testing.T, target string, trees bool) (*httptest.ResponseRecorder, []storetest.RoundTrip) {
	t.Helper()
	before := r.sent.RoundTripCount()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	var exchanges []storetest.RoundTrip
	for _, trip := range r.sent.RoundTripsSince(before) {
		if trip.ApplicationName != r.application {
			continue
		}
		if len(trip.Statements) == 1 && trip.Statements[0].SQL == storetest.PoolPing {
			continue
		}
		if len(trip.Statements) == 1 && trip.Statements[0].ConnectHook() {
			continue
		}
		exchanges = append(exchanges, trip)
	}
	if blind := r.sent.Blind(); len(blind) != 0 {
		t.Errorf("recorder missed wire data: %v", blind)
	}
	return response, exchanges
}

type readExchange struct {
	connection             int
	kind                   string
	ran, prepared, refused []string
	closes                 int
}

func (x readExchange) String() string {
	return fmt.Sprintf("%d:%s ran=%v prepared=%v refused=%v closes=%d", x.connection, x.kind, x.ran, x.prepared, x.refused, x.closes)
}

type readMeasurement struct {
	exchanges                               []readExchange
	stages                                  []readStage
	stageConnections                        []int
	executing, preparing, describing, other int
	statements                              int
}

type readCounts struct {
	exchanges  [4]int
	statements int
}

func (c readCounts) roundTrips() int {
	return c.exchanges[0] + c.exchanges[1] + c.exchanges[2] + c.exchanges[3]
}

func (m readMeasurement) counts() readCounts {
	return readCounts{[4]int{m.executing, m.preparing, m.describing, m.other}, m.statements}
}

func measureRead(t *testing.T, names map[string]string, descriptions map[string]bool, trips []storetest.RoundTrip) readMeasurement {
	t.Helper()
	var result readMeasurement
	name := func(sql string) string {
		if known := names[sql]; known != "" {
			return known
		}
		compact := strings.Join(strings.Fields(sql), " ")
		compact = compact[:min(len(compact), 160)]
		t.Errorf("unnamed SQL: %q", compact)
		return "unknown(" + compact + ")"
	}
	for _, trip := range trips {
		x := readExchange{connection: trip.Connection, kind: string(trip.Kind), closes: trip.Closes}
		result.statements += len(trip.Statements)
		var stage readStage
		for _, statement := range trip.Statements {
			label := name(statement.SQL)
			stage = append(stage, label)
			if statement.Failed {
				if label != "routeRosterQuery" || statement.Code != "42P01" {
					t.Errorf("%s failed with SQLSTATE %s", label, statement.Code)
				}
				label += "!" + statement.Code
			}
			x.ran = append(x.ran, label)
		}
		described := len(trip.Prepared) > 0
		for _, sql := range trip.Prepared {
			described = described && descriptions[sql]
			x.prepared = append(x.prepared, name(sql))
		}
		for _, refusal := range trip.Refused {
			label := name(refusal.SQL)
			x.refused = append(x.refused, label+"!"+string(refusal.Phase)+":"+refusal.Code)
			if label != "routeRosterQuery" || refusal.Code != "42P01" {
				t.Errorf("unexpected statement refusal: %s", x.refused[len(x.refused)-1])
			}
			stage = append(stage, label)
		}
		switch {
		case len(trip.Statements) != 0:
			x.kind = "execute/" + x.kind
			result.executing++
		case described:
			x.kind = "describe/" + x.kind
			result.describing++
		case len(trip.Prepared) != 0:
			x.kind = "prepare/" + x.kind
			result.preparing++
		default:
			result.other++
		}
		if len(stage) > 0 {
			result.stages = append(result.stages, stage)
			result.stageConnections = append(result.stageConnections, trip.Connection)
		}
		result.exchanges = append(result.exchanges, x)
	}
	return result
}

func sameReadStage(got, want readStage) bool {
	left, right := slices.Clone(got), slices.Clone(want)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}

func requireReadStages(t *testing.T, read readMeasurement, want []readStage) {
	t.Helper()
	if !slices.EqualFunc(read.stages, want, sameReadStage) {
		t.Errorf("stage statements = %v, want %v; exchanges: %v", read.stages, want, read.exchanges)
	}
	requirePreparationPrecedesExecution(t, read)
}

func requirePreparationPrecedesExecution(t *testing.T, read readMeasurement) {
	t.Helper()
	for index, x := range read.exchanges {
		switch {
		case strings.HasPrefix(x.kind, "execute/"):
			continue
		case strings.HasPrefix(x.kind, "prepare/"), strings.HasPrefix(x.kind, "describe/"):
			if index+1 < len(read.exchanges) {
				next := read.exchanges[index+1]
				if next.connection == x.connection && strings.HasPrefix(next.kind, "execute/") &&
					slices.IndexFunc(x.prepared, func(sql string) bool {
						return !slices.ContainsFunc(next.ran, func(ran string) bool { return strings.SplitN(ran, "!", 2)[0] == sql })
					}) == -1 {
					continue
				}
			}
		}
		t.Errorf("exchange %d has no executing exchange for its stage on the same connection: %v", index+1, read.exchanges)
	}
}

func (r roundTripRoute) atCut() (status int, code string, stages []readStage) {
	switch {
	case strings.HasPrefix(r.pattern, "/api/v2/"):
		return http.StatusBadRequest, "QUERY_KEY_UNKNOWN", nil
	case r.pattern == myRepliesRoute:
		return http.StatusBadRequest, "AS_OF_NOT_SERVED", nil
	case r.query == activityForm:
		return http.StatusBadRequest, "AS_OF_NOT_SERVED", slices.Concat([]readStage{{clockRead}}, sightGateStages)
	}

	stages = make([]readStage, len(r.stages))
	for i, stage := range r.stages {
		for _, statement := range stage {
			switch statement {
			case "store.SaveStatementTimeout", "store.StatementTimeoutConfig", "refs.QueueAskBacklinkCounts",
				"store.RestoreStatementTimeout", "refs.AskPartRowsStatement", "inboxsql.AskRewrites":
				continue
			case "askEditsAndRewriteStatement":
				statement = "inboxsql.AskEdits"
			case "inboxsql.GateOpenAsks":
				statement = "inboxsql.GateOpenAsksAtCut"
			}
			stages[i] = append(stages[i], statement)
		}
		if slices.Contains(stage, "inboxsql.CommentSideTablesAtCut") {
			stages[i] = append(stages[i], commentAbsenceStage...)
		}
	}
	askAbsences := readStage{"asof.AsksWordingUnknownStatement", "asof.AskAnchorBlocksNotGivenStatement"}
	switch r.pattern {
	case singleAskRoute:
		stages[0] = append(stages[0], askAbsences...)
	case issueAsksRoute, artifactAsksRoute, inboxRoute:
		// The stage of the list's details: an artifact's list reads its document first, and the
		// Inbox opens its snapshot first.
		details := 1
		if r.pattern == artifactAsksRoute || r.pattern == inboxRoute {
			details = 2
		}
		stages[details] = append(stages[details], askAbsences...)
	}
	return http.StatusOK, "", stages
}

// expected is what a read of r answers at when: its status and code, and the stages it sends, the
// sight gate's stages and its own at the present, and what atCut gives at a cut.
func (r roundTripRoute) expected(when string) (stages []readStage, status int, code string) {
	if when == "cut" {
		status, code, stages = r.atCut()
		return stages, status, code
	}
	return slices.Concat(sightGateStages, r.stages), http.StatusOK, ""
}

// requireStages holds a read of r at when that answered status to stages, as expected gives them:
// at a cut an answered read to the sight gate's stages and each of stages in its transaction
// (requireCutStages), any other read to stages in order.
func (r roundTripRoute) requireStages(t *testing.T, read readMeasurement, when string, status int, stages []readStage) {
	t.Helper()
	if when == "cut" && status == http.StatusOK {
		requireCutStages(t, read, stages)
		return
	}
	requireReadStages(t, read, stages)
}

// requireCutStages holds a read at a cut to the clock read first, then the sight gate's stages
// (sightGateStages), then each of want in a read-only transaction of its own, except the
// stages between a {beginSnapshot} and a {commitRead} of want: those run in that one transaction,
// each statement in an exchange of its own on its connection.
func requireCutStages(t *testing.T, read readMeasurement, want []readStage) {
	t.Helper()
	requirePreparationPrecedesExecution(t, read)
	stages := read.stages
	if len(stages) == 0 || !sameReadStage(stages[0], readStage{clockRead}) {
		t.Errorf("cut gate did not read the clock first: %v", read.exchanges)
		return
	}
	at := 1
	for _, stage := range sightGateStages {
		if at >= len(stages) || !sameReadStage(stages[at], stage) {
			t.Errorf("want the sight gate's stage %v at exchange %d: %v", stage, at+1, read.exchanges)
			return
		}
		at++
	}
	snapshot := -1
	for _, stage := range want {
		if sameReadStage(stage, readStage{beginSnapshot}) || sameReadStage(stage, readStage{commitRead}) {
			if at >= len(stages) || !sameReadStage(stages[at], stage) {
				t.Errorf("want %v at exchange %d: %v", stage, at+1, read.exchanges)
				return
			}
			if snapshot >= 0 && read.stageConnections[at] != read.stageConnections[snapshot] {
				t.Errorf("cut snapshot moved connections before its commit: %v", read.exchanges)
			}
			snapshot = -1
			if stage[0] == beginSnapshot {
				snapshot = at
			}
			at++
			continue
		}
		first, end := at, at+len(stage)
		if snapshot < 0 {
			first, end = at+1, at+len(stage)+2
			if end > len(stages) || !sameReadStage(stages[at], readStage{beginRead}) || !sameReadStage(stages[end-1], readStage{rollbackRead}) {
				t.Errorf("want one read-only transaction of %v at exchange %d: %v", stage, at+1, read.exchanges)
				return
			}
		} else if end > len(stages) {
			t.Errorf("want %v in the cut snapshot at exchange %d: %v", stage, at+1, read.exchanges)
			return
		}
		connection := at
		if snapshot >= 0 {
			connection = snapshot
		}
		var statements readStage
		for index := first; index < end; index++ {
			if read.stageConnections[index] != read.stageConnections[connection] {
				t.Errorf("cut stage moved connections before its transaction ended: %v", read.exchanges)
			}
			if snapshot < 0 && index == end-1 {
				break
			}
			statement := stages[index]
			if len(statement) != 1 {
				t.Errorf("a cut sent several statements at once: %v; exchanges: %v", statement, read.exchanges)
			}
			statements = append(statements, statement...)
		}
		if !sameReadStage(statements, stage) {
			t.Errorf("cut stage = %v, want %v; exchanges: %v", statements, stage, read.exchanges)
		}
		at = end
	}
	if at != len(stages) {
		t.Errorf("cut sent extra exchanges after its last stage: %v", read.exchanges)
	}
}

func roundTripTable(t *testing.T, atCut bool) *strings.Builder {
	t.Helper()
	table := new(strings.Builder)
	when := "present"
	if atCut {
		when = "cut"
	}
	const heading = "| route and form | when | n | read | status | executing | prepare-only | describe | other | statements | exchanges |\n| --- | --- | ---: | --- | --- | ---: | ---: | ---: | ---: | ---: | --- |\n"
	testcleanup.Add(t, func() {
		path := os.Getenv("ROUND_TRIP_REPORT")
		if path == "" {
			t.Logf("round trips at the %s:\n%s%s", when, heading, table.String())
			return
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			t.Errorf("open round-trip report: %v", err)
			return
		}
		info, statErr := file.Stat()
		var writeErr error
		if statErr == nil && info.Size() == 0 {
			_, writeErr = file.WriteString(heading)
		}
		if statErr == nil && writeErr == nil {
			_, writeErr = file.WriteString(table.String())
		}
		writeErr = errors.Join(statErr, writeErr)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			t.Errorf("write round-trip report: %v", err)
		}
	})
	return table
}

func reportRead(table *strings.Builder, label string, n int, when, read string, status int, code string, m readMeasurement) {
	statusText := fmt.Sprint(status)
	if code != "" {
		statusText += " " + code
	}
	wire := make([]string, len(m.exchanges))
	for i, exchange := range m.exchanges {
		wire[i] = exchange.String()
	}
	fmt.Fprintf(table, "| %s | %s | %d | %s | %s | %d | %d | %d | %d | %d | %s |\n", label, when, n, read,
		statusText, m.executing, m.preparing, m.describing, m.other, m.statements, strings.ReplaceAll(strings.Join(wire, "; "), "|", "\\|"))
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAskReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripAskRow, nil, "reply-block-kinds")
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheDisplayTreeReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, nil, func(row roundTripRoute) bool { return row.pattern != inboxRoute })
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxDisplayTreeReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, nil, func(row roundTripRoute) bool { return row.pattern == inboxRoute })
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReplyThreadAndCommentReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripThreadRow, nil, "missing-roots", "stored-roster")
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, func(row roundTripRoute) bool { return row.pattern == inboxRoute }, nil)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAskReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripAskRow, nil)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReplyThreadAndCommentReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripThreadRow, nil)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripInbox(""), nil)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAssignedInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripInbox("assignee=me"), nil)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheProjectInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, func(row roundTripRoute) bool {
		return row.pattern == inboxRoute && strings.HasPrefix(row.query, "project=")
	}, nil)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheDisplayTreeReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, nil, func(row roundTripRoute) bool { return row.pattern != inboxRoute }, "reply-block-kinds")
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxDisplayTreeReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, nil, func(row roundTripRoute) bool { return row.pattern == inboxRoute })
}

func roundTripThreadRow(row roundTripRoute) bool {
	return !roundTripAskRow(row) && row.pattern != inboxRoute
}

func roundTripInbox(query string) func(roundTripRoute) bool {
	return func(row roundTripRoute) bool { return row.pattern == inboxRoute && row.query == query }
}

func roundTripAskRow(row roundTripRoute) bool {
	switch row.pattern {
	case singleAskRoute, v2AskRoute, issueAsksRoute, v2IssueAsksRoute, artifactAsksRoute, v2ArtifactAsksRoute:
		return true
	}
	return false
}

var roundTripCorpora = map[int]threadCorpus{}

func openRoundTripCorpus(t *testing.T, n int) (*store.Store, threadCorpus) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: fmt.Sprintf("the round-trip thread corpus of %d items of each kind (seedThreadCorpus)", n),
		Fill: func(_ context.Context, database *store.Store) error {
			handler, _, served, stop := newStoppableTestServer(t, testServerOptions{store: database, settle: time.Hour})
			defer stop()
			served.suggestionTimeout = spentRelatedAllowance
			roundTripCorpora[n] = seedThreadCorpus(t, handler, database, n)
			return nil
		},
	})
	corpus, seeded := roundTripCorpora[n]
	if !seeded {
		t.Fatalf("the round-trip corpus of %d items has a template and no corpus", n)
	}
	return database, corpus
}

func testRoundTripReads(t *testing.T, atCut bool, rows, trees func(roundTripRoute) bool, extras ...string) {
	t.Helper()
	table := roundTripTable(t, atCut)
	when := "present"
	if atCut {
		when = "cut"
	}
	counts := map[string]readCounts{}
	for _, n := range []int{1, 1000} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			database, corpus := openRoundTripCorpus(t, n)
			var cut asof.Cut
			if atCut {
				cut = databaseCut(t, database)
			}
			names, descriptions := roundTripStatementNames(t, cut)
			rig := newReadWireRig(t, database, 2, testServerOptions{})
			// Start both connections before taking any readings; each has its own pgx cache.
			first, second := rig.acquire(t), rig.acquire(t)
			first.Release()
			second.Release()
			for _, row := range roundTripRoutes {
				if rows == nil || !rows(row) {
					continue
				}
				t.Run(row.label(), func(t *testing.T) {
					target := row.target(corpus)
					if atCut {
						target = withAsOf(t, target, cut)
					}
					runRoundTripRow(t, rig, table, row, target, n, when, names, descriptions, counts)
				})
			}
			testExtraRoundTripRows(t, rig, corpus, cut, n, trees, extras, table, names, descriptions, counts)
		})
	}
}

func runRoundTripRow(t *testing.T, rig readWireRig, table *strings.Builder, row roundTripRoute, target string, n int,
	when string, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	stages, status, code := row.expected(when)
	// Leave one connection free for a request, then acquire that connection before releasing the
	// other one. This warms both caches independently, including the statements bound to this cut.
	held := rig.acquire(t)
	defer func() { held.Release() }()
	seen := map[int]bool{}
	for lap := range 2 {
		for lane := range 2 {
			response, trips := rig.request(t, target, false)
			m := measureRead(t, names, descriptions, trips)
			gotCode := reportReadResponse(t, table, row.label(), n, when, fmt.Sprintf("%d.%d", lap+1, lane+1), response, m, status, code)
			if len(trips) != 0 {
				seen[trips[0].Connection] = true
			}
			row.requireStages(t, m, when, status, stages)
			if lap == 1 {
				compareRoundTripSizes(t, counts, fmt.Sprintf("%s (connection %d)", row.label(), lane+1), n, m)
				requireDetailReadIDs(t, row, n, when, trips, names)
				if m.preparing != 0 || m.describing != 0 {
					t.Errorf("warm read still prepared or described SQL: %v", m.exchanges)
				}
				if row.pattern == inboxRoute && row.query == "project=RINB" && gotCode == "" {
					requireInboxDeliveryIDs(t, trips, names, 2*n)
				}
			}
			next := rig.acquire(t)
			held.Release()
			held = next
		}
	}
	if len(seen) != 2 && (status == http.StatusOK || len(stages) != 0) {
		t.Errorf("read used %d request connections, want both", len(seen))
	}
}

func reportReadResponse(t *testing.T, table *strings.Builder, label string, n int, when, pass string,
	response *httptest.ResponseRecorder, result readMeasurement, status int, code string) string {
	t.Helper()
	gotCode := ""
	if response.Code >= 400 {
		gotCode = gateRefusalOf(response).Code
	}
	reportRead(table, label, n, when, pass, response.Code, gotCode, result)
	if response.Code != status || (code != "" && code != gotCode) {
		body := response.Body.String()
		t.Errorf("answer = %d %s (%s), want %d %s; exchanges: %v", response.Code, gotCode, body[:min(len(body), 500)], status, code, result.exchanges)
	}
	return gotCode
}

func compareRoundTripSizes(t *testing.T, counts map[string]readCounts, label string, n int, m readMeasurement) {
	t.Helper()
	if n == 1 {
		counts[label] = m.counts()
	} else if small, ok := counts[label]; !ok || small != m.counts() {
		got := m.counts()
		t.Errorf("%s: n=%d sent %d round trips and %d statements, want n=1: %d round trips and %d statements (recorded %t); exchanges: %v",
			label, n, got.roundTrips(), got.statements, small.roundTrips(), small.statements, ok, m.exchanges)
	}
}

// Check that the compared reads exercised both empty and populated ID lists, not just
// the same statements over two fixture sizes.
func requireDetailReadIDs(t *testing.T, route roundTripRoute, n int, when string, trips []storetest.RoundTrip, names map[string]string) {
	t.Helper()
	wantIDs := map[string]bool{}
	switch {
	case when == "cut" && (route.pattern == singleAskRoute || route.pattern == v1CommentRoute):
		for _, statement := range commentAbsenceStage {
			wantIDs[statement] = n > 1
		}
	case when == "present" && (route.pattern == myRepliesRoute || route.pattern == myThreadsRoute) &&
		strings.Contains(route.query, "kind=reply,agent") && !strings.Contains(route.query, "offset="):
		wantIDs["inboxsql.MyReplyAnswers"] = n > 1
		wantIDs["resolveSessionTitlesQuery"] = n > 1
	default:
		return
	}
	for _, trip := range trips {
		for _, statement := range trip.Statements {
			name := names[statement.SQL]
			want, check := wantIDs[name]
			if !check {
				continue
			}
			ids, decoded := statement.Strings(0)
			hasIDs := len(ids) != 0
			if !decoded && name == "resolveSessionTitlesQuery" {
				// The unnamed statement sends this text array without a type OID or a SQL cast.
				value, nonnull := statement.Text(0)
				decoded = nonnull && strings.HasPrefix(value, "{")
				hasIDs = value != "{}"
			}
			if !decoded || hasIDs != want {
				t.Errorf("%s bound IDs: nonempty=%t, decoded=%t, want nonempty=%t", name, hasIDs, decoded, want)
			}
			if !want && statement.Rows != 0 {
				t.Errorf("%s returned %d rows for an empty ID list", name, statement.Rows)
			}
		}
	}
}

func requireInboxDeliveryIDs(t *testing.T, trips []storetest.RoundTrip, names map[string]string, want int) {
	t.Helper()
	count := 0
	for _, trip := range trips {
		for _, statement := range trip.Statements {
			if names[statement.SQL] != "inboxsql.CommentSideTablesAtCut" {
				continue
			}
			ids, ok := statement.Strings(0)
			if !ok || len(ids) != want {
				t.Errorf("Inbox deliveries bound %d reply IDs (decoded %t), want %d", len(ids), ok, want)
			}
			count++
		}
	}
	if count != 1 {
		t.Errorf("Inbox read sent %d deliveries statements, want 1", count)
	}
}

var statementTimeoutConfigPrefix = strings.TrimSuffix(store.StatementTimeoutConfig(time.Millisecond), "1', true)")

func statementBoundName(sql string) string {
	switch {
	case sql == store.SaveStatementTimeout:
		return "store.SaveStatementTimeout"
	case sql == store.RestoreStatementTimeout:
		return "store.RestoreStatementTimeout"
	case strings.HasPrefix(sql, statementTimeoutConfigPrefix):
		return "store.StatementTimeoutConfig"
	}
	return ""
}
