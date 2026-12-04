package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What a close and a reopen answer about the issue they moved: the sequence their write phase
// committed, and the asks as they leave them.

// TestClosingAndReopeningAnswerTheSequenceTheWritePhaseCommitted drives a close and a reopen whose
// asks' document write queues an event of its own - the refresh of a comment whose stored quote is
// stale - before the status event. The patch's response, the status event's stored payload and a
// later read of the issue must all name the sequence that event took, which a count of the events
// the route itself queued answers short. Each move runs while the release before serves
// (whileTheReleaseBeforeServes): on a fleet of one build no block holds an ask's state, so the
// close and the reopen write nothing into the asks' documents (docs.WriteIssueAskStates), and only
// while a build that reads an ask's state from its block serves do they write each ask's state into
// its blocks, the write that refreshes the stale anchor. The reopen moves the issue the close left
// done, so the two moves run in order against the one issue, not as subtests a reader could run
// alone, and each check's failure names the move it came from.
//
// Each move's document write also leaves the issue's two documents owing a settlement, which saves
// a version of each and appends an artifact.version event of the issue for it. On
// newCloseAsksFixture's 20 ms settle delay those events landed between the move and the test's
// read of the issue, which then answered their sequence, not the move's: 20 for a close at 19 in a
// main run (job 137359069610), and 21 beside a CPU-loading neighbour. Each test has a database of
// its own, so the writer was this test's own fixture. The fixture here runs its document service
// on settles, a clock that stands still but where the test moves it (newCloseAsksFixtureOn), with
// a settle delay of an hour, beyond awaitSettledOn's reach (documentSettleReach): no move runs a
// settlement a write armed, so the read meets the issue as the move left it. Each call that
// settles the issue's documents runs on a goroutine of its own while the test moves settles to
// each deadline armed within reach: the fixture's own settlements, the test's after it has read
// each move, as the timer would have run it, before the next (settleIssueDocumentsOn), and each
// move's PATCH (awaitAnswerOn), whose close settles the documents before its transaction
// (settleIssueBeforeClose). Only such a move ends the pause SettleIssueDocuments takes before it
// runs again a settlement that stopped short (issueSettleRetryPause), and its budget for the issue
// (issueSettleBudget, 3 s on settles), which also bounds each wait for the rooms' appends, stays
// out of reach, so no wall time a loaded machine spends decides the settlement.
func TestClosingAndReopeningAnswerTheSequenceTheWritePhaseCommitted(t *testing.T) {
	t.Parallel()
	settles := clocktest.New(time.Now())
	f := newCloseAsksFixtureOn(t, time.Hour, settles)
	anchored := createThreadComment(t, f.handler, f.issue, map[string]any{
		"body":   "Does this still hold?",
		"anchor": map[string]any{"artifact": "spec", "quote": "Context"},
	}, "alice")
	for _, move := range []struct {
		name      string
		status    string
		eventType string
	}{
		{name: "the close", status: "done", eventType: "issue.closed"},
		{name: "the reopen", status: "todo", eventType: "issue.updated"},
	} {
		staleAnchorQuote(t, f.database, anchored.ID)
		before := readIssueDetail(t, f.handler, f.issue)
		var patched *httptest.ResponseRecorder
		whileTheReleaseBeforeServes(t, f.database, func() {
			patched = awaitAnswerOn(t, move.name+"'s PATCH", serveRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{
				"status": move.status,
			}, "alice"), settles)
		})
		if patched.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", move.name, patched.Code, patched.Body.String())
		}
		response := decodeBody[model.Issue](t, patched)
		event := latestIssueEvent(t, f.database, f.issue, move.eventType)
		if refreshes := anchorRefreshesWithin(t, f.database, f.issue, before.LastSeq, event.seq); refreshes != 1 {
			t.Fatalf("%s appended %d comment.anchor_refreshed events of its own, want 1: the stale quote no longer makes the asks' document write queue one",
				move.name, refreshes)
		}
		detail := readIssueDetail(t, f.handler, f.issue)
		if response.LastSeq != event.seq || event.payloadLastSeq != event.seq || detail.LastSeq != event.seq {
			t.Fatalf("%s answered last_seq %d and stored %s at seq %d with payload last_seq %d, and a read of the issue answers %d: want all four at %d, the sequence the write phase committed",
				move.name, response.LastSeq, move.eventType, event.seq, event.payloadLastSeq, detail.LastSeq, event.seq)
		}
		// The settlement the move's document write left owed, which the timer would have run.
		settleIssueDocumentsOn(t, f.documents, f.issue, settles)
	}
}

