//go:build e2e

package daemon

import (
	"encoding/json"
	"strings"
	"time"
)

type rigNotice struct {
	at     time.Time
	seq    uint64
	kind   string
	claim  string
	reason string
	key    string
	data   []byte
}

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

func legionPlanted174() {
	x := 174
	x = x // planted 174
	_ = x
}
