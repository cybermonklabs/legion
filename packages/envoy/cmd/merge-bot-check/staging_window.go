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
	CheckWait     string   `json:"check_wait,omitempty"`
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
	w.CheckWait = cmp.Or(o.checkWait, botCheckWait).String()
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
		checkWindowRepushes(&out, w, s)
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

// checkWindowRepushes judges each push of staging s that a later push followed by how the journal
// says it ended. The bot tests the commit again only once it recorded the push's lost work, its
// cancel (#20564 mergebot cancelStaging), so a push with no cancel leaves the cause unread. A lost
// work that names a listed check absent or still running when the bot recorded it, as the bot read
// the push's checks then (readListedChecks), is a check the bot waited for, and the bot records such
// a check only once its wait ended (githubGroupTester.step, repushWait): before the earliest end of
// that wait the bot tested the commit again too soon. A listed check that had ended, and any other
// work (the run's start, a job, the run's end or a read that failed), is a cause that needs no wait.
func checkWindowRepushes(out *result, w *stagingWindowRecord, s *stagingRead) {
	for _, p := range s.Pushes {
		if !slices.ContainsFunc(s.Pushes, func(later stagingPushRead) bool { return later.N > p.N }) {
			continue
		}
		if p.Cancel == nil {
			out.unread("the journal records no cancel of push %d of staging %s, so why the bot tested its commit again is unread", p.N, s.ID)
			continue
		}
		run, checks := w.pushRun(s, p)
		wait := w.repushWait(p, run)
		again := fmt.Sprintf("the bot tested the commit of staging %s again after push %d", s.ID, p.N)
		for _, lost := range p.Cancel.Works {
			at := lost.ObservedAt
			if wait.unread == "" && !at.Before(wait.late) {
				continue
			}
			scope := windowPushScope(s, p, at)
			scope.event = fmt.Sprintf("push %d's cancel", p.N)
			reading, unread := w.listedAt(checks, s.SHA, scope)
			waited := false
			if unread == "" {
				waited, unread = reading.waitedFor(lost.Work)
			}
			switch {
			case unread != "":
				out.unread("whether %s only once its wait for the listed checks ended is unread: it recorded %q as lost at %s, and whether that is a listed check it still waited for is unread: %s",
					again, lost.Work, stamp(at), unread)
			case !waited:
			case wait.unread != "":
				out.unread("whether %s only once its wait for listed check %s ended is unread: it recorded the check as lost at %s, and %s", again, lost.Work, stamp(at), wait.unread)
			case at.Before(wait.early):
				out.fail("%s before its wait for listed check %s ended: it recorded the check as lost at %s, and the wait ended %s", again, lost.Work, stamp(at), wait.ends)
			default:
				out.unread("whether %s only once its wait for listed check %s ended is unread: it recorded the check as lost at %s, and %s", again, lost.Work, stamp(at), wait.unsure)
			}
		}
	}
}

// pushRun is GitHub's run of push p of staging s as the window read it, the run the journal names
// on the push's branch, nil where the window holds none, and the checks read at the staging's
// commit: the run's, or else those of another run of the commit, as the window reads the checks
// once for each commit.
func (w *stagingWindowRecord) pushRun(s *stagingRead, p stagingPushRead) (*windowRun, *stagingChecks) {
	var run *windowRun
	var checks *stagingChecks
	for i := range w.Pushes {
		for j := range w.Pushes[i].Runs {
			r := &w.Pushes[i].Runs[j]
			if p.Run != 0 && r.Run.ID == p.Run && w.Pushes[i].branch() == p.Ref {
				run = r
			}
			if checks == nil && r.Run.HeadSHA == s.SHA {
				checks = r.Checks
			}
		}
	}
	if run != nil && run.Checks != nil {
		checks = run.Checks
	}
	return run, checks
}

// repushWait is when the bot's wait for a listed check of a push ended (#20564 mergebot
// githubGroupTester.step): the bot records no check it waits for before early, and at or after late
// the wait had ended. ends says how the wait ends at early, and unsure why its end between early and
// late is unread; unread is why neither is known.
type repushWait struct {
	early, late          time.Time
	ends, unsure, unread string
}

