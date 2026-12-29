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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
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
	// Why a cancelled job of this run has no annotations read, where GitHub refused to give them.
	AnnotationsUnread string `json:"annotations_unread,omitempty"`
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
		if out[i].JobsTotal == nil || *out[i].JobsTotal != len(out[i].Jobs) || !mergebot.SingleJobRun(actions, out[i].Jobs, jobName) {
			continue
		}
		// A refused annotation read leaves that job's annotations unread, which the verdict check
		// reads as the question it is, and ends no other run of the window.
		out[i].AnnotationsUnread = c.windowAnnotations(ctx, repo, out[i].Jobs)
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

// windowAnnotations reads the check-run annotation messages of each cancelled job, which the bot
// reads to tell a timeout from another cancellation (mergebotgithub.JobTimedOut). A job whose
// check-run URL names no check run gets none, as the bot reads none.
func (c *apiClient) windowAnnotations(ctx context.Context, repo string, jobs []job) string {
	unread := ""
	for i := range jobs {
		if cievidence.Conclusion(jobs[i].Conclusion).Class() != cievidence.ClassCancelled {
			continue
		}
		id := int64(0)
		if at := strings.LastIndex(jobs[i].CheckRunURL, "/check-runs/"); at >= 0 {
			id, _ = strconv.ParseInt(jobs[i].CheckRunURL[at+len("/check-runs/"):], 10, 64)
		}
		if id <= 0 {
			// The bot reads no annotations of such a job and treats it as cancelled.
			jobs[i].Annotations = new([]string{})
			continue
		}
		read, err := c.readListPages(ctx, listRead{source: fmt.Sprintf("job %s's check-run annotations", jobs[i].Name)},
			fmt.Sprintf("/repos/%s/check-runs/%d/annotations", repo, id))
		if err == nil {
			if incomplete := read.complete(); len(incomplete) > 0 {
				err = fmt.Errorf("%s: %s %s", incomplete[0].source, incomplete[0].path, incomplete[0].reason)
			}
		}
		var rows []struct {
			Message string `json:"message"`
		}
		if err == nil {
			rows, err = listDecode[struct {
				Message string `json:"message"`
			}](read)
		}
		if err != nil {
			unread = cmp.Or(unread, err.Error())
			continue
		}
		messages := make([]string, len(rows))
		for k, row := range rows {
			messages[k] = row.Message
		}
		jobs[i].Annotations = &messages
	}
	return unread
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
	switch {
	case len(r.Jobs) == 0:
		out.unread("run %d enumerated no attempt-1 jobs", id)
	case r.JobsTotal == nil:
		out.unread("run %d's attempt-1 jobs record no total_count, so the list may be partial", id)
	case *r.JobsTotal != len(r.Jobs):
		out.unread("run %d's attempt-1 jobs list %d of their total_count %d", id, len(r.Jobs), *r.JobsTotal)
	case !mergebot.SingleJobRun(actions, r.Jobs, jobName):
		names := make([]string, len(r.Jobs))
		for i, j := range r.Jobs {
			names[i] = j.Name
		}
		if actions.VerdictJob != "" && slices.Contains(names, actions.VerdictJob) && slices.Contains(names, actions.SingleJob) {
			out.fail("run %d lists the jobs %v, and the verdict job %s makes it a run of the split workflow, not of the one job %s", id, names, actions.VerdictJob, actions.SingleJob)
		} else {
			out.fail("run %d lists the jobs %v, not one job named %s", id, names, actions.SingleJob)
		}
	default:
		ci = &r.Jobs[slices.IndexFunc(r.Jobs, func(j job) bool { return j.Name == actions.SingleJob })]
		checkStagingRunJobs(out, id, r.Jobs, actions)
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
	if bep := r.BazelBEP; bep != nil && r.Run.HeadSHA != "" && bep.Identity == (cacheIdentity{RunID: id, HeadSHA: r.Run.HeadSHA}) {
		if !slices.ContainsFunc(bep.Invocations, func(i cacheInvocation) bool { return i.Command == "build" }) {
			out.unread("the %s artifact of run %d holds no build invocation, so the cache settings of the build before its test are unread", runner.BazelBEPArtifact, id)
		}
		if windowStepConclusion([]job{*ci}, buildStep) == cievidence.ConclusionSuccess && !slices.ContainsFunc(bep.Invocations, func(i cacheInvocation) bool { return i.Command == "test" }) {
			out.unread("run %d's %q step succeeded, and its %s artifact holds no test invocation, so the cache settings of its bazel test are unread", id, buildStep, runner.BazelBEPArtifact)
		}
		checkNativeCache(fmt.Sprintf("%s of run %d", runner.BazelBEPArtifact, id), bep.Invocations, out)
	} else {
		build := windowStepConclusion([]job{*ci}, buildStep)
		stepless := ci.Steps == nil
		switch {
		case evidence:
			out.fail("run %d is the run staging %s ended on with verdict %s, and it has no %s artifact of that run and commit", id, s.ID, s.Verdict, runner.BazelBEPArtifact)
		case !ended:
		case stepless:
			out.unread("run %d has no %s artifact, and its attempt-1 job record holds no steps, so its %q step and its loss are unread", id, runner.BazelBEPArtifact, buildStep)
		case build == cievidence.ConclusionSuccess || build == cievidence.ConclusionFailure:
			note := ""
			if lost {
				note = " (the journal records it lost)"
			}
			out.fail("run %d's %q step concluded %s, and the run has no %s artifact of that run and commit%s", id, buildStep, build, runner.BazelBEPArtifact, note)
		case lost && !windowLossShown([]job{*ci}, buildStep):
			out.fail("the journal records run %d lost and it has no %s artifact, but its attempt-1 record of job %s shows no failed step before %q, no cancellation and no lost runner", id, runner.BazelBEPArtifact, ci.Name, buildStep)
		}
	}
	if evidence {
		// A cancelled job whose record holds no check-run annotations may have reached its time
		// limit or not. Where the two readings judge the verdict differently, it is unread.
		unannotated := slices.IndexFunc(r.Jobs, func(j job) bool {
			return cievidence.Conclusion(j.Conclusion).Class() == cievidence.ClassCancelled && j.Annotations == nil
		})
		timedOut := func(j *job) bool {
			return j.Annotations != nil && mergebotgithub.JobTimedOut(*j.Annotations, j.StartedAt, j.CompletedAt)
		}
		finding, unread := windowVerdict(r, ci, s, actions, ended, timedOut)
		if unannotated >= 0 {
			asTimeout, _ := windowVerdict(r, ci, s, actions, ended, func(j *job) bool { return j.Annotations == nil || timedOut(j) })
			if (asTimeout == "") != (finding == "") {
				why := ""
				if r.AnnotationsUnread != "" {
					why = ": " + r.AnnotationsUnread
				}
				out.unread("the journal records staging %s's verdict %s, and it depends on whether run %d's cancelled job %s reached its time limit; the record holds no check-run annotations of that job to show it%s", s.ID, s.Verdict, id, r.Jobs[unannotated].Name, why)
				return
			}
		}
		switch {
		case finding == "":
		case unread:
			out.unread("%s", finding)
		default:
			out.fail("%s", finding)
		}
	}
}

// windowFailedInSetup reports whether the one-job run's job failed in a setup step, the way the
// bot reads one (mergebotgithub.RunFailuresOf): the first failed step is a setup step, and no step
// failed after the work step ran. A job that failed after its work step ran failed its test work,
// and the bot runs the group again for neither.
func windowFailedInSetup(j job, actions mergebot.StagingConfig) bool {
	if j.Status != "completed" || !cievidence.Conclusion(j.Conclusion).IsExactFailure() {
		return false
	}
	first, workRan, laterFailed := "", false, false
	for _, step := range j.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch class := cievidence.Conclusion(*step.Conclusion).Class(); class {
		case cievidence.ClassPass, cievidence.ClassNoResult:
			if first == "" && class == cievidence.ClassPass && !actions.IsSetupStep(step.Name, true) {
				workRan = true
			}
		case cievidence.ClassFail:
			if !cievidence.Conclusion(*step.Conclusion).IsExactFailure() {
				return false
			}
			if first == "" {
				first = step.Name
			} else {
				laterFailed = true
			}
		default:
			return false
		}
	}
	return first != "" && actions.IsSetupStep(first, true) && !(workRan && laterFailed)
}

