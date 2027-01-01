package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// stagingConfig names the Actions workflow, jobs and steps of the runs a check reads: the JSON
// file of --actions-config, and the "actions" a record keeps. The merge bot reads these names as
// its own constants.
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
