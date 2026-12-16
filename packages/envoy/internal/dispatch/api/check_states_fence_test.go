// check_states_fence_test.go holds the wait of a test handoff for the check states its issue's
// results changed (awaitCheckStatesSettled), the serial the handoff stores and its reads answer
// (check_states_serial), and the keyed write's answer when the wait runs out (503
// CHECK_STATES_UNSETTLED, storedAnswer). The rig is check_states_test.go's, with one more server
// on the rig's database that the handoffs are written through (fenceRig), as another process of
// the deployment takes a handoff while the settler runs in the rig's: a test sets that server's
// wait (checkStatesSchedule) and its hooks (checkStatesHooks) before its first handoff. Each
// order a test asserts is made by holding one side at a hook, and its one bound is the test
// binary's deadline (testwait), but for the tests of the drain after the backfill migration, whose
// bound is the time the client of the release before this one waits on a silent write
// (v37WriteSilence).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fenceRig is a check states rig and the server its handoffs are written through: handoffs is
// its handler and writer the server itself, whose wait is checkStatesTestSchedule's 30 s unless a
// test shortens it.
type fenceRig struct {
	*checkStatesRig
	handoffs http.Handler
	writer   *server
}

func newFenceRig(t *testing.T, verification string) *fenceRig {
	t.Helper()
	rig := newCheckStatesRig(t, verification)
	handler, _, _, writer := newRegisteredTestServer(t, testServerOptions{store: rig.database})
	writer.checkStatesSchedule = checkStatesTestSchedule
	return &fenceRig{checkStatesRig: rig, handoffs: handler, writer: writer}
}

// newSettledFenceRig is a fence rig whose issue holds pull request #70 open at H1, settled: the
// state of each check of verification published there, and no mark left.
func newSettledFenceRig(t *testing.T, verification string) *fenceRig {
	t.Helper()
	rig := newFenceRig(t, verification)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig.checkStatesRig)
	return rig
}

// startHandoff posts the session's phase handoff of the rig's issue through the rig's handoff
// server on a goroutine of its own, and answers the channel its answer comes on.
func (r *fenceRig) startHandoff(t *testing.T, phase string) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- postHandoff(t, r.handoffs, r.issue, phase, `{"phase":"`+phase+`"}`) }()
	return answered
}

// awaitTheWait waits until the handoff that answers on answered tells waits that its wait found a
// mark still owed, and fails the test where the handoff answers first, since it then never waited.
func awaitTheWait(t *testing.T, waits <-chan struct{}, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	select {
	case <-waits:
	case response := <-answered:
		t.Fatalf("the test handoff answered %d %s without waiting for the mark it must wait for", response.Code, response.Body.String())
	case <-testwait.Context(t).Done():
		t.Fatal("the test handoff neither waited for its mark nor answered by the test's deadline")
	}
}

// signalWaits is a fenceWaits hook that tells waits, once, that the wait found a mark still owed,
// and holds nothing.
func signalWaits(waits chan struct{}) func(string) {
	return func(string) {
		select {
		case waits <- struct{}{}:
		default:
		}
	}
}

// wantCreated fails the test unless response is a 201, and answers its members.
func wantCreated(t *testing.T, what string, response *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	return decodeBody[map[string]json.RawMessage](t, response)
}

// wantUnsettled fails the test unless response is 503 CHECK_STATES_UNSETTLED.
func wantUnsettled(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != contracts.CheckStatesUnsettled {
		t.Fatalf("%s: status=%d body=%s, want 503 %s", what, response.Code, response.Body.String(), contracts.CheckStatesUnsettled)
	}
}

// handoffIDOf is the id member of a handoff's answer.
func handoffIDOf(t *testing.T, members map[string]json.RawMessage) string {
	t.Helper()
	var id string
	if err := json.Unmarshal(members["id"], &id); err != nil || id == "" {
		t.Fatalf("read the id of the handoff %v: %v", members, err)
	}
	return id
}

// serialMember is a handoff's check_states_serial as an answer gives it, and whether the answer
// holds the member at all.
func serialMember(t *testing.T, members map[string]json.RawMessage) (int64, bool) {
	t.Helper()
	raw, held := members["check_states_serial"]
	if !held {
		return 0, false
	}
	var serial int64
	if err := json.Unmarshal(raw, &serial); err != nil {
		t.Fatalf("decode check_states_serial %s: %v", raw, err)
	}
	return serial, true
}

// holdsSerial reports whether a handoff's answer holds check_states_serial.
func holdsSerial(t *testing.T, members map[string]json.RawMessage) bool {
	t.Helper()
	_, held := serialMember(t, members)
	return held
}

// handoffMembers is the one handoff path answers a person, member by member.
func handoffMembers(t *testing.T, handler http.Handler, path string) map[string]json.RawMessage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return decodeBody[map[string]json.RawMessage](t, response)
}

// listedHandoffs is each handoff the list path answers a person, by id, member by member: a
// /api/v1 list is an array, and a /api/v2 one a page whose items hold them.
func listedHandoffs(t *testing.T, handler http.Handler, path string) map[string]map[string]json.RawMessage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	var items []map[string]json.RawMessage
	if strings.HasPrefix(path, "/api/v2/") {
		items = decodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
		}](t, response).Items
	} else {
		items = decodeBody[[]map[string]json.RawMessage](t, response)
	}
	byID := map[string]map[string]json.RawMessage{}
	for _, item := range items {
		byID[handoffIDOf(t, item)] = item
	}
	return byID
}

// recordedSeq is the sequence of the handoff.recorded of the handoff id in issue's log.
func recordedSeq(t *testing.T, database *store.Store, issue, id string) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(), `
		select seq from events where issue_key = $1 and type = 'handoff.recorded' and payload->>'handoff_id' = $2`,
		issue, id).Scan(&seq); err != nil {
		t.Fatalf("read the handoff.recorded of %s on %s: %v", id, issue, err)
	}
	return seq
}

