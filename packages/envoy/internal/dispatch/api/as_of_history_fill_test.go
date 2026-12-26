package api

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type historyFillRead struct{ route, target string }

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill holds each read at a cut to one
// answer across the history fill of each entity whose shadow it binds, as
// TestThePrioritiesReadKeepsItsAnswerWhileTheFieldsFillRuns holds the priorities read across the
// fill of its fields. The t-routes harness's world (seedAsOfWorld) is written with every history's
// trigger off, so its events are stored as events stored before the triggers are, and each fill's
// progress row is then set as its migration writes it over such a log (oweHistoryFills). The
// server reads through a gate of its own, which holds no fill until the test's own fill records one
// done. A read of each row of asOfEqualityRows with as_of at the cut after the world names, for
// each picked entity, the reads whose statements bind its shadow by either definition (the map of
// routes to shadows that TestAPastTimeStatementReadsNoShadowedTableDirectly logs, logged here too).
//
// Then, for the entity a test runs, each of those reads answers the same status and bytes at each
// cut with the entity's fill owed, part way through it (store.FillHistory over ranges of an eighth
// of the log, stopped after four of them) and done (store.FillHistory to its end, which marks the
// server's gate): at the world's cut, and at a cut after writes made while the fill runs
// (asOfWorld.writeWhileTheHistoryFills), whose events the triggers record. Before it, each fill
// that runs earlier (store.HistoryEntities) runs as it runs there, with its writes, so the entity's
// fill meets the database the fills before it leave; where one does, each of the entity's reads at
// the world's cut is first read with every fill owed. The first answer of a read at a cut is the
// one every later answer is held to. A search's answer is compared without the members each search
// makes afresh (dropFreshSearchMembers). Each fill must write a row of an event stored before the
// triggers, so no entity passes for want of one. This test runs each entity that no test below
// runs, and fails where a test below names a history no entity holds or two name one; each test
// below runs one entity.
//
// Negative control: a shadow that reads its history rows while its fill is owed reads no row of
// the events stored before the triggers, and its read with the fill owed differs from its read once
// the fill is done.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, historyFillReadsOfNoTestOfTheirOwn(t))
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the issues.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfIssues(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadIssues})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the issues' links.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfIssueLinks(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadIssueLinks})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the issues' external links.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfIssueExternalLinks(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadIssueExternalLinks})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the issues' components.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfIssueComponents(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadIssueComponents})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the projects.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfProjects(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadProjects})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the asks.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfAsks(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadAsks})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the asks' followers.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfAskFollowers(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadAskFollowers})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the comments.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfComments(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadComments})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the messages.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfMessages(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadMessages})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the comments' delivery attempts.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfCommentDeliveries(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadCommentDeliveries})
}

// TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill's run for the messages' delivery attempts.
//
//nolint:paralleltest // it runs alone: beside the rest of the api package its reads at each stage of its fill took 2.5 times as long as alone, past the 60 s case cap.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFillOfMessageDeliveries(t *testing.T) {
	readsAtACutAnswerTheSameAcrossTheirHistoryFills(t, []string{historyFillReadMessageDeliveries})
}

const (
	historyFillReadIssues             = "issues"
	historyFillReadIssueLinks         = "issue_links"
	historyFillReadIssueExternalLinks = "issue_external_links"
	historyFillReadIssueComponents    = "issue_components"
	historyFillReadProjects           = "projects"
	historyFillReadAsks               = "asks"
	historyFillReadAskFollowers       = "ask_followers"
	historyFillReadComments           = "comments"
	historyFillReadMessages           = "messages"
	historyFillReadCommentDeliveries  = "comment_deliveries"
	historyFillReadMessageDeliveries  = "message_deliveries"
	historyFillReadArtifacts          = "artifacts"
)

var historyFillReadsWithATestOfTheirOwn = []string{
	historyFillReadIssues, historyFillReadIssueLinks, historyFillReadIssueExternalLinks, historyFillReadIssueComponents,
	historyFillReadProjects, historyFillReadAsks, historyFillReadAskFollowers, historyFillReadComments, historyFillReadMessages,
	historyFillReadCommentDeliveries, historyFillReadMessageDeliveries,
}

