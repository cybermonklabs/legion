package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

func stagingCommand() subcommand {
	command := newSubcommand("staging", `Checks GitHub Actions evidence for a merge bot staging push of the configured workflow at its expected SHA.
The staging passes by the checks of its list at its commit (INFRA-7964 spec R21), as the merge bot judges a GitHub-tested staging: the list is --staging-check, or else the checks the default branch's rules require, less merge-window, Legion merge order, Dispatch and Legion verification, and less merge-bot unless the rules also take it from an App other than the merge bot's. Each listed check is found by name and by the App the rules take it from, with the newest status of the name beside its runs; each must pass, and one must end with success. A check that failed or ended with no result fails the staging. A check that is absent, still runs or has no conclusion is one the bot waits for, until twice --check-wait (the bot's DISPATCH_MERGE_BOT_CHECK_WAIT, default 10m) after the run completed: read before that end it is unknown, and after it it fails the staging with no result. A single run counts the GitHub Actions checks of its run's branch, and for a later push of its staging another App's check or a status is unknown. The run's own conclusion and its verdict job's do not decide: its jobs name the layout its evidence follows. In a window (--ref-prefix, which refuses --check-wait), the verdict the bot's journal records for each staging that a run gives must agree with the same reading at the commit of the run the staging ended on, of that run's push, as the checks stood at the journal's time of the verdict, under the rules in force then (by the repository's rulesets and their history); the bot gives a verdict only once it waits for no listed check. Each push that another push of its staging followed is judged by its cancel at the time the bot gave it up: start once the start grace ended with no listed check running, a workflow end or a job by GitHub's run and its jobs, a failed read or a listed check that still waited only after the bot's wait for the listed checks (unknown while the journal records no check wait), and runs_again only from a red run: a failed listed check, whatever other check still runs, or a job's time limit while no listed check waited. The configured single job runs alone or with every configured skipped job skipped. The actor and triggering actor must be the configured bot user (--bot-login and --bot-user-id).
Each build, test or run invocation must follow --shared-cache, whether the deployment's CI runs Bazel with a shared remote cache; a live read without the flag is judged under none. Under required, it must name a remote cache and enable native cache writes. Under none, it must name no remote cache. It must not disable cache reads or test result reuse. The record keeps the setting; a record without one was taken under required.
Evidence: GitHub's run, jobs and attempt number, the canonical cache options for each Bazel invocation, the default branch's rules, and the check runs, statuses and GitHub Actions runs at the staging commit, with the time that read began. When every configured skipped job skips and the single job succeeds, bazel-bep must contain a complete build in build.json and a complete test in bep.json. For the single job alone, the single-run check reads only bep.json. For a split run, it reads ordinary/bep.json or the empty-part marker in each leg's artifact.`,
		collectStaging, checkStaging)
	command.flags = func(fs *flag.FlagSet, o *options) {
		actionsConfigFlag(fs, o)
		fs.StringVar(&o.forbidJob, "forbid-job", "", "additional job that must be absent from a single staging run")
		fs.StringVar(&o.buildStep, "build-step", "", "exact work step for a historical staging window without a recorded work step")
		fs.Int64Var(&o.run, "run", 0, "staging workflow run id")
		fs.StringVar(&o.sha, "sha", "", "expected staging commit SHA")
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "read a window of pushes under refs/heads/<prefix> in GitHub's repository activity, such as staging/ (refuses --run and --sha)")
		fs.StringVar(&o.since, "since", "", "with --ref-prefix, the window's start, RFC 3339")
		fs.StringVar(&o.until, "until", "", "with --ref-prefix, the window's end, RFC 3339, after --since")
		botFlags(fs, o)
		fs.Func("staging-check", "a check the deployment lists for a staging commit, in place of the checks the default branch's rules require (the repository's list in the bot's DISPATCH_MERGE_BOT_STAGING_CHECKS); give each once", func(value string) error {
			switch {
			case strings.TrimSpace(value) != value || value == "":
				return fmt.Errorf("--staging-check %q is blank or has spaces at an end", value)
			case dispatchPostsCheck(value):
				return fmt.Errorf("--staging-check %s: Dispatch posts that check itself, on pull request heads alone", value)
			case slices.Contains(o.stagingChecks, value):
				return fmt.Errorf("--staging-check %s is given twice", value)
			}
			o.stagingChecks = append(o.stagingChecks, value)
			return nil
		})
		fs.Func("shared-cache", "required or none: whether the deployment's CI runs Bazel with a shared remote cache; a live read without it uses none", func(value string) error {
			if err := checkSharedCacheFlag(value); err != nil {
				return err
			}
			o.sharedCache = value
			return nil
		})
		fs.Func("check-wait", "the deployment's wait for a listed check (the bot's DISPATCH_MERGE_BOT_CHECK_WAIT), a Go duration above zero and under 15m; the bot waits twice that from the run's completion (default 10m)", func(value string) error {
			wait, err := parseCheckWait(value)
			if err != nil {
				return fmt.Errorf("--check-wait %s: %w", value, err)
			}
			o.checkWait = wait
			return nil
		})
	}
	command.args = func(o *options) error {
		if o.sharedCache != "" && o.fromFile != "" {
			return errors.New("--shared-cache applies to a live run, not to --from-file: the record names its own shared cache setting")
		}
		return nil
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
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
		if suppliedFlag(fs, "check-wait") {
			return errors.New("--ref-prefix judges each run at the journal's time of its verdict and refuses --check-wait")
		}
		return checkSharedCacheFlag(o.sharedCache)
	}
	command.replayArgs = validateStagingReplayArgs
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*stagingRecord)
		recordedRepo := r.Repo
		bot := &r.Bot
		if r.Window != nil {
			recordedRepo = r.Window.Repo
			bot = &r.Window.Bot
		}
		if err := replayRepo(recordedRepo, o); err != nil {
			return err
		}
		var err error
		if o.fromFile != "" {
			fs.Visit(func(f *flag.Flag) {
				if err == nil {
					err = replayStagingSelector(r, f.Name, f.Value.String())
				}
			})
			if err != nil {
				return err
			}
		}
		if r.Window != nil {
			r.Window.Actions, err = actionsForReplay(r.Window.Actions, o.actions)
			if err == nil {
				r.Window.BuildStep, err = stagingWindowStep(r.Window.Actions, r.Window.BuildStep, o.buildStep)
			}
		} else {
			r.Actions, err = actionsForReplay(r.Actions, o.actions)
			if err == nil && suppliedFlag(fs, "forbid-job") {
				r.ForbidJob, err = replaySelector(r.ForbidJob, o.forbidJob, "--forbid-job")
			}
		}
		if err == nil && o.fromFile != "" && suppliedFlag(fs, "staging-check") {
			recorded := r.StagingChecks
			if r.Window != nil {
				recorded = r.Window.StagingChecks
			}
			err = replayStagingChecks(recorded, o.stagingChecks)
		}
		if err == nil && o.fromFile != "" && suppliedFlag(fs, "check-wait") {
			err = replayCheckWait(r, o.checkWait)
		}
		if err == nil && o.fromFile != "" {
			*bot, err = replayBot(*bot, o, fs)
		}
		return err
	}
	return command
}

