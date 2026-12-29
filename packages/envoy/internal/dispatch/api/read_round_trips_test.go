package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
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
	noReaderSettings    = "store.settingsSQL(no reader)"
	readerSettings      = "store.settingsSQL(reader)"
	switchToOwner       = "store.switchToOwnerSQL"
	switchBack          = "store.switchBackSQL"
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

var (
	sightGateStages    = []readStage{{"access.VisibleProjectsSQL"}}
	commentGuardStages = []readStage{{"server.ownerlessRefusal"}, {"server.answerMessageIDAsMissing"}}
	snapshotStages     = []readStage{{beginSnapshot, noReaderSettings}, {switchToOwner, "access.VisibleProjectsSQL", switchBack}, {readerSettings}}
)

func onRequestPool(stages ...readStage) []readStage {
	var sent []readStage
	inSnapshot := false
	for _, stage := range stages {
		switch {
		case sameReadStage(stage, readStage{beginSnapshot}):
			inSnapshot = true
			sent = append(sent, snapshotStages...)
		case inSnapshot:
			inSnapshot = !sameReadStage(stage, readStage{commitRead})
			sent = append(sent, stage)
		default:
			sent = append(sent, slices.Concat(readStage{readerSettings}, stage))
		}
	}
	return sent
}

var (
	askCountsStage       = readStage{"store.SaveStatementTimeout", "store.StatementTimeoutConfig", "refs.QueueAskBacklinkCounts", "store.RestoreStatementTimeout", "refs.AskPartRowsStatement"}
	askDetailsStage      = slices.Concat(readStage{"openedEventIDsStatement"}, askCountsStage)
	askListDetailsStage  = slices.Concat(askDetailsStage, readStage{"inboxsql.AskRewrites"})
	singleAskThreadStage = readStage{"replyChainQuery(ask_id)", "askEditsAndRewriteStatement", "askAnswersStatement", "asks.FollowersQuery", "inboxsql.AskReaches"}
	listedAskThreadStage = readStage{"inboxsql.AskReplyChains", "inboxsql.AskEdits", "inboxsql.AskFollowers", "inboxsql.AskReaches"}
	approvalGateStage    = readStage{"inboxsql.GateReviews", "inboxsql.GateOpenAsks", "inboxsql.GateVersions"}
	readReplySides       = readStage{"scopedCommentSideTablesQuery", "failedAttemptTimesSQL(target)", "refs.ReplyBlocksStatement(ask)", "refs.ReplyBlocksStatement(comment)"}
	readDocumentStage    = readStage{"artifactByIDStatement"}
	readCommentStage     = readStage{"commentRowQuery", "commentThreadRepliesQuery"}
	commentAbsenceStage  = readStage{"asof.CommentAnchorsOrphanedNotGivenStatement", "asof.CommentAnchorBlocksNotGivenStatement", "asof.CommentBodiesNotGivenStatement"}
)

