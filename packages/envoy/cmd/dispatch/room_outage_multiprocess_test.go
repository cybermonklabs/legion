//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	outageEditsEach = 20
	outageCursors   = 3
	outageWithin    = 15 * time.Second
	outageText      = "Before the outage."
)

type outageBrowser struct {
	name   string
	client uint64
	writer *statusPeer
	reader *docstest.Peer
}

type outageEdit struct {
	kept        *keptEdit
	from, to    *outageBrowser
	sent, shown time.Time
}

func (e *outageEdit) look() (text string) {
	text = markdown(e.to.reader)
	if e.shown.IsZero() && strings.Contains(text, e.kept.marker) {
		e.shown = time.Now()
	}
	return text
}

func openOutageBrowser(t *testing.T, process *dispatchProcess, name string, client uint64, artifactID string) *outageBrowser {
	t.Helper()
	return &outageBrowser{
		name:   name,
		client: client,
		writer: openStatusPeer(t, process, dispatchTestLogin, artifactID),
		reader: process.openEditorAs(t, name, artifactID, outageText+"\n"),
	}
}

func TestRoomsKeepWorkingWhileTheBusIsDown(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	clockFile := filepath.Join(t.TempDir(), "document-clock-offset")
	writeOutageClockOffset(t, clockFile, 0)
	pair := startPair(t, map[string]string{testDocumentClockOffsetFile: clockFile})
	project := uniqueProjectKey(t, "OUT")
	pair.a.createProject(t, project, "Bus outage")
	_, artifactID := pair.a.createIssueIn(t, project, "Rooms while the bus is down", outageText)
	waitForSettlementOwed(t, pair.database, artifactID, false)
	listener := observePostgresAwareness(t, pair)
	postgresBefore := func(marker string) []string {
		t.Helper()
		return postgresAwarenessBefore(t, pair, listener, marker)
	}
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		awaitOnTheRoomBus(t, pair, process, multiprocessSigningKey)
	}
	alice := openOutageBrowser(t, pair.a, "alice", aliceAwarenessClient, artifactID)
	bob := openOutageBrowser(t, pair.b, "bob", bobAwarenessClient, artifactID)
	pair.natsServer.Stop(t)

	for at := range outageCursors {
		requireCursorCrosses(t, alice, bob, at+1)
		awaitOutagePostgresAwareness(t, listener, artifactID, roleProcessID(t, pair.a), alice.client, cursorState(alice.name, at+1))
		requireCursorCrosses(t, bob, alice, at+1)
		awaitOutagePostgresAwareness(t, listener, artifactID, roleProcessID(t, pair.b), bob.client, cursorState(bob.name, at+1))
	}
	meter := testwait.StartStallMeter(t)
	ledger := newMarkerLedger()
	ledger.countBrowser(alice.writer)
	ledger.countBrowser(bob.writer)
	edits := make([]outageEdit, 0, 2*outageEditsEach)
	for range outageEditsEach {
		round := []outageEdit{sendOutageEdit(t, ledger, alice, bob), sendOutageEdit(t, ledger, bob, alice)}
		for _, edit := range round {
			if state := edit.from.writer.answer(t, edit.kept); state != editAcknowledged {
				t.Fatalf("%s's edit %s is %s while the bus is down, want acknowledged", edit.from.name, edit.kept.marker, state)
			}
		}
		edits = append(edits, round...)
		for n := range edits {
			edits[n].look()
		}
	}
	longest := time.Duration(0)
	for _, edit := range edits {
		longest = max(longest, requireShown(t, meter, edit))
	}
	t.Logf("each of the %d edits was seen on the other process within %s of its send", len(edits), longest.Round(time.Millisecond))
	requireCursorCrosses(t, alice, bob, outageCursors+1)
	requireCursorCrosses(t, bob, alice, outageCursors+1)

	counts := ledger.count(t, storedText(t, pair, artifactID))
	t.Log(counts.line(t))
	if counts.browser != len(edits) || counts.missing != 0 || counts.twice != 0 || counts.unacknowledged != 0 {
		t.Errorf("of the %d edits sent while the bus was down, want each acknowledged and stored once: %s", len(edits), counts.line(t))
	}
	for _, browser := range []*outageBrowser{alice, bob} {
		shown := countMarkers(markdown(browser.reader))
		for _, edit := range edits {
			if shown[edit.kept.marker] != 1 {
				t.Errorf("%s's browser shows %s's edit %s %d times, want once", browser.name, edit.from.name, edit.kept.marker, shown[edit.kept.marker])
			}
		}
	}

	alice.reader.Close()
	if err := bob.reader.WaitForAwareness(outageWithin, func(states map[uint64]json.RawMessage) bool {
		_, present := states[alice.client]
		return !present
	}); err != nil {
		t.Fatalf("alice leaving process A while the bus is down did not remove her from bob's browser on process B: %v", err)
	}

	alice.reader = pair.a.openEditorAs(t, alice.name, artifactID, storedText(t, pair, artifactID))
	alice.client = 3003
	requireCursorCrosses(t, alice, bob, outageCursors+2)
	requireCursorCrosses(t, bob, alice, outageCursors+2)
	pair.natsServer.Start(t)
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		awaitOnTheRoomBus(t, pair, process, multiprocessSigningKey)
	}
	recovered := time.Now()
	var offset time.Duration
	advanceRecoveryTo := func(age time.Duration) {
		t.Helper()
		offset = max(offset, time.Until(recovered.Add(age)))
		writeOutageClockOffset(t, clockFile, offset)
	}
	requireCursorCrosses(t, alice, bob, outageCursors+3)
	requireCursorCrosses(t, bob, alice, outageCursors+3)
	awaitPostgresAwarenessFence(t, pair, artifactID, alice, bob)
	advanceRecoveryTo(15 * time.Second)
	requireCursorCrosses(t, alice, bob, outageCursors+4)
	requireCursorCrosses(t, bob, alice, outageCursors+4)
	testwait.Span(t, 3*time.Second, "allow awareness already sent before the recovery bound to finish reaching Postgres")
	advanceRecoveryTo(30 * time.Second)
	postgresBefore(`{"outage_test_barrier":"recovery-bound"}`)
	requireCursorCrosses(t, alice, bob, outageCursors+5)
	requireCursorCrosses(t, bob, alice, outageCursors+5)
	alice.reader.Close()
	if err := bob.reader.WaitForAwareness(outageWithin, func(states map[uint64]json.RawMessage) bool {
		_, present := states[alice.client]
		return !present
	}); err != nil {
		t.Fatalf("alice leaving after NATS recovered did not remove her from bob's browser: %v", err)
	}
	testwait.Span(t, time.Second, "Postgres awareness sent after recovery must reach the observer before its final barrier")
	if sent := postgresBefore(`{"outage_test_barrier":"observation-ended"}`); len(sent) != 0 {
		t.Fatalf("Postgres awareness continued after recovery: %q, want no notifications", sent)
	}
	t.Logf("Postgres awareness stopped within 30 seconds of NATS recovery while cursors and presence still crossed both processes")
}