// handoffsOf is how many handoffs of phase issue holds, and how many handoff.recorded events of
// that phase its log holds.
func handoffsOf(t *testing.T, database *store.Store, issue, phase string) (records, events int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from handoffs where issue_key = $1 and phase = $2),
		       (select count(*) from events where issue_key = $1 and type = 'handoff.recorded' and payload->>'phase' = $2)`,
		issue, phase).Scan(&records, &events); err != nil {
		t.Fatalf("count the %s handoffs of %s: %v", phase, issue, err)
	}
	return records, events
}

// issueCheckStatesSerial is issue's check states serial by the settler's own statement
// (checkStatesSerial): 0, since this release appends no check.state_changed for it to count
// (publish).
func issueCheckStatesSerial(t *testing.T, database *store.Store, issue string) int64 {
	t.Helper()
	serial, err := checkStatesSerial(testwait.Context(t), database.Pool, issue)
	if err != nil {
		t.Fatal(err)
	}
	return serial
}

// TestATestHandoffComesAfterTheStatesItsResultsCaused: a test handoff waits for the settle of each
// mark its issue held due when it began. Four independent cases, each on a rig of its own, so a
// failure in one never skips another: (1) with the settler's loop running, the tester records a
// pass of k1 at H1 and writes its test handoff while the settle of that pass is held after reading
// its marks; the handoff waits for it and is recorded, not refused, once the settle stores yes,
// and, as this release withholds check.state_changed (publish), the log holds no state event and
// the handoff answers check_states_serial 0; (2) with the settler stopped and a wait of 1 s, a
// test handoff after a recorded result answers 503 CHECK_STATES_UNSETTLED and records and appends
// nothing; (3) with the settler stopped and the result's mark due, a plan handoff answers 201 at
// once without check_states_serial, and the mark stays; (4) an issue no pull request names,
// settled, holds no state event, and its test handoff is recorded with check_states_serial 0,
// which its answer and its read both hold as a member rather than leave out. Case (1) fails at
// main, where the settle appends the state event the handoff then counts.
func TestATestHandoffComesAfterTheStatesItsResultsCaused(t *testing.T) {
	t.Parallel()
	t.Run("a running settler stores the states first, and the handoff is recorded with serial 0 and no state event", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		var gated atomic.Bool
		hold := newHoldOnce(t)
		rig.settler.hooks.afterMarks = func(issue string) {
			if gated.Load() {
				hold.hook(issue)
			}
		}
		waits := make(chan struct{}, 1)
		rig.writer.checkStatesHooks.fenceWaits = signalWaits(waits)
		// What the database holds once the handoff's wait has ended, read on the handoff's own
		// goroutine before its transaction opens; the test reads it after the answer arrives.
		var stored string
		var marksLeft int
		var readErr error
		rig.writer.checkStatesHooks.afterFence = func(issue string) {
			readErr = rig.database.Pool.QueryRow(context.Background(), `
				select coalesce((select state || '/' || reason from check_states
				                 where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k1'), ''),
				       (select count(*) from check_states_owed where issue_key = $1 and due_at <= now())`,
				issue, ciJobRepository, eachHeadH1).Scan(&stored, &marksLeft)
		}
		wake := make(chan struct{}, 1)
		runCheckStatesLoop(t, rig.settler.run, wake)

		gated.Store(true)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		wake <- struct{}{}
		testwait.Receive(t, "the settle of the tester's pass to read its marks", hold.reached)
		answered := rig.startHandoff(t, "test")
		awaitTheWait(t, waits, answered)
		hold.release()
		handoff := wantCreated(t, "the test handoff", testwait.Receive(t, "the test handoff to answer once the settle is released", answered))

		if readErr != nil || stored != "yes/" || marksLeft != 0 {
			t.Fatalf("when the handoff's wait ended, k1 at H1 was stored as %q with %d due marks of %s left (%v); want yes stored and no due mark",
				stored, marksLeft, rig.issue, readErr)
		}
		var stateEvents int
		if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key = $1 and type = $2`,
			rig.issue, model.CheckStateChangedEventType).Scan(&stateEvents); err != nil {
			t.Fatalf("count the state events of %s: %v", rig.issue, err)
		}
		if stateEvents != 0 {
			t.Fatalf("the log of %s holds %d check.state_changed events, want none", rig.issue, stateEvents)
		}
		id := handoffIDOf(t, handoff)
		for _, answer := range []struct {
			where   string
			members map[string]json.RawMessage
		}{
			{"the write's answer", handoff},
			{"GET /api/v1/handoffs/" + id, handoffMembers(t, rig.handoffs, "/api/v1/handoffs/"+id)},
		} {
			if serial, held := serialMember(t, answer.members); held {
				t.Fatalf("%s answers check_states_serial %d, want none: a test handoff stores no serial while no state event is appended: %v", answer.where, serial, answer.members)
			}
		}
	})
	t.Run("a stopped settler: the wait runs out, 503 CHECK_STATES_UNSETTLED, nothing recorded", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		rig.writer.checkStatesSchedule.fenceWait = time.Second
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		due := markIDs(marksHeld(t, rig.database, rig.issue))
		if len(due) == 0 {
			t.Fatal("the tester's pass left no mark of the issue")
		}

		wantUnsettled(t, "a test handoff with the settler stopped", postHandoff(t, rig.handoffs, rig.issue, "test", `{"tested":"H1"}`))
		if records, events := handoffsOf(t, rig.database, rig.issue, "test"); records != 0 || events != 0 {
			t.Fatalf("the refused handoff left %d test handoffs and %d handoff.recorded events, want none", records, events)
		}
		if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, due) {
			t.Fatalf("the marks of %s are %v after the refusal, want the due marks %v, which nothing settled", rig.issue, left, due)
		}
	})
	t.Run("a plan handoff waits for nothing and carries no serial", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		// A wait of 1 s, so a plan handoff that waited would answer 503 within a second.
		rig.writer.checkStatesSchedule.fenceWait = time.Second
		var waited atomic.Bool
		rig.writer.checkStatesHooks.fenceWaits = func(string) { waited.Store(true) }
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		due := markIDs(marksHeld(t, rig.database, rig.issue))
		if len(due) == 0 {
			t.Fatal("the tester's pass left no mark of the issue")
		}

		planned := wantCreated(t, "a plan handoff while a mark is due", postHandoff(t, rig.handoffs, rig.issue, "plan", `{"plan":"one"}`))
		if _, held := serialMember(t, planned); held {
			t.Fatalf("the plan handoff answered %v, want no check_states_serial", planned)
		}
		if read := handoffMembers(t, rig.handoffs, "/api/v1/handoffs/"+handoffIDOf(t, planned)); holdsSerial(t, read) {
			t.Fatalf("the plan handoff reads %v, want no check_states_serial", read)
		}
		if waited.Load() {
			t.Fatal("the plan handoff waited for a mark")
		}
		if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, due) {
			t.Fatalf("the marks of %s are %v after the plan handoff, want the due marks %v still held", rig.issue, left, due)
		}
	})
	t.Run("an issue with no state event yet: the handoff is recorded with serial 0, present in its answer and its read", func(t *testing.T) {
		t.Parallel()
		// No pull request names the issue, so the settle of the marks its filing and its
		// Verification document left publishes nothing: its checks stand at no head.
		rig := newFenceRig(t, checkStatesTwoChecks)
		if events := settleOwed(t, rig.checkStatesRig); len(events) != 0 {
			t.Fatalf("the settle of an issue no pull request names published %v, want nothing", eventLines(events))
		}
		if left := marksHeld(t, rig.database, rig.issue); len(left) != 0 {
			t.Fatalf("the settle left the marks %v of %s, want none, so the handoff has nothing to wait for", markIDs(left), rig.issue)
		}

		handoff := wantCreated(t, "a test handoff of an issue with no state event", postHandoff(t, rig.handoffs, rig.issue, "test", `{"tested":"nothing"}`))
		id := handoffIDOf(t, handoff)
		// The log only grows, so no state event in it once handoff.recorded is there is none when
		// the handoff was written.
		recorded := recordedSeq(t, rig.database, rig.issue, id)
		if events := checkStateEventsAfter(t, rig.database, 0); len(events) != 0 {
			t.Fatalf("the log holds the state events %v beside handoff.recorded at seq %d, want none", eventLines(events), recorded)
		}
		for _, answer := range []struct {
			where   string
			members map[string]json.RawMessage
		}{
			{"the write's answer", handoff},
			{"GET /api/v1/handoffs/" + id, handoffMembers(t, rig.handoffs, "/api/v1/handoffs/"+id)},
		} {
			if serial, held := serialMember(t, answer.members); held {
				t.Fatalf("%s answers check_states_serial %d, want none: a test handoff stores no serial while no state event is appended: %v", answer.where, serial, answer.members)
			}
		}
	})
}

