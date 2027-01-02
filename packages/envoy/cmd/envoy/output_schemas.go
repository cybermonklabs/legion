package main

func outputSchema(name string) map[string]any {
	schema, ok := outputSchemas[name]
	if !ok {
		panic("no output schema " + name)
	}
	return schema
}

var outputSchemas = map[string]map[string]any{
	"config-view": object([]string{"path", "bearer", "seed"}, map[string]any{
		"path": text(), "bearer": oneOf("bearer", "none"), "seed": oneOf("none", "empty", "literal", "command"),
		"enabled": map[string]any{"type": "boolean"}, "url": nullableText(),
		"session": object(nil, map[string]any{}), "reason": object(nil, map[string]any{}),
	}),
	"inbox-view": object([]string{"messages"}, map[string]any{
		"messages": arrayOf(object([]string{"from", "topic", "state"}, map[string]any{
			"from":  map[string]any{"type": "string", "pattern": "^(agent:.+|person:.+|dispatch|github)$"},
			"topic": text(), "state": oneOf("waiting", "saved"),
		})),
	}),
	"role-claim": object([]string{"role"}, map[string]any{"role": text(), "released": text(), "warnings": arrayOf(text())}),
	"session-broadcast": object(nil, map[string]any{
		"query": object(nil, map[string]any{}), "invocation_id": text(),
		"items": arrayOf(object(nil, map[string]any{})), "total": map[string]any{"type": "integer"},
		"sent":   arrayOf(object([]string{"session_id", "key"}, map[string]any{"session_id": text(), "key": text()})),
		"stored": arrayOf(object([]string{"session_id", "key"}, map[string]any{"session_id": text(), "key": text()})),
		"failed": arrayOf(object([]string{"session_id", "key"}, map[string]any{"session_id": text(), "key": text()})),
	}),
	"session-view": object([]string{"session_id"}, map[string]any{
		"session_id": text(), "machine_id": text(), "dir": text(), "reply_address": map[string]any{"type": []string{"string", "null"}},
	}),
	"topic-follow": object([]string{"added"}, map[string]any{
		"added": arrayOf(text()), "refused": refusedTopics(), "warnings": arrayOf(text()), "registration_error": text(),
	}),
	"topic-list": object([]string{"topics"}, map[string]any{
		"topics":  arrayOf(object([]string{"topic", "source"}, map[string]any{"topic": text(), "source": oneOf("registry", "live", "both")})),
		"refused": refusedTopics(), "registration_error": text(),
	}),
	"topic-unfollow": object([]string{"removed", "kept"}, map[string]any{
		"removed": arrayOf(text()), "kept": arrayOf(text()), "registration_error": text(),
	}),
}

func object(required []string, properties map[string]any) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func arrayOf(items map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

func text() map[string]any { return map[string]any{"type": "string"} }

func nullableText() map[string]any { return map[string]any{"type": []string{"string", "null"}} }

func oneOf(values ...string) map[string]any { return map[string]any{"enum": values} }

func refusedTopics() map[string]any {
	return arrayOf(object([]string{"topic", "reason"}, map[string]any{"topic": text(), "reason": text()}))
}