func awaitPostgresAwarenessFence(t *testing.T, pair *dispatchPair, artifactID string, alice, bob *outageBrowser) {
	t.Helper()
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		testwait.Eventually(t, "process "+pair.name(process)+" to finish the awareness sends it started before reconnecting", func() bool {
			return process.roomCounters(t, artifactID).AwarenessRelayIdle
		})
	}
	for i, side := range []struct {
		sender   *dispatchProcess
		receiver *outageBrowser
	}{{pair.a, bob}, {pair.b, alice}} {
		client := uint64(9001 + i)
		state := cursorState("Postgres awareness fence", i+1)
		message := map[string]any{"s": roleProcessID(t, side.sender), "r": artifactID, "n": 1}
		payload := sealPostgresAwareness(t, message, roomProofAwarenessUpdate(t, client, 1, state))
		if _, err := pair.database.Pool.Exec(testwait.Context(t), `select pg_notify($1, $2)`, postgresAwarenessChannel, payload); err != nil {
			t.Fatalf("send the Postgres awareness fence for %s: %v", side.receiver.name, err)
		}
		if err := side.receiver.reader.WaitForAwareness(outageWithin, holdsState(client, state)); err != nil {
			t.Fatalf("%s did not see the Postgres awareness fence: %v", side.receiver.name, err)
		}
	}
	t.Log("both processes passed the Postgres awareness fence before the first clock advance")
}

func writeOutageClockOffset(t *testing.T, path string, offset time.Duration) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(offset.String()), 0600); err != nil {
		t.Fatalf("write the document clock offset: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("publish the document clock offset: %v", err)
	}
}

