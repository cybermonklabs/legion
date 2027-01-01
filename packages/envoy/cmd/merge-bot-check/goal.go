package main

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func goalCommand() subcommand {
	command := newSubcommand("goal", "Checks R10 over the days from the cutover: the top-ranked 10% of ready pull requests wait at most 2 hours at the median and 4 hours at each hourly reading, merges a day hold their floor, no more are ready and not merged at the end than at the start, under 20% of group runs are cancelled, and no commit the bot merged adds a failed test.\nEvidence: main's first-parent history, GitHub's pull requests and group runs, and Dispatch's recorded groups, staging runs and merge journal. For a failed ci job that ran alone or with both package jobs skipped, read bazel-bep and report any named tests. For a split run, read each failed leg's artifact and compare to the main record at the last merge. Use --job-minutes-file for both weeks' runner job-minutes. These minutes do not affect the verdict.",
		collectGoal, checkGoal)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.from, "from", "", "the cutover's time, RFC 3339 (2026-12-09T05:00:00Z); the window starts there")
		fs.IntVar(&o.days, "days", 7, "number of days")
		fs.StringVar(&o.githubTokenCommand, "github-token-command", "", "a shell command that prints a GitHub token, run in place of GH_TOKEN for the first token, again 50 minutes after each token it gave, after a wait for a rate-limit reset and on a 401; what it prints is never shown or recorded")
		fs.StringVar(&o.jobMinutesFile, "job-minutes-file", "", "the file job-minutes.sh writes for the same --from and --days: each week's runner job-minutes, recorded with the rest; without it they are UNKNOWN")
		fs.StringVar(&o.mainRef, "main-ref", "origin/main", "the ref of main, in the checkout goal runs in (BUILD_WORKSPACE_DIRECTORY under bazel run), whose first-parent history counts the merges into main; fetch it first; a ref that starts with '-' is refused")
	}
	command.args = func(o *options) error {
		if o.days < 1 {
			return errors.New("--days must be positive")
		}
		return nil
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if _, err := time.Parse(time.RFC3339, o.from); err != nil {
			return errors.New("--from must be the cutover's time, RFC 3339 (2026-12-09T05:00:00Z)")
		}
		return nil
	}
	return command
}

const (
	goalMedianLimit = 2 * time.Hour
	goalOldestLimit = 4 * time.Hour
	goalWeek        = 7 * 24 * time.Hour
)

type goalRank struct {
	Known            bool        `json:"known"`
	Unread           string      `json:"unread"`
	HasIssue         bool        `json:"has_issue"`
	IssueKey         string      `json:"issue_key"`
	Project          string      `json:"project"`
	ResolvedPriority *int        `json:"resolved_priority"`
	BoardRank        string      `json:"board_rank"`
	Ranked           *goalRanked `json:"ranked"`
}

type goalRanked struct {
	Own       goalRankBase `json:"own"`
	Effective goalRankBase `json:"effective"`
}

type goalRankBase struct {
	Issue     string    `json:"issue"`
	Project   string    `json:"project"`
	Board     string    `json:"board"`
	CreatedAt time.Time `json:"created_at"`
}

func (b goalRankBase) base() deliveryrank.Base {
	return deliveryrank.Base{Issue: b.Issue, Project: b.Project, Board: b.Board, CreatedAt: b.CreatedAt}
}

func (r goalRank) delivery() mergewindow.DeliveryRank {
	rank := mergewindow.DeliveryRank{Known: r.Known, Unread: r.Unread, HasIssue: r.HasIssue, IssueKey: r.IssueKey, Project: r.Project, Priority: r.ResolvedPriority, BoardRank: r.BoardRank}
	if r.Ranked != nil {
		rank.Ranked = deliveryrank.Ranked{Own: r.Ranked.Own.base(), Effective: r.Ranked.Effective.base()}
	}
	return rank
}

type goalMember struct {
	Number int       `json:"number"`
	Head   string    `json:"head"`
	Rank   *goalRank `json:"rank,omitempty"`
}