// awaitAnswerOn waits for the answer that lands on answered, from a request the test serves on a
// goroutine of its own (serveRequest), and answers it, moving settles, the document service's fake
// clock, meanwhile to each deadline armed within reach (awaitSettledOn), as settleIssueDocumentsOn
// does for a settlement the test runs itself: a close through PATCH settles the issue's documents
// before its transaction (settleIssueBeforeClose), and only such a move ends that settlement's
// pause before it runs again one that stopped short. what names the request in the wait's
// failure, whose one bound is the shared wait's (testwait.Until).
func awaitAnswerOn(t *testing.T, what string, answered <-chan *httptest.ResponseRecorder, settles *clocktest.Fake) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	awaitSettledOn(t, what+" to answer (whether it had)", func() (bool, bool) {
		if response == nil {
			select {
			case response = <-answered:
			default:
			}
		}
		return response != nil, response != nil
	}, settles)
	return response
}

// TestCloseAndReopenAdviceDescribeTheAsksThePatchLeaves closes an issue on which the closing
// session holds open asks, and reopens it. A close withdraws every open ask of its issue, so the
// advice it answers names none; the reopen restores them, so the advice it answers names the
// session's own again. Both read their advice in the patch's read phase, before the withdrawal
// and the restoration are written, so the rows the read finds are the ones the patch moves.
func TestCloseAndReopenAdviceDescribeTheAsksThePatchLeaves(t *testing.T) {
	t.Parallel()
	f := newCloseAsksFixture(t)
	closed := sessionRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{
		"status": "done", "actor": sessionActor(),
	})
	advice := adviceFromResponse(t, closed.Code, closed.Body.String())
	if len(advice.YourOpenAsks) != 0 || advice.YourOpenAsks == nil {
		t.Fatalf("the close answered your_open_asks %#v, want []: it withdrew every open ask of the issue", advice.YourOpenAsks)
	}
	reopened := sessionRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{
		"status": "todo", "actor": sessionActor(),
	})
	advice = adviceFromResponse(t, reopened.Code, reopened.Body.String())
	want := []testAdviceAsk{
		{ID: f.approvalAsk, Question: "Approve spec.md (version 1)?"},
		{ID: f.personAsk, Question: "Which region?"},
	}
	if !reflect.DeepEqual(advice.YourOpenAsks, want) {
		t.Fatalf("the reopen answered your_open_asks %#v, want the two oldest asks it restored for the reopening session, %#v", advice.YourOpenAsks, want)
	}
}

// staleAnchorQuote leaves comment's stored anchor quoting text the document does not hold, so the
// next write of the document refreshes that anchor and appends the event of the refresh.
func staleAnchorQuote(t *testing.T, database *store.Store, comment string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comments set anchor = jsonb_set(anchor, '{quote}', to_jsonb('stale'::text)) where id = $1
	`, comment); err != nil {
		t.Fatalf("stale the anchor of comment %s: %v", comment, err)
	}
}

// issueEventRow is a stored issue event's own sequence and the last_seq its payload records.
type issueEventRow struct {
	seq            int
	payloadLastSeq int
}

func latestIssueEvent(t *testing.T, database *store.Store, issue, eventType string) issueEventRow {
	t.Helper()
	var row issueEventRow
	if err := database.Pool.QueryRow(context.Background(), `
		select seq, (payload->>'last_seq')::int from events
		where issue_key = $1 and type = $2 order by seq desc limit 1
	`, issue, eventType).Scan(&row.seq, &row.payloadLastSeq); err != nil {
		t.Fatalf("read the latest %s of %s: %v", eventType, issue, err)
	}
	return row
}

// anchorRefreshesWithin counts the comment anchor refreshes issue took in (after, through]: the
// sequences one write appended, read from the issue's sequence before it and the sequence of its
// own last event.
func anchorRefreshesWithin(t *testing.T, database *store.Store, issue string, after, through int) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where issue_key = $1 and type = 'comment.anchor_refreshed' and seq > $2 and seq <= $3
	`, issue, after, through).Scan(&count); err != nil {
		t.Fatalf("count the anchor refreshes of %s: %v", issue, err)
	}
	return count
}
