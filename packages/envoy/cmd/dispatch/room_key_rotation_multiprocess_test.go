//go:build multiprocess && testhooks

package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

const rotationRoomSpec = "Intro.\n\nThe pear is ripe.\n\nThe plum is ripe.\n\nOutro."

type rotationRoom struct {
	pair              *dispatchPair
	owner             *dispatchProcess
	artifactID        string
	bob, bobsOtherTab *docstest.Peer
}

// The processes run without the Postgres room channels and without the reread, because either would
// bring over an edit whose bus message did not open.
func TestRoomsConvergeWhileTheSigningKeysRotate(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	start := func(setting string) *dispatchProcess {
		t.Helper()
		process := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
			NATSURL: pair.nats, SkipProvision: true, SigningKey: setting, SettleDelay: time.Hour,
			Env: map[string]string{
				"DISPATCH_TEST_ROOM_REREAD":          "off",
				"DISPATCH_TEST_ROOM_DROP_LEGACY":     strings.Join(legacyRoomStateChannels, ","),
				"DISPATCH_TEST_ROOM_QUERY_DEADLINE":  clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
				"DISPATCH_TEST_STORE_DELIVERY_LIMIT": testwait.UntilGiveUp(t).String(),
			},
		})
		process.waitHealthy(t)
		awaitOnTheRoomBus(t, pair, process, setting)
		return process
	}
	pair.a, pair.b = start(stagedGenerations01), start(stagedGenerations01)
	project := uniqueProjectKey(t, "ROTA")
	pair.a.createProject(t, project, "Rooms through a key rotation")

	kept := openRotationRoom(t, pair, project, pair.b)
	kept.requireShared(t, pair.a, "pear", "before the restart")
	openRotationRoom(t, pair, project, pair.a).requireShared(t, pair.b, "pear", "before the restart")

	stop(t, pair.a)
	pair.a = start(stagedGenerations10)

	kept.requireShared(t, pair.a, "plum", "after the restart")
	openRotationRoom(t, pair, project, pair.a).requireShared(t, pair.b, "pear", "after the restart")
}

func awaitOnTheRoomBus(t *testing.T, pair *dispatchPair, process *dispatchProcess, setting string) {
	t.Helper()
	keys, err := auth.ParseSigningKeys(setting)
	if err != nil {
		t.Fatalf("parse the signing keys the process was given: %v", err)
	}
	rooms, err := envoybus.ConnectRooms(t.Name()+"/asker", []string{pair.nats}, func(string) (string, bool) { return "", false }, natscred.Credential{}, keys.Derive(roomKeysInfo))
	if err != nil {
		t.Fatalf("connect to the room bus: %v", err)
	}
	defer rooms.Close()
	asker := roombus.New(roombus.Over(rooms), "asker", roombus.Options{})
	id := roleProcessID(t, process)
	testwait.Eventually(t, "the process to answer on the room bus", func() bool { return asker.Probe(t.Context(), id) == nil })
}

func openRotationRoom(t *testing.T, pair *dispatchPair, project string, owner *dispatchProcess) rotationRoom {
	t.Helper()
	_, artifactID := owner.createIssueIn(t, project, "A room that "+pair.name(owner)+" owns", rotationRoomSpec)
	text := owner.documentText(t, artifactID)
	room := rotationRoom{
		pair: pair, owner: owner, artifactID: artifactID,
		bob:          owner.openEditorAs(t, "bob", artifactID, text),
		bobsOtherTab: owner.openEditorAs(t, "bob", artifactID, text),
	}
	for _, seed := range []string{" First seed.", " Second seed."} {
		room.typed(t, "bob", room.bob, room.bobsOtherTab, seed)
	}
	roomProofForceCompaction(t, owner, artifactID)
	return room
}

func (r rotationRoom) typed(t *testing.T, login string, typist, receiver *docstest.Peer, text string) {
	t.Helper()
	if err := typeAtEnd(typist, text); err != nil {
		t.Fatalf("%s's edit %q: %v", login, text, err)
	}
	awaitReceived(t, receiver, text)
}

func (r rotationRoom) requireShared(t *testing.T, other *dispatchProcess, fruit, when string) {
	t.Helper()
	alice := other.openEditorAs(t, "alice", r.artifactID, markdown(r.bob))
	r.typed(t, "alice", alice, r.bob, " Alice typed "+when+".")
	r.typed(t, "bob", r.bob, alice, " Bob typed "+when+".")

	if owner, _ := roomProofOwner(t, r.pair, r.artifactID); owner != roleProcessID(t, r.owner) {
		t.Fatalf("%s, process %q owns the document, want %s, which %s then has to ask", when, owner, r.pair.name(r.owner), r.pair.name(other))
	}
	r.owner.holdPersistenceUntilFlush(t, r.artifactID)
	deleteParagraph(t, r.bob, fruit)
	barrier := map[string]any{"barrier": "bob's delete of the " + fruit}
	if err := r.bob.SetAwareness(bobAwarenessClient, barrier); err != nil {
		t.Fatalf("announce bob's barrier after his delete %s: %v", when, err)
	}
	if err := r.bobsOtherTab.AwaitAwareness(t, holdsState(bobAwarenessClient, barrier)); err != nil {
		t.Fatalf("bob's barrier after his delete %s did not reach his other tab: %v", when, err)
	}
	answer := other.send(t, http.MethodPost, editPath(r.artifactID), editBody(t, fruit, "ripe "+fruit, "", true), asAgent())
	r.owner.releasePersistenceHold(t, r.artifactID)
	if answer.status != http.StatusConflict || answer.code() != "EDIT_LOST_TO_CONCURRENT_CHANGE" {
		t.Fatalf("%s, the agent's edit through %s of a paragraph that bob deleted on %s, whose delete was not yet stored, answered %v; want 409 EDIT_LOST_TO_CONCURRENT_CHANGE, which only the owner's answer can cause",
			when, r.pair.name(other), r.pair.name(r.owner), answer)
	}
	if err := alice.AwaitText(t, markdown, markdown(r.bob)); err != nil {
		t.Fatalf("%s, alice's browser on %s did not converge with bob's on %s: %v", when, r.pair.name(other), r.pair.name(r.owner), err)
	}
}
