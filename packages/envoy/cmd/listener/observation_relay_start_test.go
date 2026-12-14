package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startGatePath is relay-before-first-start's route on the observation build's control server.
const startGatePath = "/test/gates/" + listenertest.GateRelayBeforeFirstStart

// startHoldListener starts the observation build (moveListenerBinary) for machine on uri with the
// relay log records on and instance as its instance id, held at its first bind when held.
func startHoldListener(t *testing.T, uri, machine, instance string, held bool) *listenertest.Listener {
	t.Helper()
	return startMoveListener(t, uri, machine, held, relayLogOn, "ENVOY_INSTANCE_ID="+instance)
}

// sessionPutter writes a session's entry naming a machine through the test's own session registry,
// as a registration through that machine's listener writes it, with no consumer call. It opens the
// session bucket, so the test's first listener must have started, which provisions the server
// (listenertest.Provision).
func sessionPutter(t *testing.T, publisher *bus.Client) func(sessionID, machine, epoch string) {
	t.Helper()
	registrar, err := session.OpenSessionRegistry(t.Context(), publisher.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the test's session registry: %v", err)
	}
	t.Cleanup(registrar.StopWatch)
	return func(sessionID, machine, epoch string) {
		t.Helper()
		if err := registrar.Put(sessionID, session.SessionEntry{SelfSubscribed: true, MachineID: machine, Delivery: session.DeliveryConsumer, Epoch: epoch, Projects: []string{}}); err != nil {
			t.Fatalf("write %s's entry naming %s: %v", sessionID, machine, err)
		}
	}
}

// awaitStartHeld waits for the listener's start-held event of sessionID numbered after after:
// relay-before-first-start refused an attempt to make a new relay of the session.
func awaitStartHeld(t *testing.T, listener *listenertest.Listener, after uint64, sessionID, when string) listenertest.Event {
	t.Helper()
	return listener.Control.Await(t, after, fmt.Sprintf("relay-before-first-start to refuse a new relay of %s %s", sessionID, when), func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventStartHeld && event.SessionID == sessionID && event.Barrier == listenertest.GateRelayBeforeFirstStart
	})
}

// requireOnlyRelays fails t unless every relay log record listener wrote of sessionID names one of
// relays: none at all where relays is empty.
func requireOnlyRelays(t *testing.T, listener *listenertest.Listener, sessionID string, relays ...string) {
	t.Helper()
	for _, record := range linesIn(listener.Output.String(), relayLogRecord, map[string]any{"session_id": sessionID}) {
		if relay, _ := record["relay_id"].(string); !slices.Contains(relays, relay) {
			t.Errorf("the listener on port %d wrote %v of a relay of %s other than %v", listener.Port, record, sessionID, relays)
		}
	}
}

// requireOnlyHeldEvents fails t unless the listener's control stream names sessionID in start-held
// events alone, at least one, beside reaches of relay-before-move-heard, the cache's barrier, that
// name no run: no run of it started, pulled or reached a barrier.
func requireOnlyHeldEvents(t *testing.T, listener *listenertest.Listener, sessionID string) {
	t.Helper()
	held := 0
	for _, event := range listener.Control.Events(t, 0) {
		switch {
		case event.SessionID != sessionID:
		case event.Kind == listenertest.EventStartHeld:
			held++
		case event.Barrier == listenertest.BarrierRelayBeforeMoveHeard && event.RunID == "":
		default:
			t.Errorf("the listener on port %d recorded %+v of %s, whose every new relay the gate holds", listener.Port, event, sessionID)
		}
	}
	if held == 0 {
		t.Errorf("the listener on port %d recorded no start-held event of %s", listener.Port, sessionID)
	}
}