// TestKeyedTestHandoffStores503CheckStatesUnsettledAndNeverReRunsOnRetry: a keyed test handoff
// whose wait runs out answers 503 CHECK_STATES_UNSETTLED naming its key, and the keyed layer stores
// that answer: once the mark has settled, the same write under the same key is answered the stored
// refusal, replayed, and records nothing, so a client that sends it again after its attempt fell
// silent never writes the handoff after a later settle. A second write under a new key records the
// one handoff, carrying the settled serial. For a handler that has not called keepKeyedFailure,
// a 503 of any other code is still released and run again. It fails at main, where no handoff
// waits and an unflagged 503 releases its key.
func TestKeyedTestHandoffStores503CheckStatesUnsettledAndNeverReRunsOnRetry(t *testing.T) {
	t.Parallel()
	t.Run("a test handoff whose wait ran out", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		rig.writer.checkStatesSchedule.fenceWait = 150 * time.Millisecond
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		const key, fresh = "check-states-unsettled-1", "check-states-unsettled-2"
		write := func(key string) *httptest.ResponseRecorder {
			t.Helper()
			return pressedAs(t, rig.handoffs, http.MethodPost, "/api/v1/issues/"+rig.issue+"/handoffs/test",
				map[string]any{"actor": sessionActor(), "body": `{"tested":"H1"}`}, "agent-token", nil, key)
		}

		first := write(key)
		wantUnsettled(t, "the first write under the key, the settler stopped", first)
		if echoed := first.Header().Get(contracts.IdempotencyKeyHeader); echoed != key || replayed(first) {
			t.Fatalf("the refusal names the key %q and replayed=%v, want %q and a fresh answer", echoed, replayed(first), key)
		}
		var stored *int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select status from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
			t.Fatalf("read the key's row: %v", err)
		}
		if stored == nil || *stored != http.StatusServiceUnavailable {
			t.Fatalf("the key's row holds status %v, want the 503 stored", stored)
		}

		wantEvents(t, "the settle of the tester's pass", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k1", eachHeadH1),
			stateWant{"k1", eachHeadH1, "yes", ""})
		again := write(key)
		wantUnsettled(t, "the same write again under its key, once the states settled", again)
		if !replayed(again) || again.Body.String() != first.Body.String() {
			t.Fatalf("the repeat: replayed=%v body=%s, want the first refusal replayed: %s", replayed(again), again.Body.String(), first.Body.String())
		}
		if records, events := handoffsOf(t, rig.database, rig.issue, "test"); records != 0 || events != 0 {
			t.Fatalf("the refusal and its replay left %d test handoffs and %d handoff.recorded events, want none", records, events)
		}

		second := wantCreated(t, "a second write under a new key", write(fresh))
		if serial, held := serialMember(t, second); held {
			t.Fatalf("the second write carries check_states_serial %d, want none", serial)
		}
		if records, events := handoffsOf(t, rig.database, rig.issue, "test"); records != 1 || events != 1 {
			t.Fatalf("%s holds %d test handoffs and %d handoff.recorded events, want exactly one of each", rig.issue, records, events)
		}
	})
	t.Run("the keyed layer keeps that 503 and releases every other", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			code string
			kept bool
		}{
			{contracts.CheckStatesUnsettled, true},
			{"DATABASE_UNAVAILABLE", false},
		} {
			rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
				if run == 1 {
					WriteJSON(w, http.StatusServiceUnavailable, errorBody{Code: row.code, Error: "the first attempt"})
					return
				}
				answerRun(run, w, r)
			})
			first := rig.send(t, "a", nil, "alice", "k")
			again := rig.send(t, "a", nil, "alice", "k")
			switch {
			case first.Code != http.StatusServiceUnavailable:
				t.Fatalf("503 %s: the first attempt answered %d", row.code, first.Code)
			case row.kept && (again.Code != http.StatusServiceUnavailable || !replayed(again) || again.Body.String() != first.Body.String() || rig.runs.Load() != 1):
				t.Fatalf("503 %s: the repeat answered %d replayed=%v after %d runs, want the 503 replayed and one run", row.code, again.Code, replayed(again), rig.runs.Load())
			case !row.kept && (again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2):
				t.Fatalf("503 %s: the repeat answered %d replayed=%v after %d runs, want the key released and the request run again", row.code, again.Code, replayed(again), rig.runs.Load())
			}
		}
	})
}

// TestATestHandoffStoresNoCheckStatesSerial: while this release appends no check.state_changed
// (publish), a test handoff leaves handoffs.check_states_serial unset, as legion-envoy-v37.0.0
// leaves it, and never 0: a reader that takes a serial as the issue's count of state events would
// read 0 as "the states settled to none". After the tester's pass settles, a test handoff written
// through POST /api/v1/issues/ACME-1/handoffs/test and one written through POST
// /api/v2/issues/ACME-1/handoffs each still waits for nothing it needs not, is recorded, stores
// null, and answers no check_states_serial on its write or its read. It fails where a test handoff
// stores the issue's serial, 0 included.
func TestATestHandoffStoresNoCheckStatesSerial(t *testing.T) {
	t.Parallel()
	rig := newSettledFenceRig(t, checkStatesTwoChecks)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	if changes := eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k1", eachHeadH1); len(changes) != 1 || changes[0].state() != "yes" {
		t.Fatalf("the settle of the tester's pass stored %v, want k1 yes at H1", eventLines(changes))
	}
	written := map[string]map[string]json.RawMessage{
		"POST /api/v1/issues/{key}/handoffs/test": wantCreated(t, "the v1 test handoff", postHandoff(t, rig.handoffs, rig.issue, "test", `{"tested":"H1"}`)),
		"POST /api/v2/issues/{key}/handoffs": wantCreated(t, "the v2 test handoff", sessionRequest(t, rig.handoffs, http.MethodPost,
			"/api/v2/issues/"+rig.issue+"/handoffs", map[string]any{"phase": "test", "actor": sessionActor(), "body": `{"tested":"H1"}`})),
	}
	for route, answer := range written {
		id := handoffIDOf(t, answer)
		var stored *int64
		if err := rig.database.Pool.QueryRow(context.Background(), `select check_states_serial from handoffs where id = $1::uuid`, id).Scan(&stored); err != nil {
			t.Fatalf("read the stored serial of the handoff %s wrote: %v", route, err)
		}
		if stored != nil {
			t.Fatalf("the test handoff %s wrote stores check_states_serial %d, want it unset (null)", route, *stored)
		}
		if serial, held := serialMember(t, answer); held {
			t.Fatalf("%s answers check_states_serial %d, want none", route, serial)
		}
		if read := handoffMembers(t, rig.handoffs, "/api/v1/handoffs/"+id); holdsSerial(t, read) {
			t.Fatalf("GET /api/v1/handoffs/%s answers %v, want no check_states_serial", id, read)
		}
	}
}

