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

type untouchedRecord struct {
	Repo    string `json:"repo"`
	Run     int64  `json:"run"`
	Self    int64  `json:"self"`
	Staging bool   `json:"staging"`
	attemptEvidence
	Change groupChange `json:"change"`
}

// attemptEvidence is what untouched and entries read of one run's attempt 1: its jobs, the names
// of its artifacts and the failed-target file of each job that failed, keyed by the job's check run id.
type attemptEvidence struct {
	Jobs          []runJob                   `json:"jobs"`
	Artifacts     []string                   `json:"artifacts"`
	FailedTargets map[string]json.RawMessage `json:"failed_targets"`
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
	change, err := diffChange(workspaceDir(), o.base, o.head)
	if err != nil {
		return err
	}
	r.Change = change
	r.attemptEvidence, err = readAttemptEvidence(ctx, c, o.repo, o.run)
	return err
}

// workspaceDir is the checkout: under `bazel run` the working directory is the binary's runfiles,
// and the checkout is BUILD_WORKSPACE_DIRECTORY.
func workspaceDir() string {
	if dir := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); dir != "" {
		return dir
	}
	return "."
}

func attemptJobs(ctx context.Context, c *apiClient, repo string, run int64) ([]runJob, error) {
	return pageList[runJob](ctx, c, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", repo, run), "jobs")
}

func readAttemptEvidence(ctx context.Context, c *apiClient, repo string, run int64) (attemptEvidence, error) {
	jobs, err := attemptJobs(ctx, c, repo, run)
	if err != nil {
		return attemptEvidence{}, err
	}
	return attemptEvidenceOf(ctx, c, repo, run, jobs)
}

// attemptEvidenceOf reads, beside run's jobs, its artifacts' names and each exactly failed job's
// failed-target file.
func attemptEvidenceOf(ctx context.Context, c *apiClient, repo string, run int64, jobs []runJob) (attemptEvidence, error) {
	e := attemptEvidence{Jobs: jobs, FailedTargets: map[string]json.RawMessage{}}
	artifacts, err := c.artifacts(ctx, repo, run)
	if err != nil {
		return e, err
	}
	byName := make(map[string]artifact, len(artifacts))
	for _, a := range artifacts {
		e.Artifacts = append(e.Artifacts, a.Name)
		byName[a.Name] = a
	}
	slices.Sort(e.Artifacts)
	for _, j := range jobs {
		if j.Conclusion == nil || !cievidence.Conclusion(*j.Conclusion).IsExactFailure() {
			continue
		}
		id := strconv.FormatInt(j.checkRunID(), 10)
		a, ok := byName[mergebot.FailedTargetsArtifactPrefix+id]
		if !ok {
			continue
		}
		b, err := c.artifactFile(ctx, repo, a, mergebot.FailedTargetsName)
		if err != nil {
			return e, fmt.Errorf("job %s: %w", j.Name, err)
		}
		if !json.Valid(b) {
			return e, fmt.Errorf("job %s: its failed-target file is not JSON", j.Name)
		}
		e.FailedTargets[id] = b
	}
	return e, nil
}

// failures is mergebotgithub.RunFailuresOf over e's jobs, leaving out the job whose check run id
// is self and the entries job (entriesJobName), which runs after ci-ok and decides nothing. seen
// says whether a job of the run had the id self.
func (e attemptEvidence) failures(self int64, staging bool) (failures mergebot.RunFailures, seen bool, err error) {
	var jobs []delivery.FetchedJob
	for _, j := range e.Jobs {
		id := j.checkRunID()
		if self != 0 && id == self {
			seen = true
			continue
		}
		if j.Name == entriesJobName {
			continue
		}
		job := delivery.FetchedJob{CheckRunID: id, Name: j.Name, Status: j.Status, Conclusion: j.Conclusion}
		for _, s := range j.Steps {
			job.Steps = append(job.Steps, delivery.FetchedStep{Name: s.Name, Status: s.Status, Conclusion: s.Conclusion})
		}
		jobs = append(jobs, job)
	}
	failures, err = mergebotgithub.RunFailuresOf(jobs, staging, func() (map[string]bool, error) {
		names := make(map[string]bool, len(e.Artifacts))
		for _, name := range e.Artifacts {
			names[name] = true
		}
		return names, nil
	}, func(name string) ([]byte, error) {
		b, ok := e.FailedTargets[strings.TrimPrefix(name, mergebot.FailedTargetsArtifactPrefix)]
		if !ok {
			return nil, fmt.Errorf("the run lists the artifact %s, and its failed-target file was not read", name)
		}
		return b, nil
	})
	return failures, seen, err
}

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
	failures, self, err := r.failures(r.Self, r.Staging)
	if !self {
		out.unread("ci-ok's own job, check run %d, is not among run %d's jobs", r.Self, r.Run)
		return out
	}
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
