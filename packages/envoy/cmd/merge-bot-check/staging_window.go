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
	Actions        *stagingConfig `json:"actions,omitempty"`
	BuildStep      string         `json:"build_step,omitempty"`
	Repo           string         `json:"repo"`
	Bot            *runActor      `json:"bot,omitempty"`
	RefPrefix      string         `json:"ref_prefix"`
	Since          time.Time      `json:"since"`
	Until          time.Time      `json:"until"`
	ActivityReadTo *time.Time     `json:"activity_read_to"`
	Pushes         []windowPush   `json:"pushes"`
	Journal        []stagingRead  `json:"journal"`
	SharedCache    string         `json:"shared_cache,omitempty"`
	// StagingChecks is the deployment's own list of the checks a staging commit must pass
	// (--staging-check); nil is the default list, from the rules.
	StagingChecks []string `json:"staging_checks,omitempty"`
	// Rulesets is each ruleset of the repository on its branches as GitHub listed it at the read,
	// with the versions of its history from the one in force at the window's start on
	// (dayRulesets): the rules in force at each verdict. Nil is not read; RulesetsError names a read
	// that failed.
	Rulesets      []dayRuleset `json:"rulesets"`
	RulesetsError string       `json:"rulesets_error,omitempty"`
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
	// Checks is what spec R21's verdict reads at the run's commit: the rules, and the check runs and
	// statuses there.
	Checks *stagingChecks `json:"checks,omitempty"`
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
	bot := suppliedBot(o)
	w.Repo, w.RefPrefix, w.Actions, w.Bot, w.SharedCache, w.StagingChecks = o.repo, o.refPrefix, o.actions, &bot, o.sharedCache, o.stagingChecks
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
	// The rulesets, so that each verdict is read under the rules in force at its time. A version
	// made at the window's end is in force at a verdict then.
	if w.Rulesets, err = c.dayRulesets(ctx, w.Repo, w.Since, w.Until.Add(time.Second)); err != nil {
		w.Rulesets, w.RulesetsError = nil, err.Error()
	}
	// The checks at each commit a run of the workflow tested, read once per commit under the rules
	// read once for the window: the verdict of spec R21 that the journal's verdict is compared with.
	checks := map[string]*stagingChecks{}
	var branch string
	var rules []branchRule
	var rulesErr error
	rulesRead := false
	for i := range w.Pushes {
		if w.Pushes[i].Runs, w.Pushes[i].RunsTotal, err = c.windowRuns(ctx, w.Repo, *w.Actions, w.Pushes[i]); err != nil {
			return err
		}
		for j := range w.Pushes[i].Runs {
			r := &w.Pushes[i].Runs[j]
			sha := r.Run.HeadSHA
			if r.Run.Path != workflowPath(w.Actions.Workflow) || !stagingCommit(sha) || stagingCIIndex(r.Jobs, *w.Actions) < 0 {
				continue
			}
			if checks[sha] == nil {
				if !rulesRead {
					branch, rules, rulesErr = c.readStagingRules(ctx, w.Repo)
					rulesRead = true
				}
				checks[sha] = c.readCommitChecks(ctx, w.Repo, sha, branch, rules, rulesErr)
			}
			r.Checks = checks[sha]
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

func (c *apiClient) windowRuns(ctx context.Context, repo string, actions stagingConfig, p windowPush) ([]windowRun, *int, error) {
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

func stagingWindowStep(actions *stagingConfig, recorded, supplied string) (string, error) {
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

func (w *stagingWindowRecord) replaySelector(name, supplied string) error {
	var recorded string
	switch name {
	case "ref-prefix":
		recorded = w.RefPrefix
		if supplied == recorded {
			return nil
		}
	case "since", "until":
		bound := w.Since
		if name == "until" {
			bound = w.Until
		}
		if at, err := time.Parse(time.RFC3339, supplied); err == nil && at.Equal(bound) {
			return nil
		}
		recorded = bound.UTC().Format(time.RFC3339Nano)
	case "run", "sha", "forbid-job":
		return fmt.Errorf("--%s %q differs from the window record, which has no recorded %s", name, supplied, name)
	default:
		return nil
	}
	return fmt.Errorf("--%s %q differs from the recorded %s %q", name, supplied, name, recorded)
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
	if failBotNames(&out, actions) {
		return out
	}
	bot, err := recordedBotActor(w.Bot)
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
	required, _ := recordedSharedCache(&out, w.SharedCache)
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
		ciRuns += checkWindowPush(&out, p, at, bot, workflow, *actions, buildStep, required, w)
	}
	verdicts := map[string]int{}
	for _, s := range stagings {
		checkWindowSettled(&out, s, w.Until)
		checkWindowRepushes(&out, w, s, workflow)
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

// stagingRunLimit is how long the bot waits for the listed checks of a sent staging push while its
// run has not completed (#20564 mergebot.StagingRunLimit).
const stagingRunLimit = 6 * time.Hour

// windowUnreadWorks are the lost works the bot names where it could not read the listed checks,
// the push run's jobs or the run's failure evidence until its wait for the listed checks ended
// (#20564 mergebot unreadChecksWork, unreadJobsWork and unreadEvidenceWork).
var windowUnreadWorks = []string{
	"the listed checks could not be read",
	"the push run's jobs could not be read",
	"the push run's failure evidence could not be read",
}

// cancelCheckWait is the deployment's wait for a listed check (the bot's Bot.CheckWait) at the
// time the bot stored cancel c: the bot waits twice that from the end of the push's run. Dispatch's
// recording of a cancel holds no such wait yet, so it gives none.
func cancelCheckWait(c *stagingPushCancel) (time.Duration, bool) {
	return 0, false
}

// checkWindowRepushes judges each push of staging s that another push of it followed: the bot gave
// the push up, stored its lost work (its cancel), each with the time it stored it, and tested the
// commit again (#20564 mergebot githubGroupTester.step).
func checkWindowRepushes(out *result, w *stagingWindowRecord, s *stagingRead, workflow string) {
	for _, p := range s.Pushes {
		if slices.ContainsFunc(s.Pushes, func(later stagingPushRead) bool { return later.N > p.N }) {
			checkWindowRepush(out, w, s, p, workflow)
		}
	}
}

// windowRepush is push p of staging s, which another push followed, as the window reads it: the
// time the bot gave it up (the earliest time of its cancel's works), its send, GitHub's run of it
// (run, nil where GitHub lists none; runUnread, why it is unread where it is), and the listed
// checks at the staging commit as they stood when the bot gave it up.
type windowRepush struct {
	out       *result
	s         *stagingRead
	p         stagingPushRead
	gaveUp    time.Time
	sent      time.Time
	run       *windowRun
	runUnread string
	listed    listedReading
}

// checkWindowRepush judges push p of staging s by its cancel. A push that the bot tested again as
// runs_again is judged by its cause (runsAgain); else each lost work by what it names: start; the
// end of the push's workflow run; a read that failed until the wait for the listed checks ended, or
// a listed check that still waited when the bot gave the push up (wait); else a job of the push's
// run. A recording with no cancel, or no time of the send or of each work, leaves the push unread.
func checkWindowRepush(out *result, w *stagingWindowRecord, s *stagingRead, p stagingPushRead, workflow string) {
	recording := fmt.Sprintf("the recording of push %d of staging %s", p.N, s.ID)
	c := p.Cancel
	switch {
	case c == nil:
		out.unread("%s has no cancel, so why and when the bot tested its commit again is unread", recording)
		return
	case len(c.Works) == 0 || slices.ContainsFunc(c.Works, func(work stagingPushCancelWork) bool { return work.ObservedAt.IsZero() }):
		out.unread("%s has a cancel that gives no time for each of its works, so when the bot gave the push up is unread", recording)
		return
	case p.SentAt == nil:
		out.unread("%s has no sent_at, so the bot's wait for it is unread", recording)
		return
	}
	r := windowRepush{out: out, s: s, p: p, sent: *p.SentAt}
	r.gaveUp = slices.MinFunc(c.Works, func(a, b stagingPushCancelWork) int { return a.ObservedAt.Compare(b.ObservedAt) }).ObservedAt
	r.run, r.runUnread = windowPushRun(w, p, workflow)
	checks := windowChecksAt(w, s.SHA)
	if r.run != nil && r.run.Checks != nil {
		checks = r.run.Checks
	}
	since := p.IntendedAt
	if since.IsZero() {
		since = r.sent
	}
	r.listed = w.listedAt(checks, s.SHA, checksScope{at: r.gaveUp, when: fmt.Sprintf("the time the bot gave up push %d", p.N), branch: p.Ref, since: since})
	// A reason that an earlier build did not store (null) is no runs_again: the push is judged by
	// its works, as the bot reads such lost work as an outside cancel's.
	if c.Reason != nil && *c.Reason == mergebot.PushRunsAgain {
		r.runsAgain()
		return
	}
	for _, work := range c.Works {
		switch {
		case work.Work == "start":
			r.start()
		case strings.HasPrefix(work.Work, "workflow (") && strings.HasSuffix(work.Work, ")"):
			r.workflow(work.Work, strings.TrimSuffix(strings.TrimPrefix(work.Work, "workflow ("), ")"))
		case slices.Contains(windowUnreadWorks, work.Work), r.listed.waits(work.Work):
			r.wait(work.Work)
		default:
			r.job(work.Work)
		}
	}
}

// gave is the sentence of the bot's give-up of the push for work.
func (r windowRepush) gave(work string) string {
	return fmt.Sprintf("the bot gave up push %d of staging %s at %s for work %q", r.p.N, r.s.ID, stamp(r.gaveUp), work)
}

// start judges the work start: the bot found no run of the push, which it takes for lost only once
// the start grace after the send (mergebot.StagingRunGrace) ended while no listed check ran.
func (r windowRepush) start() {
	gave := r.gave("start")
	grace := r.sent.Add(mergebot.StagingRunGrace)
	running, unread := r.listed.of(listedRunning), r.listed.of(listedUnread)
	switch {
	case r.gaveUp.Before(grace):
		r.out.fail("%s, before the start grace ended at %s, %s after its send at %s", gave, stamp(grace), mergebot.StagingRunGrace, stamp(r.sent))
	case r.listed.unread() != "":
		r.out.unread("%s, and whether a listed check ran then is unread: %s", gave, r.listed.unread())
	case len(running) > 0:
		r.out.fail("%s, but a listed check ran then: %s", gave, strings.Join(running, "; "))
	case len(unread) > 0:
		r.out.unread("%s, and whether a listed check ran then is unread: %s", gave, strings.Join(unread, "; "))
	}
}

// workflow judges the work "workflow (conclusion)": the push's run ended with no result, with that
// conclusion, which GitHub's run of the push must give.
func (r windowRepush) workflow(work, conclusion string) {
	gave := r.gave(work)
	switch {
	case r.runUnread != "":
		r.out.unread("%s, and %s", gave, r.runUnread)
	case r.run == nil:
		r.out.fail("%s, but GitHub lists no run of the push", gave)
	case r.run.Run.Status != "completed":
		r.out.unread("%s, and run %d of the push is %q at the read", gave, r.run.Run.ID, r.run.Run.Status)
	case r.run.Run.Conclusion != conclusion:
		r.out.fail("%s, but run %d of the push concluded %s", gave, r.run.Run.ID, r.run.Run.Conclusion)
	}
}

// job judges a work that names a job of the push's run: the bot names a job that was cancelled,
// whose runner was lost, or that failed where it takes the failure for lost work (mergebot
// recoveryOf), so GitHub's job must have ended cancelled or failed. A work that names neither such
// a job nor a listed check that still waited when the bot gave the push up is one this check cannot
// judge.
func (r windowRepush) job(work string) {
	gave := r.gave(work)
	switch {
	case r.runUnread != "":
		r.out.unread("%s, and %s", gave, r.runUnread)
		return
	case r.run == nil:
		r.out.unread("%s, which names no listed check that the bot waited for then, and GitHub lists no run of the push, so this check cannot judge it", gave)
		return
	case r.run.JobsTotal == nil || *r.run.JobsTotal != len(r.run.Jobs):
		r.out.unread("%s, and run %d's attempt-1 jobs were not read in full", gave, r.run.Run.ID)
		return
	}
	id := r.run.Run.ID
	i := slices.IndexFunc(r.run.Jobs, func(j job) bool { return j.Name == work })
	if i < 0 {
		r.out.unread("%s, which names no job of run %d and no listed check that the bot waited for then, so this check cannot judge it", gave, id)
		return
	}
	ran := r.run.Jobs[i]
	conclusion := cievidence.Conclusion(ran.Conclusion)
	switch {
	case ran.Status != "completed" || !conclusion.Ended():
		r.out.unread("%s, and job %s of run %d has not ended at the read", gave, work, id)
	case conclusion.Class() == cievidence.ClassCancelled || conclusion.IsExactFailure():
		// GitHub's job shows the lost work.
	case r.listed.unread() != "":
		r.out.unread("%s, and job %s of run %d concluded %s; whether a listed check of that name still waited then is unread: %s", gave, work, id, ran.Conclusion, r.listed.unread())
	default:
		r.out.fail("%s, but job %s of run %d concluded %s, which is no lost or cancelled work", gave, work, id, ran.Conclusion)
	}
}

// wait judges a work that the bot names only once its wait for the listed checks ended: a listed
// check still missing or running, or a read that still failed. The bot waits twice the deployment's
// wait for a listed check (cancelCheckWait) from the end of the push's run: the earlier of its sight
// of that end (completed_at) and GitHub's end of the run, where that is after the send. With no end
// in the recording it waits, for a run it bound, up to the run limit after the send
// (stagingRunLimit), or the start grace and both waits where it could not read that run then; and
// for a run it never bound, the start grace (mergebot.StagingRunGrace) and both waits.
func (r windowRepush) wait(work string) {
	gave := r.gave(work)
	recording := fmt.Sprintf("the recording of push %d of staging %s", r.p.N, r.s.ID)
	wait, waitRead := cancelCheckWait(r.p.Cancel)
	var from time.Time
	var what string
	if r.p.CompletedAt != nil {
		from, what = *r.p.CompletedAt, fmt.Sprintf("when the bot saw run %d end", r.p.Run)
		switch end := r.run; {
		case end != nil && end.Run.Status == "completed" && end.Run.UpdatedAt.After(r.sent) && end.Run.UpdatedAt.Before(from):
			from, what = end.Run.UpdatedAt, fmt.Sprintf("when run %d ended on GitHub", end.Run.ID)
		case r.runUnread != "" && r.gaveUp.Before(from.Add(2*wait)):
			r.out.unread("%s, before the recording's completed_at %s, and %s, so whether its wait had begun then is unread", gave, stamp(from), r.runUnread)
			return
		}
	} else {
		grace := r.sent.Add(mergebot.StagingRunGrace)
		switch {
		case r.gaveUp.Before(grace):
			r.out.fail("%s, before the start grace ended at %s, %s after its send at %s, and the recording holds no end of its run", gave, stamp(grace), mergebot.StagingRunGrace, stamp(r.sent))
			return
		case r.p.Run == 0:
			from, what = grace, "the end of the start grace, as the bot bound no run of the push"
		case !r.gaveUp.Before(r.sent.Add(stagingRunLimit)):
			return
		case waitRead && r.gaveUp.Before(grace.Add(2*wait)):
			r.out.fail("%s, before %s, the start grace and twice the check wait %s after its send, and the recording holds no end of run %d", gave, stamp(grace.Add(2*wait)), wait, r.p.Run)
			return
		default:
			r.out.unread("%s has no completed_at, so whether the bot gave it up at %s for work %q only after its wait is unread: it waits %s after the send while it sees run %d run, "+
				"and the start grace and twice the check wait where it cannot read the run", recording, stamp(r.gaveUp), work, stagingRunLimit, r.p.Run)
			return
		}
	}
	switch {
	case r.gaveUp.Before(from):
		r.out.fail("%s, before its wait for the listed checks began at %s, %s", gave, stamp(from), what)
	case !waitRead:
		r.out.unread("%s has no check_wait, so whether the bot gave it up at %s for work %q only after its wait, twice the check wait from %s, is unread", recording, stamp(r.gaveUp), work, stamp(from))
	case r.gaveUp.Before(from.Add(2 * wait)):
		r.out.fail("%s, before its wait for the listed checks ended at %s, twice the check wait %s from %s, %s", gave, stamp(from.Add(2*wait)), wait, stamp(from), what)
	}
}

// runsAgain judges a push that the bot tested again as runs_again: its cause took the failure of a
// red run for no result of the group (mergebot CauseRunsAgain). The run is red where a listed check
// failed, as the bot waits for no other once one failed, or where the run ended at a job's time
// limit (the push's timed_out) while no listed check still waited and not every one passed
// (mergebot checksJudgement.State and judgeStagingChecksRun's stored timeout).
func (r windowRepush) runsAgain() {
	again := fmt.Sprintf("the bot tested the commit of push %d of staging %s again at %s as runs_again", r.p.N, r.s.ID, stamp(r.gaveUp))
	noPass := r.listed.of(listedNoPass)
	waiting, unread := r.listed.of(listedAbsent, listedRunning), r.listed.of(listedUnread)
	switch {
	case r.listed.unread() != "":
		r.out.unread("%s, and the listed checks then are unread: %s", again, r.listed.unread())
	case len(r.listed.of(listedFailed)) > 0:
		// A listed check failed: the run is red.
	case len(waiting) > 0:
		r.out.fail("%s, but a listed check still waited then: %s", again, strings.Join(waiting, "; "))
	case len(unread) > 0:
		r.out.unread("%s, and the listed checks then are unread: %s", again, strings.Join(unread, "; "))
	case len(r.p.TimedOut) > 0 && len(noPass) > 0:
		// The run ended at a job's time limit, and the bot takes that for the failure.
	case len(noPass) > 0:
		r.out.fail("%s, but no listed check had failed then: %s", again, strings.Join(noPass, "; "))
	default:
		r.out.fail("%s, but every listed check had passed then", again)
	}
}

// windowPushRun is GitHub's run of workflow at push p as the window read it: the run the journal
// names, or the one run of the workflow at the push where the journal names none; nil where GitHub
// lists none. It gives why the run is unread where it is.
func windowPushRun(w *stagingWindowRecord, p stagingPushRead, workflow string) (*windowRun, string) {
	i := slices.IndexFunc(w.Pushes, func(a windowPush) bool { return a.branch() == p.Ref })
	if i < 0 {
		return nil, fmt.Sprintf("GitHub's repository activity as read lists no push of %s", p.Ref)
	}
	a := &w.Pushes[i]
	if a.Runs == nil || a.RunsTotal == nil || *a.RunsTotal != len(a.Runs) {
		return nil, fmt.Sprintf("the runs at the push of %s were not read in full", p.Ref)
	}
	var found *windowRun
	for j := range a.Runs {
		if r := &a.Runs[j]; r.Run.Path == workflow && (p.Run == 0 || r.Run.ID == p.Run) {
			if found != nil {
				return nil, fmt.Sprintf("the push of %s started several runs of %s", p.Ref, workflow)
			}
			found = r
		}
	}
	return found, ""
}

// windowChecksAt is the checks the window read at commit sha: it reads them once for each commit
// and keeps them with each run at it.
func windowChecksAt(w *stagingWindowRecord, sha string) *stagingChecks {
	for _, p := range w.Pushes {
		for _, r := range p.Runs {
			if r.Run.HeadSHA == sha && r.Checks != nil {
				return r.Checks
			}
		}
	}
	return nil
}

// listedAt reads the checks of the list at commit sha as they stood at scope.at (readListedChecks),
// under the rules in force then (rulesAt).
func (w *stagingWindowRecord) listedAt(checks *stagingChecks, sha string, scope checksScope) listedReading {
	if checks != nil && checks.ReadError == "" && checks.Rules != nil {
		rules, why := w.rulesAt(checks.Rules, checks.Branch, scope.at)
		if why != "" {
			return listedReading{notRead: why}
		}
		then := *checks
		then.Rules = rules
		checks = &then
	}
	return readListedChecks(checks, w.StagingChecks, sha, scope)
}

func checkWindowPush(out *result, p windowPush, at windowJournalPush, bot runActor, workflow string, actions stagingConfig, buildStep string, required bool, w *stagingWindowRecord) int {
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
		checkWindowRun(out, p, r, at, bot, workflow, actions, buildStep, required, w)
	}
	switch {
	case n == 0:
		out.fail("%s started no run of %s", subject, workflow)
	case n > 1:
		out.fail("%s started %d runs of %s, not one", subject, n, workflow)
	}
	return n
}

func checkWindowRun(out *result, p windowPush, r windowRun, at windowJournalPush, bot runActor, workflow string, actions stagingConfig, buildStep string, required bool, w *stagingWindowRecord) {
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
	checkBotActor(out, fmt.Sprintf("run %d actor", id), r.Run.Actor, bot)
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
		out.fail("run %d lists the jobs %v, not one job named %s", id, names, singleJobLayout(actions))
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
		// A job cancelled, or whose runner died, before the step started lists the other steps
		// and not that one: such a run needs the step only when a verdict rests on it.
		case steps == 0 && (r.BazelBEP != nil || ci.Steps != nil && (evidence || !windowLossShown(*ci, buildStep))):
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
	conclusion := cievidence.Conclusion(ci.Conclusion)
	if ci.Status != "" && (ci.Status != "completed" || !conclusion.Ended()) {
		out.unread("run %d's %s job is not completed with a conclusion", id, ci.Name)
	} else if conclusion.Class() == cievidence.ClassNoResult {
		out.fail("run %d's %s job concluded %s without a result", id, ci.Name, ci.Conclusion)
	}
	build := windowStepConclusion(ci.Steps, buildStep)
	packageSuccess := len(r.Jobs) > 1 && conclusion == cievidence.ConclusionSuccess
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
		checkNativeCache(fmt.Sprintf("%s of run %d", runner.BazelBEPArtifact, id), bep.Invocations, required, out)
	} else {
		switch {
		case evidence:
			out.fail("run %d is the run staging %s ended on with verdict %s, and it has no %s artifact of that run and commit", id, s.ID, s.Verdict, runner.BazelBEPArtifact)
		case !ended:
		case packageSuccess:
			out.fail("run %d's %s job succeeded, but the run has no %s artifact of that run and commit", id, ci.Name, runner.BazelBEPArtifact)
		case ci.Steps == nil:
			out.unread("run %d has no %s artifact, and its attempt-1 job record holds no steps, so its %q step and its loss are unread", id, runner.BazelBEPArtifact, buildStep)
		case build == cievidence.ConclusionSuccess || build == cievidence.ConclusionFailure:
			note := ""
			if lost {
				note = " (the journal records it lost)"
			}
			out.fail("run %d's %q step concluded %s, and the run has no %s artifact of that run and commit%s", id, buildStep, build, runner.BazelBEPArtifact, note)
		case lost && !windowLossShown(*ci, buildStep):
			out.fail("the journal records run %d lost and it has no %s artifact, but its attempt-1 job record shows no failed step before %q, no cancelled job and no lost runner", id, runner.BazelBEPArtifact, buildStep)
		}
	}
	if evidence {
		if !cievidence.Conclusion(r.Run.Conclusion).Ended() {
			out.unread("run %d has no completed conclusion", id)
		}
		// The verdict is read at the staging's commit alone: a run of another commit fails above, and
		// its checks are not the staging's.
		if r.Run.HeadSHA == s.SHA {
			timedOut := cievidence.Conclusion(r.Run.Conclusion) == cievidence.ConclusionCancelled &&
				slices.ContainsFunc(r.Jobs, func(j job) bool { return cievidence.Conclusion(j.Conclusion).IsExactTimeout() })
			checkWindowVerdict(out, w, s, at.push, id, r.Checks, s.SHA, timedOut)
		}
	}
}

// checkWindowVerdict compares the verdict the bot's journal records for staging s with the verdict
// of spec R21 at the commit of run id, the run of push the staging ended on: the checks of the list
// at that commit as they stood at the journal's time of the verdict, under the rules in force then
// (rulesAt), and, where the staging pushed more than once, those of push
// (readListedChecks), not the run's conclusion or its verdict job's. The bot gives a run's verdict only once no listed check is one
// it waits for, absent or still running (#20564 mergebot githubGroupTester.step). A passed staging
// needs each of them to pass and one to succeed. Any other verdict a run gives (lands, leaves,
// splits or unknown) is a failure of the group, and needs one of them to fail: one that ended with
// no result, or a list with no success, is no failure, and the bot gives such a run no result
// (mergebot.judgeStagingChecks), which sends no pull request out of its group. The one exception is
// a run that ended at a job's time limit, timedOut: the run concluded cancelled with a job
// timed_out, and the bot takes that for the failure where no listed check still runs and not each
// passed (mergebot judgeStagingChecksRun's stored timeout). Checks that were not read, or that the
// reading cannot tell, leave the comparison unread. The time of the verdict is tested_at for a
// passed or lands verdict, the time the bot stored it (in land mode the staging ends only after the
// landing, mergebotstore EndStaging), and ended_at for any other; a passed or lands verdict whose
// recording has no tested_at is unread.
func checkWindowVerdict(out *result, w *stagingWindowRecord, s *stagingRead, push stagingPushRead, id int64, checks *stagingChecks, sha string, timedOut bool) {
	unread := func(reasons ...string) {
		for _, reason := range reasons {
			out.unread("the verdict of staging %s is unread at run %d's commit: %s", s.ID, id, reason)
		}
	}
	at := s.EndedAt
	switch verdict := mergebot.StagingVerdict(s.Verdict); {
	case verdict == mergebot.StagingPassed || verdict == mergebot.StagingLands:
		if s.TestedAt == nil {
			unread(fmt.Sprintf("staging %s %s but its recording has no tested_at", s.ID, s.Verdict))
			return
		}
		at = s.TestedAt
	case at == nil:
		unread("the journal records no time of the verdict")
		return
	}
	scope := checksScope{at: *at}
	if len(s.Pushes) >= 2 {
		scope.branch, scope.since = push.Ref, push.IntendedAt
		if scope.since.IsZero() && push.SentAt != nil {
			scope.since = *push.SentAt
		}
	}
	listed := w.listedAt(checks, sha, scope)
	passed := mergebot.StagingVerdict(s.Verdict) == mergebot.StagingPassed
	failed, noPass := listed.of(listedFailed), listed.of(listedNoPass)
	waiting, unreadLines := listed.of(listedAbsent, listedRunning), listed.of(listedUnread)
	switch {
	case passed && len(failed)+len(noPass)+len(waiting) > 0:
		out.fail("the journal records staging %s's verdict %s, but run %d's commit has no pass by its listed checks: %s", s.ID, s.Verdict, id,
			strings.Join(listed.of(listedFailed, listedNoPass, listedAbsent, listedRunning), "; "))
	case listed.unread() != "":
		unread(listed.unread())
	case len(unreadLines) > 0 && (passed || len(failed) == 0):
		unread(unreadLines...)
	case passed, len(failed) > 0:
		// A failed listed check fails the group; the bot waits for no check once one failed.
	case len(waiting) > 0:
		out.fail("the journal records staging %s's verdict %s, but no listed check failed at run %d's commit %s: %s", s.ID, s.Verdict, id, sha, strings.Join(waiting, "; "))
	case timedOut && len(noPass) > 0:
		// The run ended at a job's time limit, and the bot takes that for the failure.
	case len(noPass) > 0:
		out.fail("the journal records staging %s's verdict %s, but no listed check failed at run %d's commit %s: %s", s.ID, s.Verdict, id, sha, strings.Join(noPass, "; "))
	default:
		out.fail("the journal records staging %s's verdict %s, but every listed check passed at run %d's commit %s", s.ID, s.Verdict, id, sha)
	}
}

// rulesAt is the rules of the default branch branch in force at t, by the rulesets the window read:
// read, the rules as read, where no ruleset changed after t; else the rules of the version of each
// ruleset in force at t that applies to the branch. It gives why those rules are unread where they
// are: the rulesets were not read, or a ruleset that stood at t has no version in force then that
// the check can apply.
func (w *stagingWindowRecord) rulesAt(read []branchRule, branch string, t time.Time) ([]branchRule, string) {
	unread := func(format string, args ...any) ([]branchRule, string) {
		return nil, fmt.Sprintf("the rules in force at %s are unread: ", stamp(t)) + fmt.Sprintf(format, args...)
	}
	switch {
	case w.RulesetsError != "":
		return unread("%s", w.RulesetsError)
	case w.Rulesets == nil:
		return unread("the record holds no rulesets of the repository")
	}
	changed := false
	for _, rs := range w.Rulesets {
		if rs.UpdatedAt.IsZero() {
			return unread("ruleset %d records no time it was changed", rs.ID)
		}
		changed = changed || rs.UpdatedAt.After(t)
	}
	if !changed {
		return read, ""
	}
	rules := []branchRule{}
	for _, rs := range w.Rulesets {
		v := rs.versionAt(t)
		switch {
		case v == nil && rs.CreatedAt.After(t):
			continue
		case v == nil:
			return unread("ruleset %d was made at %s, and the record holds no version of it in force then", rs.ID, stamp(rs.CreatedAt))
		case v.State == nil:
			return unread("ruleset %d's version %d holds no state", rs.ID, v.VersionID)
		}
		on, err := v.State.onBranch(w.Repo, branch)
		if err != nil {
			return unread("ruleset %d's version %d: %v", rs.ID, v.VersionID, err)
		}
		if on {
			rules = append(rules, v.State.Rules...)
		}
	}
	return rules, ""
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
