package docs

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func roomLogHoldsBase(service *Service, artifactID string) (bool, error) {
	method, err := headMethod(service, "RoomLogHoldsBaseForTest")
	if err != nil {
		return false, err
	}
	if want := reflect.TypeOf(func(string) (bool, error) { return false, nil }); method.Type() != want {
		return false, fmt.Errorf("RoomLogHoldsBaseForTest is %s, want %s", method.Type(), want)
	}
	out := method.Call([]reflect.Value{reflect.ValueOf(artifactID)})
	if failed, _ := out[1].Interface().(error); failed != nil {
		return false, failed
	}
	return out[0].Bool(), nil
}

func overTheItemCap() []byte {
	update := encoding.NewEncoder()
	update.WriteVarUint(1)
	update.WriteVarUint(maxUpdateItems + 1)
	return update.Bytes()
}

func watchRefusedPeerUpdates(service *Service, artifactID string) *atomic.Int64 {
	refused := &atomic.Int64{}
	hook := service.srv.OnPeerUpdate
	service.srv.OnPeerUpdate = func(info ygws.PeerUpdateInfo, apply func() error) error {
		err := hook(info, apply)
		if err != nil && info.Room == artifactID {
			refused.Add(1)
		}
		return err
	}
	return refused
}

func connectReadOnlyPeer(t *testing.T, serverURL, artifactID, login, text string) *docstest.Peer {
	t.Helper()
	url := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID
	peer := docstest.Dial(t, url, http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
	return requireScopeAndText(t, peer, login, "readonly", text)
}

type logBaseIdle int

const (
	idleAfterReadOnlyPeer logBaseIdle = iota
	idleAfterWarm
	idleAfterRefusedUpdate
)

func (idle logBaseIdle) String() string {
	switch idle {
	case idleAfterReadOnlyPeer:
		return "a read-only peer's connection"
	case idleAfterWarm:
		return "warmLiveDocument"
	}
	return "a peer's update refused over the item cap"
}

// TestALoadedRoomKeepsNoLogBase holds that a loaded room drops the base its update log records at
// the first transaction after the log opens: a room loaded from the store, and one loaded from a
// socket admission's preload, each left idle after a read-only peer's connection, after
// warmLiveDocument, and after a peer's update refused over the item cap, with no edit. In each, the
// room's own drain hands over no base (RoomLogHoldsBaseForTest, head only: a base run fails naming
// the method, since the base's replica takes the base at its first drain, which an idle room never
// runs), and the room's first edit afterwards is position 1 with the class the replay gives it
// (bootstrapRow, checked in both trees).
// If this test fails because it is brittle, delete it.
func TestALoadedRoomKeepsNoLogBase(t *testing.T) {
	t.Parallel()
	for _, preload := range []bool{false, true} {
		loaded := "loaded from the store"
		if preload {
			loaded = "loaded from a socket admission's preload"
		}
		for _, idle := range []logBaseIdle{idleAfterReadOnlyPeer, idleAfterWarm, idleAfterRefusedUpdate} {
			t.Run(loaded+", idle after "+idle.String(), func(t *testing.T) {
				t.Parallel()
				loadedRoomKeepsNoLogBase(t, preload, idle)
			})
		}
	}
}

func loadedRoomKeepsNoLogBase(t *testing.T, preload bool, idle logBaseIdle) {
	ctx := context.Background()
	fixture := identifiedFixture(t, classifiedProse)
	ids := topBlockIDs(fixture)
	text, err := pmdoc.Render(fixture)
	if err != nil {
		t.Fatalf("render the fixture: %v", err)
	}
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	var refused *atomic.Int64
	if idle == idleAfterRefusedUpdate {
		refused = watchRefusedPeerUpdates(room.service, room.artifactID)
	}
	var renders atomic.Int64
	room.service.admissionRendered = func(name string) {
		if name == room.artifactID {
			renders.Add(1)
		}
	}
	room.server = newTestServer(t, room.service)

	var peer *docstest.Peer
	connect := func() {
		if idle == idleAfterReadOnlyPeer {
			peer = connectReadOnlyPeer(t, room.server.URL, room.artifactID, "alice", text)
			return
		}
		peer = connectWriter(t, room.server.URL, room.artifactID, "alice")
		if err := peer.AwaitText(t, peerMarkdown, text); err != nil {
			t.Fatalf("the browser never held the room's document: %v", err)
		}
	}
	if preload {
		connect()
		room.attach(t)
		if got := renders.Load(); got != 1 {
			t.Errorf("the socket's open rendered the document %d times, want once: the load took the admission's preload", got)
		}
	} else {
		room.load(t)
		if idle != idleAfterWarm {
			connect()
		}
	}

	switch idle {
	case idleAfterWarm:
		if err := room.service.warmLiveDocument(ctx, room.artifactID); err != nil {
			t.Fatalf("warmLiveDocument on the loaded room: %v", err)
		}
	case idleAfterRefusedUpdate:
		sendRaw(t, peer, overTheItemCap())
		testwait.Until(t, "the room's apply to refuse the update over the item cap", func() (int64, bool) {
			count := refused.Load()
			return count, count > 0
		})
	}
	if live := room.live(t); live.PendingStats().Items != 0 || live.PendingStats().DeleteRanges != 0 {
		t.Errorf("the idle room parks %+v, want nothing", live.PendingStats())
	}

	holdsBase, holdsBaseErr := roomLogHoldsBase(room.service, room.artifactID)
	row := bootstrapRow(t, room, ids, nil)
	t.Run("both trees: the first edit is position 1 with the replay's class", row.checkBothTrees)
	t.Run("head only: the idle room's own drain hands over no base", func(t *testing.T) {
		if holdsBaseErr != nil {
			t.Error(holdsBaseErr)
			return
		}
		if holdsBase {
			t.Errorf("the room's own drain handed over a base after %s with no edit, want none: the load drops it", idle)
		}
	})
}
