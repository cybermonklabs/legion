//go:build testhooks

package apitest

var _ = AddRows(NoTextAtPath, "NoTextAtPath", map[string]map[string]string{
	"GET /api/v2/agents/{session_id}/messages": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v2/agents/{session_id}/comments": {"items.[].suggestion.replace_with": noSuggestionInADirectPost},
	"GET /api/v2/issues/{key}/messages":        {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v2/issues/{key}/message-threads": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v2/issues/{key}/comment-threads": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v2/messages/{id}":                {"reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v2/broadcasts/{id}":              {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
})
