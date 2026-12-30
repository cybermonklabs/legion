//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

func RoundTripStatementNames(t *testing.T, texts apitest.RequestPoolTexts, cut asof.Cut) (names map[string]string, descriptions map[string]bool) {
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
		"askEditsAndRewriteStatement": api.AskEditsAndRewriteStatementForTest, "inboxsql.AskRewrites": inboxsql.AskRewrites,
		"inboxsql.AskReaches":     inboxsql.AskReaches,
		"inboxsql.AskFollowers":   inboxsql.AskFollowers,
		"inboxsql.AskReplyChains": inboxsql.AskReplyChains, "routeRosterQuery": core.RouteRosterQueryForTest,
		"replyChainQuery(ask_id)":       fmt.Sprintf(core.ReplyChainQueryForTest, "ask_id"),
		"commentThreadRepliesQuery":     api.CommentThreadRepliesQueryForTest,
		"commentRowQuery":               core.CommentRowQueryForTest,
		"scopedCommentSideTablesQuery":  core.ScopedCommentSideTablesQueryForTest,
		"failedAttemptTimesSQL(target)": core.FailedAttemptTimesSQLForTest("target"),
		"inboxsql.GateReviews":          inboxsql.GateReviews, "inboxsql.GateVersions": inboxsql.GateVersions,
		"inboxsql.GateOpenAsks": inboxsql.GateOpenAsks, "inboxsql.GateOpenAsksAtCut": inboxsql.GateOpenAsksAtCut,
		"itemBlockRowsQueries(comment)": api.ItemBlockRowsQueriesForTest[refs.ItemComment],
		"readerIssueAsksQueryAll":       core.ReaderIssueAsksQueryAllForTest, "readerArtifactAsksQueryAll": core.ReaderArtifactAsksQueryAllForTest,
		"askThreadPageQueryAll": api.AskThreadPageQueryAllForTest, "askThreadRowsQuery": api.AskThreadRowsQueryForTest,
		"issueHeldQuery":      core.IssueHeldQueryForTest,
		"askSnapshotV2Query":  api.AskSnapshotV2QueryForTest,
		"myRepliesCountQuery": api.MyRepliesCountQueryForTest, "myRepliesPageQuery": api.MyRepliesPageQueryForTest,
		"myAgentPageQuery": api.MyAgentPageQueryForTest(api.MyRepliesStateUnreadForTest, nil, true), "inboxsql.MyReplyAnswers": inboxsql.MyReplyAnswers,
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
	} {
		add(name, sql)
	}
	add("server.ownerlessRefusal", `select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`)
	add("server.answerMessageIDAsMissing", `
			select (select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1),
			       exists (select 1 from public.messages m where m.id = $1)
		`)
	add(apitest.ClockRead, api.SelectNowQueryForTest)
	for _, sql := range []string{apitest.BeginRead, apitest.BeginSnapshot, apitest.CommitRead, apitest.RollbackRead} {
		add(sql, sql)
	}
	add(apitest.NoReaderSettings, texts.NoReader)
	add(apitest.ReaderSettings, texts.Reader)
	add(apitest.SwitchToOwner, texts.ToOwner)
	add(apitest.SwitchBack, texts.Back)
	add("openAsksStatement", api.OpenAsksStatementForTest(false))
	add("openAsksStatement", api.OpenAsksStatementForTest(true))
	add("inboxRowsQuery", api.InboxRowsQueryForTest(true))
	add("inboxRowsQuery", api.InboxRowsQueryForTest(false))
	var batch pgx.Batch
	for _, kind := range []refs.ItemKind{refs.ItemAsk, refs.ItemComment} {
		if err := refs.QueueReplyBlocks(&batch, model.Actor{}, kind, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		add("refs.ReplyBlocksStatement("+string(kind)+")", batch.QueuedQueries[batch.Len()-1].SQL)
	}
	ids := []string{apitest.MissingReadID}
	asks.QueueFollowers(&batch, apitest.MissingReadID, nil)
	add("asks.FollowersQuery", batch.QueuedQueries[batch.Len()-1].SQL)
	kind := refs.ItemComment
	refs.QueueBlockEmbeddingStates(&batch, kind.WindowKind(), kind.WindowOwnerKey(apitest.MissingReadID), nil)
	add("refs.BlockEmbeddingStatesQuery", batch.QueuedQueries[batch.Len()-1].SQL)
	ctxs := []context.Context{t.Context()}
	if !cut.Time().IsZero() {
		ctxs = append(ctxs, asof.WithCut(t.Context(), cut))
	}
	for _, ctx := range ctxs {
		add("askRowStatement", api.AskRowStatementForTest(ctx))
		add("inboxsql.AskEdits", inboxsql.AskEdits(ctx))
		add("askAnswersStatement", core.AskAnswersStatementForTest(ctx))
		events.QueueOpenedEventIDs(ctx, &batch, ids, nil)
		add("openedEventIDsStatement", batch.QueuedQueries[batch.Len()-1].SQL)
	}
	refs.QueueAskPartRows(&batch, ids)
	add("refs.AskPartRowsStatement", batch.QueuedQueries[batch.Len()-1].SQL)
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
	add("localSettingSQL", core.LocalSettingSQLForTest)

	byID := *core.NewAskV2ReadForTest(core.AskV2ReadFieldsForTest{Order: "a.id", Conditions: []string{"a.id = $1"}, Arguments: []any{apitest.MissingReadID}, ScopeFor: &model.Actor{}})
	sql, _ := core.AskV2RowsQueryForTest(byID, nil)
	add("askV2RowsQuery(by id)", sql)
	for _, owner := range []string{"issue", "artifact"} {
		read := *core.NewAskV2ReadForTest(core.AskV2ReadFieldsForTest{Order: "a.created_at, a.id", Conditions: []string{"a." + owner + "_" + map[string]string{"issue": "key", "artifact": "id"}[owner] + " = $1"}, Arguments: []any{apitest.MissingReadID}, ScopeFor: &model.Actor{}})
		sql, _ := core.AskV2RowsQueryForTest(read, &core.PageQueryForTest{})
		add("askV2RowsQuery("+owner+")", sql)
		add("askV2Read.ownerCountQuery("+owner+")", core.AskV2ReadOwnerCountQueryForTest(read))
	}
	for _, filter := range []string{"all", "me"} {
		for _, projects := range [][]string{nil, {"RINB"}} {
			read := *core.NewAskV2ReadForTest(core.AskV2ReadFieldsForTest{Order: api.AskListOrderForTest(core.QuerySort{}), Conditions: []string{core.AskStateConditionForTest("open", true)}, ScopeFor: &model.Actor{}})
			if projects != nil {
				core.AskV2ReadWhereForTest(&read, inboxsql.AskOwnerProject+" = any("+core.AskV2ReadArgumentForTest(&read, projects)+"::text[])")
			}
			if filter == "me" {
				core.AskV2ReadWhereForTest(&read, inboxsql.AskedOfPersonExpression+" = "+core.AskV2ReadArgumentForTest(&read, "alice"))
			}
			core.AskV2ReadWhereForTest(&read, inboxsql.InboxAskVisible(core.AskV2ReadArgumentForTest(&read, "")))
			sql, _ := core.AskV2RowsQueryForTest(read, &core.PageQueryForTest{})
			add("askV2RowsQuery("+filter+")", sql)
			add("askV2Read.countsQuery("+filter+")", core.AskV2ReadCountsQueryForTest(read))
		}
	}
	return names, descriptions
}