var roundTripRoutes = []roundTripRoute{
	{http.MethodGet, singleAskRoute, "", true, []readStage{slices.Concat(readStage{"askRowStatement", "localSettingSQL"}, askCountsStage, readStage{"localSettingSQL"}, singleAskThreadStage), readReplySides}},
	{http.MethodGet, v2AskRoute, "", true, []readStage{slices.Concat(readStage{"askV2RowsQuery(by id)"}, askDetailsStage, readStage{"inboxsql.AskRewrites"})}},
	{http.MethodGet, v2AskRoute, "include=thread", true, []readStage{slices.Concat(readStage{"askV2RowsQuery(by id)"}, askDetailsStage, singleAskThreadStage), readReplySides}},
	{http.MethodGet, issueAsksRoute, "", true, []readStage{{"readerIssueAsksQueryAll"}, askListDetailsStage}},
	{http.MethodGet, issueAsksRoute, "thread=1", true, []readStage{{"readerIssueAsksQueryAll"}, slices.Concat(askListDetailsStage, listedAskThreadStage, readStage{"askAnswersStatement"}), readReplySides}},
	{http.MethodGet, issueAsksRoute, activityForm, true, []readStage{{"askThreadPageQueryAll"}, slices.Concat(readStage{"askThreadRowsQuery"}, askListDetailsStage, listedAskThreadStage, readStage{"askAnswersStatement"}), readReplySides}},
	{http.MethodGet, v2IssueAsksRoute, "", true, []readStage{{"issueHeldQuery", "askV2Read.ownerCountQuery(issue)", "askV2RowsQuery(issue)"}, askListDetailsStage}},
	{http.MethodGet, v2IssueAsksRoute, "include=thread", true, []readStage{{"issueHeldQuery", "askV2Read.ownerCountQuery(issue)", "askV2RowsQuery(issue)"}, slices.Concat(askListDetailsStage, listedAskThreadStage, readStage{"askAnswersStatement"}), readReplySides}},
	{http.MethodGet, artifactAsksRoute, "", false, []readStage{readDocumentStage, {"readerArtifactAsksQueryAll"}, askListDetailsStage}},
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
	{http.MethodGet, v2AsksRoute, "project=RINB&state=open&include=thread", true, v2InboxStages("all")},
	{http.MethodGet, v2AsksRoute, "project=RINB&state=open&include=thread&waiting_on=me", true, v2InboxStages("me")},
	{http.MethodGet, inboxRoute, "", true, inboxStages()},
	{http.MethodGet, inboxRoute, "assignee=me", true, inboxStages()},
	{http.MethodGet, inboxRoute, "project=RINB", true, inboxStages()},
	{http.MethodGet, inboxRoute, "project=RDOC", true, inboxStages()},
	{http.MethodGet, v1CommentRoute, "", true, slices.Concat(commentGuardStages, []readStage{readCommentStage, readReplySides})},
	{http.MethodGet, v2CommentRoute, "", true, slices.Concat(commentGuardStages, []readStage{readCommentStage, readReplySides})},
	{http.MethodGet, v2CommentRoute, "include=blocks", true, slices.Concat(commentGuardStages, []readStage{{beginSnapshot}, readCommentStage, readReplySides, {"itemBlockRowsQueries(comment)"}, {"refs.loadCommentNodes"}, {"refs.BlockEmbeddingStatesQuery"}, {commitRead}})},
}

func (r roundTripRoute) missingRootStages() []readStage {
	if r.pattern == v1CommentRoute || r.pattern == v2CommentRoute {
		return r.stages[:len(commentGuardStages)+1]
	}
	return r.stages[:1]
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
	return []readStage{{beginSnapshot}, page, {"inboxsql.MyReplyAnswers", "resolveSessionTitlesQuery"}, {commitRead}}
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
	want := map[string][]string{
		singleAskRoute: {""}, v2AskRoute: {"", "include=thread"},
		issueAsksRoute: {"", "thread=1", activityForm}, v2IssueAsksRoute: {"", "include=thread"},
		myRepliesRoute: {"", "limit=50", "kind=reply,agent&limit=50"}, myThreadsRoute: {"", "kind=reply,agent"},
		openAsksRoute: {"project=RINB", "author_session=session-0123456789abcdef"},
		v2AsksRoute:   {"project=RINB&state=open&include=thread", "project=RINB&state=open&include=thread&waiting_on=me"},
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

type statementProbe struct {
	sql  string
	args []any
}

var errStatementProbe = errors.New("round-trip test captured the SQL")

func (p *statementProbe) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	p.sql, p.args = sql, args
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

type requestPoolTexts struct {
	noReader, reader, toOwner, back string
	anyReader                       *regexp.Regexp
}

var statementPlaceholder = regexp.MustCompile(`\\\$[0-9]+`)

func learnRequestPoolTexts(t *testing.T, database *store.Store) requestPoolTexts {
	t.Helper()
	sent := new(storetest.SentStatements)
	requests := storetest.Request(t, storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1)))
	reader, err := store.Prepare(store.Viewer{Person: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	const ownerRead = "select 1"
	ctx := store.WithTransactionViewerSource(store.WithViewer(t.Context(), store.Viewer{}),
		func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
			err := store.AsOwnerIn(ctx, tx, store.OwnerReadsAccess, func(q store.Queryer) error {
				return q.QueryRow(ctx, ownerRead).Scan(new(int))
			})
			return ctx, reader, err
		})
	before := sent.RoundTripCount()
	tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("open a snapshot on a request pool: %v", err)
	}
	var ran []readStage
	for _, trip := range sent.RoundTripsSince(before) {
		var stage readStage
		for _, statement := range trip.Statements {
			if statement.SQL != storetest.PoolPing {
				stage = append(stage, statement.SQL)
			}
		}
		if len(stage) != 0 {
			ran = append(ran, stage)
		}
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatalf("end the snapshot: %v", err)
	}
	if len(ran) != 3 || len(ran[0]) != 2 || ran[0][0] != ran[0][1] || len(ran[1]) != 3 || ran[1][1] != ownerRead || len(ran[2]) != 1 {
		t.Fatalf("a request pool opened a snapshot with %q, want its begin and settings in one text, a read between two role switches, and the reader's settings", ran)
	}
	begin, noReader, _ := strings.Cut(ran[0][0], "; ")
	texts := requestPoolTexts{noReader: noReader, toOwner: ran[1][0], back: ran[1][2], reader: ran[2][0]}
	texts.anyReader = regexp.MustCompile("^" + statementPlaceholder.ReplaceAllLiteralString(regexp.QuoteMeta(texts.reader), `'(?:[^']|'')*'`) + "$")
	if begin != beginSnapshot || !texts.anyReader.MatchString(noReader) {
		t.Fatalf("a request pool opened a snapshot with %q, want %q and the settings of %q with no reader", ran[0][0], beginSnapshot, texts.reader)
	}
	return texts
}

