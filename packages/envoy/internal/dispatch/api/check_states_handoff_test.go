// check_states_handoff_test.go holds what a handoff does beside the check states settler
// (check_states.go) while this release appends no check.state_changed: a test handoff waits for no
// check state and is never refused for one, as legion-envoy-v37.0.0's is not; no handoff stores or
// answers check_states_serial (recordHandoff); and the keyed layer still keeps the refusal a
// release whose test handoff waits answers (503 CHECK_STATES_UNSETTLED, storedAnswer). The rig is
// check_states_test.go's. Each test's one bound is the test binary's deadline (testwait), but for
// the test of the drain after the backfill migration, whose bound is the time the client of the
// release before this one waits on a silent write (v37WriteSilence).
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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newSettledHandoffRig is a check states rig whose issue holds pull request #70 open at H1,
// settled: the state of each check of verification stored there, and no mark left.
func newSettledHandoffRig(t *testing.T, verification string) *checkStatesRig {
	t.Helper()
	rig := newCheckStatesRig(t, verification)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	return rig
}

// wantCreated fails the test unless response is a 201, and answers its members.
func wantCreated(t *testing.T, what string, response *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	return decodeBody[map[string]json.RawMessage](t, response)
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

// TestATestHandoffOfAnIssueWithNoStateStoresNoSerial: an issue no pull request names, settled,
// holds no stored change of a check state, and its test handoff is recorded with no
// check_states_serial, which its answer and its read both leave out. It fails where a test handoff
// stores the issue's serial, 0 included.
func TestATestHandoffOfAnIssueWithNoStateStoresNoSerial(t *testing.T) {
	t.Parallel()
	// No pull request names the issue, so the settle of the marks its filing and its
	// Verification document left stores nothing: its checks stand at no head.
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	if events := settleOwed(t, rig); len(events) != 0 {
		t.Fatalf("the settle of an issue no pull request names stored %v, want nothing", eventLines(events))
	}
	if left := marksHeld(t, rig.database, rig.issue); len(left) != 0 {
		t.Fatalf("the settle left the marks %v of %s, want none", markIDs(left), rig.issue)
	}

	handoff := wantCreated(t, "a test handoff of an issue with no state", postHandoff(t, rig.handler, rig.issue, "test", `{"tested":"nothing"}`))
	id := handoffIDOf(t, handoff)
	recorded := recordedSeq(t, rig.database, rig.issue, id)
	if events := checkStateEventsAfter(t, rig.database, 0); len(events) != 0 {
		t.Fatalf("the settles stored the changes %v beside handoff.recorded at seq %d, want none", eventLines(events), recorded)
	}
	for _, answer := range []struct {
		where   string
		members map[string]json.RawMessage
	}{
		{"the write's answer", handoff},
		{"GET /api/v1/handoffs/" + id, handoffMembers(t, rig.handler, "/api/v1/handoffs/"+id)},
	} {
		if serial, held := serialMember(t, answer.members); held {
			t.Fatalf("%s answers check_states_serial %d, want none: a test handoff stores no serial while no state event is appended: %v", answer.where, serial, answer.members)
		}
	}
}

// TestTheKeyedLayerKeeps503CheckStatesUnsettledAndReleasesAnyOther503: the keyed layer stores a
// handler's 503 CHECK_STATES_UNSETTLED under the request's Idempotency-Key, so a repeat under that
// key is answered it again, replayed, and the handler runs once; a 503 of any other code, from a
// handler that has not called keepKeyedFailure, releases the key, and the repeat runs the handler
// again. No handler of this release answers CHECK_STATES_UNSETTLED: the layer keeps the rule of a
// release whose test handoff refuses with it, which the clients' rule mirrors (retriesUnderKey).
func TestTheKeyedLayerKeeps503CheckStatesUnsettledAndReleasesAnyOther503(t *testing.T) {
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
}

// TestATestHandoffStoresNoCheckStatesSerial: while this release appends no check.state_changed
// (publish), a test handoff leaves handoffs.check_states_serial unset, as legion-envoy-v37.0.0
// leaves it, and never 0: a reader that takes a serial as the issue's count of state events would
// read 0 as "the states settled to none". After the tester's pass settles, a test handoff written
// through POST /api/v1/issues/ACME-1/handoffs/test and one written through POST
// /api/v2/issues/ACME-1/handoffs are each recorded, store null, and answer no check_states_serial
// on their write or their read. It fails where a test handoff stores the issue's serial, 0
// included.
func TestATestHandoffStoresNoCheckStatesSerial(t *testing.T) {
	t.Parallel()
	rig := newSettledHandoffRig(t, checkStatesTwoChecks)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	if changes := eventsOfCheck(settleOwed(t, rig), "k1", eachHeadH1); len(changes) != 1 || changes[0].state() != "yes" {
		t.Fatalf("the settle of the tester's pass stored %v, want k1 yes at H1", eventLines(changes))
	}
	written := map[string]map[string]json.RawMessage{
		"POST /api/v1/issues/{key}/handoffs/test": wantCreated(t, "the v1 test handoff", postHandoff(t, rig.handler, rig.issue, "test", `{"tested":"H1"}`)),
		"POST /api/v2/issues/{key}/handoffs": wantCreated(t, "the v2 test handoff", sessionRequest(t, rig.handler, http.MethodPost,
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
		if read := handoffMembers(t, rig.handler, "/api/v1/handoffs/"+id); holdsSerial(t, read) {
			t.Fatalf("GET /api/v1/handoffs/%s answers %v, want no check_states_serial", id, read)
		}
	}
}

// TestAHandoffWithNoSerialAnswersNone: a test handoff as the release before this one writes it,
// with no serial, and a plan handoff written while a mark of the issue is due and no settler runs
// answer no check_states_serial on any read of either version: by id, the phase's latest, and the
// issue's list, /api/v2's with and without bodies. The plan handoff answers 201 and leaves the mark
// due. It fails at main, which has no check_states_serial column.
func TestAHandoffWithNoSerialAnswersNone(t *testing.T) {
	t.Parallel()
	rig := newSettledHandoffRig(t, checkStatesTwoChecks)
	var older string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into handoffs (issue_key, phase, version, body, author)
		values ($1, 'test', 1, '{"tested":"H1"}', '{"kind":"session","id":"session-0123456789abcdef"}'::jsonb)
		returning id::text`, rig.issue).Scan(&older); err != nil {
		t.Fatalf("write a test handoff as the release before writes it: %v", err)
	}
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	due := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(due) == 0 {
		t.Fatal("the tester's pass left no mark of the issue")
	}

	planned := wantCreated(t, "a plan handoff while a mark is due", postHandoff(t, rig.handler, rig.issue, "plan", `{"plan":"one"}`))
	if _, held := serialMember(t, planned); held {
		t.Fatalf("the plan handoff answered %v, want no check_states_serial", planned)
	}
	if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, due) {
		t.Fatalf("the marks of %s are %v after the plan handoff, want the due marks %v still held", rig.issue, left, due)
	}
	ids := []string{older, handoffIDOf(t, planned)}
	for _, id := range ids {
		for _, path := range []string{"/api/v1/handoffs/" + id, "/api/v2/handoffs/" + id} {
			if read := handoffMembers(t, rig.handler, path); holdsSerial(t, read) {
				t.Fatalf("GET %s answers %v, want no check_states_serial", path, read)
			}
		}
	}
	for _, phase := range []string{"test", "plan"} {
		path := "/api/v1/issues/" + rig.issue + "/handoffs/" + phase + "/latest"
		if read := handoffMembers(t, rig.handler, path); holdsSerial(t, read) {
			t.Fatalf("GET %s answers %v, want no check_states_serial", path, read)
		}
	}
	for _, path := range []string{
		"/api/v1/issues/" + rig.issue + "/handoffs",
		"/api/v2/issues/" + rig.issue + "/handoffs",
		"/api/v2/issues/" + rig.issue + "/handoffs?include=body",
	} {
		listed := listedHandoffs(t, rig.handler, path)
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

// TestV2HandoffReadsCarryNoCheckStatesSerial: once a state change of
// ACME-1 has settled, neither a test handoff nor a plan handoff written through POST
// /api/v2/issues/ACME-1/handoffs answers check_states_serial, since a test handoff stores none while
// this release appends no check.state_changed (recordHandoff), and neither do GET
// /api/v2/handoffs/{id} and GET /api/v2/issues/ACME-1/handoffs, with and without bodies.
func TestV2HandoffReadsCarryNoCheckStatesSerial(t *testing.T) {
	t.Parallel()
	rig := newSettledHandoffRig(t, checkStatesTwoChecks)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	if changes := eventsOfCheck(settleOwed(t, rig), "k1", eachHeadH1); len(changes) != 1 || changes[0].state() != "yes" {
		t.Fatalf("the settle of the tester's pass stored %v, want k1 yes at H1", eventLines(changes))
	}
	write := func(phase string) map[string]json.RawMessage {
		t.Helper()
		return wantCreated(t, "POST /api/v2 "+phase+" handoff", sessionRequest(t, rig.handler, http.MethodPost,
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
	wantSerial("GET /api/v2/handoffs/{id} of the test handoff", handoffMembers(t, rig.handler, "/api/v2/handoffs/"+testID))
	wantSerial("GET /api/v2/handoffs/{id} of the plan handoff", handoffMembers(t, rig.handler, "/api/v2/handoffs/"+planID))
	for _, path := range []string{
		"/api/v2/issues/" + rig.issue + "/handoffs",
		"/api/v2/issues/" + rig.issue + "/handoffs?include=body",
	} {
		listed := listedHandoffs(t, rig.handler, path)
		wantSerial("GET "+path+" of the test handoff", listed[testID])
		wantSerial("GET "+path+" of the plan handoff", listed[planID])
		if _, found := listed[planID]; !found {
			t.Fatalf("GET %s lists no plan handoff %s", path, planID)
		}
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

// startSettlingProcess starts one process of the deployment as production runs one, on the rig's
// database, and answers the handler its handoffs go through: a server, and beside it the server's
// own settler loop on production's schedule (checkStatesProduction), run as
// Background.RunCheckStates runs it (server.runCheckStates), on a lease connection of its own and
// with no wake but the ones its passes give it.
func startSettlingProcess(t *testing.T, rig *checkStatesRig, caller string) http.Handler {
	t.Helper()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: rig.database, ciRecords: rig.ci.reader})
	served.checkStatesSchedule = checkStatesProduction
	leases, err := rig.callers.For(caller)
	if err != nil {
		t.Fatalf("reserve a lease connection for %s: %v", caller, err)
	}
	runCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) { served.runCheckStates(ctx, leases, wake) }, nil)
	return handler
}

// refuseSettlesOf makes every settle of issue fail at its commit: a trigger on check_states_owed
// raises on the delete of each mark of issue, which a settle runs in the transaction that stores
// the states it computed (checkStatesSettler.publish), so that transaction rolls back and the
// issue keeps its marks. A settle of any other issue runs as before.
func refuseSettlesOf(t *testing.T, rig *checkStatesRig, issue string) {
	t.Helper()
	if strings.ContainsAny(issue, `'\`) {
		t.Fatalf("the issue key %q cannot stand in the trigger's literal", issue)
	}
	rig.exec(t, `
		create function refuse_a_settle() returns trigger language plpgsql as $$
		begin
			raise exception 'the settle of % is refused', old.issue_key;
		end $$`)
	rig.exec(t, `
		create trigger refuse_the_settle before delete on check_states_owed for each row
		when (old.issue_key = '`+issue+`') execute function refuse_a_settle()`)
}

// TestATestHandoffDuringTheBackfillDrainAnswersAtOnceWhileItsIssueCannotSettle: a test handoff
// waits for no check state. Right after the backfill migration has marked 900 issues, about as
// many as hold an open pull request in production, a process's settler on production's schedule
// drains them, and every settle of the issue last in that queue fails (refuseSettlesOf). That
// process serves the issue's test handoff: it answers 201 within v37WriteSilence, while the drain
// still owes marks of other issues, records one test handoff and its handoff.recorded, stores no
// check_states_serial and answers none, and the issue still owes its mark. The control is the same
// handoff of the same issue holding no mark, which answers so whether or not a test handoff waits
// for its issue's marks. It fails where a test handoff waits for the marks of its issue that are
// due to settle: the settles fail, the wait runs out and the handoff answers 503
// CHECK_STATES_UNSETTLED and records nothing, an answer the keyed layer keeps under the request's
// Idempotency-Key, so the client of legion-envoy-v37.0.0, which asks again under that key after a
// 5xx, never records the handoff.
func TestATestHandoffDuringTheBackfillDrainAnswersAtOnceWhileItsIssueCannotSettle(t *testing.T) {
	t.Parallel()
	const issues = 900
	for _, row := range []struct {
		name string
		owed bool
	}{
		{"its issue owes a mark no settle can settle", true},
		{"the control: its issue owes no mark", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newDrainRig(t, issues)
			issue := rig.order[issues-1]
			marks := 1
			if !row.owed {
				rig.exec(t, `delete from check_states_owed where issue_key = $1`, issue)
				marks = 0
			}
			refuseSettlesOf(t, rig.checkStatesRig, issue)
			handler := startSettlingProcess(t, rig.checkStatesRig, "the handoff's process")

			answer := testwait.Receive(t, "the test handoff of "+issue+" to answer", startTimedHandoff(t, handler, issue))
			handoff := wantCreated(t, fmt.Sprintf("the test handoff of %s, answered %s after it began", issue, answer.took), answer.response)
			if answer.took >= v37WriteSilence {
				t.Fatalf("the test handoff of %s answered 201 %s after it began, want within %s, before the v37 client sends it again", issue, answer.took, v37WriteSilence)
			}
			t.Logf("the test handoff of %s answered 201 %s after it began", issue, answer.took)
			if left := dueCheckStateMarks(t, rig.database) - marks; left == 0 {
				t.Fatal("the drain owed no mark of another issue once the handoff answered, so the handoff shows nothing of a backlog")
			} else {
				t.Logf("%d marks of other issues were still due once the handoff answered", left)
			}

			id := handoffIDOf(t, handoff)
			if serial, held := serialMember(t, handoff); held {
				t.Fatalf("the test handoff answers check_states_serial %d, want none", serial)
			}
			var stored *int64
			if err := rig.database.Pool.QueryRow(context.Background(), `select check_states_serial from handoffs where id = $1::uuid`, id).Scan(&stored); err != nil {
				t.Fatalf("read the stored serial of the test handoff %s: %v", id, err)
			}
			if stored != nil {
				t.Fatalf("the test handoff %s stores check_states_serial %d, want it unset (null)", id, *stored)
			}
			if records, events := handoffsOf(t, rig.database, issue, "test"); records != 1 || events != 1 {
				t.Fatalf("%s holds %d test handoffs and %d handoff.recorded events, want exactly one of each", issue, records, events)
			}
			if held := marksOf(t, rig.database, issue); held != marks {
				t.Fatalf("%s holds %d marks once its test handoff answered, want %d", issue, held, marks)
			}
		})
	}
}
