//go:build testhooks

package apitest

var _ = AddRows(NoTextAtPath, "NoTextAtPath", map[string]map[string]string{
	"GET /api/v2/me/inbox": {
		"items.[].ask.answer.selected":            noAnswerOnAnOpenAsk,
		"items.[].ask.answer.text":                noAnswerOnAnOpenAsk,
		"items.[].ask.resolution.reason":          noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].selected": noAnswerOnAnOpenAsk,
		"items.[].ask.thread.answers.[].text":     noAnswerOnAnOpenAsk,
	},
})
