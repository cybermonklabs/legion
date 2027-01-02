//go:build testhooks

package apitest

var _ = AddRows(NoTextAtPath, "NoTextAtPath", map[string]map[string]string{
	RelatedSearchesRead: {
		"other_projects.[].snippet": noSnippetAcrossProjects,
	},
})
