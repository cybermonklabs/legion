package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"reflect"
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
	command := newSubcommand("goal", "Checks R10 over the days from the cutover: the top-ranked 10% of ready pull requests wait at most 2 hours at the median and 4 hours at each hourly reading, merges a day hold their floor, no more are ready and not merged at the end than at the start, under 20% of group runs are cancelled, and no commit the bot merged adds a failed test.\nEvidence: the configured branch's first-parent history, GitHub's pull requests and group runs, and Dispatch's recorded groups, staging runs and merge journal. For a failed work job that ran alone or with every configured skipped job, read bazel-bep and report any named tests. For a split run, read each failed leg's artifact and compare to the main record at the last merge. Use --job-minutes-file for both weeks' runner job-minutes. These minutes do not affect the verdict.",
		collectGoal, checkGoal)
	command.flags = func(fs *flag.FlagSet, o *options) {
		actionsConfigFlag(fs, o)
		fs.StringVar(&o.mainRecordWorkflow, "main-record-workflow", "", "repository-relative workflow path that publishes main-record artifacts: the merge bot's "+mergebotgithub.MainRecordWorkflow)
		fs.StringVar(&o.mainCacheWorkflow, "main-cache-workflow", "", "workflow filename for historical main-branch Bazel evidence")
		fs.StringVar(&o.mainCacheJob, "main-cache-job", "", "job display name or matrix job name before the part suffix for historical main-branch Bazel evidence")
		fs.StringVar(&o.from, "from", "", "the time the window starts, RFC 3339 (2026-01-02T15:04:05Z); for a first reading, the time the bot took over merging")
		fs.IntVar(&o.days, "days", 7, "number of days")
		fs.StringVar(&o.githubTokenCommand, "github-token-command", "", "a shell command that prints a GitHub token, run in place of GH_TOKEN for the first token, again 50 minutes after each token it gave, after a wait for a rate-limit reset and on a 401; what it prints is never shown or recorded")
		fs.StringVar(&o.jobMinutesFile, "job-minutes-file", "", "the file job-minutes.sh writes for the same --from and --days: each week's runner job-minutes, recorded with the rest; without it they are UNKNOWN")
		fs.StringVar(&o.branch, "branch", "", "GitHub branch the merge bot merges into")
		fs.StringVar(&o.botLogin, "bot-login", "", "GitHub login the merge bot merges with")
		fs.StringVar(&o.mainRef, "main-ref", "", "the ref of the branch, in the checkout goal runs in (BUILD_WORKSPACE_DIRECTORY under bazel run), whose first-parent history counts the merges into it; defaults to origin/<branch>; fetch it first; a ref that starts with '-' is refused")
	}
	command.args = func(o *options) error {
		if o.fromFile != "" {
			return nil
		}
		if o.days < 1 {
			return errors.New("--days must be positive")
		}
		if (o.mainCacheWorkflow == "") != (o.mainCacheJob == "") {
			return errors.New("--main-cache-workflow and --main-cache-job must be supplied together")
		}
		if o.mainCacheWorkflow != "" && !isWorkflowFilename(o.mainCacheWorkflow) {
			return errors.New("--main-cache-workflow must be a .yml or .yaml filename under .github/workflows")
		}
		if o.mainRecordWorkflow != "" && o.mainRecordWorkflow != mergebotgithub.MainRecordWorkflow {
			return fmt.Errorf("--main-record-workflow %q is not the merge bot's %q", o.mainRecordWorkflow, mergebotgithub.MainRecordWorkflow)
		}
		return nil
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		if suppliedFlag(fs, "actions-config") {
			if err := actionsEvidence(o.actions); err != nil {
				return err
			}
		}
		return validateReplayArguments(fs,
			replayArgument{"from", validReplayTime(o.from, time.RFC3339), "be the time the window starts, RFC 3339"},
			replayArgument{"days", o.days > 0 && o.days <= int((1<<63-1)/(24*time.Hour)), "be a positive number of days within the supported duration"},
			replayArgument{"main-ref", validReplayRef(o.mainRef), "name a git ref"},
			replayArgument{"branch", validBranch(o.branch) == nil, "name a GitHub branch without refs/heads/"},
			replayArgument{"bot-login", validBotLogin(o.botLogin) == nil, "name the GitHub bot user"},
			replayArgument{"main-record-workflow", strings.TrimSpace(o.mainRecordWorkflow) != "", "name the workflow that publishes main records"},
			replayArgument{"job-minutes-file", o.jobMinutesFile != "", "name the job-minutes file"},
			replayArgument{"main-cache-workflow", isWorkflowFilename(o.mainCacheWorkflow), "be a .yml or .yaml filename under .github/workflows"},
			replayArgument{"main-cache-job", strings.TrimSpace(o.mainCacheJob) != "", "name the main-branch evidence job"},
		)
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		if _, err := time.Parse(time.RFC3339, o.from); err != nil {
			return errors.New("--from must be the time the window starts, RFC 3339 (2026-01-02T15:04:05Z)")
		}
		if err := validBranch(o.branch); err != nil {
			return err
		}
		if err := validBotLogin(o.botLogin); err != nil {
			return err
		}
		if !suppliedFlag(fs, "main-ref") {
			o.mainRef = "origin/" + o.branch
		}
		return nil
	}
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		record := data.(*goalRecord)
		if o.fromFile != "" {
			if err := record.matchWindowFlags(o, fs); err != nil {
				return err
			}
		}
		return prepareGoal(record, o)
	}
	return command
}

