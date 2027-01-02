//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/labelfold"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

func RoundTripStatementNames(t *testing.T, cut asof.Cut) (names map[string]string, descriptions map[string]bool) {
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
		"inboxsql.AskReplyChains": inboxsql.AskReplyChains, "routeRosterQuery": core.RouteRosterQueryForTest,
		"commentThreadRepliesQuery":     conversations.CommentThreadRepliesQueryForTest,
		"commentRowQuery":               conversationkit.CommentRowQueryForTest,
		"scopedCommentSideTablesQuery":  conversationkit.ScopedCommentSideTablesQueryForTest,
		"failedAttemptTimesSQL(target)": conversationkit.FailedAttemptTimesSQLForTest("target"),
		"inboxsql.GateReviews":          inboxsql.GateReviews, "inboxsql.GateVersions": inboxsql.GateVersions,
		"inboxsql.GateOpenAsks": inboxsql.GateOpenAsks, "inboxsql.GateOpenAsksAtCut": inboxsql.GateOpenAsksAtCut,
		"itemBlockRowsQueries(comment)": conversations.ItemBlockRowsQueriesForTest[refs.ItemComment],
		"asks.ThreadPageStatements":     asks.ThreadPageStatements[asks.StateAll],
		"asks.SnapshotTime":             asks.SnapshotTime,
		"myRepliesCountQuery":           inbox.MyRepliesCountQueryForTest, "myRepliesPageQuery": inbox.MyRepliesPageQueryForTest,
		"myAgentPageQuery": inbox.MyAgentPageQueryForTest(inbox.MyRepliesStateUnreadForTest, nil, true), "inboxsql.MyReplyAnswers": inboxsql.MyReplyAnswers,
		"inboxsql.PageCheckIns":                        inboxsql.PageCheckIns,
		"labelfold.IssueLabelsQuery":                   labelfold.IssueLabelsQuery,
		"artifactByIDStatement":                        core.ArtifactByIDStatementForTest,
		"asof.AsksWordingUnknownStatement":             asof.AsksWordingUnknownStatement,
		"asof.AskAnchorBlocksNotGivenStatement":        asof.AskAnchorBlocksNotGivenStatement,
		"asof.CommentBodiesNotGivenStatement":          asof.CommentBodiesNotGivenStatement,
		"asof.CommentAnchorsOrphanedNotGivenStatement": asof.CommentAnchorsOrphanedNotGivenStatement,
		"asof.CommentAnchorBlocksNotGivenStatement":    asof.CommentAnchorBlocksNotGivenStatement,
		"texttrees.ReadStatement":                      texttrees.ReadStatement,
		"pastWaitingOnStatement":                       core.PastWaitingOnStatementForTest,
		"seenAskStatement":                             core.SeenAskStatementForTest,
		"sightIssueStatement":                          core.SightIssueStatementForTest,
		"sightIssueNowStatement":                       core.SightIssueNowStatementForTest,
		"sightArtifactNowStatement":                    core.SightArtifactNowStatementForTest,
	} {
		add(name, sql)
	}
	add("server.ownerlessRefusal", `select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`)
	add("server.answerMessageIDAsMissing", `
			select (select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1),
			       exists (select 1 from public.messages m where m.id = $1)
		`)
	add(apitest.ClockRead, apiaccess.SelectNowQueryForTest)
	for _, sql := range []string{apitest.BeginRead, apitest.BeginSnapshot, apitest.CommitRead, apitest.RollbackRead} {
		add(sql, sql)
	}
	var batch pgx.Batch
	for _, kind := range []refs.ItemKind{refs.ItemAsk, refs.ItemComment} {
		if err := refs.QueueReplyBlocks(&batch, model.Actor{}, kind, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		add("refs.ReplyBlocksStatement("+string(kind)+")", batch.QueuedQueries[batch.Len()-1].SQL)
	}
	ids := []string{apitest.MissingReadID}
	kind := refs.ItemComment
	refs.QueueBlockEmbeddingStates(&batch, kind.WindowKind(), kind.WindowOwnerKey(apitest.MissingReadID), nil)
	add("refs.BlockEmbeddingStatesQuery", batch.QueuedQueries[batch.Len()-1].SQL)
	if err := refs.QueueItemMovedTo(&batch, model.ServerReader, graphstore.KindComment, apitest.MissingReadID, new(string)); err != nil {
		t.Fatal(err)
	}
	add("refs.QueueItemMovedTo", batch.QueuedQueries[batch.Len()-1].SQL)
	ctxs := []context.Context{t.Context()}
	if !cut.Time().IsZero() {
		ctxs = append(ctxs, asof.WithCut(t.Context(), cut))
	}
	for _, ctx := range ctxs {
		nameAskStatements(t, ctx, add)
	}
	for _, ids := range [][]string{ids, {apitest.MissingReadID, apitest.MissingReadID}} {
		from := batch.Len()
		if err := refs.QueueAskBacklinkCounts(t.Context(), &batch, model.Actor{}, ids, nil); err != nil {
			t.Fatal(err)
		}
		for _, queued := range batch.QueuedQueries[from:] {
			if bound := apitest.StatementBoundName(queued.SQL); bound != "" {
				add(bound, queued.SQL)
			} else {
				add("refs.QueueAskBacklinkCounts", queued.SQL)
			}
		}
	}
	probe := new(apitest.StatementProbe)
	_, _, _ = refs.Node(t.Context(), probe, model.ServerReader, "comment", apitest.MissingReadID, false)
	add("refs.loadCommentNodes", probe.Sql)
	probe = new(apitest.StatementProbe)
	_, _ = delivery.ResolveSessionTitles(t.Context(), probe, ids)
	add("resolveSessionTitlesQuery", probe.Sql)
	add("access.VisibleProjectsSQL", access.VisibleProjectsSQL)
	add("access.RosterSessionsSQL", access.RosterSessionsSQL)
	add("store.LocalSettingSQL", store.LocalSettingSQL)
	add("store.SavePlanCacheMode", store.SavePlanCacheMode)
	add("store.RestorePlanCacheMode", store.RestorePlanCacheMode)
	return names, descriptions
}

