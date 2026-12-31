package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MERGE_WINDOW_REPOS":                 TestMergeWindowRepositoriesSetting,
	"DISPATCH_MERGE_WINDOW_WORKER_URL":            TestMergeWindowWorkerURLSetting,
	"DISPATCH_MERGE_GROUP_CANCELS":                TestMergeGroupCancelsSetting,
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":            TestMergeWindowQueueCapsSetting,
	"DISPATCH_MERGE_BOT_MODES":                    TestMergeBotModesSetting,
	"DISPATCH_MERGE_BOT_GROUP_SIZES":              TestMergeBotGroupSizesSetting,
	"DISPATCH_MERGE_BOT_STACKS":                   TestMergeBotStacksSetting,
	"DISPATCH_MERGE_WINDOW_CI_GATE":               TestMergeWindowCIGateSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":        TestMergeWindowApprovalCheckSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID":       TestMergeWindowApprovalCheckSetting,
	"DISPATCH_VERIFICATION_REPOS":                 TestVerificationRepositoriesSetting,
	"DISPATCH_VERIFICATION":                       TestTheVerificationSettingIsOffUnlessOn,
	"DISPATCH_CLOSE_PULL_REQUESTS":                TestTheCloseSettingIsOffUnlessOn,
	"DISPATCH_MERGE_BOT_CI":                       retiredMergeBotCISetting,
	"DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS": TestMergeWindowRunningHolderLimitsSetting,
})

func TestTheVerificationSettingIsOffUnlessOn(t *testing.T) {
	t.Parallel()
	const name = "DISPATCH_VERIFICATION"
	for _, row := range []struct {
		env  map[string]string
		want bool
	}{
		{nil, false},
		{map[string]string{name: ""}, false},
		{map[string]string{name: "off"}, false},
		{map[string]string{name: "on"}, true},
	} {
		if got := resolveWith(t, row.env).Verification; got != row.want {
			t.Errorf("%v: Verification = %t, want %t", row.env, got, row.want)
		}
	}
	for _, value := range []string{"yes", "ON", "true"} {
		refusedWith(t, map[string]string{name: value}, name)
	}
}

func retiredMergeBotCISetting(t *testing.T) {
	log := &logtest.Recorder{}
	logtest.SetDefault(t, log)
	resolveWith(t, nil)
	for _, record := range log.Records() {
		if strings.Contains(record.Message, "DISPATCH_MERGE_BOT_CI") {
			t.Fatalf("an unset retired setting logged %v", record)
		}
	}
	before := len(log.Records())
	resolveWith(t, map[string]string{"DISPATCH_MERGE_BOT_CI": "dispatch"})
	var got []slog.Record
	for _, record := range log.Records()[before:] {
		if strings.Contains(record.Message, "DISPATCH_MERGE_BOT_CI") {
			got = append(got, record)
		}
	}
	const want = "DISPATCH_MERGE_BOT_CI is no longer read by Dispatch: the merge bot starts CI by pushing its staging branch, and no setting chooses another way"
	if len(got) != 1 || got[0].Level != slog.LevelWarn || got[0].Message != want {
		t.Errorf("boot logged %v, want one warning: %s", got, want)
	}
}
