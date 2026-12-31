//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

type roomTap struct {
	conn   *natsgo.Conn
	mu     sync.Mutex
	wire   []*natsgo.Msg
	opened []envoybus.RoomMessage
}

type capturedRoomMessage struct {
	*natsgo.Msg
	plain []byte
}

// The processes run without the Postgres room channels and without the reread, and B drops the head
// signals while the relay is under test, because each would bring over an edit whose relay the
// replays had spoiled.
func TestOnlyDispatchReadsAndWritesARoom(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	tap := tapRooms(t, pair)
	pair.startSettling(t, map[string]string{
		"DISPATCH_TEST_ROOM_REREAD":          "off",
		"DISPATCH_TEST_ROOM_DROP_LEGACY":     strings.Join(legacyRoomStateChannels, ","),
		"DISPATCH_TEST_ROOM_QUERY_DEADLINE":  clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
		"DISPATCH_TEST_STORE_DELIVERY_LIMIT": testwait.UntilGiveUp(t).String(),
	}, time.Hour, time.Hour)
	project := uniqueProjectKey(t, "SEAL")
	pair.a.createProject(t, project, "Room messages on the wire")

	t.Run("a relayed edit is unreadable on the wire and changes nothing when it is sent again", func(t *testing.T) {
		requireReplayedRelayChangesNothing(t, pair, tap, project)
	})
	t.Run("an answer that is sent again is taken by no question", func(t *testing.T) {
		requireReplayedAnswerIsNotTaken(t, pair, tap, project)
	})
}

func requireReplayedRelayChangesNothing(t *testing.T, pair *dispatchPair, tap *roomTap, project string) {
	t.Helper()
	const captured, later = " Captured on the wire.", " Typed after the replays."
	room := openRotationRoom(t, pair, project, pair.a)
	alice := pair.b.openEditorAs(t, "alice", room.artifactID, markdown(room.bob))
	quiet := processRoomFaults{DropLegacy: legacyRoomStateChannels, RereadOff: true}
	relayAlone := quiet
	relayAlone.DropReceived = []string{string(roombus.KindSignal)}
	setProcessRoomFaults(t, pair.b, relayAlone)
	t.Cleanup(func() { setProcessRoomFaults(t, pair.b, quiet) })

	subject := roomSubject(t, room.artifactID, roombus.KindRelay)
	relayOf := func(text string) capturedRoomMessage {
		t.Helper()
		room.typed(t, "bob", room.bob, alice, text)
		return tap.await(t, "the relay of bob's edit"+text, subject, func(message capturedRoomMessage) bool {
			return carriesText(message.plain, text)
		})
	}
	first := relayOf(captured)
	if carriesText(first.Data, captured) {
		t.Errorf("the relay on the wire carries the text of bob's edit %q", captured)
	}
	tap.sendTwice(t, first.Data, subject)
	next := relayOf(later)

	accepted := 0
	for _, message := range tap.captured(subject) {
		if bytes.Equal(message.plain, first.plain) {
			accepted++
		}
	}
	if accepted != 3 {
		t.Fatalf("the deployment's key opened bob's captured relay %d times, want 3: once as A sent it and once for each replay", accepted)
	}
	replayed, after := decodeRoomMessage[roombus.Relay](t, first.plain), decodeRoomMessage[roombus.Relay](t, next.plain)
	if after.Generation != replayed.Generation || after.First != replayed.Head+1 {
		t.Errorf("bob's edit after the replays is stored from version %d of generation %d, want version %d of generation %d: a replay was stored",
			after.First, after.Generation, replayed.Head+1, replayed.Generation)
	}
	if read := pair.b.roomCounters(t, room.artifactID).NotifiedHead; read >= int64(after.Head) {
		t.Errorf("B read the store through version %d to take in bob's edit after the replays, want it taken from its relay: a replay moved the room's cursor", read)
	}
	for login, editor := range map[string]*docstest.Peer{"alice": alice, "bob": room.bob} {
		text := markdown(editor)
		for _, typed := range []string{captured, later} {
			if count := strings.Count(text, typed); count != 1 {
				t.Errorf("%s's browser shows %q %d times after the replays, want once: %q", login, typed, count, text)
			}
		}
	}
	requireProcessRoomsEqual(t, room.artifactID, pair.a, pair.b)
}

