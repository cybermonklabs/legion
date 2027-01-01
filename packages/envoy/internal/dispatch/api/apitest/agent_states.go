//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
)

const StatesSeen = int64(1_764_972_000_000)

func StatesSession(id string, lastSeen int64, roles ...string) map[string]any {
	return map[string]any{
		"session_id": id, "title": "the session " + id, "dir": "/w/" + id, "machine_id": "listener-a",
		"host": "host-" + id, "roles": append([]string{}, roles...), "capabilities": []string{"steer"},
		"state": envoy.StateLive, "last_seen": lastSeen,
	}
}

func SessionsWith(session map[string]any) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any { return append(sessions, session) }
}

func SessionSet(id, key string, value any) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any {
		for _, session := range sessions {
			if session["session_id"] == id {
				session[key] = value
			}
		}
		return sessions
	}
}