// repushWait is when the bot's wait for a listed check of push p ended, with run GitHub's run of
// the push as the window read it. The wait ends twice the check wait after the run's completion:
// the time the bot saw the run end (completed_at), or GitHub's end of the run, the completed run's
// updated_at, where that is after the send and before that time. Where the journal records no
// completion, the bot records a check it waits for only past the start grace and twice the check
// wait after the send, for a run it did not see (mergebot.StagingRunGrace), or at the push's test
// limit (githubRunLimit).
func (w *stagingWindowRecord) repushWait(p stagingPushRead, run *windowRun) repushWait {
	if w.CheckWait == "" {
		return repushWait{unread: "the window record holds no check wait (--check-wait)"}
	}
	wait, err := parseCheckWait(w.CheckWait)
	if err != nil {
		return repushWait{unread: fmt.Sprintf("the recorded check wait %q: %v", w.CheckWait, err)}
	}
	waits := 2 * wait
	var sent time.Time
	if p.SentAt != nil {
		sent = *p.SentAt
	}
	if p.CompletedAt != nil {
		completed, why := *p.CompletedAt, ""
		switch {
		case run == nil:
			why = fmt.Sprintf("the record holds no run %d on branch %s", p.Run, p.Ref)
		case run.Run.Attempt != 1:
			why = fmt.Sprintf("run %d's latest attempt is %d, so its updated_at may be a later attempt's", run.Run.ID, run.Run.Attempt)
		case run.Run.Status != "completed" || run.Run.UpdatedAt.IsZero():
			why = fmt.Sprintf("run %d is %q at the read, not completed", run.Run.ID, run.Run.Status)
		case run.Run.UpdatedAt.After(sent) && run.Run.UpdatedAt.Before(completed):
			completed = run.Run.UpdatedAt
		}
		if why == "" {
			end := completed.Add(waits)
			return repushWait{early: end, late: end, ends: fmt.Sprintf("at %s, %s after run %d completed at %s", stamp(end), waits, p.Run, stamp(completed))}
		}
		r := repushWait{late: p.CompletedAt.Add(waits), unsure: fmt.Sprintf(
			"the journal records that the bot saw run %d end at %s; GitHub's end of the run, from which the bot waits where it is earlier, is unread: %s", p.Run, stamp(*p.CompletedAt), why)}
		if p.SentAt != nil {
			r.early = sent.Add(waits)
			r.ends = fmt.Sprintf("no earlier than %s, %s after the push was sent at %s", stamp(r.early), waits, stamp(sent))
		}
		return r
	}
	if p.SentAt == nil {
		return repushWait{unread: fmt.Sprintf("the journal records neither the send of push %d nor the completion of its run", p.N)}
	}
	unseen := mergebot.StagingRunGrace + waits
	r := repushWait{early: sent.Add(unseen), late: sent.Add(mergebot.StagingStallAfter + mergebot.StagingRunWait)}
	r.ends = fmt.Sprintf("no earlier than %s, %s after the push was sent at %s, as the journal records no completion of its run", stamp(r.early), unseen, stamp(sent))
	r.unsure = fmt.Sprintf("the journal records no completion of the push's run, so the bot waited to %s if it did not see the run, or to the push's test limit at %s", stamp(r.early), stamp(r.late))
	return r
}

// windowPushScope is the scope of the checks of push p of staging s at t as the bot read them then
// (#20564 mergebot.readPushChecks): where an earlier push of s tested the same commit, those of p
// alone, by its branch and the time it was intended.
func windowPushScope(s *stagingRead, p stagingPushRead, t time.Time) checksScope {
	scope := checksScope{at: t}
	if slices.ContainsFunc(s.Pushes, func(earlier stagingPushRead) bool { return earlier.N < p.N }) {
		scope.branch, scope.since = p.Ref, p.IntendedAt
		if scope.since.IsZero() && p.SentAt != nil {
			scope.since = *p.SentAt
		}
	}
	return scope
}

// listedAt reads the checks of the staging's list at sha (readListedChecks) under the rules in
// force at the scope's time (rulesAt), or gives why those rules are unread.
func (w *stagingWindowRecord) listedAt(checks *stagingChecks, sha string, scope checksScope) (listedReading, string) {
	if checks != nil && checks.ReadError == "" && checks.Rules != nil {
		rules, why := w.rulesAt(checks.Rules, checks.Branch, scope.at)
		if why != "" {
			return listedReading{}, why
		}
		atTime := *checks
		atTime.Rules = rules
		checks = &atTime
	}
	return readListedChecks(checks, w.StagingChecks, sha, scope), ""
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
// (rulesAt), and, where the staging pushed more than once, those of push (readListedChecks), not
// the run's conclusion or its verdict job's. The time of a passed or lands verdict is tested_at,
// when the bot stored it: in land mode the end of the landing sets ended_at. The time of any other
// verdict is ended_at. The bot gives a run's verdict only once no listed check is one
// it waits for, absent or still running (#20564 mergebot githubGroupTester.step). A passed staging
// needs each of them to pass and one to succeed. Any other verdict a run gives (lands, leaves,
// splits or unknown) is a failure of the group, and needs one of them to fail: one that ended with
// no result, or a list with no success, is no failure, and the bot gives such a run no result
// (mergebot.judgeStagingChecks), which sends no pull request out of its group. The one exception is
// a run that ended at a job's time limit, timedOut: the run concluded cancelled with a job
// timed_out, and the bot takes that for the failure where no listed check still runs and not each
// passed (mergebot judgeStagingChecksRun's stored timeout). Checks that were not read, or that the
// reading cannot tell, leave the comparison unread.
func checkWindowVerdict(out *result, w *stagingWindowRecord, s *stagingRead, push stagingPushRead, id int64, checks *stagingChecks, sha string, timedOut bool) {
	unread := func(reasons ...string) {
		for _, reason := range reasons {
			out.unread("the verdict of staging %s is unread at run %d's commit: %s", s.ID, id, reason)
		}
	}
	verdictAt, what := s.EndedAt, "the journal records no time of the verdict"
	if v := mergebot.StagingVerdict(s.Verdict); v == mergebot.StagingPassed || v == mergebot.StagingLands {
		verdictAt, what = s.TestedAt, "the journal records no time of the pass (tested_at)"
	}
	if verdictAt == nil {
		unread(what)
		return
	}
	listed, why := w.listedAt(checks, sha, windowPushScope(s, push, *verdictAt))
	if why != "" {
		unread(why)
		return
	}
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