// replayCheckWait takes a replay's --check-wait: a single run's record that holds no wait takes it,
// and one that holds a wait refuses another. A window judges its runs at the journal's time of each
// verdict, where the bot's wait plays no part, so it refuses the flag.
func replayCheckWait(r *stagingRecord, supplied time.Duration) error {
	switch {
	case r.Window != nil:
		return fmt.Errorf("--check-wait %s differs from the window record, which judges each run at the journal's time of its verdict and has no recorded wait", supplied)
	case r.CheckWait == "":
		r.CheckWait = supplied.String()
	case r.CheckWait != supplied.String():
		return fmt.Errorf("--check-wait %s differs from the recorded wait %s", supplied, r.CheckWait)
	}
	return nil
}

func validateStagingReplayArgs(o *options, fs *flag.FlagSet) error {
	switch {
	case suppliedFlag(fs, "run") && o.run <= 0:
		return errors.New("--run must be a positive workflow run ID")
	case suppliedFlag(fs, "sha") && strings.TrimSpace(o.sha) == "":
		return errors.New("--sha must name a staging commit SHA")
	case suppliedFlag(fs, "ref-prefix") && !strings.HasSuffix(o.refPrefix, "/"):
		return errors.New("--ref-prefix must end in /")
	case suppliedFlag(fs, "forbid-job") && strings.TrimSpace(o.forbidJob) == "":
		return errors.New("--forbid-job must name a job")
	case suppliedFlag(fs, "build-step") && strings.TrimSpace(o.buildStep) == "":
		return errors.New("--build-step must name a work step")
	}
	for _, bound := range []struct{ name, value string }{{"since", o.since}, {"until", o.until}} {
		if suppliedFlag(fs, bound.name) {
			if _, err := time.Parse(time.RFC3339, bound.value); err != nil {
				return fmt.Errorf("--%s must use RFC 3339", bound.name)
			}
		}
	}
	if suppliedFlag(fs, "bot-login") {
		if err := validateBotLogin(o.botLogin); err != nil {
			return err
		}
	}
	if suppliedFlag(fs, "bot-user-id") {
		return validateBotUserID(o.botUserID)
	}
	return nil
}