func TestAnIdleBrowserReceivesAnEditWhileTheBusIsDown(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	pair.startSettling(t, nil, time.Hour, time.Hour)
	project := uniqueProjectKey(t, "IDLE")
	pair.a.createProject(t, project, "An idle browser during a bus outage")
	_, artifactID := pair.a.createIssueIn(t, project, "Only Alice types", outageText)
	alice := currentRoomProofBrowser(t, pair.a, artifactID, "alice")
	bob := currentRoomProofBrowser(t, pair.b, artifactID, "bob")
	requireProcessRoomsEqual(t, artifactID, pair.a, pair.b)
	sentUpdates := func() int {
		bob.mu.Lock()
		defer bob.mu.Unlock()
		count := 0
		for _, frame := range bob.trace {
			if frame.sent && frame.frame.kind == roomMessageSync && frame.frame.syncKind == ygsync.MsgUpdate {
				count++
			}
		}
		return count
	}
	bobUpdates := sentUpdates()
	before := processRoomCounters(t, pair.b, artifactID)
	pair.natsServer.Stop(t)
	const marker = "outage-only-alice-types"
	sent := time.Now()
	alice.append(t, marker)
	bob.contains(t, marker)
	took := time.Since(sent)
	if took > outageWithin {
		t.Fatalf("Alice's edit reached idle Bob after %s with NATS down and settlements delayed, want within %s", took, outageWithin)
	}
	after := testwait.Until(t, "Bob's completed reread to record its swept head", func() (docs.RoomCounters, bool) {
		counters := processRoomCounters(t, pair.b, artifactID)
		return counters, counters.SweptHead > before.SweptHead
	})
	if after.NotifiedHead != before.NotifiedHead {
		t.Fatalf("a notification reached idle Bob: notified head %d->%d", before.NotifiedHead, after.NotifiedHead)
	}
	if got := sentUpdates(); got != bobUpdates {
		t.Fatalf("Bob sent %d updates during the outage, want none", got-bobUpdates)
	}
	for name, browser := range map[string]*roomProofBrowser{"alice": alice, "bob": bob} {
		roomProofCountMarkers(t, []string{marker}, renderDocument(browser.doc), "in "+name+"'s browser during the outage")
	}
	roomProofCountMarkers(t, []string{marker}, storedText(t, pair, artifactID), "stored while Bob sent no edit")
	requireProcessRoomsEqual(t, artifactID, pair.a, pair.b)
	t.Logf("idle receiver during outage: acknowledged=1 missing=0 duplicate=0 elapsed=%s swept-head=%d->%d settlement-delay=%s", took, before.SweptHead, after.SweptHead, time.Hour)
}

func observePostgresAwareness(t *testing.T, pair *dispatchPair) *pgx.Conn {
	t.Helper()
	listener, err := pair.database.Pool.Listener(testwait.Context(t))
	if err != nil {
		t.Fatalf("connect the Postgres awareness observer: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := listener.Exec(testwait.Context(t), "listen dispatch_doc_awareness"); err != nil {
		t.Fatalf("listen for Postgres awareness: %v", err)
	}
	return listener
}

func postgresAwarenessBefore(t *testing.T, pair *dispatchPair, listener *pgx.Conn, marker string) (payloads []string) {
	t.Helper()
	if _, err := pair.database.Pool.Exec(testwait.Context(t), `select pg_notify('dispatch_doc_awareness', $1)`, marker); err != nil {
		t.Fatalf("send the Postgres awareness observer's barrier: %v", err)
	}
	for {
		notification, err := listener.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("read Postgres awareness before %q: %v", marker, err)
		}
		if notification.Payload == marker {
			return payloads
		}
		payloads = append(payloads, notification.Payload)
	}
}

func awaitOutagePostgresAwareness(t *testing.T, listener *pgx.Conn, artifactID, sender string, client uint64, state any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), outageWithin)
	defer cancel()
	for {
		notification, err := listener.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("observe client %d's cursor and presence on Postgres during the all-process NATS outage: %v", client, err)
		}
		var message struct {
			Sender string `json:"s"`
			Room   string `json:"r"`
			Outage bool   `json:"o"`
		}
		update := openPostgresAwareness(t, notification.Payload, &message)
		if message.Room != artifactID || message.Sender != sender {
			continue
		}
		for _, held := range roomProofAwarenessStates(update) {
			if held.client != client || !holdsState(client, state)(map[uint64]json.RawMessage{client: held.state}) {
				continue
			}
			if !message.Outage {
				t.Fatalf("process %s sent client %d's awareness without an outage mark while NATS was stopped", sender, client)
			}
			return
		}
	}
}

func requireCursorCrosses(t *testing.T, from, to *outageBrowser, at int) {
	t.Helper()
	state := cursorState(from.name, at)
	if err := from.reader.SetAwareness(from.client, state); err != nil {
		t.Fatalf("move %s's cursor to %d: %v", from.name, at, err)
	}
	if err := to.reader.WaitForAwareness(outageWithin, holdsState(from.client, state)); err != nil {
		t.Fatalf("%s's cursor at %d did not reach %s's browser on the other process: %v", from.name, at, to.name, err)
	}
}

func sendOutageEdit(t *testing.T, ledger *markerLedger, from, to *outageBrowser) outageEdit {
	t.Helper()
	sent := time.Now()
	return outageEdit{kept: from.writer.send(t, ledger.marker(browserWriter)), from: from, to: to, sent: sent}
}

func requireShown(t *testing.T, meter *testwait.StallMeter, edit outageEdit) time.Duration {
	t.Helper()
	what := fmt.Sprintf("%s's edit %s reaching %s's browser on the other process while the bus is down", edit.from.name, edit.kept.marker, edit.to.name)
	testwait.Until(t, what, func() (string, bool) {
		text := edit.look()
		return text, !edit.shown.IsZero() || time.Since(edit.sent) > 2*outageWithin
	})
	if edit.shown.IsZero() {
		t.Fatalf("%s: not there %s after it was sent, want within %s of its commit", what, time.Since(edit.sent).Round(time.Millisecond), outageWithin)
	}
	return testwait.EndedOnTime(t, meter, what, edit.sent, edit.shown, outageWithin, 0)
}
