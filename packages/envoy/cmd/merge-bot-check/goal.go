package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// R10's limits: the top-ranked 10% of the window's ready pull requests wait at most
// goalMedianLimit at the median, and the oldest of them ready and not merged at most
// goalOldestLimit at each hourly reading. goalWeek is the week before the cutover whose merges a
// day the window's are compared with.
const (
	goalMedianLimit = 2 * time.Hour
	goalOldestLimit = 4 * time.Hour
	goalWeek        = 7 * 24 * time.Hour
)

// goalRank is a delivery rank as Dispatch's groups and staging reads answer it (mergeBotRankV2).
type goalRank struct {
	Known            bool   `json:"known"`
	Unread           string `json:"unread"`
	HasIssue         bool   `json:"has_issue"`
	IssueKey         string `json:"issue_key"`
	Project          string `json:"project"`
	ResolvedPriority *int   `json:"resolved_priority"`
	BoardRank        string `json:"board_rank"`
}

func (r goalRank) delivery() mergewindow.DeliveryRank {
	return mergewindow.DeliveryRank{Known: r.Known, Unread: r.Unread, HasIssue: r.HasIssue, IssueKey: r.IssueKey, Project: r.Project, Priority: r.ResolvedPriority, BoardRank: r.BoardRank}
}

// goalMember is a pull request a recorded group or staging holds, at a head, with its rank.
type goalMember struct {
	Number int       `json:"number"`
	Head   string    `json:"head"`
	Rank   *goalRank `json:"rank,omitempty"`
}

// goalLeftOut is a pull request a recorded group leaves out. Rank is nil in a record made before the
// groups read answered a left-out pull request's rank.
type goalLeftOut struct {
	Number int       `json:"number"`
	Head   string    `json:"head"`
	Reason string    `json:"reason"`
	Rank   *goalRank `json:"rank,omitempty"`
}

// goalJobMinutesDoc is the file job-minutes.sh writes and goal reads with --job-minutes-file: for
// each of goal's two windows, its distinct ci.yaml runs and their job-minutes from the spend
// dataset, and whether the dataset loaded each UTC day of the window whole.
type goalJobMinutesDoc struct {
	Repo    string                 `json:"repo"`
	Windows []goalJobMinutesWindow `json:"windows"`
}

type goalJobMinutesWindow struct {
	Name       string              `json:"name"`
	From       time.Time           `json:"from"`
	To         time.Time           `json:"to"`
	Runs       *int64              `json:"runs"`
	JobMinutes *int64              `json:"job_minutes"`
	Days       []goalJobMinutesDay `json:"days"`
}

type goalJobMinutesDay struct {
	Day      string `json:"day"`
	Complete bool   `json:"complete"`
	Reason   string `json:"reason"`
}

// goalReadJobMinutes reads --job-minutes-file whole, for goal's record: the file as it is, or why it
// could not be read, and neither where no file is named.
func goalReadJobMinutes(path string) (json.RawMessage, string) {
	if path == "" {
		return nil, ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		reason := err
		if inner := errors.Unwrap(err); inner != nil {
			reason = inner
		}
		return nil, fmt.Sprintf("--job-minutes-file %s cannot be read: %v", path, reason)
	}
	if !json.Valid(b) {
		return nil, fmt.Sprintf("--job-minutes-file %s is not JSON", path)
	}
	return b, ""
}

