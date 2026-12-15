package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MERGE_WINDOW_REPOS":           TestMergeWindowRepositoriesSetting,
	"DISPATCH_MERGE_WINDOW_WORKER_URL":      TestMergeWindowWorkerURLSetting,
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":      TestMergeWindowQueueCapsSetting,
	"DISPATCH_MERGE_BOT_MODES":              TestMergeBotModesSetting,
	"DISPATCH_MERGE_BOT_GROUP_SIZES":        TestMergeBotGroupSizesSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  TestMergeWindowApprovalCheckSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": TestMergeWindowApprovalCheckSetting,
	"DISPATCH_MERGE_GROUP_CANCELS":          TestMergeGroupCancelsSetting,
	"DISPATCH_CLOSE_PULL_REQUESTS":          TestTheCloseSettingIsOffUnlessOn,
	"DISPATCH_CI_EVENTS_INTAKE": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_CI_EVENTS_INTAKE": "on"}); !boot.CIEventsIntake {
			t.Error("DISPATCH_CI_EVENTS_INTAKE=on: CIEventsIntake false")
		}
		for name, overrides := range map[string]map[string]string{"unset": {}, "off": {"DISPATCH_CI_EVENTS_INTAKE": "off"}} {
			if boot := resolveWith(t, overrides); boot.CIEventsIntake {
				t.Errorf("DISPATCH_CI_EVENTS_INTAKE %s: CIEventsIntake true", name)
			}
		}
		refusedWith(t, map[string]string{"DISPATCH_CI_EVENTS_INTAKE": "yes"}, `DISPATCH_CI_EVENTS_INTAKE="yes"`)
		refusedWith(t, map[string]string{"DISPATCH_CI_EVENTS_INTAKE": "on", "DISPATCH_NATS_DISABLED": "1"}, "DISPATCH_CI_EVENTS_INTAKE=on requires NATS")
	},
})
