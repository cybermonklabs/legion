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
	"DISPATCH_MERGE_BOT_MODES":              TestMergeBotModesSetting,
	"DISPATCH_MERGE_BOT_GROUP_SIZES":        TestMergeBotGroupSizesSetting,
	"DISPATCH_MERGE_BOT_CI":                 TestMergeBotCISetting,
	"DISPATCH_MERGE_BOT_RETRY_RECORD":       TestMergeBotRetryRecordSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  TestMergeWindowApprovalCheckSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": TestMergeWindowApprovalCheckSetting,
	"DISPATCH_CLOSE_PULL_REQUESTS":          TestTheCloseSettingIsOffUnlessOn,
	"DISPATCH_MERGE_GROUP_CANCELS":          retiredMergeGroupCancelSetting("DISPATCH_MERGE_GROUP_CANCELS", "acme/widgets/ci.yaml"),
	"DISPATCH_CANCEL_APP_CLIENT_ID":         retiredMergeGroupCancelSetting("DISPATCH_CANCEL_APP_CLIENT_ID", "Iv1.cancel"),
	"DISPATCH_CANCEL_APP_ID":                retiredMergeGroupCancelSetting("DISPATCH_CANCEL_APP_ID", "not an App ID"),
	"DISPATCH_CANCEL_APP_PEM_B64":           retiredMergeGroupCancelSetting("DISPATCH_CANCEL_APP_PEM_B64", "not a key"),
})

// retiredMergeGroupCancelSetting holds a retired merge-group cancel setting to the retired rule: a
// deployment that still sets it, to any value, starts, and the boot warns once naming it, so the
// deployment's configuration can drop it apart from the image that stopped reading it.
func retiredMergeGroupCancelSetting(name, value string) func(t *testing.T) {
	return func(t *testing.T) {
		log := &logtest.Recorder{}
		logtest.SetDefault(t, log)
		resolveWith(t, nil)
		if got := log.Records(); len(got) != 0 {
			t.Fatalf("an unset retired setting logged %v", got)
		}
		resolveWith(t, map[string]string{name: value})
		got := log.Records()
		want := name + " is no longer read by Dispatch: " + noMergeGroupCancel
		if len(got) != 1 || got[0].Level != slog.LevelWarn || got[0].Message != want {
			t.Errorf("boot logged %v, want one warning: %s", got, want)
		}
	}
}
