package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
// Ranked holds the inputs mergewindow.CompareRank orders by; Dispatch answers none for a rank with
// no issue, not read, redacted, or recorded before ranks carried them.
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

// goalRanked is an issue's own rank and its effective rank (deliveryrank.Ranked).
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

// goalMember is a pull request a recorded group or staging holds, at a head, with its rank.
type goalMember struct {
	Number int       `json:"number"`
	Head   string    `json:"head"`
	Rank   *goalRank `json:"rank,omitempty"`
}

// goalLeftOut is a pull request a recorded group leaves out. Rank is nil in a record made before the
// groups read answered a left-out pull request's rank.
type goalLeftOut struct {
	Number       int       `json:"number"`
	Head         string    `json:"head"`
	Reason       string    `json:"reason"`
	Rank         *goalRank `json:"rank,omitempty"`
	OwnReadiness string    `json:"own_readiness,omitempty"`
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

// end is the window's end: Days whole days after From, the cutover's time.
func (r *goalRecord) end() time.Time { return r.From.Add(time.Duration(r.Days) * 24 * time.Hour) }

// collectGoal reads what goal's rules need for the window of o.days days from o.from, the cutover's
// time: main's first-parent history at --main-ref, read with git in the checkout it runs in at no
// GitHub cost (goalMainHistory), and down it, newest first, GitHub's GET
// /repos/{repo}/commits/{sha}/pulls answer for each commit, one core call each, to the boundary, the
// first whose pull request merged more than goalBoundarySlack before the week before's start
// (goalBoundary); GitHub's merged pull requests of the window and of the week before, whatever
// their base; the bot's recorded
// groups, stagings and merge journal from the day before the window through its end, and back to
// the day before the earliest creation among the pull requests merged in the window or ready in
// it; GitHub's facts of each of those pull requests, and through GraphQL the stack of each based
// off main whose merge commit main's history does not hold (pullStack); the window's group
// runs; and, for each landing the merge journal links (goalLandings), its staging's exact-tree
// evidence and the main record at its last merge. It records --job-minutes-file, job-minutes.sh's
// file of each week's runner job-minutes from the spend dataset, as it is (goalReadJobMinutes); it
// reads no job from GitHub. Every GitHub read keeps to the shared rate budgets (goalBudget): a core
// read waits for the core budget's reset while the budget is at its floor. A commit whose
// commits/pulls read fails records the failure, which the check names.
func collectGoal(ctx context.Context, c *apiClient, o options, r *goalRecord) error {
	r.Repo = o.repo
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return fmt.Errorf("--from is no RFC 3339 time: %w", err)
	}
	r.From, r.Days = from.UTC(), o.days
	r.JobMinutes, r.JobMinutesError = goalReadJobMinutes(o.jobMinutesFile)
	end := r.end()
	// Under `bazel run` the working directory is the binary's runfiles, and the checkout is
	// BUILD_WORKSPACE_DIRECTORY.
	r.MainHistory = goalMainHistory(ctx, os.Getenv("BUILD_WORKSPACE_DIRECTORY"), o.mainRef, end)
	c.budget = &goalBudget{remaining: -1}
	if o.githubTokenCommand != "" {
		c.tokenCommand = o.githubTokenCommand
		if err := c.renewToken(ctx); err != nil {
			return err
		}
	}
	// The walk ends at the boundary, or with none at a commit committed goalWalkFloor before the week
	// before's start; the commits below it are not recorded.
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
	// Without a group at or before a pull request's creation, its first ready record cannot be
	// proved and the check reports UNKNOWN, so the reads reach the day before each creation.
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
			// An unreadable creation time widens nothing: the check reports it UNKNOWN.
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
	// A pull request based off main whose merge commit is not on main's history merges into main
	// only as a layer of a stack whose trunk is main: its stack is read through GraphQL, as
	// Dispatch's merge window reads it.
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
	// Each landing the merge journal links gets its evidence: the last merge's commit and tree, its
	// staging's exact-tree evidence run and that run's tree, and the main record at the last merge.
	// A pull request the journal does not link is left to checkGoal, which names it UNKNOWN.
	recordBytes := map[int64][]byte{}
	landings, _, _ := goalLandings(r)
	for _, landing := range landings {
		land := landedRecord{Staging: landing.staging.ID, Commit: landing.last.MergeCommitSHA, MergedAt: *landing.last.MergedAt}
		readLandingEvidence := func() error {
			var err error
			if land.Tree, err = c.tree(ctx, o.repo, land.Commit); err != nil {
				return err
			}
			run, err := goalStagingRun(landing.staging)
			if err != nil {
				return err
			}
			land.Evidence, err = c.evidence(ctx, o.repo, run)
			if err != nil {
				if ctx.Err() != nil || !knownFailedCI(land.Evidence) {
					return err
				}
				land.Evidence.BazelReadError = err.Error()
			}
			if land.EvidenceTree, err = c.tree(ctx, o.repo, land.Evidence.Run.HeadSHA); err != nil {
				return err
			}
			if runVerdictJob(land.Evidence.Jobs) == mergebot.CICheck {
				return nil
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
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
		MergedBy struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"merged_by"`
	}
	err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &raw)
	return pullRequest{Number: raw.Number, NodeID: raw.NodeID, Head: raw.Head.SHA, Base: raw.Base.Ref, MergedBy: raw.MergedBy.Login, MergedByType: raw.MergedBy.Type,
		CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAt, MergeCommitSHA: raw.MergeCommitSHA}, err
}

// pullStack reads GitHub's stack object on pull request number through GraphQL, as Dispatch's
// merge window reads it: the stack's number and its trunk (baseRefName), nil for a pull request in
// no stack. GraphQL answers null for no stack, so null is a read, never a missing one.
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

// commitPulls reads the merged pull requests GitHub's GET /repos/{repo}/commits/{sha}/pulls
// answers for sha, a first-parent commit of main: for a commit on the default branch, the pull
// request that merged it. A full page of 100 is refused rather than read as the whole answer.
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

func unrecognizedCILayout(e runEvidence, verdict string) bool {
	return verdict == "" && slices.ContainsFunc(e.Jobs, func(j job) bool { return j.Name == mergebot.CICheck })
}

func knownFailedCI(e runEvidence) bool {
	if runVerdictJob(e.Jobs) != mergebot.CICheck || e.Run.Path != ciWorkflowPath ||
		e.Run.Status != "completed" || !cievidence.Conclusion(e.Run.Conclusion).IsExactFailure() {
		return false
	}
	j := e.Jobs[0]
	return j.ID > 0 && j.Status == "completed" && cievidence.Conclusion(j.Conclusion).IsExactFailure()
}

// Main's target labels are diagnostic only. The whole staged CI job still has to pass.
func (c *apiClient) mainBazelContext(ctx context.Context, repo string, staged workflowRun, targets []mergebot.FailedTarget) (*mainBazelContext, error) {
	var listing struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("/repos/%s/actions/workflows/ci.yaml/runs?branch=main&event=push&per_page=10&created=%s", repo,
		url.QueryEscape("<="+staged.CreatedAt.UTC().Format(time.RFC3339)))
	if err := c.get(ctx, path, &listing); err != nil {
		return nil, err
	}
	slices.SortFunc(listing.Runs, func(a, b workflowRun) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	})
	for _, run := range listing.Runs {
		if run.ID <= 0 || run.HeadSHA == "" || run.Path != ciWorkflowPath || run.HeadRepository.FullName != repo ||
			run.Event != "push" || run.HeadBranch != "main" || run.Attempt != 1 || run.Status != "completed" ||
			run.UpdatedAt.IsZero() || run.UpdatedAt.After(staged.CreatedAt) || !cievidence.Conclusion(run.Conclusion).IsExactFailure() {
			continue
		}
		jobs, err := c.jobs(ctx, repo, run.ID)
		if err != nil {
			return nil, err
		}
		if !knownFailedCI(runEvidence{Run: run, Jobs: jobs}) {
			continue
		}
		file, err := c.goalBazelEvidence(ctx, repo, run)
		if err != nil {
			return nil, err
		}
		match := &mainBazelContext{Run: run.ID}
		for _, target := range file.Targets {
			if slices.ContainsFunc(targets, func(staged mergebot.FailedTarget) bool { return staged.Label == target.Label }) {
				match.Targets = append(match.Targets, target)
			}
		}
		return match, nil
	}
	return nil, nil
}

func goalCIFailure(e runEvidence) (bool, error) {
	j := e.Jobs[0]
	if j.ID <= 0 || j.Status != "completed" || j.Conclusion == "" {
		return false, fmt.Errorf("job %s is not completed with a readable ID and conclusion", j.Name)
	}
	if e.Run.Conclusion != j.Conclusion {
		return false, fmt.Errorf("job %s concluded %s but its run concluded %q", j.Name, j.Conclusion, e.Run.Conclusion)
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

func (c *apiClient) goalBazelEvidence(ctx context.Context, repo string, run workflowRun) (*mergebot.FailedTargetsFile, error) {
	artifacts, err := c.artifacts(ctx, repo, run.ID)
	if err != nil {
		return nil, err
	}
	var found *artifact
	for i := range artifacts {
		a := &artifacts[i]
		if a.Name != runner.BazelBEPArtifact {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("multiple %s artifacts", a.Name)
		}
		found = a
	}
	if found == nil {
		return nil, fmt.Errorf("no %s artifact", runner.BazelBEPArtifact)
	}
	if found.WorkflowRun.ID != run.ID || run.HeadSHA == "" || found.WorkflowRun.HeadSHA != run.HeadSHA {
		return nil, fmt.Errorf("artifact %s belongs to run %d at head %q, not run %d at head %q", found.Name, found.WorkflowRun.ID, found.WorkflowRun.HeadSHA, run.ID, run.HeadSHA)
	}
	var file *mergebot.FailedTargetsFile
	err = c.visitBazelBEP(ctx, repo, *found, func(reader io.Reader) error {
		var err error
		file, err = mergebot.FailedTargetsFromBEP(reader)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s/%s: %w", found.Name, runner.BazelBEPFile, err)
	}
	if file == nil {
		return nil, fmt.Errorf("%s/%s names no failed Bazel test", found.Name, runner.BazelBEPFile)
	}
	var latest workflowRun
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d", repo, run.ID), &latest); err != nil {
		return nil, err
	}
	if latest.Attempt != run.Attempt {
		return nil, fmt.Errorf("attempt %d was current after reading %s; need attempt %d", latest.Attempt, found.Name, run.Attempt)
	}
	return file, nil
}

// A rerun may delete the first attempt's artifacts before the checker reads them.
func (c *apiClient) evidence(ctx context.Context, repo string, run int64) (runEvidence, error) {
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
	verdict := runVerdictJob(e.Jobs)
	switch {
	case unrecognizedCILayout(e, verdict):
		return e, fmt.Errorf("evidence run %d includes job %s but it is not the only job and has no %s verdict", run, mergebot.CICheck, mergebot.CIOKCheck)
	case verdict == mergebot.CICheck:
		if e.Run.ID != run || e.Run.Path != ciWorkflowPath || e.Run.Status != "completed" || e.Run.Attempt != 1 {
			return e, fmt.Errorf("evidence run %d job %s has no completed attempt 1 of %s", run, verdict, ciWorkflowPath)
		}
		failed, err := goalCIFailure(e)
		if err != nil {
			return e, fmt.Errorf("evidence run %d: %w", run, err)
		}
		if failed {
			file, err := c.goalBazelEvidence(ctx, repo, e.Run)
			if err != nil {
				return e, fmt.Errorf("evidence run %d job %s: %w", run, verdict, err)
			}
			e.FailedTargets[strconv.FormatInt(e.Jobs[0].ID, 10)] = file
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

// listed names pull requests as a report line does: "#1, #2".
func listed(numbers []int) string {
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(parts, ", ")
}

// goalCheckMerged holds GitHub's merged search of the window to the pull requests' own facts and to
// main's first-parent history. Each pull request the search lists has a merged_at inside the
// window, and each whose merged_at is inside it is in the search and carries its merge commit
// (merge_commit_sha). Where the history can place merges (onMain not nil), a first-parent commit
// belongs to the one merged pull request its commits/pulls answer names with a matching
// merge_commit_sha (goalCommit.merge): another whose merge_commit_sha is that commit, a
// fast-forward onto it into another base, did not merge into main and is listed outside the count,
// while one whose facts merge it into main, base main or not read, is UNKNOWN. A merge into main by
// its facts whose merge commit main's history does not hold is UNKNOWN; and a merge into another
// branch, whose merge commit main does not hold, is listed in the report and outside the count.
// Anything UNKNOWN names the pull request, never a merge dropped from merges a day or a merged pull
// request read as still waiting; so is a number the search lists more than once. It reports whether
// every merge time the waits read is known: false where the window's search was not read or a merge
// time is unreadable, which could leave a merged pull request read as still waiting.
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
			// goalCheckHistory names why main's history cannot place merges.
		case onHistory && number == 0:
			// goalCheckHistory names the commit whose pull request cannot be read.
		case onHistory && number != pr.Number && (pr.Base == goalMainBranch || pr.Base == ""):
			// A merge into main by its facts must own its commit; the listing below is for a
			// fast-forward into another base.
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

// checkGoal judges R10 over the window: the population of pull requests ready at any time in it
// (goalPopulation), R10's rules on it (goalJudgePopulation), the share of group runs cancelled, and
// each landing the merge journal links, its staging's exact-tree evidence against the main record
// at its last merge (goalCheckLandings). A window with no ready pull request is UNKNOWN. An UNKNOWN
// of the readiness records, the population or a merge time leaves R10's population rules unjudged;
// one of the count of merges into main (the merged searches and main's history) leaves only the
// floor unjudged, and the waits and the backlog, which do not read the count, are judged still.
// The report also gives the runner job-minutes of both weeks from the recorded job-minutes file
// (goalJobMinutes), which gate nothing.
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