func NewReadWireRig(t *testing.T, database *store.Store, maxConns int32, options TestServerOptions) ReadWireRig {
	t.Helper()
	sent := new(storetest.SentStatements)
	recorded := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(maxConns), func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
	})
	options.Store, options.Identity, options.Settle = recorded, apitest.HeaderIdentity(database), time.Hour
	handler, _, _, served := NewRegisteredTestServer(t, options)
	testwait.Receive(t, "the recorded server's boot mark", api.ServerBootMarkForTest(served))
	return ReadWireRig{Handler: handler, Database: database, pool: recorded.Pool, sent: sent,
		prepared:    &apitest.PreparedTexts{ByConnection: map[int]map[string]bool{}},
		application: recorded.Pool.Config().ConnConfig.RuntimeParams["application_name"], Login: "alice"}
}

type ReadWireRig struct {
	Handler        http.Handler
	Database       *store.Store
	pool           *store.Pool
	sent           *storetest.SentStatements
	prepared       *apitest.PreparedTexts
	application    string
	Login          string
	ReadsDocuments bool
	AnchoredRoot   bool
}

func (r ReadWireRig) Acquire(t *testing.T) *store.JudgedConn {
	t.Helper()
	conn, err := r.pool.AcquireJudged(t.Context())
	if err != nil {
		t.Fatalf("acquire a request connection: %v", err)
	}
	return conn
}

func (r ReadWireRig) Request(t *testing.T, target string, trees bool) (*httptest.ResponseRecorder, apitest.SentRead) {
	t.Helper()
	for _, trip := range r.sent.RoundTripsSince(r.prepared.Read) {
		r.prepared.Add(trip)
	}
	before := r.prepared.Read
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, r.Login)
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	var read apitest.SentRead
	for _, trip := range r.sent.RoundTripsSince(before) {
		unprepared := r.prepared.Add(trip)
		if trip.ApplicationName != r.application {
			switch apitest.PoolUseOf(trip.ApplicationName) {
			case apitest.DocumentPool:
				read.Documents = append(read.Documents, trip)
			case apitest.UnknownPool:
				t.Errorf("GET %s ran beside a round trip on the pool %q, and apitest.PoolUseOf does not say whether a read waits for it: %v", target, trip.ApplicationName, trip)
			}
			continue
		}
		if len(trip.Statements) == 1 && trip.Statements[0].SQL == storetest.PoolPing {
			continue
		}
		if len(trip.Statements) == 1 && trip.Statements[0].ConnectHook() {
			continue
		}
		read.Trips = append(read.Trips, trip)
		read.Unprepared = append(read.Unprepared, unprepared...)
	}
	if len(read.Documents) != 0 && !r.ReadsDocuments {
		t.Errorf("GET %s sent %d round trips on the document store's pool, want none: %v", target, len(read.Documents), read.Documents)
	}
	if blind := r.sent.Blind(); len(blind) != 0 {
		t.Errorf("recorder missed wire data: %v", blind)
	}
	return response, read
}
