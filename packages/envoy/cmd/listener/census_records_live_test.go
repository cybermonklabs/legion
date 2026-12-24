package main

// census_records_live_test.go is l-v-census-records: the census records (docs/architecture.md,
// "Census records") of listener processes of the census records' test build, on a NATS server of
// the test's own, with every listener line kept: registrations of each body and refusal, the two
// panics each with the record wrapper and without it, five relay sockets of two sessions, a
// graceful shutdown, a restart under the same replica, three short-budget runs each with the exit
// hold, a listener that serves no relay sockets, and a windowed run of five lifetimes. The docs'
// query files read every run's kept lines with the pinned DuckDB (internal/linequery). The build is
// an observation build, which holds a step at each of the census records' hooks once the test arms
// it through the build's control server (census_record_hooks_control.go).

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestEveryCensusRecordIsWrittenOnceWithItsSequenceAndLifetime is l-v-census-records.
func TestEveryCensusRecordIsWrittenOnceWithItsSequenceAndLifetime(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	var restarted *recordsListener
	var firstRecords []map[string]any
	var firstLines []keptLine
	var gracefulStart time.Time

	graceful := t.Run("the graceful run and its restart", func(t *testing.T) {
		gracefulStart = time.Now()
		l := r.startEdge(t, "records-edge", recordsReplica)
		type registration struct {
			what    string
			session string
			body    string
			status  int
			text    string
			want    map[string]any
		}
		value, blanks := "instance-of-records", "   "
		const valueSession, omittedSession = "ses_records_value", "ses_records_omitted"
		seqZero := 0
		rows := []registration{
			{what: "an instance id", session: valueSession, status: http.StatusOK,
				body: recordsRegistration(valueSession, value, map[string]any{"topics": []string{contracts.LegacyAgentSubject(valueSession), contracts.AgentSubject(edgeProject, valueSession)}}),
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": valueSession, "topics": float64(2), "resume": false, "client_instance_id_empty": false}},
			{what: "an omitted instance id, with a resume point", session: omittedSession, status: http.StatusOK,
				body: recordsRegistration(omittedSession, nil, map[string]any{"delivery": map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"seq": seqZero}}}),
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": omittedSession, "topics": float64(0), "resume": true, "client_instance_id_empty": true}},
			{what: "an empty instance id", session: "ses_records_empty_id", body: recordsRegistration("ses_records_empty_id", "", nil), status: http.StatusOK,
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_empty_id", "topics": float64(0), "resume": false, "client_instance_id_empty": true}},
			{what: "a blank instance id", session: "ses_records_blank_id", body: recordsRegistration("ses_records_blank_id", blanks, nil), status: http.StatusOK,
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_blank_id", "topics": float64(0), "resume": false, "client_instance_id_empty": true}},
			{what: "invalid JSON", session: "ses_records_invalid", body: "not json " + recordsBodyMarker, status: http.StatusBadRequest, text: "invalid json",
				want: map[string]any{"committed": true, "status": float64(400), "body": censusBodyUndecoded}},
			{what: "an empty session id", session: "ses_records_unnamed", body: recordsRegistration("", value, nil), status: http.StatusBadRequest, text: "session_id is required",
				want: map[string]any{"committed": true, "status": float64(400), "body": censusBodyDecoded, "session_id": "", "refusal_fields": []any{"session_id"}}},
			{what: "a session-binding refusal", session: "ses_records_bound_a", body: recordsRegistration("ses_records_bound_b", value, nil), status: http.StatusForbidden,
				text: "this access token acts as session ses_records_bound_a, so it may not act as ses_records_bound_b",
				want: map[string]any{"committed": true, "status": float64(403), "body": censusBodyDecoded, "session_id": "ses_records_bound_b", "refusal_fields": []any{"session_id"}}},
			{what: "a serving-port refusal", session: "ses_records_port", body: recordsRegistration("ses_records_port", value, map[string]any{"port": 1}), status: http.StatusBadRequest, text: "port is not supported",
				want: map[string]any{"committed": true, "status": float64(400), "body": censusBodyDecoded, "session_id": "ses_records_port", "refusal_fields": []any{"port"}}},
			{what: "a delivery refusal", session: "ses_records_no_consumer", body: recordsRegistration("ses_records_no_consumer", value, map[string]any{"delivery": map[string]any{"consumer": false}}),
				status: http.StatusConflict, text: "asked for no session consumer",
				want: map[string]any{"committed": true, "status": float64(409), "body": censusBodyDecoded, "session_id": "ses_records_no_consumer", "refusal_code": "not_requested"}},
		}
		var wanted []map[string]any
		// expect adds the record a registration wants, in the order sent. Every decoded body names
		// the plugin and its version that recordsRegistration sends.
		expect := func(want map[string]any) {
			if want["body"] == censusBodyDecoded {
				want["plugin"], want["plugin_version"] = "pi-envoy", "9.9.9"
			}
			wanted = append(wanted, want)
		}
		caused := []causedRegistration{{valueSession, 2, false}, {omittedSession, 0, true}, {"ses_records_empty_id", 0, true}, {"ses_records_blank_id", 0, true}}
		for _, row := range rows {
			status, body, err := r.register(t, l, row.session, row.body)
			if err != nil || status != row.status || !strings.Contains(body, row.text) {
				t.Fatalf("%s: answered %d %s (%v), want %d naming %q", row.what, status, body, err, row.status, row.text)
			}
			// An accepted registration's answer names its session, the listener and the consumer
			// delivery it holds, through the record wrapper as without it.
			var answer listenerwire.SubscribeResponse
			if row.status == http.StatusOK && (json.Unmarshal([]byte(body), &answer) != nil || answer.SessionID != row.want["session_id"] ||
				answer.MachineID != "records-edge" || answer.Delivery == nil || answer.Delivery.Mode != "consumer") {
				t.Fatalf("%s: answered %s, want the registration of %v through records-edge with its consumer delivery", row.what, body, row.want["session_id"])
			}
			expect(row.want)
		}

		// The two panics: one after its 200 is written, one before any status, each sent through
		// the record wrapper and then to the same handler without it (CensusHookWithoutWrapper), on
		// real connections. Each ends the client's connection with no answer, as net/http's own
		// panic handling does, and logs the server's panic line once. With the wrapper and without
		// it the client sees the same and the hook's panic unwinds alike to net/http's recover;
		// only the wrapped one is recorded.
		for _, row := range []struct {
			hook      string
			session   string
			committed bool
		}{{listenertest.CensusHookPanicAfterCommit, "ses_records_panic_after", true}, {listenertest.CensusHookPanicBeforeStatus, "ses_records_panic_before", false}} {
			outcomes := map[bool]panicOutcome{}
			for _, wrapped := range []bool{true, false} {
				session := row.session
				if !wrapped {
					session += "_unwrapped"
					l.arm(t, listenertest.CensusHookWithoutWrapper)
				}
				l.arm(t, row.hook)
				from := l.Output.Len()
				outcome := r.registerThenProbe(t, l, session, recordsRegistration(session, value, nil))
				if outcome.clientErr == "" {
					t.Fatalf("the registration that panics at %s, wrapped %t, was answered %d %s, want its connection ended", row.hook, wrapped, outcome.status, outcome.body)
				}
				outcome.panicLine, outcome.frames = l.panicOf(t, from, row.hook)
				if n := strings.Count(l.Output.String()[from:], "http: panic serving "); n != 1 {
					t.Fatalf("the registration that panics at %s, wrapped %t, logged %d panic lines, want one", row.hook, wrapped, n)
				}
				outcomes[wrapped] = outcome
			}
			native := strings.Split(outcomes[false].frames, "\n")
			if len(native) < 3 || !strings.HasPrefix(native[0], "net/http.(*conn).serve") || native[1] != "panic" || native[2] != "main.(*censusRecordHolds).panicAt" {
				t.Fatalf("without the record wrapper the panic at %s unwound through %q, want the hook's panic recovered by net/http's connection", row.hook, native)
			}
			if outcomes[true] != outcomes[false] {
				t.Fatalf("the registration that panics at %s came to %+v with the record wrapper and to %+v without it, want the same", row.hook, outcomes[true], outcomes[false])
			}
			want := map[string]any{"committed": row.committed, "body": censusBodyDecoded, "session_id": row.session, "topics": float64(0), "resume": false}
			if row.committed {
				want["status"] = float64(200)
				caused = append(caused, causedRegistration{row.session, 0, false})
			}
			expect(want)
		}

		// Five sockets of two sessions: the listener closes the first, the client closes the
		// second, the run drops the third's connection, and the client closes the fourth, of
		// another session, once a frame reached it; the fifth is held after its upgrade.
		const sessionA, sessionB = "ses_records_sock_a", "ses_records_sock_b"
		type socketWant struct {
			opened  map[string]any
			endedBy string
			code    float64
			reason  string
		}
		var sockets []socketWant
		sock1, opened := r.open(t, l, sessionA)
		sock1.client.sendRaw(websocket.BinaryMessage, []byte(recordsFrameMarker))
		if code, text := sock1.client.closeCode(10 * time.Second); code != websocket.CloseUnsupportedData || text != relaySocketReasonTextOnly {
			t.Fatalf("the first socket was closed %d %q, want %d %q", code, text, websocket.CloseUnsupportedData, relaySocketReasonTextOnly)
		}
		sockets = append(sockets, socketWant{opened, censusSocketEndedByListener, websocket.CloseUnsupportedData, relaySocketReasonTextOnly})
		sock2, opened := r.open(t, l, sessionA)
		if err := sock2.client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "the client closes"), time.Now().Add(5*time.Second)); err != nil {
			t.Fatalf("close the second socket: %v", err)
		}
		// The evidence of the second socket's end: the listener's answer to its client's close.
		sock2.client.closeCode(10 * time.Second)
		sockets = append(sockets, socketWant{opened, censusSocketEndedByClient, 0, ""})
		sock3, opened := r.open(t, l, sessionA)
		_ = sock3.client.conn.NetConn().Close()
		sockets = append(sockets, socketWant{opened, censusSocketEndedByClient, 0, ""})
		sock4, opened := r.open(t, l, sessionB)
		sock4.client.subscribeOwn(sessionB)
		publishRelayFrame(t, r.uri, sessionB, nil)
		if frame := sock4.client.next(10 * time.Second); frame.Op != "msg" {
			t.Fatalf("the fourth socket was sent %s, want the relay frame", frame.raw)
		}
		if err := sock4.client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "the client closes"), time.Now().Add(5*time.Second)); err != nil {
			t.Fatalf("close the fourth socket: %v", err)
		}
		sock4.client.closeCode(10 * time.Second)
		sockets = append(sockets, socketWant{opened, censusSocketEndedByClient, 0, ""})
		for i, socket := range sockets {
			l.awaitRecordAfter(t, fmt.Sprintf("closed record of socket %d", i+1), kindIs(censusRecordSocketClosed, socketKeys(socket.opened)))
		}

		l.arm(t, listenertest.CensusHookSocketBeforeAttach)
		fifthConn := make(chan *websocket.Conn, 1)
		go func() {
			conn, err := r.dial(t, l, sessionB)
			if err != nil {
				t.Errorf("open the fifth socket: %v", err)
			}
			fifthConn <- conn
		}()
		l.awaitHeld(t, listenertest.CensusHookSocketBeforeAttach, 1)
		fifth := startRelaySocketClient(t, testwait.Receive(t, "the fifth socket's upgrade", fifthConn))
		// The fifth socket's opened record was written before the hold caught it: the newest
		// opened record of its session, after the fourth socket's.
		fifthOpened := l.awaitRecordAfter(t, "opened record of the fifth socket", func(record map[string]any) bool {
			return record["kind"] == censusRecordSocketOpened && record["session_id"] == sessionB && recordSeq(record) > recordSeq(sockets[3].opened)
		})
		sockets = append(sockets, socketWant{fifthOpened, censusSocketEndedByListener, websocket.CloseServiceRestart, relaySocketReasonStopping})
		// Several process records before the shutdown, each due within an interval of the one
		// before it.
		processRecords := func() int {
			return len(slices.DeleteFunc(l.records(t), func(record map[string]any) bool { return record["kind"] != censusRecordProcess }))
		}
		deadline := time.Now().Add(time.Duration(5-processRecords()+2) * recordsInterval)
		if n := testwait.Until(t, l.name+" to write 5 process records", func() (int, bool) {
			n := processRecords()
			return n, n >= 5 || time.Now().After(deadline)
		}); n < 5 {
			t.Fatalf("%s wrote %d process records, want 5 by now, one each %s", l.name, n, recordsInterval)
		}

		// The graceful shutdown, with the fifth socket released once the sockets' stop has begun.
		// The stopping record is held until every socket's handler has returned, after its closed
		// record, so it is the process's last record and counts no open socket.
		l.arm(t, listenertest.CensusHookStoppingBeforeRecord)
		l.Terminate(t)
		l.WaitForOutput(t, "connection closed name=envoy-relay-sockets")
		l.release(t, listenertest.CensusHookSocketBeforeAttach)
		if code, text := fifth.closeCode(10 * time.Second); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
			t.Fatalf("the fifth socket was closed %d %q, want the stopping close %d %q", code, text, websocket.CloseServiceRestart, relaySocketReasonStopping)
		}
		if fifthClosed := l.awaitRecordAfter(t, "closed record of the fifth socket", kindIs(censusRecordSocketClosed, socketKeys(fifthOpened))); fifthClosed["reason"] != relaySocketReasonStopping {
			t.Fatalf("the fifth socket's closed record is %v, want the listener's stopping close", fifthClosed)
		}
		for _, socket := range sockets {
			l.awaitSocketLeft(t, socket.opened["pairing"])
		}
		l.awaitHeld(t, listenertest.CensusHookStoppingBeforeRecord, 1)
		l.release(t, listenertest.CensusHookStoppingBeforeRecord)
		l.WaitExit(t, "SIGTERM")

		records := requireRecordsOfProcess(t, l)
		// The relay log's records and the census records name the one lifetime of the process.
		relayRecords := 0
		for line := range strings.Lines(l.Output.Lines(`"msg":"` + relayLogRecord + `"`)) {
			var relayRecord map[string]any
			if err := json.Unmarshal([]byte(line), &relayRecord); err != nil || relayRecord["process_id"] != records[0]["lifetime_id"] {
				t.Fatalf("a relay log record of %s names the process %v, want the census records' lifetime %v: %s", l.name, relayRecord["process_id"], records[0]["lifetime_id"], line)
			}
			relayRecords++
		}
		if relayRecords == 0 {
			t.Fatalf("%s wrote no relay log record to compare its lifetime with", l.name)
		}
		firstRecords, firstLines = records, l.keptLines(t)

		// The restart under the same replica: a new lifetime, started later, numbered from 1.
		again := r.startEdge(t, "records-edge", recordsReplica)
		restarted = again
		if status, body, err := r.register(t, again, "ses_records_restart", recordsRegistration("ses_records_restart", value, nil)); err != nil || status != http.StatusOK {
			t.Fatalf("the registration after the restart answered %d %s (%v), want 200", status, body, err)
		}
		caused = append(caused, causedRegistration{"ses_records_restart", 0, false})
		expect(map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_restart", "topics": float64(0), "resume": false, "client_instance_id_empty": false})
		again.Terminate(t)
		again.WaitExit(t, "SIGTERM")
		restartRecords := requireRecordsOfProcess(t, again)
		var registrations []map[string]any
		for _, record := range slices.Concat(records, restartRecords) {
			if record["kind"] == censusRecordRegistration {
				registrations = append(registrations, record)
			}
		}

		t.Run("one registration record for each registration, with its keys", func(t *testing.T) {
			if len(registrations) != len(wanted) {
				t.Fatalf("%s and its restart wrote %d registration records, want one for each of the %d registrations: %v", l.name, len(registrations), len(wanted), registrations)
			}
			for i, want := range wanted {
				for key, value := range want {
					if fmt.Sprint(registrations[i][key]) != fmt.Sprint(value) {
						t.Fatalf("registration record %d holds %s %v, want %v: %v", i+1, key, registrations[i][key], value, registrations[i])
					}
				}
			}
		})
		t.Run("an undecoded body's record holds no decoded key", func(t *testing.T) {
			for i, got := range registrations {
				if got["body"] != censusBodyUndecoded {
					continue
				}
				for _, key := range []string{"session_id", "plugin", "plugin_version", "topics", "resume", "client_instance_id_empty"} {
					if _, holds := got[key]; holds {
						t.Fatalf("the undecoded registration record %d holds %s: %v", i+1, key, got)
					}
				}
			}
		})
		t.Run("a panic after its 200 has a committed record", func(t *testing.T) {
			if !slices.ContainsFunc(registrations, kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_panic_after", "committed": true, "status": float64(200)})) {
				t.Fatalf("the registration that panicked after its 200 has no committed record: %v", registrations)
			}
		})
		t.Run("a panic before any status has an uncommitted record with no status", func(t *testing.T) {
			before := slices.IndexFunc(registrations, kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_panic_before"}))
			if before < 0 || registrations[before]["committed"] != false || registrations[before]["status"] != nil {
				t.Fatalf("the registration that panicked before any status has no uncommitted record with no status: %v", registrations)
			}
		})

		t.Run("each socket has one opened and one closed record, paired, naming who ended it", func(t *testing.T) {
			for i, socket := range sockets {
				own := socketKeys(socket.opened)
				var openedRecords, closedRecords []map[string]any
				for _, record := range records {
					switch {
					case kindIs(censusRecordSocketOpened, own)(record):
						openedRecords = append(openedRecords, record)
					case kindIs(censusRecordSocketClosed, own)(record):
						closedRecords = append(closedRecords, record)
					}
				}
				if len(openedRecords) != 1 || len(closedRecords) != 1 {
					t.Fatalf("socket %d (%v) wrote %d opened and %d closed records, want one of each", i+1, own, len(openedRecords), len(closedRecords))
				}
				closed := closedRecords[0]
				if closed["replica"] != socket.opened["replica"] || closed["lifetime_id"] != socket.opened["lifetime_id"] {
					t.Fatalf("socket %d's records do not pair: %v and %v", i+1, socket.opened, closed)
				}
				listenerClose := socket.code != 0 && closed["code"] == socket.code && closed["reason"] == socket.reason
				clientClose := socket.code == 0 && closed["code"] == nil && closed["reason"] == nil
				if closed["ended_by"] != socket.endedBy || !listenerClose && !clientClose {
					t.Fatalf("socket %d's closed record is %v, want ended by %s with code %v and reason %q", i+1, closed, socket.endedBy, socket.code, socket.reason)
				}
			}
		})
		t.Run("the socket held before its attach has its opened record", func(t *testing.T) {
			if fifthOpened["session_id"] != sessionB || fifthOpened["pairing"] == nil {
				t.Fatalf("the socket held before its attach has no opened record: %v", fifthOpened)
			}
		})
		t.Run("the five sockets of two sessions take five pairing numbers", func(t *testing.T) {
			pairings := map[float64]bool{}
			for _, socket := range sockets {
				pairings[socket.opened["pairing"].(float64)] = true
			}
			if len(pairings) != 5 {
				t.Fatalf("the five sockets of two sessions were paired under %v, want five numbers", pairings)
			}
		})
		// The sockets open one after another across both sessions, so the one pairing counter
		// numbers them in that order.
		t.Run("the pairing numbers are a series apart from the record sequence", func(t *testing.T) {
			for i, socket := range sockets {
				pairing := uint64(socket.opened["pairing"].(float64))
				if pairing == recordSeq(socket.opened) {
					t.Fatalf("socket %d's opened record is numbered %d, its pairing number: want the pairing numbers apart from the record sequence", i+1, pairing)
				}
				if i == 0 {
					continue
				}
				if before := uint64(sockets[i-1].opened["pairing"].(float64)); pairing != before+1 {
					t.Fatalf("socket %d is paired under %d after socket %d's %d: want one series, one more at each open", i+1, pairing, i, before)
				}
			}
		})
		t.Run("no record holds a token, a proof, a header, a body or a frame", func(t *testing.T) {
			requireNoSecret(t, r, l)
			requireNoSecret(t, r, again)
		})
		t.Run("the restart under the same replica is a new lifetime numbered from 1", func(t *testing.T) {
			startAt, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(records[0]["lifetime_start"]))
			restartStart, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(restartRecords[0]["lifetime_start"]))
			if restartRecords[0]["replica"] != recordsReplica || restartRecords[0]["lifetime_id"] == records[0]["lifetime_id"] || !restartStart.After(startAt) || recordSeq(restartRecords[0]) != 1 {
				t.Fatalf("the restarted process's first record is %v, want the same replica, a new lifetime started after %s, numbered 1", restartRecords[0], startAt)
			}
		})
		t.Run("a process record each interval", func(t *testing.T) {
			var processAt []time.Time
			for _, record := range records {
				if record["kind"] == censusRecordProcess {
					processAt = append(processAt, recordTime(t, record, "time"))
				}
			}
			startAt, lastAt := recordTime(t, records[0], "lifetime_start"), recordTime(t, records[len(records)-1], "time")
			if want := int(lastAt.Sub(startAt)/recordsInterval) - 1; len(processAt) < want {
				t.Fatalf("%s wrote %d process records in %s, want one each %s", l.name, len(processAt), lastAt.Sub(startAt), recordsInterval)
			}
			for i := 1; i < len(processAt); i++ {
				if gap := processAt[i].Sub(processAt[i-1]); gap < recordsInterval/2 || gap > 2*recordsInterval {
					t.Fatalf("%s's process records %d and %d are %s apart, want one each %s", l.name, i, i+1, gap, recordsInterval)
				}
			}
		})
		t.Run("the stopping record is the last record and says how the stop went", func(t *testing.T) {
			last := records[len(records)-1]
			if last["kind"] != censusRecordStopping || last["shutdown_completed"] != true || last["serves_relay_sockets"] != true || last["relay_sockets_open"] != float64(0) ||
				last["pending"] != nil || last["final"] != nil {
				t.Fatalf("%s's last record is %v, want a stopping record that says Shutdown completed, that the listener serves relay sockets and that none was open, and names no pending count and no final", l.name, last)
			}
			if written := l.records(t); recordSeq(written[len(written)-1]) != recordSeq(last) {
				t.Fatalf("%s wrote %v after its stopping record, which carries the latest number %d", l.name, written[len(written)-1], recordSeq(last))
			}
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, copyOf(t, gracefulStart, slices.Concat(firstLines, again.keptLines(t))), caused)
		})
	})

	// Every other run does not depend on the graceful run, so it runs whatever that came to; the
	// reading rule reads the graceful run's records.
	t.Run("the reading rule", func(t *testing.T) {
		if !graceful {
			t.Fatal("the graceful run failed, so there are no records of it to read")
		}
		restartLines := restarted.keptLines(t)
		all := copyOf(t, gracefulStart, slices.Concat(firstLines, restartLines))
		t.Run("every kept record", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", all)
		})
		lifetime := fmt.Sprint(firstRecords[0]["lifetime_id"])
		t.Run("a registration record taken out reads as a gap", func(t *testing.T) {
			at := 1 + slices.IndexFunc(firstRecords[1:], func(record map[string]any) bool { return record["kind"] == censusRecordRegistration })
			if at < 1 || at == len(firstRecords)-1 {
				t.Fatalf("the graceful run wrote no registration record between two others: %v", firstRecords)
			}
			out := recordSeq(firstRecords[at])
			in := copyOf(t, gracefulStart, slices.Concat(without(firstLines, func(k keptLine) bool { return k.record() && k.seq() == out }), restartLines))
			requireReading(t, "record_gaps_tails.sql", in, span{kind: "gap", replica: recordsReplica, lifetime: lifetime, missing: out,
				from: recordTime(t, firstRecords[at-1], "time"), to: recordTime(t, firstRecords[at+1], "time")})
		})
		t.Run("the records after a process record taken out", func(t *testing.T) {
			at := slices.IndexFunc(firstRecords, func(record map[string]any) bool { return record["kind"] == censusRecordProcess })
			kept := recordSeq(firstRecords[at])
			in := copyOf(t, gracefulStart, slices.Concat(without(firstLines, func(k keptLine) bool { return k.record() && k.seq() > kept }), restartLines))
			restartStart, err := time.Parse(time.RFC3339Nano, fmt.Sprint(restartLines[0].keys["lifetime_start"]))
			if err != nil {
				t.Fatal(err)
			}
			requireReading(t, "record_gaps_tails.sql", in, span{kind: "unproven_tail", replica: recordsReplica, lifetime: lifetime,
				from: recordTime(t, firstRecords[at], "time"), to: restartStart})
		})
	})

	t.Run("the known-session warning", func(t *testing.T) {
		start := time.Now()
		seed, public := testnats.User(t)
		deny := []string{"STREAM.INFO", "STREAM.CREATE", "STREAM.UPDATE"}
		for i, verb := range deny {
			deny[i] = "$JS.API." + verb + ".KV_" + bus.KnownSessionBucket
		}
		uri := testnats.StartNkeyDenied(t, public, deny...)
		// The server's admin, which a connection without credentials is, provisions it, since the
		// listener's user may not read the known-session bucket it then cannot open.
		listenertest.Provision(t, uri, nil)
		started := listenertest.Start(t, listenertest.Options{Binary: r.binary, NATSURL: uri, MachineID: "records-warned", Token: listenerTestToken,
			Env: []string{"NATS_NKEY_SEED=" + seed, "ENVOY_INSTANCE_ID=records-warned"}, Unprovisioned: true})
		l := startRecordsListener(t, started, "records-warned", "records-warned")
		status, body := postRegistration(t, l.URL, http.MethodPost, recordsRegistration("ses_records_warned", "instance-warned", nil), bearer(listenerTestToken))
		var answer listenerwire.SubscribeResponse
		if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || !slices.Contains(answer.Warnings, knownBucketNotOpenWarning) {
			t.Fatalf("the registration through the listener whose known-session bucket is shut answered %d %s, want 200 with %q", status, body, knownBucketNotOpenWarning)
		}
		record := l.awaitRecord(t, "the warned registration's record", kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_warned"}))
		if record["committed"] != true || record["status"] != float64(200) || record["client_instance_id_empty"] != false {
			t.Fatalf("the warned registration's record is %v, want a committed 200", record)
		}
		l.Terminate(t)
		l.WaitExit(t, "SIGTERM")
		records := requireRecordsOfProcess(t, l)
		if last := records[len(records)-1]; last["kind"] != censusRecordStopping || last["shutdown_completed"] != true || last["serves_relay_sockets"] != false {
			t.Fatalf("%s's last record is %v, want a stopping record that says Shutdown completed and that the listener serves no relay sockets", l.name, last)
		}
		in := copyOf(t, start, l.keptLines(t))
		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", in)
		})
		t.Run("control: start a tail at every stopping record", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, nil, tailAtEveryStop)
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, in, []causedRegistration{{"ses_records_warned", 0, false}})
		})
	})

	t.Run("a listener that serves no relay sockets", func(t *testing.T) {
		start := time.Now()
		l := r.startShared(t, "records-no-sockets")
		rows := []struct {
			caused   causedRegistration
			instance any
			delivery map[string]any
		}{
			{causedRegistration{"ses_records_shared_value", 2, false}, "instance-shared", nil},
			{causedRegistration{"ses_records_shared_omitted", 0, true}, nil, nil},
			{causedRegistration{"ses_records_shared_blank", 1, true}, "  ", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"seq": 0}}},
		}
		var caused []causedRegistration
		for _, row := range rows {
			extra := map[string]any{"topics": recordsTopics(row.caused.session, row.caused.topics)}
			if row.delivery != nil {
				extra["delivery"] = row.delivery
			}
			if status, answer := postRegistration(t, l.URL, http.MethodPost, recordsRegistration(row.caused.session, row.instance, extra), bearer(listenerTestToken)); status != http.StatusOK {
				t.Fatalf("the registration of %s answered %d %s, want 200", row.caused.session, status, answer)
			}
			caused = append(caused, row.caused)
		}
		if status, answer := postRegistration(t, l.URL, http.MethodPost, "not json", bearer(listenerTestToken)); status != http.StatusBadRequest {
			t.Fatalf("the invalid registration answered %d %s, want 400", status, answer)
		}
		l.Terminate(t)
		l.WaitExit(t, "SIGTERM")
		records := requireRecordsOfProcess(t, l)
		last := records[len(records)-1]
		if _, counts := last["relay_sockets_open"]; last["kind"] != censusRecordStopping || last["shutdown_completed"] != true || last["serves_relay_sockets"] != false || counts {
			t.Fatalf("%s's last record is %v, want a stopping record that says Shutdown completed and that the listener serves no relay sockets, with no count of them", l.name, last)
		}
		in := copyOf(t, start, l.keptLines(t))
		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", in)
		})
		t.Run("control: start a tail at every stopping record", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, nil, tailAtEveryStop)
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, in, caused)
		})
	})

	// register sends one accepted registration of session to the edge listener l, the run's own
	// that its copy feeds twice.
	register := func(t *testing.T, l *recordsListener, session string) causedRegistration {
		t.Helper()
		if status, body, err := r.register(t, l, session, recordsRegistration(session, "instance-"+session, nil)); err != nil || status != http.StatusOK {
			t.Fatalf("the registration of %s answered %d %s (%v), want 200", session, status, body, err)
		}
		return causedRegistration{session, 0, false}
	}
	// shortStop signals l with the exit hold armed, waits for its stopping record and its held
	// exit, runs released, then releases the exit and waits for the process to end. It answers
	// the stopping record and every record after it.
	shortStop := func(t *testing.T, l *recordsListener, during func(signalled time.Time), released func()) shortRun {
		t.Helper()
		l.arm(t, listenertest.CensusHookExit)
		signalled := l.Terminate(t)
		if during != nil {
			during(signalled)
		}
		stopping := l.awaitRecordWithin(t, "stopping record", signalled, recordsStopBudget+recordsAfterEvidence, "its SIGTERM", kindIs(censusRecordStopping, nil))
		l.awaitHeld(t, listenertest.CensusHookExit, 1)
		if released != nil {
			released()
		}
		l.release(t, listenertest.CensusHookExit)
		l.WaitExit(t, "the exit hold's release")
		records := requireRecordsOfProcess(t, l)
		requireNoSecret(t, r, l)
		run := shortRun{l: l, stopping: stopping, drained: drainOutcome(l)}
		for _, record := range records {
			if recordSeq(record) > recordSeq(stopping) {
				run.afterStop = append(run.afterStop, record)
			}
		}
		return run
	}
	// pairRun is the first short-budget run and its pair: an in-flight request when the shutdown
	// starts, new requests during it, and the drain, with a socket held between its upgrade and
	// attach or with none.
	pairRun := func(t *testing.T, machine string, holdSocket bool) shortRun {
		t.Helper()
		start := time.Now()
		l := r.startEdge(t, machine, machine)
		caused := register(t, l, "ses_records_"+strings.ReplaceAll(machine, "-", "_"))
		var held chan *websocket.Conn
		if holdSocket {
			l.arm(t, listenertest.CensusHookSocketBeforeAttach)
			held = make(chan *websocket.Conn, 1)
			go func() {
				conn, err := r.dial(t, l, "ses_records_short_socket")
				if err != nil {
					t.Errorf("open the held socket: %v", err)
				}
				held <- conn
			}()
			l.awaitHeld(t, listenertest.CensusHookSocketBeforeAttach, 1)
		}
		slow := r.startSlowRequest(t, l, "ses_records_in_flight")
		var stopped time.Duration
		var inFlight int
		run := shortStop(t, l, func(signalled time.Time) {
			stopped = stopAccepting(t, l, signalled)
			inFlight = slow.finish(t)
		}, func() {
			if holdSocket {
				client := startRelaySocketClient(t, testwait.Receive(t, "the held socket's upgrade", held))
				l.release(t, listenertest.CensusHookSocketBeforeAttach)
				if code, text := client.closeCode(10 * time.Second); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
					t.Fatalf("the held socket was closed %d %q, want the stopping close", code, text)
				}
				l.awaitRecordAfter(t, "closed record of the held socket that names the listener's stopping close", stoppingCloseOf("ses_records_short_socket"))
			}
		})
		run.start, run.stopped, run.inFlight, run.caused = start, stopped, inFlight, []causedRegistration{caused}
		return run
	}

	t.Run("the first short-budget run and its pair with no socket held", func(t *testing.T) {
		held := pairRun(t, "records-short-1", true)
		none := pairRun(t, "records-short-1-none", false)
		t.Logf("HTTP stopped accepting %s after SIGTERM with a socket held and %s with none (tolerance %s); in flight %d and %d; drain %q and %q",
			held.stopped, none.stopped, recordsStopTolerance, held.inFlight, none.inFlight, held.drained, none.drained)
		t.Run("a held socket moves neither the stop of HTTP nor the answer in flight nor the drain", func(t *testing.T) {
			if gap := held.stopped - none.stopped; gap > recordsStopTolerance || -gap > recordsStopTolerance {
				t.Fatalf("HTTP stopped accepting %s after SIGTERM with a socket held and %s with none, want within %s", held.stopped, none.stopped, recordsStopTolerance)
			}
			if held.inFlight != none.inFlight || held.inFlight == 0 {
				t.Fatalf("the request in flight at the shutdown was answered %d with a socket held and %d with none, want the same answer", held.inFlight, none.inFlight)
			}
			if held.drained != none.drained {
				t.Fatalf("the delivery drain ended %q with a socket held and %q with none, want the same", held.drained, none.drained)
			}
		})
		t.Run("the stopping record counts the held socket", func(t *testing.T) {
			if held.stopping["shutdown_completed"] != true || held.stopping["serves_relay_sockets"] != true || held.stopping["relay_sockets_open"] != float64(1) {
				t.Fatalf("with a socket held the stopping record is %v, want Shutdown completed and the one socket open", held.stopping)
			}
			if none.stopping["shutdown_completed"] != true || none.stopping["serves_relay_sockets"] != true || none.stopping["relay_sockets_open"] != float64(0) || len(none.afterStop) != 0 {
				t.Fatalf("with no socket held the stopping record is %v and %v follow it, want Shutdown completed, no socket open and nothing after it", none.stopping, none.afterStop)
			}
		})
		t.Run("the held socket's closed record alone follows the stopping record", func(t *testing.T) {
			if len(held.afterStop) != 1 || held.afterStop[0]["kind"] != censusRecordSocketClosed {
				t.Fatalf("with a socket held the records after the stopping record are %v, want the socket's closed record alone", held.afterStop)
			}
		})
		heldIn := copyOf(t, held.start, held.l.keptLines(t))
		noneIn := copyOf(t, none.start, none.l.keptLines(t))
		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", heldIn, tailAfter(t, held.stopping))
			requireReading(t, "record_gaps_tails.sql", noneIn)
		})
		t.Run("control: end each tail at its stopping record", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", heldIn, []span{tailAfter(t, held.stopping)}, tailEndsAtStop)
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, heldIn, held.caused)
			requireR10Counts(t, noneIn, none.caused)
		})
	})

	t.Run("the second short-budget run, a request held before the wrapper", func(t *testing.T) {
		start := time.Now()
		l := r.startEdge(t, "records-short-2", "records-short-2")
		caused := []causedRegistration{register(t, l, "ses_records_short_2")}
		l.arm(t, listenertest.CensusHookBeforeWrapper)
		answered := make(chan int, 1)
		go func() {
			status, _, _ := r.register(t, l, "ses_records_unwrapped", recordsRegistration("ses_records_unwrapped", "instance-unwrapped", nil))
			answered <- status
		}()
		l.awaitHeld(t, listenertest.CensusHookBeforeWrapper, 1)
		var status int
		run := shortStop(t, l, nil, func() {
			l.release(t, listenertest.CensusHookBeforeWrapper)
			status = testwait.Receive(t, "the held request's answer", answered)
			l.awaitRecordAfter(t, "record of the held request", kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_unwrapped"}))
		})
		if status == http.StatusOK {
			caused = append(caused, causedRegistration{"ses_records_unwrapped", 0, false})
		}
		t.Run("the stopping record says Shutdown did not complete, and the held request's record follows it", func(t *testing.T) {
			if run.stopping["shutdown_completed"] != false || run.stopping["serves_relay_sockets"] != true || run.stopping["relay_sockets_open"] != float64(0) {
				t.Fatalf("with a request held before the wrapper the stopping record is %v, want Shutdown not completed and no socket open", run.stopping)
			}
			if len(run.afterStop) != 1 || run.afterStop[0]["session_id"] != "ses_records_unwrapped" {
				t.Fatalf("after the stopping record come %v, want the held request's record", run.afterStop)
			}
		})
		lines := l.keptLines(t)
		kept := copyOf(t, start, lines)
		heldOut := copyOf(t, start, without(lines, func(k keptLine) bool {
			return isRegistrationRecord(k) && k.keys["session_id"] == "ses_records_unwrapped"
		}))
		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", kept, tailAfter(t, run.stopping))
		})
		t.Run("control: start the tail at the lifetime's last kept record", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", kept, []span{tailAfter(t, run.stopping)}, tailFromLastKept)
		})
		t.Run("the reading of R10's records with the held request's record taken out", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", heldOut, tailAfter(t, run.stopping))
		})
		t.Run("control: start no tail at a stopping record whose Shutdown failed", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", heldOut, []span{tailAfter(t, run.stopping)}, noTailOnFailure)
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, kept, caused)
		})
	})

	t.Run("the third short-budget run, a socket held inside its upgrade", func(t *testing.T) {
		start := time.Now()
		l := r.startEdge(t, "records-short-3", "records-short-3")
		caused := []causedRegistration{register(t, l, "ses_records_short_3")}
		l.arm(t, listenertest.CensusHookSocketInUpgrade)
		type dialed struct {
			conn *websocket.Conn
			err  error
		}
		// A run that fails ends the test with this dial still held in the upgrade, and a goroutine
		// may not fail a test that has ended, so the dial's error is read on the test's goroutine.
		upgraded := make(chan dialed, 1)
		go func() {
			conn, err := r.dial(t, l, "ses_records_upgrading")
			upgraded <- dialed{conn, err}
		}()
		l.awaitHeld(t, listenertest.CensusHookSocketInUpgrade, 1)
		run := shortStop(t, l, nil, func() {
			l.release(t, listenertest.CensusHookSocketInUpgrade)
			held := testwait.Receive(t, "the held upgrade", upgraded)
			if held.err != nil {
				t.Fatalf("open the socket held in its upgrade: %v", held.err)
			}
			client := startRelaySocketClient(t, held.conn)
			if code, text := client.closeCode(10 * time.Second); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
				t.Fatalf("the socket held in its upgrade was closed %d %q, want the stopping close", code, text)
			}
			l.awaitRecordAfter(t, "closed record of the socket held in its upgrade that names the listener's stopping close", stoppingCloseOf("ses_records_upgrading"))
		})
		t.Run("the stopping record counts the socket held in its upgrade, whose records follow it", func(t *testing.T) {
			if open, _ := run.stopping["relay_sockets_open"].(float64); open == 0 || run.stopping["serves_relay_sockets"] != true {
				t.Fatalf("with a socket held inside its upgrade the stopping record is %v, want a count of open sockets that is not zero", run.stopping)
			}
			var kinds []any
			for _, record := range run.afterStop {
				kinds = append(kinds, record["kind"])
			}
			if !slices.Equal(kinds, []any{censusRecordSocketOpened, censusRecordSocketClosed}) {
				t.Fatalf("after the stopping record come %v, want every record of the held socket", run.afterStop)
			}
		})
		lines := copyOf(t, start, l.keptLines(t))
		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", lines, tailAfter(t, run.stopping))
		})
		t.Run("control: end each tail at its stopping record", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", lines, []span{tailAfter(t, run.stopping)}, tailEndsAtStop)
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, lines, caused)
		})
	})

	t.Run("the windowed run of five lifetimes", func(t *testing.T) {
		type sent struct {
			l      *recordsListener
			caused causedRegistration
			inside bool
		}
		var registered []sent
		registerShared := func(l *recordsListener, session string, topics int, inside bool) {
			t.Helper()
			body := recordsRegistration(session, "instance-"+session, map[string]any{"topics": recordsTopics(session, topics)})
			if status, answer := postRegistration(t, l.URL, http.MethodPost, body, bearer(listenerTestToken)); status != http.StatusOK {
				t.Fatalf("the registration of %s answered %d %s, want 200", session, status, answer)
			}
			registered = append(registered, sent{l, causedRegistration{session, topics, false}, inside})
		}
		within := 3 * max(recordsInterval, recordsMarkInterval)
		pastEdge := func(edge time.Time) {
			t.Helper()
			timer := time.NewTimer(time.Until(edge.Add(time.Second + 100*time.Millisecond)))
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-testwait.Context(t).Done():
				t.Fatal("the window's edge outlasted the test")
			}
		}

		first, second, fifth := r.startShared(t, "records-win-1"), r.startShared(t, "records-win-2"), r.startShared(t, "records-win-5")
		registerShared(first, "ses_records_win_1_before", 1, false)
		registerShared(second, "ses_records_win_2_before", 1, false)
		for _, l := range []*recordsListener{first, second, fifth} {
			l.awaitKept(t, "a process record", time.Time{}, within, isProcessRecord)
		}
		first.awaitKept(t, "a mark line", time.Time{}, within, isMark)

		windowStart := time.Now()
		registerShared(first, "ses_records_win_1_inside", 3, true)
		registerShared(second, "ses_records_win_2_inside", 2, true)
		// The third lifetime starts inside the window by its stamp too, which gives its start to
		// the second.
		pastEdge(windowStart)
		third := r.startShared(t, "records-win-3")
		registerShared(third, "ses_records_win_3_first", 1, true)
		registerShared(third, "ses_records_win_3_second", 2, true)
		fifthProcess := fifth.awaitKept(t, "a process record inside the window", windowStart, within, isProcessRecord)
		registerShared(fifth, "ses_records_win_5_after_process", 1, true)
		// The record is queued as the answer goes out, and a kill loses what the Log has not yet
		// written; the copy takes it out itself.
		fifth.awaitRecordAfter(t, "record of ses_records_win_5_after_process", kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_win_5_after_process"}))
		fifth.Signal(t, syscall.SIGKILL)
		fifth.WaitExit(t, "SIGKILL")
		first.awaitKept(t, "a process record inside the window", windowStart, within, isProcessRecord)
		first.awaitKept(t, "a mark line inside the window", windowStart, within, isMark)
		second.awaitKept(t, "a process record inside the window", windowStart, within, isProcessRecord)
		windowEnd := time.Now()

		registerShared(first, "ses_records_win_1_after", 1, false)
		pastEdge(windowEnd)
		fourth := r.startShared(t, "records-win-4")
		registerShared(fourth, "ses_records_win_4", 1, false)
		fourth.awaitKept(t, "its second record", time.Time{}, within, func(k keptLine) bool { return k.record() && k.seq() == 2 })
		first.awaitKept(t, "a process record after the window", windowEnd, within, isProcessRecord)
		first.awaitKept(t, "a mark line after the window", windowEnd, within, isMark)
		stopped := []*recordsListener{first, second, third, fourth}
		for _, l := range stopped {
			l.Terminate(t)
		}
		for _, l := range stopped {
			l.WaitExit(t, "SIGTERM")
		}
		lifetimes := []*recordsListener{first, second, third, fourth, fifth}
		kept := map[*recordsListener][]keptLine{}
		lifetimeOf := map[*recordsListener]string{}
		for _, l := range lifetimes {
			records := requireRecordsOfProcess(t, l)
			kept[l], lifetimeOf[l] = l.keptLines(t), fmt.Sprint(records[0]["lifetime_id"])
		}

		// The first lifetime runs across both bounds with registrations, records, session-start
		// lines and marks on each side of each.
		side := func(at time.Time) int {
			switch {
			case at.Before(windowStart):
				return 0
			case at.Before(windowEnd):
				return 1
			}
			return 2
		}
		for what, match := range map[string]func(keptLine) bool{"registration record": isRegistrationRecord, "process record": isProcessRecord, "session-start line": isSessionStart, "mark line": isMark} {
			var sides [3]int
			for _, line := range kept[first] {
				if match(line) {
					sides[side(line.at(t))]++
				}
			}
			if slices.Contains(sides[:], 0) {
				t.Fatalf("%s wrote %v of its %ss before, inside and after the window, want some on each side of each bound", first.name, sides, what)
			}
		}

		// What the run takes out of the copy.
		firstInside := func(match func(keptLine) bool) keptLine {
			at := slices.IndexFunc(kept[first], func(k keptLine) bool { return match(k) && !k.at(t).Before(windowStart) })
			return kept[first][at]
		}
		lostRecord := firstInside(keptLine.record)
		lostLine := firstInside(func(k keptLine) bool { return !k.record() })
		takenOut := map[*recordsListener]func(keptLine) bool{
			first: func(k keptLine) bool {
				return k.record() && k.seq() == lostRecord.seq() || !k.record() && k.number() == lostLine.number()
			},
			second: func(k keptLine) bool { return k.record() && k.at(t).Before(windowStart) },
			third:  func(k keptLine) bool { return k.record() && k.seq() == 1 },
			fourth: func(k keptLine) bool { return k.record() && k.seq() == 1 },
			fifth:  func(k keptLine) bool { return k.record() && k.seq() > fifthProcess.seq() },
		}
		var fed []keptLine
		feeds := map[*recordsListener][]keptLine{}
		for _, l := range lifetimes {
			feeds[l] = without(kept[l], takenOut[l])
			fed = append(fed, feeds[l]...)
		}
		in := linequery.Input{WindowStart: windowStart, WindowEnd: windowEnd, Entries: entriesOf(fed)}
		recordsOf := func(l *recordsListener) []keptLine {
			return slices.DeleteFunc(slices.Clone(feeds[l]), func(k keptLine) bool { return !k.record() })
		}
		linesOf := func(l *recordsListener) []keptLine { return slices.DeleteFunc(slices.Clone(feeds[l]), keptLine.record) }
		// around is the span between the kept neighbours of a number lost from ordered, within the
		// window.
		around := func(ordered []keptLine, lost uint64, number func(keptLine) uint64) (time.Time, time.Time) {
			slices.SortFunc(ordered, func(a, b keptLine) int { return cmp.Compare(number(a), number(b)) })
			next := slices.IndexFunc(ordered, func(k keptLine) bool { return number(k) > lost })
			from, to := ordered[next-1].at(t), ordered[next].at(t)
			if from.Before(windowStart) {
				from = windowStart
			}
			if to.After(windowEnd) {
				to = windowEnd
			}
			return from, to
		}
		firstKept := func(l *recordsListener) keptLine {
			records := recordsOf(l)
			slices.SortFunc(records, func(a, b keptLine) int { return cmp.Compare(a.seq(), b.seq()) })
			return records[0]
		}
		thirdStart, err := time.Parse(time.RFC3339Nano, fmt.Sprint(firstKept(third).keys["lifetime_start"]))
		if err != nil {
			t.Fatal(err)
		}
		gapFrom, gapTo := around(recordsOf(first), lostRecord.seq(), keptLine.seq)
		reading := []span{
			{kind: "gap", replica: first.replica, lifetime: lifetimeOf[first], missing: lostRecord.seq(), from: gapFrom, to: gapTo},
			{kind: "unproven_start", replica: second.replica, lifetime: lifetimeOf[second], from: windowStart, to: firstKept(second).at(t)},
			{kind: "unproven_start", replica: third.replica, lifetime: lifetimeOf[third], from: thirdStart, to: firstKept(third).at(t)},
			{kind: "unproven_tail", replica: fifth.replica, lifetime: lifetimeOf[fifth], from: fifthProcess.at(t), to: windowEnd},
		}
		lineFrom, lineTo := around(linesOf(first), lostLine.number(), keptLine.number)
		lineGaps := []span{{kind: "gap", replica: first.replica, lifetime: lifetimeOf[first], missing: lostLine.number(), from: lineFrom, to: lineTo}}

		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", in, reading...)
		})
		t.Run("the gaps over the lines and marks", func(t *testing.T) {
			requireReading(t, "line_gaps.sql", in, lineGaps...)
		})
		t.Run("the session starts", func(t *testing.T) {
			starts := 0
			for _, s := range registered {
				if s.inside {
					starts++
				}
			}
			if isSessionStart(lostLine) {
				starts--
			}
			want := []string{fmt.Sprintf(`{"event":"envoy.session_start","how":"registered","lines":%d}`, starts)}
			if got := linequery.Run(t, "session_starts_ends.sql", in); !slices.Equal(got, want) {
				t.Fatalf("session_starts_ends.sql answers %v, want %v", got, want)
			}
			t.Run("control: ignore the window's bounds in the session-start query file", func(t *testing.T) {
				if slices.Equal(controlCopy(t, "session_starts_ends.sql", in, countsAnyTime), want) {
					t.Fatal("the copy of session_starts_ends.sql that ignores the window answers the count too")
				}
			})
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			var caused []causedRegistration
			for _, s := range registered {
				out := slices.ContainsFunc(kept[s.l], func(k keptLine) bool {
					return isRegistrationRecord(k) && k.keys["session_id"] == s.caused.session && takenOut[s.l](k)
				})
				if s.inside && !out {
					caused = append(caused, s.caused)
				}
			}
			requireR10Counts(t, in, caused)
			t.Run("control: ignore the window's bounds in an R10 query file", func(t *testing.T) {
				if slices.Equal(controlCopy(t, "registrations_accepted.sql", in, countsAnyTime), []string{fmt.Sprintf(`{"accepted":%d}`, len(caused))}) {
					t.Fatal("the copy of registrations_accepted.sql that ignores the window answers the count too")
				}
			})
		})
		t.Run("control: drop the entries after the window before the reading of R10's records", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, reading, recordsAfterOut)
		})
		t.Run("control: drop the entries before the window before the reading of R10's records", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, reading, recordsBeforeOut)
		})
		t.Run("control: start each unproven span at the window's start alone", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, reading, startAtWindow)
		})
		t.Run("control: take the second lifetime's first kept record in the window as its start", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, reading, startAtFirstKept)
		})
		t.Run("control: look for gaps only between kept lines inside the window", func(t *testing.T) {
			requireReadingControl(t, "line_gaps.sql", in, lineGaps, linesInWindow)
		})
	})
}
