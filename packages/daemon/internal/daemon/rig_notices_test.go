// How the live-proof rig reads a notice the daemon published back out of the message the Envoy
// listener stored for the role's holder (RIG.md; rigNotice and noticeIn, which the tagged rig's
// roleNotices calls). The file carries no build tag, so the reading and its test on the listener's
// own stored message compile in the ordinary `go test ./internal/daemon/`, and the tagged rig reads
// the same type: an untagged file cannot name a type a tagged one declares.
package daemon

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// rigNotice is one notice the daemon published through the listener, as the stream stored it:
// when, at which sequence, its kind, the claim it names, its reason, the outbox key a controller
// notice's mark names (markedNotice's `key`, "" for an unmarked notice), and the stored message
// itself, so a step that keeps it or reads another field of it reads the stream no second time.
type rigNotice struct {
	at     time.Time
	seq    uint64
	kind   string
	claim  string
	reason string
	key    string
	data   []byte
}

// noticeIn finds the daemon's notice in a stored envelope: the first object, at any depth and
// inside any field that holds JSON text, that carries a non-empty `kind`. The envelope is the
// listener's, which carries the payload as JSON text (listenerwire.Envelope.Payload), and the
// payload the daemon's (record.Notice), which this reads by its wire names alone. It answers
// false for data that is no JSON and for an envelope that holds no such object. The time, the
// sequence and the data are the stream's, which the caller sets.
func noticeIn(data []byte) (rigNotice, bool) {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return rigNotice{}, false
	}
	var find func(v any) (map[string]any, bool)
	find = func(v any) (map[string]any, bool) {
		switch v := v.(type) {
		case map[string]any:
			if kind, ok := v["kind"].(string); ok && kind != "" {
				return v, true
			}
			for _, inner := range v {
				if found, ok := find(inner); ok {
					return found, true
				}
			}
		case []any:
			for _, inner := range v {
				if found, ok := find(inner); ok {
					return found, true
				}
			}
		case string:
			if strings.HasPrefix(strings.TrimSpace(v), "{") {
				var inner any
				if json.Unmarshal([]byte(v), &inner) == nil {
					return find(inner)
				}
			}
		}
		return nil, false
	}
	found, ok := find(value)
	if !ok {
		return rigNotice{}, false
	}
	text := func(key string) string {
		s, _ := found[key].(string)
		return s
	}
	return rigNotice{kind: text("kind"), claim: text("claim"), reason: text("reason"), key: text("key")}, true
}

// noticeIn decides what a later proof reads as an absence, so it is held to the listener's own
// stored message rather than to a shape this package wrote: testdata/rig/stored-role-message.json
// is the message the pinned listener stored for the role's holder in the smoke's step 5
// (a-role-message-reaches-the-transcript-once), as the stream held it and formatted, after the
// step published {"kind": "rig-smoke", "claim": <the claim>, "reason": <its marker>} to the
// claim's role topic. noticeIn finds that kind, claim and reason in it, and no notice in the same
// message once the payload's kind is deleted. The listener stores a role's message for its holder
// once, on the old form of the agent subject alone (roleSend's forward in cmd/listener/confirmed.go
// of the pinned commit), so this one fixture is every form it stores the message in.
func TestNoticeInFindsTheDaemonsNoticeInTheListenersStoredMessage(t *testing.T) {
	t.Parallel()
	const (
		published = "legion-t9d62c6b71-t9d62c6b71-1-implementer"
		marker    = "RIG-SMOKE-90AB5D2E33B9"
	)
	stored, err := os.ReadFile("testdata/rig/stored-role-message.json")
	if err != nil {
		t.Fatal(err)
	}
	notice, ok := noticeIn(stored)
	if !ok || notice.kind != "rig-smoke" || notice.claim != published || notice.reason != marker {
		t.Fatalf("noticeIn of the stored message = %+v, %v; want kind rig-smoke, claim %s and reason %s", notice, ok, published, marker)
	}

	var envelope map[string]any
	if err := json.Unmarshal(stored, &envelope); err != nil {
		t.Fatal(err)
	}
	text, ok := envelope["payload"].(string)
	if !ok {
		t.Fatalf("the stored message's payload is %T, want the daemon's notice as JSON text", envelope["payload"])
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["kind"]; !ok {
		t.Fatalf("the stored message's payload %s carries no kind to delete", text)
	}
	delete(payload, "kind")
	withoutKind, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope["payload"] = string(withoutKind)
	kindless, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if notice, ok := noticeIn(kindless); ok {
		t.Fatalf("noticeIn found %+v in the stored message with no kind, want no notice:\n%s", notice, kindless)
	}
}