func replayStagingSelector(r *stagingRecord, name, supplied string) error {
	if r.Window != nil {
		return r.Window.replaySelector(name, supplied)
	}
	switch name {
	case "run":
		if recorded := strconv.FormatInt(r.Run.ID, 10); supplied != recorded {
			return fmt.Errorf("--run %s differs from the recorded run %s", supplied, recorded)
		}
	case "sha":
		var err error
		r.ExpectedSHA, err = replaySelector(r.ExpectedSHA, supplied, "--sha")
		return err
	case "ref-prefix", "since", "until", "build-step":
		return fmt.Errorf("--%s %q differs from the single-run record, which has no recorded %s", name, supplied, name)
	}
	return nil
}

// replayStagingChecks compares the --staging-check list a replay gives with the recorded list.
func replayStagingChecks(recorded, supplied []string) error {
	if !slices.Equal(recorded, supplied) {
		return fmt.Errorf("--staging-check %q differs from the recorded list %q", supplied, recorded)
	}
	return nil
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
	if err := validateBotLogin(bot.Login); err != nil {
		return err
	}
	return validateBotUserID(bot.ID)
}

func validateBotLogin(login string) error {
	if login == "" || strings.ContainsAny(login, " \t\r\n/\\") {
		return errors.New("--bot-login must name the GitHub login the merge bot acts with")
	}
	return nil
}

func validateBotUserID(id int64) error {
	if id <= 0 {
		return errors.New("--bot-user-id must be the positive GitHub user ID of that login")
	}
	return nil
}

func replayBot(recorded *runActor, o options, fs *flag.FlagSet) (*runActor, error) {
	supplied := suppliedBot(o)
	if recorded == nil || *recorded == (runActor{}) {
		if err := validBotActor(supplied); err != nil {
			return recorded, fmt.Errorf("the record holds no bot identity, so its replay needs --bot-login and --bot-user-id: %w", err)
		}
		return &supplied, nil
	}
	if suppliedFlag(fs, "bot-login") && supplied.Login != recorded.Login {
		return recorded, fmt.Errorf("--bot-login %q differs from the recorded bot login %q", supplied.Login, recorded.Login)
	}
	if suppliedFlag(fs, "bot-user-id") && supplied.ID != recorded.ID {
		return recorded, fmt.Errorf("--bot-user-id %d differs from the recorded bot user ID %d", supplied.ID, recorded.ID)
	}
	return recorded, nil
}