// TestAHandoffWithNoSerialAnswersNone: a test handoff as the release before this one writes it,
// with no serial, and a plan handoff written while a mark of the issue is due and no settler runs
// answer no check_states_serial on any read of either version: by id, the phase's latest, and the
// issue's list, /api/v2's with and without bodies. The plan handoff answers 201 at once and leaves
// the mark due. It fails at main, which has no check_states_serial column.
func TestAHandoffWithNoSerialAnswersNone(t *testing.T) {
	t.Parallel()
	rig := newSettledFenceRig(t, checkStatesTwoChecks)
	var older string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into handoffs (issue_key, phase, version, body, author)
		values ($1, 'test', 1, '{"tested":"H1"}', '{"kind":"session","id":"session-0123456789abcdef"}'::jsonb)
		returning id::text`, rig.issue).Scan(&older); err != nil {
		t.Fatalf("write a test handoff as the release before writes it: %v", err)
	}
	// A wait of 1 s, so a plan handoff that waited would answer 503 within a second.
	rig.writer.checkStatesSchedule.fenceWait = time.Second
	var waited atomic.Bool
	rig.writer.checkStatesHooks.fenceWaits = func(string) { waited.Store(true) }
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	due := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(due) == 0 {
		t.Fatal("the tester's pass left no mark of the issue")
	}

	planned := wantCreated(t, "a plan handoff while a mark is due", postHandoff(t, rig.handoffs, rig.issue, "plan", `{"plan":"one"}`))
	if _, held := serialMember(t, planned); held || waited.Load() {
		t.Fatalf("the plan handoff answered %v after waiting=%v, want no check_states_serial and no wait", planned, waited.Load())
	}
	if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, due) {
		t.Fatalf("the marks of %s are %v after the plan handoff, want the due marks %v still held", rig.issue, left, due)
	}
	ids := []string{older, handoffIDOf(t, planned)}
	for _, id := range ids {
		for _, path := range []string{"/api/v1/handoffs/" + id, "/api/v2/handoffs/" + id} {
			if read := handoffMembers(t, rig.handoffs, path); holdsSerial(t, read) {
				t.Fatalf("GET %s answers %v, want no check_states_serial", path, read)
			}
		}
	}
	for _, phase := range []string{"test", "plan"} {
		path := "/api/v1/issues/" + rig.issue + "/handoffs/" + phase + "/latest"
		if read := handoffMembers(t, rig.handoffs, path); holdsSerial(t, read) {
			t.Fatalf("GET %s answers %v, want no check_states_serial", path, read)
		}
	}
	for _, path := range []string{
		"/api/v1/issues/" + rig.issue + "/handoffs",
		"/api/v2/issues/" + rig.issue + "/handoffs",
		"/api/v2/issues/" + rig.issue + "/handoffs?include=body",
	} {
		listed := listedHandoffs(t, rig.handoffs, path)
		for _, id := range ids {
			item, found := listed[id]
			if !found {
				t.Fatalf("GET %s lists %d handoffs and not %s", path, len(listed), id)
			}
			if _, held := serialMember(t, item); held {
				t.Fatalf("GET %s lists %s as %v, want no check_states_serial", path, id, item)
			}
		}
	}
}

// TestV2HandoffReadsCarryCheckStatesSerialForTestPhaseAndOmitItOtherwise: once a state change of
// ACME-1 has settled, neither a test handoff nor a plan handoff written through POST
// /api/v2/issues/ACME-1/handoffs answers check_states_serial, since a test handoff stores none while
// this release appends no check.state_changed (recordHandoff), and neither do GET
// /api/v2/handoffs/{id} and GET /api/v2/issues/ACME-1/handoffs, with and without bodies.
func TestV2HandoffReadsCarryCheckStatesSerialForTestPhaseAndOmitItOtherwise(t *testing.T) {
	t.Parallel()
	rig := newSettledFenceRig(t, checkStatesTwoChecks)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	if changes := eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k1", eachHeadH1); len(changes) != 1 || changes[0].state() != "yes" {
		t.Fatalf("the settle of the tester's pass stored %v, want k1 yes at H1", eventLines(changes))
	}
	write := func(phase string) map[string]json.RawMessage {
		t.Helper()
		return wantCreated(t, "POST /api/v2 "+phase+" handoff", sessionRequest(t, rig.handoffs, http.MethodPost,
			"/api/v2/issues/"+rig.issue+"/handoffs",
			map[string]any{"phase": phase, "actor": sessionActor(), "body": `{"phase":"` + phase + `"}`}))
	}
	tested, planned := write("test"), write("plan")
	testID, planID := handoffIDOf(t, tested), handoffIDOf(t, planned)
	wantSerial := func(where string, members map[string]json.RawMessage) {
		t.Helper()
		if serial, held := serialMember(t, members); held {
			t.Fatalf("%s answers check_states_serial %d, want none", where, serial)
		}
	}
	wantSerial("POST of the test handoff", tested)
	wantSerial("POST of the plan handoff", planned)
	wantSerial("GET /api/v2/handoffs/{id} of the test handoff", handoffMembers(t, rig.handoffs, "/api/v2/handoffs/"+testID))
	wantSerial("GET /api/v2/handoffs/{id} of the plan handoff", handoffMembers(t, rig.handoffs, "/api/v2/handoffs/"+planID))
	for _, path := range []string{
		"/api/v2/issues/" + rig.issue + "/handoffs",
		"/api/v2/issues/" + rig.issue + "/handoffs?include=body",
	} {
		listed := listedHandoffs(t, rig.handoffs, path)
		wantSerial("GET "+path+" of the test handoff", listed[testID])
		wantSerial("GET "+path+" of the plan handoff", listed[planID])
		if _, found := listed[planID]; !found {
			t.Fatalf("GET %s lists no plan handoff %s", path, planID)
		}
	}
}

// TestATestHandoffDoesNotWaitForAMarkMadeAfterItsStart: the handoff waits for the marks its read
// of the due marks saw (dueMarksOf), and no other. Three cases: (1) mark A is due when the handoff
// starts; while it waits, A's settle commits and then a second write commits mark B: the handoff
// answers 201 with the serial A's settle left and B stays; (2) a transaction that began before the
// handoff holds an uncommitted mark, of an id below A's; it commits once the handoff's read has
// seen A alone and A has settled: the handoff answers 201 with the serial A's settle left and the
// earlier transaction's mark stays;
// (3) a mark due 5 minutes on, as a retry or an expiry leaves one, is held when the handoff
// starts: the handoff answers 201 without waiting and the mark stays. A wait for every due mark
// of the issue, or for every id up to the highest it read, would hold the handoff for B, for the
// earlier transaction's mark, or for the later mark, until 503. It fails at main, which has no
// wait.
func TestATestHandoffDoesNotWaitForAMarkMadeAfterItsStart(t *testing.T) {
	t.Parallel()
	t.Run("a mark committed while the handoff waits", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		hold := newHoldOnce(t)
		rig.writer.checkStatesHooks.fenceWaits = hold.hook
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		marksA := markIDs(marksHeld(t, rig.database, rig.issue))

		answered := rig.startHandoff(t, "test")
		testwait.Receive(t, "the test handoff to wait for mark A", hold.reached)
		settleOwed(t, rig.checkStatesRig)
		eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "pass", eachHeadH1)
		marksB := markIDs(marksHeld(t, rig.database, rig.issue))
		if len(marksB) == 0 || slices.ContainsFunc(marksB, func(id int64) bool { return slices.Contains(marksA, id) }) {
			t.Fatalf("the marks after the second write are %v, want new marks beside A's %v, all settled", marksB, marksA)
		}
		hold.release()

		handoff := wantCreated(t, "the test handoff", testwait.Receive(t, "the test handoff to answer once mark A settled", answered))
		if serial, held := serialMember(t, handoff); held {
			t.Fatalf("the handoff carries check_states_serial %d, want none", serial)
		}
		if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, marksB) {
			t.Fatalf("the marks of %s are %v after the handoff, want mark B %v still held", rig.issue, left, marksB)
		}
	})
	t.Run("a mark of a transaction that began before the handoff and committed after its read", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		hold := newHoldOnce(t)
		rig.writer.checkStatesHooks.fenceWaits = hold.hook
		ctx := context.Background()
		earlier, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the earlier writer: %v", err)
		}
		testcleanup.Add(t, func() { _ = earlier.Rollback(context.Background()) })
		var earlierMark int64
		if err := earlier.QueryRow(ctx, `insert into check_states_owed (issue_key, due_at) values ($1, now()) returning id`, rig.issue).Scan(&earlierMark); err != nil {
			t.Fatalf("mark the issue in the earlier writer: %v", err)
		}
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		marksA := markIDs(marksHeld(t, rig.database, rig.issue))
		if len(marksA) == 0 || slices.Contains(marksA, earlierMark) || slices.Min(marksA) <= earlierMark {
			t.Fatalf("the committed marks are %v beside the earlier writer's %d, want committed marks alone, each of a higher id", marksA, earlierMark)
		}

		answered := rig.startHandoff(t, "test")
		testwait.Receive(t, "the test handoff to wait for mark A", hold.reached)
		settleOwed(t, rig.checkStatesRig)
		if err := earlier.Commit(ctx); err != nil {
			t.Fatalf("commit the earlier writer: %v", err)
		}
		hold.release()

		handoff := wantCreated(t, "the test handoff", testwait.Receive(t, "the test handoff to answer once mark A settled", answered))
		if serial, held := serialMember(t, handoff); held {
			t.Fatalf("the handoff carries check_states_serial %d, want none", serial)
		}
		if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, []int64{earlierMark}) {
			t.Fatalf("the marks of %s are %v after the handoff, want the earlier writer's %d still held", rig.issue, left, earlierMark)
		}
	})
	t.Run("a mark not due when the handoff began", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		// A wait of 1 s, so a handoff that waited for the later mark would answer 503 within a second.
		rig.writer.checkStatesSchedule.fenceWait = time.Second
		var waited atomic.Bool
		rig.writer.checkStatesHooks.fenceWaits = func(string) { waited.Store(true) }
		var later int64
		if err := rig.database.Pool.QueryRow(context.Background(),
			`insert into check_states_owed (issue_key, due_at) values ($1, now() + interval '5 minutes') returning id`, rig.issue).Scan(&later); err != nil {
			t.Fatalf("leave a mark due 5 minutes on: %v", err)
		}

		handoff := wantCreated(t, "a test handoff beside a mark due 5 minutes on", postHandoff(t, rig.handoffs, rig.issue, "test", `{"tested":"H1"}`))
		if serial, held := serialMember(t, handoff); held || waited.Load() {
			t.Fatalf("the handoff carries check_states_serial %d (held %v) after waiting=%v, want none and no wait", serial, held, waited.Load())
		}
		if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, []int64{later}) {
			t.Fatalf("the marks of %s are %v after the handoff, want the later mark %d still held", rig.issue, left, later)
		}
	})
}

// TestATestHandoffReturnsAfterACIFailurePublishesWhileRetryRemains: k3's CI record at H1 names
// another head, so its read fails. A test handoff starts while the mark of #70's head write is due;
// once it waits, one settle stores k3 unknown for read_failed, deletes the marks it read and
// inserts a new retry mark, failures 1, due 30 s on. The handoff answers 201 at once with the
// serial that settle left, and the retry mark stays: the handoff waits for the
// marks it read, not for the retry. It fails at main, which has no settler and no wait.
func TestATestHandoffReturnsAfterACIFailurePublishesWhileRetryRemains(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t, checkStatesWithCI)
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	rig.ci.put(owner, name, 70, eachHeadH1, `{"owner":"`+owner+`","repo":"`+name+`","number":"71","sha":"`+eachHeadH1+`","checks":{},"suites":{}}`)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	read := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(read) == 0 {
		t.Fatal("the head write left no mark of the issue")
	}
	waits := make(chan struct{}, 1)
	rig.writer.checkStatesHooks.fenceWaits = signalWaits(waits)

	answered := rig.startHandoff(t, "test")
	awaitTheWait(t, waits, answered)
	began := databaseNow(t, rig.database.Pool)
	wantEvents(t, "the settle of a failed read", eventsOfCheck(settleOwed(t, rig.checkStatesRig), "k3", eachHeadH1),
		stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
	ended := databaseNow(t, rig.database.Pool)
	handoff := wantCreated(t, "the test handoff", testwait.Receive(t, "the test handoff to answer once the failed read settled", answered))

	if serial, held := serialMember(t, handoff); held {
		t.Fatalf("the handoff carries check_states_serial %d, want none", serial)
	}
	left := marksHeld(t, rig.database, rig.issue)
	wantRetryDuring(t, left, began, ended, rig.settler.schedule.retry)
	if slices.Contains(read, left[0].id) {
		t.Fatalf("the marks of %s are %+v after the handoff, want one new retry mark, failures 1, due 30s on, and none of %v", rig.issue, left, read)
	}
}

// TestATestHandoffTimesOutWhenAFenceReadExceedsTheDeadline: with a wait of 150 ms, (1) a read of
// the marks that the database holds past the wait, behind a lock on check_states_owed, is cancelled
// at the wait's deadline: the handoff answers 503 CHECK_STATES_UNSETTLED while the lock is still
// held, and records nothing; (2) a fence held in its hook resumes after its deadline, even though
// its mark settled while it was held, and still refuses the handoff. It fails at main, which
// has no wait.
func TestATestHandoffTimesOutWhenAFenceReadExceedsTheDeadline(t *testing.T) {
	t.Parallel()
	const wait = 150 * time.Millisecond
	t.Run("a read the database holds past the deadline", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		rig.writer.checkStatesSchedule.fenceWait = wait
		release := holdLock(t, rig.database, `lock table check_states_owed in access exclusive mode`)

		response := testwait.Receive(t, "the test handoff to answer while its read of the marks is held", rig.startHandoff(t, "test"))
		wantUnsettled(t, "a test handoff whose read of the marks is held past its wait", response)
		release()
		if records, events := handoffsOf(t, rig.database, rig.issue, "test"); records != 0 || events != 0 {
			t.Fatalf("the refused handoff left %d test handoffs and %d handoff.recorded events, want none", records, events)
		}
	})
	t.Run("a fence resumes after its deadline with its mark already settled", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		rig.writer.checkStatesSchedule.fenceWait = wait
		hold := newHoldOnce(t)
		rig.writer.checkStatesHooks.fenceWaits = hold.hook
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)

		answered := rig.startHandoff(t, "test")
		testwait.Receive(t, "the test handoff to wait for the tester's mark", hold.reached)
		reached := time.Now()
		settleOwed(t, rig.checkStatesRig)
		// The wait began before its hook was reached, so its deadline is past once the wait's
		// length has run from there.
		testwait.Eventually(t, "the test handoff's wait to pass its deadline", func() bool { return time.Since(reached) > wait })
		hold.release()

		wantUnsettled(t, "a test handoff whose fence resumes after its deadline", testwait.Receive(t, "the test handoff to answer", answered))
		if records, events := handoffsOf(t, rig.database, rig.issue, "test"); records != 0 || events != 0 {
			t.Fatalf("the refused handoff left %d test handoffs and %d handoff.recorded events, want none", records, events)
		}
	})
}

// TestATestHandoffWhoseCallerIsCancelledWhileItWaitsRecordsNothing: with the settler stopped, a
// test handoff written straight through recordHandoff waits for the due mark of the tester's pass,
// and is held at its fenceWaits hook, which comes after the ask that found the mark owed and
// before the wait's timer is made. Its caller is cancelled there and the hook released; the poll is
// an hour, so the timer cannot deliver first and the wait ends only through its context. The
// handoff answers an error that is context.Canceled, never 503 CHECK_STATES_UNSETTLED; its wait
// does not end as settled (afterFence stays unreached, so a nil from the wait is not hidden by the
// cancelled transaction's own error); no test handoff or handoff.recorded is written; and the mark
// is still held. It fails at main, where a test handoff waits for nothing and records at once, and
// against a wait that answers its caller's cancellation with nil, with 503, or by waiting on.
func TestATestHandoffWhoseCallerIsCancelledWhileItWaitsRecordsNothing(t *testing.T) {
	t.Parallel()
	rig := newSettledFenceRig(t, checkStatesTwoChecks)
	rig.writer.checkStatesSchedule.fencePoll = time.Hour
	hold := newHoldOnce(t)
	rig.writer.checkStatesHooks.fenceWaits = hold.hook
	var fenced atomic.Bool
	rig.writer.checkStatesHooks.afterFence = func(string) { fenced.Store(true) }
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	due := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(due) == 0 {
		t.Fatal("the tester's pass left no mark of the issue")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	actor := model.Actor{Kind: "session", ID: sessionActor()["id"].(string)}
	ended := make(chan error, 1)
	go func() {
		_, err := rig.writer.recordHandoff(ctx, rig.issue, "test", `{"tested":"H1"}`, actor)
		ended <- err
	}()
	select {
	case <-hold.reached:
	case err := <-ended:
		t.Fatalf("the test handoff ended (%v) without waiting for the mark it must wait for", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the test handoff neither waited for its mark nor ended by the test's deadline")
	}
	cancel()
	hold.release()

	if err := testwait.Receive(t, "the test handoff to end once its caller is cancelled", ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled test handoff answered %v, want an error that is context.Canceled", err)
	}
	if fenced.Load() {
		t.Fatal("the wait of the cancelled test handoff ended as though its marks had settled (afterFence)")
	}
	if records, events := handoffsOf(t, rig.database, rig.issue, "test"); records != 0 || events != 0 {
		t.Fatalf("the cancelled handoff left %d test handoffs and %d handoff.recorded events, want none", records, events)
	}
	if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, due) {
		t.Fatalf("the marks of %s are %v after the cancellation, want the due marks %v, which nothing settled", rig.issue, left, due)
	}
}

// TestASettleWaitsForATestHandoffHoldingTheOwnerLock: a test handoff reads the serial in its own
// transaction under the issue's owner lock, which the settler's publish takes too. Held with that
// lock taken, before it reads the serial, the handoff makes a settle of the tester's pass wait for
// its commit: the settle waits on the lock, and once the handoff is released it is recorded with
// the serial before the settle, which no settle raises as this release appends no state event
// (publish), and the settle then stores k1 yes at H1. It fails at main, where the settle appends
// a state event and raises the serial.
func TestASettleWaitsForATestHandoffHoldingTheOwnerLock(t *testing.T) {
	t.Parallel()
	rig := newSettledFenceRig(t, checkStatesTwoChecks)
	hold := newHoldOnce(t)
	rig.writer.checkStatesHooks.afterOwnerLock = hold.hook
	before := issueCheckStatesSerial(t, rig.database, rig.issue)

	answered := rig.startHandoff(t, "test")
	testwait.Receive(t, "the test handoff to take the issue's owner lock", hold.reached)
	// A plain insert, as a writer that takes no owner lock writes a result: its trigger marks
	// the issue.
	storedResult(t, rig.checkStatesRig, "k1", "tester", "pass", eachHeadH1, "")
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := rig.settler.settle(store.WithTransactionTracking(context.Background()), rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	awaitLockWaiters(t, rig.database, 1)
	hold.release()

	handoff := wantCreated(t, "the test handoff", testwait.Receive(t, "the test handoff to answer", answered))
	if ran := testwait.Receive(t, "the settle to end", settled); ran != [3]bool{true, false, false} {
		t.Fatalf("the settle answered ran, failed, owed = %v, want a settle that ran and left nothing", ran)
	}
	if serial, held := serialMember(t, handoff); held || before != 0 {
		t.Fatalf("the handoff carries check_states_serial %d (held %v) and the serial before the settle was %d, want no member and 0", serial, held, before)
	}
	if after := issueCheckStatesSerial(t, rig.database, rig.issue); after != before {
		t.Fatalf("the settle moved the serial of %s from %d to %d, want it unmoved", rig.issue, before, after)
	}
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != "yes" {
		t.Fatalf("k1 at H1 after the settle is %+v (held %v), want yes stored", row, held)
	}
}

// v37WriteSilence is how long the client of legion-envoy-v37.0.0, the release production runs
// before this one, waits on a write that has answered nothing before it gives that attempt up and
// sends the write again under its key: DISPATCH_WRITE_RETRY.silenceMs in
// packages/envoy-client/src/dispatch-http.ts at that tag. A test handoff answered within it
// answers that client's first attempt, as that release's server, which has no wait, does.
const v37WriteSilence = 20 * time.Second

// drainRig is a check states rig as production stands once the backfill migration
// (20261206090025) has run over issues that each hold one open pull request and no Verification
// document, before any of them has settled: each issue holds one mark, made in the migration's own
// order, and order is the issues in the order of their marks, the order a settler that takes the
// oldest mark first settles them in.
type drainRig struct {
	*checkStatesRig
	order []string
}

// newDrainRig is a drain rig of issues issues: the rig's own ACME-1 and issues-1 more, ACME-2 on,
// written straight into the database, each with its own pull request open at a head of its own.
func newDrainRig(t *testing.T, issues int) *drainRig {
	t.Helper()
	rig := newCheckStatesRig(t, "")
	if rig.issue != "ACME-1" {
		t.Fatalf("the rig's issue is %s, want ACME-1, so the issues written after it take ACME-2 on", rig.issue)
	}
	rig.exec(t, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'ACME-' || n, 'ACME', n, 'Backfilled issue ' || n, '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 6, '0')
		from generate_series(2, $1::int) n`, issues)
	for n := 1; n <= issues; n++ {
		writeHead(t, rig.database, ciJobRepository, 1000+n, fmt.Sprintf("%040x", 0xabc000+n), "open", fmt.Sprintf("ACME-%d", n))
	}
	backfill, err := store.MigrationText(20261206090025)
	if err != nil {
		t.Fatalf("read the backfill migration: %v", err)
	}
	rig.exec(t, `delete from check_states_owed`)
	rig.exec(t, backfill)
	rows, err := rig.database.Pool.Query(context.Background(), `select issue_key from check_states_owed order by id`)
	if err != nil {
		t.Fatalf("read the backfill's marks: %v", err)
	}
	order, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the backfill's marks: %v", err)
	}
	if len(order) != issues || len(slices.Compact(slices.Sorted(slices.Values(order)))) != issues {
		t.Fatalf("the backfill made %d marks over %d issues, want one mark of each of %d issues", len(order), len(slices.Compact(slices.Sorted(slices.Values(order)))), issues)
	}
	return &drainRig{checkStatesRig: rig, order: order}
}