// goalJobMinutes is the runner job-minutes of goal's window name, from from to to, as the recorded
// job-minutes file gives them, or UNKNOWN with the reason: no file, a file not read, not in
// job-minutes.sh's form or for another repository, no window of exactly those times, a UTC day the
// window touches missing from the file or not loaded whole, or no run in it.
func goalJobMinutes(r *goalRecord, name string, from, to time.Time) string {
	switch {
	case r.JobMinutesError != "":
		return "UNKNOWN (" + r.JobMinutesError + ")"
	case r.JobMinutes == nil:
		return "UNKNOWN (no --job-minutes-file was given)"
	}
	var doc goalJobMinutesDoc
	if err := json.Unmarshal(r.JobMinutes, &doc); err != nil {
		return fmt.Sprintf("UNKNOWN (the job-minutes file is not job-minutes.sh's output: %v)", err)
	}
	if !strings.EqualFold(doc.Repo, r.Repo) {
		return fmt.Sprintf("UNKNOWN (the job-minutes file is for %s, not %s)", doc.Repo, r.Repo)
	}
	i := slices.IndexFunc(doc.Windows, func(w goalJobMinutesWindow) bool { return w.From.Equal(from) && w.To.Equal(to) })
	if i < 0 {
		return fmt.Sprintf("UNKNOWN (the job-minutes file has no window from %s to %s)", from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	}
	w := doc.Windows[i]
	loaded := make(map[string]goalJobMinutesDay, len(w.Days))
	for _, d := range w.Days {
		loaded[d.Day] = d
	}
	var gaps []string
	for day := from.UTC().Truncate(24 * time.Hour); day.Before(to); day = day.AddDate(0, 0, 1) {
		switch d, ok := loaded[day.Format(time.DateOnly)]; {
		case !ok:
			gaps = append(gaps, day.Format(time.DateOnly)+" is not in the job-minutes file")
		case !d.Complete:
			gaps = append(gaps, day.Format(time.DateOnly)+" is not loaded whole: "+d.Reason)
		}
	}
	switch {
	case len(gaps) > 0:
		return "UNKNOWN (" + strings.Join(gaps, "; ") + ")"
	case w.Runs == nil || w.JobMinutes == nil:
		return "UNKNOWN (the job-minutes file gives no runs or job-minutes for " + name + ")"
	case *w.Runs == 0:
		return "UNKNOWN (the job-minutes file counts no ci.yaml run)"
	}
	return fmt.Sprintf("%d over %d runs", *w.JobMinutes, *w.Runs)
}

// end is the window's end: Days whole days after From, the cutover's time.
func (r *goalRecord) end() time.Time { return r.From.Add(time.Duration(r.Days) * 24 * time.Hour) }

// collectGoal reads what goal's rules need for the window of o.days days from o.from, the cutover's
// time: GitHub's merged pull requests of the window and of the week before; the bot's recorded
// groups, stagings and tree checks from the day before the window through its end, and back to the
// day before the earliest creation among the pull requests merged in the window or ready in it;
// GitHub's facts of each of those pull requests; the window's group runs; and each landed commit's
// exact-tree evidence and main record. It reads main's first-parent history at --main-ref with git
// in the checkout it runs in, at no GitHub cost (goalMainHistory), and records --job-minutes-file,
// job-minutes.sh's file of each week's runner job-minutes from the spend dataset, as it is
// (goalReadJobMinutes); it reads no job from GitHub. Every GitHub read keeps to the shared rate
// budgets (goalBudget): a core read waits for the core budget's reset while the budget is at its
// floor.
func collectGoal(ctx context.Context, c *apiClient, o options, r *goalRecord) error {
	r.Repo = o.repo
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return fmt.Errorf("--from is no RFC 3339 time: %w", err)
	}
	r.From, r.Days = from.UTC(), o.days
	r.JobMinutes, r.JobMinutesError = goalReadJobMinutes(o.jobMinutesFile)
	end := r.end()
	r.MainHistory = goalMainHistory(ctx, "", o.mainRef, r.From.Add(-goalWeek), end)
	c.budget = &goalBudget{remaining: -1}
	if o.githubTokenCommand != "" {
		c.tokenCommand = o.githubTokenCommand
		if err := c.renewToken(ctx); err != nil {
			return err
		}
	}
	merged, err := c.mergedPullRequests(ctx, o.repo, r.From, end)
	if err != nil {
		return err
	}
	before, err := c.mergedPullRequests(ctx, o.repo, r.From.Add(-goalWeek), r.From)
	if err != nil {
		return err
	}
	r.Merged, r.MergedBefore = append([]int{}, merged...), append([]int{}, before...)
	facts := map[int]bool{}
	fetch := func(numbers []int) error {
		for _, number := range numbers {
			if facts[number] {
				continue
			}
			pr, err := c.pullRequest(ctx, o.repo, number)
			if err != nil {
				return fmt.Errorf("#%d not read: %w", number, err)
			}
			facts[number] = true
			r.PullRequests = append(r.PullRequests, pr)
		}
		return nil
	}
	if err := fetch(merged); err != nil {
		return err
	}
	var checks []treeCheck
	read := func(first, last time.Time) error {
		for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
			var groups struct {
				Groups []groupRecord `json:"groups"`
			}
			if err := c.dispatchGet(ctx, "groups", o.repo, day.Format(time.DateOnly), &groups); err != nil {
				return err
			}
			r.Groups = append(r.Groups, groups.Groups...)
			var staging stagingDay
			if err := c.dispatchGet(ctx, "staging", o.repo, day.Format(time.DateOnly), &staging); err != nil {
				return err
			}
			r.Stagings = append(r.Stagings, staging.Stagings...)
			var treeChecks struct {
				Checks []treeCheck `json:"tree_checks"`
			}
			if err := c.dispatchGet(ctx, "tree-checks", o.repo, day.Format(time.DateOnly), &treeChecks); err != nil {
				return err
			}
			checks = append(checks, treeChecks.Checks...)
		}
		return nil
	}
	// Without a group at or before a pull request's creation, its first ready record cannot be
	// proved and the check reports UNKNOWN, so the reads reach the day before each creation.
	utcDay := func(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }
	first := utcDay(r.From).AddDate(0, 0, -1)
	if err := read(first, utcDay(end)); err != nil {
		return err
	}
	for {
		if err := fetch(newGoalReadiness(r.Groups, r.Stagings).candidates(r.From, end)); err != nil {
			return err
		}
		earliest := first
		for _, pr := range r.PullRequests {
			// An unreadable creation time widens nothing: the check reports it UNKNOWN.
			if day := utcDay(pr.CreatedAt).AddDate(0, 0, -1); !pr.CreatedAt.IsZero() && day.Before(earliest) {
				earliest = day
			}
		}
		if !earliest.Before(first) {
			break
		}
		if err := read(earliest, first.AddDate(0, 0, -1)); err != nil {
			return err
		}
		first = earliest
	}
	slices.SortFunc(r.PullRequests, func(a, b pullRequest) int { return cmp.Compare(a.Number, b.Number) })
	slices.SortStableFunc(r.Groups, goalJudgementOrder)
	slices.SortStableFunc(r.Stagings, func(a, b stagingRead) int { return a.StartedAt.Compare(b.StartedAt) })
	for _, g := range r.Groups {
		if !g.PassAt.IsZero() && (r.FirstGroupAt.IsZero() || g.PassAt.Before(r.FirstGroupAt)) {
			r.FirstGroupAt = g.PassAt
		}
	}
	r.Runs, err = c.goalRuns(ctx, o.repo, r.From, end)
	if err != nil {
		return err
	}
	publications, err := c.recordPublications(ctx, o.repo)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	recordBytes := map[int64][]byte{}
	for _, pr := range r.PullRequests {
		if !goalLanded(pr, r.From, end) {
			continue
		}
		var matching []treeCheck
		for _, check := range checks {
			if check.Kind != "merge_group" || (check.Verdict != "tested_tree" && check.Verdict != "runs_ci") {
				continue
			}
			for _, member := range check.Members {
				if member.Number == pr.Number && member.Head == pr.Head {
					matching = append(matching, check)
					break
				}
			}
		}
		if len(matching) != 1 {
			return fmt.Errorf("#%d maps to %d final tree checks", pr.Number, len(matching))
		}
		check := matching[0]
		if seen[check.HeadSHA] {
			continue
		}
		seen[check.HeadSHA] = true
		land := landedRecord{Commit: check.HeadSHA, Check: check}
		for _, member := range check.Members {
			for _, p := range r.PullRequests {
				if p.Number == member.Number && p.MergeCommitSHA == check.HeadSHA && p.MergedAt != nil {
					land.MergedAt = *p.MergedAt
				}
			}
		}
		if land.MergedAt.IsZero() {
			return fmt.Errorf("final group %s has no last member's merge time", check.HeadSHA)
		}
		land.Tree, err = c.tree(ctx, o.repo, land.Commit)
		if err != nil {
			return err
		}
		run, err := evidenceRun(check, r.Stagings)
		if err != nil {
			return err
		}
		land.Evidence, err = c.evidence(ctx, o.repo, run)
		if err != nil {
			return err
		}
		land.EvidenceTree, err = c.tree(ctx, o.repo, land.Evidence.Run.HeadSHA)
		if err != nil {
			return err
		}
		land.Publications = make([]recordPublication, len(publications))
		copy(land.Publications, publications)
		_, err = selectRecordedMain(ctx, o.repo, land.MergedAt, land.Publications, func(ctx context.Context, p mergebotgithub.RecordPublication) ([]byte, error) {
			b, ok := recordBytes[p.ID]
			var err error
			if !ok {
				b, err = c.artifactFile(ctx, o.repo, artifact{ID: p.ID, Name: "main-record", Expired: p.Expired}, "main-record.json")
				if err == nil {
					recordBytes[p.ID] = b
				}
			}
			if err == nil {
				for i := range land.Publications {
					if land.Publications[i].Publication.ID == p.ID {
						land.Publications[i].Data = json.RawMessage(b)
					}
				}
			}
			return b, err
		})
		if err != nil {
			return fmt.Errorf("landed commit %s record: %w", land.Commit, err)
		}
		r.Landed = append(r.Landed, land)
	}
	return nil
}

