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

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/runner"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

func stagingCommand() subcommand {
	command := newSubcommand("staging", `Checks GitHub Actions evidence for a merge bot staging push of the configured workflow at its expected SHA.
The run and its configured verdict job must pass. The configured single job runs alone or with every configured skipped job skipped. The actor and triggering actor must be the configured bot user (--bot-login and --bot-user-id).
Each build, test or run invocation must follow --shared-cache, whether the deployment's CI runs Bazel with a shared remote cache; a live read without the flag is judged under none. Under required, it must name a remote cache and enable native cache writes. Under none, it must name no remote cache. It must not disable cache reads or test result reuse. The record keeps the setting; a record without one was taken under required.
Evidence: GitHub's run, jobs and attempt number, and the canonical cache options for each Bazel invocation. When every configured skipped job skips and the single job succeeds, bazel-bep must contain a complete build in build.json and a complete test in bep.json. For the single job alone, the single-run check reads only bep.json. For a split run, it reads ordinary/bep.json or the empty-part marker in each leg's artifact.`,
		collectStaging, checkStaging)
	command.flags = func(fs *flag.FlagSet, o *options) {
		actionsConfigFlag(fs, o)
		fs.StringVar(&o.forbidJob, "forbid-job", "", "additional job that must be absent from a single staging run")
		fs.StringVar(&o.buildStep, "build-step", "", "exact work step for a historical staging window without a recorded work step")
		fs.Int64Var(&o.run, "run", 0, "staging workflow run id")
		fs.StringVar(&o.sha, "sha", "", "expected staging commit SHA")
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "read a window instead of one run: the pushes under refs/heads/<prefix> in GitHub's repository activity, such as "+conflicts.GitHubStagingRefs+"; refuses --run and --sha")
		fs.StringVar(&o.since, "since", "", "with --ref-prefix, the window's start, RFC 3339")
		fs.StringVar(&o.until, "until", "", "with --ref-prefix, the window's end, RFC 3339, after --since")
		botFlags(fs, o)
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
		if err := validBotActor(suppliedBot(*o)); err != nil {
			return err
		}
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
	command.prepare = func(data any, o options, _ *flag.FlagSet) error {
		r := data.(*stagingRecord)
		recordedRepo := r.Repo
		if r.Window != nil {
			recordedRepo = r.Window.Repo
		}
		if err := replayRepo(recordedRepo, o); err != nil {
			return err
		}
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

// stagingRef matches a ref the merge bot pushes a staging to: the branch prefix the operator
// gave the bot, then the staging's UUIDv7 and the push number. The prefix is a setting, so the
// pattern fixes only the bot's own two-level tail and requires at least one prefix segment.
var stagingRef = regexp.MustCompile(`^(?:[^/]+/)+` +
	`[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)

const stagingEvent = "push"

func botFlags(fs *flag.FlagSet, o *options) {
	fs.StringVar(&o.botLogin, "bot-login", "", "GitHub login the merge bot acts with")
	fs.Int64Var(&o.botUserID, "bot-user-id", 0, "GitHub user ID of that login")
}

func suppliedBot(o options) runActor { return runActor{Login: o.botLogin, ID: o.botUserID} }

func validBotActor(bot runActor) error {
	switch {
	case bot.Login == "" || strings.ContainsAny(bot.Login, " \t\r\n/\\"):
		return errors.New("--bot-login must name the GitHub login the merge bot acts with")
	case bot.ID <= 0:
		return errors.New("--bot-user-id must be the positive GitHub user ID of that login")
	}
	return nil
}

// replayBot gives the bot identity a replay judges by: the recorded one wins, a flag that names
// another value makes the replay unreadable, and a record taken before the checker recorded the
// identity takes it from the flags.
func replayBot(recorded *runActor, o options) (runActor, error) {
	supplied := suppliedBot(o)
	if recorded == nil || *recorded == (runActor{}) {
		if err := validBotActor(supplied); err != nil {
			return supplied, fmt.Errorf("the record holds no bot identity, so its replay needs --bot-login and --bot-user-id: %w", err)
		}
		return supplied, nil
	}
	if supplied.Login != "" && supplied.Login != recorded.Login {
		return *recorded, fmt.Errorf("--bot-login %q differs from the recorded bot login %q", supplied.Login, recorded.Login)
	}
	if supplied.ID != 0 && supplied.ID != recorded.ID {
		return *recorded, fmt.Errorf("--bot-user-id %d differs from the recorded bot user ID %d", supplied.ID, recorded.ID)
	}
	return *recorded, validBotActor(*recorded)
}

func checkBotActor(out *result, subject string, actor *runActor, want runActor) bool {
	switch {
	case actor == nil || actor.Login == "" || actor.ID <= 0:
		out.unread("%s is missing or unreadable", subject)
	case *actor != want:
		out.fail("%s is %s (%d), not %s (%d)", subject, actor.Login, actor.ID, want.Login, want.ID)
	default:
		return true
	}
	return false
}

const cacheArtifact = "bazel-bep-"

func stagingCIIndex(jobs []job, actions stagingConfig) int {
	runJobs := make([]mergebot.RunJob, len(jobs))
	for index, entry := range jobs {
		runJobs[index] = mergebot.RunJob{
			Name: entry.Name, HeadSHA: entry.HeadSHA, Status: entry.Status,
			Conclusion: entry.Conclusion, Steps: len(entry.Steps),
		}
	}
	return actions.StagingCIIndex(runJobs)
}

func runVerdictJob(jobs []job, actions stagingConfig) (string, bool) {
	if stagingCIIndex(jobs, actions) >= 0 {
		return actions.SingleJob, true
	}
	for _, j := range jobs {
		if actions.VerdictJob != "" && j.Name == actions.VerdictJob {
			return j.Name, false
		}
	}
	return "", false
}

func singleJobLayout(actions stagingConfig) string {
	if len(actions.SkippedJobs) == 0 {
		return actions.SingleJob
	}
	return fmt.Sprintf("%s alone or with %s skipped on its head", actions.SingleJob, strings.Join(actions.SkippedJobs, " and "))
}

func wrongStagingJob(name, forbid string, actions stagingConfig) bool {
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

func stagingCacheMatches(name string, nativeCI bool) bool {
	if nativeCI {
		return name == runner.BazelBEPArtifact
	}
	return strings.HasPrefix(name, cacheArtifact)
}

func collectStaging(ctx context.Context, c *apiClient, o options, r *stagingRecord) error {
	bot := suppliedBot(o)
	r.Actions, r.ForbidJob, r.Bot = o.actions, o.forbidJob, &bot
	if err := actionsEvidence(o.actions); err != nil {
		return err
	}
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
	_, nativeCI := runVerdictJob(r.Jobs, *o.actions)
	readCache := c.cacheEvidence
	if nativeCI && len(r.Jobs) > 1 {
		readCache = c.windowBEP
	}
	for _, a := range artifacts {
		if !stagingCacheMatches(a.Name, nativeCI) {
			continue
		}
		if _, duplicate := r.Caches[a.Name]; duplicate {
			return fmt.Errorf("run %d has multiple %s artifacts", o.run, a.Name)
		}
		evidence, err := readCache(ctx, o.repo, a)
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

func checkStagingBuildAndTest(out *result, run int64, evidence stagingCache) {
	invocations := evidence.Invocations
	switch {
	case evidence.EmptyPart || len(invocations) == 0 || invocations[0].Command != "build":
		out.unread("run %d's %s artifact holds no build invocation in %s", run, runner.BazelBEPArtifact, windowBuildFile)
	case len(invocations) == 1 || invocations[1].Command != "test":
		out.unread("run %d's %s artifact holds no test invocation in %s", run, runner.BazelBEPArtifact, runner.BazelBEPFile)
	case len(invocations) != 2 || !invocations[0].BEPComplete || !invocations[1].BEPComplete:
		out.unread("run %d's %s artifact has incomplete Bazel invocation evidence: expected exactly one complete build and one complete test", run, runner.BazelBEPArtifact)
	}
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
	if failBotNames(&out, actions) {
		return out
	}
	forbid, err := replaySelector(r.ForbidJob, o.forbidJob, "--forbid-job")
	if err != nil {
		out.unread("%v", err)
		return out
	}
	bot, err := replayBot(r.Bot, o)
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
	} else if cievidence.Conclusion(r.Run.Conclusion).Class() != cievidence.ClassPass {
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
	checkBotActor(&out, fmt.Sprintf("run %d actor", r.Run.ID), r.Run.Actor, bot)
	checkBotActor(&out, fmt.Sprintf("run %d triggering_actor", r.Run.ID), r.Run.TriggeringActor, bot)
	if !stagingRef.MatchString(r.Run.HeadBranch) {
		out.fail("head_branch %q is not a two-level staging ref", r.Run.HeadBranch)
	}
	if r.Run.HeadSHA == "" {
		out.unread("run %d head_sha is unreadable", r.Run.ID)
	} else if expected != "" && r.Run.HeadSHA != expected {
		out.fail("run head_sha %s differs from staging %s", r.Run.HeadSHA, expected)
	}
	present := make(map[string]job, len(r.Jobs))
	var nativeJob string
	for _, j := range r.Jobs {
		if _, duplicate := present[j.Name]; duplicate {
			out.unread("run has duplicate job %s", j.Name)
		}
		present[j.Name] = j
		if actions.SingleLayoutJob(j.Name) {
			nativeJob = j.Name
		}
		if wrongStagingJob(j.Name, forbid, *actions) {
			out.fail("job %s is not a job of the merge bot's push run", j.Name)
		}
	}
	verdict, nativeCI := runVerdictJob(r.Jobs, *actions)
	if verdict == "" {
		if actions.VerdictJob == "" || nativeJob != "" {
			out.fail("run %d must contain only the configured job %s", r.Run.ID, singleJobLayout(*actions))
		} else {
			out.fail("missing job %s", actions.VerdictJob)
		}
		return out
	}
	j := present[verdict]
	if j.HeadSHA != "" && j.HeadSHA != r.Run.HeadSHA {
		out.fail("job %s tests %s, not the run head %s", verdict, j.HeadSHA, r.Run.HeadSHA)
	}
	if j.Status != "completed" || j.Conclusion == "" {
		out.unread("required job %s (%d) is not completed with a conclusion", j.Name, j.ID)
	} else if cievidence.Conclusion(j.Conclusion).Class() != cievidence.ClassPass {
		out.fail("required job %s (%d) completed with %s, not success", j.Name, j.ID, j.Conclusion)
	} else if !nativeCI && nativeJob != "" {
		out.fail("job %s cannot appear with %s", nativeJob, verdict)
	}
	artifactKind := cacheArtifact
	if nativeCI {
		artifactKind = runner.BazelBEPArtifact
	}
	names := make([]string, 0, len(r.Caches))
	for name := range r.Caches {
		if stagingCacheMatches(name, nativeCI) {
			names = append(names, name)
		}
	}
	if nativeCI && len(names) == 0 {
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
		if nativeCI && len(r.Jobs) > 1 && cievidence.Conclusion(j.Conclusion) == cievidence.ConclusionSuccess {
			checkStagingBuildAndTest(&out, r.Run.ID, evidence)
		} else if nativeCI && len(r.Jobs) == 1 && (evidence.EmptyPart || len(evidence.Invocations) != 1 || !evidence.Invocations[0].BEPComplete) {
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
	if !nativeCI && len(names) > 0 && tested == 0 {
		out.unread("run %d's %s artifacts are all empty legs, so its native cache use is unread", r.Run.ID, cacheArtifact)
	}
	return out
}
