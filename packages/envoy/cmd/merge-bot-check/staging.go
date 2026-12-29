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
	command := newSubcommand("staging", `Checks GitHub Actions evidence for a merge bot staging push of .github/workflows/ci.yaml at its expected SHA. This does not read the deployment's legion/full-suite status.
The run and its ci-ok job, or its sole ci job, must pass. The actor and triggering actor must be the bot user of App 5341240.
Each build, test or run invocation must follow --shared-cache, whether the deployment's CI runs Bazel with a shared remote cache; a live read without the flag is judged under none. Under required, it must name a remote cache and enable native cache writes. Under none, it must name no remote cache. It must not disable cache reads or test result reuse. The record keeps the setting; a record without one was taken under required.
Evidence: GitHub's run, jobs and attempt number, and the canonical cache options for each Bazel invocation. For a one-job run, the check reads the complete invocation from root bep.json in bazel-bep. For a split run, it reads ordinary/bep.json or the empty-part marker in each leg's artifact.`,
		collectStaging, checkStaging)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.Int64Var(&o.run, "run", 0, "staging workflow run id")
		fs.StringVar(&o.sha, "sha", "", "expected staging commit SHA")
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "read a window instead of one run: the pushes under refs/heads/<prefix> in GitHub's repository activity, such as automation/merge-bot/; refuses --run and --sha")
		fs.StringVar(&o.since, "since", "", "with --ref-prefix, the window's start, RFC 3339")
		fs.StringVar(&o.until, "until", "", "with --ref-prefix, the window's end, RFC 3339, after --since")
		fs.Func("shared-cache", "required or none: whether the deployment's CI runs Bazel with a shared remote cache; a live read without it uses none", func(value string) error {
			if err := checkSharedCacheFlag(value); err != nil {
				return err
			}
			o.sharedCache = value
			return nil
		})
	}
	command.args = func(o *options) error {
		if o.sharedCache != "" && o.fromFile != "" {
			return errors.New("--shared-cache applies to a live run, not to --from-file: the record names its own shared cache setting")
		}
		return nil
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if o.sharedCache == "" {
			o.sharedCache = sharedCacheNone
		}
		if o.refPrefix == "" {
			if o.run <= 0 {
				return errors.New("--run is required")
			}
			return checkSharedCacheFlag(o.sharedCache)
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
		return checkSharedCacheFlag(o.sharedCache)
	}
	return command
}

var stagingRef = regexp.MustCompile(`^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)

const (
	stagingWorkflow = ".github/workflows/ci.yaml"
	stagingEvent    = "push"
)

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

func runVerdictJob(jobs []job) string {
	for _, j := range jobs {
		if j.Name == mergebot.CIOKCheck {
			return mergebot.VerdictJobName(true, false)
		}
	}
	return mergebot.VerdictJobName(false, len(jobs) == 1 && jobs[0].Name == mergebot.CICheck)
}

func stagingCacheMatches(name string, singleJob bool) bool {
	if singleJob {
		return name == runner.BazelBEPArtifact
	}
	return strings.HasPrefix(name, cacheArtifact)
}

func collectStaging(ctx context.Context, c *apiClient, o options, r *stagingRecord) error {
	if o.refPrefix != "" {
		r.Window = new(stagingWindowRecord)
		return collectStagingWindow(ctx, c, o, r.Window)
	}
	r.Repo = o.repo
	r.SharedCache = o.sharedCache
	r.ExpectedSHA = o.sha
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1", o.repo, o.run), &r.Run); err != nil {
		return err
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
	singleJob := runVerdictJob(r.Jobs) == mergebot.CICheck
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
		return checkStagingWindow(r.Window)
	}
	var out result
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
	} else if cievidence.Conclusion(r.Run.Conclusion).Class() != cievidence.ClassPass {
		out.fail("run %d completed with %s, not success", r.Run.ID, r.Run.Conclusion)
	}
	if r.Run.Event != stagingEvent {
		out.fail("run %d event is %q, not %s", r.Run.ID, r.Run.Event, stagingEvent)
	}
	if r.Run.Path != stagingWorkflow {
		out.fail("run %d is of workflow %q, not %s", r.Run.ID, r.Run.Path, stagingWorkflow)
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
		switch j.Name {
		case "pr-title", "ci-ok (dispatch)", "private-names (dispatch)", "ci-ok (staging)", "private-names (staging)":
			out.fail("job %s is not a job of the merge bot's push run", j.Name)
		}
	}
	verdict := runVerdictJob(r.Jobs)
	if verdict == "" {
		verdict = mergebot.CIOKCheck
	}
	j, ok := present[verdict]
	if !ok {
		out.fail("missing job %s", verdict)
	} else if j.Status != "completed" || j.Conclusion == "" {
		out.unread("required job %s (%d) is not completed with a conclusion", j.Name, j.ID)
	} else if cievidence.Conclusion(j.Conclusion).Class() != cievidence.ClassPass {
		out.fail("required job %s (%d) completed with %s, not success", j.Name, j.ID, j.Conclusion)
	}
	singleJob := verdict == mergebot.CICheck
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
	required, known := recordedSharedCache(&out, r.SharedCache)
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
		if known {
			checkNativeCache(name, evidence.Invocations, required, &out)
		}
	}
	if !singleJob && len(names) > 0 && tested == 0 {
		out.unread("run %d's %s artifacts are all empty legs, so its native cache use is unread", r.Run.ID, cacheArtifact)
	}
	return out
}