// requireEngaged fails t unless report holds each of sessionIDs engaged, with its first attempt's
// time and no fewer attempts than least, and discarded as discarded says.
func requireEngaged(t *testing.T, report listenertest.StartHoldReport, least int, discarded bool, sessionIDs ...string) {
	t.Helper()
	for _, sessionID := range sessionIDs {
		hold, held := report.Hold(sessionID)
		if !held || !hold.Engaged || hold.FirstAttempt == nil || hold.Attempts < least || hold.Discarded != discarded {
			t.Errorf("the gate reports %s as %+v (held %t), want engaged with a first attempt, at least %d attempts and discarded %t", sessionID, hold, held, least, discarded)
		}
	}
}

// storedRowHash is the hex SHA-256 of sessionID's interest row as the bucket stores it, decoded
// into store.Interest and written again by encoding/json, as recipient-row-observed hashes the row
// its interest copy caches.
func storedRowHash(t *testing.T, publisher *bus.Client, sessionID string) string {
	t.Helper()
	interests, err := publisher.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	entry, err := interests.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's interest row: %v", sessionID, err)
	}
	var row store.Interest
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		t.Fatalf("decode %s's interest row %s: %v", sessionID, entry.Value(), err)
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode %s's interest row: %v", sessionID, err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// Every way the listener makes a new relay of a session meets relay-before-first-start, as the
// relay's lifecycle reaches it, in one observation-build listener with the relay log records on:
//
//   - the ownership gain: a session armed and registered while the first bind is held is the
//     gain's to start, and the gain's attempt is refused after its gain-start event;
//   - ending: a session whose relay the gain started is held before that start's record, its move
//     to another machine ends the relay while its run still waits, and its registration back makes
//     an attempt the gate refuses; a second armed session, whose entry the test writes after that
//     move, shows the move applied first, since the cache hears the two records in order;
//   - absent: a session no relay served, armed before its first registration;
//   - finished: a session whose relay ended once it moved away, the end written, then registered
//     back;
//   - the excluded row: an armed session whose relay exists has its run replaced by a registration
//     of a new epoch, in the same relay, unrefused, and is delivered through it;
//   - an unarmed session registered last starts its relay and is delivered while the gate holds
//     the others.
//
// A held session's relay never exists: no relay log record of a relay other than one it had before
// its arm, and no event of a run, a pull or a barrier of it. The report names each attempt, and an
// armed session no attempt met is not engaged.
func TestEveryNewRelayIdentityHonorsAnArmedStartHold(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, elsewhere, instance = "start-hold-rows", "start-hold-rows-elsewhere", "start-hold-rows-a"
	const (
		gained   = "ses_start_hold_gained"
		ending   = "ses_start_hold_ending"
		marker   = "ses_start_hold_marker"
		absent   = "ses_start_hold_absent"
		finished = "ses_start_hold_finished"
		replaced = "ses_start_hold_replaced"
		unarmed  = "ses_start_hold_unarmed"
	)
	publisher := connectPublisher(t, uri)
	a := startHoldListener(t, uri, machine, instance, true)
	put := sessionPutter(t, publisher)
	control := a.Control
	standIns := map[string]*listenertest.StandIn{}
	for _, sessionID := range []string{gained, ending, absent, finished, replaced, unarmed} {
		standIns[sessionID] = listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	}

	// The ownership gain.
	if ack := control.ArmStartHolds(t, gained); ack.Gate != listenertest.GateRelayBeforeFirstStart || ack.Instance != instance || !slices.Equal(ack.SessionIDs, []string{gained}) || ack.Count != 1 {
		t.Fatalf("the arm of %s answered %+v, want the gate, the instance %s and the one session", gained, ack, instance)
	}
	registerMoveSession(t, a, gained)
	registerMoveSession(t, a, ending)
	recordHold := control.Arm(t, barrierRelayStartAfterJudgmentBeforeRecord, listenertest.Selector{SessionID: ending})
	seq := control.Seq(t)
	control.Release(t, initialBindHold(t, a).ID)
	a.WaitForOutput(t, readyLine)
	gain := control.Await(t, seq, "the first bind's gain", func(event listenertest.Event) bool { return event.Kind == listenertest.EventGainStart })
	if held := awaitStartHeld(t, a, seq, gained, "at the gain"); held.Seq < gain.Seq {
		t.Fatalf("the gate refused %s at event %d, before the gain's start at %d", gained, held.Seq, gain.Seq)
	}

	// Ending.
	reached := control.AwaitReached(t, seq, recordHold)
	if reached.SessionID != ending || reached.RelayID == "" {
		t.Fatalf("the record hold caught %+v, want the gain's start of %s with its relay id", reached.Point, ending)
	}
	control.ArmStartHolds(t, ending, marker)
	seq = control.Seq(t)
	put(ending, elsewhere, "epoch-1")
	put(marker, machine, "epoch-1")
	awaitStartHeld(t, a, seq, marker, "at its cache change, heard after the move of "+ending)
	seq = control.Seq(t)
	registerMoveSession(t, a, ending)
	awaitStartHeld(t, a, seq, ending, "at its registration while its old relay ends")
	control.Release(t, recordHold.ID)
	if end := awaitLogRecords(t, a, relayEventEnd, map[string]any{"relay_id": reached.RelayID}, 1)[0]; end["cause"] != "not_ours" {
		t.Errorf("the old relay of %s ended %v, want not_ours", ending, end)
	}
	if starts := listenerRecords(a, relayEventStart, map[string]any{"session_id": ending}); len(starts) != 1 || starts[0]["relay_id"] != reached.RelayID {
		t.Errorf("%s's relay starts %v, want the one held start of relay %s", ending, starts, reached.RelayID)
	}
	requireOnlyRelays(t, a, ending, reached.RelayID)

	// Absent.
	control.ArmStartHolds(t, absent)
	seq = control.Seq(t)
	registerMoveSession(t, a, absent)
	awaitStartHeld(t, a, seq, absent, "at its first registration")

	// Finished.
	registerMoveSession(t, a, finished)
	first := awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": finished}, 1)[0]
	firstRelay, _ := first["relay_id"].(string)
	requireFrameOf(t, standIns[finished], publisher, finished, "through its first relay")
	put(finished, elsewhere, "epoch-1")
	awaitLogRecords(t, a, relayEventEnd, map[string]any{"relay_id": firstRelay}, 1)
	control.ArmStartHolds(t, finished)
	seq = control.Seq(t)
	registerMoveSession(t, a, finished)
	awaitStartHeld(t, a, seq, finished, "at its registration after its relay ended")
	requireOnlyRelays(t, a, finished, firstRelay)

	// The excluded row: a run replaced in a relay that exists.
	registerMoveSession(t, a, replaced)
	kept := awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": replaced}, 1)[0]
	keptRelay, _ := kept["relay_id"].(string)
	requireFrameOf(t, standIns[replaced], publisher, replaced, "before its arm")
	control.ArmStartHolds(t, replaced)
	seq = control.Seq(t)
	registerAsTheClientDoes(t, a.Port, consumerRegistration(replaced, "epoch-2"))
	if run := awaitLogRecords(t, a, relayEventRunReplaced, map[string]any{"session_id": replaced}, 1)[0]; run["relay_id"] != keptRelay || run["cause"] != string(runReplacedNewEpoch) {
		t.Errorf("%s's run replacement %v, want relay %s replaced for a new epoch", replaced, run, keptRelay)
	}
	requireFrameOf(t, standIns[replaced], publisher, replaced, "through the run that replaced its first")
	for _, event := range control.Events(t, seq) {
		if event.Kind == listenertest.EventStartHeld && event.SessionID == replaced {
			t.Errorf("the gate refused a run of %s's existing relay: %+v", replaced, event)
		}
	}
	requireOnlyRelays(t, a, replaced, keptRelay)

	// An unarmed session.
	registerMoveSession(t, a, unarmed)
	awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": unarmed}, 1)
	requireFrameOf(t, standIns[unarmed], publisher, unarmed, "while the gate holds other sessions")

	report := control.StartHolds(t)
	if report.Instance != instance {
		t.Errorf("the gate reports instance %q, want %q", report.Instance, instance)
	}
	requireEngaged(t, report, 1, false, absent, ending, finished, gained, marker)
	if hold, held := report.Hold(replaced); !held || hold.Engaged || hold.Attempts != 0 {
		t.Errorf("the gate reports %s as %+v (held %t), want held and never engaged: a run replacement makes no new relay", replaced, hold, held)
	}
	if hold, held := report.Hold(unarmed); held {
		t.Errorf("the gate reports the unarmed %s as %+v", unarmed, hold)
	}
	for _, sessionID := range []string{gained, marker, absent} {
		requireOnlyRelays(t, a, sessionID)
		requireOnlyHeldEvents(t, a, sessionID)
	}
}