var historyFillReadDeclaredEntities = []string{
	historyFillReadIssues, historyFillReadIssueLinks, historyFillReadIssueExternalLinks, historyFillReadIssueComponents,
	historyFillReadProjects, historyFillReadAsks, historyFillReadAskFollowers, historyFillReadComments, historyFillReadMessages,
	historyFillReadCommentDeliveries, historyFillReadMessageDeliveries, historyFillReadArtifacts,
}

func historyFillReadsOfNoTestOfTheirOwn(t *testing.T) []string {
	t.Helper()
	validateHistoryFillReadDeclarations(t)
	named := historyFillReadSelection(t, historyFillReadsWithATestOfTheirOwn)
	var rest []string
	for _, entity := range store.HistoryEntities {
		if !named[entity] {
			rest = append(rest, entity)
		}
	}
	return rest
}

func validateHistoryFillReadDeclarations(t *testing.T) {
	t.Helper()
	declared := historyFillReadSelection(t, historyFillReadDeclaredEntities)
	if len(declared) != len(store.HistoryEntities) {
		t.Fatalf("historyFillReadDeclaredEntities names %d entities, want all %d of store.HistoryEntities", len(declared), len(store.HistoryEntities))
	}
	historyFillReadSelection(t, historyFillReadsWithATestOfTheirOwn)
}

func historyFillReadSelection(t *testing.T, entities []string) map[string]bool {
	t.Helper()
	named := make(map[string]bool, len(entities))
	for _, entity := range entities {
		if store.HistoryIndex(entity) < 0 {
			t.Fatalf("a test of TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill names %s, which no history holds", entity)
		}
		if named[entity] {
			t.Fatalf("two tests of TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill name %s, which would run twice", entity)
		}
		named[entity] = true
	}
	return named
}

