package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func untouchedCommand() subcommand {
	command := newSubcommand("untouched", "Checks a configured workflow's merge-group or staging push evidence. Every failed work job must have a failed-target file that explains it, and the group's change must reach none of its failed targets.\nEvidence: the run's attempt-1 jobs and steps, its configured aggregate job, the run's artifacts, each failed leg's failed-target file and the group's change, git diff from the comparison base to the tested commit.",
		collectUntouched, checkUntouched)
	command.flags = func(fs *flag.FlagSet, o *options) {
		actionsConfigFlag(fs, o)
		fs.Int64Var(&o.run, "run", 0, "the merge-group or staging workflow run id")
		fs.Int64Var(&o.self, "self", 0, "the configured aggregate job's check run id (job.check_run_id)")
		fs.StringVar(&o.base, "base", "", "the comparison base the run's targets job wrote to base.txt")
		fs.StringVar(&o.head, "head", "HEAD", "the tested commit")
		fs.BoolVar(&o.staging, "staging", false, "the run is the merge bot's staging push")
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if o.run <= 0 {
			return errors.New("--run is required")
		}
		if o.self <= 0 || o.base == "" {
			return errors.New("untouched requires --self and --base")
		}
		return nil
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		return validateReplayArguments(fs,
			replayArgument{"run", o.run > 0, "be a positive workflow run ID"},
			replayArgument{"self", o.self > 0, "be a positive check run ID"},
			replayArgument{"base", o.base != "", "name a comparison base"},
			replayArgument{"head", o.head != "", "name the tested commit"},
		)
	}
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*untouchedRecord)
		if o.fromFile != "" {
			return prepareUntouchedReplay(r, o, fs)
		}
		return nil
	}
	return command
}

func prepareUntouchedReplay(r *untouchedRecord, o options, fs *flag.FlagSet) error {
	if r.Repo == "" {
		r.Repo = o.repo
	}
	if err := replayRepo(r.Repo, o); err != nil {
		return err
	}
	if err := replayNumberSelector(&r.Run, o.run, fs, "run"); err != nil {
		return err
	}
	if err := replayNumberSelector(&r.Self, o.self, fs, "self"); err != nil {
		return err
	}
	if err := replayFlagSelector(&r.Change.Base, fs, "base"); err != nil {
		return err
	}
	if err := replayFlagSelector(&r.Change.Head, fs, "head"); err != nil {
		return err
	}
	if suppliedFlag(fs, "staging") {
		if r.Staging == nil {
			r.Staging = new(o.staging)
		} else if _, err := replaySelector(strconv.FormatBool(*r.Staging), strconv.FormatBool(o.staging), "--staging"); err != nil {
			return err
		}
	}
	var err error
	historicalWorkflow := r.HistoricalWorkflow
	if r.RunFacts == nil && suppliedFlag(fs, "actions-config") {
		historicalWorkflow, err = replaySelector(historicalWorkflow, o.actions.Workflow, "workflow in --actions-config")
		if err != nil {
			return err
		}
	}
	r.Actions, err = actionsForReplay(r.Actions, o.actions)
	if err == nil {
		r.HistoricalWorkflow = historicalWorkflow
	}
	return err
}

type untouchedRecord struct {
	Actions            *stagingConfig             `json:"actions,omitempty"`
	Repo               string                     `json:"repo"`
	Run                int64                      `json:"run"`
	RunFacts           *workflowRun               `json:"run_facts,omitempty"`
	HistoricalWorkflow string                     `json:"historical_workflow,omitempty"`
	Self               int64                      `json:"self"`
	Staging            *bool                      `json:"staging,omitempty"`
	Jobs               []runJob                   `json:"jobs"`
	Artifacts          []string                   `json:"artifacts"`
	FailedTargets      map[string]json.RawMessage `json:"failed_targets"`
	Change             groupChange                `json:"change"`
}

func (r *untouchedRecord) isStaging() bool {
	return r.Staging != nil && *r.Staging
}

type runJob struct {
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  *string   `json:"conclusion"`
	CheckRunURL string    `json:"check_run_url"`
	Steps       []runStep `json:"steps"`
}

