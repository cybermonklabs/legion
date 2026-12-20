// How the live-proof rig reads a notice the daemon published back out of the message the Envoy
// listener stored for the role's holder (RIG.md; rigNotice and noticeIn, which the tagged rig's
// roleNotices calls). The file carries no build tag, so the reading compiles in the ordinary
// `go test ./internal/daemon/`, and the tagged rig reads the same type: an untagged file cannot
// name a type a tagged one declares.
package daemon

import (
	"encoding/json"
	"strings"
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