func readsAtACutAnswerTheSameAcrossTheirHistoryFills(t *testing.T, entities []string) {
	t.Helper()
	validateHistoryFillReadDeclarations(t)
	selection := historyFillReadSelection(t, entities)
	asof.ControlEarly = 0
	for _, entity := range entities {
		asof.ControlEarly |= store.HistoryDone(1) << store.HistoryIndex(entity)
	}
	last := -1
	for turn, entity := range store.HistoryEntities {
		if selection[entity] {
			last = turn
		}
	}
	gate := store.NewHistoryGate()
	database := storetest.OpenWith(t, asof.WithCutDecorator(gate))
	statements := &markedStatements{}
	rig := newAsOfRigOn(t, storetest.TracedStore(t, database, statements), testServerOptions{})
	rig.statements = statements
	setHistoryTriggers(t, database, "disable")
	world := seedAsOfWorld(t, rig.handler, rig.database)
	rig.settle(t)
	setHistoryTriggers(t, database, "enable")
	oweHistoryFills(t, database)
	callers := rig.callers(t)
	person := slices.IndexFunc(callers, func(caller asOfReader) bool { return caller.login == brokerTestPerson })
	if person < 0 {
		t.Fatalf("the callers name no %s, whose read-only token holds person and reads every row", brokerTestPerson)
	}
	caller := callers[person]
	before := rig.cut(t)
	fillTextVersionsPast(t, rig.database, before)

	bound := map[string][]historyFillRead{}
	shadowsOf := map[string][]string{}
	for _, row := range asOfEqualityRows {
		for _, read := range row.reads(world) {
			rig.statements.take()
			rig.read(t, caller, withAsOf(t, read.target, before), true)
			sent := rig.statements.take()
			for _, entity := range store.HistoryEntities {
				payload, history := asof.ShadowsWith(before, 0, entity), asof.ShadowsWith(before, store.AllHistoriesDone, entity)
				if !slices.ContainsFunc(sent, func(sql string) bool { return strings.Contains(sql, payload) || strings.Contains(sql, history) }) {
					continue
				}
				bound[entity] = append(bound[entity], historyFillRead{route: row.route, target: read.target})
				if !slices.Contains(shadowsOf[row.route], entity) {
					shadowsOf[row.route] = append(shadowsOf[row.route], entity)
				}
			}
		}
	}
	for _, route := range slices.Sorted(maps.Keys(shadowsOf)) {
		t.Logf("bound_shadows route=%q tables=%s", route, strings.Join(shadowsOf[route], ","))
	}

	answered := map[string]asOfAnswer{}
	hold := func(t *testing.T, stage string, reads []historyFillRead, cuts ...asof.Cut) {
		t.Helper()
		for _, cut := range cuts {
			for _, read := range reads {
				target := withAsOf(t, read.target, cut)
				answer := rig.read(t, caller, target, false)
				first, held := answered[target]
				if !held {
					answered[target] = answer
					continue
				}
				if difference := historyFillDifference(read.route, first, answer); difference != "" {
					t.Errorf("%s %s %s: %s", read.route, target, stage, difference)
				}
			}
		}
	}
	cutsBefore := func(entity string) []asof.Cut {
		if entity == historyFillReadArtifacts {
			return []asof.Cut{before, world.beforeArtifactRename}
		}
		return []asof.Cut{before}
	}
	if slices.ContainsFunc(store.HistoryEntities[:max(last, 0)], func(entity string) bool { return !selection[entity] }) {
		for _, entity := range entities {
			hold(t, "with every fill owed", bound[entity], cutsBefore(entity)...)
		}
	}
	runTurn := func(t *testing.T, turn int, entity string) {
		t.Helper()
		selected := selection[entity]
		reads := bound[entity]
		if selected && len(reads) == 0 {
			t.Fatalf("no read of asOfEqualityRows binds the %s shadow at the cut, so nothing holds its fill", entity)
		}
		holdSelected := func(stage string, cuts ...asof.Cut) {
			if selected {
				hold(t, stage, reads, cuts...)
			}
		}
		endID, cursor, done := historyFillProgress(t, database, entity)
		if done || cursor != 0 || endID == 0 {
			t.Fatalf("the %s fill's progress row reads end_id %d, cursor %d, done %t; want it owed from its start", entity, endID, cursor, done)
		}
		rowsBefore := historyRowsThrough(t, database, entity, endID)
		cuts := cutsBefore(entity)
		holdSelected("with its fill owed", cuts...)

		if err := database.FillHistory(t.Context(), entity, gate, store.HistoryFillOptions{Width: max(1, endID/8)}.RangesForTest(4)); err != nil {
			t.Fatalf("run four ranges of the %s fill: %v", entity, err)
		}
		if _, cursor, done := historyFillProgress(t, database, entity); done || cursor <= 0 || cursor >= endID || gate.Done().Of(entity) {
			t.Fatalf("after four ranges of an eighth of the log the %s fill reads cursor %d of end_id %d, done %t, held by the gate %t; want it part way",
				entity, cursor, endID, done, gate.Done().Of(entity))
		}
		holdSelected("part way through its fill", cuts...)

		world.writeWhileTheHistoryFills(t, rig.handler, entity, turn)
		rig.settle(t)
		during := rig.cut(t)
		fillTextVersionsPast(t, rig.database, during)
		holdSelected("part way through its fill, at a cut after writes made while it runs", during)

		if err := database.FillHistory(t.Context(), entity, gate, store.HistoryFillOptions{}); err != nil {
			t.Fatalf("run the %s fill to its end: %v", entity, err)
		}
		if !gate.Done().Of(entity) {
			t.Fatalf("the %s fill returned, and the server's gate does not hold it", entity)
		}
		if rowsAfter := historyRowsThrough(t, database, entity, endID); rowsAfter <= rowsBefore {
			t.Fatalf("the %s fill wrote no history row of an event up to end_id %d (%d rows before it, %d after): the world stored no event of its when list before the trigger",
				entity, endID, rowsBefore, rowsAfter)
		}
		holdSelected("with its fill done", append(cuts, during)...)
	}
	for turn, entity := range store.HistoryEntities[:last+1] {
		if selection[entity] {
			t.Run(entity, func(t *testing.T) { runTurn(t, turn, entity) })
		} else {
			runTurn(t, turn, entity)
		}
	}
}