// A real old holder and its replacement, both of the observation build on the test's own NATS
// account, with the relay log records on, as a rolling restart runs them: fresh session ids armed
// at relay-before-first-start on the old holder register through the replacement before it binds,
// and no message is stored for them. The old holder's cache, its read and its refresh of the bucket
// see each registration, and the read-only recipient-row-observed report gives each cached row,
// yet every attempt to start the session's relay is reported engaged and makes no relay: no relay
// log record of the session and no event of a run, a pull or a barrier of it. A reference session
// registered meanwhile is relayed and delivered by the old holder, and the report gives its actual
// row, the same row the bucket stores by hash, its known-session topics and the filter delivery
// builds from that row, with the recipient judgment of a subject its topic matches and of one it
// does not. The replacement holds no gate. The normal build answers 404 on the gate's routes and
// the report's.
func TestTheObservationStartHoldBlocksAnEmptyRelay(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, oldInstance, newInstance = "start-hold-empty", "start-hold-empty-old", "start-hold-empty-new"
	const reference, topic, unmatched = "ses_start_hold_empty_reference", "notifications.team.start-hold-empty", "notifications.team.start-hold-elsewhere"
	planted := []string{"ses_start_hold_empty_one", "ses_start_hold_empty_two"}
	publisher := connectPublisher(t, uri)
	old := startHoldListener(t, uri, machine, oldInstance, false)
	referenceIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), reference, listenertest.Done)
	plantedIn := map[string]*listenertest.StandIn{}
	for _, sessionID := range planted {
		plantedIn[sessionID] = listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
	}

	if ack := old.Control.ArmStartHolds(t, planted...); ack.Gate != listenertest.GateRelayBeforeFirstStart || ack.Instance != oldInstance || !slices.Equal(ack.SessionIDs, planted) || ack.Count != len(planted) {
		t.Fatalf("the old holder's arm answered %+v, want the gate, the instance %s and exactly %v", ack, oldInstance, planted)
	}
	replacement := startHoldListener(t, uri, machine, newInstance, true)
	replacement.Control.Release(t, initialBindHold(t, replacement).ID)
	replacement.WaitForOutput(t, `"msg":"subscribe failed, retrying"`)
	seq := old.Control.Seq(t)
	for _, sessionID := range planted {
		registerMoveSession(t, replacement, sessionID)
	}
	for _, sessionID := range planted {
		awaitStartHeld(t, old, seq, sessionID, "at the old holder, from its registration through the replacement")
	}

	// The old holder's cache, its read and its refresh see each registration.
	for _, sessionID := range planted {
		if status, body := callListener(t, old.Port, http.MethodGet, "/v1/registry/"+sessionID, ""); status != http.StatusOK {
			t.Fatalf("the old holder's GET /v1/registry/%s answered %d: %s", sessionID, status, body)
		}
		if status, body := callListener(t, old.Port, http.MethodGet, "/v1/registry/"+sessionID+"?view=registration", ""); status != http.StatusOK {
			t.Fatalf("the old holder's read of %s from the bucket's leader answered %d: %s", sessionID, status, body)
		}
		stored := storedRowHash(t, publisher, sessionID)
		row := testwait.Until(t, "the old holder's interest copy to hold the stored row of "+sessionID, func() (listenertest.RecipientRow, bool) {
			row := old.Control.RecipientRowObserved(t, sessionID, "")
			return row, row.RowSHA256 == stored
		})
		if row.Row == nil || row.Row.SessionID != sessionID || row.Row.MachineID != machine || !slices.Contains(row.Filter, contracts.LegacyAgentSubject(sessionID)) {
			t.Errorf("the old holder reports %s's row as %+v, want the stored row of machine %s and a filter on its agent subject", sessionID, row, machine)
		}
	}
	report := old.Control.StartHolds(t)
	if report.Instance != oldInstance || len(report.Holds) != len(planted) {
		t.Errorf("the old holder's gate reports %+v, want instance %s holding %v", report, oldInstance, planted)
	}
	requireEngaged(t, report, 1, false, planted...)

	// Other sessions go on: the reference session is relayed by the old holder.
	registerAsTheClientDoes(t, replacement.Port, consumerRegistration(reference, "epoch-1", topic))
	requireFrameOf(t, referenceIn, publisher, reference, "through the old holder while the gate holds the planted sessions")
	awaitLogRecords(t, old, relayEventStart, map[string]any{"session_id": reference}, 1)
	stored := storedRowHash(t, publisher, reference)
	row := testwait.Until(t, "the old holder's report of the reference session's stored row and known-session record", func() (listenertest.RecipientRow, bool) {
		row := old.Control.RecipientRowObserved(t, reference, topic)
		return row, row.RowSHA256 == stored && row.Known
	})
	if row.Row == nil || !slices.Contains(row.Row.Topics, topic) || !slices.Contains(row.KnownTopics, topic) ||
		!slices.Contains(row.Filter, topic) || !slices.Contains(row.Filter, contracts.LegacyAgentSubject(reference)) || len(row.LeftOut) != 0 {
		t.Errorf("the old holder reports the reference session as %+v, want its row, record and filter holding %s and its agent subject, nothing left out", row, topic)
	}
	if row.RowKeeps == nil || !*row.RowKeeps || row.KnownKeeps == nil || !*row.KnownKeeps || row.Counted == nil || !*row.Counted {
		t.Errorf("the old holder judges %s for the reference session as %+v, want kept by its row and record and counted", topic, row)
	}
	if other := old.Control.RecipientRowObserved(t, reference, unmatched); other.RowKeeps == nil || *other.RowKeeps || other.KnownKeeps == nil || *other.KnownKeeps || other.Counted == nil || *other.Counted {
		t.Errorf("the old holder judges %s for the reference session as %+v, want kept by neither and not counted", unmatched, other)
	}

	for _, sessionID := range planted {
		requireOnlyRelays(t, old, sessionID)
		requireOnlyRelays(t, replacement, sessionID)
		requireOnlyHeldEvents(t, old, sessionID)
		if frames := plantedIn[sessionID].Frames(); frames != 0 {
			t.Errorf("the planted %s received %d frames", sessionID, frames)
		}
	}
	if holds := replacement.Control.StartHolds(t).Holds; len(holds) != 0 {
		t.Errorf("the unarmed replacement's gate holds %+v", holds)
	}

	normal := startListenerProcess(t, listenertest.Binary(t, listenertest.Build{}), uri, "start-hold-empty-normal")
	normal.WaitForOutput(t, readyLine)
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, startGatePath}, {http.MethodGet, startGatePath}, {http.MethodPost, startGatePath + "/discard"},
		{http.MethodGet, "/test/recipient-row-observed?session_id=" + reference + "&subject=" + topic},
	} {
		if status, body := callListener(t, normal.port, route.method, route.path, `{"session_ids":["`+planted[0]+`"]}`); status != http.StatusNotFound {
			t.Errorf("%s %s on the normal build answered %d, want 404: %s", route.method, route.path, status, body)
		}
	}
}