type goalLeftOut struct {
	Number int       `json:"number"`
	Head   string    `json:"head"`
	Reason string    `json:"reason"`
	Rank   *goalRank `json:"rank,omitempty"`
}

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
	switch {
	case doc.Repo == "":
		return "UNKNOWN (the job-minutes file names no repository: it is not job-minutes.sh's output)"
	case !strings.EqualFold(doc.Repo, r.Repo):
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

func (r *goalRecord) end() time.Time { return r.From.Add(time.Duration(r.Days) * 24 * time.Hour) }

func collectGoal(ctx context.Context, c *apiClient, o options, r *goalRecord) error {
	r.Repo = o.repo
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return fmt.Errorf("--from is no RFC 3339 time: %w", err)
	}
	r.From, r.Days = from.UTC(), o.days
	r.JobMinutes, r.JobMinutesError = goalReadJobMinutes(o.jobMinutesFile)
	end := r.end()
	r.MainHistory = goalMainHistory(ctx, os.Getenv("BUILD_WORKSPACE_DIRECTORY"), o.mainRef, end)
	c.budget = &goalBudget{remaining: -1, clock: c.clock}
	if o.githubTokenCommand != "" {
		c.tokenCommand = o.githubTokenCommand
		if err := c.renewToken(ctx); err != nil {
			return err
		}
	}
	floor := r.From.Add(-goalWeek - goalWalkFloor)
	for i := range r.MainHistory.Commits {
		commit := &r.MainHistory.Commits[i]
		if commit.CommittedAt.Before(floor) {
			r.MainHistory.Commits = r.MainHistory.Commits[:i]
			break
		}
		pulls, err := c.commitPulls(ctx, o.repo, commit.SHA)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			commit.PullsError = err.Error()
			continue
		}
		commit.Pulls, commit.PullsRead = pulls, true
		if goalWalkStops(r, *commit) {
			r.MainHistory.Commits = r.MainHistory.Commits[:i+1]
			break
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
	readPullRequests := func(numbers []int) error {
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
	if err := readPullRequests(merged); err != nil {
		return err
	}
	readDispatchDays := func(first, last time.Time) error {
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
			var journal goalJournalDay
			if err := c.dispatchGet(ctx, "journal", o.repo, day.Format(time.DateOnly), &journal); err != nil {
				return err
			}
			goalAddJournal(r, journal.Rows)
		}
		return nil
	}
	utcDay := func(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }
	first := utcDay(r.From).AddDate(0, 0, -1)
	if err := readDispatchDays(first, utcDay(end)); err != nil {
		return err
	}
	for {
		if err := readPullRequests(newGoalReadiness(r.Groups, r.Stagings).candidates(r.From, end)); err != nil {
			return err
		}
		earliest := first
		for _, pr := range r.PullRequests {
			if day := utcDay(pr.CreatedAt).AddDate(0, 0, -1); !pr.CreatedAt.IsZero() && day.Before(earliest) {
				earliest = day
			}
		}
		if !earliest.Before(first) {
			break
		}
		if err := readDispatchDays(earliest, first.AddDate(0, 0, -1)); err != nil {
			return err
		}
		first = earliest
	}
	slices.SortFunc(r.PullRequests, func(a, b pullRequest) int { return cmp.Compare(a.Number, b.Number) })
	onMain := goalOnMain(r)
	for i := range r.PullRequests {
		pr := &r.PullRequests[i]
		if pr.Base == "" || pr.Base == goalMainBranch || goalMergeIsOnMain(pr.MergeCommitSHA, pr.Number, onMain) {
			continue
		}
		stack, err := c.pullStack(ctx, o.repo, pr.Number)
		if err != nil {
			return fmt.Errorf("#%d's stack not read: %w", pr.Number, err)
		}
		pr.Stack, pr.StackRead = stack, true
	}
	if err := c.readGoalBases(ctx, o.repo, r); err != nil {
		return err
	}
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
	var publications []recordPublication
	var pubErr error
	publicationsRead := false
	recordBytes := map[int64][]byte{}
	landings, _, _ := goalLandings(r)
	for _, landing := range landings {
		land := landedRecord{Staging: landing.staging.ID, Commit: landing.last.MergeCommitSHA, MergedAt: *landing.last.MergedAt}
		readLandingEvidence := func() error {
			var err error
			if land.Tree, err = c.tree(ctx, o.repo, land.Commit); err != nil {
				return err
			}
			push, err := goalStagingPush(landing.staging)
			if err != nil {
				return err
			}
			land.Evidence, err = c.evidence(ctx, o.repo, push.Run, landing.staging)
			if err != nil {
				if ctx.Err() != nil || !knownFailedCI(land.Evidence) {
					return err
				}
				land.Evidence.BazelReadError = err.Error()
			}
			if land.EvidenceTree, err = c.tree(ctx, o.repo, land.Evidence.Run.HeadSHA); err != nil {
				return err
			}
			if ci, err := goalCIJob(land.Evidence); err != nil || ci != nil {
				return err
			}
			if len(push.BaseRuns) != 0 {
				land.BaseEvidence, err = c.readRecordedBase(ctx, o.repo, landing.staging.BaseSHA, push.BaseRuns, c.goalBaseFailures)
				if err != nil {
					return err
				}
				legs, err := goalReplayedBase(land.Evidence, push.BaseRuns, land.BaseEvidence)
				if err != nil {
					return err
				}
				if !goalNeedsMainRecord(legs) {
					return nil
				}
			}
			if !publicationsRead {
				publications, pubErr = c.recordPublications(ctx, o.repo)
				publicationsRead = true
			}
			if pubErr != nil {
				return fmt.Errorf("the main records cannot be read: %w", pubErr)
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
			return nil
		}
		if err := readLandingEvidence(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			land.ReadError = err.Error()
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
		ClosedAt       *time.Time `json:"closed_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			SHA  string `json:"sha"`
			Ref  string `json:"ref"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref  string `json:"ref"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"base"`
		MergedBy struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"merged_by"`
	}
	err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &raw)
	cross := raw.Head.Repo == nil || !strings.EqualFold(raw.Head.Repo.FullName, raw.Base.Repo.FullName)
	return pullRequest{Number: raw.Number, NodeID: raw.NodeID, Head: raw.Head.SHA, HeadRef: raw.Head.Ref, CrossRepository: cross, Base: raw.Base.Ref, MergedBy: raw.MergedBy.Login, MergedByType: raw.MergedBy.Type,
		CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAt, ClosedAt: raw.ClosedAt, MergeCommitSHA: raw.MergeCommitSHA}, err
}

func (c *apiClient) pullStack(ctx context.Context, repo string, number int) (*goalStack, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var data struct {
		Repository struct {
			PullRequest *struct {
				Stack *struct {
					Number      int    `json:"number"`
					BaseRefName string `json:"baseRefName"`
				} `json:"stack"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := c.graphql(ctx, `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){stack{number baseRefName}}}}`,
		map[string]any{"owner": owner, "name": name, "number": number}, &data); err != nil {
		return nil, err
	}
	switch pr := data.Repository.PullRequest; {
	case pr == nil:
		return nil, fmt.Errorf("GitHub GraphQL answers no pull request #%d", number)
	case pr.Stack == nil:
		return nil, nil
	case pr.Stack.BaseRefName == "":
		return nil, fmt.Errorf("GitHub GraphQL answers a stack of #%d with no trunk", number)
	default:
		return &goalStack{Number: pr.Stack.Number, Trunk: pr.Stack.BaseRefName}, nil
	}
}

func goalReadsBase(pr pullRequest) bool {
	return pr.MergedAt == nil && pr.Base != "" && pr.Base != goalMainBranch && pr.StackRead && pr.Stack == nil
}

func (c *apiClient) readGoalBases(ctx context.Context, repo string, r *goalRecord) error {
	from, end := r.From, r.end()
	branches := map[string]bool{}
	for _, pr := range r.PullRequests {
		if goalReadsBase(pr) {
			branches[pr.Base] = true
		}
	}
	for _, branch := range slices.Sorted(maps.Keys(branches)) {
		rows, err := pageList[struct {
			Number    int        `json:"number"`
			CreatedAt time.Time  `json:"created_at"`
			ClosedAt  *time.Time `json:"closed_at"`
			Base      struct {
				Ref string `json:"ref"`
			} `json:"base"`
		}](ctx, c, "/repos/"+repo+"/pulls?"+url.Values{"state": {"all"}, "base": {branch}}.Encode(), "")
		if err != nil {
			return fmt.Errorf("the pull requests based on %s not read: %w", branch, err)
		}
		base := goalBase{Branch: branch, PullRequests: []goalBasedPull{}}
		for _, row := range rows {
			switch {
			case row.Number <= 0 || row.CreatedAt.IsZero():
				return fmt.Errorf("GitHub lists a pull request based on %s with no number or no creation time", branch)
			case row.Base.Ref != branch:
				return fmt.Errorf("GitHub lists #%d among the pull requests based on %s, and its base is %q", row.Number, branch, row.Base.Ref)
			case row.CreatedAt.After(end) || row.ClosedAt != nil && !row.ClosedAt.After(from):
				continue
			}
			base.PullRequests = append(base.PullRequests, goalBasedPull{Number: row.Number, CreatedAt: row.CreatedAt, ClosedAt: row.ClosedAt})
		}
		r.Bases = append(r.Bases, base)
	}
	return nil
}

func (c *apiClient) commitPulls(ctx context.Context, repo, sha string) ([]goalCommitPull, error) {
	var raw []struct {
		Number         int        `json:"number"`
		MergedAt       *time.Time `json:"merged_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Base           struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/commits/%s/pulls?per_page=100", repo, sha), &raw); err != nil {
		return nil, err
	}
	if len(raw) == 100 {
		return nil, fmt.Errorf("GitHub GET /repos/%s/commits/%s/pulls answers a full page of 100 pull requests", repo, sha)
	}
	var pulls []goalCommitPull
	for _, p := range raw {
		if p.MergedAt != nil {
			pulls = append(pulls, goalCommitPull{Number: p.Number, MergedAt: p.MergedAt.UTC(), Base: p.Base.Ref, MergeCommitSHA: p.MergeCommitSHA})
		}
	}
	return pulls, nil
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

func goalCIJob(e runEvidence) (*job, error) {
	index := stagingCIIndex(e.Jobs)
	if index < 0 {
		if slices.ContainsFunc(e.Jobs, func(entry job) bool { return entry.Name == ciPrepareJob || entry.Name == ciPartJob }) {
			return nil, fmt.Errorf("staging requires one %s job and both package jobs skipped on the same head", mergebot.CICheck)
		}
		if slices.ContainsFunc(e.Jobs, func(entry job) bool { return entry.Name == mergebot.CICheck }) {
			return nil, fmt.Errorf("job %s is not the only job and has no %s verdict or valid skipped package jobs", mergebot.CICheck, mergebot.CIOKCheck)
		}
		return nil, nil
	}
	ci := &e.Jobs[index]
	if len(e.Jobs) > 1 && (e.Run.Event != stagingEvent || !stagingRef.MatchString(e.Run.HeadBranch) ||
		e.Run.Path != ciWorkflowPath || ci.HeadSHA == "") {
		return nil, fmt.Errorf("job %s with skipped package jobs requires a staging push of %s with a known head", ci.Name, ciWorkflowPath)
	}
	if ci.HeadSHA != "" && ci.HeadSHA != e.Run.HeadSHA {
		return nil, fmt.Errorf("job %s tests %s, not the run head %s", ci.Name, ci.HeadSHA, e.Run.HeadSHA)
	}
	return ci, nil
}

func knownFailedCI(e runEvidence) bool {
	if e.Run.Path != ciWorkflowPath ||
		e.Run.Status != "completed" || !cievidence.Conclusion(e.Run.Conclusion).IsExactFailure() {
		return false
	}
	ci, err := goalCIJob(e)
	return err == nil && ci != nil && ci.ID > 0 && ci.Status == "completed" && cievidence.Conclusion(ci.Conclusion).IsExactFailure()
}

const mainCacheWorkflowPath = ".github/workflows/main-cache.yaml"

func failedMainCacheParts(e runEvidence) []string {
	if e.Run.Path != mainCacheWorkflowPath || e.Run.Status != "completed" || !cievidence.Conclusion(e.Run.Conclusion).IsExactFailure() {
		return nil
	}
	var parts []string
	for _, j := range e.Jobs {
		name, isPart := strings.CutPrefix(j.Name, "main-cache (")
		part, closed := strings.CutSuffix(name, ")")
		if isPart && closed && j.ID > 0 && j.Status == "completed" && cievidence.Conclusion(j.Conclusion).IsExactFailure() {
			parts = append(parts, part)
		}
	}
	return parts
}

func (c *apiClient) mainBazelContext(ctx context.Context, repo string, staged workflowRun, targets []mergebot.FailedTarget) (*mainBazelContext, error) {
	var listing struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("/repos/%s/actions/workflows/main-cache.yaml/runs?branch=main&event=push&per_page=10&created=%s", repo,
		url.QueryEscape("<="+staged.CreatedAt.UTC().Format(time.RFC3339)))
	if err := c.get(ctx, path, &listing); err != nil {
		return nil, err
	}
	slices.SortFunc(listing.Runs, func(a, b workflowRun) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	})
	for _, run := range listing.Runs {
		if run.ID <= 0 || run.HeadSHA == "" || run.Path != mainCacheWorkflowPath || run.HeadRepository.FullName != repo ||
			run.Event != "push" || run.HeadBranch != "main" || run.Attempt != 1 || run.Status != "completed" ||
			run.UpdatedAt.IsZero() || run.UpdatedAt.After(staged.CreatedAt) || !cievidence.Conclusion(run.Conclusion).IsExactFailure() {
			continue
		}
		jobs, err := c.jobs(ctx, repo, run.ID)
		if err != nil {
			return nil, err
		}
		parts := failedMainCacheParts(runEvidence{Run: run, Jobs: jobs})
		if len(parts) == 0 {
			continue
		}
		match := &mainBazelContext{Run: run.ID}
		var unread []error
		for _, part := range parts {
			file, err := c.goalBazelEvidence(ctx, repo, run, runner.BazelBEPArtifact+"-"+part, stagingRead{})
			if err != nil {
				unread = append(unread, err)
				continue
			}
			if file.Infrastructure != "" {
				unread = append(unread, fmt.Errorf("%s: %s", part, file.Infrastructure))
			}
			for _, target := range file.Targets {
				if slices.ContainsFunc(targets, func(staged mergebot.FailedTarget) bool { return staged.Label == target.Label }) {
					match.Targets = append(match.Targets, target)
				}
			}
		}
		return match, errors.Join(unread...)
	}
	return nil, nil
}

func goalCIFailure(run workflowRun, j *job) (bool, error) {
	if j.ID <= 0 || j.Status != "completed" || j.Conclusion == "" {
		return false, fmt.Errorf("job %s is not completed with a readable ID and conclusion", j.Name)
	}
	if run.Conclusion != j.Conclusion {
		return false, fmt.Errorf("job %s concluded %s but its run concluded %q", j.Name, j.Conclusion, run.Conclusion)
	}
	switch {
	case cievidence.Conclusion(j.Conclusion).IsExactFailure():
		buildFailed := false
		for _, step := range j.Steps {
			if step.Name != runner.BazelBuildStep {
				continue
			}
			if buildFailed || step.Status != "completed" || step.Conclusion == nil || !cievidence.Conclusion(*step.Conclusion).IsExactFailure() {
				return false, fmt.Errorf("job %s does not have one failed %q step", j.Name, runner.BazelBuildStep)
			}
			buildFailed = true
		}
		if !buildFailed {
			return false, fmt.Errorf("job %s has no %q step", j.Name, runner.BazelBuildStep)
		}
		return true, nil
	case cievidence.Conclusion(j.Conclusion).Class() == cievidence.ClassPass:
		return false, nil
	default:
		return false, fmt.Errorf("job %s concluded %s without a test verdict", j.Name, j.Conclusion)
	}
}

func (c *apiClient) goalBazelEvidence(ctx context.Context, repo string, run workflowRun, name string, staging stagingRead) (*mergebot.FailedTargetsFile, error) {
	artifacts, err := c.artifacts(ctx, repo, run.ID)
	if err != nil {
		return nil, err
	}
	var found *artifact
	for i := range artifacts {
		a := &artifacts[i]
		if a.Name != name {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("multiple %s artifacts", a.Name)
		}
		found = a
	}
	if found == nil {
		return nil, fmt.Errorf("no %s artifact", name)
	}
	if found.WorkflowRun.ID != run.ID || run.HeadSHA == "" || found.WorkflowRun.HeadSHA != run.HeadSHA {
		return nil, fmt.Errorf("artifact %s belongs to run %d at head %q, not run %d at head %q", found.Name, found.WorkflowRun.ID, found.WorkflowRun.HeadSHA, run.ID, run.HeadSHA)
	}
	var file *mergebot.FailedTargetsFile
	job := mergebot.CICheck
	mainCache := run.Path == mainCacheWorkflowPath
	if mainCache {
		part, ok := strings.CutPrefix(name, runner.BazelBEPArtifact+"-")
		if !ok || part == "" {
			return nil, fmt.Errorf("artifact %s names no main-cache part", name)
		}
		job = "main-cache-" + part
	}
	err = c.artifactArchive(ctx, repo, *found, func(archive *zip.Reader) error {
		var latest workflowRun
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d", repo, run.ID), &latest); err != nil {
			return err
		}
		if latest.Attempt != run.Attempt {
			return fmt.Errorf("attempt %d was current after reading %s; need attempt %d", latest.Attempt, found.Name, run.Attempt)
		}
		if latest.ID != run.ID || latest.HeadSHA != run.HeadSHA || latest.Event != run.Event {
			return fmt.Errorf("workflow run changed identity after reading %s", found.Name)
		}
		scope := mergebotgithub.BazelArchiveRun{
			ID:    fmt.Sprintf("%s/%d/%d/%s", repo, run.ID, run.Attempt, job),
			Event: latest.Event, HeadSHA: latest.HeadSHA, BaseSHA: staging.BaseSHA, StagingHeadSHA: staging.SHA,
			MainCache: mainCache,
		}
		if len(latest.PullRequests) == 1 {
			scope.PullRequest = latest.PullRequests[0].Number
		}
		var err error
		file, err = scope.FailedTargets(archive, func(number int) (string, error) {
			pr, err := c.pullRequest(ctx, repo, number)
			return pr.Base, err
		}, func(sha string) ([]string, error) {
			var commit struct {
				SHA     string `json:"sha"`
				Parents []struct {
					SHA string `json:"sha"`
				} `json:"parents"`
			}
			if err := c.get(ctx, fmt.Sprintf("/repos/%s/git/commits/%s", repo, sha), &commit); err != nil {
				return nil, err
			}
			if commit.SHA != sha {
				return nil, fmt.Errorf("GitHub returned commit %q for %s", commit.SHA, sha)
			}
			parents := make([]string, len(commit.Parents))
			for i, parent := range commit.Parents {
				parents[i] = parent.SHA
			}
			return parents, nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", found.Name, err)
	}
	if file == nil {
		return nil, fmt.Errorf("%s names no failed Bazel target", found.Name)
	}
	return file, nil
}

func (c *apiClient) evidence(ctx context.Context, repo string, run int64, staging stagingRead) (runEvidence, error) {
	var e runEvidence
	var latest workflowRun
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d", repo, run), &latest); err != nil {
		return e, err
	}
	switch {
	case latest.Attempt < 1:
		return e, fmt.Errorf("evidence run %d gives no run_attempt", run)
	case latest.Attempt != 1:
		return e, fmt.Errorf("staging run %d's latest attempt is %d; the bot judged attempt 1, whose failed-target files a re-run may have deleted", run, latest.Attempt)
	}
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
	ci, err := goalCIJob(e)
	if err != nil {
		return e, fmt.Errorf("evidence run %d: %w", run, err)
	}
	if ci != nil {
		if e.Run.ID != run || e.Run.Path != ciWorkflowPath || e.Run.Status != "completed" || e.Run.Attempt != 1 {
			return e, fmt.Errorf("evidence run %d job %s has no completed attempt 1 of %s", run, ci.Name, ciWorkflowPath)
		}
		failed, err := goalCIFailure(e.Run, ci)
		if err != nil {
			return e, fmt.Errorf("evidence run %d: %w", run, err)
		}
		if failed {
			staged := staging.ID != "" || staging.SHA != "" || staging.BaseSHA != ""
			if staged && (staging.SHA == "" || e.Run.Event != mergebot.StagingRunEvent || e.Run.HeadSHA != staging.SHA) {
				return e, fmt.Errorf("evidence run %d job %s disagrees with staging head %q", run, ci.Name, staging.SHA)
			}
			file, err := c.goalBazelEvidence(ctx, repo, e.Run, runner.BazelBEPArtifact, staging)
			if err != nil {
				return e, fmt.Errorf("evidence run %d job %s: %w", run, ci.Name, err)
			}
			e.FailedTargets[strconv.FormatInt(ci.ID, 10)] = file
			e.BazelReadError = file.Infrastructure
			if e.Run.Event == "push" && stagingRef.MatchString(e.Run.HeadBranch) && !e.Run.CreatedAt.IsZero() {
				e.MainCI, err = c.mainBazelContext(ctx, repo, e.Run, file.Targets)
				if err != nil {
					e.MainCIError = err.Error()
				}
			}
		}
		return e, nil
	}
	var artifacts []artifact
	for _, j := range e.Jobs {
		class := cievidence.Conclusion(j.Conclusion).Class()
		if class == cievidence.ClassPass || class == cievidence.ClassNoResult || j.Name == mergebot.CIOKCheck {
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
				evidence := mergebot.DecodeFailedTargets(b)
				if evidence.DecodeError != nil || evidence.File == nil {
					return e, fmt.Errorf("evidence run %d: invalid failed-target file", run)
				}
				e.FailedTargets[strconv.FormatInt(j.ID, 10)] = evidence.File
			}
		}
	}
	return e, nil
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

func goalCheckRepeats(numbers []int, search string, out *result) {
	seen := make(map[int]bool, len(numbers))
	for _, number := range numbers {
		if seen[number] {
			out.unread("#%d is listed more than once in GitHub's merged search of %s", number, search)
		}
		seen[number] = true
	}
}

func listed(numbers []int) string {
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(parts, ", ")
}

func goalCheckMerged(r *goalRecord, onMain map[string]int, out *result) (mergeTimesKnown bool) {
	if r.Merged == nil {
		out.unread("the window's merged pull requests were not read")
		return false
	}
	mergeTimesKnown = true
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
			mergeTimesKnown = false
			out.unread("#%d merge time is unreadable: GitHub's merged search lists it in the window, and its merged_at is null", number)
		case !goalMerged(pr, from, end):
			mergeTimesKnown = false
			out.unread("#%d merge time is unreadable: GitHub's merged search lists it in the window, and its merged_at %s is outside it", number, pr.MergedAt.Format(time.RFC3339))
		}
	}
	var elsewhere, fastForwards []string
	for _, pr := range r.PullRequests {
		if !goalMerged(pr, from, end) {
			continue
		}
		merged := pr.MergedAt.UTC().Format(time.RFC3339)
		if !listed[pr.Number] {
			out.unread("#%d merged at %s in the window by its GitHub facts, and GitHub's merged search of the window does not list it", pr.Number, merged)
		}
		number, onHistory := onMain[pr.MergeCommitSHA]
		switch {
		case pr.MergeCommitSHA == "":
			out.unread("#%d merged at %s in the window with no merge_commit_sha in its GitHub facts", pr.Number, merged)
		case onMain == nil:
		case onHistory && number == 0:
		case onHistory && number != pr.Number && (pr.Base == goalMainBranch || pr.Base == ""):
			out.unread("#%d merged at %s in the window into main by its GitHub facts, and GitHub's commits/pulls answer gives its merge commit %.12s to #%d", pr.Number, merged, pr.MergeCommitSHA, number)
		case onHistory && number != pr.Number:
			fastForwards = append(fastForwards, fmt.Sprintf("#%d into %s (commit %.12s, #%d's merge)", pr.Number, pr.Base, pr.MergeCommitSHA, number))
		case onHistory:
		case pr.Base == goalMainBranch:
			out.unread("#%d merged at %s in the window into %s by its GitHub facts, and its merge commit %s is not on main's first-parent history at %s", pr.Number, merged, goalMainBranch, pr.MergeCommitSHA, r.MainHistory.Ref)
		case pr.Base == "":
			out.unread("#%d merged at %s in the window, its base was not read, and its merge commit %s is not on main's first-parent history at %s", pr.Number, merged, pr.MergeCommitSHA, r.MainHistory.Ref)
		default:
			elsewhere = append(elsewhere, fmt.Sprintf("#%d into %s", pr.Number, pr.Base))
		}
	}
	if len(elsewhere) > 0 {
		out.summary = append(out.summary, "merged in the window with no merge commit on main's first-parent history, outside the count: "+strings.Join(elsewhere, ", "))
	}
	if len(fastForwards) > 0 {
		out.summary = append(out.summary, "merged in the window with a merge commit that main's first-parent history gives to another pull request, outside the count: "+strings.Join(fastForwards, ", "))
	}
	return mergeTimesKnown
}

func checkGoal(r *goalRecord, _ options) result {
	var out result
	if r.From.IsZero() || r.Days < 1 {
		out.unread("the record names no window")
		return out
	}
	from, end := r.From, r.end()
	readinessKnown := out.judged(func() {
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
	})
	onMain := goalOnMain(r)
	var mergeTimesKnown bool
	var before, merged int
	countKnown := out.judged(func() {
		if r.MergedBefore == nil {
			out.unread("the week before's merged pull requests were not read")
		}
		goalCheckRepeats(r.MergedBefore, "the week before", &out)
		mergeTimesKnown = goalCheckMerged(r, onMain, &out)
		before, merged = goalCheckHistory(r, &out)
	})
	readiness := newGoalReadiness(r.Groups, r.Stagings)
	var population []goalReady
	var borrowed, ready int
	populationRead := out.judged(func() { population, borrowed, ready = goalPopulation(r, readiness, onMain, &out) })
	populationKnown := readinessKnown && mergeTimesKnown && populationRead
	out.summary = append(out.summary, fmt.Sprintf("window %s to %s: %d ready pull requests; %d take their rank from another of their records, their first ready record having none",
		from.Format(time.RFC3339), end.Format(time.RFC3339), len(population), borrowed))
	switch {
	case ready == 0:
		out.unread("the window has no ready pull request")
	case !populationKnown:
		out.summary = append(out.summary, "R10's population rules are not judged: the population is UNKNOWN")
	default:
		goalJudgePopulation(r, readiness, population, merged, before, countKnown, &out)
	}
	for _, week := range []struct {
		name     string
		from, to time.Time
	}{{"the week before", from.Add(-goalWeek), from}, {"the window", from, end}} {
		out.summary = append(out.summary, fmt.Sprintf("runner job-minutes, %s: %s", week.name, goalJobMinutes(r, week.name, week.from, week.to)))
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
	goalCheckLandings(r, &out)
	return out
}
