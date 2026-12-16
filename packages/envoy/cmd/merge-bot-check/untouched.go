package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// untouchedRecord is what ci-ok reads of its own run: the run's attempt-1 jobs and their steps, the
// run's artifact names, the failed-target file of each failed job that uploaded one, and the
// group's change from the comparison base to the tested commit.
type untouchedRecord struct {
	Repo    string   `json:"repo"`
	Run     int64    `json:"run"`
	Self    int64    `json:"self"`
	Staging bool     `json:"staging"`
	Jobs    []runJob `json:"jobs"`
	// Artifacts holds the name of every artifact of the run.
	Artifacts []string `json:"artifacts"`
	// FailedTargets holds the failed-target file of each failed job whose run holds its artifact,
	// keyed by the job's check run id.
	FailedTargets map[string]json.RawMessage `json:"failed_targets"`
	Change        groupChange                `json:"change"`
}

type runJob struct {
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  *string   `json:"conclusion"`
	CheckRunURL string    `json:"check_run_url"`
	Steps       []runStep `json:"steps"`
}

type runStep struct {
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
}

// groupChange is the group's whole change, `git diff --no-renames --name-status` from Base to
// Head: Files each path the change leaves a file at, Added those where no file was before, and
// Removed each path it takes a file away from (mergebot.MemberChange).
type groupChange struct {
	Base    string   `json:"base"`
	Head    string   `json:"head"`
	Files   []string `json:"files"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

func (j runJob) checkRunID() int64 {
	id, err := strconv.ParseInt(j.CheckRunURL[strings.LastIndex(j.CheckRunURL, "/")+1:], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func collectUntouched(ctx context.Context, c *apiClient, o options, r *untouchedRecord) error {
	r.Repo, r.Run, r.Self, r.Staging = o.repo, o.run, o.self, o.staging
	// Under `bazel run` the working directory is the binary's runfiles, and the checkout is
	// BUILD_WORKSPACE_DIRECTORY.
	dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	if dir == "" {
		dir = "."
	}
	change, err := diffChange(dir, o.base, o.head)
	if err != nil {
		return err
	}
	r.Change = change
	jobs, err := pageList[runJob](ctx, c, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", o.repo, o.run), "jobs")
	if err != nil {
		return err
	}
	r.Jobs = jobs
	artifacts, err := c.artifacts(ctx, o.repo, o.run)
	if err != nil {
		return err
	}
	byName := make(map[string]artifact, len(artifacts))
	for _, a := range artifacts {
		r.Artifacts = append(r.Artifacts, a.Name)
		byName[a.Name] = a
	}
	slices.Sort(r.Artifacts)
	r.FailedTargets = map[string]json.RawMessage{}
	for _, j := range jobs {
		if j.Conclusion == nil || !cievidence.Conclusion(*j.Conclusion).IsExactFailure() {
			continue
		}
		id := strconv.FormatInt(j.checkRunID(), 10)
		a, ok := byName[mergebot.FailedTargetsArtifactPrefix+id]
		if !ok {
			continue
		}
		b, err := c.artifactFile(ctx, o.repo, a, mergebot.FailedTargetsName)
		if err != nil {
			return fmt.Errorf("job %s: %w", j.Name, err)
		}
		if !json.Valid(b) {
			return fmt.Errorf("job %s: its failed-target file is not JSON", j.Name)
		}
		r.FailedTargets[id] = b
	}
	return nil
}

// diffChange is the change from base to head in the repository at dir.
func diffChange(dir, base, head string) (groupChange, error) {
	change := groupChange{Base: base, Head: head}
	out, err := exec.Command("git", "-C", dir, "diff", "--no-renames", "--name-status", "-z", base, head, "--").Output()
	if err != nil {
		return change, fmt.Errorf("git diff %s %s: %w", base, head, err)
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return change, nil
	}
	if len(fields)%2 != 0 {
		return change, fmt.Errorf("git diff %s %s printed %d fields, not status and path pairs", base, head, len(fields))
	}
	for i := 0; i < len(fields); i += 2 {
		status, path := fields[i], fields[i+1]
		switch status {
		case "A":
			change.Files = append(change.Files, path)
			change.Added = append(change.Added, path)
		case "M", "T":
			change.Files = append(change.Files, path)
		case "D":
			change.Removed = append(change.Removed, path)
		default:
			return change, fmt.Errorf("git diff %s %s: status %q of %s is none of A, M, T or D", base, head, status, path)
		}
	}
	return change, nil
}

func checkUntouched(r *untouchedRecord, _ options) result {
	var out result
	if len(r.Jobs) == 0 {
		out.unread("run %d's attempt-1 jobs enumerated nothing", r.Run)
		return out
	}
	if r.Change.Base == "" || len(r.Change.Files)+len(r.Change.Removed) == 0 {
		out.unread("the group's change from %q to %q lists no file", r.Change.Base, r.Change.Head)
		return out
	}
	var jobs []delivery.FetchedJob
	self := false
	for _, j := range r.Jobs {
		id := j.checkRunID()
		if id == r.Self {
			self = true
			continue
		}
		job := delivery.FetchedJob{CheckRunID: id, Name: j.Name, Status: j.Status, Conclusion: j.Conclusion}
		for _, s := range j.Steps {
			job.Steps = append(job.Steps, delivery.FetchedStep{Name: s.Name, Status: s.Status, Conclusion: s.Conclusion})
		}
		jobs = append(jobs, job)
	}
	if !self {
		out.unread("ci-ok's own job, check run %d, is not among run %d's jobs", r.Self, r.Run)
		return out
	}
	failures, err := mergebotgithub.RunFailuresOf(jobs, r.Staging, func() (map[string]bool, error) {
		names := make(map[string]bool, len(r.Artifacts))
		for _, name := range r.Artifacts {
			names[name] = true
		}
		return names, nil
	}, func(name string) ([]byte, error) {
		b, ok := r.FailedTargets[strings.TrimPrefix(name, mergebot.FailedTargetsArtifactPrefix)]
		if !ok {
			return nil, fmt.Errorf("the run lists the artifact %s, and its failed-target file was not read", name)
		}
		return b, nil
	})
	if err != nil {
		out.unread("%v", err)
		return out
	}
	cause := mergebot.FindCause(failures.Jobs, []mergebot.MemberChange{{Files: r.Change.Files, Added: r.Change.Added, Removed: r.Change.Removed}})
	cause.Cancelled = failures.Cancelled
	verdict, _ := cause.Verdict()
	for _, job := range failures.Jobs {
		explained := "explained by its failed-target file"
		if job.TargetsFile == nil {
			explained = "not explained: it failed outside its verdict step, or uploaded no failed-target file"
		}
		out.summary = append(out.summary, fmt.Sprintf("failed job %s: %s", job.Name, explained))
	}
	for _, t := range cause.Targets {
		reached := "the group's change does not reach it"
		if len(t.Members) > 0 {
			reached = "the group's change reaches it"
		}
		out.summary = append(out.summary, fmt.Sprintf("failed target %s (%s): %s", t.Label, t.Status, reached))
	}
	switch {
	case verdict == mergebot.CauseLands:
		out.summary = append(out.summary, fmt.Sprintf("every failed target of run %d is one the group's change from %s does not reach, and every failed job is a test leg its file explains", r.Run, r.Change.Base))
	case cause.Unknown != "":
		out.fail("the failures' cause is unknown: %s", cause.Unknown)
	case !cause.Complete:
		out.fail("a failed-target file is incomplete, so it cannot show that every other target passed")
	case verdict == mergebot.CauseRunsAgain:
		out.fail("a job of the run was cancelled beside the failures, so the tests it held did not pass")
	default:
		out.fail("the group's change reaches a failed target")
	}
	return out
}