// windowVerdict returns the finding against the verdict of staging s on its one-job run r, or ""
// where the bot gives that verdict on such a run. timedOut reports whether a cancelled job reached
// its time limit.
//
// The bot judges the run as follows (mergebot.StagingConfig.JudgeRun and recoveryOf, and
// mergebot.Bot.tryStagingTransition). A job that reached its time limit makes the run red, the
// exempt job's too. Any other cancellation of a job that is not exempt, or a lost runner of one (an
// exact failure with no failed step), restarts the run, unless a job that is not exempt timed out
// or the single job failed in its work step alone. A job that is not exempt and did not pass makes
// the run red, where the single job has a result. A completed run that failed is red, and a run
// that did not pass is never green.
func windowVerdict(r windowRun, ci *job, s *stagingRead, actions mergebot.StagingConfig, ended bool, timedOut func(*job) bool) (finding string, unread bool) {
	id := r.Run.ID
	conclusion := func(j *job) cievidence.Conclusion {
		c := cievidence.Conclusion(j.Conclusion)
		if c.Class() == cievidence.ClassCancelled && timedOut(j) {
			return cievidence.ConclusionTimedOut
		}
		return c
	}
	var besideRed, cancelled, timeout, exemptTimeout, anyTimeout *job
	// The report job publishes the run's results and runs no test of the group, so a run that
	// failed in that job alone lands the staging (mergebot.StagingConfig.failedOnlyInReport), and
	// neither its cancellation nor its time limit asks for a new push.
	var reportRed, otherRed, reportUnread *job
	// A name two jobs carry names no publisher: one of them may run tests of the group, and
	// nothing tells them apart. The bot reads the job only where its name is unique
	// (mergebot.StagingConfig.reportJobs), so the tallies below read it that way too.
	reportNamed := 0
	for _, j := range r.Jobs {
		if actions.ReportJob != "" && j.Name == actions.ReportJob {
			reportNamed++
		}
	}
	publisher := actions.ReportJob != "" && reportNamed == 1
	lost := func(j *job) bool {
		return cievidence.Conclusion(j.Conclusion).IsExactFailure() && !slices.ContainsFunc(j.Steps, func(step runStep) bool {
			return step.Conclusion != nil && cievidence.Conclusion(*step.Conclusion).IsExactFailure()
		})
	}
	for i := range r.Jobs {
		j := &r.Jobs[i]
		c := conclusion(j)
		exempt := actions.ExemptJob != "" && j.Name == actions.ExemptJob
		report := publisher && j.Name == actions.ReportJob
		if c.Class() != cievidence.ClassPass && c.Class() != cievidence.ClassNoResult {
			switch {
			case !report:
				otherRed = cmp.Or(otherRed, j)
			case j.Status == "completed" && j.Conclusion != "":
				reportRed = cmp.Or(reportRed, j)
			default:
				// A publisher still running, or with no conclusion read, ends no run.
				reportUnread = cmp.Or(reportUnread, j)
			}
		}
		if c.IsExactTimeout() {
			// Whichever job reached its time limit, the bot records the run's cause as unknown and
			// the staging splits (mergebot.Bot.tryStagingTransition), unless the publisher is the
			// run's only job that did not pass, which lands it.
			anyTimeout = cmp.Or(anyTimeout, j)
		}
		switch {
		case c.IsExactTimeout() && exempt:
			exemptTimeout = cmp.Or(exemptTimeout, j)
		case c.IsExactTimeout() && report:
		case c.IsExactTimeout():
			timeout = cmp.Or(timeout, j)
		case !exempt && !report && (c.Class() == cievidence.ClassCancelled || lost(j)):
			cancelled = cmp.Or(cancelled, j)
		}
		if j == ci || exempt {
			continue
		}
		switch c.Class() {
		case cievidence.ClassPass, cievidence.ClassNoResult:
		default:
			besideRed = cmp.Or(besideRed, j)
		}
	}
	concluded := cmp.Or(ci.Conclusion, ci.Status)
	class := conclusion(ci).Class()
	run := cmp.Or(r.Run.Conclusion, r.Run.Status)
	runClass := cievidence.Conclusion(r.Run.Conclusion).Class()
	// The bot runs the group again for a cancelled job that is not the report job, and for a
	// failure of ci before its work step: a failed setup step, or a failure with no failed step,
	// the lost runner (mergebot.StagingConfig.recoveryOf).
	//
	// This tally keeps the narrower timeout, not anyTimeout, and the difference is deliberate.
	// mergebot.Bot.tryStagingTransition asks recoveryOf for a restart before it judges the run,
	// and recoveryOf passes over the report job and the exempt job before it reads a time limit,
	// so the time limit of either stops no restart: the bot pushes the staging again. Only the
	// time limit of another job keeps the run as it is. The verdict rules below read anyTimeout,
	// because every time limit, the report job's too, makes the recorded cause unknown.
	setupFailure := windowFailedInSetup(*ci, actions)
	restart := (cancelled != nil || setupFailure) && timeout == nil && !windowWorkStepFailure(*ci, actions)
	judged := ci.Conclusion != "" && class != cievidence.ClassNoResult
	red := judged && (class != cievidence.ClassPass || besideRed != nil) || ended && runClass == cievidence.ClassFail || anyTimeout != nil
	if mergebot.StagingVerdict(s.Verdict) == mergebot.StagingPassed {
		switch {
		case class != cievidence.ClassPass:
			return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d's %s job concluded %s, not success", s.ID, s.Verdict, id, ci.Name, concluded), false
		case besideRed != nil:
			return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d's %s job concluded %s, which makes the run red", s.ID, s.Verdict, id, besideRed.Name, cmp.Or(besideRed.Conclusion, besideRed.Status)), false
		case ended && runClass != cievidence.ClassPass:
			return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d concluded %s, not success", s.ID, s.Verdict, id, run), false
		case exemptTimeout != nil:
			return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d's job %s reached its time limit, which makes the run red", s.ID, s.Verdict, id, exemptTimeout.Name), false
		}
		return "", false
	}
	// Where ci did not pass, the bot has no verdict to land on and leaves the run incomplete, so
	// the report job's failure decides nothing.
	reportAlone := reportRed != nil && otherRed == nil && reportUnread == nil &&
		ended && class == cievidence.ClassPass
	lands := mergebot.StagingVerdict(s.Verdict) == mergebot.StagingLands
	leaves := mergebot.StagingVerdict(s.Verdict) == mergebot.StagingLeaves
	switch {
	case lands && class == cievidence.ClassNoResult:
		// A run whose ci gave no result gave no verdict either: the bot leaves it incomplete and
		// lands nothing. A failed ci can still land on a cause that names no member.
		return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d's %s job concluded %s, so the run gave no verdict to land on", s.ID, s.Verdict, id, ci.Name, concluded), false
	case reportUnread != nil && lands:
		return fmt.Sprintf("the journal records staging %s's verdict %s, and run %d's report job %s records no conclusion, so whether it failed is unread", s.ID, s.Verdict, id, reportUnread.Name), true
	case reportAlone && !lands:
		return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d failed in its report job %s alone, which lands the staging on %s's own result",
			s.ID, s.Verdict, id, reportRed.Name, ci.Name), false
	case reportAlone:
		return "", false
	case anyTimeout != nil && (lands || leaves):
		// A job that reached its time limit makes the bot's cause unknown, whichever job it is, so
		// the staging splits and no member leaves on its own failure
		// (mergebot.Bot.tryStagingTransition). A run that did not pass in the publisher alone
		// lands before this, since its cause is complete and names no member.
		return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d's job %s reached its time limit, which makes the bot's cause unknown", s.ID, s.Verdict, id, anyTimeout.Name), false
	case restart && cancelled != nil:
		return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d's job %s %s, and the bot restarts such a run", s.ID, s.Verdict, id, cancelled.Name,
			map[bool]string{true: "lost its runner", false: "was cancelled before its time limit"}[lost(cancelled)]), false
	case restart:
		return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d's %s job failed before its work step, and the bot runs the group again", s.ID, s.Verdict, id, ci.Name), false
	case !red:
		return fmt.Sprintf("the journal records staging %s's verdict %s, but run %d's %s job concluded %s, not a failure", s.ID, s.Verdict, id, ci.Name, concluded), false
	}
	return "", false
}