func suppliedFlag(fs *flag.FlagSet, name string) bool {
	supplied := false
	fs.Visit(func(f *flag.Flag) { supplied = supplied || f.Name == name })
	return supplied
}

type replayArgument struct {
	name        string
	valid       bool
	requirement string
}

func validateReplayArguments(fs *flag.FlagSet, args ...replayArgument) error {
	for _, arg := range args {
		if !arg.valid && suppliedFlag(fs, arg.name) {
			return fmt.Errorf("--%s must %s", arg.name, arg.requirement)
		}
	}
	return nil
}

func validReplayTime(value, layout string) bool {
	_, err := time.Parse(layout, value)
	return err == nil
}

func validReplayRef(ref string) bool {
	return strings.TrimSpace(ref) != "" && !strings.HasPrefix(ref, "-")
}

func validBranch(branch string) error {
	if branch == "" || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "refs/") ||
		strings.ContainsAny(branch, " \t\r\n~^:?*[\\") {
		return errors.New("--branch must name the GitHub branch the merge bot merges into, without refs/heads/")
	}
	return nil
}

func validBotLogin(login string) error {
	if login == "" || strings.ContainsAny(login, " \t\r\n/\\") {
		return errors.New("--bot-login must name the GitHub login the merge bot merges with")
	}
	return nil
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
	Number       int       `json:"number"`
	Head         string    `json:"head"`
	Reason       string    `json:"reason"`
	Rank         *goalRank `json:"rank,omitempty"`
	OwnReadiness string    `json:"own_readiness,omitempty"`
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

// verifyGoalJobMinutesSource reports whether it compared the file at path with the minutes the
// record holds. A record that holds no minutes is judged without the file, so it compares nothing.
func verifyGoalJobMinutesSource(embedded json.RawMessage, path, recordPath string) (bool, error) {
	if len(embedded) == 0 {
		return false, nil
	}
	decode := func(raw json.RawMessage) (any, error) {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		return readStrictJSONValue(decoder, nil, "")
	}
	recorded, err := decode(embedded)
	if err != nil {
		return false, fmt.Errorf("job_minutes in --from-file=%q cannot be verified: %w", recordPath, err)
	}
	if recorded == nil {
		return false, nil
	}
	raw, reason := goalReadJobMinutes(path)
	if reason != "" {
		return false, errors.New(reason)
	}
	supplied, err := decode(raw)
	if err != nil {
		return false, fmt.Errorf("--job-minutes-file=%q cannot be verified: %w", path, err)
	}
	if !reflect.DeepEqual(supplied, recorded) {
		return false, fmt.Errorf("--job-minutes-file=%q differs from job_minutes in --from-file=%q", path, recordPath)
	}
	return true, nil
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
		return "UNKNOWN (the job-minutes file counts no workflow run)"
	}
	return fmt.Sprintf("%d over %d runs", *w.JobMinutes, *w.Runs)
}

func (r *goalRecord) end() time.Time { return r.From.Add(time.Duration(r.Days) * 24 * time.Hour) }