func (c *apiClient) pullRequest(ctx context.Context, repo string, number int) (pullRequest, error) {
	var raw struct {
		Number         int        `json:"number"`
		NodeID         string     `json:"node_id"`
		CreatedAt      time.Time  `json:"created_at"`
		MergedAt       *time.Time `json:"merged_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &raw)
	return pullRequest{Number: raw.Number, NodeID: raw.NodeID, Head: raw.Head.SHA, Base: raw.Base.Ref, CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAt, MergeCommitSHA: raw.MergeCommitSHA}, err
}

func (c *apiClient) recordPublications(ctx context.Context, repo string) ([]recordPublication, error) {
	var publications []recordPublication
	err := c.pages(ctx, "/repos/"+repo+"/actions/artifacts?name=main-record", "artifacts", func(raw json.RawMessage) error {
		var a struct {
			ID          int64     `json:"id"`
			Name        string    `json:"name"`
			Expired     bool      `json:"expired"`
			CreatedAt   time.Time `json:"created_at"`
			WorkflowRun struct {
				ID int64 `json:"id"`
			} `json:"workflow_run"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		if a.Name != "main-record" {
			return nil
		}
		var run workflowRun
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d", repo, a.WorkflowRun.ID), &run); err != nil {
			return err
		}
		publications = append(publications, recordPublication{Publication: mergebotgithub.RecordPublication{ID: a.ID, CreatedAt: a.CreatedAt, Workflow: run.Path, Branch: run.HeadBranch, HeadRepository: run.HeadRepository.FullName, Conclusion: run.Conclusion, Expired: a.Expired}})
		return nil
	})
	return publications, err
}