// startFenceProcess starts one process of the deployment as production runs one, on the rig's
// database, and answers the handler its test handoffs go through: a server, whose hooks are hooks,
// and beside it the server's own settler loop on production's schedule (checkStatesProduction),
// run as Background.RunCheckStates runs it (server.runCheckStates), on a lease connection of its
// own and with no wake but the ones its passes and its server give it.
func startFenceProcess(t *testing.T, rig *checkStatesRig, caller string, hooks checkStatesHooks) http.Handler {
	t.Helper()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: rig.database, ciRecords: rig.ci.reader})
	served.checkStatesSchedule, served.checkStatesHooks = checkStatesProduction, hooks
	leases, err := rig.callers.For(caller)
	if err != nil {
		t.Fatalf("reserve a lease connection for %s: %v", caller, err)
	}
	runCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) { served.runCheckStates(ctx, leases, wake) }, nil)
	return handler
}

// timedHandoff is the answer of a test handoff of issue, and how long after its start it came.
type timedHandoff struct {
	issue    string
	response *httptest.ResponseRecorder
	took     time.Duration
}

// startTimedHandoff posts the session's test handoff of issue through handler on a goroutine of
// its own, and answers the channel its answer comes on.
func startTimedHandoff(t *testing.T, handler http.Handler, issue string) <-chan timedHandoff {
	answered := make(chan timedHandoff, 1)
	go func() {
		began := time.Now()
		response := postHandoff(t, handler, issue, "test", `{"tested":"the backfill"}`)
		answered <- timedHandoff{issue: issue, response: response, took: time.Since(began)}
	}()
	return answered
}