func recordedBotActor(recorded *runActor) (runActor, error) {
	if recorded == nil {
		return runActor{}, errors.New("the record holds no bot identity")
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

var splitBazelLeg = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*) \(([1-9][0-9]*)\)$`)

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

func stagingJobCountError(r *stagingRecord) error {
	switch {
	case r.JobsTotal == nil:
		return fmt.Errorf("run %d's attempt-1 jobs record no total_count, so the list may be partial", r.Run.ID)
	case *r.JobsTotal != len(r.Jobs):
		return fmt.Errorf("run %d's attempt-1 jobs list %d of their total_count %d", r.Run.ID, len(r.Jobs), *r.JobsTotal)
	}
	return nil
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
	r.Jobs, r.JobsTotal, err = c.windowJobs(ctx, o.repo, o.run)
	if err != nil {
		return err
	}
	if err := stagingJobCountError(r); err != nil {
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
	r.StagingChecks = o.stagingChecks
	r.CheckWait = cmp.Or(o.checkWait, botCheckWait).String()
	r.Checks = c.readStagingChecks(ctx, o.repo, r.ExpectedSHA)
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
	bot, err := recordedBotActor(r.Bot)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	countErr := stagingJobCountError(r)
	switch {
	case r.JobsTotal != nil && countErr != nil:
		out.unread("%v", countErr)
	case len(r.Jobs) == 0:
		out.unread("run %d enumerated no attempt-1 jobs", r.Run.ID)
	}
	if len(r.Jobs) == 0 {
		return out
	}
	expected := r.ExpectedSHA
	if expected == "" {
		out.unread("expected staging SHA is unreadable")
	}
	if r.Run.Attempt != 1 {
		out.unread("run %d is not attempt 1", r.Run.ID)
	}
	if r.Run.Status != "completed" || r.Run.Conclusion == "" {
		out.unread("run %d is not completed with a conclusion", r.Run.ID)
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
	} else if cievidence.Conclusion(j.Conclusion).Class() == cievidence.ClassPass && !nativeCI && nativeJob != "" {
		out.fail("job %s cannot appear with %s", nativeJob, verdict)
	}
	checkStagingCache(&out, r, verdict, nativeCI, cievidence.Conclusion(j.Conclusion) == cievidence.ConclusionSuccess, actions.BuildStep)
	// A record written before the job count was kept cannot show that no job is missing, and
	// every layout's rule depends on which jobs ran. Such a record can still fail; it cannot pass.
	if r.JobsTotal == nil && len(out.failures) == 0 {
		out.unread("%v", countErr)
	}
	// The staging's verdict is the checks of its list at its commit (spec R21), not its run's
	// conclusion or its verdict job's: the run's jobs name the layout its evidence follows.
	checkStagingChecks(&out, r.Checks, r.StagingChecks, cmp.Or(expected, r.Run.HeadSHA), singleRunScope(r.Run), stagingWaitOf(r))
	return out
}

func checkStagingCache(out *result, r *stagingRecord, verdict string, nativeCI, verdictPassed bool, buildStep string) {
	artifactKind := cacheArtifact
	expected := map[string]string{}
	coverageKnown := true
	if nativeCI {
		artifactKind = runner.BazelBEPArtifact
		expected[artifactKind] = verdict
	} else {
		expected, coverageKnown = splitStagingCacheJobs(out, r, buildStep)
	}
	if r.LatestAttempt != 1 {
		out.unread("run %d's latest attempt is %d, so its %s artifacts may be a later attempt's", r.Run.ID, r.LatestAttempt, artifactKind)
	}
	required, known := recordedSharedCache(out, r.SharedCache)
	names := make([]string, 0, len(expected)+len(r.Caches))
	for name := range expected {
		names = append(names, name)
	}
	for name := range r.Caches {
		if _, needed := expected[name]; !needed && stagingCacheMatches(name, nativeCI) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	present, empty := 0, 0
	// Bazel gives each invocation its own ID. GitHub keeps artifact names apart, not their
	// contents, so an ID in a second artifact is one leg's evidence standing in for another's.
	invocationArtifact := map[string]string{}
	for _, name := range names {
		jobName, needed := expected[name]
		evidence, found := r.Caches[name]
		switch {
		case !needed && coverageKnown:
			out.unread("run %d's artifact %s has no matching split Bazel job", r.Run.ID, name)
			continue
		case !found:
			out.unread("run %d uploaded no %s artifact for job %s, so its native cache use is unread", r.Run.ID, name, jobName)
			continue
		}
		present++
		identity := evidence.Identity
		if identity.RunID != r.Run.ID || r.Run.HeadSHA == "" || identity.HeadSHA != r.Run.HeadSHA {
			out.unread("artifact %s is not this run's: run %d head %q", name, identity.RunID, identity.HeadSHA)
		}
		if nativeCI && len(r.Jobs) > 1 && verdictPassed {
			checkStagingBuildAndTest(out, r.Run.ID, evidence)
		} else if nativeCI && len(r.Jobs) == 1 && (evidence.EmptyPart || len(evidence.Invocations) != 1 || !evidence.Invocations[0].BEPComplete) {
			out.unread("artifact %s has incomplete Bazel invocation evidence", name)
		}
		if evidence.EmptyPart {
			if len(evidence.Invocations) == 0 {
				empty++
				continue
			}
			out.unread("artifact %s records both an empty leg and Bazel invocations", name)
		}
		for _, invocation := range evidence.Invocations {
			if invocation.ID == "" {
				continue // checkNativeCache reports it unreadable
			}
			if first, seen := invocationArtifact[invocation.ID]; seen {
				out.unread("artifact %s repeats Bazel invocation %s from artifact %s, so one leg's evidence stands in for another's", name, invocation.ID, first)
				continue
			}
			invocationArtifact[invocation.ID] = name
		}
		if known {
			checkNativeCache(name, evidence.Invocations, required, out)
		}
	}
	if !nativeCI && present > 0 && present == empty {
		out.unread("run %d's %s artifacts are all empty legs, so its native cache use is unread", r.Run.ID, cacheArtifact)
	}
}

func splitStagingCacheJobs(out *result, r *stagingRecord, buildStep string) (map[string]string, bool) {
	if !slices.ContainsFunc(r.Jobs, func(j job) bool { return len(j.Steps) > 0 }) {
		out.unread("run %d's record holds no job step evidence, so its split Bazel legs cannot be enumerated", r.Run.ID)
		return nil, false
	}
	if strings.TrimSpace(buildStep) == "" {
		out.unread("run %d's split Bazel legs need buildStep in --actions-config", r.Run.ID)
		return nil, false
	}
	expected := map[string]string{}
	complete := stagingJobCountError(r) == nil
	for _, j := range r.Jobs {
		name, err := splitStagingCacheArtifact(j, buildStep)
		if err != nil {
			out.unread("run %d's job %q (%d) %v", r.Run.ID, j.Name, j.ID, err)
			complete = false
		} else if name != "" {
			expected[name] = j.Name
		}
	}
	if complete && len(expected) == 0 {
		out.unread("run %d enumerated no split Bazel jobs for its %s artifacts", r.Run.ID, cacheArtifact)
	}
	return expected, complete
}

// splitStagingCacheArtifact names the artifact a job's leg uploads, or "" for a job that ran no
// work step. It takes the job's steps as GitHub returned them: GitHub lists every step of a
// completed job, skipped ones included, numbers its post steps from a range it reserves, and lets
// a workflow give any step any name, so neither the numbers nor a closing step's name can show
// that a recorded list was not cut. The job count guards the list of jobs.
func splitStagingCacheArtifact(j job, buildStep string) (string, error) {
	if len(j.Steps) == 0 {
		return "", errors.New("records no steps")
	}
	var work *runStep
	for i := range j.Steps {
		step := &j.Steps[i]
		switch step.Name {
		case "":
			return "", errors.New("records a step with no name")
		case buildStep:
			if work != nil {
				return "", fmt.Errorf("records %q more than once", buildStep)
			}
			work = step
		}
	}
	if work == nil {
		return "", nil
	}
	if work.Status != "completed" || work.Conclusion == nil || *work.Conclusion == "" {
		return "", fmt.Errorf("records no completed result for %q", buildStep)
	}
	if cievidence.Conclusion(*work.Conclusion).RanNothing() {
		return "", nil
	}
	parts := splitBazelLeg.FindStringSubmatch(j.Name)
	if parts == nil {
		return "", fmt.Errorf("ran %q, but its artifact name cannot be determined", buildStep)
	}
	return cacheArtifact + parts[1] + "-" + parts[2], nil
}
