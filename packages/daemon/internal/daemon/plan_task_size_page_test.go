//go:build e2e

// The size driver's browser page (plan_task_size_live_test.go): the one connection to a
// document's room that c-size-document's step "a Yjs update, as a page built at 6cece6d2631c sends
// it" needs, and nothing more. It speaks the Hocuspocus framing Dispatch's room serves
// (packages/envoy/internal/dispatch/docs/service.go:1210, HocuspocusFraming) as the envoy module's
// docspeer.Peer does (packages/envoy/internal/dispatch/docs/docspeer/docspeer.go:30-42 for the
// message kinds, :148-239 for the dial and the frames it writes, :365-373 for the token and
// :503-620 for the frames it reads). It does not import docspeer: that is an internal package of
// the envoy module, which this module cannot import, and its reader drops the frame this step
// waits for, the SyncStatus (kind 8) the room answers an update with once its persistence has
// stored it (service.go:1229, AnswerOnceStored; the frame is msgSyncStatus in
// github.com/cybermonklabs/ygo v1.55.1-legion.17 provider/websocket/server.go:116, written by
// sendSyncStatus in provider/websocket/peer.go:401-418). A change of the room's protocol changes
// docspeer and this file together.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
	"golang.org/x/net/websocket"
)

// sizePageSchema is the block schema version a page built at 6cece6d2631c presents, as its
// schema_version and its token, and the version it creates up to, its schema_creatable: its
// manifest's version is 16, and size, since 16, is creatable there
// (packages/proof-editor/src/transport.ts at that commit, :133-140 and :216-220).
const sizePageSchema = 16

// sizePageWithin bounds the page's connection, from its dial to the room's answer to its update.
const sizePageWithin = 30 * time.Second

// sizeRoomFragment is the Y.XmlFragment the room keeps a document's tree in, and sizeRoomBlockID
// the element attribute that holds a block's id: the docs package's fragmentName and pmdoc's
// BlockIDAttr.
const (
	sizeRoomFragment = "prosemirror"
	sizeRoomBlockID  = "blockId"
)

// The Hocuspocus message kinds the page writes and reads, the outer kind after the document's
// name, and the sub-kinds of an auth message: the page's token and the room's two answers to it.
const (
	hocuspocusSync       = 0
	hocuspocusAuth       = 2
	hocuspocusSyncStatus = 8

	hocuspocusToken            = 0
	hocuspocusPermissionDenied = 1
	hocuspocusAuthenticated    = 2
)

// sizePageAnswer is what the page saw: the scope the room granted its token, task's size before
// the update (nil for none) and each frame the room sent, in order, as a note names it.
type sizePageAnswer struct {
	Scope  string
	Before any
	Frames []string
}

// sizePageOrigin tags the page's own transaction, so the update observer takes that update alone.
// It is not zero sized: two pointers to zero-sized values may be equal.
type sizePageOrigin struct{ _ byte }

