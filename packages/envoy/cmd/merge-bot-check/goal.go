package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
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

// goalJobWeek holds the jobs of one week's group runs, each run's jobs of every attempt, for the
// job-minutes the report prints. A read error, of the week's runs or of one run's jobs, leaves
// the week's job-minutes UNKNOWN and gates nothing.
type goalJobWeek struct {
	From      time.Time     `json:"from"`
	Runs      []goalRunJobs `json:"runs"`
	ReadError string        `json:"read_error,omitempty"`
}

type goalRunJobs struct {
	Run       int64     `json:"run"`
	Jobs      []goalJob `json:"jobs"`
	ReadError string    `json:"read_error,omitempty"`
}

type goalJob struct {
	ID          int64     `json:"id"`
	Status      string    `json:"status"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

// end is the window's end: Days whole days after From, the cutover's time.
func (r *goalRecord) end() time.Time { return r.From.Add(time.Duration(r.Days) * 24 * time.Hour) }

// goalReadiness answers when the bot's records make a pull request ready. At time T a pull request
// is ready when the latest recorded group at or before T lists it as a member, or leaves it out for
// a reason that keeps it ready (goalReadyLeftOut), or when it is a member of a staging in flight at
// T: started at or before T and not ended by then. A staging with no start time makes nothing
// ready.
type goalReadiness struct {
	groups []groupRecord // by pass time
	ready  []map[int]bool
	// stagings are those with a start time.
	stagings []stagingRead
	// sightings are each pull request's records, by time.
	sightings map[int][]goalSighting
}

// goalSighting is one record of a pull request: when, whether it made the pull request ready, and
// the rank it gives (nil for a left-out row recorded before the rank was).
type goalSighting struct {
	at    time.Time
	ready bool
	rank  *goalRank
}

// goalLeftOutStackNotProven is the reason the bot gives a stacked layer it leaves out while its
// stack is not proved. The bot gains the reason later (it is in no mergebot constant yet); a pull
// request left out for it is ready.
const goalLeftOutStackNotProven = "stack_not_proven"

// goalReadyLeftOut reports whether a group that leaves a pull request out for reason keeps it
// ready: the group is full (beyond_size), the queue cap holds it (waits_for_cap), or its stack is
// not proved yet (stack_not_proven).
func goalReadyLeftOut(reason string) bool {
	return reason == string(mergebot.LeftOutBeyondSize) || reason == string(mergebot.LeftOutWaitsForCap) || reason == goalLeftOutStackNotProven
}

func newGoalReadiness(groups []groupRecord, stagings []stagingRead) goalReadiness {
	g := goalReadiness{groups: slices.Clone(groups), sightings: map[int][]goalSighting{}}
	slices.SortStableFunc(g.groups, func(a, b groupRecord) int { return a.PassAt.Compare(b.PassAt) })
	g.ready = make([]map[int]bool, len(g.groups))
	for i, group := range g.groups {
		ready := map[int]bool{}
		for _, m := range group.Members {
			ready[m.Number] = true
			g.sightings[m.Number] = append(g.sightings[m.Number], goalSighting{group.PassAt, true, m.Rank})
		}
		for _, l := range group.LeftOut {
			if goalReadyLeftOut(l.Reason) {
				ready[l.Number] = true
			}
			g.sightings[l.Number] = append(g.sightings[l.Number], goalSighting{group.PassAt, goalReadyLeftOut(l.Reason), l.Rank})
		}
		g.ready[i] = ready
	}
	for _, s := range stagings {
		if s.StartedAt.IsZero() {
			continue
		}
		g.stagings = append(g.stagings, s)
		for _, m := range s.Members {
			g.sightings[m.Number] = append(g.sightings[m.Number], goalSighting{s.StartedAt, true, m.Rank})
		}
	}
	for _, seen := range g.sightings {
		slices.SortStableFunc(seen, func(a, b goalSighting) int { return a.at.Compare(b.at) })
	}
	return g
}

// latest is the index of the latest group at or before at, -1 for none.
func (g goalReadiness) latest(at time.Time) int {
	i, _ := slices.BinarySearchFunc(g.groups, at, func(group groupRecord, at time.Time) int {
		if group.PassAt.After(at) {
			return 1
		}
		return -1
	})
	return i - 1
}

func (g goalReadiness) readyAt(number int, at time.Time) bool {
	if i := g.latest(at); i >= 0 && g.ready[i][number] {
		return true
	}
	for _, s := range g.stagings {
		if s.StartedAt.After(at) || (s.EndedAt != nil && !s.EndedAt.After(at)) {
			continue
		}
		for _, m := range s.Members {
			if m.Number == number {
				return true
			}
		}
	}
	return false
}

// candidates are the pull requests the records make ready at some time from from through end, by
// number, merged or not: readiness changes only at a group's pass and a staging's start or end,
// so it is read at from and at each pass and start after it.
func (g goalReadiness) candidates(from, end time.Time) []int {
	set := map[int]bool{}
	if i := g.latest(from); i >= 0 {
		maps.Copy(set, g.ready[i])
	}
	for i, group := range g.groups {
		if group.PassAt.After(from) && !group.PassAt.After(end) {
			maps.Copy(set, g.ready[i])
		}
	}
	for _, s := range g.stagings {
		if s.StartedAt.After(end) || (s.EndedAt != nil && !s.EndedAt.After(from)) {
			continue
		}
		for _, m := range s.Members {
			set[m.Number] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// readyUnmergedIn reports whether pr is ready and not merged at some time from from through end.
func (g goalReadiness) readyUnmergedIn(pr pullRequest, from, end time.Time) bool {
	if g.readyAt(pr.Number, from) && goalUnmerged(pr, from) {
		return true
	}
	for i, group := range g.groups {
		if group.PassAt.After(from) && !group.PassAt.After(end) && g.ready[i][pr.Number] && goalUnmerged(pr, group.PassAt) {
			return true
		}
	}
	for _, s := range g.stagings {
		if !s.StartedAt.After(from) || s.StartedAt.After(end) || !goalUnmerged(pr, s.StartedAt) {
			continue
		}
		for _, m := range s.Members {
			if m.Number == pr.Number {
				return true
			}
		}
	}
	return false
}

func goalUnmerged(pr pullRequest, at time.Time) bool {
	return pr.MergedAt == nil || pr.MergedAt.After(at)
}

func goalMerged(pr pullRequest, from, end time.Time) bool {
	return pr.MergedAt != nil && !pr.MergedAt.Before(from) && pr.MergedAt.Before(end)
}

// collectGoal reads what goal's rules need for the window of o.days days from o.from, the cutover's
// time: GitHub's merged pull requests of the window and of the week before; the bot's recorded
// groups, stagings and tree checks from the day before the window through its end, and back to the
// day before the earliest creation among the pull requests merged in the window or ready in it;
// GitHub's facts of each of those pull requests; the window's group runs; each week's group-run
// jobs; and each landed commit's exact-tree evidence and main record.
func collectGoal(ctx context.Context, c *apiClient, o options, r *goalRecord) error {
	r.Repo = o.repo
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return fmt.Errorf("--from is no RFC 3339 time: %w", err)
	}
	r.From, r.Days = from.UTC(), o.days
	end := r.end()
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
	budget := &goalBudget{remaining: -1}
	fetch := func(numbers []int) error {
		for _, number := range numbers {
			if facts[number] {
				continue
			}
			if err := budget.spent(); err != nil {
				return fmt.Errorf("#%d not read: %w", number, err)
			}
			pr, headers, err := c.pullRequestRead(ctx, o.repo, number)
			if err != nil {
				return err
			}
			budget.note(headers)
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
	slices.SortStableFunc(r.Groups, func(a, b groupRecord) int { return a.PassAt.Compare(b.PassAt) })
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
	weekBefore := goalJobWeek{From: r.From.Add(-goalWeek), Runs: []goalRunJobs{}}
	if runs, err := c.goalRuns(ctx, o.repo, weekBefore.From, r.From); err != nil {
		weekBefore.ReadError = err.Error()
	} else {
		weekBefore.Runs = c.goalRunJobs(ctx, o.repo, runs, budget)
	}
	r.JobWeeks = []goalJobWeek{weekBefore, {From: r.From, Runs: c.goalRunJobs(ctx, o.repo, r.Runs, budget)}}
	publications, err := c.recordPublications(ctx, o.repo)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	recordBytes := map[int64][]byte{}
	for _, pr := range r.PullRequests {
		if !goalMerged(pr, r.From, end) {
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
	pr, _, err := c.pullRequestRead(ctx, repo, number)
	return pr, err
}

// pullRequestRead reads one pull request's facts and the response's headers, which name the
// remaining GitHub budget.
func (c *apiClient) pullRequestRead(ctx context.Context, repo string, number int) (pullRequest, http.Header, error) {
	var raw struct {
		Number         int        `json:"number"`
		NodeID         string     `json:"node_id"`
		CreatedAt      time.Time  `json:"created_at"`
		MergedAt       *time.Time `json:"merged_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, number)
	b, headers, err := c.request(ctx, http.MethodGet, path, nil)
	if err != nil {
		return pullRequest{}, nil, err
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return pullRequest{}, nil, fmt.Errorf("GitHub %s: invalid JSON", path)
	}
	return pullRequest{Number: raw.Number, NodeID: raw.NodeID, Head: raw.Head.SHA, CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAt, MergeCommitSHA: raw.MergeCommitSHA}, headers, nil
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

// goalReady is a pull request of the window's population: ready and not merged at some time in the
// window. first is the time of its first ready record, rank its rank there, and wait the time from
// first to its merge, or to the window's end where it did not merge in the window.
type goalReady struct {
	pr    pullRequest
	first time.Time
	rank  mergewindow.DeliveryRank
	wait  time.Duration
}

// goalPopulation reads the window's population from the records. A pull request's first ready
// record is its earliest from its creation; its rank is that record's or, where that record is a
// left-out row made before the groups read answered its rank, the rank of its earliest record that
// has one (borrowed counts those). A rank not read, redacted or never recorded is UNKNOWN, never
// ranked. ready counts the pull requests found ready and not merged in the window, UNKNOWN or not.
func goalPopulation(r *goalRecord, readiness goalReadiness, out *result) (population []goalReady, borrowed, ready int) {
	from, end := r.From, r.end()
	facts := make(map[int]pullRequest, len(r.PullRequests))
	for _, pr := range r.PullRequests {
		facts[pr.Number] = pr
	}
	for _, number := range readiness.candidates(from, end) {
		pr, ok := facts[number]
		if !ok {
			out.unread("#%d is ready in the window and has no GitHub facts", number)
			continue
		}
		if !readiness.readyUnmergedIn(pr, from, end) {
			continue
		}
		ready++
		if pr.CreatedAt.IsZero() || r.FirstGroupAt.IsZero() || pr.CreatedAt.Before(r.FirstGroupAt) {
			out.unread("#%d was created before the first recorded group", number)
			continue
		}
		var seen []goalSighting
		for _, s := range readiness.sightings[number] {
			if !s.at.Before(pr.CreatedAt) {
				seen = append(seen, s)
			}
		}
		first := slices.IndexFunc(seen, func(s goalSighting) bool { return s.ready && goalUnmerged(pr, s.at) })
		if first < 0 {
			out.unread("#%d has no ready record from its creation", number)
			continue
		}
		rank := seen[first].rank
		if rank == nil {
			if i := slices.IndexFunc(seen, func(s goalSighting) bool { return s.rank != nil }); i >= 0 {
				rank = seen[i].rank
				borrowed++
			}
		}
		switch {
		case rank == nil:
			out.unread("#%d has no recorded rank", number)
			continue
		case !rank.Known:
			out.unread("#%d's rank was not read (%s)", number, rank.Unread)
			continue
		case rank.HasIssue && rank.IssueKey == "":
			out.unread("#%d's rank is redacted: use a Dispatch token that sees every project", number)
			continue
		}
		stop := end
		if pr.MergedAt != nil && pr.MergedAt.Before(end) {
			stop = *pr.MergedAt
		}
		population = append(population, goalReady{pr: pr, first: seen[first].at, rank: rank.delivery(), wait: stop.Sub(seen[first].at)})
	}
	return population, borrowed, ready
}

// goalRankOrder orders the population by delivery rank (mergewindow.CompareRank), the highest
// first, and two ranks CompareRank leaves equal by board rank, project and number, so the
// top-ranked 10% is the same set whatever order the records came in.
func goalRankOrder(a, b goalReady) int {
	switch mergewindow.CompareRank(a.rank, b.rank) {
	case mergewindow.Above:
		return -1
	case mergewindow.Below:
		return 1
	}
	return cmp.Or(cmp.Compare(a.rank.BoardRank, b.rank.BoardRank), cmp.Compare(a.rank.Project, b.rank.Project), cmp.Compare(a.pr.Number, b.pr.Number))
}

func goalMedian(waits []time.Duration) time.Duration {
	sorted := slices.Sorted(slices.Values(waits))
	median := sorted[len(sorted)/2]
	if len(sorted)%2 == 0 {
		median = sorted[len(sorted)/2-1] + (median-sorted[len(sorted)/2-1])/2
	}
	return median
}

// goalJudgePopulation applies R10's rules on the population: the top-ranked 10%'s median wait and
// oldest hourly wait, merges a day against their floor, and the backlog of ready pull requests not
// merged at the end against the start. It also reports the median wait of the merged ones.
func goalJudgePopulation(r *goalRecord, readiness goalReadiness, population []goalReady, out *result) {
	from, end := r.From, r.end()
	slices.SortFunc(population, goalRankOrder)
	top := population[:(len(population)+9)/10]
	waits := make([]time.Duration, len(top))
	for i, p := range top {
		waits[i] = p.wait
	}
	median := goalMedian(waits)
	out.summary = append(out.summary, fmt.Sprintf("top-ranked 10%%: %d of %d ready pull requests; median wait %s", len(top), len(population), median))
	if median > goalMedianLimit {
		out.fail("top-ranked 10%% median wait %s exceeds 2h (%d of %d ready pull requests)", median, len(top), len(population))
	}

	type reading struct {
		at     time.Time
		number int
		wait   time.Duration
	}
	var oldest, firstOver reading
	readings, over := r.Days*24+1, 0
	for hour := range readings {
		this := reading{at: from.Add(time.Duration(hour) * time.Hour)}
		for _, p := range top {
			if this.at.Before(p.first) || !goalUnmerged(p.pr, this.at) || !readiness.readyAt(p.pr.Number, this.at) {
				continue
			}
			if wait := this.at.Sub(p.first); this.number == 0 || wait > this.wait {
				this.number, this.wait = p.pr.Number, wait
			}
		}
		if this.number != 0 && (oldest.number == 0 || this.wait > oldest.wait) {
			oldest = this
		}
		if this.wait > goalOldestLimit {
			if over == 0 {
				firstOver = this
			}
			over++
		}
	}
	if oldest.number == 0 {
		out.summary = append(out.summary, "oldest wait of the top-ranked 10% at the hourly readings: none ready and not merged at any reading")
	} else {
		out.summary = append(out.summary, fmt.Sprintf("oldest wait of the top-ranked 10%% at the hourly readings: %s, #%d at %s", oldest.wait, oldest.number, oldest.at.Format(time.RFC3339)))
	}
	if over > 0 {
		out.fail("at the hourly reading of %s #%d has waited %s, over 4h, the oldest of the top-ranked 10%% ready and not merged (%d of %d readings over 4h)",
			firstOver.at.Format(time.RFC3339), firstOver.number, firstOver.wait, over, readings)
	}

	// goalCheckMerged has held GitHub's merged search of the window to the facts: the count is the
	// search's.
	merged, newly := len(r.Merged), 0
	for _, p := range population {
		if !p.first.Before(from) && p.first.Before(end) {
			newly++
		}
	}
	// The floor is the smaller of the week before's merges a day and the window's newly ready a day,
	// and newly ready a day alone after a week before with no merges, so the floor can still fail.
	// Below the smaller of the two is below both: merged/days < before/7 and merged/days < newly/days.
	days := float64(r.Days)
	mergesADay, beforeADay, newlyADay := float64(merged)/days, float64(len(r.MergedBefore))/7, float64(newly)/days
	floor, which, below := min(beforeADay, newlyADay), "the smaller of the week before's merges a day and the window's newly ready a day", merged < newly && merged*7 < len(r.MergedBefore)*r.Days
	if len(r.MergedBefore) == 0 {
		floor, which, below = newlyADay, "the window's newly ready a day, since the week before had no merges", merged < newly
	}
	out.summary = append(out.summary, fmt.Sprintf("merges a day: %.2f; the week before's: %.2f; newly ready a day: %.2f; the floor: %.2f, %s", mergesADay, beforeADay, newlyADay, floor, which))
	if below {
		out.fail("merges a day %.2f fall below the floor %.2f, %s", mergesADay, floor, which)
	}

	waiting := func(at time.Time) int {
		count := 0
		for _, p := range population {
			if goalUnmerged(p.pr, at) && readiness.readyAt(p.pr.Number, at) {
				count++
			}
		}
		return count
	}
	start, last := waiting(from), waiting(end)
	out.summary = append(out.summary, fmt.Sprintf("ready and not merged: %d at the start, %d at the end", start, last))
	if last > start {
		out.fail("ready and not merged: %d at the end, more than the %d at the start", last, start)
	}

	var mergedWaits []time.Duration
	for _, p := range population {
		if goalMerged(p.pr, from, end) {
			mergedWaits = append(mergedWaits, p.wait)
		}
	}
	if len(mergedWaits) == 0 {
		out.summary = append(out.summary, "median wait of the merged pull requests: none merged")
	} else {
		out.summary = append(out.summary, fmt.Sprintf("median wait of the %d merged pull requests: %s", len(mergedWaits), goalMedian(mergedWaits)))
	}
}

// goalJobMinutes is the sum of the durations of the jobs of the week's group runs that from
// starts, in minutes, or UNKNOWN with the reason where any of them cannot be read.
func goalJobMinutes(weeks []goalJobWeek, from time.Time) string {
	i := slices.IndexFunc(weeks, func(w goalJobWeek) bool { return w.From.Equal(from) })
	if i < 0 {
		return "UNKNOWN (not read)"
	}
	week := weeks[i]
	if week.ReadError != "" {
		return "UNKNOWN (" + week.ReadError + ")"
	}
	var total time.Duration
	for _, run := range week.Runs {
		if run.ReadError != "" {
			return fmt.Sprintf("UNKNOWN (run %d: %s)", run.Run, run.ReadError)
		}
		if len(run.Jobs) == 0 {
			return fmt.Sprintf("UNKNOWN (run %d has no jobs)", run.Run)
		}
		for _, j := range run.Jobs {
			if j.Status != "completed" || j.StartedAt.IsZero() || j.CompletedAt.Before(j.StartedAt) {
				return fmt.Sprintf("UNKNOWN (run %d job %d has no finished duration)", run.Run, j.ID)
			}
			total += j.CompletedAt.Sub(j.StartedAt)
		}
	}
	return fmt.Sprintf("%.0f over %d runs", total.Minutes(), len(week.Runs))
}

// goalCheckMerged holds GitHub's merged search of the window to the pull requests' own facts:
// each pull request the search lists has a merged_at inside the window, and each whose merged_at
// is inside it is in the search. Anything else is UNKNOWN naming the pull request, never a merge
// dropped from merges a day or a merged pull request read as still waiting.
func goalCheckMerged(r *goalRecord, out *result) {
	if r.Merged == nil {
		out.unread("the window's merged pull requests were not read")
		return
	}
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
		}
	}
	for _, pr := range r.PullRequests {
		if goalMerged(pr, from, end) && !listed[pr.Number] {
			out.unread("#%d merged at %s in the window by its GitHub facts, and GitHub's merged search of the window does not list it", pr.Number, pr.MergedAt.Format(time.RFC3339))
		}
	}
}

// checkGoal judges R10 over the window: the population of pull requests ready at any time in it
// (goalPopulation), R10's rules on it (goalJudgePopulation), the share of group runs cancelled, and
// each landed commit's exact-tree evidence against the main record at its merge. A window with no
// ready pull request is UNKNOWN. The report also gives each week's group-run job-minutes, which
// gate nothing.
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
	if r.MergedBefore == nil {
		out.unread("the week before's merged pull requests were not read")
	}
	goalCheckMerged(r, &out)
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
		name string
		from time.Time
	}{{"the week before", from.Add(-goalWeek)}, {"the window", from}} {
		out.summary = append(out.summary, fmt.Sprintf("group-run job-minutes, %s: %s", week.name, goalJobMinutes(r.JobWeeks, week.from)))
	}
	bound := map[string]bool{}
	for _, pr := range r.PullRequests {
		if !goalMerged(pr, from, end) {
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
