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
	"DISPATCH_MERGE_BOT_PROFILES":                 TestMergeBotProfilesSetting,
	"DISPATCH_MERGE_WINDOW_CI_GATE":               TestMergeWindowCIGateSetting,
	"DISPATCH_CLOSE_PULL_REQUESTS":                TestTheCloseSettingIsOffUnlessOn,
	"DISPATCH_AUTHORITY_ON_SHARED":                testAuthorityOnSharedSetting,
	"DISPATCH_MERGE_BOT_CI":                       retiredMergeBotCISetting,
	"DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS": TestMergeWindowRunningHolderLimitsSetting,
})

func testAuthorityOnSharedSetting(t *testing.T) {
	const name = "DISPATCH_AUTHORITY_ON_SHARED"
	if resolveWith(t, nil).AuthorityOnShared {
		t.Fatal("the shared consumer applies authority events after the bypass without the setting")
	}
	if !resolveWith(t, map[string]string{name: "1"}).AuthorityOnShared {
		t.Fatal("the rollback setting did not enable shared access handling")
	}
	refusedWith(t, map[string]string{name: "on"}, `DISPATCH_AUTHORITY_ON_SHARED must be unset or set to "1"`)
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