func (p requestPoolTexts) splitBegin(trip storetest.RoundTrip) {
	if trip.Kind != storetest.RoundTripSimple || len(trip.Statements) != 2 {
		return
	}
	whole := trip.Statements[0].SQL
	begin, settings, _ := strings.Cut(whole, "; ")
	if trip.Statements[1].SQL != whole || !p.anyReader.MatchString(settings) {
		return
	}
	if settings != p.noReader {
		settings = p.reader
	}
	trip.Statements[0].SQL, trip.Statements[1].SQL = begin, settings
}

func roundTripStatementNames(t *testing.T, texts requestPoolTexts, cut asof.Cut) (names map[string]string, descriptions map[string]bool) {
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
		"replyChainQuery(ask_id)":       fmt.Sprintf(replyChainQuery, "ask_id"),
		"commentThreadRepliesQuery":     commentThreadRepliesQuery,
		"commentRowQuery":               commentRowQuery,
		"scopedCommentSideTablesQuery":  scopedCommentSideTablesQuery,
		"failedAttemptTimesSQL(target)": failedAttemptTimesSQL("target"),
		"inboxsql.GateReviews":          inboxsql.GateReviews, "inboxsql.GateVersions": inboxsql.GateVersions,
		"inboxsql.GateOpenAsks": inboxsql.GateOpenAsks, "inboxsql.GateOpenAsksAtCut": inboxsql.GateOpenAsksAtCut,
		"itemBlockRowsQueries(comment)": itemBlockRowsQueries[refs.ItemComment],
		"readerIssueAsksQueryAll":       readerIssueAsksQueryAll, "readerArtifactAsksQueryAll": readerArtifactAsksQueryAll,
		"askThreadPageQueryAll": askThreadPageQueryAll, "askThreadRowsQuery": askThreadRowsQuery,
		"issueHeldQuery":      issueHeldQuery,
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
		"pastWaitingOnStatement":                       pastWaitingOnStatement,
		"seenAskStatement":                             seenAskStatement,
		"sightIssueStatement":                          sightIssueStatement,
	} {
		add(name, sql)
	}
	add("server.ownerlessRefusal", `select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1`)
	add("server.answerMessageIDAsMissing", `
			select (select `+model.OwnerlessCommentSQL("c")+` from public.comments c where c.id = $1),
			       exists (select 1 from public.messages m where m.id = $1)
		`)
	add(clockRead, selectNowQuery)
	for _, sql := range []string{beginRead, beginSnapshot, commitRead, rollbackRead} {
		add(sql, sql)
	}
	add(noReaderSettings, texts.noReader)
	add(readerSettings, texts.reader)
	add(switchToOwner, texts.toOwner)
	add(switchBack, texts.back)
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
	_, _, _ = refs.Node(t.Context(), probe, model.ServerReader, "comment", missingReadID, false)
	add("refs.loadCommentNodes", probe.sql)
	probe = new(statementProbe)
	_, _ = delivery.ResolveSessionTitles(t.Context(), probe, ids)
	add("resolveSessionTitlesQuery", probe.sql)
	add("access.VisibleProjectsSQL", access.VisibleProjectsSQL)
	add("localSettingSQL", localSettingSQL)

	byID := askV2Read{order: "a.id", conditions: []string{"a.id = $1"}, arguments: []any{missingReadID}, scopeFor: &model.Actor{}}
	sql, _ := askV2RowsQuery(byID, nil)
	add("askV2RowsQuery(by id)", sql)
	for _, owner := range []string{"issue", "artifact"} {
		read := askV2Read{order: "a.created_at, a.id", conditions: []string{"a." + owner + "_" + map[string]string{"issue": "key", "artifact": "id"}[owner] + " = $1"}, arguments: []any{missingReadID}, scopeFor: &model.Actor{}}
		sql, _ := askV2RowsQuery(read, &pageQuery{})
		add("askV2RowsQuery("+owner+")", sql)
		add("askV2Read.ownerCountQuery("+owner+")", read.ownerCountQuery())
	}
	for _, filter := range []string{"all", "me"} {
		for _, projects := range [][]string{nil, {"RINB"}} {
			read := askV2Read{order: askListOrder(QuerySort{}), conditions: []string{askStateCondition("open", true)}, scopeFor: &model.Actor{}}
			if projects != nil {
				read.where(inboxsql.AskOwnerProject + " = any(" + read.argument(projects) + "::text[])")
			}
			if filter == "me" {
				read.where(inboxsql.AskedOfPersonExpression + " = " + read.argument("alice"))
			}
			read.where(inboxsql.InboxAskVisible(read.argument("")))
			sql, _ := askV2RowsQuery(read, &pageQuery{})
			add("askV2RowsQuery("+filter+")", sql)
			add("askV2Read.countsQuery("+filter+")", read.countsQuery())
		}
	}
	return names, descriptions
}

