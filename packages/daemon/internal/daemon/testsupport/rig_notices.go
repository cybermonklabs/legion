//go:build e2e

package testsupport

import (
	"encoding/json"
	"strings"
	"time"
)

type RigNotice struct {
	At     time.Time
	Seq    uint64
	Kind   string
	Claim  string
	Reason string
	Key    string
	Data   []byte
}

func NoticeIn(data []byte) (RigNotice, bool) {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return RigNotice{}, false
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
		return RigNotice{}, false
	}
	text := func(key string) string {
		s, _ := found[key].(string)
		return s
	}
	return RigNotice{Kind: text("kind"), Claim: text("claim"), Reason: text("reason"), Key: text("key")}, true
}