type ReadWireRig struct {
	Handler        http.Handler
	Database       *store.Store
	pool, requests *store.Pool
	Texts          apitest.RequestPoolTexts
	sent           *storetest.SentStatements
	arguments      *storetest.LargeArguments
	prepared       *apitest.PreparedTexts
	application    string
	Login          string
	ReadsDocuments bool
	AnchoredRoot   bool
}

func NewReadWireRig(t *testing.T, database *store.Store, maxConns int32, options TestServerOptions) ReadWireRig {
	t.Helper()
	sent, arguments := new(storetest.SentStatements), storetest.NewLargeArguments()
	recorded := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(maxConns), func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, arguments)
	})
	options.Store, options.Identity, options.Settle = recorded, apitest.HeaderIdentity(database), time.Hour
	handler, _, _, served := NewRegisteredTestServer(t, options)
	testwait.Receive(t, "the recorded server's boot mark", api.ServerBootMarkForTest(served))
	return ReadWireRig{Handler: handler, Database: database, pool: recorded.Pool, requests: api.ServerDepsForTest(served).Store.Pool, sent: sent, arguments: arguments,
		Texts:       apitest.LearnRequestPoolTexts(t, database),
		prepared:    &apitest.PreparedTexts{ByConnection: map[int]map[string]bool{}},
		application: recorded.Pool.Config().ConnConfig.RuntimeParams["application_name"], Login: "alice"}
}

func (r ReadWireRig) Acquire(t *testing.T) apitest.HeldLane {
	t.Helper()
	system, err := r.pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire a system connection: %v", err)
	}
	request, err := r.requests.Begin(store.WithViewer(t.Context(), store.Viewer{}))
	if err != nil {
		system.Release()
		t.Fatalf("acquire a request connection: %v", err)
	}
	return apitest.HeldLane{System: system, Request: request}
}

func (r ReadWireRig) Request(t *testing.T, target string, trees bool) (*httptest.ResponseRecorder, apitest.SentRead) {
	t.Helper()
	for _, trip := range r.sent.RoundTripsSince(r.prepared.Read) {
		r.prepared.Add(trip)
	}
	before := r.prepared.Read
	measured := fmt.Sprintf("%s after %d round trips", target, before)
	r.arguments.Begin(measured)
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, r.Login)
	if trees {
		request.Header.Set(core.DisplayTreesHeaderForTest, "1")
	}
	response := httptest.NewRecorder()
	r.Handler.ServeHTTP(response, request)
	read := apitest.SentRead{LargestArgumentBytes: r.arguments.Largest(measured)}
	for _, trip := range r.sent.RoundTripsSince(before) {
		unprepared := r.prepared.Add(trip)
		r.Texts.SplitBegin(trip)
		if strings.HasSuffix(trip.ApplicationName, apitest.DocumentStorePool) {
			read.Documents = append(read.Documents, trip)
			continue
		}
		if trip.ApplicationName != r.application {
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
		for _, statement := range trip.Statements {
			read.LargestArgumentBytes = max(read.LargestArgumentBytes, statement.ArgumentBytes())
		}
	}
	if len(read.Documents) != 0 && !r.ReadsDocuments {
		t.Errorf("GET %s sent %d round trips on the document store's pool, want none: %v", target, len(read.Documents), read.Documents)
	}
	if blind := r.sent.Blind(); len(blind) != 0 {
		t.Errorf("recorder missed wire data: %v", blind)
	}
	return response, read
}
