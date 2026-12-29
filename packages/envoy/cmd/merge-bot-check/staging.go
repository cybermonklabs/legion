package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

func stagingCommand() subcommand {
	command := newSubcommand("staging", `Checks GitHub Actions evidence for a merge bot staging push of the configured workflow at its expected SHA.
The run and its configured verdict job must pass. The actor and triggering actor must be the bot user of App 5341240.
A run lists the single job and, at most once, the job reportJob names, and no other job. The report job publishes the run's results and tests nothing of the group: a run that failed in that job alone lands the staging, as the bot judges it, and a staging recorded passed, or any verdict but lands, for such a run fails the check. A failure of any other job keeps the staging red.
Each build, test or run invocation must name a remote cache and enable native cache writes. It must not disable cache reads or test result reuse.
Evidence: GitHub's run, jobs and attempt number, and the canonical cache options for each Bazel invocation. For a one-job run, the check reads the complete invocation from root bep.json in bazel-bep. For a split run, it reads ordinary/bep.json or the empty-part marker in each leg's artifact.`,
		collectStaging, checkStaging)
	command.flags = func(fs *flag.FlagSet, o *options) {
		actionsConfigFlag(fs, o)
		fs.StringVar(&o.forbidJob, "forbid-job", "", "additional job that must be absent from a single staging run")
		fs.StringVar(&o.buildStep, "build-step", "", "exact work step for a historical staging window without a recorded work step")
		fs.Int64Var(&o.run, "run", 0, "staging workflow run id")
		fs.StringVar(&o.sha, "sha", "", "expected staging commit SHA")
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "read a window instead of one run: the pushes under refs/heads/<prefix> in GitHub's repository activity, such as automation/merge-bot/; refuses --run and --sha")
		fs.StringVar(&o.since, "since", "", "with --ref-prefix, the window's start, RFC 3339")
		fs.StringVar(&o.until, "until", "", "with --ref-prefix, the window's end, RFC 3339, after --since")
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if o.refPrefix == "" {
			if o.run <= 0 {
				return errors.New("--run is required")
			}
			return nil
		}
		since, sinceErr := time.Parse(time.RFC3339, o.since)
		until, untilErr := time.Parse(time.RFC3339, o.until)
		if o.run != 0 || o.sha != "" {
			return errors.New("--ref-prefix reads a window and refuses --run and --sha")
		}
		if sinceErr != nil || untilErr != nil || !since.Before(until) {
			return errors.New("--ref-prefix needs --since before --until, each RFC 3339")
		}
		if !strings.HasSuffix(o.refPrefix, "/") {
			return errors.New("--ref-prefix must end in /, so it names no ref of another prefix")
		}
		return nil
	}
	command.prepare = func(data any, o options, _ *flag.FlagSet) error {
		r := data.(*stagingRecord)
		var err error
		if r.Window != nil {
			r.Window.Actions, err = actionsForReplay(r.Window.Actions, o.actions)
			if err == nil {
				r.Window.BuildStep, err = stagingWindowStep(r.Window.Actions, r.Window.BuildStep, o.buildStep)
			}
			return err
		}
		r.Actions, err = actionsForReplay(r.Actions, o.actions)
		if err == nil {
			r.ForbidJob, err = replaySelector(r.ForbidJob, o.forbidJob, "--forbid-job")
		}
		return err
	}
	return command
}