func requireReplayedAnswerIsNotTaken(t *testing.T, pair *dispatchPair, tap *roomTap, project string) {
	t.Helper()
	room := openRotationRoom(t, pair, project, pair.a)
	alice := pair.b.openEditorAs(t, "alice", room.artifactID, markdown(room.bob))
	ownerID := roleProcessID(t, pair.a)
	if owner, _ := roomProofOwner(t, pair, room.artifactID); owner != ownerID {
		t.Fatalf("process %q owns the document, want A (%s), which B then has to ask", owner, ownerID)
	}
	subject := roomSubject(t, ownerID, roombus.KindOwner)
	question := func(answered bool) func(capturedRoomMessage) bool {
		return func(message capturedRoomMessage) bool {
			query := decodeRoomMessage[roombus.Query](t, message.plain)
			return query.Room == room.artifactID && query.Kind == roombus.QueryShare && (len(tap.sent(message.Reply)) > 0) == answered
		}
	}

	const added = "Outro, once more."
	if answer := pair.b.send(t, http.MethodPost, editPath(room.artifactID), editBody(t, "Outro.", added, "", true), asAgent()); answer.status != http.StatusOK {
		t.Fatalf("the agent's edit through B, with every edit on A stored, answered %v; want 200", answer)
	}
	ended := tap.await(t, "B's question about the agent's first edit, and A's answer to it", subject, question(true))
	nothingUnstored := tap.sent(ended.Reply)[0]
	awaitReceived(t, room.bob, added)
	awaitReceived(t, alice, added)

	pair.a.holdPersistenceUntilFlush(t, room.artifactID)
	deleteParagraph(t, room.bob, "pear")
	barrier := map[string]any{"barrier": "bob's delete of the pear"}
	if err := room.bob.SetAwareness(bobAwarenessClient, barrier); err != nil {
		t.Fatalf("announce bob's barrier after his delete: %v", err)
	}
	if err := room.bobsOtherTab.AwaitAwareness(t, holdsState(bobAwarenessClient, barrier)); err != nil {
		t.Fatalf("bob's barrier after his delete did not reach his other tab: %v", err)
	}

	withheld := pair.proxy(pair.a).Withhold("", "")
	defer withheld.Release()
	write := pair.b.requestInBackground(http.MethodPost, editPath(room.artifactID), editBody(t, "pear", "ripe pear", "", true), asAgent())
	open := tap.await(t, "B's question about the agent's second edit, which A has not answered", subject, question(false))
	tap.sendTwice(t, nothingUnstored.Data, ended.Reply, open.Reply)
	withheld.Release()
	answer := write.await(t, "the agent's edit through B of the paragraph that bob deleted on A", pair.b)
	pair.a.releasePersistenceHold(t, room.artifactID)
	if answer.status != http.StatusConflict || answer.code() != "EDIT_LOST_TO_CONCURRENT_CHANGE" {
		t.Fatalf("the agent's edit through B of a paragraph that bob deleted on A, whose delete was not yet stored, answered %v; want 409 EDIT_LOST_TO_CONCURRENT_CHANGE, which A's own answer causes and its earlier one, sent again first, does not",
			answer)
	}
	if err := alice.AwaitText(t, markdown, markdown(room.bob)); err != nil {
		t.Fatalf("alice's browser on B did not converge with bob's on A after the replayed answers: %v", err)
	}
	requireProcessRoomsEqual(t, room.artifactID, pair.a, pair.b)
}

