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
	"DISPATCH_MERGE_BOT_STAGING_CHECKS":           TestMergeBotStagingChecksSetting,
	"DISPATCH_MERGE_BOT_CHECK_WAIT":               TestMergeBotCheckWaitSetting,
	"DISPATCH_MERGE_BOT_SECOND_RUN":               TestMergeBotSecondRunSetting,
	"DISPATCH_MERGE_WINDOW_CI_GATE":               TestMergeWindowCIGateSetting,
	"DISPATCH_CLOSE_PULL_REQUESTS":                TestTheCloseSettingIsOffUnlessOn,
	"DISPATCH_MERGE_BOT_CI":                       retiredMergeBotCISetting,
	"DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS": TestMergeWindowRunningHolderLimitsSetting,
})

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

func TestMergeBotSecondRunSetting(t *testing.T) {
	t.Parallel()
	const name = "DISPATCH_MERGE_BOT_SECOND_RUN"
	for _, row := range []struct {
		label   string
		env     map[string]string
		want    bool
		refused bool
	}{
		{label: "unset"},
		{label: "empty", env: map[string]string{name: ""}},
		{label: "on", env: map[string]string{name: "on"}, want: true},
		{label: "off", env: map[string]string{name: "off"}},
		{label: "off_spaced", env: map[string]string{name: " off "}},
		{label: "true", env: map[string]string{name: "true"}, refused: true},
		{label: "uppercase", env: map[string]string{name: "ON"}, refused: true},
	} {
		t.Run(row.label, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(row.env))
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("resolveBootConfig with %s=%q: got %v, want a refusal that names the setting", name, row.env[name], err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if boot.MergeBotSecondRun != row.want {
				t.Fatalf("second runs on = %t with %v; want %t", boot.MergeBotSecondRun, row.env, row.want)
			}
		})
	}
}
