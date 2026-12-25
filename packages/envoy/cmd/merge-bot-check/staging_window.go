package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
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
	Repo           string        `json:"repo"`
	RefPrefix      string        `json:"ref_prefix"`
	Since          time.Time     `json:"since"`
	Until          time.Time     `json:"until"`
	ActivityReadTo *time.Time    `json:"activity_read_to"`
	Pushes         []windowPush  `json:"pushes"`
	Journal        []stagingRead `json:"journal"`
}

type windowPush struct {
	Ref       string      `json:"ref"`
	After     string      `json:"after"`
	Type      string      `json:"activity_type"`
	Actor     *runActor   `json:"actor"`
	Timestamp time.Time   `json:"timestamp"`
	Runs      []windowRun `json:"runs"`
}

type windowRun struct {
	Run      workflowRun   `json:"run"`
	Jobs     []job         `json:"jobs"`
	BazelBEP *stagingCache `json:"bazel_bep"`
}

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
	w.Repo, w.RefPrefix = o.repo, o.refPrefix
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
		if w.Pushes[i].Runs, err = c.windowRuns(ctx, w.Repo, w.Pushes[i]); err != nil {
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

func (c *apiClient) windowRuns(ctx context.Context, repo string, p windowPush) ([]windowRun, error) {
	runs, err := pageList[workflowRun](ctx, c, fmt.Sprintf("/repos/%s/actions/runs?branch=%s&head_sha=%s", repo, url.QueryEscape(p.branch()), url.QueryEscape(p.After)), "workflow_runs")
	if err != nil {
		return nil, err
	}
	out := make([]windowRun, len(runs))
	for i, run := range runs {
		out[i].Run = run
		if out[i].Jobs, err = c.jobs(ctx, repo, run.ID); err != nil {
			return nil, err
		}
		artifacts, err := c.artifacts(ctx, repo, run.ID)
		if err != nil {
			return nil, err
		}
		for _, a := range artifacts {
			if a.Name != runner.BazelBEPArtifact {
				continue
			}
			if out[i].BazelBEP != nil {
				return nil, fmt.Errorf("run %d has multiple %s artifacts", run.ID, a.Name)
			}
			evidence, err := c.cacheEvidence(ctx, repo, a)
			if err != nil {
				return nil, err
			}
			out[i].BazelBEP = &evidence
		}
	}
	return out, nil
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

func checkStagingWindow(w *stagingWindowRecord) result {
	var out result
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
		ciRuns += checkWindowPush(&out, p, at)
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
		stamp(w.Since), stamp(w.Until), len(w.Pushes), w.RefPrefix, len(stagings), ciRuns, stagingWorkflow, cmp.Or(strings.Join(counts, ", "), "none")))
	return out
}

func checkWindowPush(out *result, p windowPush, at windowJournalPush) int {
	subject := fmt.Sprintf("push of %s at %s", p.branch(), stamp(p.Timestamp))
	if p.Runs == nil {
		out.unread("the runs at the %s were not read", subject)
		return 0
	}
	n := 0
	for _, r := range p.Runs {
		if r.Run.Path != stagingWorkflow {
			out.fail("%s started run %d of %s, not %s", subject, r.Run.ID, r.Run.Path, stagingWorkflow)
			continue
		}
		n++
		checkWindowRun(out, p, r, at)
	}
	if n == 0 {
		out.fail("%s started no run of %s", subject, stagingWorkflow)
	}
	return n
}

func checkWindowRun(out *result, p windowPush, r windowRun, at windowJournalPush) {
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
	checkBotActor(out, fmt.Sprintf("run %d triggering_actor", id), r.Run.TriggeringActor)
	if r.Run.HeadSHA == "" {
		out.unread("run %d head_sha is unreadable", id)
	} else if r.Run.HeadSHA != expected {
		out.fail("run %d tests %s, not %s %s", id, r.Run.HeadSHA, whose, expected)
	}
	var ci *job
	switch {
	case len(r.Jobs) == 0:
		out.unread("run %d enumerated no attempt-1 jobs", id)
	case len(r.Jobs) != 1 || r.Jobs[0].Name != mergebot.CICheck:
		names := make([]string, len(r.Jobs))
		for i, j := range r.Jobs {
			names[i] = j.Name
		}
		out.fail("run %d lists the jobs %v, not one job named %s", id, names, mergebot.CICheck)
	default:
		ci = &r.Jobs[0]
	}
	ended := r.Run.Status == "completed"
	if ended && s == nil {
		out.fail("run %d ended, and the bot's journal holds no staging that pushed %s", id, p.branch())
	}
	if bep := r.BazelBEP; bep != nil && r.Run.HeadSHA != "" && bep.Identity == (cacheIdentity{RunID: id, HeadSHA: r.Run.HeadSHA}) {
		checkNativeCache(fmt.Sprintf("%s of run %d", runner.BazelBEPArtifact, id), bep.Invocations, out)
	} else {
		build := windowStepConclusion(r.Jobs, runner.BazelBuildStep)
		switch {
		case evidence:
			out.fail("run %d is the run staging %s ended on with verdict %s, and it has no %s artifact of that run and commit", id, s.ID, s.Verdict, runner.BazelBEPArtifact)
		case !ended:
		case build == cievidence.ConclusionSuccess || build == cievidence.ConclusionFailure:
			note := ""
			if lost {
				note = " (the journal records it lost)"
			}
			out.fail("run %d's %q step concluded %s, and the run has no %s artifact of that run and commit%s", id, runner.BazelBuildStep, build, runner.BazelBEPArtifact, note)
		case lost && !windowLossShown(r.Jobs):
			out.fail("the journal records run %d lost and it has no %s artifact, but its attempt-1 job record shows no failed step before %q, no cancelled job and no lost runner", id, runner.BazelBEPArtifact, runner.BazelBuildStep)
		}
	}
	if evidence && ci != nil {
		concluded := cmp.Or(ci.Conclusion, ci.Status)
		class := cievidence.Conclusion(ci.Conclusion).Class()
		if mergebot.StagingVerdict(s.Verdict) == mergebot.StagingPassed {
			if class != cievidence.ClassPass {
				out.fail("the journal records staging %s's verdict %s, but run %d's ci job concluded %s, not success", s.ID, s.Verdict, id, concluded)
			}
		} else if class != cievidence.ClassFail {
			out.fail("the journal records staging %s's verdict %s, but run %d's ci job concluded %s, not a failure", s.ID, s.Verdict, id, concluded)
		}
	}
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

func windowLossShown(jobs []job) bool {
	for _, j := range jobs {
		conclusion := cievidence.Conclusion(j.Conclusion)
		if conclusion == cievidence.ConclusionCancelled {
			return true
		}
		build := slices.IndexFunc(j.Steps, func(step runStep) bool { return step.Name == runner.BazelBuildStep })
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

func checkWindowSettled(out *result, s *stagingRead, until time.Time) {
	verdict := mergebot.StagingVerdict(s.Verdict)
	switch {
	case verdict == "":
		out.fail("staging %s has not settled: it pushed in the window and its journal verdict is empty", s.ID)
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