// sizePageSetsSize is a page built at 6cece6d2631c setting the size of the plan task task of the
// document artifact to minutes, as its editor sends it: it dials the document's room at Dispatch's
// base as person, named in X-Dispatch-User, with the page's schema_version and schema_creatable,
// sends its token and a sync step 1, and applies the room's answer. It then sets the task
// element's size to minutes, as the number lib0 writes for a JavaScript integer, in one
// transaction, and sends that update. It sends no answer to the room's own sync step 1, so the
// room's first SyncStatus answers that update. It fails the test, naming every frame it saw,
// unless the room grants the token read-write, the document holds one plan_task element of that
// id, and the room answers the update 1, applied and stored, within sizePageWithin.
func sizePageSetsSize(t *testing.T, base, artifact, person, task string, minutes int64) sizePageAnswer {
	t.Helper()
	var answer sizePageAnswer
	fail := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("the page's update of %s: %s; the room sent: %s", artifact, fmt.Sprintf(format, args...), strings.Join(answer.Frames, ", "))
	}

	room, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	room.Scheme = strings.Replace(room.Scheme, "http", "ws", 1)
	room.Path = strings.TrimSuffix(room.Path, "/") + "/ws/doc/" + url.PathEscape(artifact)
	schema := strconv.Itoa(sizePageSchema)
	room.RawQuery = url.Values{"schema_creatable": {schema}, "schema_version": {schema}}.Encode()
	config, err := websocket.NewConfig(room.String(), base)
	if err != nil {
		t.Fatal(err)
	}
	config.Header = http.Header{"X-Dispatch-User": {person}}
	ctx, cancel := context.WithTimeout(t.Context(), sizePageWithin)
	defer cancel()
	conn, err := config.DialContext(ctx)
	if err != nil {
		fail("dial %s as %s: %v", room, person, err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(sizePageWithin)); err != nil {
		t.Fatal(err)
	}

	send := func(what string, kind uint64, body func(*encoding.Encoder)) {
		t.Helper()
		frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
			encoder.WriteVarString(artifact)
			encoder.WriteVarUint(kind)
			body(encoder)
		})
		if err := websocket.Message.Send(conn, frame); err != nil {
			fail("send %s: %v", what, err)
		}
	}
	doc := crdt.New()
	// receive reads the room's next frame, applies a sync frame's update to doc, and answers its
	// kind with the frame's decoder at the frame's body, the sync message's kind for a sync frame.
	receive := func(what string) (uint64, int, *encoding.Decoder) {
		t.Helper()
		var message []byte
		if err := websocket.Message.Receive(conn, &message); err != nil {
			fail("wait for %s: %v", what, err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			fail("a frame with no document name: %v", err)
		}
		kind, err := decoder.ReadVarUint()
		if err != nil {
			fail("a frame with no kind: %v", err)
		}
		if kind != hocuspocusSync {
			return kind, 0, decoder
		}
		payload := decoder.RemainingBytes()
		step, content, err := ygsync.ReadSyncMessage(payload)
		if err != nil {
			fail("a sync frame that does not decode: %v", err)
		}
		answer.Frames = append(answer.Frames, fmt.Sprintf("sync %d (%d bytes)", step, len(content)))
		if step != ygsync.MsgSyncStep1 {
			if _, err := ygsync.ApplySyncMessage(doc, payload, nil); err != nil {
				fail("apply the room's sync %d: %v", step, err)
			}
		}
		return kind, step, decoder
	}

	send("the token", hocuspocusAuth, func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(hocuspocusToken)
		encoder.WriteVarString(schema)
	})
	send("a sync step 1", hocuspocusSync, func(encoder *encoding.Encoder) { encoder.WriteRaw(ygsync.EncodeSyncStep1(doc)) })
	// The room answers the sync step 1 with its document cut into updates and ended by a sync step
	// 2, and the token with its scope, in either order.
	for synced := false; !synced || answer.Scope == ""; {
		kind, step, decoder := receive("the room's document and its answer to the token")
		switch kind {
		case hocuspocusSync:
			synced = synced || step == ygsync.MsgSyncStep2
		case hocuspocusAuth:
			answered, _ := decoder.ReadVarUint()
			text, _ := decoder.ReadVarString()
			answer.Frames = append(answer.Frames, fmt.Sprintf("auth %d %q", answered, text))
			switch answered {
			case hocuspocusAuthenticated:
				answer.Scope = text
			case hocuspocusPermissionDenied:
				fail("the room refused the token %q: %s", schema, text)
			}
		default:
			answer.Frames = append(answer.Frames, fmt.Sprintf("kind %d", kind))
		}
	}
	if answer.Scope != "read-write" {
		fail("the room granted the token %q the scope %q, want read-write", schema, answer.Scope)
	}

	var element *crdt.YXmlElement
	elements := 0
	var walk func(*crdt.YXmlFragment)
	walk = func(fragment *crdt.YXmlFragment) {
		fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
			if node, ok := child.(*crdt.YXmlElement); ok {
				if id, _ := node.GetAttribute(sizeRoomBlockID); id == task {
					element = node
					elements++
				}
				walk(&node.YXmlFragment)
			}
			return true
		})
	}
	walk(doc.GetXmlFragment(sizeRoomFragment))
	if elements != 1 || element.NodeName != "plan_task" {
		fail("the room's document holds %d elements of block id %q, want one plan_task", elements, task)
	}
	answer.Before, _ = element.GetAttributeValue("size")

	origin := &sizePageOrigin{}
	var update []byte
	unsubscribe := doc.OnUpdate(func(encoded []byte, updateOrigin any) {
		if updateOrigin == origin {
			update = append([]byte(nil), encoded...)
		}
	})
	doc.Transact(func(txn *crdt.Transaction) { element.SetAttributeValue(txn, "size", minutes) }, origin)
	unsubscribe()
	if update == nil {
		fail("setting task %s's size to %d made no update", task, minutes)
	}
	send("the update", hocuspocusSync, func(encoder *encoding.Encoder) { encoder.WriteRaw(ygsync.EncodeUpdate(update)) })
	for {
		kind, _, decoder := receive("the room's answer to the update")
		if kind != hocuspocusSyncStatus {
			if kind != hocuspocusSync {
				answer.Frames = append(answer.Frames, fmt.Sprintf("kind %d", kind))
			}
			continue
		}
		status, err := decoder.ReadVarUint()
		answer.Frames = append(answer.Frames, fmt.Sprintf("SyncStatus %d", status))
		if err != nil || status != 1 {
			fail("the room answered the update %d (%v), want 1: applied and stored", status, err)
		}
		return answer
	}
}
