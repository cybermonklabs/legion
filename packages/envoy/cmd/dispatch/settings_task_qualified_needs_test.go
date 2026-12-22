package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CREATE_TASK_QUALIFIED_NEEDS": func(t *testing.T) {
		const setting = "DISPATCH_CREATE_TASK_QUALIFIED_NEEDS"
		for _, overrides := range []map[string]string{{}, {setting: "off"}, {"DISPATCH_CREATE_TASK_PULL_REQUEST": "on"}} {
			if boot := resolveWith(t, overrides); boot.CreateTaskQualifiedNeeds {
				t.Errorf("%v enables creation of qualified needs", overrides)
			}
		}
		if boot := resolveWith(t, map[string]string{setting: "on"}); !boot.CreateTaskQualifiedNeeds || boot.CreateTaskPullRequest {
			t.Error("on must enable qualified needs without enabling pull_request")
		}
		refusedWith(t, map[string]string{setting: "true"}, setting)
	},
})
