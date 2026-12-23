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

// historyFillRead is one read of a row of asOfEqualityRows: the row's route and the read's target,
// with no as_of.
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
// Then, entity by entity in the order the fills run (store.HistoryEntities), each of those reads
// answers the same status and bytes at each cut with the entity's fill owed, part way through it
// (store.FillHistory over ranges of an eighth of the log, stopped after four of them) and done
// (store.FillHistory to its end, which marks the server's gate): at the world's cut, and at a cut
// after writes made while the fill runs (asOfWorld.writeWhileTheHistoryFills), whose events the
// triggers record. The first answer of a read at a cut is the one every later answer is held to,
// whichever entity's fill it was read during. A search's answer is compared without the members
// each search makes afresh (dropFreshSearchMembers). Each fill must write a row of an event stored
// before the triggers, so no entity passes for want of one.
//
// Negative control: a shadow that reads its history rows while its fill is owed reads no row of
// the events stored before the triggers, and its read with the fill owed differs from its read once
// the fill is done.
func TestAPastTimeReadAnswersTheSameBeforeDuringAndAfterTheHistoryFill(t *testing.T) {
	t.Parallel()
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
	for turn, entity := range store.HistoryEntities {
		t.Run(entity, func(t *testing.T) {
			reads := bound[entity]
			if len(reads) == 0 {
				t.Fatalf("no read of asOfEqualityRows binds the %s shadow at the cut, so nothing holds its fill", entity)
			}
			endID, cursor, done := historyFillProgress(t, database, entity)
			if done || cursor != 0 || endID == 0 {
				t.Fatalf("the %s fill's progress row reads end_id %d, cursor %d, done %t; want it owed from its start", entity, endID, cursor, done)
			}
			rowsBefore := historyRowsThrough(t, database, entity, endID)
			hold(t, "with its fill owed", reads, before)

			if err := database.FillHistory(t.Context(), entity, gate, store.HistoryFillOptions{Width: max(1, endID/8)}.RangesForTest(4)); err != nil {
				t.Fatalf("run four ranges of the %s fill: %v", entity, err)
			}
			if _, cursor, done := historyFillProgress(t, database, entity); done || cursor <= 0 || cursor >= endID || gate.Done().Of(entity) {
				t.Fatalf("after four ranges of an eighth of the log the %s fill reads cursor %d of end_id %d, done %t, held by the gate %t; want it part way",
					entity, cursor, endID, done, gate.Done().Of(entity))
			}
			hold(t, "part way through its fill", reads, before)

			world.writeWhileTheHistoryFills(t, rig.handler, entity, turn)
			rig.settle(t)
			during := rig.cut(t)
			fillTextVersionsPast(t, rig.database, during)
			hold(t, "part way through its fill, at a cut after writes made while it runs", reads, during)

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
			hold(t, "with its fill done", reads, before, during)
		})
	}
}

// historyFillDifference says how later, an answer of route read again with the same as_of, differs
// from first, and is empty when it answers the same status and bytes; a search's answers are
// compared without the members each search makes afresh (dropFreshSearchMembers).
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

// setHistoryTriggers turns every history's trigger on events off or on (mode disable or enable), so
// the events stored while they are off are recorded by none, as events stored before the triggers'
// migrations are.
func setHistoryTriggers(t *testing.T, database *store.Store, mode string) {
	t.Helper()
	for _, entity := range store.HistoryEntities {
		if _, err := database.Pool.Exec(t.Context(), "alter table public.events "+mode+" trigger "+entity+"_history_capture"); err != nil {
			t.Fatalf("%s the %s history's trigger: %v", mode, entity, err)
		}
	}
}

// oweHistoryFills sets each history fill's progress row as its migration writes it over a log
// whose events were stored before the triggers: owed through the newest event of public.events
// (end_id), from its start, with no rest and no pass, done only where the log is empty. Its
// migration_xid is 0, as resetFieldsFill sets one: every writer of those events has committed, so
// the fill waits for no transaction, another test's among them.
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

// historyFillProgress reads entity's fill's progress row: its end_id, its cursor and whether it is
// done.
func historyFillProgress(t *testing.T, database *store.Store, entity string) (endID, cursor int64, done bool) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select end_id, cursor, done from public.`+entity+`_history_fill`).Scan(&endID, &cursor, &done); err != nil {
		t.Fatalf("read the %s history fill's progress row: %v", entity, err)
	}
	return endID, cursor, done
}

// historyRowsThrough counts the rows of entity's history of the events up to endID.
func historyRowsThrough(t *testing.T, database *store.Store, entity string, endID int64) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.`+entity+`_history where event_id <= $1`, endID).Scan(&rows); err != nil {
		t.Fatalf("count the %s history's rows through event %d: %v", entity, endID, err)
	}
	return rows
}

// writeWhileTheHistoryFills writes, while the history fill of mark runs, an event of each picked
// entity's when list and changes nothing a read at an earlier cut answers: no post is deleted and
// no document removed, since a deleted post reads deleted and a removed document absent at every
// cut. It edits a comment and a message and replies in the thread, sends the listener's session a
// message, opens an ask and answers it, retitles the child and relabels the parent, moves the
// project's default assignee between the two people by turn, and edits the project document.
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
