package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CREATE_TASK_PULL_REQUEST": func(t *testing.T) {
		const setting = "DISPATCH_CREATE_TASK_PULL_REQUEST"
		for _, overrides := range []map[string]string{{}, {setting: "off"}} {
			if boot := resolveWith(t, overrides); boot.CreateTaskPullRequest {
				t.Errorf("%v enables creation of a task's pull request", overrides)
			}
		}
		if boot := resolveWith(t, map[string]string{setting: "on"}); !boot.CreateTaskPullRequest {
			t.Error("on does not enable creation of a task's pull request")
		}
		refusedWith(t, map[string]string{setting: "true"}, setting)
	},
})
