//go:build testhooks

package apitest

func Mentioning(what, target string) map[string]any {
	return map[string]any{"body": InventoryBody(what), "mentions": []map[string]any{{"target": target}}}
}

func SessionActorOf(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session}
}

func SessionAnswer(session, body string) map[string]any {
	return map[string]any{"actor": SessionActorOf(session), "attempt": 1, "body": InventoryBody(body)}
}