func verdictJob(name string) bool {
	return name == "ci-ok" || name == "ci-ok (staging)" || name == "ci-ok (dispatch)"
}

func (c *apiClient) evidence(ctx context.Context, repo string, run int64) (runEvidence, error) {
	var e runEvidence
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1", repo, run), &e.Run); err != nil {
		return e, err
	}
	var err error
	e.Jobs, err = c.jobs(ctx, repo, run)
	if err != nil {
		return e, err
	}
	if len(e.Jobs) == 0 {
		return e, fmt.Errorf("evidence run %d enumerated no jobs", run)
	}
	e.FailedTargets = map[string]*mergebot.FailedTargetsFile{}
	var artifacts []artifact
	for _, j := range e.Jobs {
		class := cievidence.Conclusion(j.Conclusion).Class()
		if class == cievidence.ClassPass || class == cievidence.ClassNoResult || verdictJob(j.Name) {
			continue
		}
		if artifacts == nil {
			artifacts, err = c.artifacts(ctx, repo, run)
			if err != nil {
				return e, err
			}
			if artifacts == nil {
				artifacts = []artifact{}
			}
		}
		checkID := j.CheckRunURL[strings.LastIndex(j.CheckRunURL, "/")+1:]
		name := mergebot.FailedTargetsArtifactPrefix + checkID
		for _, a := range artifacts {
			if a.Name == name {
				b, err := c.artifactFile(ctx, repo, a, mergebot.FailedTargetsName)
				if err != nil {
					return e, fmt.Errorf("evidence run %d job %s: %w", run, j.Name, err)
				}
				var file mergebot.FailedTargetsFile
				if err := json.Unmarshal(b, &file); err != nil {
					return e, fmt.Errorf("evidence run %d: invalid failed-target file", run)
				}
				e.FailedTargets[strconv.FormatInt(j.ID, 10)] = &file
			}
		}
	}
	return e, nil
}