// wantCreatedWithinSilence fails the test unless the handoff that answers on answered is a 201
// that came within v37WriteSilence, and logs how long it took.
func wantCreatedWithinSilence(t *testing.T, what string, answered <-chan timedHandoff) {
	t.Helper()
	answer := testwait.Receive(t, what+" to answer", answered)
	wantCreated(t, fmt.Sprintf("%s, of %s, answered %s after it began", what, answer.issue, answer.took), answer.response)
	if answer.took >= v37WriteSilence {
		t.Fatalf("%s, of %s, answered 201 %s after it began, want within %s, before the v37 client sends it again", what, answer.issue, answer.took, v37WriteSilence)
	}
	t.Logf("%s, of %s, answered 201 %s after it began", what, answer.issue, answer.took)
}

// TestATestHandoffDuringTheBackfillDrainAnswersWithinTheV37ClientsSilence: right after the
// backfill migration has marked 900 issues, about as many as hold an open pull request in
// production, a process's settler on production's schedule settles at most 20 issues a pass,
// passes at least a second apart, so it takes more than 44 s to settle them all. A test handoff
// that process serves answers 201 within v37WriteSilence, 20 s, wherever its issue stands in that
// queue. Four cases, each on a rig of its own: (1) the issue last in the queue; (2) the issue at
// position 226, the control, which a settle of the oldest mark first reaches within the wait too;
// (3) the issues at positions 800 and 900, each in its own handoff, at once; (4) the issue last in
// the queue while another process's settler is held mid-pass with the lease of the issue first in
// the queue: the process passes that issue over, which keeps its mark, and still settles the
// handoff's issue first. In (1), (3) and (4) the queue still holds marks once the handoffs have
// answered, so the handoff's issue was settled ahead of them. It fails where the settler takes
// the oldest marks first whatever a handoff waits for: (1), (3) and (4) answer 503
// CHECK_STATES_UNSETTLED once the 30 s wait has run out, before their issues' turn comes.
func TestATestHandoffDuringTheBackfillDrainAnswersWithinTheV37ClientsSilence(t *testing.T) {
	t.Parallel()
	const issues = 900
	wantQueueLeft := func(t *testing.T, rig *drainRig) {
		t.Helper()
		if left := dueCheckStateMarks(t, rig.database); left == 0 {
			t.Fatal("the whole queue settled before the handoffs answered, so they show nothing of the order")
		} else {
			t.Logf("%d of the backfill's %d marks are still due once the handoffs answered", left, issues)
		}
	}
	t.Run("the issue last in the queue", func(t *testing.T) {
		t.Parallel()
		rig := newDrainRig(t, issues)
		handler := startFenceProcess(t, rig.checkStatesRig, "the handoff's process", checkStatesHooks{})
		wantCreatedWithinSilence(t, "the test handoff of the issue at position 900", startTimedHandoff(t, handler, rig.order[issues-1]))
		wantQueueLeft(t, rig)
	})
	t.Run("the control: the issue at position 226", func(t *testing.T) {
		t.Parallel()
		rig := newDrainRig(t, issues)
		handler := startFenceProcess(t, rig.checkStatesRig, "the handoff's process", checkStatesHooks{})
		wantCreatedWithinSilence(t, "the test handoff of the issue at position 226", startTimedHandoff(t, handler, rig.order[225]))
	})
	t.Run("two issues far down the queue at once", func(t *testing.T) {
		t.Parallel()
		rig := newDrainRig(t, issues)
		handler := startFenceProcess(t, rig.checkStatesRig, "the handoff's process", checkStatesHooks{})
		at800, at900 := startTimedHandoff(t, handler, rig.order[799]), startTimedHandoff(t, handler, rig.order[issues-1])
		wantCreatedWithinSilence(t, "the test handoff of the issue at position 800", at800)
		wantCreatedWithinSilence(t, "the test handoff of the issue at position 900", at900)
		wantQueueLeft(t, rig)
	})
	t.Run("another process's settler holds the first issue's lease mid-pass", func(t *testing.T) {
		t.Parallel()
		rig := newDrainRig(t, issues)
		other := rig.newSettler(t, "another process's settler")
		other.schedule = checkStatesProduction
		hold := newHoldOnce(t)
		other.hooks.afterMarks = hold.hook
		runCheckStatesLoop(t, other.run, nil)
		hold.await(t, "the other process's first settle")

		handler := startFenceProcess(t, rig.checkStatesRig, "the handoff's process", checkStatesHooks{})
		wantCreatedWithinSilence(t, "the test handoff of the issue at position 900", startTimedHandoff(t, handler, rig.order[issues-1]))
		wantQueueLeft(t, rig)
		if held := marksOf(t, rig.database, rig.order[0]); held != 1 {
			t.Fatalf("%s, whose lease the other process holds, holds %d marks, want its one mark, which no settle may take while that lease is held", rig.order[0], held)
		}
	})
}

