package main

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MERGE_WINDOW_REPOS":           TestMergeWindowRepositoriesSetting,
	"DISPATCH_MERGE_WINDOW_WORKER_URL":      TestMergeWindowWorkerURLSetting,
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":      TestMergeWindowQueueCapsSetting,
	"DISPATCH_MERGE_BOT_MODES":              TestTheMergeBotSettingsWarnAndRefuseNoStart,
	"DISPATCH_MERGE_BOT_GROUP_SIZES":        TestTheMergeBotSettingsWarnAndRefuseNoStart,
	"DISPATCH_MERGE_BOT_CI":                 TestTheMergeBotSettingsWarnAndRefuseNoStart,
	"DISPATCH_MERGE_BOT_RETRY_RECORD":       TestTheMergeBotSettingsWarnAndRefuseNoStart,
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  TestMergeWindowApprovalCheckSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": TestMergeWindowApprovalCheckSetting,
	"DISPATCH_MERGE_GROUP_CANCELS":          TestMergeGroupCancelsSetting,
	"DISPATCH_CLOSE_PULL_REQUESTS":          TestTheCloseSettingIsOffUnlessOn,
})

// A deployment that still sets one of the merge bot's settings starts, whatever the value, and
// the boot warns once that Dispatch has no merge bot.
func TestTheMergeBotSettingsWarnAndRefuseNoStart(t *testing.T) {
	for _, name := range []string{"DISPATCH_MERGE_BOT_MODES", "DISPATCH_MERGE_BOT_GROUP_SIZES", "DISPATCH_MERGE_BOT_CI", "DISPATCH_MERGE_BOT_RETRY_RECORD"} {
		t.Run(name, func(t *testing.T) {
			log := &logtest.Recorder{}
			logtest.SetDefault(t, log)
			resolveWith(t, map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				name:                               "acme/widgets=act",
			})
			got := log.Records()
			want := name + " is no longer read by Dispatch: " + noMergeBot
			if len(got) != 1 || got[0].Level != slog.LevelWarn || got[0].Message != want {
				t.Errorf("boot logged %v, want one warning: %s", got, want)
			}
		})
	}
}
