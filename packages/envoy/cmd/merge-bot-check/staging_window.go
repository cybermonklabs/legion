package main

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

type stagingWindowRecord struct {
	Actions        *mergebot.StagingConfig `json:"actions,omitempty"`
	BuildStep      string                  `json:"build_step,omitempty"`
	Repo           string                  `json:"repo"`
	RefPrefix      string                  `json:"ref_prefix"`
	Since          time.Time               `json:"since"`
	Until          time.Time               `json:"until"`
	ActivityReadTo *time.Time              `json:"activity_read_to"`
	Pushes         []windowPush            `json:"pushes"`
	Journal        []stagingRead           `json:"journal"`
}

type windowPush struct {
	Ref       string      `json:"ref"`
	After     string      `json:"after"`
	Type      string      `json:"activity_type"`
	Actor     *runActor   `json:"actor"`
	Timestamp time.Time   `json:"timestamp"`
	Runs      []windowRun `json:"runs"`
	RunsTotal *int        `json:"runs_total_count"`
}

type windowRun struct {
	Run       workflowRun   `json:"run"`
	Jobs      []job         `json:"jobs"`
	JobsTotal *int          `json:"jobs_total_count"`
	BazelBEP  *stagingCache `json:"bazel_bep"`
}

const windowBuildFile = "build.json"

func (p windowPush) branch() string { return strings.TrimPrefix(p.Ref, "refs/heads/") }

func (r *stagingRecord) UnmarshalJSON(data []byte) error {
	var kind struct {
		RefPrefix *string `json:"ref_prefix"`
	}
	if err := json.Unmarshal(data, &kind); err != nil {
		return err
	}
	if kind.RefPrefix != nil {
		r.Window = new(stagingWindowRecord)
		return json.Unmarshal(data, r.Window)
	}
	type plain stagingRecord
	return json.Unmarshal(data, (*plain)(r))
}

func (r stagingRecord) MarshalJSON() ([]byte, error) {
	if r.Window != nil {
		return json.Marshal(r.Window)
	}
	type plain stagingRecord
	return json.Marshal(plain(r))
}

var windowPushTypes = []string{"push", "force_push", "branch_creation"}

func collectStagingWindow(ctx context.Context, c *apiClient, o options, w *stagingWindowRecord) error {
	w.Repo, w.RefPrefix, w.Actions = o.repo, o.refPrefix, o.actions
	var err error
	w.BuildStep, err = stagingWindowStep(o.actions, "", o.buildStep)
	if err != nil {
		return err
	}
	since, err := time.Parse(time.RFC3339, o.since)
	if err != nil {
		return err
	}
	until, err := time.Parse(time.RFC3339, o.until)
	if err != nil {
		return err
	}
	w.Since, w.Until = since.UTC(), until.UTC()
	if err := readWindowActivity(ctx, c, w); err != nil {
		return err
	}
	for i := range w.Pushes {
		if w.Pushes[i].Runs, w.Pushes[i].RunsTotal, err = c.windowRuns(ctx, w.Repo, *w.Actions, w.Pushes[i]); err != nil {
			return err
		}
	}
	return readWindowJournal(ctx, c, w)
}

func readWindowActivity(ctx context.Context, c *apiClient, w *stagingWindowRecord) error {
	w.Pushes = []windowPush{}
	prefix := "refs/heads/" + w.RefPrefix
	for next := "/repos/" + w.Repo + "/activity?direction=desc&per_page=100"; next != ""; {
		b, headers, err := c.request(ctx, http.MethodGet, next, nil)
		if err != nil {
			return err
		}
		var page []windowPush
		if err := json.Unmarshal(b, &page); err != nil || page == nil {
			return fmt.Errorf("GitHub's repository activity: invalid page")
		}
		if next, err = nextLink(headers.Get("Link"), c.github); err != nil {
			return err
		}
		if len(page) == 0 && next != "" {
			return fmt.Errorf("GitHub's repository activity: an empty page claims a next page")
		}
		for _, entry := range page {
			if entry.Timestamp.IsZero() {
				return fmt.Errorf("GitHub's repository activity: an entry for %s has no timestamp", entry.Ref)
			}
			if w.ActivityReadTo == nil || entry.Timestamp.Before(*w.ActivityReadTo) {
				w.ActivityReadTo = new(entry.Timestamp)
			}
			if strings.HasPrefix(entry.Ref, prefix) && slices.Contains(windowPushTypes, entry.Type) && !entry.Timestamp.Before(w.Since) && !entry.Timestamp.After(w.Until) {
				w.Pushes = append(w.Pushes, entry)
			}
		}
		if w.ActivityReadTo != nil && w.ActivityReadTo.Before(w.Since) {
			return nil
		}
	}
	return nil
}