// relay-before-first-start keeps holding a session until the relays stop, in an old holder of the
// observation build with the relay log records on, whose watcher sets the session's records aside
// (relay-before-move-heard) while the test writes them through its own registry: a read of the
// session (GET /v1/registry/<id>), which refreshes the cache from the bucket, and a read of a newer
// record from the bucket's leader (?view=registration) each make an attempt the gate refuses, and
// so do two registrations through the old holder and the gain of its rebind once its durable is
// deleted. A discard marks the session discarded and a later registration is still refused; a
// session armed after the discard is held, not discarded. The old holder's SIGTERM discards every
// held session and starts none: it writes no relay log record of either session and writes the
// gate's audit naming both as discarded and engaged. The unarmed replacement, which takes the
// binding at that stop, starts both relays by its gain and delivers the first session's message.
// Every answer of the old holder's gate, the arm, the engaged report and the discard, and its
// audit name the process id of the old holder's relay log records, read from its bind record; the
// replacement's gate names the process id of its own records, which is another.
func TestTheObservationStartHoldPersistsUntilRelayShutdown(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, oldInstance, newInstance = "start-hold-persists", "start-hold-persists-old", "start-hold-persists-new"
	const held, late = "ses_start_hold_persists", "ses_start_hold_persists_late"
	publisher := connectPublisher(t, uri)
	old := startHoldListener(t, uri, machine, oldInstance, false)
	put := sessionPutter(t, publisher)
	heldIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), held, listenertest.Done)
	listenertest.StartStandIn(t, testnats.Connect(t, uri), late, listenertest.Done)
	oldProcess, _ := awaitLogRecords(t, old, relayEventBind, nil, 1)[0]["process_id"].(string)
	if ack := old.Control.ArmStartHolds(t, held); oldProcess == "" || ack.ProcessID != oldProcess {
		t.Errorf("the old holder's arm answered process id %q, want %q, its bind record's", ack.ProcessID, oldProcess)
	}

	// Refresh and RefreshFromLeader, while the watcher sets the session's records aside.
	moveHold := old.Control.Arm(t, barrierRelayBeforeMoveHeard, listenertest.Selector{SessionID: held})
	seq := old.Control.Seq(t)
	put(held, machine, "epoch-1")
	old.Control.AwaitReached(t, seq, moveHold)
	if status, body := callListener(t, old.Port, http.MethodGet, "/v1/registry/"+held, ""); status != http.StatusOK {
		t.Fatalf("the old holder's GET /v1/registry/%s answered %d: %s", held, status, body)
	}
	awaitStartHeld(t, old, seq, held, "after the refresh of its entry from the bucket")
	seq = old.Control.Seq(t)
	put(held, machine, "epoch-2")
	if status, body := callListener(t, old.Port, http.MethodGet, "/v1/registry/"+held+"?view=registration", ""); status != http.StatusOK {
		t.Fatalf("the old holder's read of %s from the bucket's leader answered %d: %s", held, status, body)
	}
	awaitStartHeld(t, old, seq, held, "after the read of its newer entry from the bucket's leader")
	old.Control.Release(t, moveHold.ID)

	// Repeated registrations.
	for _, registration := range []string{"its new epoch", "its heartbeat"} {
		seq = old.Control.Seq(t)
		registerAsTheClientDoes(t, old.Port, consumerRegistration(held, "epoch-3"))
		awaitStartHeld(t, old, seq, held, "at "+registration)
	}

	// The rescan of the old holder's rebind, once its health check finds the durable gone.
	seq = old.Control.Seq(t)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machine), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the old holder's durable: %v", err)
	}
	rescan := old.Control.Await(t, seq, "the rebind's gain", func(event listenertest.Event) bool { return event.Kind == listenertest.EventGainStart })
	awaitStartHeld(t, old, rescan.Seq, held, "at the rebind's gain")
	engagedReport := old.Control.StartHolds(t)
	requireEngaged(t, engagedReport, 5, false, held)

	// The discard, then a session armed after it.
	discardReport := old.Control.DiscardStartHolds(t)
	requireEngaged(t, discardReport, 5, true, held)
	if engagedReport.ProcessID != oldProcess || discardReport.ProcessID != oldProcess {
		t.Errorf("the old holder's engaged report names process id %q and its discard %q, want %q, its bind record's", engagedReport.ProcessID, discardReport.ProcessID, oldProcess)
	}
	seq = old.Control.Seq(t)
	registerAsTheClientDoes(t, old.Port, consumerRegistration(held, "epoch-3"))
	awaitStartHeld(t, old, seq, held, "at a registration after the discard")
	old.Control.ArmStartHolds(t, late)
	seq = old.Control.Seq(t)
	registerMoveSession(t, old, late)
	awaitStartHeld(t, old, seq, late, "at its registration after the discard")
	report := old.Control.StartHolds(t)
	requireEngaged(t, report, 6, true, held)
	requireEngaged(t, report, 1, false, late)
	for _, sessionID := range []string{held, late} {
		requireOnlyHeldEvents(t, old, sessionID)
	}

	// The old holder's stop, with the unarmed replacement waiting for the binding.
	replacement := startHoldListener(t, uri, machine, newInstance, true)
	replacement.Control.Release(t, initialBindHold(t, replacement).ID)
	replacement.WaitForOutput(t, `"msg":"subscribe failed, retrying"`)
	old.Terminate(t)
	old.WaitExit(t, "SIGTERM with sessions the gate holds")
	for _, sessionID := range []string{held, late} {
		requireOnlyRelays(t, old, sessionID)
	}
	audits := linesIn(old.Output.String(), startGateAuditLine, nil)
	if len(audits) != 1 {
		t.Fatalf("the old holder wrote %d audits of the gate, want one:\n%s", len(audits), old.Output.String())
	}
	audit := audits[0]
	want := []any{held, late}
	if discarded, _ := audit["discarded"].([]any); audit["gate"] != listenertest.GateRelayBeforeFirstStart || audit["instance"] != oldInstance || !slices.Equal(discarded, want) {
		t.Errorf("the gate's audit %v, want the gate, instance %s and %v discarded", audit, oldInstance, want)
	}
	if engaged, _ := audit["engaged"].([]any); !slices.Equal(engaged, want) {
		t.Errorf("the gate's audit %v, want %v engaged", audit, want)
	}
	if audit["process_id"] != oldProcess {
		t.Errorf("the gate's audit %v, want process id %s, the old holder's bind record's", audit, oldProcess)
	}
	if !strings.Contains(old.Output.String(), "envoy-listener shutdown complete") {
		t.Errorf("the old holder stopped with no ordered shutdown:\n%s", old.Output.String())
	}

	replacement.WaitForOutput(t, readyLine)
	newProcess, _ := awaitLogRecords(t, replacement, relayEventBind, nil, 1)[0]["process_id"].(string)
	for _, sessionID := range []string{held, late} {
		if start := awaitLogRecords(t, replacement, relayEventStart, map[string]any{"session_id": sessionID}, 1)[0]; start["cause"] != string(relayStartBinding) || start["process_id"] != newProcess {
			t.Errorf("the replacement's start of %s %v, want one its gain made, of process %s", sessionID, start, newProcess)
		}
	}
	requireFrameOf(t, heldIn, publisher, held, "through the unarmed replacement")
	replacementReport := replacement.Control.StartHolds(t)
	if len(replacementReport.Holds) != 0 {
		t.Errorf("the unarmed replacement's gate holds %+v", replacementReport.Holds)
	}
	if newProcess == "" || newProcess == oldProcess || replacementReport.ProcessID != newProcess {
		t.Errorf("the replacement's gate names process id %q and its bind record %q, want its own, other than the old holder's %q", replacementReport.ProcessID, newProcess, oldProcess)
	}
}