// TestATestHandoffWhoseIssueAnotherProcessSettlesWaitsForThatSettle: the issue's lease decides
// which process settles it, and the process that serves a test handoff never settles the issue its
// handoff waits for ahead of that lease. Another process's settle of the issue holds the issue's
// lease, held after it has read the issue's marks. While the handoff waits, the serving process's
// settler ends a pass begun after the wait began, which takes the issue first and passes it over,
// so its mark stays and the handoff has not answered. Once the other settle is released it
// commits, deleting the marks the handoff waits for, and the handoff answers 201. It holds with a
// settler that takes the oldest marks first whatever a handoff waits for too, which reaches the
// issue in its turn; it fails against a settle of a waited-for issue that takes no lease, or takes
// it from another process.
func TestATestHandoffWhoseIssueAnotherProcessSettlesWaitsForThatSettle(t *testing.T) {
	t.Parallel()
	rig := newDrainRig(t, 60)
	issue := rig.order[len(rig.order)-1]
	other := rig.newSettler(t, "another process's settler")
	hold := newHoldOnce(t)
	other.hooks.afterMarks = hold.hook
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := other.settle(store.WithTransactionTracking(context.Background()), issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "the other process's settle of "+issue)

	waits := make(chan struct{}, 1)
	var passes atomic.Int64
	handler := startFenceProcess(t, rig.checkStatesRig, "the handoff's process", checkStatesHooks{
		fenceWaits: signalWaits(waits),
		waiting:    func(time.Time, bool) { passes.Add(1) },
	})
	answered := startTimedHandoff(t, handler, issue)
	select {
	case <-waits:
	case answer := <-answered:
		t.Fatalf("the test handoff answered %d %s without waiting for the marks another process is settling", answer.response.Code, answer.response.Body.String())
	case <-testwait.Context(t).Done():
		t.Fatal("the test handoff neither waited for its marks nor answered by the test's deadline")
	}
	// The loop tells waiting at each pass's end and once after the one wake the wait's
	// registration sends, so three tellings after the wait began hold two passes' ends, and the
	// second of those passes began after the registration.
	from := passes.Load()
	testwait.Eventually(t, "the serving process's settler to end a pass begun after the wait began", func() bool { return passes.Load() >= from+3 })
	if held := marksOf(t, rig.database, issue); held != 1 {
		t.Fatalf("%s, whose lease the other process holds, holds %d marks after a pass of the serving process begun after the wait, want its one mark", issue, held)
	}
	select {
	case answer := <-answered:
		t.Fatalf("the test handoff answered %d %s while the other process still held its issue's settle", answer.response.Code, answer.response.Body.String())
	default:
	}

	hold.release()
	if ran := testwait.Receive(t, "the other process's settle to end", settled); ran != [3]bool{true, false, false} {
		t.Fatalf("the other process's settle answered ran, failed, owed = %v, want a settle that ran and left nothing", ran)
	}
	answer := testwait.Receive(t, "the test handoff to answer once the other settle committed", answered)
	wantCreated(t, "the test handoff of "+issue, answer.response)
}

