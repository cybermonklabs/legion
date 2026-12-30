//go:build testhooks

package apitest

func OutageJoin(item, effect int64, subject, lastError string) map[string]any {
	return map[string]any{"action": "join", "item": item, "effect": effect, "kind": "step", "subject": subject, "episode": effect, "last_error": lastError}
}