// windowWorkStepFailure reports whether the single job failed exactly in its work step and in no
// other step, which stops the bot from restarting the run for a cancelled job beside it
// (mergebotgithub's reading of a job that failed in the groups step). The work step is the
// configured failed-targets step or build step, as the bot's own configuration names it.
func windowWorkStepFailure(ci job, actions mergebot.StagingConfig) bool {
	if ci.Status != "completed" || !cievidence.Conclusion(ci.Conclusion).IsExactFailure() || len(ci.Steps) == 0 {
		return false
	}
	failed := false
	for _, step := range ci.Steps {
		if step.Status != "completed" || step.Conclusion == nil {
			return false
		}
		switch c := cievidence.Conclusion(*step.Conclusion); c.Class() {
		case cievidence.ClassPass, cievidence.ClassNoResult:
		case cievidence.ClassFail:
			work := actions.FailedTargetsStep != "" && step.Name == actions.FailedTargetsStep ||
				actions.SingleJob != "" && ci.Name == actions.SingleJob && actions.BuildStep != "" && step.Name == actions.BuildStep
			if failed || !c.IsExactFailure() || !work {
				return false
			}
			failed = true
		default:
			return false
		}
	}
	return failed
}

func windowStepConclusion(jobs []job, name string) cievidence.Conclusion {
	for _, j := range jobs {
		for _, step := range j.Steps {
			if step.Name == name && step.Status == "completed" && step.Conclusion != nil {
				return cievidence.Conclusion(*step.Conclusion)
			}
		}
	}
	return ""
}

func windowLossShown(jobs []job, buildStep string) bool {
	for _, j := range jobs {
		conclusion := cievidence.Conclusion(j.Conclusion)
		if conclusion == cievidence.ConclusionCancelled {
			return true
		}
		build := slices.IndexFunc(j.Steps, func(step runStep) bool { return step.Name == buildStep })
		failed := 0
		for i, step := range j.Steps {
			if step.Conclusion != nil && cievidence.Conclusion(*step.Conclusion).IsExactFailure() {
				failed++
				if i < build {
					return true
				}
			}
		}
		if conclusion.IsExactFailure() && failed == 0 {
			return true
		}
	}
	return false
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