var stagingRef = regexp.MustCompile(`^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)

const stagingEvent = "push"

var stagingBot = runActor{Login: "legion-implementer[bot]", ID: 343353655}

func checkBotActor(out *result, subject string, actor *runActor) bool {
	switch {
	case actor == nil || actor.Login == "" || actor.ID <= 0:
		out.unread("%s is missing or unreadable", subject)
	case *actor != stagingBot:
		out.fail("%s is %s (%d), not %s (%d)", subject, actor.Login, actor.ID, stagingBot.Login, stagingBot.ID)
	default:
		return true
	}
	return false
}

const cacheArtifact = "bazel-bep-"

func jobName(j job) string { return j.Name }

// runVerdictJob names the job that gives the run's verdict: the configured single job of a one-job
// run (mergebot.SingleJobRun), which other jobs can run beside, or else the configured verdict job.
func runVerdictJob(jobs []job, actions mergebot.StagingConfig) (string, bool) {
	if mergebot.SingleJobRun(actions, jobs, jobName) {
		return actions.SingleJob, true
	}
	for _, j := range jobs {
		if actions.VerdictJob != "" && j.Name == actions.VerdictJob {
			return j.Name, false
		}
	}
	return "", false
}

// reportJobsNamed counts the jobs of a run that GitHub lists under name. A name two jobs carry
// names no publisher: one of them may run tests of the group, and nothing tells them apart.
func reportJobsNamed(jobs []job, name string) int {
	if name == "" {
		return 0
	}
	n := 0
	for _, j := range jobs {
		if j.Name == name {
			n++
		}
	}
	return n
}

// reportOnlyFailure reports whether the configured report job is the only job of the run that did
// not pass. GitHub takes a run's conclusion from every job, so such a run concluded failure while
// the group's own tests passed, and the bot lands the staging on them
// (mergebot.StagingConfig.failedOnlyInReport). The verdict job's own conclusion is read beside
// this, so a report job that stands beside a failed verdict job gives no exception here.
func reportOnlyFailure(jobs []job, actions mergebot.StagingConfig) bool {
	if actions.ReportJob == "" {
		return false
	}
	report := false
	if reportJobsNamed(jobs, actions.ReportJob) != 1 {
		return false
	}
	for _, j := range jobs {
		passed := j.Status == "completed"
		if passed {
			switch cievidence.Conclusion(j.Conclusion).Class() {
			case cievidence.ClassPass, cievidence.ClassNoResult:
			default:
				passed = false
			}
		}
		switch {
		case passed:
		case j.Name == actions.ReportJob && j.Status == "completed" && j.Conclusion != "":
			report = true
		default:
			return false
		}
	}
	return report
}

// extraStagingJobs names the jobs of a one-job staging run that are neither the single job nor the
// one configured report job. A staging run lists no such job. GitHub lists the report job even
// where its condition skips it, and a run lists it at most once.
func extraStagingJobs(jobs []job, actions mergebot.StagingConfig) []string {
	var extra []string
	reports := 0
	for _, j := range jobs {
		switch {
		case j.Name == actions.SingleJob:
		case actions.ReportJob != "" && j.Name == actions.ReportJob:
			if reports++; reports > 1 {
				extra = append(extra, j.Name)
			}
		default:
			extra = append(extra, j.Name)
		}
	}
	return extra
}

// checkStagingRunJobs fails for every job of a one-job staging run beside the single job and the
// configured report job.
func checkStagingRunJobs(out *result, id int64, jobs []job, actions mergebot.StagingConfig) {
	extra := extraStagingJobs(jobs, actions)
	if len(extra) == 0 {
		return
	}
	if actions.ReportJob == "" {
		out.fail("run %d lists the jobs %v beside %s; a staging run lists %s and no other job", id, extra, actions.SingleJob, actions.SingleJob)
		return
	}
	out.fail("run %d lists the jobs %v beside %s; a staging run lists %s, and may list %s, and no other job",
		id, extra, actions.SingleJob, actions.SingleJob, actions.ReportJob)
}

func wrongStagingJob(name, forbid string, actions mergebot.StagingConfig) bool {
	if forbid != "" && name == forbid {
		return true
	}
	base, decorated := strings.CutSuffix(name, " (dispatch)")
	if !decorated {
		base, decorated = strings.CutSuffix(name, " (staging)")
	}
	return decorated && name != actions.SingleJob && name != actions.VerdictJob && name != actions.ExemptJob &&
		(base == actions.VerdictJob || base == actions.ExemptJob)
}

func stagingCacheMatches(name string, singleJob bool) bool {
	if singleJob {
		return name == runner.BazelBEPArtifact
	}
	return strings.HasPrefix(name, cacheArtifact)
}

func collectStaging(ctx context.Context, c *apiClient, o options, r *stagingRecord) error {
	r.Actions, r.ForbidJob = o.actions, o.forbidJob
	if err := actionsEvidence(o.actions); err != nil {
		return err
	}
	if o.refPrefix != "" {
		r.Window = new(stagingWindowRecord)
		return collectStagingWindow(ctx, c, o, r.Window)
	}
	r.Repo = o.repo
	r.ExpectedSHA = o.sha
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1", o.repo, o.run), &r.Run); err != nil {
		return err
	}
	if r.Run.ID != o.run {
		return fmt.Errorf("attempt-1 response names run %d, need run %d", r.Run.ID, o.run)
	}
	if r.Run.Path != workflowPath(o.actions.Workflow) {
		return fmt.Errorf("run %d is of workflow %q, need %s", r.Run.ID, r.Run.Path, workflowPath(o.actions.Workflow))
	}
	if r.ExpectedSHA == "" {
		if r.Run.CreatedAt.IsZero() {
			return fmt.Errorf("run %d has no created_at for the staging lookup", o.run)
		}
		for _, day := range []time.Time{r.Run.CreatedAt.Add(-24 * time.Hour), r.Run.CreatedAt} {
			var rows stagingDay
			if err := c.dispatchGet(ctx, "staging", o.repo, day.UTC().Format(time.DateOnly), &rows); err != nil {
				return err
			}
			for _, s := range rows.Stagings {
				for _, push := range s.Pushes {
					if push.Run == o.run {
						if r.ExpectedSHA != "" && r.ExpectedSHA != s.SHA {
							return fmt.Errorf("run %d maps to several staging SHAs", o.run)
						}
						r.ExpectedSHA = s.SHA
					}
				}
			}
		}
		if r.ExpectedSHA == "" {
			return fmt.Errorf("staging whose pushes name run %d was not found", o.run)
		}
	}
	var err error
	r.Jobs, err = c.jobs(ctx, o.repo, o.run)
	if err != nil {
		return err
	}
	if len(r.Jobs) == 0 {
		return fmt.Errorf("run %d enumerated no attempt-1 jobs", o.run)
	}
	artifacts, err := c.artifacts(ctx, o.repo, o.run)
	if err != nil {
		return err
	}
	r.Caches = map[string]stagingCache{}
	_, singleJob := runVerdictJob(r.Jobs, *o.actions)
	for _, a := range artifacts {
		if !stagingCacheMatches(a.Name, singleJob) {
			continue
		}
		if _, duplicate := r.Caches[a.Name]; duplicate {
			return fmt.Errorf("run %d has multiple %s artifacts", o.run, a.Name)
		}
		evidence, err := c.cacheEvidence(ctx, o.repo, a)
		if err != nil {
			return err
		}
		r.Caches[a.Name] = evidence
	}
	var latest workflowRun
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d", o.repo, o.run), &latest); err != nil {
		return err
	}
	r.LatestAttempt = latest.Attempt
	return nil
}

func checkStaging(r *stagingRecord, o options) result {
	if r.Window != nil {
		return checkStagingWindow(r.Window, o)
	}
	var out result
	actions, err := actionsForReplay(r.Actions, o.actions)
	if err == nil {
		err = actionsEvidence(actions)
	}
	if err != nil {
		out.unread("%v", err)
		return out
	}
	forbid, err := replaySelector(r.ForbidJob, o.forbidJob, "--forbid-job")
	if err != nil {
		out.unread("%v", err)
		return out
	}
	if len(r.Jobs) == 0 {
		out.unread("run %d enumerated no attempt-1 jobs", r.Run.ID)
		return out
	}
	expected := r.ExpectedSHA
	if o.sha != "" {
		expected = o.sha
	}
	if expected == "" {
		out.unread("expected staging SHA is unreadable")
	}
	if r.Run.Attempt != 1 {
		out.unread("run %d is not attempt 1", r.Run.ID)
	}
	if r.Run.Status != "completed" || r.Run.Conclusion == "" {
		out.unread("run %d is not completed with a conclusion", r.Run.ID)
	} else if cievidence.Conclusion(r.Run.Conclusion).Class() != cievidence.ClassPass && !reportOnlyFailure(r.Jobs, *actions) {
		out.fail("run %d completed with %s, not success", r.Run.ID, r.Run.Conclusion)
	}
	if r.Run.Event != stagingEvent {
		out.fail("run %d event is %q, not %s", r.Run.ID, r.Run.Event, stagingEvent)
	}
	if r.Run.Path == "" {
		out.unread("run %d records no workflow path", r.Run.ID)
	} else if expected := workflowPath(actions.Workflow); r.Run.Path != expected {
		out.fail("run %d is of workflow %q, not %s", r.Run.ID, r.Run.Path, expected)
	}
	checkBotActor(&out, fmt.Sprintf("run %d actor", r.Run.ID), r.Run.Actor)
	checkBotActor(&out, fmt.Sprintf("run %d triggering_actor", r.Run.ID), r.Run.TriggeringActor)
	if !stagingRef.MatchString(r.Run.HeadBranch) {
		out.fail("head_branch %q is not a two-level staging ref", r.Run.HeadBranch)
	}
	if r.Run.HeadSHA == "" {
		out.unread("run %d head_sha is unreadable", r.Run.ID)
	} else if expected != "" && r.Run.HeadSHA != expected {
		out.fail("run head_sha %s differs from staging %s", r.Run.HeadSHA, expected)
	}
	present := make(map[string]job, len(r.Jobs))
	for _, j := range r.Jobs {
		if _, duplicate := present[j.Name]; duplicate {
			out.unread("run has duplicate job %s", j.Name)
		}
		present[j.Name] = j
		if wrongStagingJob(j.Name, forbid, *actions) {
			out.fail("job %s is not a job of the merge bot's push run", j.Name)
		}
	}
	verdict, singleJob := runVerdictJob(r.Jobs, *actions)
	if verdict == "" {
		if actions.VerdictJob == "" {
			out.fail("run %d does not list the configured job %s exactly once", r.Run.ID, actions.SingleJob)
		} else {
			out.fail("missing job %s", actions.VerdictJob)
		}
		return out
	}
	if singleJob {
		checkStagingRunJobs(&out, r.Run.ID, r.Jobs, *actions)
	}
	j := present[verdict]
	if j.Status != "completed" || j.Conclusion == "" {
		out.unread("required job %s (%d) is not completed with a conclusion", j.Name, j.ID)
	} else if cievidence.Conclusion(j.Conclusion).Class() != cievidence.ClassPass {
		out.fail("required job %s (%d) completed with %s, not success", j.Name, j.ID, j.Conclusion)
	}
	artifactKind := cacheArtifact
	if singleJob {
		artifactKind = runner.BazelBEPArtifact
	}
	names := make([]string, 0, len(r.Caches))
	for name := range r.Caches {
		if stagingCacheMatches(name, singleJob) {
			names = append(names, name)
		}
	}
	if singleJob && len(names) == 0 {
		out.unread("run %d uploaded no %s artifact, so its native cache use is unread", r.Run.ID, artifactKind)
	} else if len(names) == 0 {
		out.unread("run %d uploaded no %s<job>-<leg> artifact, so its native cache use is unread", r.Run.ID, cacheArtifact)
	}
	if r.LatestAttempt != 1 {
		out.unread("run %d's latest attempt is %d, so its %s artifacts may be a later attempt's", r.Run.ID, r.LatestAttempt, artifactKind)
	}
	sort.Strings(names)
	tested := 0
	for _, name := range names {
		evidence := r.Caches[name]
		identity := evidence.Identity
		if identity.RunID != r.Run.ID || r.Run.HeadSHA == "" || identity.HeadSHA != r.Run.HeadSHA {
			out.unread("artifact %s is not this run's: run %d head %q", name, identity.RunID, identity.HeadSHA)
		}
		if singleJob && (evidence.EmptyPart || len(evidence.Invocations) != 1 || !evidence.Invocations[0].BEPComplete) {
			out.unread("artifact %s has incomplete Bazel invocation evidence", name)
		}
		if evidence.EmptyPart && len(evidence.Invocations) == 0 {
			continue
		}
		tested++
		checkNativeCache(name, evidence.Invocations, &out)
	}
	if !singleJob && len(names) > 0 && tested == 0 {
		out.unread("run %d's %s artifacts are all empty legs, so its native cache use is unread", r.Run.ID, cacheArtifact)
	}
	return out
}