const documentStorePool = "dispatch-rooms"

type readWireRig struct {
	handler        http.Handler
	database       *store.Store
	pool, requests *store.Pool
	texts          requestPoolTexts
	sent           *storetest.SentStatements
	arguments      *storetest.LargeArguments
	prepared       *preparedTexts
	application    string
	login          string
	readsDocuments bool
	anchoredRoot   bool
}

type preparedTexts struct {
	read         int
	byConnection map[int]map[string]bool
}

// add takes in one more round trip, and answers the texts it ran that no earlier round trip of its
// connection had prepared. A text sent unnamed is parsed and run in one, so it is among them.
func (p *preparedTexts) add(trip storetest.RoundTrip) (unprepared []string) {
	p.read++
	held := p.byConnection[trip.Connection]
	if held == nil {
		held = map[string]bool{}
		p.byConnection[trip.Connection] = held
	}
	for _, statement := range trip.Statements {
		if trip.Kind == storetest.RoundTripSync && !held[statement.SQL] {
			unprepared = append(unprepared, statement.SQL)
		}
	}
	for _, sql := range trip.Prepared {
		held[sql] = true
	}
	return unprepared
}

type sentRead struct {
	trips, documents     []storetest.RoundTrip
	unprepared           []string
	largestArgumentBytes int
}

func newReadWireRig(t *testing.T, database *store.Store, maxConns int32, options testServerOptions) readWireRig {
	t.Helper()
	sent, arguments := new(storetest.SentStatements), storetest.NewLargeArguments()
	recorded := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(maxConns), func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, arguments)
	})
	options.store, options.identity, options.settle = recorded, headerIdentity(database), time.Hour
	handler, _, _, served := newRegisteredTestServer(t, options)
	testwait.Receive(t, "the recorded server's boot mark", served.bootMark)
	return readWireRig{handler: handler, database: database, pool: recorded.Pool, requests: served.deps.Store.Pool, sent: sent, arguments: arguments,
		texts:       learnRequestPoolTexts(t, database),
		prepared:    &preparedTexts{byConnection: map[int]map[string]bool{}},
		application: recorded.Pool.Config().ConnConfig.RuntimeParams["application_name"], login: "alice"}
}