func tapRooms(t *testing.T, pair *dispatchPair) *roomTap {
	t.Helper()
	tap := &roomTap{conn: testnats.Connect(t, pair.nats)}
	t.Cleanup(tap.conn.Close)
	if _, err := tap.conn.Subscribe(envoybus.RoomSubjectPrefix+">", func(message *natsgo.Msg) {
		tap.mu.Lock()
		defer tap.mu.Unlock()
		tap.wire = append(tap.wire, message)
	}); err != nil {
		t.Fatalf("tap the room messages on the wire: %v", err)
	}
	tap.flush(t)

	rooms, err := envoybus.ConnectRooms(t.Name()+"/tap", []string{pair.nats}, func(string) (string, bool) { return "", false }, natscred.Credential{}, auth.SingleSigningKey(multiprocessSigningKey).Derive(roomKeysInfo))
	if err != nil {
		t.Fatalf("connect the room tap: %v", err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	testwait.Eventually(t, "the room tap to connect", rooms.Connected)
	every, err := envoybus.RoomPattern("*", "*")
	if err != nil {
		t.Fatalf("name every room subject: %v", err)
	}
	if _, err := rooms.Subscribe(every, envoybus.QueueBound{Messages: 4096, Bytes: 16 << 20}, func(message envoybus.RoomMessage) {
		tap.mu.Lock()
		defer tap.mu.Unlock()
		tap.opened = append(tap.opened, message)
	}, func(message envoybus.RoomMessage) {
		t.Errorf("the room tap dropped a message on %s", message.Subject)
	}); err != nil {
		t.Fatalf("subscribe the room tap: %v", err)
	}
	ready := roomSubject(t, "tap", "ready")
	if err := rooms.Publish(ready, []byte(`{}`)); err != nil {
		t.Fatalf("publish the room tap's own message: %v", err)
	}
	testwait.Eventually(t, "the room tap to hear its own message", func() bool { return len(tap.captured(ready)) > 0 })
	return tap
}

func (tap *roomTap) flush(t *testing.T) {
	t.Helper()
	if err := tap.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the room tap's connection: %v", err)
	}
}

func (tap *roomTap) sent(subject string) []*natsgo.Msg {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	var sent []*natsgo.Msg
	for _, message := range tap.wire {
		if message.Subject == subject {
			sent = append(sent, message)
		}
	}
	return sent
}

func (tap *roomTap) captured(subject string) []capturedRoomMessage {
	sent := tap.sent(subject)
	tap.mu.Lock()
	defer tap.mu.Unlock()
	var captured []capturedRoomMessage
	for _, message := range tap.opened {
		if message.Subject == subject && len(captured) < len(sent) {
			captured = append(captured, capturedRoomMessage{Msg: sent[len(captured)], plain: message.Data})
		}
	}
	return captured
}

func (tap *roomTap) await(t *testing.T, what, subject string, match func(capturedRoomMessage) bool) capturedRoomMessage {
	t.Helper()
	return testwait.Until(t, what, func() (capturedRoomMessage, bool) {
		for _, message := range tap.captured(subject) {
			if match(message) {
				return message, true
			}
		}
		return capturedRoomMessage{}, false
	})
}

func (tap *roomTap) sendTwice(t *testing.T, wire []byte, subjects ...string) {
	t.Helper()
	for _, subject := range subjects {
		for range 2 {
			if err := tap.conn.Publish(subject, wire); err != nil {
				t.Fatalf("send the captured message again on %s: %v", subject, err)
			}
		}
	}
	tap.flush(t)
}

func roomSubject(t *testing.T, document string, kind roombus.Kind) string {
	t.Helper()
	subject, err := envoybus.RoomSubject(document, string(kind))
	if err != nil {
		t.Fatalf("name the %s subject of %s: %v", kind, document, err)
	}
	return subject
}

func decodeRoomMessage[T any](t *testing.T, plain []byte) T {
	t.Helper()
	var message T
	if err := json.Unmarshal(plain, &message); err != nil {
		t.Fatalf("decode a room message: %v: %s", err, plain)
	}
	return message
}

func carriesText(body []byte, text string) bool {
	if bytes.Contains(body, []byte(text)) {
		return true
	}
	for shift, firstWhole := range []int{0, 2, 3} {
		shifted := append(make([]byte, shift), text...)
		encoded := base64.StdEncoding.EncodeToString(shifted)
		if bytes.Contains(body, []byte(encoded[firstWhole:len(shifted)/3*4])) {
			return true
		}
	}
	return false
}