func evidenceRun(check treeCheck, stagings []stagingRead) (int64, error) {
	if check.Verdict == "runs_ci" && check.CIRun > 0 {
		return check.CIRun, nil
	}
	if check.Verdict == "tested_tree" {
		for _, s := range stagings {
			if s.ID == check.Staging {
				n, run := 0, int64(0)
				for _, push := range s.Pushes {
					if push.N > n {
						n, run = push.N, push.Run
					}
				}
				if run > 0 {
					return run, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("final tree check %s has no exact-tree evidence run", check.HeadSHA)
}

func selectRecordedMain(ctx context.Context, repo string, at time.Time, records []recordPublication, load func(context.Context, mergebotgithub.RecordPublication) ([]byte, error)) (mergebotgithub.MainRecord, error) {
	publications := make([]mergebotgithub.RecordPublication, len(records))
	for i, r := range records {
		publications[i] = r.Publication
	}
	if load == nil {
		load = func(_ context.Context, p mergebotgithub.RecordPublication) ([]byte, error) {
			for _, r := range records {
				if r.Publication.ID == p.ID && len(r.Data) > 0 {
					return r.Data, nil
				}
			}
			return nil, fmt.Errorf("artifact %d has no recorded bytes", p.ID)
		}
	}
	return mergebotgithub.SelectMainRecord(ctx, repo, publications, at, load)
}

// goalCheckRepeats makes a number a merged search lists more than once UNKNOWN, naming it: the live
// searches refuse a repeat, and a repeat in a recorded file would count one merge twice.
func goalCheckRepeats(numbers []int, search string, out *result) {
	seen := make(map[int]bool, len(numbers))
	for _, number := range numbers {
		if seen[number] {
			out.unread("#%d is listed more than once in GitHub's merged search of %s", number, search)
		}
		seen[number] = true
	}
}

// goalCheckMerged holds GitHub's merged search of the window, base:main, to the pull requests' own
// facts: each pull request the search lists has a merged_at inside the window and base main, and
// each whose merged_at is inside it and whose base is main is in the search. Anything else is
// UNKNOWN naming the pull request, never a merge dropped from merges a day or a merged pull request
// read as still waiting; so is a number the search lists more than once, and a merge in the window
// whose base was not read. A pull request merged in the window into another branch, a stacked one,
// landed nothing on main: it is listed in the report and outside the count.
func goalCheckMerged(r *goalRecord, out *result) {
	if r.Merged == nil {
		out.unread("the window's merged pull requests were not read")
		return
	}
	goalCheckRepeats(r.Merged, "the window", out)
	from, end := r.From, r.end()
	facts := make(map[int]pullRequest, len(r.PullRequests))
	for _, pr := range r.PullRequests {
		facts[pr.Number] = pr
	}
	listed := make(map[int]bool, len(r.Merged))
	for _, number := range r.Merged {
		listed[number] = true
		switch pr, ok := facts[number]; {
		case !ok:
			out.unread("#%d is in GitHub's merged search of the window and has no GitHub facts", number)
		case pr.MergedAt == nil:
			out.unread("#%d merge time is unreadable: GitHub's merged search lists it in the window, and its merged_at is null", number)
		case !goalMerged(pr, from, end):
			out.unread("#%d merge time is unreadable: GitHub's merged search lists it in the window, and its merged_at %s is outside it", number, pr.MergedAt.Format(time.RFC3339))
		case pr.Base != "" && pr.Base != goalMainBranch:
			out.unread("#%d is in GitHub's merged search of the window into %s, and its facts give base %s", number, goalMainBranch, pr.Base)
		}
	}
	var stacked []string
	for _, pr := range r.PullRequests {
		switch {
		case !goalMerged(pr, from, end):
		case pr.Base == "":
			out.unread("#%d merged at %s in the window, and its base was not read", pr.Number, pr.MergedAt.Format(time.RFC3339))
		case pr.Base != goalMainBranch:
			stacked = append(stacked, fmt.Sprintf("#%d into %s", pr.Number, pr.Base))
		case !listed[pr.Number]:
			out.unread("#%d merged at %s in the window by its GitHub facts, and GitHub's merged search of the window does not list it", pr.Number, pr.MergedAt.Format(time.RFC3339))
		}
	}
	if len(stacked) > 0 {
		out.summary = append(out.summary, fmt.Sprintf("merged in the window into another branch than %s, and outside the count: %s", goalMainBranch, strings.Join(stacked, ", ")))
	}
}

// checkGoal judges R10 over the window: the population of pull requests ready at any time in it
// (goalPopulation), R10's rules on it (goalJudgePopulation), the share of group runs cancelled, and
// each landed commit's exact-tree evidence against the main record at its merge. A window with no
// ready pull request is UNKNOWN. The report also gives the runner job-minutes of both weeks from the
// recorded job-minutes file (goalJobMinutes), which gate nothing.
func checkGoal(r *goalRecord, _ options) result {
	var out result
	if r.From.IsZero() || r.Days < 1 {
		out.unread("the record names no window")
		return out
	}
	from, end := r.From, r.end()
	switch {
	case len(r.Groups) == 0 || r.FirstGroupAt.IsZero():
		out.unread("no recorded groups establish readiness coverage")
	case r.FirstGroupAt.After(from):
		out.unread("no recorded group at or before the window's start %s", from.Format(time.RFC3339))
	}
	for _, s := range r.Stagings {
		if s.StartedAt.IsZero() && len(s.Members) > 0 {
			out.unread("staging %s has members and no start time", s.ID)
		}
	}
	for _, g := range r.Groups {
		if g.Judgement <= 0 {
			out.unread("group %s has no judgement, so which group is the latest at a time is unknown", g.ID)
		}
	}
	if r.MergedBefore == nil {
		out.unread("the week before's merged pull requests were not read")
	}
	goalCheckRepeats(r.MergedBefore, "the week before", &out)
	goalCheckMerged(r, &out)
	goalCheckHistory(r, &out)
	readiness := newGoalReadiness(r.Groups, r.Stagings)
	population, borrowed, ready := goalPopulation(r, readiness, &out)
	out.summary = append(out.summary, fmt.Sprintf("window %s to %s: %d ready pull requests; %d take their rank from another of their records, their first ready record having none",
		from.Format(time.RFC3339), end.Format(time.RFC3339), len(population), borrowed))
	switch {
	case ready == 0:
		out.unread("the window has no ready pull request")
	case len(out.unknown) > 0:
		out.summary = append(out.summary, "R10's population rules are not judged: the population is UNKNOWN")
	default:
		goalJudgePopulation(r, readiness, population, &out)
	}
	for _, week := range []struct {
		name     string
		from, to time.Time
	}{{"the week before", from.Add(-goalWeek), from}, {"the window", from, end}} {
		out.summary = append(out.summary, fmt.Sprintf("runner job-minutes, %s: %s", week.name, goalJobMinutes(r, week.name, week.from, week.to)))
	}
	bound := map[string]bool{}
	for _, pr := range r.PullRequests {
		if !goalLanded(pr, from, end) {
			continue
		}
		matches := 0
		for _, land := range r.Landed {
			for _, member := range land.Check.Members {
				if member.Number == pr.Number && member.Head == pr.Head {
					matches++
					bound[land.Commit] = true
					break
				}
			}
		}
		if matches != 1 {
			out.unread("#%d maps to %d final tree checks", pr.Number, matches)
		}
	}
	if len(r.Runs) == 0 {
		out.unread("window enumerated no group runs")
	} else {
		cancelled := 0
		for _, run := range r.Runs {
			if cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassCancelled {
				cancelled++
			}
			if run.Status != "completed" {
				out.unread("group run %d is incomplete", run.ID)
			}
		}
		out.summary = append(out.summary, fmt.Sprintf("group runs cancelled: %d of %d", cancelled, len(r.Runs)))
		if cancelled*5 >= len(r.Runs) {
			out.fail("%d of %d group runs cancelled (at least 20%%)", cancelled, len(r.Runs))
		}
	}
	for _, land := range r.Landed {
		if !bound[land.Commit] {
			out.unread("landed commit %s has no merged member", land.Commit)
			continue
		}
		check := land.Check
		if check.Kind != "merge_group" || check.HeadSHA != land.Commit || land.Commit == "" || land.MergedAt.IsZero() {
			out.unread("landed commit %s has no final tree check or merge time", land.Commit)
			continue
		}
		run, err := evidenceRun(check, r.Stagings)
		if err != nil || run != land.Evidence.Run.ID || land.Evidence.Run.Status != "completed" || land.Evidence.Run.Attempt != 1 {
			out.unread("landed commit %s exact-tree evidence run is unreadable", land.Commit)
			continue
		}
		if land.Tree == "" || land.EvidenceTree != land.Tree {
			out.unread("landed commit %s evidence tree differs", land.Commit)
			continue
		}
		if check.Verdict == "runs_ci" && land.Evidence.Run.HeadSHA != land.Commit {
			out.unread("landed commit %s CI evidence is for another commit", land.Commit)
			continue
		}
		if check.Verdict == "tested_tree" {
			valid := false
			for _, s := range r.Stagings {
				if s.ID == check.Staging && s.Tree == land.Tree && s.SHA == land.Evidence.Run.HeadSHA {
					valid = true
				}
			}
			if !valid {
				out.unread("landed commit %s staging evidence is not bound to its tree", land.Commit)
				continue
			}
		}
		record, err := selectRecordedMain(context.Background(), r.Repo, land.MergedAt, land.Publications, nil)
		if err != nil {
			out.unread("landed commit %s record: %v", land.Commit, err)
			continue
		}
		if len(land.Evidence.Jobs) == 0 {
			out.unread("landed commit %s evidence enumerated no jobs", land.Commit)
			continue
		}
		for _, j := range land.Evidence.Jobs {
			class := cievidence.Conclusion(j.Conclusion).Class()
			if class == cievidence.ClassPass || class == cievidence.ClassNoResult || verdictJob(j.Name) {
				continue
			}
			file := land.Evidence.FailedTargets[strconv.FormatInt(j.ID, 10)]
			if !cievidence.Conclusion(j.Conclusion).IsExactFailure() || file == nil || !file.Complete || file.Version != mergebot.FailedTargetsVersion || len(file.Targets) == 0 {
				out.unread("landed commit %s evidence job %s has no complete failed-target file", land.Commit, j.Name)
				continue
			}
			for _, target := range file.Targets {
				if len(target.FailedInputKeys) == 0 {
					out.unread("landed commit %s evidence target %s has no failed input key", land.Commit, target.Label)
					continue
				}
				for _, key := range target.FailedInputKeys {
					if key == "" {
						out.unread("landed commit %s evidence target %s has an empty failed input key", land.Commit, target.Label)
						continue
					}
					known := false
					for _, row := range record.FailingOnMain {
						if row.Target == target.Label && row.InputKey == key {
							known = true
							break
						}
					}
					if !known {
						out.fail("landed commit %s added failed target %s at input key %s", land.Commit, target.Label, key)
					}
				}
			}
		}
	}
	return out
}