type heldLane struct {
	system  *pgxpool.Conn
	request pgx.Tx
}

func (r readWireRig) acquire(t *testing.T) heldLane {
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
	return heldLane{system, request}
}

func (l heldLane) release(t *testing.T) {
	t.Helper()
	l.system.Release()
	if err := l.request.Rollback(t.Context()); err != nil {
		t.Errorf("give a request connection back: %v", err)
	}
}

func (r readWireRig) request(t *testing.T, target string, trees bool) (*httptest.ResponseRecorder, sentRead) {
	t.Helper()
	for _, trip := range r.sent.RoundTripsSince(r.prepared.read) {
		r.prepared.add(trip)
	}
	before := r.prepared.read
	measured := fmt.Sprintf("%s after %d round trips", target, before)
	r.arguments.Begin(measured)
	request := newDispatchRequest(t, http.MethodGet, target, nil, r.login)
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	read := sentRead{largestArgumentBytes: r.arguments.Largest(measured)}
	for _, trip := range r.sent.RoundTripsSince(before) {
		unprepared := r.prepared.add(trip)
		r.texts.splitBegin(trip)
		if strings.HasSuffix(trip.ApplicationName, documentStorePool) {
			read.documents = append(read.documents, trip)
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
		read.trips = append(read.trips, trip)
		read.unprepared = append(read.unprepared, unprepared...)
		for _, statement := range trip.Statements {
			read.largestArgumentBytes = max(read.largestArgumentBytes, statement.ArgumentBytes())
		}
	}
	if len(read.documents) != 0 && !r.readsDocuments {
		t.Errorf("GET %s sent %d round trips on the document store's pool, want none: %v", target, len(read.documents), read.documents)
	}
	if blind := r.sent.Blind(); len(blind) != 0 {
		t.Errorf("recorder missed wire data: %v", blind)
	}
	return response, read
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
	documents, documentPreparing            int
	largestArgumentBytes                    int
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

func measureRead(t *testing.T, names map[string]string, descriptions map[string]bool, read sentRead) readMeasurement {
	t.Helper()
	result := readMeasurement{largestArgumentBytes: read.largestArgumentBytes}
	for _, trip := range read.documents {
		switch {
		case len(trip.Statements) == 1 && (trip.Statements[0].SQL == storetest.PoolPing || trip.Statements[0].ConnectHook()):
		case len(trip.Statements) != 0:
			result.documents++
		case len(trip.Prepared) != 0:
			result.documentPreparing++
		}
	}
	name := func(sql string) string {
		if known := names[sql]; known != "" {
			return known
		}
		compact := strings.Join(strings.Fields(sql), " ")
		compact = compact[:min(len(compact), 160)]
		t.Errorf("unnamed SQL: %q", compact)
		return "unknown(" + compact + ")"
	}
	for _, trip := range read.trips {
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
				"store.RestoreStatementTimeout", "refs.AskPartRowsStatement", "inboxsql.AskRewrites", "localSettingSQL":
				continue
			case "askEditsAndRewriteStatement":
				statement = "inboxsql.AskEdits"
			case "inboxsql.GateOpenAsks":
				statement = "inboxsql.GateOpenAsksAtCut"
			}
			stages[i] = append(stages[i], statement)
		}
		if slices.Contains(stage, "scopedCommentSideTablesQuery") {
			stages[i] = append(stages[i], commentAbsenceStage...)
		}
	}
	askAbsences := readStage{"asof.AsksWordingUnknownStatement", "asof.AskAnchorBlocksNotGivenStatement"}
	switch r.pattern {
	case singleAskRoute:
		stages[0] = append(stages[0], askAbsences...)
	case issueAsksRoute, artifactAsksRoute, inboxRoute:
		details := 1
		if r.pattern == artifactAsksRoute || r.pattern == inboxRoute {
			details = 2
		}
		stages[details] = append(stages[details], askAbsences...)
	}
	return http.StatusOK, "", stages
}

