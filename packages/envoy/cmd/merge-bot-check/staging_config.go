package main

import (
	"fmt"
	"path"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/runner"
)

// stagingConfig names the Actions workflow, jobs and steps of the runs a check reads: the JSON
// file of --actions-config, and the "actions" a record keeps. The merge bot reads each of these
// names as its own constant, so a setting may only repeat the bot's name (botNameFaults).
type stagingConfig struct {
	Workflow          string   `json:"workflow"`
	VerdictJob        string   `json:"verdictJob,omitempty"`
	SingleJob         string   `json:"singleJob,omitempty"`
	SkippedJobs       []string `json:"skippedJobs,omitempty"`
	ExemptJob         string   `json:"exemptJob,omitempty"`
	FailedTargetsStep string   `json:"failedTargetsStep,omitempty"`
	BuildStep         string   `json:"buildStep,omitempty"`
	SetupSteps        []string `json:"setupSteps,omitempty"`
	SingleSetupSteps  []string `json:"singleSetupSteps,omitempty"`
}

// StagingCIIndex is the index of the single job, alone or with every skipped job, as the merge
// bot reads the layout (mergebot.StagingCIIndex), or -1 for any other layout and for settings
// that name no single job.
func (c stagingConfig) StagingCIIndex(jobs []mergebot.RunJob) int {
	if c.SingleJob == "" {
		return -1
	}
	return mergebot.StagingCIIndex(jobs)
}

// SingleLayoutJob reports whether name is a job that a run may list only in the single-job layout.
func (c stagingConfig) SingleLayoutJob(name string) bool {
	return name != "" && name != c.VerdictJob && (name == c.SingleJob || slices.Contains(c.SkippedJobs, name))
}

// botNameFaults names each setting of c that differs from the name the merge bot reads: its
// workflow (mergebotgithub.CIWorkflow), its verdict and single jobs (mergebot.CIOKCheck and
// mergebot.CICheck), the jobs its layout read takes as skipped beside the single job
// (mergebot.StagingCIIndex), its failed-targets and build steps (mergebot.FailedTargetsStep and
// runner.BazelBuildStep) and its setup steps (mergebot.StagingSetupStep and
// OneJobStagingSetupStep). The bot reads no exempt job. A setting left out names nothing.
func (c stagingConfig) botNameFaults() []string {
	var faults []string
	differs := func(key, got, want string) {
		if got != "" && got != want {
			faults = append(faults, fmt.Sprintf("%s %q is not the merge bot's %q", key, got, want))
		}
	}
	differs("workflow", c.Workflow, path.Base(mergebotgithub.CIWorkflow))
	differs("verdictJob", c.VerdictJob, mergebot.CIOKCheck)
	differs("singleJob", c.SingleJob, mergebot.CICheck)
	if len(c.SkippedJobs) > 0 && !botSkippedJobs(c.SkippedJobs) {
		faults = append(faults, fmt.Sprintf("skippedJobs %q are not the jobs the merge bot reads as skipped beside %q", c.SkippedJobs, mergebot.CICheck))
	}
	if c.ExemptJob != "" {
		faults = append(faults, fmt.Sprintf("exemptJob %q: the merge bot reads no exempt job", c.ExemptJob))
	}
	differs("failedTargetsStep", c.FailedTargetsStep, mergebot.FailedTargetsStep)
	differs("buildStep", c.BuildStep, runner.BazelBuildStep)
	for _, step := range c.SetupSteps {
		if !mergebot.StagingSetupStep(step) {
			faults = append(faults, fmt.Sprintf("setupSteps %q is not a step the merge bot reads as setup", step))
		}
	}
	for _, step := range c.SingleSetupSteps {
		if !mergebot.OneJobStagingSetupStep(step) {
			faults = append(faults, fmt.Sprintf("singleSetupSteps %q is not a step the merge bot reads as setup", step))
		}
	}
	return faults
}

// botSkippedJobs reports whether names are the jobs the merge bot reads as skipped beside its
// single job. The bot keeps those names to itself, so this asks its own layout read: a run of the
// single job beside each of names, all on one head and each skipped with no steps, is the
// single-job layout only when names are exactly the bot's skipped jobs.
func botSkippedJobs(names []string) bool {
	const head = "0000000000000000000000000000000000000001"
	jobs := []mergebot.RunJob{{Name: mergebot.CICheck, HeadSHA: head, Status: "completed", Conclusion: "success"}}
	for _, name := range names {
		jobs = append(jobs, mergebot.RunJob{Name: name, HeadSHA: head, Status: "completed", Conclusion: "skipped"})
	}
	return mergebot.StagingCIIndex(jobs) == 0
}

// failBotNames fails each recorded setting that differs from the merge bot's name, and reports
// whether one did: the record's runs are not runs the bot read.
func failBotNames(out *result, actions *stagingConfig) bool {
	if actions == nil {
		return false
	}
	faults := actions.botNameFaults()
	for _, fault := range faults {
		out.fail("the recorded Actions settings: %s", fault)
	}
	return len(faults) > 0
}
