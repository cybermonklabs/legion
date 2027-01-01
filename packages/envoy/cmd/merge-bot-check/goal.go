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
	command := newSubcommand("goal", "Reports R10's numbers over the days from the cutover, with no limit on any of them: the wait of the top-ranked 10% of ready pull requests from the first ready head to the merge, as median and largest; the merges of each day; the ready pull requests not merged at the start and at each day's end; and the cancelled group runs, as a count and a share. Only two outcomes decide: after each group's last merge, a full run tested the new branch; and each new failed test on the branch is on main's record with an owner of its fix. A full run is the build service's run of the branch at the commit of the group's last merge, launched at or after that merge, with a result: Dispatch's staging record holds it for a group the build service tested. A group GitHub tested fails the first outcome, since GitHub's runs of the branch test only the targets a change affects; a run of the branch that failed leaves the second outcome UNKNOWN, since goal reads neither its failed tests nor the branch's failure document. A window with no ready pull request is UNKNOWN.\nEvidence: the branch's first-parent history, GitHub's pull requests, and Dispatch's recorded groups, stagings with their build-service runs and runs of the branch, and merge journal; for a group GitHub tested, also GitHub's group runs and the staging run's evidence, read with --actions-config and --main-record-workflow, which goal needs only for such a group: without them, its outcomes and GitHub's group runs are UNKNOWN. For a failed work job that ran alone or with every configured skipped job, read bazel-bep and report any named tests. For a split run, read each failed leg's artifact and compare to the main record at the last merge. Without --branch, the branch is GitHub's default branch of the repository; without --bot-login, the merge bot's logins are those that merged the pull requests its receipts hold.",
		collectGoal, checkGoal)
	command.flags = func(fs *flag.FlagSet, o *options) {
		actionsConfigFlag(fs, o)
		fs.StringVar(&o.mainRecordWorkflow, "main-record-workflow", "", "repository-relative workflow path that publishes main-record artifacts: the merge bot's "+mergebotgithub.MainRecordWorkflow)
		fs.StringVar(&o.mainCacheWorkflow, "main-cache-workflow", "", "workflow filename for historical main-branch Bazel evidence")
		fs.StringVar(&o.mainCacheJob, "main-cache-job", "", "job display name or matrix job name before the part suffix for historical main-branch Bazel evidence")
		fs.StringVar(&o.from, "from", "", "the time the window starts, RFC 3339 (2026-01-02T15:04:05Z); for a first reading, the time the bot took over merging")
		fs.IntVar(&o.days, "days", 7, "number of days")
		fs.StringVar(&o.githubTokenCommand, "github-token-command", "", "a shell command that prints a GitHub token, run in place of GH_TOKEN for the first token, again 50 minutes after each token it gave, after a wait for a rate-limit reset and on a 401; what it prints is never shown or recorded")
		fs.StringVar(&o.branch, "branch", "", "GitHub branch the merge bot merges into; defaults to GitHub's default branch of the repository")
		fs.StringVar(&o.botLogin, "bot-login", "", "GitHub login the merge bot merges with; defaults to the logins that merged the pull requests the merge bot's receipts hold")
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
			replayArgument{"main-cache-workflow", isWorkflowFilename(o.mainCacheWorkflow), "be a .yml or .yaml filename under .github/workflows"},
			replayArgument{"main-cache-job", strings.TrimSpace(o.mainCacheJob) != "", "name the main-branch evidence job"},
		)
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		if _, err := time.Parse(time.RFC3339, o.from); err != nil {
			return errors.New("--from must be the time the window starts, RFC 3339 (2026-01-02T15:04:05Z)")
		}
		if suppliedFlag(fs, "branch") {
			if err := validBranch(o.branch); err != nil {
				return err
			}
		}
		if suppliedFlag(fs, "bot-login") {
			if err := validBotLogin(o.botLogin); err != nil {
				return err
			}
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

func (r *goalRecord) end() time.Time { return r.From.Add(time.Duration(r.Days) * 24 * time.Hour) }

func collectGoal(ctx context.Context, c *apiClient, o options, r *goalRecord) error {
	r.Repo, r.Branch, r.BotLogin = o.repo, o.branch, o.botLogin
	r.Actions, r.MainRecordWorkflow = o.actions, o.mainRecordWorkflow
	r.MainCacheWorkflow, r.MainCacheJob = o.mainCacheWorkflow, o.mainCacheJob
	// A group the build service tested needs no Actions settings: Dispatch records its runs. Only
	// a group GitHub tested needs them, and its replay reports their absence.
	if r.Actions != nil {
		if err := actionsEvidence(r.Actions); err != nil {
			return err
		}
	}
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return fmt.Errorf("--from is no RFC 3339 time: %w", err)
	}
	r.From, r.Days = from.UTC(), o.days
	end := r.end()
	c.budget = &goalBudget{remaining: -1, clock: c.clock}
	if o.githubTokenCommand != "" {
		c.tokenCommand = o.githubTokenCommand
		if err := c.renewToken(ctx); err != nil {
			return err
		}
	}
	if r.Branch == "" {
		var repository struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := c.get(ctx, "/repos/"+o.repo, &repository); err != nil {
			return fmt.Errorf("no --branch was given, and GitHub's default branch of %s cannot be read: %w", o.repo, err)
		}
		if err := validBranch(repository.DefaultBranch); err != nil {
			return fmt.Errorf("no --branch was given, and GitHub's default branch of %s, %q, is no branch: %w", o.repo, repository.DefaultBranch, err)
		}
		r.Branch = repository.DefaultBranch
		if o.mainRef == "origin/" {
			o.mainRef += r.Branch
		}
	}
	r.MainHistory = goalMainHistory(ctx, os.Getenv("BUILD_WORKSPACE_DIRECTORY"), o.mainRef, end)
	floor := r.From.Add(-goalWalkFloor)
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
	r.Merged = append([]int{}, merged...)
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
		if pr.Base == "" || pr.Base == r.Branch || goalMergeIsOnMain(pr.MergeCommitSHA, pr.Number, onMain) {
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
	if r.Actions != nil {
		r.Runs, err = c.goalRuns(ctx, o.repo, r.Actions.Workflow, r.From, end)
		if err != nil {
			return err
		}
	}
	var publications []recordPublication
	var pubErr error
	publicationsRead := false
	recordBytes := map[int64][]byte{}
	landings, _, _ := goalLandings(r)
	for _, landing := range landings {
		if landing.staging.Tester == "build" {
			// Dispatch's staging record holds the build service's runs of main; GitHub holds none.
			continue
		}
		land := landedRecord{Staging: landing.staging.ID, Commit: landing.last.MergeCommitSHA, MergedAt: *landing.last.MergedAt}
		readLandingEvidence := func() error {
			if r.Actions == nil {
				return actionsEvidence(nil)
			}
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
			if _, ci, err := goalRunVerdict(land.Evidence, *r.Actions); err != nil || ci != nil && !knownFailedCI(land.Evidence, *r.Actions) {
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
			load := func(ctx context.Context, p mergebotgithub.RecordPublication) ([]byte, error) {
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
			}
			if _, err = selectRecordedMain(ctx, o.repo, land.MergedAt, land.Publications, load); err != nil {
				return fmt.Errorf("landed commit %s record: %w", land.Commit, err)
			}
			// A new failed test may reach main's record after the merge, so keep each record
			// published by the window's end; a record that cannot be read here reads UNKNOWN
			// in the replay only if no other record holds the failure.
			for _, at := range goalLaterRecordTimes(land, end) {
				if _, err := selectRecordedMain(ctx, o.repo, at, land.Publications, load); err != nil && ctx.Err() != nil {
					return ctx.Err()
				}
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

func goalReadsBase(pr pullRequest, branch string) bool {
	return pr.MergedAt == nil && pr.Base != "" && pr.Base != branch && pr.StackRead && pr.Stack == nil
}

func (c *apiClient) readGoalBases(ctx context.Context, repo string, r *goalRecord) error {
	from, end := r.From, r.end()
	branches := map[string]bool{}
	for _, pr := range r.PullRequests {
		if goalReadsBase(pr, r.Branch) {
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
		job = "main-cache"
	}
	// A record's run_id is <repository>/<run>/<attempt>/<job><suffix>, where the suffix is all that
	// follows bazel-bep in its artifact's name, empty for bazel-bep itself: the record in
	// bazel-bep-layout of a push to main ends in /main-cache-layout.
	if suffix, ok := strings.CutPrefix(found.Name, runner.BazelBEPArtifact); ok {
		job += suffix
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
	for _, selector := range []struct {
		flag, supplied string
		recorded       *string
	}{
		{"main-cache-workflow", o.mainCacheWorkflow, &r.MainCacheWorkflow},
		{"main-cache-job", o.mainCacheJob, &r.MainCacheJob},
		{"main-record-workflow", o.mainRecordWorkflow, &r.MainRecordWorkflow},
		{"branch", o.branch, &r.Branch},
		{"bot-login", o.botLogin, &r.BotLogin},
	} {
		if !suppliedFlag(fs, selector.flag) {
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
	// With no Actions settings, only the groups GitHub tested are UNKNOWN; a group the build
	// service tested is judged from Dispatch's record.
	if replay.Actions != nil {
		if err := actionsEvidence(replay.Actions); err != nil {
			return err
		}
		replay.BuildStep, err = replaySelector(replay.BuildStep, replay.Actions.BuildStep, "buildStep in --actions-config")
		if err != nil {
			return err
		}
	}
	if err := validBranch(replay.Branch); err != nil {
		return fmt.Errorf("the record names no branch, so its replay needs --branch: %w", err)
	}
	if replay.BotLogin != "" {
		if err := validBotLogin(replay.BotLogin); err != nil {
			return fmt.Errorf("the record names no valid merge bot: %w", err)
		}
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
	mergeTimesKnown := goalCheckMerged(r, onMain, &out)
	goalCheckHistory(r, &out)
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
		out.summary = append(out.summary, "the waits of the top-ranked 10% and the ready pull requests not merged: UNKNOWN (the population is UNKNOWN)")
	default:
		goalReportPopulation(r, readiness, population, &out)
	}
	goalCountGroupRuns(r, &out)
	goalCheckLandings(r, &out)
	return out
}

// goalCountGroupRuns reports the cancelled group runs of the window, as a count and a share: the
// GitHub Actions runs of the staging workflow, read with the Actions settings, and the build
// service's run of each push launched in the window for a group the build service tested. A
// build-service run that ended with no result is not a cancelled run: the build service gives no
// result for a lost Job, a rejected plan or part, a setup failure or missing test output. Those
// runs are counted on their own line, of the build-service runs.
func goalCountGroupRuns(r *goalRecord, out *result) {
	from, end := r.From, r.end()
	total, cancelled, builds, noResult := 0, 0, 0, 0
	complete := out.judged(func() {
		if r.Actions == nil {
			github := slices.ContainsFunc(r.Stagings, func(s stagingRead) bool {
				return s.Tester != "build" && (within(s.StartedAt, from, end) || slices.ContainsFunc(s.Pushes, func(p stagingPushRead) bool { return within(p.IntendedAt, from, end) }))
			})
			if len(r.Runs) > 0 || github {
				out.unread("GitHub's group runs were not read: %v", actionsEvidence(nil))
			}
		} else {
			workflow := workflowPath(r.Actions.Workflow)
			for _, run := range r.Runs {
				total++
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
		}
		for _, s := range r.Stagings {
			if s.Tester != "build" {
				continue
			}
			for _, push := range s.Pushes {
				switch {
				case push.IntendedAt.IsZero():
					if s.StartedAt.Before(end) {
						out.unread("push %d of staging %s, which the build service tested, has no launch time, so whether its run is in the window is unknown", push.N, s.ID)
					}
					continue
				case !within(push.IntendedAt, from, end):
					continue
				}
				total++
				builds++
				switch {
				case push.Build == nil:
					out.unread("push %d of staging %s, which the build service tested, holds no build-service run", push.N, s.ID)
				case push.Build.Result == nil:
					out.unread("the build-service run of push %d of staging %s is incomplete", push.N, s.ID)
				case push.Build.Result.Outcome == "none":
					noResult++
				}
			}
		}
	})
	switch {
	case !complete:
	case total == 0:
		out.unread("window enumerated no group runs")
	default:
		out.summary = append(out.summary, fmt.Sprintf("group runs cancelled: %d of %d (%.1f%%)", cancelled, total, 100*float64(cancelled)/float64(total)))
		if builds > 0 {
			out.summary = append(out.summary, fmt.Sprintf("build-service group runs that ended with no result: %d of %d (%.1f%%)", noResult, builds, 100*float64(noResult)/float64(builds)))
		}
	}
}