func (r roundTripRoute) expected(when string) (stages []readStage, status int, code string) {
	if when == "cut" {
		status, code, stages = r.atCut()
		return stages, status, code
	}
	return slices.Concat(sightGateStages, onRequestPool(r.stages...)), http.StatusOK, ""
}

func (r roundTripRoute) requireStages(t *testing.T, read readMeasurement, when string, status int, stages []readStage) {
	t.Helper()
	requireStagesBehind(t, read, when, status, sightGateStages, stages)
}

func requireStagesBehind(t *testing.T, read readMeasurement, when string, status int, gate, stages []readStage) {
	t.Helper()
	if when == "cut" && status == http.StatusOK {
		requireCutStages(t, read, gate, stages)
		return
	}
	requireReadStages(t, read, stages)
}

func requireCutStages(t *testing.T, read readMeasurement, gate, want []readStage) {
	t.Helper()
	requirePreparationPrecedesExecution(t, read)
	stages := read.stages
	if len(stages) == 0 || !sameReadStage(stages[0], readStage{clockRead}) {
		t.Errorf("cut gate did not read the clock first: %v", read.exchanges)
		return
	}
	at := 1
	for _, stage := range gate {
		if at >= len(stages) || !sameReadStage(stages[at], stage) {
			t.Errorf("want the sight gate's stage %v at exchange %d: %v", stage, at+1, read.exchanges)
			return
		}
		at++
	}
	snapshot := -1
	for _, stage := range want {
		opens := sameReadStage(stage, readStage{beginSnapshot})
		sent := []readStage{stage}
		switch {
		case opens:
			sent = snapshotStages
		case snapshot < 0:
			sent = []readStage{{beginRead, readerSettings}, stage, {rollbackRead}}
		}
		end := at + len(sent)
		if end > len(stages) || !slices.EqualFunc(stages[at:end], sent, sameReadStage) {
			t.Errorf("want %v in one read-only transaction at exchange %d: %v", sent, at+1, read.exchanges)
			return
		}
		first := at
		if snapshot >= 0 {
			first = snapshot
		}
		for index := at; index < end; index++ {
			if read.stageConnections[index] != read.stageConnections[first] {
				t.Errorf("cut stage moved connections before its transaction ended: %v", read.exchanges)
			}
		}
		if opens {
			snapshot = at
		} else if sameReadStage(stage, readStage{commitRead}) {
			snapshot = -1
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
	const heading = "| route and form | when | n | read | status | executing | prepare-only | describe | other | statements | exchanges | largest arguments (bytes) | document store | document store, prepare-only |\n" +
		"| --- | --- | ---: | --- | --- | ---: | ---: | ---: | ---: | ---: | --- | ---: | ---: | ---: |\n"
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
	fmt.Fprintf(table, "| %s | %s | %d | %s | %s | %d | %d | %d | %d | %d | %s | %d | %d | %d |\n", label, when, n, read,
		statusText, m.executing, m.preparing, m.describing, m.other, m.statements, strings.ReplaceAll(strings.Join(wire, "; "), "|", "\\|"),
		m.largestArgumentBytes, m.documents, m.documentPreparing)
}

func runRoundTripRow(t *testing.T, rig readWireRig, table *strings.Builder, row roundTripRoute, target string, n int,
	when string, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	stages, status, code := row.expected(when)
	runRoundTripRead(t, rig, table, row, row.label(), sightGateStages, stages, status, code, target, n, when, names, descriptions, counts)
}

func runRoundTripRead(t *testing.T, rig readWireRig, table *strings.Builder, row roundTripRoute, label string,
	gate, stages []readStage, status int, code, target string, n int, when string, names map[string]string,
	descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	held := rig.acquire(t)
	defer func() { held.release(t) }()
	seen := map[int]bool{}
	for lap := range 2 {
		for lane := range 2 {
			pass := fmt.Sprintf("%d.%d", lap+1, lane+1)
			response, read := rig.request(t, target, false)
			m := measureRead(t, names, descriptions, read)
			gotCode := reportReadResponse(t, table, label, n, when, pass, response, m, status, code)
			requireRoundTripListed(t, row, n, response)
			for _, trip := range read.trips {
				seen[trip.Connection] = true
			}
			requireStagesBehind(t, m, when, status, gate, stages)
			if when == "present" && len(read.unprepared) != 0 {
				t.Errorf("read %s ran texts that its connection had not prepared: %q", pass, read.unprepared)
			}
			if row.sendsLargeArguments(n) && m.largestArgumentBytes <= store.LargeArgumentBytesForTest {
				t.Errorf("read %s passed at most %d bytes of arguments to one statement, want more than %d", pass, m.largestArgumentBytes, store.LargeArgumentBytesForTest)
			}
			if rig.readsDocuments {
				if pass == "1.1" && m.documents == 0 {
					t.Error("the server's first read of the document sent nothing on the document store's pool")
				}
				compareRoundTripSizes(t, counts, fmt.Sprintf("%s (document store, read %s)", label, pass), n, readMeasurement{executing: m.documents})
			}
			if lap == 1 {
				compareRoundTripSizes(t, counts, fmt.Sprintf("%s (connection %d)", label, lane+1), n, m)
				requireDetailReadIDs(t, row, n, when, rig.anchoredRoot, read.trips, names)
				if m.preparing != 0 || m.describing != 0 {
					t.Errorf("warm read still prepared or described SQL: %v", m.exchanges)
				}
				if row.pattern == inboxRoute && row.query == "project=RINB" && gotCode == "" {
					requireInboxDeliveryIDs(t, read.trips, names, 2*n)
				}
			}
			next := rig.acquire(t)
			held.release(t)
			held = next
		}
	}
	lanes := 2
	if status == http.StatusOK {
		lanes = 4
	}
	if len(seen) != lanes && (status == http.StatusOK || len(stages) != 0) {
		t.Errorf("reads used %d connections, want %d: both of the system pool, and both of the request pool where the gate lets them by", len(seen), lanes)
	}
}

func (r roundTripRoute) sendsLargeArguments(n int) bool {
	return n == 1000 && r.query == "" && slices.Contains([]string{singleAskRoute, inboxRoute, v1CommentRoute}, r.pattern)
}

func requireRoundTripListed(t *testing.T, row roundTripRoute, n int, response *httptest.ResponseRecorder) {
	t.Helper()
	if row.pattern != v2AsksRoute || response.Code != http.StatusOK {
		return
	}
	listed := decodeBody[page[json.RawMessage]](t, response)
	if listed.Total != n || listed.Limit < 1 || len(listed.Items) != min(n, listed.Limit) {
		t.Errorf("%s listed %d of %d asks under the limit %d, want all %d eligible asks, as many of them as the limit holds", row.label(), len(listed.Items), listed.Total, listed.Limit, n)
		return
	}
	t.Logf("%s listed %d of %d asks under the limit %d", row.label(), len(listed.Items), listed.Total, listed.Limit)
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

func requireDetailReadIDs(t *testing.T, route roundTripRoute, n int, when string, anchoredRoot bool, trips []storetest.RoundTrip, names map[string]string) {
	t.Helper()
	wantIDs := map[string]bool{}
	switch {
	case when == "cut" && (route.pattern == singleAskRoute || route.pattern == v1CommentRoute):
		for _, statement := range commentAbsenceStage {
			wantIDs[statement] = n > 1 && !anchoredRoot
		}
		if anchoredRoot {
			wantIDs["asof.CommentAnchorsOrphanedNotGivenStatement"] = route.pattern == v1CommentRoute
		}
	case when == "present" && (route.pattern == myRepliesRoute || route.pattern == myThreadsRoute) &&
		strings.Contains(route.query, "kind=reply,agent") && !strings.Contains(route.query, "offset="):
		wantIDs["inboxsql.MyReplyAnswers"] = true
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
			if names[statement.SQL] != "scopedCommentSideTablesQuery" {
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