func historyFillDifference(route string, first, later asOfAnswer) string {
	if later.status != first.status {
		return fmt.Sprintf("answers %d %s, and answered %d %s first", later.status, abbreviateAnswer(later.body), first.status, abbreviateAnswer(first.body))
	}
	if !asOfSearchRoutes[route] && bytes.Equal(later.body, first.body) {
		return ""
	}
	firstDoc, firstErr := decodeAsOfBody(first.body)
	laterDoc, laterErr := decodeAsOfBody(later.body)
	if firstErr != nil || laterErr != nil {
		return fmt.Sprintf("answers %s, and answered %s first", abbreviateAnswer(later.body), abbreviateAnswer(first.body))
	}
	if asOfSearchRoutes[route] {
		dropFreshSearchMembers(firstDoc, laterDoc)
	}
	if difference, found := firstDifference("", firstDoc, laterDoc); found {
		return difference
	}
	if asOfSearchRoutes[route] {
		return ""
	}
	return fmt.Sprintf("answers other bytes of the same JSON: %s, and %s first", abbreviateAnswer(later.body), abbreviateAnswer(first.body))
}

func setHistoryTriggers(t *testing.T, database *store.Store, mode string) {
	t.Helper()
	for _, entity := range store.HistoryEntities {
		if _, err := database.Pool.Exec(t.Context(), "alter table public.events "+mode+" trigger "+entity+"_history_capture"); err != nil {
			t.Fatalf("%s the %s history's trigger: %v", mode, entity, err)
		}
	}
}

func oweHistoryFills(t *testing.T, database *store.Store) {
	t.Helper()
	for _, entity := range store.HistoryEntities {
		if _, err := database.Pool.Exec(t.Context(), `
			update public.`+entity+`_history_fill
			   set migration_xid = '0'::xid8, end_id = coalesce((select max(id) from public.events), 0), cursor = 0,
			       done = not exists (select from public.events), rest_until = null, passed_at = null, passed_id = null,
			       completed_at = case when exists (select from public.events) then null else now() end`); err != nil {
			t.Fatalf("set the %s history fill's progress row to owe the log's events: %v", entity, err)
		}
	}
}

func historyFillProgress(t *testing.T, database *store.Store, entity string) (endID, cursor int64, done bool) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select end_id, cursor, done from public.`+entity+`_history_fill`).Scan(&endID, &cursor, &done); err != nil {
		t.Fatalf("read the %s history fill's progress row: %v", entity, err)
	}
	return endID, cursor, done
}

func historyRowsThrough(t *testing.T, database *store.Store, entity string, endID int64) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.`+entity+`_history where event_id <= $1`, endID).Scan(&rows); err != nil {
		t.Fatalf("count the %s history's rows through event %d: %v", entity, endID, err)
	}
	return rows
}

func (w *asOfWorld) writeWhileTheHistoryFills(t *testing.T, handler http.Handler, mark string, turn int) {
	t.Helper()
	while := "while the " + mark + " history fills"
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+w.threadRoot,
		map[string]any{"body": "The " + asOfSearchWord + " keeps its log, corrected " + while + "."}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "Bob adds to the thread " + while + ".", "reply_to": w.threadRoot}, "bob")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages", map[string]any{
		"body": "Please check the reads " + while + ".", "target": "session:" + asOfListenerSession, "delivery": "btw",
	}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+w.editedMessage, map[string]any{"body": "The draft as edited " + while + "."}, "alice")
	ask := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/asks", map[string]any{
		"question": "Is a read at a cut the same " + while + "?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})).ID
	asOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.child, map[string]any{"title": "A child retitled " + while}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.parent, map[string]any{"labels": []string{"history", mark}}, "alice")
	asOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+asOfProject+"/default-assignee",
		map[string]any{"assignee": []string{"bob", "alice"}[turn%2]}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "The handbook " + while + ".\n"}},
		"summary": "The handbook " + while,
	}, "alice")
}