// TestCheckStatesFencesNameEachWaitedIssueOnceByDeadlineUntilUnregistered: the waits a process's
// test handoffs register (checkStatesFences) name each issue once, the earliest deadline first,
// whatever order they registered in; the registrations leave one wake, however many there were;
// an issue stays named while a wait of it is registered and goes once its last wait unregisters;
// and nil fences, a settler's that no server runs, name none and have no wake. It fails against an
// unregister that leaves its wait, which would have the settler take that issue first for as long
// as the process runs.
func TestCheckStatesFencesNameEachWaitedIssueOnceByDeadlineUntilUnregistered(t *testing.T) {
	t.Parallel()
	var fences checkStatesFences
	at := time.Now()
	laterOf2 := fences.register("ACME-2", at.Add(2*time.Second))
	firstOf1 := fences.register("ACME-1", at.Add(time.Second))
	lastOf2 := fences.register("ACME-2", at.Add(3*time.Second))
	if named, want := fences.issues(), []string{"ACME-1", "ACME-2"}; !slices.Equal(named, want) {
		t.Fatalf("three registered waits name %v, want %v", named, want)
	}
	wake := fences.wakes()
	select {
	case <-wake:
	default:
		t.Fatal("three registered waits left no wake")
	}
	select {
	case <-wake:
		t.Fatal("three registered waits left more than one wake")
	default:
	}

	firstOf1()
	laterOf2()
	if named := fences.issues(); !slices.Equal(named, []string{"ACME-2"}) {
		t.Fatalf("with one wait of ACME-2 still registered the fences name %v, want ACME-2 alone", named)
	}
	lastOf2()
	if named := fences.issues(); len(named) != 0 {
		t.Fatalf("with every wait unregistered the fences name %v, want none", named)
	}
	var none *checkStatesFences
	if named, wake := none.issues(), none.wakes(); named != nil || wake != nil {
		t.Fatalf("nil fences name %v and have the wake %v, want neither", named, wake)
	}
}
