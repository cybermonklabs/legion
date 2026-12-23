package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

type archivedBaseFile struct {
	mergebot.BaseRun
	Job  string                      `json:"job"`
	File *mergebot.FailedTargetsFile `json:"file"`
}

type baseFailureReader func(context.Context, string, mergebot.GroupRun) (mergebot.RunFailures, error)

func (c *apiClient) readRecordedBase(ctx context.Context, repo, sha string, refs []mergebot.BaseRun, read baseFailureReader) ([]archivedBaseFile, error) {
	var archives []archivedBaseFile
	for _, ref := range refs {
		if ref.Run <= 0 || ref.Attempt <= 0 || sha == "" {
			return nil, unavailableBase(ref)
		}
		run, err := c.pinnedWorkflowAttempt(ctx, repo, ref.Run, ref.Attempt)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", unavailableBase(ref), err)
		}
		if run.HeadSHA != sha {
			return nil, fmt.Errorf("%w: ran on %s, not base %s", unavailableBase(ref), run.HeadSHA, sha)
		}
		f, err := read(ctx, repo, mergebot.GroupRun{ID: ref.Run, Attempt: ref.Attempt, Completed: true, Conclusion: run.Conclusion})
		if err != nil {
			return nil, fmt.Errorf("%w: %v", unavailableBase(ref), err)
		}
		for _, file := range mergebot.BaseFilesOf(ref, f.Jobs) {
			archives = append(archives, archivedBaseFile{BaseRun: ref, Job: file.Job, File: file.File})
		}
	}
	return archives, nil
}

func unavailableBase(ref mergebot.BaseRun) error {
	return fmt.Errorf("cannot read recorded base run %d attempt %d", ref.Run, ref.Attempt)
}

func filesForRecordedBase(refs []mergebot.BaseRun, raw []archivedBaseFile) ([]mergebot.BaseFile, error) {
	var files []mergebot.BaseFile
	for _, ref := range refs {
		before := len(files)
		for _, archive := range raw {
			if archive.BaseRun == ref && archive.Job != "" && archive.File != nil && archive.File.Version == mergebot.FailedTargetsVersion &&
				!archive.File.TargetsOnly && len(archive.File.BazelOptions) > 0 &&
				mergebot.FindCause([]mergebot.FailedJob{{Evidence: mergebot.FailedTargetEvidence{File: archive.File}}}, nil).Unknown == "" {
				files = append(files, mergebot.BaseFile{Run: ref.Run, Attempt: ref.Attempt, Job: archive.Job, File: archive.File})
			}
		}
		if len(files) == before {
			return nil, unavailableBase(ref)
		}
	}
	return files, nil
}

// goalBaseFailures uses the goal collector's budgeted client and the shared
// failed-job rule. It only reads the named attempt's legs and artifacts.
func (c *apiClient) goalBaseFailures(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	jobs, err := pageList[runJob](ctx, c, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d/jobs", repo, run.ID, run.Attempt), "jobs")
	if err != nil {
		return mergebot.RunFailures{}, err
	}
	fetched := make([]delivery.FetchedJob, len(jobs))
	for i, job := range jobs {
		fetched[i] = job.fetched()
	}
	var byName map[string]artifact
	return mergebotgithub.RunFailuresOf(fetched, true, func() (map[string]bool, error) {
		artifacts, err := c.artifacts(ctx, repo, run.ID)
		if err != nil {
			return nil, err
		}
		byName = make(map[string]artifact, len(artifacts))
		names := make(map[string]bool, len(artifacts))
		for _, a := range artifacts {
			if names[a.Name] {
				byName[a.Name] = artifact{}
			} else {
				byName[a.Name] = a
			}
			names[a.Name] = true
		}
		return names, nil
	}, func(name string) (mergebot.FailedTargetEvidence, error) {
		a := byName[name]
		if a.ID <= 0 || name == runner.BazelBEPArtifact {
			// One-job BEP files have no whole-tree records and do not identify an attempt's leg.
			return mergebot.FailedTargetEvidence{}, nil
		}
		data, err := c.artifactFile(ctx, repo, a, mergebot.FailedTargetsName)
		if err != nil {
			return mergebot.FailedTargetEvidence{}, err
		}
		return mergebot.DecodeFailedTargets(data), nil
	})
}

// unmatchedRecordedBase reports a recorded attempt that could not be checked,
// including an artifact that has a different job or Bazel options.
func unmatchedRecordedBase(expected, compared []mergebot.BaseRun) error {
	for _, ref := range expected {
		if !slices.Contains(compared, ref) {
			return unavailableBase(ref)
		}
	}
	return nil
}

type goalBaseLeg struct {
	cause    mergebot.Cause
	mismatch map[string]bool
}

func goalReplayedBase(e runEvidence, refs []mergebot.BaseRun, archives []archivedBaseFile) (map[int64]goalBaseLeg, error) {
	base, err := filesForRecordedBase(refs, archives)
	if err != nil {
		return nil, err
	}
	legs := make(map[int64]goalBaseLeg)
	var compared []mergebot.BaseRun
	for _, job := range e.Jobs {
		file := e.FailedTargets[strconv.FormatInt(job.ID, 10)]
		if job.Name == mergebot.CIOKCheck || !cievidence.Conclusion(job.Conclusion).IsExactFailure() || file == nil {
			continue
		}
		cause := mergebot.FindStagingCause([]mergebot.FailedJob{{Name: job.Name, Evidence: mergebot.FailedTargetEvidence{File: file}}}, nil, base)
		leg := goalBaseLeg{cause: cause}
		for _, target := range file.Targets {
			if target.Status != "FAILED" || len(target.Records) == 0 ||
				slices.ContainsFunc(cause.Omitted, func(o mergebot.OmittedTarget) bool { return o.Label == target.Label }) {
				continue
			}
			if slices.ContainsFunc(base, func(b mergebot.BaseFile) bool {
				return b.Job == job.Name && slices.Equal(file.BazelOptions, b.File.BazelOptions) &&
					slices.ContainsFunc(b.File.Targets, func(bt mergebot.FailedTarget) bool { return bt.Label == target.Label })
			}) {
				if leg.mismatch == nil {
					leg.mismatch = make(map[string]bool)
				}
				leg.mismatch[target.Label] = true
			}
		}
		legs[job.ID] = leg
		compared = append(compared, cause.BaseRuns...)
	}
	return legs, unmatchedRecordedBase(refs, compared)
}

func goalNeedsMainRecord(legs map[int64]goalBaseLeg) bool {
	for _, leg := range legs {
		if leg.cause.Unknown != "" || !leg.cause.Complete {
			continue
		}
		for _, target := range leg.cause.Targets {
			if !leg.mismatch[target.Label] && len(target.Keys) != 0 {
				return true
			}
		}
	}
	return false
}
