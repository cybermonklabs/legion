package main

import (
	"log/slog"
	"maps"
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
	stagingWorkflow:                         TestMergeBotActionsSettings,
	stagingVerdict:                          TestMergeBotActionsSettings,
	stagingSingle:                           TestMergeBotActionsSettings,
	stagingExempt:                           TestMergeBotActionsSettings,
	stagingReport:                           TestMergeBotActionsSettings,
	stagingFailedTargetsStep:                TestMergeBotActionsSettings,
	stagingBuildStep:                        TestMergeBotActionsSettings,
	stagingSetupSteps:                       TestMergeBotActionsSettings,
	stagingSingleSetupSteps:                 TestMergeBotActionsSettings,
	ownCIWorkflow:                           TestMergeBotActionsSettings,
	ownCIJob:                                TestMergeBotActionsSettings,
	ownCIBuildStep:                          TestMergeBotActionsSettings,
	"DISPATCH_MERGE_BOT_STACKS":             TestMergeBotStacksSetting,
	"DISPATCH_MERGE_WINDOW_CI_GATE":         TestMergeWindowCIGateSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK":  TestMergeWindowApprovalCheckSetting,
	"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": TestMergeWindowApprovalCheckSetting,
	"DISPATCH_CLOSE_PULL_REQUESTS":          TestTheCloseSettingIsOffUnlessOn,
	"DISPATCH_MERGE_BOT_CI":                 retiredMergeBotCISetting,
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

func withMergeBotFixtureEnv(t testing.TB, overrides map[string]string) map[string]string {
	t.Helper()
	fixture := settingsFileValues(readSettingsFile(t, productionGitHubLoopsFile))
	for _, name := range []string{stagingWorkflow, stagingVerdict, stagingSingle, stagingExempt, stagingReport,
		stagingFailedTargetsStep, stagingBuildStep, stagingSetupSteps, stagingSingleSetupSteps,
		ownCIWorkflow, ownCIJob, ownCIBuildStep} {
		if _, set := overrides[name]; !set {
			overrides[name] = fixture[name]
		}
	}
	return overrides
}

func TestMergeBotActionsSettings(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
		"DISPATCH_MERGE_WINDOW_WORKER_URL": "https://worker.example",
		"DISPATCH_MERGE_BOT_MODES":         "acme/widgets=stage",
		"DISPATCH_MERGE_BOT_GROUP_SIZES":   "acme/widgets=4",
		stagingWorkflow:                    "groups.yml", stagingVerdict: "Final verdict", stagingSingle: "Test all",
		stagingExempt: "Release notes", stagingReport: "Send the report", stagingFailedTargetsStep: "Compare targets", stagingBuildStep: "Exercise group",
		stagingSetupSteps: `["Prepare runner, sandbox"]`, stagingSingleSetupSteps: `["Start runner"]`,
		ownCIWorkflow: "heads.yaml", ownCIJob: "Test head", ownCIBuildStep: "Exercise head",
	}
	boot := resolveWith(t, env)
	staging, own := boot.MergeBotStaging, boot.MergeBotOwnCI
	if staging.Workflow != "groups.yml" || staging.VerdictJob != "Final verdict" || staging.SingleJob != "Test all" ||
		staging.ExemptJob != "Release notes" || staging.ReportJob != "Send the report" ||
		staging.FailedTargetsStep != "Compare targets" || staging.BuildStep != "Exercise group" ||
		!staging.IsSetupStep("Prepare runner, sandbox", false) || !staging.IsSetupStep("Start runner", true) ||
		own.Workflow != "heads.yaml" || own.Job != "Test head" || own.BuildStep != "Exercise head" {
		t.Fatalf("read staging settings %+v and own CI settings %+v", staging, own)
	}
	for _, name := range []string{stagingWorkflow, ownCIWorkflow, ownCIJob, ownCIBuildStep} {
		t.Run("missing "+name, func(t *testing.T) {
			missing := maps.Clone(env)
			delete(missing, name)
			refusedWith(t, missing, name)
		})
	}
	t.Run("stage needs a verdict or single job", func(t *testing.T) {
		missing := maps.Clone(env)
		delete(missing, stagingVerdict)
		delete(missing, stagingSingle)
		refusedWith(t, missing, "needs a verdict job or a single job")
	})
	// An exempt job must complete and leave the workflow green; a failed report job alone lands
	// the staging. One name under both would land a run whose exempt job failed.
	t.Run("the report job cannot name the exempt job", func(t *testing.T) {
		same := maps.Clone(env)
		same[stagingReport] = same[stagingExempt]
		refusedWith(t, same, stagingReport+" cannot name the job "+stagingExempt+" names")
	})
	t.Run("print accepts no verdict or single job", func(t *testing.T) {
		printOnly := maps.Clone(env)
		delete(printOnly, stagingVerdict)
		delete(printOnly, stagingSingle)
		printOnly["DISPATCH_MERGE_BOT_MODES"] = "acme/widgets=print"
		resolveWith(t, printOnly)
	})
	env[stagingWorkflow] = "nested/groups.yml"
	if _, err := resolveBootConfig(bootEnvironment(env)); err == nil || !strings.Contains(err.Error(), stagingWorkflow) {
		t.Fatalf("invalid workflow returned %v, want a refusal naming %s", err, stagingWorkflow)
	}
}