func collectGoal(ctx context.Context, c *apiClient, o options, r *goalRecord) error {
	r.Repo, r.Branch, r.BotLogin = o.repo, o.branch, o.botLogin
	r.Actions, r.MainRecordWorkflow = o.actions, o.mainRecordWorkflow
	r.MainCacheWorkflow, r.MainCacheJob = o.mainCacheWorkflow, o.mainCacheJob
	if err := actionsEvidence(r.Actions); err != nil {
		return err
	}
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return fmt.Errorf("--from is no RFC 3339 time: %w", err)
	}
	r.From, r.Days = from.UTC(), o.days
	r.JobMinutesFile = o.jobMinutesFile
	r.JobMinutes, r.JobMinutesError = goalReadJobMinutes(r.JobMinutesFile)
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
	var boundary struct {
		FirstGroupAt   time.Time     `json:"first_group_at"`
		Group          *groupRecord  `json:"group_at"`
		ActiveStagings []stagingRead `json:"active_stagings"`
	}
	if err := c.dispatchInternalRead(ctx, "merge-bot/state", url.Values{
		"repo": {o.repo}, "at": {r.From.Format(time.RFC3339Nano)},
	}, &boundary); err != nil {
		return err
	}
	r.FirstGroupAt = boundary.FirstGroupAt
	if boundary.Group != nil {
		r.Groups = append(r.Groups, *boundary.Group)
	}
	utcDay := func(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }
	first := utcDay(r.From)
	seenStaging := make(map[string]bool)
	for day := first.AddDate(0, 0, -1); !day.After(utcDay(end)); day = day.AddDate(0, 0, 1) {
		if !day.Before(first) {
			var groups struct {
				Groups []groupRecord `json:"groups"`
			}
			if err := c.dispatchGet(ctx, "groups", o.repo, day.Format(time.DateOnly), &groups); err != nil {
				return err
			}
			for _, group := range groups.Groups {
				if group.PassAt.After(r.From) {
					r.Groups = append(r.Groups, group)
				}
			}
		}
		var staging stagingDay
		if err := c.dispatchGet(ctx, "staging", o.repo, day.Format(time.DateOnly), &staging); err != nil {
			return err
		}
		r.Stagings = append(r.Stagings, staging.Stagings...)
		for _, row := range staging.Stagings {
			seenStaging[row.ID] = true
		}
		var journal goalJournalDay
		if err := c.dispatchGet(ctx, "journal", o.repo, day.Format(time.DateOnly), &journal); err != nil {
			return err
		}
		goalAddJournal(r, journal.Rows)
	}
	for _, staging := range boundary.ActiveStagings {
		if !seenStaging[staging.ID] {
			r.Stagings = append(r.Stagings, staging)
		}
	}
	candidates := newGoalReadiness(r.Groups, r.Stagings).candidates(r.From, end)
	if err := readPullRequests(candidates); err != nil {
		return err
	}
	r.FirstReadiness = make(map[int]goalFirstReadiness)
	for batch := range slices.Chunk(candidates, 100) {
		numbers := make([]string, len(batch))
		for i, number := range batch {
			numbers[i] = strconv.Itoa(number)
		}
		var answer struct {
			Items []struct {
				Number int `json:"number"`
				goalFirstReadiness
			} `json:"items"`
			Total int     `json:"total"`
			Next  *string `json:"next"`
		}
		if err := c.dispatchInternalRead(ctx, "merge-bot/first-readiness", url.Values{
			"repo": {o.repo}, "numbers": {strings.Join(numbers, ",")},
		}, &answer); err != nil {
			return err
		}
		if answer.Next != nil || answer.Total != len(answer.Items) {
			return fmt.Errorf("first readiness of %d pull requests is not one whole page: %d items, total %d, next %t", len(batch), len(answer.Items), answer.Total, answer.Next != nil)
		}
		for _, row := range answer.Items {
			r.FirstReadiness[row.Number] = row.goalFirstReadiness
		}
	}
	slices.SortFunc(r.PullRequests, func(a, b pullRequest) int { return cmp.Compare(a.Number, b.Number) })
	onMain := goalOnMain(r)
	for i := range r.PullRequests {
		pr := &r.PullRequests[i]
		if pr.Base == "" || pr.Base == r.Branch || goalMergeIsOnMain(pr.MergeCommitSHA, pr.Number, onMain) {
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

	r.Runs, err = c.goalRuns(ctx, o.repo, r.Actions.Workflow, r.From, end)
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
			land.Evidence, err = c.evidence(ctx, o.repo, push.Run, *r.Actions, r.Branch, r.MainCacheWorkflow, r.MainCacheJob, landing.staging)
			if err != nil {
				if ctx.Err() != nil || !knownFailedCI(land.Evidence, *r.Actions) {
					return err
				}
				land.Evidence.BazelReadError = err.Error()
			}
			if land.EvidenceTree, err = c.tree(ctx, o.repo, land.Evidence.Run.HeadSHA); err != nil {
				return err
			}
			if _, ci, err := goalRunVerdict(land.Evidence, *r.Actions); err != nil || ci != nil {
				return err
			}
			if len(push.BaseRuns) != 0 {
				land.BaseEvidence, err = c.readRecordedBase(ctx, o.repo, landing.staging.BaseSHA, r.Actions.Workflow, push.BaseRuns,
					func(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
						return c.goalBaseFailures(ctx, repo, run)
					})
				if err != nil {
					return err
				}
				legs, err := goalReplayedBase(land.Evidence, push.BaseRuns, land.BaseEvidence, *r.Actions)
				if err != nil {
					return err
				}
				if !goalNeedsMainRecord(legs) {
					return nil
				}
			}
			if r.MainRecordWorkflow == "" {
				return errors.New("reading main records requires --main-record-workflow")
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

func goalRunVerdict(e runEvidence, actions stagingConfig) (string, *job, error) {
	if e.Run.Path != workflowPath(actions.Workflow) {
		return "", nil, fmt.Errorf("run %d has workflow path %q, need %s", e.Run.ID, e.Run.Path, workflowPath(actions.Workflow))
	}
	if len(e.Jobs) == 0 {
		return "", nil, fmt.Errorf("run %d enumerated no jobs", e.Run.ID)
	}
	name, single := runVerdictJob(e.Jobs, actions)
	if name == "" {
		return "", nil, fmt.Errorf("run %d does not have %q as its sole job or with every configured job skipped (it is missing or not the only job), or a %q verdict job", e.Run.ID, actions.SingleJob, actions.VerdictJob)
	}
	seen := make(map[string]bool, len(e.Jobs))
	for _, j := range e.Jobs {
		if j.Name == "" || seen[j.Name] {
			return "", nil, fmt.Errorf("run %d has a missing or duplicate job name %q", e.Run.ID, j.Name)
		}
		seen[j.Name] = true
		if j.Name == name && (j.ID <= 0 || j.Status != "completed" || cievidence.Conclusion(j.Conclusion).Class() == cievidence.ClassNoResult || j.Conclusion == "") {
			return "", nil, fmt.Errorf("run %d verdict job %s is not completed with a readable ID and conclusion", e.Run.ID, name)
		}
	}
	if !single && len(e.Jobs) == 1 {
		return "", nil, fmt.Errorf("run %d has aggregate %q but no work jobs", e.Run.ID, name)
	}
	if !single {
		if index := slices.IndexFunc(e.Jobs, func(j job) bool { return actions.SingleLayoutJob(j.Name) }); index >= 0 {
			return "", nil, fmt.Errorf("run %d lists job %s with the verdict job %s", e.Run.ID, e.Jobs[index].Name, name)
		}
		return name, nil, nil
	}
	ci := &e.Jobs[stagingCIIndex(e.Jobs, actions)]
	if len(e.Jobs) > 1 && (e.Run.Event != stagingEvent || !stagingRef.MatchString(e.Run.HeadBranch) || ci.HeadSHA == "") {
		return "", nil, fmt.Errorf("job %s with skipped jobs requires a staging push of %s with a known head", ci.Name, e.Run.Path)
	}
	if ci.HeadSHA != "" && ci.HeadSHA != e.Run.HeadSHA {
		return "", nil, fmt.Errorf("job %s tests %s, not the run head %s", ci.Name, ci.HeadSHA, e.Run.HeadSHA)
	}
	return name, ci, nil
}

func knownFailedCI(e runEvidence, actions stagingConfig) bool {
	if e.Run.Status != "completed" || !cievidence.Conclusion(e.Run.Conclusion).IsExactFailure() {
		return false
	}
	_, ci, err := goalRunVerdict(e, actions)
	return err == nil && ci != nil && ci.ID > 0 && ci.Status == "completed" && cievidence.Conclusion(ci.Conclusion).IsExactFailure()
}

func failedMainCacheArtifacts(jobs []job, name string) []string {
	var artifacts []string
	for _, j := range jobs {
		if j.ID <= 0 || j.Status != "completed" || !cievidence.Conclusion(j.Conclusion).IsExactFailure() {
			continue
		}
		if len(jobs) == 1 && j.Name == name {
			return []string{runner.BazelBEPArtifact}
		}
		partName, matches := strings.CutPrefix(j.Name, name+" (")
		part, closed := strings.CutSuffix(partName, ")")
		if matches && closed && part != "" {
			artifacts = append(artifacts, runner.BazelBEPArtifact+"-"+part)
		}
	}
	return artifacts
}

func (c *apiClient) mainBazelContext(ctx context.Context, repo, branch, workflow, name string, staged workflowRun, targets []mergebot.FailedTarget) (*mainBazelContext, error) {
	if !isWorkflowFilename(workflow) || strings.TrimSpace(name) == "" {
		return nil, errors.New("supply --main-cache-workflow and --main-cache-job for historical main CI context")
	}
	var listing struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs?branch=%s&event=push&per_page=10&created=%s", repo, url.PathEscape(workflow), url.QueryEscape(branch),
		url.QueryEscape("<="+staged.CreatedAt.UTC().Format(time.RFC3339)))
	if err := c.get(ctx, path, &listing); err != nil {
		return nil, err
	}
	slices.SortFunc(listing.Runs, func(a, b workflowRun) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.ID, a.ID))
	})
	for _, run := range listing.Runs {
		if run.ID <= 0 || run.HeadSHA == "" || run.Path != workflowPath(workflow) || run.HeadRepository.FullName != repo ||
			run.Event != "push" || run.HeadBranch != branch || run.Attempt != 1 || run.Status != "completed" ||
			run.UpdatedAt.IsZero() || run.UpdatedAt.After(staged.CreatedAt) || !cievidence.Conclusion(run.Conclusion).IsExactFailure() {
			continue
		}
		jobs, err := c.jobs(ctx, repo, run.ID)
		if err != nil {
			return nil, err
		}
		artifacts := failedMainCacheArtifacts(jobs, name)
		if len(artifacts) == 0 {
			continue
		}
		match := &mainBazelContext{Run: run.ID, Workflow: workflow, Job: name}
		var unread []error
		for _, artifact := range artifacts {
			file, err := c.goalBazelEvidence(ctx, repo, run, artifact, stagingRead{}, "", true)
			if err != nil {
				unread = append(unread, err)
				continue
			}
			if file.Infrastructure != "" {
				unread = append(unread, fmt.Errorf("%s: %s", artifact, file.Infrastructure))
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

func goalCIFailure(run workflowRun, j *job, buildStep string) (bool, error) {
	if j.ID <= 0 || j.Status != "completed" || j.Conclusion == "" {
		return false, fmt.Errorf("job %s is not completed with a readable ID and conclusion", j.Name)
	}
	if run.Conclusion != j.Conclusion {
		return false, fmt.Errorf("job %s concluded %s but its run concluded %q", j.Name, j.Conclusion, run.Conclusion)
	}
	switch {
	case cievidence.Conclusion(j.Conclusion).IsExactFailure():
		if buildStep == "" {
			return false, errors.New("the failed job needs a work step name from --actions-config")
		}
		buildFailed := false
		for _, step := range j.Steps {
			if step.Name != buildStep {
				continue
			}
			if buildFailed || step.Status != "completed" || step.Conclusion == nil || !cievidence.Conclusion(*step.Conclusion).IsExactFailure() {
				return false, fmt.Errorf("job %s does not have one failed %q step", j.Name, buildStep)
			}
			buildFailed = true
		}
		if !buildFailed {
			return false, fmt.Errorf("job %s has no %q step", j.Name, buildStep)
		}
		return true, nil
	case cievidence.Conclusion(j.Conclusion).Class() == cievidence.ClassPass:
		return false, nil
	default:
		return false, fmt.Errorf("job %s concluded %s without a test verdict", j.Name, j.Conclusion)
	}
}

func (c *apiClient) goalBazelEvidence(ctx context.Context, repo string, run workflowRun, name string, staging stagingRead, job string, mainCache bool) (*mergebot.FailedTargetsFile, error) {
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
	if mainCache {
		// A matrix part's bazel-bep-<part> artifact holds that part's own report. The one
		// bazel-bep artifact of a single main-cache job holds the whole job's report.
		job = "main-cache"
		if name != runner.BazelBEPArtifact {
			part, ok := strings.CutPrefix(name, runner.BazelBEPArtifact+"-")
			if !ok || part == "" {
				return nil, fmt.Errorf("artifact %s names no main-cache part", name)
			}
			job = "main-cache-" + part
		}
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

func (c *apiClient) evidence(ctx context.Context, repo string, run int64, actions stagingConfig, branch, mainCacheWorkflow, mainCacheJob string, staging stagingRead) (runEvidence, error) {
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
	if e.Run.ID != run || e.Run.Path != workflowPath(actions.Workflow) || e.Run.Status != "completed" || e.Run.Attempt != 1 {
		return e, fmt.Errorf("evidence run %d has no completed attempt 1 of %s", run, workflowPath(actions.Workflow))
	}
	var err error
	e.Jobs, err = c.jobs(ctx, repo, run)
	if err != nil {
		return e, err
	}
	verdict, ci, err := goalRunVerdict(e, actions)
	if err != nil {
		return e, err
	}
	e.FailedTargets = map[string]*mergebot.FailedTargetsFile{}
	if ci != nil {
		failed, err := goalCIFailure(e.Run, ci, actions.BuildStep)
		if err != nil {
			return e, fmt.Errorf("evidence run %d: %w", run, err)
		}
		if failed {
			staged := staging.ID != "" || staging.SHA != "" || staging.BaseSHA != ""
			if staged && (staging.SHA == "" || e.Run.Event != mergebot.StagingRunEvent || e.Run.HeadSHA != staging.SHA) {
				return e, fmt.Errorf("evidence run %d job %s disagrees with staging head %q", run, ci.Name, staging.SHA)
			}
			file, err := c.goalBazelEvidence(ctx, repo, e.Run, runner.BazelBEPArtifact, staging, actions.SingleJob, false)
			if err != nil {
				return e, fmt.Errorf("evidence run %d job %s: %w", run, ci.Name, err)
			}
			e.FailedTargets[strconv.FormatInt(ci.ID, 10)] = file
			e.BazelReadError = file.Infrastructure
			if e.Run.Event == "push" && stagingRef.MatchString(e.Run.HeadBranch) && !e.Run.CreatedAt.IsZero() {
				e.MainCI, err = c.mainBazelContext(ctx, repo, branch, mainCacheWorkflow, mainCacheJob, e.Run, file.Targets)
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
		if class == cievidence.ClassPass || class == cievidence.ClassNoResult || j.Name == verdict {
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
		case onHistory && number != pr.Number && (pr.Base == r.Branch || pr.Base == ""):
			out.unread("#%d merged at %s in the window into %s by its GitHub facts, and GitHub's commits/pulls answer gives its merge commit %.12s to #%d", pr.Number, merged, r.Branch, pr.MergeCommitSHA, number)
		case onHistory && number != pr.Number:
			fastForwards = append(fastForwards, fmt.Sprintf("#%d into %s (commit %.12s, #%d's merge)", pr.Number, pr.Base, pr.MergeCommitSHA, number))
		case onHistory:
		case pr.Base == r.Branch:
			out.unread("#%d merged at %s in the window into %s by its GitHub facts, and its merge commit %s is not on %s's first-parent history at %s", pr.Number, merged, r.Branch, pr.MergeCommitSHA, r.Branch, r.MainHistory.Ref)
		case pr.Base == "":
			out.unread("#%d merged at %s in the window, its base was not read, and its merge commit %s is not on %s's first-parent history at %s", pr.Number, merged, pr.MergeCommitSHA, r.Branch, r.MainHistory.Ref)
		default:
			elsewhere = append(elsewhere, fmt.Sprintf("#%d into %s", pr.Number, pr.Base))
		}
	}
	if len(elsewhere) > 0 {
		out.summary = append(out.summary, "merged in the window with no merge commit on "+r.Branch+"'s first-parent history, outside the count: "+strings.Join(elsewhere, ", "))
	}
	if len(fastForwards) > 0 {
		out.summary = append(out.summary, "merged in the window with a merge commit that "+r.Branch+"'s first-parent history gives to another pull request, outside the count: "+strings.Join(fastForwards, ", "))
	}
	return mergeTimesKnown
}

func (r *goalRecord) matchWindowFlags(o options, fs *flag.FlagSet) error {
	if suppliedFlag(fs, "from") {
		if err := matchReplayTime("--from", o.from, r.From); err != nil {
			return err
		}
	}
	var mainRef string
	if r.MainHistory != nil {
		mainRef = r.MainHistory.Ref
	}
	for _, selector := range []struct{ flag, supplied, recorded string }{
		{"days", strconv.Itoa(o.days), strconv.Itoa(r.Days)},
		{"main-ref", o.mainRef, mainRef},
	} {
		if suppliedFlag(fs, selector.flag) && selector.supplied != selector.recorded {
			return fmt.Errorf("--%s=%q differs from recorded %q", selector.flag, selector.supplied, selector.recorded)
		}
	}
	saveMinutesFile := true
	if suppliedFlag(fs, "job-minutes-file") && r.JobMinutesFile == "" {
		verified, err := verifyGoalJobMinutesSource(r.JobMinutes, o.jobMinutesFile, o.fromFile)
		if err != nil {
			return err
		}
		saveMinutesFile = verified
	}
	for _, selector := range []struct {
		flag, supplied string
		recorded       *string
	}{
		{"job-minutes-file", o.jobMinutesFile, &r.JobMinutesFile},
		{"main-cache-workflow", o.mainCacheWorkflow, &r.MainCacheWorkflow},
		{"main-cache-job", o.mainCacheJob, &r.MainCacheJob},
		{"main-record-workflow", o.mainRecordWorkflow, &r.MainRecordWorkflow},
		{"branch", o.branch, &r.Branch},
		{"bot-login", o.botLogin, &r.BotLogin},
	} {
		if !suppliedFlag(fs, selector.flag) || selector.flag == "job-minutes-file" && !saveMinutesFile {
			continue
		}
		if *selector.recorded != "" && selector.supplied != *selector.recorded {
			return fmt.Errorf("--%s=%q differs from recorded %q", selector.flag, selector.supplied, *selector.recorded)
		}
		*selector.recorded = selector.supplied
	}
	return nil
}

func matchReplayTime(flag, supplied string, recorded time.Time) error {
	at, err := time.Parse(time.RFC3339, supplied)
	if err != nil || !at.Equal(recorded) {
		return fmt.Errorf("%s=%q differs from recorded %q", flag, supplied, recorded.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

func prepareGoal(replay *goalRecord, o options) error {
	if err := replayRepo(replay.Repo, o); err != nil {
		return err
	}
	var err error
	replay.Actions, err = actionsForReplay(replay.Actions, o.actions)
	if err != nil {
		return fmt.Errorf("%w: supplied %+v, recorded %+v", err, *o.actions, *replay.Actions)
	}
	if err := actionsEvidence(replay.Actions); err != nil {
		return err
	}
	replay.BuildStep, err = replaySelector(replay.BuildStep, replay.Actions.BuildStep, "buildStep in --actions-config")
	if err != nil {
		return err
	}
	if err := validBranch(replay.Branch); err != nil {
		return fmt.Errorf("the record names no branch, so its replay needs --branch: %w", err)
	}
	if err := validBotLogin(replay.BotLogin); err != nil {
		return fmt.Errorf("the record names no merge bot, so its replay needs --bot-login: %w", err)
	}
	return nil
}

func checkGoal(record *goalRecord, o options) result {
	replay := *record
	var out result
	if err := prepareGoal(&replay, o); err != nil {
		out.unread("%v", err)
		return out
	}
	r := &replay
	if failBotNames(&out, r.Actions) {
		return out
	}
	if r.MainRecordWorkflow != "" && r.MainRecordWorkflow != mergebotgithub.MainRecordWorkflow {
		out.fail("the recorded main_record_workflow %q is not the merge bot's %q", r.MainRecordWorkflow, mergebotgithub.MainRecordWorkflow)
		return out
	}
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
		workflow := workflowPath(r.Actions.Workflow)
		complete := out.judged(func() {
			for _, run := range r.Runs {
				if run.Path != workflow {
					out.unread("group run %d has workflow path %q, need %s", run.ID, run.Path, workflow)
					continue
				}
				if run.Status != "completed" || run.Conclusion == "" {
					out.unread("group run %d is incomplete", run.ID)
				}
				if cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassCancelled {
					cancelled++
				}
			}
		})
		if complete {
			out.summary = append(out.summary, fmt.Sprintf("group runs cancelled: %d of %d", cancelled, len(r.Runs)))
			if cancelled*5 >= len(r.Runs) {
				out.fail("%d of %d group runs cancelled (at least 20%%)", cancelled, len(r.Runs))
			}
		}
	}
	goalCheckLandings(r, &out)
	return out
}
