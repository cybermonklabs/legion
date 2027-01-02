//go:build testhooks

package apitest

var _ = AddRows(NoTextAtPath, "NoTextAtPath", map[string]map[string]string{
	"GET /api/v2/issues/{key}/decisions": {
		"open_questions.[].answer.selected":                                 noAnswerOnAnOpenAsk,
		"open_questions.[].answer.text":                                     noAnswerOnAnOpenAsk,
		"open_questions.[].resolution.reason":                               noAnswerOnAnOpenAsk,
		"open_questions.[].thread.answers.[].selected":                      noThreadOnTheseAsks,
		"open_questions.[].thread.answers.[].text":                          noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].description": noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.options.[].label":       noThreadOnTheseAsks,
		"open_questions.[].thread.edits.[].previous.question":               noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].body":                          noThreadOnTheseAsks,
		"open_questions.[].thread.replies.[].reply_block.text":              noThreadOnTheseAsks,
	},
	"GET /api/v2/issues/{key}/references": {
		"items.[].artifact.approval.reason":  noTextOnACitedDocument,
		"items.[].artifact.markdown":         noTextOnACitedDocument,
		"items.[].artifact.asks.[].answer":   noTextOnACitedDocument,
		"items.[].artifact.asks.[].selected": noTextOnACitedDocument,
	},
	"GET /api/v2/artifacts/{id}/references": {
		"items.[].artifact.approval.reason":  noTextOnACitedDocument,
		"items.[].artifact.markdown":         noTextOnACitedDocument,
		"items.[].artifact.asks.[].answer":   noTextOnACitedDocument,
		"items.[].artifact.asks.[].selected": noTextOnACitedDocument,
	},
})