type runStep struct {
	Name string `json:"name"`
	// Number is GitHub's step number. A gap in a job's numbers means a step is missing from the
	// record, which a step list alone cannot show.
	Number     int     `json:"number,omitempty"`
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

func (j runJob) fetched() delivery.FetchedJob {
	job := delivery.FetchedJob{CheckRunID: j.checkRunID(), Name: j.Name, Status: j.Status, Conclusion: j.Conclusion}
	for _, step := range j.Steps {
		job.Steps = append(job.Steps, delivery.FetchedStep{Name: step.Name, Status: step.Status, Conclusion: step.Conclusion})
	}
	return job
}

func collectUntouched(ctx context.Context, c *apiClient, o options, r *untouchedRecord) error {
	r.Actions = o.actions
	r.Repo, r.Run, r.Self, r.Staging = o.repo, o.run, o.self, new(o.staging)
	r.Change.Base, r.Change.Head = o.base, o.head
	if err := actionsEvidence(o.actions); err != nil {
		return err
	}
	r.RunFacts = new(workflowRun)
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1", o.repo, o.run), r.RunFacts); err != nil {
		return err
	}
	if err := untouchedRun(r, *o.actions); err != nil {
		return err
	}
	change, err := diffChange(checkoutDir(), o.base, o.head)
	if err != nil {
		return err
	}
	r.Change = change
	jobs, err := pageList[runJob](ctx, c, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", o.repo, o.run), "jobs")
	if err != nil {
		return err
	}
	r.Jobs = jobs
	if _, err := untouchedJobs(r, *o.actions); err != nil {
		return err
	}
	artifacts, err := c.artifacts(ctx, o.repo, o.run)
	if err != nil {
		return err
	}
	r.Artifacts = []string{}
	byName := make(map[string]artifact, len(artifacts))
	for _, a := range artifacts {
		r.Artifacts = append(r.Artifacts, a.Name)
		byName[a.Name] = a
	}
	slices.Sort(r.Artifacts)
	r.FailedTargets = map[string]json.RawMessage{}
	for _, j := range jobs {
		if j.checkRunID() == r.Self {
			continue
		}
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

func untouchedRun(r *untouchedRecord, actions stagingConfig) error {
	run := r.RunFacts
	if run.ID != r.Run || run.Attempt != 1 || run.Path != workflowPath(actions.Workflow) {
		return fmt.Errorf("run %d needs attempt 1 of %s, recorded run %d attempt %d of %q", r.Run, workflowPath(actions.Workflow), run.ID, run.Attempt, run.Path)
	}
	event := "merge_group"
	staging := r.isStaging()
	if staging {
		event = stagingEvent
	}
	if run.Event != event || staging && !stagingRef.MatchString(run.HeadBranch) {
		return fmt.Errorf("run %d event %q and branch %q do not identify its requested %s run", r.Run, run.Event, run.HeadBranch, event)
	}
	return nil
}

func untouchedJobs(r *untouchedRecord, actions stagingConfig) ([]delivery.FetchedJob, error) {
	if actions.VerdictJob == "" {
		return nil, errors.New("untouched needs verdictJob from --actions-config")
	}
	if len(r.Jobs) == 0 {
		return nil, fmt.Errorf("run %d's attempt-1 jobs enumerated nothing", r.Run)
	}
	var jobs []delivery.FetchedJob
	self := false
	for _, j := range r.Jobs {
		switch id := j.checkRunID(); {
		case id == r.Self && id > 0:
			if j.Name != actions.VerdictJob || self {
				return nil, fmt.Errorf("run %d check run %d is not uniquely the configured verdict job %q (job %q)", r.Run, id, actions.VerdictJob, j.Name)
			}
			self = true
		case j.Name == actions.VerdictJob:
			return nil, fmt.Errorf("run %d verdict job %q has check run %d, need %d", r.Run, j.Name, id, r.Self)
		default:
			jobs = append(jobs, j.fetched())
		}
	}
	if !self {
		return nil, fmt.Errorf("verdict job %q with check run %d is not among run %d's jobs", actions.VerdictJob, r.Self, r.Run)
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("run %d records no work jobs beside verdict job %q", r.Run, actions.VerdictJob)
	}
	return jobs, nil
}

func checkUntouched(r *untouchedRecord, o options) result {
	var out result
	actions, err := actionsForReplay(r.Actions, o.actions)
	if err == nil {
		err = actionsEvidence(actions)
	}
	if err != nil {
		out.unread("%v", err)
		return out
	}
	if failBotNames(&out, actions) {
		return out
	}
	if r.RunFacts != nil {
		if err := untouchedRun(r, *actions); err != nil {
			out.unread("%v", err)
			return out
		}
	} else if r.HistoricalWorkflow != actions.Workflow && o.actions == nil {
		out.unread("run %d has no recorded attempt-1 workflow facts; supply the historical --actions-config", r.Run)
		return out
	}
	jobs, err := untouchedJobs(r, *actions)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	if r.Change.Base == "" || len(r.Change.Files)+len(r.Change.Removed) == 0 {
		out.unread("the group's change from %q to %q lists no file", r.Change.Base, r.Change.Head)
		return out
	}
	if r.Artifacts == nil {
		out.unread("run %d records no artifact listing", r.Run)
		return out
	}
	failures, err := mergebotgithub.RunFailuresOf(jobs, r.isStaging(), func() (map[string]bool, error) {
		names := make(map[string]bool, len(r.Artifacts))
		for _, name := range r.Artifacts {
			names[name] = true
		}
		return names, nil
	}, func(name string) (mergebot.FailedTargetEvidence, error) {
		b, ok := r.FailedTargets[strings.TrimPrefix(name, mergebot.FailedTargetsArtifactPrefix)]
		if !ok {
			return mergebot.FailedTargetEvidence{}, fmt.Errorf("the run lists the artifact %s, and its failed-target file was not read", name)
		}
		return mergebot.DecodeFailedTargets(b), nil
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
		if !job.Evidence.Present() {
			explained = "not explained: it failed outside its verdict step, or uploaded no failed-target file"
		}
		out.summary = append(out.summary, fmt.Sprintf("failed job %s: %s", job.Name, explained))
	}
	for _, t := range cause.Targets {
		reached := "the group's change does not reach it"
		switch {
		case t.NoResult:
			reached = "its job has no result: its Bazel ended for a fault of the build service"
		case t.Unknown != "":
			reached = "it names no member: it failed to build " + t.Unknown
		case len(t.Members) > 0:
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
	case len(cause.NoResult) > 0 && verdict == mergebot.CauseRunsAgain:
		out.fail("failed job %s has no result: its Bazel ended for a fault of the build service, so the run goes again", strings.Join(cause.NoResult, ", "))
	case verdict == mergebot.CauseRunsAgain:
		out.fail("a job of the run was cancelled beside the failures, so the tests it held did not pass")
	default:
		out.fail("the group's change reaches a failed target")
	}
	return out
}