func (c *apiClient) windowRuns(ctx context.Context, repo string, actions mergebot.StagingConfig, p windowPush) ([]windowRun, *int, error) {
	read, err := c.readListPages(ctx, listRead{source: "the runs at the push of " + p.branch(), key: "workflow_runs"},
		fmt.Sprintf("/repos/%s/actions/runs?branch=%s&head_sha=%s", repo, url.QueryEscape(p.branch()), url.QueryEscape(p.After)))
	if err != nil {
		return nil, nil, err
	}
	runs, err := listDecode[workflowRun](read)
	if err != nil {
		return nil, nil, err
	}
	total := read.Total
	out := make([]windowRun, len(runs))
	for i, run := range runs {
		out[i].Run = run
		if run.Path != workflowPath(actions.Workflow) {
			continue
		}
		var err error
		if out[i].Jobs, out[i].JobsTotal, err = c.windowJobs(ctx, repo, run.ID); err != nil {
			return nil, nil, err
		}
		if out[i].JobsTotal == nil || *out[i].JobsTotal != len(out[i].Jobs) || stagingCIIndex(out[i].Jobs, actions) < 0 {
			continue
		}
		artifacts, err := c.artifacts(ctx, repo, run.ID)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range artifacts {
			if a.Name != runner.BazelBEPArtifact {
				continue
			}
			if out[i].BazelBEP != nil {
				return nil, nil, fmt.Errorf("run %d has multiple %s artifacts", run.ID, a.Name)
			}
			evidence, err := c.windowBEP(ctx, repo, a)
			if err != nil {
				return nil, nil, err
			}
			out[i].BazelBEP = &evidence
		}
	}
	return out, total, nil
}

