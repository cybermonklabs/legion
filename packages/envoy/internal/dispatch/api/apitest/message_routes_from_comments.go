//go:build testhooks

package apitest

func Member(answer any, path ...string) any {
	for _, name := range path {
		object, ok := answer.(map[string]any)
		if !ok {
			return nil
		}
		answer = object[name]
	}
	return answer
}

func SessionAnswerOf(session, body string) map[string]any {
	return map[string]any{"actor": SessionActorOf(session), "attempt": 1, "body": body}
}
