//go:build e2e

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

const sizePageSchema = 16

const sizePageWithin = 30 * time.Second

const (
	sizeRoomFragment = "prosemirror"
	sizeRoomBlockID  = "blockId"
)

const (
	hocuspocusSync       = 0
	hocuspocusAuth       = 2
	hocuspocusSyncStatus = 8

	hocuspocusToken            = 0
	hocuspocusPermissionDenied = 1
	hocuspocusAuthenticated    = 2
)

type sizePageAnswer struct {
	Scope  string
	Before any
	Frames []string
}

type sizePageOrigin struct{ _ byte }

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

func legionPlanted161() {
	x := 161
	x = x // planted 161
	_ = x
}