func (c *apiClient) windowJobs(ctx context.Context, repo string, run int64) ([]job, *int, error) {
	read, err := c.readListPages(ctx, listRead{source: fmt.Sprintf("run %d's attempt-1 jobs", run), key: "jobs"},
		fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1/jobs", repo, run))
	if err != nil {
		return nil, nil, err
	}
	jobs, err := listDecode[job](read)
	if err != nil {
		return nil, nil, err
	}
	return jobs, read.Total, nil
}

func (c *apiClient) windowBEP(ctx context.Context, repo string, a artifact) (stagingCache, error) {
	evidence := stagingCache{Identity: cacheIdentity{RunID: a.WorkflowRun.ID, HeadSHA: a.WorkflowRun.HeadSHA}}
	err := c.artifactArchive(ctx, repo, a, func(archive *zip.Reader) error {
		files := map[string]*zip.File{}
		for _, file := range archive.File {
			if file.Name != runner.BazelBEPFile && file.Name != windowBuildFile {
				continue
			}
			if files[file.Name] != nil {
				return fmt.Errorf("artifact %s has duplicate %s", a.Name, file.Name)
			}
			files[file.Name] = file
		}
		if files[runner.BazelBEPFile] == nil {
			return fmt.Errorf("artifact %s lacks %s", a.Name, runner.BazelBEPFile)
		}
		for _, name := range []string{windowBuildFile, runner.BazelBEPFile} {
			if files[name] == nil {
				continue
			}
			if err := readBEPEntry(a, files[name], runner.BazelBEPMaxBytes, func(r io.Reader) error {
				invocation, err := decodeCacheInvocation(r)
				if err != nil {
					return fmt.Errorf("artifact %s %s: %w", a.Name, name, err)
				}
				evidence.Invocations = append(evidence.Invocations, invocation)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return evidence, err
}

func readWindowJournal(ctx context.Context, c *apiClient, w *stagingWindowRecord) error {
	journal, seen := []stagingRead{}, map[string]bool{}
	last := time.Date(w.Until.Year(), w.Until.Month(), w.Until.Day(), 0, 0, 0, 0, time.UTC)
	for day := time.Date(w.Since.Year(), w.Since.Month(), w.Since.Day()-1, 0, 0, 0, 0, time.UTC); !day.After(last); day = day.AddDate(0, 0, 1) {
		var rows stagingDay
		if err := c.dispatchGet(ctx, "staging", w.Repo, day.Format(time.DateOnly), &rows); err != nil {
			return err
		}
		if rows.Stagings == nil {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return fmt.Errorf("Dispatch merge-bot/staging: the answer for %s lists no stagings", day.Format(time.DateOnly))
		}
		for _, s := range rows.Stagings {
			if !seen[s.ID] {
				seen[s.ID] = true
				journal = append(journal, s)
			}
		}
	}
	w.Journal = journal
	return nil
}

var (
	windowRunVerdicts = []mergebot.StagingVerdict{mergebot.StagingPassed, mergebot.StagingLands, mergebot.StagingLeaves, mergebot.StagingSplits, mergebot.StagingUnknown}
	windowCauses      = []mergebot.StagingVerdict{mergebot.StagingCancelledThrice, mergebot.StagingConflict, mergebot.StagingBuildChanged, mergebot.StagingNotReady, mergebot.StagingStalled, mergebot.StagingRetryUnproven}
)

type windowJournalPush struct {
	staging *stagingRead
	push    stagingPushRead
}

func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func stagingWindowStep(actions *mergebot.StagingConfig, recorded, supplied string) (string, error) {
	if err := actionsEvidence(actions); err != nil {
		return "", err
	}
	if actions.SingleJob == "" {
		return "", fmt.Errorf("the staging window needs singleJob from --actions-config")
	}
	step, err := replaySelector(actions.BuildStep, recorded, "build step in the record")
	if err != nil {
		return "", err
	}
	step, err = replaySelector(step, supplied, "--build-step")
	if err == nil && step == "" {
		return "", fmt.Errorf("the staging window has no work step name; supply buildStep in --actions-config or --build-step")
	}
	return step, err
}

func checkStagingWindow(w *stagingWindowRecord, o options) result {
	var out result
	actions, err := actionsForReplay(w.Actions, o.actions)
	var buildStep string
	if err == nil {
		buildStep, err = stagingWindowStep(actions, w.BuildStep, o.buildStep)
	}
	if err != nil {
		out.unread("%v", err)
		return out
	}
	workflow := workflowPath(actions.Workflow)
	if w.Since.IsZero() || !w.Since.Before(w.Until) {
		out.unread("the record's window from %s to %s is unreadable", stamp(w.Since), stamp(w.Until))
	}
	switch {
	case w.Pushes == nil:
		out.unread("GitHub's repository activity was not read")
	case w.ActivityReadTo == nil:
		out.unread("GitHub's repository activity was read back to no entry, not past the window's start %s", stamp(w.Since))
	case !w.ActivityReadTo.Before(w.Since):
		out.unread("GitHub's repository activity was read back to %s only, not past the window's start %s", stamp(*w.ActivityReadTo), stamp(w.Since))
	}
	if w.Journal == nil {
		out.unread("the bot's staging journal was not read")
	}
	if len(out.unknown) > 0 {
		return out
	}
	prefix := "refs/heads/" + w.RefPrefix
	if !strings.HasSuffix(w.RefPrefix, "/") {
		out.fail("the ref prefix %q does not end in /, so it also names the refs of other prefixes", w.RefPrefix)
	}
	for _, p := range w.Pushes {
		if !strings.HasPrefix(p.Ref, prefix) || p.Timestamp.Before(w.Since) || p.Timestamp.After(w.Until) {
			out.fail("the record holds a push of %s at %s, outside its window of pushes under %s from %s to %s", p.Ref, stamp(p.Timestamp), prefix, stamp(w.Since), stamp(w.Until))
		}
	}
	journal := map[string]windowJournalPush{}
	listed := map[string]bool{}
	for _, p := range w.Pushes {
		listed[p.branch()] = true
	}
	var stagings []*stagingRead
	inWindow := map[string]bool{}
	add := func(s *stagingRead) {
		if !inWindow[s.ID] {
			inWindow[s.ID] = true
			stagings = append(stagings, s)
		}
	}
	for i := range w.Journal {
		s := &w.Journal[i]
		if s.Pushes == nil {
			out.unread("the bot's journal row of staging %s holds no list of pushes", s.ID)
			continue
		}
		if len(s.Pushes) == 0 && slices.Contains(windowRunVerdicts, mergebot.StagingVerdict(s.Verdict)) {
			out.unread("the bot's journal row of staging %s has verdict %s, which a run gives, and records no push", s.ID, s.Verdict)
			continue
		}
		if s.Tester != "" && s.Tester != "github" {
			continue
		}
		if activeIn(s, w) {
			add(s)
		}
		for _, p := range s.Pushes {
			journal[p.Ref] = windowJournalPush{s, p}
			if !strings.HasPrefix(p.Ref, w.RefPrefix) || p.SentAt == nil || p.SentAt.Before(w.Since) || p.SentAt.After(w.Until) {
				continue
			}
			add(s)
			if !listed[p.Ref] {
				out.unread("the bot's journal records push %s sent at %s, which GitHub's repository activity as read does not list, so that read is incomplete", p.Ref, stamp(*p.SentAt))
			}
		}
	}
	if len(w.Pushes) == 0 {
		out.fail("GitHub's repository activity lists no push under refs/heads/%s from %s to %s", w.RefPrefix, stamp(w.Since), stamp(w.Until))
	}
	ciRuns := 0
	for _, p := range w.Pushes {
		at := journal[p.branch()]
		if at.staging != nil {
			add(at.staging)
		}
		ciRuns += checkWindowPush(&out, p, at, workflow, *actions, buildStep)
	}
	verdicts := map[string]int{}
	for _, s := range stagings {
		checkWindowSettled(&out, s, w.Until)
		verdicts[cmp.Or(s.Verdict, "in flight")]++
	}
	counts := []string{}
	for _, v := range slices.Sorted(maps.Keys(verdicts)) {
		counts = append(counts, fmt.Sprintf("%s %d", v, verdicts[v]))
	}
	out.summary = append(out.summary, fmt.Sprintf("staging window %s to %s: %d pushes under %s in %d stagings, %d runs of %s; verdicts: %s",
		stamp(w.Since), stamp(w.Until), len(w.Pushes), w.RefPrefix, len(stagings), ciRuns, workflow, cmp.Or(strings.Join(counts, ", "), "none")))
	return out
}

func checkWindowPush(out *result, p windowPush, at windowJournalPush, workflow string, actions mergebot.StagingConfig, buildStep string) int {
	subject := fmt.Sprintf("push of %s at %s", p.branch(), stamp(p.Timestamp))
	switch {
	case p.Runs == nil:
		out.unread("the runs at the %s were not read", subject)
		return 0
	case p.RunsTotal == nil:
		out.unread("the runs at the %s record no total_count, so the list may be partial", subject)
		return 0
	case *p.RunsTotal != len(p.Runs):
		out.unread("the runs at the %s list %d of their total_count %d", subject, len(p.Runs), *p.RunsTotal)
		return 0
	}
	n := 0
	for _, r := range p.Runs {
		if r.Run.Path == "" {
			out.unread("%s lists run %d with no workflow path", subject, r.Run.ID)
			continue
		}
		if r.Run.Path != workflow {
			out.fail("%s started run %d of %s, not %s", subject, r.Run.ID, r.Run.Path, workflow)
			continue
		}
		n++
		checkWindowRun(out, p, r, at, workflow, actions, buildStep)
	}
	switch {
	case n == 0:
		out.fail("%s started no run of %s", subject, workflow)
	case n > 1:
		out.fail("%s started %d runs of %s, not one", subject, n, workflow)
	}
	return n
}

func checkWindowRun(out *result, p windowPush, r windowRun, at windowJournalPush, workflow string, actions mergebot.StagingConfig, buildStep string) {
	id, s := r.Run.ID, at.staging
	expected, whose := p.After, "the pushed commit"
	lost, evidence := false, false
	if s != nil {
		expected, whose = s.SHA, fmt.Sprintf("staging %s's commit", s.ID)
		last := at.push
		for _, later := range s.Pushes {
			lost = lost || later.N > at.push.N && (later.Reason == mergebot.PushOutsideCancel || later.Reason == mergebot.PushRetry)
			if later.N > last.N {
				last = later
			}
		}
		evidence = last.N == at.push.N && slices.Contains(windowRunVerdicts, mergebot.StagingVerdict(s.Verdict))
	}
	if r.Run.Event != stagingEvent {
		out.fail("run %d event is %q, not %s", id, r.Run.Event, stagingEvent)
	}
	checkBotActor(out, fmt.Sprintf("run %d actor", id), r.Run.Actor)
	if r.Run.Attempt != 1 {
		out.unread("run %d's latest attempt is %d, and this check reads attempt 1's jobs, so its status and actor may be a later attempt's", id, r.Run.Attempt)
	}
	if s != nil {
		if p.After != s.SHA {
			out.fail("the push of %s moved it to %s, not staging %s's commit %s", p.branch(), p.After, s.ID, s.SHA)
		}
		switch {
		case at.push.Run != 0 && at.push.Run != id:
			out.fail("the bot's journal names run %d for the push of %s, but GitHub's run of %s at that push is run %d", at.push.Run, p.branch(), workflow, id)
		case at.push.Run == 0 && evidence:
			out.fail("the bot's journal names no run for the push of %s, which staging %s ended on with verdict %s", p.branch(), s.ID, s.Verdict)
		}
	}
	if r.Run.HeadSHA == "" {
		out.unread("run %d head_sha is unreadable", id)
	} else if r.Run.HeadSHA != expected {
		out.fail("run %d tests %s, not %s %s", id, r.Run.HeadSHA, whose, expected)
	}
	if r.Run.HeadBranch != "" && r.Run.HeadBranch != p.branch() {
		out.fail("run %d is on branch %q, need %q", id, r.Run.HeadBranch, p.branch())
	}
	var ci *job
	ciIndex := stagingCIIndex(r.Jobs, actions)
	switch {
	case len(r.Jobs) == 0:
		out.unread("run %d enumerated no attempt-1 jobs", id)
	case r.JobsTotal == nil:
		out.unread("run %d's attempt-1 jobs record no total_count, so the list may be partial", id)
	case *r.JobsTotal != len(r.Jobs):
		out.unread("run %d's attempt-1 jobs list %d of their total_count %d", id, len(r.Jobs), *r.JobsTotal)
	case ciIndex < 0:
		names := make([]string, len(r.Jobs))
		for i, j := range r.Jobs {
			names[i] = j.Name
		}
		if actions.VerdictJob != "" && slices.Contains(names, actions.VerdictJob) && slices.Contains(names, actions.SingleJob) {
			out.fail("run %d lists the jobs %v, and the verdict job %s makes it a run of the split workflow, not of the one job %s", id, names, actions.VerdictJob, actions.SingleJob)
		} else {
			found := len(out.failures)
			if slices.Contains(names, actions.SingleJob) {
				checkStagingRunJobs(out, id, r.Jobs, actions)
			}
			if len(out.failures) == found {
				out.fail("run %d lists the jobs %v, not one job named %s alone, beside the configured jobs, or with every package job skipped on its head", id, names, actions.SingleJob)
			}
		}
	default:
		ci = &r.Jobs[ciIndex]
		if ci.HeadSHA != "" && ci.HeadSHA != r.Run.HeadSHA {
			out.fail("run %d's %s job tests %s, not the run head %s", id, ci.Name, ci.HeadSHA, r.Run.HeadSHA)
		}
		steps := 0
		for _, step := range ci.Steps {
			if step.Name == buildStep {
				steps++
			}
		}
		switch {
		case steps > 1:
			out.unread("run %d's attempt-1 job %q repeats the configured %q step", id, ci.Name, buildStep)
		case steps == 0 && (ci.Steps != nil || r.BazelBEP != nil):
			out.unread("run %d's attempt-1 job %q does not record the configured %q step", id, ci.Name, buildStep)
		}
	}
	for _, j := range r.Jobs {
		if j.Status == "" {
			out.unread("run %d's job %s records no status", id, j.Name)
		}
	}
	ended := r.Run.Status == "completed"
	if !ended {
		out.unread("run %d is %q at the read, not completed, so it gives no result yet", id, r.Run.Status)
	}
	if ended && s == nil {
		out.fail("run %d ended, and the bot's journal holds no staging that pushed %s", id, p.branch())
	}
	if ci == nil {
		return
	}
	if conclusion := cievidence.Conclusion(ci.Conclusion); ci.Status != "" && (ci.Status != "completed" || !conclusion.Ended()) {
		out.unread("run %d's %s job is %s with conclusion %q, not completed with one, so its result is unread", id, ci.Name, cmp.Or(ci.Status, "unread"), ci.Conclusion)
	}
	build := windowStepConclusion(ci.Steps, buildStep)
	// A run that split its selection across the package jobs uploads the build and the test of
	// every part as one artifact, so the artifact of such a run carries both commands.
	packageSuccess := stagingPackageJobsListed(r.Jobs, actions) && cievidence.Conclusion(ci.Conclusion) == cievidence.ConclusionSuccess
	if bep := r.BazelBEP; bep != nil && !bep.EmptyPart && r.Run.HeadSHA != "" && bep.Identity == (cacheIdentity{RunID: id, HeadSHA: r.Run.HeadSHA}) {
		if packageSuccess {
			checkStagingBuildAndTest(out, id, *bep)
		} else {
			if !slices.ContainsFunc(bep.Invocations, func(i cacheInvocation) bool { return i.Command == "build" }) {
				out.unread("the %s artifact of run %d holds no build invocation, so the cache settings of the build before its test are unread", runner.BazelBEPArtifact, id)
			}
			if build == cievidence.ConclusionSuccess && !slices.ContainsFunc(bep.Invocations, func(i cacheInvocation) bool { return i.Command == "test" }) {
				out.unread("run %d's %q step succeeded, and its %s artifact holds no test invocation, so the cache settings of its bazel test are unread", id, buildStep, runner.BazelBEPArtifact)
			}
		}
		checkNativeCache(fmt.Sprintf("%s of run %d", runner.BazelBEPArtifact, id), bep.Invocations, out)
	} else {
		stepless := ci.Steps == nil
		switch {
		case evidence:
			out.fail("run %d is the run staging %s ended on with verdict %s, and it has no %s artifact of that run and commit", id, s.ID, s.Verdict, runner.BazelBEPArtifact)
		case !ended:
		case packageSuccess:
			out.fail("run %d's %s job succeeded, but the run has no %s artifact of that run and commit", id, ci.Name, runner.BazelBEPArtifact)
		case stepless:
			out.unread("run %d has no %s artifact, and its attempt-1 job record holds no steps, so its %q step and its loss are unread", id, runner.BazelBEPArtifact, buildStep)
		case build == cievidence.ConclusionSuccess || build == cievidence.ConclusionFailure:
			note := ""
			if lost {
				note = " (the journal records it lost)"
			}
			out.fail("run %d's %q step concluded %s, and the run has no %s artifact of that run and commit%s", id, buildStep, build, runner.BazelBEPArtifact, note)
		case lost && !windowLossShown(*ci, buildStep):
			out.fail("the journal records run %d lost and it has no %s artifact, but its attempt-1 record of job %s shows no failed step before %q, no cancellation and no lost runner", id, runner.BazelBEPArtifact, ci.Name, buildStep)
		}
	}
	if evidence {
		// As the bot judges the run (mergebot.StagingConfig.JudgeRun), a job beside the single job
		// that is not exempt and failed or was cancelled makes the run red. The bot also reads the
		// run's own conclusion, whichever job set it, the exempt job too
		// (mergebot.Bot.tryStagingTransition): a completed run that failed is red, and a run that
		// did not pass is never green.
		//
		// A job that reaches its time limit ends cancelled. The bot reads a cancelled job's
		// check-run annotations: a timeout makes the run red, the exempt job's too, and any other
		// cancellation of a job that is not exempt restarts the run unless a job that is not
		// exempt timed out. The record holds no annotations, so where a cancelled job decides the
		// verdict, the verdict is unread.
		var besideRed, besideFailed, cancelled, exemptCancelled *job
		// The report job publishes the run's results and runs no test of the group, so a run that
		// failed in that job alone lands the staging (mergebot.StagingConfig.failedOnlyInReport).
		var reportRed, otherRed, reportUnread *job
		reportNamed := 0
		timedOut := false
		for i := range r.Jobs {
			j := &r.Jobs[i]
			conclusion := cievidence.Conclusion(j.Conclusion)
			exempt := actions.ExemptJob != "" && j.Name == actions.ExemptJob
			if actions.ReportJob != "" && j.Name == actions.ReportJob {
				reportNamed++
			}
			if conclusion.Class() != cievidence.ClassPass && conclusion.Class() != cievidence.ClassNoResult {
				switch {
				case actions.ReportJob == "" || j.Name != actions.ReportJob:
					otherRed = cmp.Or(otherRed, j)
				case j.Status == "completed" && j.Conclusion != "":
					reportRed = cmp.Or(reportRed, j)
				default:
					// A publisher still running, or with no conclusion read, ends no run.
					reportUnread = cmp.Or(reportUnread, j)
				}
			}
			switch {
			case conclusion.Class() == cievidence.ClassCancelled && exempt:
				exemptCancelled = cmp.Or(exemptCancelled, j)
			case conclusion.Class() == cievidence.ClassCancelled:
				cancelled = cmp.Or(cancelled, j)
			case conclusion.IsExactTimeout() && !exempt:
				timedOut = true
			}
			if j == ci || exempt {
				continue
			}
			switch conclusion.Class() {
			case cievidence.ClassPass, cievidence.ClassNoResult:
			case cievidence.ClassFail:
				besideRed, besideFailed = cmp.Or(besideRed, j), cmp.Or(besideFailed, j)
			default:
				besideRed = cmp.Or(besideRed, j)
			}
		}
		concluded := cmp.Or(ci.Conclusion, ci.Status)
		class := cievidence.Conclusion(ci.Conclusion).Class()
		run := cmp.Or(r.Run.Conclusion, r.Run.Status)
		runClass := cievidence.Conclusion(r.Run.Conclusion).Class()
		runFailed := ended && runClass == cievidence.ClassFail
		passed := mergebot.StagingVerdict(s.Verdict) == mergebot.StagingPassed
		failure := class == cievidence.ClassFail || besideFailed != nil || runFailed
		// ci passed, the report job did not, and no other job gives a verdict: the staging lands.
		// Where ci did not pass, the bot has no verdict to land on and leaves the run incomplete,
		// so this reading does not apply.
		reportAlone := reportRed != nil && otherRed == nil && reportUnread == nil && reportNamed == 1 &&
			ended && class == cievidence.ClassPass
		lands := mergebot.StagingVerdict(s.Verdict) == mergebot.StagingLands
		switch {
		case passed && class != cievidence.ClassPass:
			out.fail("the journal records staging %s's verdict %s, but run %d's %s job concluded %s, not success", s.ID, s.Verdict, id, ci.Name, concluded)
		case passed && besideRed != nil:
			out.fail("the journal records staging %s's verdict %s, but run %d's %s job concluded %s, which makes the run red", s.ID, s.Verdict, id, besideRed.Name, cmp.Or(besideRed.Conclusion, besideRed.Status))
		case passed && ended && runClass != cievidence.ClassPass:
			out.fail("the journal records staging %s's verdict %s, but run %d concluded %s, not success", s.ID, s.Verdict, id, run)
		case passed && exemptCancelled != nil:
			out.unread("the journal records staging %s's verdict %s, and run %d's exempt job %s was cancelled; a timeout of that job makes the run red, and the record holds no check-run annotations to show one", s.ID, s.Verdict, id, exemptCancelled.Name)
		case lands && class == cievidence.ClassNoResult:
			// A run whose ci gave no result gave no verdict either: the bot leaves it incomplete
			// and lands nothing. A failed ci can still land on a cause that names no member.
			out.fail("the journal records staging %s's verdict %s, but run %d's %s job concluded %s, so the run gave no verdict to land on", s.ID, s.Verdict, id, ci.Name, concluded)
		case reportUnread != nil && lands:
			out.unread("the journal records staging %s's verdict %s, and run %d's report job %s records no conclusion, so whether it failed is unread", s.ID, s.Verdict, id, reportUnread.Name)
		case reportAlone && !lands:
			out.fail("the journal records staging %s's verdict %s, but run %d failed in its report job %s alone, which lands the staging on %s's own result",
				s.ID, s.Verdict, id, reportRed.Name, ci.Name)
		case reportAlone:
		case !passed && cancelled != nil && !timedOut:
			out.unread("the journal records staging %s's verdict %s, and run %d's job %s was cancelled; the bot restarts the run for a cancellation and judges it red for a timeout, and the record holds no check-run annotations to show which", s.ID, s.Verdict, id, cancelled.Name)
		case !passed && !failure && exemptCancelled != nil:
			out.unread("the journal records staging %s's verdict %s, and run %d's exempt job %s was cancelled; only a timeout of that job makes the run red, and the record holds no check-run annotations to show one", s.ID, s.Verdict, id, exemptCancelled.Name)
		case !passed && !failure:
			out.fail("the journal records staging %s's verdict %s, but run %d's %s job concluded %s, not a failure", s.ID, s.Verdict, id, ci.Name, concluded)
		}
	}
}

func windowStepConclusion(steps []runStep, name string) cievidence.Conclusion {
	for _, step := range steps {
		if step.Name == name && step.Status == "completed" && step.Conclusion != nil {
			return cievidence.Conclusion(*step.Conclusion)
		}
	}
	return ""
}

func windowLossShown(ci job, buildStep string) bool {
	conclusion := cievidence.Conclusion(ci.Conclusion)
	if conclusion == cievidence.ConclusionCancelled {
		return true
	}
	build := slices.IndexFunc(ci.Steps, func(step runStep) bool { return step.Name == buildStep })
	failed := 0
	for index, step := range ci.Steps {
		if step.Conclusion != nil && cievidence.Conclusion(*step.Conclusion).IsExactFailure() {
			failed++
			if index < build {
				return true
			}
		}
	}
	return conclusion.IsExactFailure() && failed == 0
}

func activeIn(s *stagingRead, w *stagingWindowRecord) bool {
	if len(s.Pushes) > 0 && !slices.ContainsFunc(s.Pushes, func(p stagingPushRead) bool { return strings.HasPrefix(p.Ref, w.RefPrefix) }) {
		return false
	}
	in := func(at time.Time) bool { return !at.IsZero() && !at.Before(w.Since) && !at.After(w.Until) }
	return in(s.StartedAt) || slices.ContainsFunc(s.Pushes, func(p stagingPushRead) bool {
		return in(p.IntendedAt) || p.SentAt != nil && in(*p.SentAt)
	})
}

func checkWindowSettled(out *result, s *stagingRead, until time.Time) {
	verdict := mergebot.StagingVerdict(s.Verdict)
	switch {
	case verdict == "" || s.EndedAt == nil:
		out.fail("staging %s has not settled: its journal verdict is empty or it records no end", s.ID)
	case s.EndedAt.After(until):
		out.fail("staging %s settled at %s, after the window's end %s", s.ID, stamp(*s.EndedAt), stamp(until))
	case !slices.Contains(windowRunVerdicts, verdict) && !slices.Contains(windowCauses, verdict):
		out.unread("staging %s has verdict %q, which this check does not know", s.ID, s.Verdict)
	}
	for _, p := range s.Pushes {
		at := p.IntendedAt
		if p.SentAt != nil {
			at = *p.SentAt
		}
		if at.After(until) {
			out.fail("staging %s has not settled by the window's end: it pushed %s at %s, after %s", s.ID, p.Ref, stamp(at), stamp(until))
		}
	}
}
