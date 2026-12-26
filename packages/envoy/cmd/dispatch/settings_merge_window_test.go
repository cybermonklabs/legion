package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MERGE_WINDOW_REPOS":           TestMergeWindowRepositoriesSetting,
	"DISPATCH_MERGE_WINDOW_WORKER_URL":      TestMergeWindowWorkerURLSetting,
	"DISPATCH_MERGE_GROUP_CANCELS":          TestMergeGroupCancelsSetting,
	"DISPATCH_MERGE_WINDOW_QUEUE_CAPS":      TestMergeWindowQueueCapsSetting,
	"DISPATCH_MERGE_BOT_MODES":              TestMergeBotModesSetting,
	"DISPATCH_MERGE_BOT_GROUP_SIZES":        TestMergeBotGroupSizesSetting,
	"DISPATCH_MERGE_BOT_STACKS":             TestMergeBotStacksSetting,
	stagingRefPrefix:                        TestMergeBotStagingSettings,
	stagingWorkflow:                         TestMergeBotStagingSettings,
	stagingVerdict:                          TestMergeBotStagingSettings,
	stagingSingle:                           TestMergeBotStagingSettings,
	stagingExempt:                           TestMergeBotStagingSettings,
	stagingRunGrace:                         TestMergeBotStagingSettings,
	stagingStall:                            TestMergeBotStagingSettings,
	ownCIRepos:                              TestMergeBotStagingSettings,
	"DISPATCH_MERGE_WINDOW_CI_GATE":         TestMergeWindowCIGateSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  TestMergeWindowApprovalCheckSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": TestMergeWindowApprovalCheckSetting,
	"DISPATCH_CLOSE_PULL_REQUESTS":          TestTheCloseSettingIsOffUnlessOn,
	"DISPATCH_MERGE_BOT_CI":                 retiredMergeBotCISetting,
})

func TestMergeBotStagingSettings(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	stage := func() map[string]string {
		return map[string]string{
			"DISPATCH_MERGE_WINDOW_REPOS": repo, "DISPATCH_MERGE_WINDOW_WORKER_URL": "http://worker.example",
			"DISPATCH_MERGE_BOT_MODES": repo + "=stage", "DISPATCH_MERGE_BOT_GROUP_SIZES": repo + "=4",
		}
	}
	refusedWith(t, stage(), stagingRefPrefix)
	for _, row := range []struct{ name, bad string }{
		{stagingRefPrefix, "automation/"}, {stagingWorkflow, "../ci.yaml"},
		{stagingVerdict, "broken\njob"}, {stagingSingle, "broken\njob"},
		{stagingExempt, "ci-ok"}, {stagingRunGrace, "0s"}, {stagingStall, "-1m"},
		{ownCIRepos, "acme/other"},
	} {
		env := withLegionStagingEnv(stage())
		env[row.name] = row.bad
		refusedWith(t, env, row.name)
	}
	env := withLegionStagingEnv(stage())
	env[ownCIRepos] = repo
	boot := resolveWith(t, env)
	if got := boot.MergeBotStaging; got.RefPrefix != "automation/merge-bot/" || got.Workflow != "ci.yaml" ||
		got.VerdictJob != "ci-ok" || got.SingleJob != "ci" || got.ExemptJob != "private-names" ||
		got.RunGrace.String() != "10m0s" || got.StallAfter.String() != "30m0s" ||
		len(boot.MergeBotOwnCIRepos) != 1 || boot.MergeBotOwnCIRepos[0] != repo {
		t.Fatalf("Legion staging settings = %+v, opt-in = %v", got, boot.MergeBotOwnCIRepos)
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
