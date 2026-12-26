package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const socketRaceAppendsApplication = "dispatch-room-appends"

// A document socket's append: whether the socket's caller reads the room's document is read on
// the pool at the socket's admission (seenDocumentSocket), and again at each roomReadInterval on
// the server's clock (documentSocketStillReadsRoom), which this test never moves. Each append
// takes the room's lock (advisorystore.LockDocumentRoom in appendRoomTx) and, under it, reads again
// whether the caller's credential reads the project of the room's document, in the statement's own
// snapshot (checkSocketProjectAccess, through canReadRoom), so a project that turned private while
// the append waited for that lock refuses the append: the socket closes with 4412, and the
// document keeps its text.
func TestASocketAppendIsRefusedWhenItsCallerLosesTheRoomsProjectBetweenItsTwoReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: clocktest.New(time.Now())})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	room := rig.public.document
	peer := openRigRoom(t, server, room, http.Header{"X-Dispatch-User": {unlistedPerson}}, "the unlisted person")
	testwait.Receive(t, "the room's first state answer", peer.Answers)
	persistence := docs.NewPgVersioned(rig.database)
	before := socketRaceStored(t, persistence, room)

	statement, args := advisorystore.LockDocumentRoom(room, advisorystore.Exclusive, advisorystore.Transaction).SQL()
	hold := lockstep.HoldRow(t, rig.database, &lockstep.Hold{Name: "the room's lock"}, statement, args...)
	const typed = "Typed while the project turns private."
	(&syncedPeer{conn: peer, doc: peer.Doc}).appendParagraph(t, typed)
	socketRaceAppendQueuedBehind(t, rig.database, hold, room, peer)
	makePrivate(t, hold.Tx, brokerTestProject)

	stored := testwait.Until(t, "the socket to close or its append to land (the stored text)", func() (string, bool) {
		text := socketRaceStored(t, persistence, room)
		select {
		case <-peer.Ended:
			return text, true
		default:
			return text, strings.Contains(text, typed)
		}
	})
	if stored != before {
		t.Errorf("the append whose caller lost the room's project under the room's lock changed the stored text from %q to %q, want it unchanged", before, stored)
	}
	select {
	case <-peer.Ended:
		if code := peer.CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
			t.Errorf("the socket whose append was refused ended with %s, want close frame %d", peer.Ending(), contracts.DocumentAdmissionRevokedCloseCode)
		}
	default:
		t.Errorf("the socket is still open after its append landed, want it closed with %d by the append's refusal", contracts.DocumentAdmissionRevokedCloseCode)
	}
	if reads := rig.served.roomReadsStarted.Load(); reads != 0 {
		t.Errorf("the socket's interval read of its project started %d times, want none on a server clock that never moved", reads)
	}
}

func socketRaceStored(t *testing.T, persistence *docs.PgVersioned, room string) string {
	t.Helper()
	loaded, err := persistence.LoadDocument(context.Background(), room)
	if err != nil || loaded.Doc == nil {
		t.Fatalf("load the stored document of %s: %v (stamp %+v)", room, err, loaded.Stamp)
	}
	return renderDocument(t, loaded.Doc)
}

func socketRaceAppendQueuedBehind(t *testing.T, database *store.Store, hold *lockstep.Hold, room string, peer *docstest.Peer) {
	t.Helper()
	statement, _ := advisorystore.LockDocumentRoom(room, advisorystore.Exclusive, advisorystore.Session).SQL()
	testwait.Until(t, "the socket's append to queue behind "+hold.Name+" (the room-appends sessions queued behind it)", func() ([]uint32, bool) {
		select {
		case <-peer.Ended:
			t.Fatalf("the socket ended before its append queued behind %s: %s", hold.Name, peer.Ending())
		default:
		}
		queued, err := storetest.SessionsBehind(context.Background(), database, hold.Tx, socketRaceAppendsApplication, statement)
		if err != nil {
			t.Fatal(err)
		}
		return queued, len(queued) > 0
	})
}
