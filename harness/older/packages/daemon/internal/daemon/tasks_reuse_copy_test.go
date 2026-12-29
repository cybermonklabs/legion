package daemon

var implementerTesterReviewer = tasksPlan{order: []string{"a", "b", "c"},
	needs: map[string][]string{"a": nil, "b": nil, "c": {"a", "b"}},
	steps: map[string]string{"a": "implementer reviewer", "b": "implementer tester reviewer", "c": "implementer input-check"}}
