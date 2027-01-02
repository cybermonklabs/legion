//go:build testhooks

package apitest

var _ = AddRows(NoTextAtPath, "NoTextAtPath", map[string]map[string]string{
	RelatedSearchesRead: {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
	"GET /api/v2/long-file-search-results": {
		"items.[].ask.answer.selected":   noAskAmongLongFiles,
		"items.[].ask.answer.text":       noAskAmongLongFiles,
		"items.[].ask.resolution.reason": noAskAmongLongFiles,
	},
})
