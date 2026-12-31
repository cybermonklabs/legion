package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const buildShadowDescription = `Checks the bot's stage-mode groups on the build service from --since to --until, and the merge-bot session's record on them.
A stage-mode group is a staging that the build service tested (tester "build"), that started at or after --since and before --until, and whose group the bot admitted in stage mode, as Dispatch's groups give the group's mode; it counts even when its work started while the bot drained. A staging of a group in land mode is left out. A staging whose group's mode is unread, is drain (whose work a stage-mode group may owe) or is no mode of the bot's makes the result UNKNOWN. A stage-mode group's outcome is the result Dispatch accepted for its last push that has one recorded before --until: passed or failed. A result recorded at or after --until does not count, and one with no time makes the result UNKNOWN.
PASS needs all of these. The session's record names at least one group that passed, judges the cause of each failed group as the journal gives it, and links a stack that the bot merged in a test repository with one merge call of its own in that repository's merge journal; the link names a pull request on the GitHub host that build-shadow reads (github.com for --github-api https://api.github.com, else that API's own host). The journal holds each group the session's record names, with that outcome. The bot made no merge call and no merge-bot post for a stage-mode group: no merge journal entry names one, and each merge-bot check run at a member's head that started from the group's start to --until is a sweep of that member or the post of another group's merge journal entry, as its external ID names. An audit row shows that Dispatch's identity (--principal) created each Job of each push. The parts of each accepted run tested the staging commit on its base with the base's files, built or tested each target of an independent list of //... (a target that Bazel tried and failed counts as tried) with no size filter, and named one shared remote cache. Each test target has a report for each member at its tested head, and the reports agree with the Bazel events and test.xml files; in a run that passed, each of those reports holds a result. No GitHub Actions run ran on a push's test branch, and no Actions run created in the window ran on any branch under the test-branch prefix, whether or not the journal holds that branch.
Evidence: Dispatch's stagings (the bot's journal of its groups) for each day of the window, its groups (with each group's mode) from the day before --since through the day of --until, and its merge journal from the day before --since through the day after --until; the cluster's audit log of the Job creates of each push; the group.exit, part.json, bep.json and test.xml objects of each accepted run under --objects; the base commit's files in the checkout; the bazel query of //... at each staging commit in --query-dir; Dispatch's target reports at each staging commit; GitHub's Actions runs on each push's branch, every Actions run created in the window, and merge-bot check runs at each member's head; and, in the test repository that the session's record links, the stack's pull requests on GitHub and Dispatch's merge journal of the day of their merge and the day before.
Session's record: ` + sessionRecordHelp + ` The JSON has these keys. Each key is optional, and another key makes the record unreadable:
  {
    "passed": ["<staging id>", ...],
    "failed": [{"staging": "<staging id>", "cause": "<verdict>", "members": [<number>, ...]}, ...],
    "merged_stack": "https://github.com/<owner>/<repo>/pull/<number>",
    "train_merges": {"YYYY-MM-DD": ["<RFC 3339 time>", ...], ...}
  }
"passed" names the groups that passed. "failed" judges the cause of each failed group: "cause" is the verdict the bot gave the group, as the journal holds it (such as leaves or splits), and "members" are the pull requests the cause names, those that left the group for their own failure. "merged_stack" links a pull request of the stack that the bot merged in a test repository, on the GitHub host that build-shadow reads. "train_merges" gives the times of the merge train's merges for each UTC day, from the train's own log: writer reads them, and build-shadow does not.
FAIL is a fault in any of the above. UNKNOWN is a record that cannot be read, no stage-mode group in the window, or evidence that a judgment needs and that was not read.`

func buildShadowCommand() subcommand {
	command := newSubcommand("build-shadow", buildShadowDescription, collectBuildShadow, checkBuildShadow)
	command.flags = func(fs *flag.FlagSet, o *options) {
		buildManagerFlags(fs, o)
		fs.StringVar(&o.since, "since", "", "the start of the first stage-mode group on the build service, RFC 3339")
		fs.StringVar(&o.until, "until", "", "the cutover's time, RFC 3339: the window ends before it")
		sessionRecordFlags(fs, o)
		fs.StringVar(&o.objects, "objects", "", "the gs:// prefix of the Job objects")
		fs.StringVar(&o.queryDir, "query-dir", "", "directory that holds, for each staging commit, <commit>.jsonl from bazel query --output=streamed_jsonproto //... at it and <commit>.json with that query's commit, exit and target count")
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "branch prefix of the build tester, without refs/heads/; without it, the prefix that the journal's build-service push refs share")
	}
	command.liveOnlyFlags = []string{"session", "record-issue", "record-artifact", "query-dir"}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		since, sinceErr := time.Parse(time.RFC3339, o.since)
		until, untilErr := time.Parse(time.RFC3339, o.until)
		switch {
		case sinceErr != nil:
			return errors.New("--since must be the start of the first stage-mode group on the build service, RFC 3339")
		case untilErr != nil:
			return errors.New("--until must be the cutover's time, RFC 3339")
		case !since.Before(until):
			return errors.New("--until must be after --since")
		case !validBuildObjects(o.objects):
			return errors.New("--objects must be the gs:// prefix of the Jobs' objects")
		case strings.TrimSpace(o.queryDir) == "":
			return errors.New("build-shadow requires --query-dir, the bazel query of //... at each staging commit")
		case o.refPrefix != "" && !validStagingPrefix(o.refPrefix):
			return errors.New("--ref-prefix must name the build tester branch prefix, without refs/heads/, and end in /")
		}
		if err := validSessionRecordArgs(o); err != nil {
			return err
		}
		return requireBuildManager("build-shadow", o)
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		if err := validateReplayArguments(fs,
			replayArgument{"since", validReplayTime(o.since, time.RFC3339), "be an RFC 3339 time"},
			replayArgument{"until", validReplayTime(o.until, time.RFC3339), "be an RFC 3339 time"},
			replayArgument{"objects", validBuildObjects(o.objects), "be the gs:// prefix of the Jobs' objects"},
			replayArgument{"ref-prefix", validStagingPrefix(o.refPrefix), "name the build tester branch prefix, without refs/heads/, and end in /"},
		); err != nil {
			return err
		}
		return validateBuildManagerReplay(o, fs)
	}
	command.decodeReplay = decodeBuildReplay[buildShadowRecord]
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*buildShadowRecord)
		window := []struct {
			at    *time.Time
			value string
			flag  string
		}{{&r.Since, "", "since"}, {&r.Until, "", "until"}}
		for i := range window {
			if !window[i].at.IsZero() {
				window[i].value = window[i].at.UTC().Format(time.RFC3339Nano)
			}
		}
		if err := prepareBuildReplay(o, fs, map[string]*string{
			"repo": &r.Repo, "since": &window[0].value, "until": &window[1].value, "objects": &r.Objects, "ref-prefix": &r.RefPrefix,
			"cluster": &r.Cluster, "project": &r.Project, "namespace": &r.Namespace, "principal": &r.Principal,
		}); err != nil {
			return err
		}
		for _, w := range window {
			if !w.at.IsZero() || w.value == "" {
				continue
			}
			at, err := time.Parse(time.RFC3339, w.value)
			if err != nil {
				return fmt.Errorf("--%s %q must be an RFC 3339 time", w.flag, w.value)
			}
			*w.at = at.UTC()
		}
		return nil
	}
	return failingFirst(command)
}

// shadowSession is the merge-bot session's record: the groups it names as passed, its judged cause
// of each failed group and the link to the stack the bot merged in a test repository.
type shadowSession struct {
	closedObject
	Passed      []string            `json:"passed,omitempty"`
	Failed      []shadowFailedGroup `json:"failed,omitempty"`
	Groups      []shadowRecordGroup `json:"groups,omitempty"`
	Planted     *shadowPlanted      `json:"planted,omitempty"`
	MergedStack string              `json:"merged_stack,omitempty"`
	// TrainMerges are the times of the merge train's merges for each UTC day, YYYY-MM-DD, from the
	// train's own log, kept as the record gives them: writer judges them, and reads a day that is
	// not a list of times as unreadable.
	TrainMerges map[string]json.RawMessage `json:"train_merges,omitempty"`
}

type shadowFailedGroup struct {
	closedObject
	Staging string `json:"staging"`
	Cause   string `json:"cause,omitempty"`
	Members []int  `json:"members,omitempty"`
}

// shadowStaging is a staging as the build-service readers read it, with the members that left it
// and the bot's group it stages.
type shadowStaging struct {
	buildStaging
	GroupID string                `json:"group_id"`
	HalfOf  *string               `json:"half_of"`
	Left    []dispatchStagingLeft `json:"left"`
}

// shadowGroupMode is a group of the bot as Dispatch's groups give it: the time of the pass that
// formed it, and the mode the bot admitted it in (stage, drain or land).
type shadowGroupMode struct {
	ID     string    `json:"id"`
	PassAt time.Time `json:"pass_at"`
	Mode   string    `json:"mode"`
}

type shadowCheckRun struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	HeadSHA   string    `json:"head_sha"`
	StartedAt time.Time `json:"started_at"`
	// ExternalID names what the bot posted the run for: merge-bot-merge-<journal entry> or
	// merge-bot-sweep-<pull request>.
	ExternalID *string `json:"external_id,omitempty"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

// shadowGroupRead is the evidence of one push of a stage-mode group. A push with no accepted result
// holds its audit rows and Actions runs alone.
type shadowGroupRead struct {
	Staging   string              `json:"staging"`
	Push      int                 `json:"push"`
	Evidence  *buildEvidence      `json:"evidence"`
	BaseFiles map[string]string   `json:"base_files"`
	Query     []queryTarget       `json:"query"`
	QueryRun  *queryRun           `json:"query_run"`
	Batches   []targetReportBatch `json:"batches"`
	Actions   []workflowRun       `json:"actions_runs"`
}

type shadowStackRead struct {
	Repo    string                 `json:"repo"`
	Number  int                    `json:"number"`
	Journal []dispatchJournalEntry `json:"journal"`
	Pulls   []stackPull            `json:"pulls"`
}

type buildShadowRecord struct {
	Repo      string         `json:"repo"`
	Since     time.Time      `json:"since"`
	Until     time.Time      `json:"until"`
	Objects   string         `json:"objects,omitempty"`
	Principal string         `json:"principal"`
	RefPrefix string         `json:"ref_prefix"`
	Cluster   string         `json:"cluster"`
	Project   string         `json:"project"`
	Namespace string         `json:"namespace"`
	Session   *shadowSession `json:"session"`
	// SessionSource names the version of the Dispatch artifact, or the --session file, read as the
	// session's record.
	SessionSource *sessionRecordSource `json:"session_source,omitempty"`
	Stagings      []shadowStaging      `json:"stagings"`
	// GroupModes are the bot's groups that Dispatch lists from the day before --since through the
	// day of --until, by the day of the pass that formed each group.
	GroupModes []shadowGroupMode           `json:"group_modes"`
	Journal    []dispatchJournalEntry      `json:"journal"`
	Checks     map[string][]shadowCheckRun `json:"merge_bot_checks"`
	Groups     []shadowGroupRead           `json:"groups"`
	TestStack  *shadowStackRead            `json:"test_stack"`
	// WindowActionsRuns are the GitHub Actions runs created from --since to --until, on any branch
	// and for any event.
	WindowActionsRuns []shadowWindowRun `json:"window_actions_runs"`
	// GitHubHost is the host of the GitHub web pages for the API build-shadow read, github.com for
	// api.github.com; a record without it was read from github.com.
	GitHubHost string `json:"github_host,omitempty"`
	// RecordIssue and RecordArtifact are --record-issue and --record-artifact: the issue the
	// planted fault's comment and the reader's comment are on, and the artifact the reader names.
	RecordIssue    string `json:"record_issue,omitempty"`
	RecordArtifact string `json:"record_artifact,omitempty"`
	// Pulls are GitHub's pull requests of the members the session's record names, and Commits the
	// merge commit of each member that the record and GitHub give as merged.
	Pulls   []shadowPull   `json:"pulls"`
	Commits []shadowCommit `json:"commits"`
	// PlantedComment is the comment the planted fault names; ReaderComments are the comments of
	// --record-issue that name a version of --record-artifact.
	PlantedComment *shadowComment  `json:"planted_comment"`
	ReaderComments []shadowComment `json:"reader_comments"`
	// Releases are GitHub's releases of the repository, newest first.
	Releases []shadowRelease `json:"releases"`
}

// shadowWindowRun is a GitHub Actions run created in the window, as build-shadow keeps it. GitHub
// gives a run of no branch a null head_branch.
type shadowWindowRun struct {
	ID         int64   `json:"id"`
	Path       string  `json:"path"`
	HeadBranch *string `json:"head_branch"`
}

func utcDay(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }

func readShadowSession(path string) (shadowSession, error) {
	source := "the merge-bot session's record " + path
	b, err := os.ReadFile(path)
	if err != nil {
		return shadowSession{}, fmt.Errorf("%s is unreadable: %v", source, err)
	}
	session, g := decodeStrict[shadowSession](source, b, true)
	if len(g) != 0 {
		return shadowSession{}, buildReadError(g)
	}
	return session, nil
}

// groupModeDays are the days whose groups build-shadow reads: from the day before --since, since a
// group formed before midnight can stage after it, through the day of --until.
func groupModeDays(since, until time.Time) (from, through time.Time) {
	return utcDay(since).AddDate(0, 0, -1), utcDay(until)
}

// stageGroups returns the stagings the build service tested that started in the window and whose
// group the bot admitted in stage mode, as the bot's groups give each group's mode. Such a staging
// counts whatever mode the bot was in when it started, as a stage group's work can start while the
// bot drains; a staging whose group the bot admitted in land mode does not count, even at the same
// head. A drain-mode group may hold the work a stage-mode group owes, and the record does not say
// whose, so it is unread. stageGroups also counts the stagings left out by their group's mode, and
// names each staging whose group's mode the record does not give, gives as drain, or gives as no
// mode the bot has.
func stageGroups(r *buildShadowRecord) (groups []shadowStaging, left map[string]int, unread []string) {
	modes := map[string]shadowGroupMode{}
	for _, g := range r.GroupModes {
		modes[g.ID] = g
	}
	from, through := groupModeDays(r.Since, r.Until)
	left = map[string]int{}
	for _, s := range r.Stagings {
		if s.Tester != "build" || !within(s.StartedAt, r.Since, r.Until) {
			continue
		}
		g, read := modes[s.GroupID]
		switch {
		case s.GroupID == "":
			unread = append(unread, fmt.Sprintf("staging %s names no group, so whether it is a stage-mode group is unread", s.ID))
		case !read:
			unread = append(unread, fmt.Sprintf("staging %s's group %s is not among the groups Dispatch gave from %s through %s, so whether it is a stage-mode group is unread",
				s.ID, s.GroupID, from.Format(time.DateOnly), through.Format(time.DateOnly)))
		case g.Mode == "":
			unread = append(unread, fmt.Sprintf("group %s of staging %s records no mode, so whether it is a stage-mode group is unread", g.ID, s.ID))
		case g.Mode == mergebot.ModeStage:
			groups = append(groups, s)
		case g.Mode == mergebot.ModeLand:
			left[g.Mode]++
		case g.Mode == mergebot.ModeDrain:
			unread = append(unread, fmt.Sprintf("group %s of staging %s records mode %s, and the record does not give the group whose work it holds, so whether it is a stage-mode group is unread",
				g.ID, s.ID, g.Mode))
		default:
			unread = append(unread, fmt.Sprintf("group %s of staging %s records mode %q, which is not %s or %s, so whether it is a stage-mode group is unread",
				g.ID, s.ID, g.Mode, mergebot.ModeStage, mergebot.ModeLand))
		}
	}
	return groups, left, unread
}

func acceptedResult(p buildPush) bool {
	return p.Build != nil && p.Build.Result != nil && (p.Build.Result.Outcome == "passed" || p.Build.Result.Outcome == "failed")
}

// decisiveOutcome is the result Dispatch accepted for the group's last push that has one recorded
// before until, the cutover. Each accepted result has a time: shadowResultTimes reads that first.
func decisiveOutcome(s shadowStaging, until time.Time) string {
	n, outcome := 0, ""
	for _, p := range s.Pushes {
		if acceptedResult(p) && p.Build.Result.RecordedAt.Before(until) && p.N > n {
			n, outcome = p.N, p.Build.Result.Outcome
		}
	}
	return outcome
}

// shadowResultTimes names each accepted result of a stage-mode group recorded at or after until,
// which does not count, and each one with no time, whose place against the cutover is unread.
func shadowResultTimes(groups []shadowStaging, until time.Time) (late, unread []string) {
	cutover := until.UTC().Format(time.RFC3339Nano)
	for _, s := range groups {
		for _, p := range s.Pushes {
			if !acceptedResult(p) {
				continue
			}
			switch at := p.Build.Result.RecordedAt; {
			case at == nil || at.IsZero():
				unread = append(unread, fmt.Sprintf("push %d of stage-mode group %s has a %s result with no time, so whether Dispatch accepted it before %s is unread",
					p.N, s.ID, p.Build.Result.Outcome, cutover))
			case !at.Before(until):
				late = append(late, fmt.Sprintf("push %d of stage-mode group %s has a %s result recorded at %s, not before %s, so it is not counted",
					p.N, s.ID, p.Build.Result.Outcome, at.UTC().Format(time.RFC3339Nano), cutover))
			}
		}
	}
	return late, unread
}

func collectBuildShadow(ctx context.Context, c *apiClient, o options, r *buildShadowRecord) error {
	cmd := o.runner()
	since, _ := time.Parse(time.RFC3339, o.since)
	until, _ := time.Parse(time.RFC3339, o.until)
	r.Repo, r.Since, r.Until = o.repo, since.UTC(), until.UTC()
	r.Objects, r.Principal, r.RefPrefix = o.objects, o.principal, o.refPrefix
	r.Cluster, r.Project, r.Namespace = o.cluster, o.project, o.namespace
	session, source, err := c.readSessionRecord(ctx, o)
	if err != nil {
		return err
	}
	r.Session = &session
	// A --session file, a test override, is not named in the record.
	if source.Issue != "" {
		r.SessionSource = &source
	}
	if r.Stagings, err = c.shadowStagings(ctx, r.Repo, r.Since, r.Until); err != nil {
		return err
	}
	if r.GroupModes, err = c.shadowGroupModes(ctx, r.Repo, r.Since, r.Until); err != nil {
		return err
	}
	if r.Journal, err = c.shadowJournal(ctx, r.Repo, utcDay(r.Since).AddDate(0, 0, -1), utcDay(r.Until).AddDate(0, 0, 1)); err != nil {
		return err
	}
	r.Checks, r.Groups = map[string][]shadowCheckRun{}, []shadowGroupRead{}
	reports := map[string][]targetReportBatch{}
	// Only stage-mode groups get evidence. A staging whose group's mode is unread gets none, and the
	// check reads UNKNOWN for it.
	groups, _, _ := stageGroups(r)
	for _, s := range groups {
		for _, m := range s.Members {
			if _, read := r.Checks[m.Head]; read {
				continue
			}
			if r.Checks[m.Head], err = c.mergeBotRuns(ctx, r.Repo, m.Head); err != nil {
				return err
			}
		}
		for _, p := range s.Pushes {
			if p.Build == nil {
				continue
			}
			read, err := c.readShadowPush(ctx, cmd, o, s, p, reports)
			r.Groups = append(r.Groups, read)
			if err != nil {
				return err
			}
		}
	}
	if r.WindowActionsRuns, err = c.windowActionsRuns(ctx, r.Repo, r.Since, r.Until); err != nil {
		return err
	}
	r.GitHubHost = githubWebHost(c.github)
	r.TestStack, err = c.readShadowStack(ctx, session.MergedStack, r.GitHubHost)
	return err
}

// githubWebHost is the host of the GitHub web pages for the REST API at api: github.com for
// api.github.com, and the API's own host for GitHub Enterprise Server or a stand-in.
func githubWebHost(api string) string {
	u, err := url.Parse(api)
	switch {
	case err != nil:
		return ""
	case strings.EqualFold(u.Host, "api.github.com"):
		return "github.com"
	}
	return u.Host
}

// windowActionsRuns lists every GitHub Actions run created from since to until, whatever its
// branch or event. A slice of the window that reaches GitHub's 1000-result limit is read again
// as two halves. GitHub's created range is inclusive and to the second, so it runs from the second
// that holds since to the second that holds the last instant before until: a run in the second
// of a cutover that is not a whole second is listed, and the range holds no instant the window
// leaves out beyond those two seconds.
func (c *apiClient) windowActionsRuns(ctx context.Context, repo string, since, until time.Time) ([]shadowWindowRun, error) {
	first, last := since.Truncate(time.Second), until.Add(-time.Nanosecond).Truncate(time.Second)
	if !until.After(since) || last.Before(first) {
		return []shadowWindowRun{}, nil
	}
	created := first.UTC().Format(time.RFC3339) + ".." + last.UTC().Format(time.RFC3339)
	path := "/repos/" + repo + "/actions/runs?" + url.Values{"created": {created}}.Encode()
	pages, err := c.readListPages(ctx, listRead{source: "workflow runs created " + created, key: "workflow_runs", limit: githubResultLimit}, path)
	if err != nil {
		return nil, err
	}
	if pages.Total != nil && *pages.Total >= githubResultLimit {
		mid := since.Add(until.Sub(since) / 2).Truncate(time.Second)
		if !mid.After(since) {
			return nil, fmt.Errorf("GitHub %s: total_count is %d, at GitHub's %d-result limit within one second", pages.Source, *pages.Total, githubResultLimit)
		}
		first, err := c.windowActionsRuns(ctx, repo, since, mid)
		if err != nil {
			return nil, err
		}
		second, err := c.windowActionsRuns(ctx, repo, mid, until)
		return append(first, second...), err
	}
	runs, g := listRows[shadowWindowRun](pages, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	for _, run := range runs {
		if run.ID <= 0 || run.Path == "" {
			return nil, fmt.Errorf("GitHub %s: an Actions run has no ID or workflow path", pages.Source)
		}
	}
	return runs, nil
}

func (c *apiClient) shadowStagings(ctx context.Context, repo string, since, until time.Time) ([]shadowStaging, error) {
	stagings := []shadowStaging{}
	for d := utcDay(since); !d.After(utcDay(until)); d = d.AddDate(0, 0, 1) {
		date := d.Format(time.DateOnly)
		raw, err := c.dispatchDayRaw(ctx, "staging", repo, date)
		if err != nil {
			return nil, err
		}
		rows, g := readStagingRows("Dispatch staging for "+date, raw, func(s shadowStaging) string { return s.ID })
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		for i := range rows {
			rows[i].MainRuns = nil
		}
		stagings = append(stagings, rows...)
	}
	return stagings, nil
}

// shadowGroupModes reads the bot's groups that Dispatch lists for each day of groupModeDays. A
// group that two days list, or that a day lists twice, has no one mode, so it is unreadable.
func (c *apiClient) shadowGroupModes(ctx context.Context, repo string, since, until time.Time) ([]shadowGroupMode, error) {
	groups, listed := []shadowGroupMode{}, map[string]string{}
	from, through := groupModeDays(since, until)
	for d := from; !d.After(through); d = d.AddDate(0, 0, 1) {
		date := d.Format(time.DateOnly)
		raw, err := c.dispatchDayRaw(ctx, "groups", repo, date)
		if err != nil {
			return nil, err
		}
		source := "Dispatch groups for " + date
		view, g := decodeStrict[struct {
			Groups []shadowGroupMode `json:"groups"`
		}](source, raw, false)
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		for _, group := range view.Groups {
			switch first, twice := listed[group.ID]; {
			case twice && first == date:
				return nil, fmt.Errorf("%s lists group %s twice, so its mode is unread", source, group.ID)
			case twice:
				return nil, fmt.Errorf("%s lists group %s, which Dispatch groups for %s list too, so its mode is unread", source, group.ID, first)
			}
			listed[group.ID] = date
		}
		groups = append(groups, view.Groups...)
	}
	return groups, nil
}

func (c *apiClient) shadowJournal(ctx context.Context, repo string, from, through time.Time) ([]dispatchJournalEntry, error) {
	entries := []dispatchJournalEntry{}
	for d := from; !d.After(through); d = d.AddDate(0, 0, 1) {
		date := d.Format(time.DateOnly)
		raw, err := c.dispatchDayRaw(ctx, "journal", repo, date)
		if err != nil {
			return nil, err
		}
		rows, g := readDispatchJournal("Dispatch merge journal of "+repo+" for "+date, raw)
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		entries = append(entries, rows...)
	}
	return entries, nil
}

func (c *apiClient) mergeBotRuns(ctx context.Context, repo, head string) ([]shadowCheckRun, error) {
	query := url.Values{"check_name": {checknames.MergeBotCheck}, "filter": {"all"}}
	path := "/repos/" + repo + "/commits/" + url.PathEscape(head) + "/check-runs?" + query.Encode()
	read, err := c.readListPages(ctx, listRead{source: checknames.MergeBotCheck + " check runs at " + head, key: "check_runs", limit: githubResultLimit}, path)
	if err != nil {
		return nil, err
	}
	runs, g := listRows[shadowCheckRun](read, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	return runs, nil
}

func (c *apiClient) readShadowPush(ctx context.Context, cmd commandRunner, o options, s shadowStaging, p buildPush, reports map[string][]targetReportBatch) (shadowGroupRead, error) {
	read := shadowGroupRead{Staging: s.ID, Push: p.N, Evidence: &buildEvidence{}}
	var err error
	if read.Actions, err = c.refRuns(ctx, o.repo, strings.TrimPrefix(p.Ref, "refs/heads/")); err != nil {
		return read, err
	}
	if !acceptedResult(p) {
		var names []string
		for _, job := range p.Build.Jobs {
			if job.Name != "" {
				names = append(names, job.Name)
			}
		}
		if len(names) > 0 {
			read.Evidence.Audit, err = collectBuildAuditCreates(ctx, cmd, o, names, s.StartedAt)
		}
		return read, err
	}
	if err := readBuildEvidence(ctx, cmd, o, s.StartedAt, p.Build, evidenceReads{audit: true, exitAndBase: true, testXML: true}, read.Evidence); err != nil {
		return read, err
	}
	if read.BaseFiles, err = hashBaseFiles(ctx, cmd, s.BaseSHA, read.Evidence.Parts); err != nil {
		return read, err
	}
	if read.Query, read.QueryRun, err = readShadowQuery(o.queryDir, s.SHA); err != nil {
		return read, err
	}
	batches, done := reports[s.SHA]
	if !done {
		raw, err := c.dispatchTargetReportsRaw(ctx, o.repo, s.SHA)
		if err != nil {
			return read, err
		}
		var g gaps
		if batches, g = readTargetReports("Dispatch target reports at "+s.SHA, raw); len(g) != 0 {
			return read, buildReadError(g)
		}
		reports[s.SHA] = batches
	}
	read.Batches = batches
	return read, nil
}

// readShadowQuery reads the independent list of //... at a staging commit. A commit with no files in
// the directory has no list, and the run's coverage reads UNKNOWN.
func readShadowQuery(dir, commit string) ([]queryTarget, *queryRun, error) {
	if !buildCommit(commit) {
		return nil, nil, nil
	}
	list, record := filepath.Join(dir, commit+".jsonl"), filepath.Join(dir, commit+".json")
	for _, name := range []string{list, record} {
		if _, err := os.Stat(name); errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
	}
	query, err := readQueryFile(list)
	if err != nil {
		return nil, nil, err
	}
	run, err := readBuildQueryRun(record)
	return query, run, err
}

// parseStackLink reads a link to a pull request, https://<host>/<owner>/<repo>/pull/<number>.
func parseStackLink(link string) (host, repo string, number int, ok bool) {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", 0, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return "", "", 0, false
	}
	number, err = strconv.Atoi(parts[3])
	repo = parts[0] + "/" + parts[1]
	if err != nil || number <= 0 || strconv.Itoa(number) != parts[3] || !repoName.MatchString(repo) {
		return "", "", 0, false
	}
	return u.Host, repo, number, true
}

// readShadowStack reads the stack the session's record links, when the link names a pull request
// on host, the GitHub host the read uses; a pull request on another host is not read.
func (c *apiClient) readShadowStack(ctx context.Context, link, host string) (*shadowStackRead, error) {
	linkHost, repo, number, ok := parseStackLink(link)
	if !ok || !strings.EqualFold(linkHost, host) {
		return nil, nil
	}
	read := &shadowStackRead{Repo: repo, Number: number, Journal: []dispatchJournalEntry{}, Pulls: []stackPull{}}
	pull, err := c.stackPull(ctx, repo, number)
	if err != nil {
		return read, err
	}
	read.Pulls = append(read.Pulls, pull)
	if pull.MergedAt == nil {
		return read, nil
	}
	merged := utcDay(*pull.MergedAt)
	if read.Journal, err = c.shadowJournal(ctx, repo, merged.AddDate(0, 0, -1), merged); err != nil {
		return read, err
	}
	for _, e := range read.Journal {
		if !slices.ContainsFunc(e.Layers, func(l dispatchJournalLayer) bool { return l.Number == number }) {
			continue
		}
		for _, layer := range e.Layers {
			if slices.ContainsFunc(read.Pulls, func(p stackPull) bool { return p.Number == layer.Number }) {
				continue
			}
			p, err := c.stackPull(ctx, repo, layer.Number)
			if err != nil {
				return read, err
			}
			read.Pulls = append(read.Pulls, p)
		}
	}
	slices.SortFunc(read.Pulls, func(a, b stackPull) int { return a.Number - b.Number })
	return read, nil
}

func checkBuildShadow(r *buildShadowRecord, _ options) result {
	var out result
	if !repoName.MatchString(r.Repo) || r.Since.IsZero() || r.Until.IsZero() || !r.Since.Before(r.Until) {
		out.unread("the record names no repository, or no window from --since to --until")
		return out
	}
	for _, read := range []struct {
		missing bool
		what    string
	}{{r.Stagings == nil, "the bot's stagings"}, {r.GroupModes == nil, "the bot's groups"}, {r.Journal == nil, "the bot's merge journal"}, {r.Session == nil, "the merge-bot session's record"}} {
		if read.missing {
			out.unread("the record holds no read of %s", read.what)
		}
	}
	if len(out.unknown) > 0 {
		return out
	}
	if _, g := uniqueBy("stagings", r.Stagings, func(s shadowStaging) string { return s.ID }); len(g) != 0 {
		g.from("the bot's journal").report(&out)
		return out
	}
	if _, g := uniqueBy("group_modes", r.GroupModes, func(g shadowGroupMode) string { return g.ID }); len(g) != 0 {
		g.from("Dispatch's groups").report(&out)
		return out
	}
	window := fmt.Sprintf("from %s to %s", r.Since.UTC().Format(time.RFC3339), r.Until.UTC().Format(time.RFC3339))
	groups, left, unread := stageGroups(r)
	if len(left) > 0 {
		total, parts := 0, []string{}
		for _, mode := range slices.Sorted(maps.Keys(left)) {
			total += left[mode]
			parts = append(parts, fmt.Sprintf("%d in %s mode", left[mode], mode))
		}
		out.summary = append(out.summary, fmt.Sprintf("%d build-service stagings %s left out, as their groups are not in stage mode: %s", total, window, strings.Join(parts, ", ")))
	}
	// A staging the session's record names could be a stage-mode group whose mode is unread, so no
	// judgment of the record holds while one is unread.
	if len(unread) > 0 {
		for _, reason := range unread {
			out.unread("%s", reason)
		}
		return out
	}
	if len(groups) == 0 {
		out.unread("the bot's journal holds no stage-mode group on the build service %s", window)
		return out
	}
	// The check reads the groups before the cutover: a result Dispatch accepted at or after it
	// does not count, and one with no time leaves a group's outcome unread.
	late, unreadTimes := shadowResultTimes(groups, r.Until)
	if len(unreadTimes) > 0 {
		for _, reason := range unreadTimes {
			out.unread("%s", reason)
		}
		return out
	}
	out.summary = append(out.summary, late...)
	outcomes, counts := map[string]string{}, map[string]int{}
	for _, s := range groups {
		outcomes[s.ID] = decisiveOutcome(s, r.Until)
		counts[outcomes[s.ID]]++
	}
	out.summary = append(out.summary, fmt.Sprintf("%d stage-mode groups on the build service %s: %d passed, %d failed, %d with no accepted result",
		len(groups), window, counts["passed"], counts["failed"], counts[""]))
	checkShadowSession(&out, r.Session, groups, outcomes, window)
	checkShadowJournal(&out, r.Journal, outcomes)
	checkShadowPosts(&out, r, groups, outcomes)
	checkShadowRuns(&out, r, groups)
	checkShadowStack(&out, r)
	return out
}

func describeOutcome(outcome string) string {
	if outcome == "" {
		return "with no accepted result in the window"
	}
	return outcome
}

// leftForOwnFailure lists the members the bot's cause named: those that left the group for their
// own failure.
func leftForOwnFailure(s shadowStaging) []int {
	var numbers []int
	for _, l := range s.Left {
		if l.Reason == mergebot.LeftOwnFailure || l.Reason == mergebot.LeftFailedAlone {
			numbers = append(numbers, l.Number)
		}
	}
	return numbers
}

// shadowCause writes a cause as cause.go's verdict gives it: the verdict, then the members it names.
func shadowCause(verdict string, members []int) string {
	numbers := slices.Compact(slices.Sorted(slices.Values(members)))
	if len(numbers) == 0 {
		return verdict
	}
	return verdict + " " + listed(numbers)
}

func checkShadowSession(out *result, session *shadowSession, groups []shadowStaging, outcomes map[string]string, window string) {
	held := func(id, as string) (string, bool) {
		outcome, ok := outcomes[id]
		if !ok {
			out.fail("the session's record names %s as %s, but the journal holds no stage-mode group %s on the build service %s", id, as, id, window)
		}
		return outcome, ok
	}
	if len(session.Passed) == 0 {
		out.fail("the session's record names no group that passed")
	}
	for _, id := range session.Passed {
		if outcome, ok := held(id, "a group that passed"); ok && outcome != "passed" {
			out.fail("the session's record names %s as a group that passed, but the journal records its run %s", id, describeOutcome(outcome))
		}
	}
	judged := map[string]shadowFailedGroup{}
	for _, f := range session.Failed {
		if _, twice := judged[f.Staging]; twice {
			out.unread("the session's record judges failed group %s twice", f.Staging)
		}
		judged[f.Staging] = f
		if outcome, ok := held(f.Staging, "a failed group"); ok && outcome != "failed" {
			out.fail("the session's record names %s as a failed group, but the journal records its run %s", f.Staging, describeOutcome(outcome))
		}
	}
	for _, s := range groups {
		if outcomes[s.ID] != "failed" {
			continue
		}
		f, ok := judged[s.ID]
		evidence := shadowCause(s.Verdict, leftForOwnFailure(s))
		switch {
		case !ok || strings.TrimSpace(f.Cause) == "":
			out.fail("the session's record judges no cause of failed group %s", s.ID)
		case s.Verdict == "":
			out.unread("the journal holds no verdict of failed group %s, so its judged cause cannot be compared", s.ID)
		case shadowCause(f.Cause, f.Members) != evidence:
			out.fail("the session's record judges the cause of failed group %s as %s, but the journal gives %s", s.ID, shadowCause(f.Cause, f.Members), evidence)
		}
	}
}

func checkShadowJournal(out *result, journal []dispatchJournalEntry, groups map[string]string) {
	for _, e := range journal {
		if _, stage := groups[e.Staging]; !stage {
			continue
		}
		kind := "a merge record"
		switch e.Action {
		case mergebot.MergeIntended:
			kind = "a merge call"
		case mergebot.MergeSuccessPosted, mergebot.MergeFailurePosted:
			kind = "a " + checknames.MergeBotCheck + " post"
		}
		out.fail("the merge journal holds entry %d, %s (action %s), for stage group %s: a stage-mode group gets no merge call and no %s post",
			e.ID, kind, e.Action, e.Staging, checknames.MergeBotCheck)
	}
}

// checkShadowPosts reads the merge-bot check runs at each member's head that started from its
// stage-mode group's start to --until. The bot names in a run's external ID the merge journal entry
// it posted the run for (merge-bot-merge-<entry>), or the pull request of a sweep
// (merge-bot-sweep-<number>). A post for another group's entry, or a sweep of the member, is no post
// for the stage-mode group.
func checkShadowPosts(out *result, r *buildShadowRecord, groups []shadowStaging, stage map[string]string) {
	entries := map[int64]dispatchJournalEntry{}
	for _, e := range r.Journal {
		entries[e.ID] = e
	}
	until := r.Until.UTC().Format(time.RFC3339)
	for _, s := range groups {
		for _, m := range s.Members {
			runs, read := r.Checks[m.Head]
			if !read || runs == nil {
				out.unread("GitHub's %s check runs at #%d's head %s were not read", checknames.MergeBotCheck, m.Number, m.Head)
				continue
			}
			for _, run := range runs {
				if run.Name != checknames.MergeBotCheck || run.HeadSHA != m.Head || run.StartedAt.Before(s.StartedAt) || !run.StartedAt.Before(r.Until) {
					continue
				}
				external := ""
				if run.ExternalID != nil {
					external = *run.ExternalID
				}
				if number, sweep := strings.CutPrefix(external, "merge-bot-sweep-"); sweep && number == strconv.Itoa(m.Number) {
					continue
				}
				post := fmt.Sprintf("GitHub holds %s check run %d of App %d at #%d's head %s, a member of stage group %s, started at %s, before %s",
					checknames.MergeBotCheck, run.ID, run.App.ID, m.Number, m.Head, s.ID, run.StartedAt.UTC().Format(time.RFC3339), until)
				entry, merge := strings.CutPrefix(external, "merge-bot-merge-")
				id, err := strconv.ParseInt(entry, 10, 64)
				if !merge || err != nil || strconv.FormatInt(id, 10) != entry {
					out.fail("%s, and its external ID %q names no merge journal entry of another group and no sweep of #%d", post, external, m.Number)
					continue
				}
				e, held := entries[id]
				_, ofStage := stage[e.Staging]
				switch {
				case !held:
					out.unread("GitHub's %s check run %d at #%d's head %s is the post of merge journal entry %d, which the journal read does not hold, so it cannot be told from a post for stage group %s",
						checknames.MergeBotCheck, run.ID, m.Number, m.Head, id, s.ID)
				case ofStage:
					out.fail("%s: it is the post of merge journal entry %d, for stage group %s", post, id, e.Staging)
				}
			}
		}
	}
}

// shadowRefPrefix is the test-branch prefix of the build service: the recorded one, or else the one
// that the journal's build-service push refs share.
func shadowRefPrefix(recorded string, groups []shadowStaging) (string, error) {
	if recorded != "" {
		if !validStagingPrefix(recorded) {
			return "", fmt.Errorf("the recorded test-branch prefix %q is no branch prefix that ends in /", recorded)
		}
		return recorded, nil
	}
	prefixes := map[string]bool{}
	for _, s := range groups {
		for _, p := range s.Pushes {
			if p.Build == nil {
				continue
			}
			prefix, found := strings.CutSuffix(strings.TrimPrefix(p.Ref, "refs/heads/"), s.ID+"/"+strconv.Itoa(p.N))
			if !found || !validStagingPrefix(prefix) {
				return "", fmt.Errorf("push %d of stage group %s names ref %q, which is no test branch <prefix>%s/%d, so the test-branch prefix is unread", p.N, s.ID, p.Ref, s.ID, p.N)
			}
			prefixes[prefix] = true
		}
	}
	if len(prefixes) != 1 {
		return "", fmt.Errorf("the journal's build-service pushes name %d test-branch prefixes (%s), not one, so the prefix is unread",
			len(prefixes), strings.Join(slices.Sorted(maps.Keys(prefixes)), ", "))
	}
	return slices.Sorted(maps.Keys(prefixes))[0], nil
}

func checkShadowRuns(out *result, r *buildShadowRecord, groups []shadowStaging) {
	prefix, err := shadowRefPrefix(r.RefPrefix, groups)
	switch {
	case err != nil:
		out.unread("%v", err)
	case r.RefPrefix == "":
		out.summary = append(out.summary, fmt.Sprintf("the test-branch prefix %s comes from the journal's push refs", prefix))
	}
	reads, repeated := uniqueBy("groups", r.Groups, func(g shadowGroupRead) string { return fmt.Sprintf("%s/%d", g.Staging, g.Push) })
	caches := map[string]bool{}
	judged := map[int64]bool{}
	for _, s := range groups {
		for _, p := range s.Pushes {
			if p.Build == nil {
				continue
			}
			run := fmt.Sprintf("%s/%d", s.ID, p.N)
			g, read := reads[run]
			switch {
			case len(repeated.about(run)) != 0:
				out.unread("the evidence of push %d of stage group %s is recorded more than once", p.N, s.ID)
			case !read || g.Evidence == nil:
				out.unread("the evidence of push %d of stage group %s was not read", p.N, s.ID)
			default:
				if err == nil {
					checkActions(out, p.Ref, prefix, g.Actions)
					for _, a := range g.Actions {
						judged[a.ID] = true
					}
				}
				checkShadowPush(out, r, s, p, g, caches)
			}
		}
	}
	if err == nil {
		checkWindowActions(out, prefix, r.WindowActionsRuns, judged)
	}
	if len(caches) > 1 {
		endpoints := slices.Sorted(maps.Keys(caches))
		for i, endpoint := range endpoints {
			endpoints[i] = strconv.Quote(endpoint)
		}
		out.fail("the parts name %d remote caches, %s, not one shared cache", len(endpoints), strings.Join(endpoints, " and "))
	}
}

// checkWindowActions judges every GitHub Actions run created in the window on a branch under the
// test-branch prefix, whether or not the journal holds that branch. A run the read of a journaled
// push's ref already judged is not judged twice.
func checkWindowActions(out *result, prefix string, runs []shadowWindowRun, judged map[int64]bool) {
	if runs == nil {
		out.unread("GitHub Actions runs created in the window were not read")
		return
	}
	for _, run := range runs {
		if run.HeadBranch == nil || judged[run.ID] {
			continue
		}
		branch := strings.TrimPrefix(*run.HeadBranch, "refs/heads/")
		if strings.HasPrefix(branch, prefix) {
			out.fail("GitHub Actions run %d (%s) ran on %s, a ref of the build-service tester", run.ID, run.Path, branch)
		}
	}
}

// underRun reports the lines of a check that does not name the run as lines of that run.
func underRun(out *result, what string, sub result) {
	for _, failure := range sub.failures {
		out.fail("%s: %s", what, failure)
	}
	for _, unknown := range sub.unknown {
		out.unread("%s: %s", what, unknown)
	}
	out.summary = append(out.summary, sub.summary...)
}

func checkShadowPush(out *result, r *buildShadowRecord, s shadowStaging, p buildPush, g shadowGroupRead, caches map[string]bool) {
	run := fmt.Sprintf("%s/%d", s.ID, p.N)
	what := "run " + run
	if len(p.Build.Jobs) > 0 {
		checkJobsCreated(out, what, r.Principal, p.Build, g.Evidence.Audit)
	}
	if !acceptedResult(p) {
		return
	}
	var sub result
	defer func() { underRun(out, what, sub) }()
	if !checkBuildRunIdentity(&sub, r.Repo, run, &s.buildStaging, &p) {
		return
	}
	checkPartJobs(out, what, p.Build, g.Evidence.Parts)
	checkTested(&sub, &buildRunRecord{Staging: &s.buildStaging, Group: g.Evidence, BaseFiles: g.BaseFiles})
	queried := checkQueryList(&sub, g.QueryRun, g.Query, s.SHA, "no list of //... at its commit was given (--query-dir)")
	if queried {
		checkCoverage(out, what, g.Query, attempted(g.Evidence.Parts))
	}
	checkRunEnd(out, what, p.Build, g.Evidence.Parts)
	for _, part := range g.Evidence.Parts {
		if part.BEP == nil || !part.BEP.Complete {
			continue
		}
		endpoint := part.BEP.Options["remote_cache"]
		if endpoint == "" {
			out.fail("%s: part %s's Bazel command names no remote cache, so it did not use the shared cache", what, part.Job)
			continue
		}
		caches[endpoint] = true
	}
	if !queried {
		return
	}
	tests := queryTests(g.Query)
	if len(tests) == 0 {
		sub.unread("the list of //... at the staging commit holds no test target")
		return
	}
	for _, part := range g.Evidence.Parts {
		if part.BEP == nil || !part.BEP.Complete || part.TestXML == nil {
			sub.unread("part %s's BEP and test.xml files were not read whole", part.Job)
			return
		}
	}
	// A batch of another push of the staging is that push's; any other batch at the commit is a fault.
	batches := slices.DeleteFunc(slices.Clone(g.Batches), func(b targetReportBatch) bool { return b.Run != run && strings.HasPrefix(b.Run, s.ID+"/") })
	checkTargetBatches(&sub, run, &s.buildStaging, tests, g.Evidence.Parts, batches)
	checkReportsHaveResults(&sub, run, tests, batches)
}

// checkReportsHaveResults holds a run, passed or failed, to a result of each test target for each
// member: a report with no result and no failure that kept the target from running gives no
// result, even when it says the target's output is missing. In a failed run, a target that a
// failure kept from running names that failure, so only a target with neither is a fault.
func checkReportsHaveResults(out *result, run string, tests []queryTarget, batches []targetReportBatch) {
	i := slices.IndexFunc(batches, func(b targetReportBatch) bool { return b.Run == run })
	if i < 0 {
		return
	}
	for _, target := range tests {
		for _, report := range batches[i].Reports {
			if report.Target != target.Label || report.Result != "" || report.Failure != "" {
				continue
			}
			missing := ""
			if report.MissingOutput {
				missing = ", and its output is missing"
			}
			for _, m := range report.Members {
				out.fail("%s has no result for #%d at %s: its report holds no result%s", target.Label, m.Number, m.Head, missing)
			}
		}
	}
}

// attempted returns the parts with each target that Bazel tried and failed, or kept from running,
// counted as built and tested: the part covered it, and its failure is the run's finding.
func attempted(parts []buildPartRead) []buildPartRead {
	out := slices.Clone(parts)
	for i, part := range parts {
		if part.BEP == nil || len(part.BEP.Failed) == 0 {
			continue
		}
		bep := *part.BEP
		bep.Built, bep.Tests = slices.Clone(bep.Built), maps.Clone(bep.Tests)
		for label := range part.BEP.Failed {
			bep.Built = append(bep.Built, label)
			if bep.Tests[label].Status == "" {
				bep.Tests[label] = bepTest{Status: "FAILED_TO_BUILD"}
			}
		}
		out[i].BEP = &bep
	}
	return out
}

func checkShadowStack(out *result, r *buildShadowRecord) {
	link := strings.TrimSpace(r.Session.MergedStack)
	if link == "" {
		out.fail("the session's record links no stack that the bot merged in a test repository")
		return
	}
	linkHost, repo, number, ok := parseStackLink(link)
	host := cmp.Or(r.GitHubHost, "github.com")
	switch {
	case !ok:
		out.fail("the session's record links %q, which names no pull request of a test repository", link)
		return
	case !strings.EqualFold(linkHost, host):
		out.fail("the session's record links %s, a pull request on %s, not on %s, the GitHub host that build-shadow reads", link, linkHost, host)
		return
	case strings.EqualFold(repo, r.Repo):
		out.fail("the session's record links %s, a pull request of %s itself, not of a test repository", link, r.Repo)
		return
	}
	s := r.TestStack
	pulls, repeated := uniqueBy("pulls", pullsOf(s), func(p stackPull) int { return p.Number })
	linked, read := pulls[number]
	if s == nil || !strings.EqualFold(s.Repo, repo) || s.Number != number || s.Pulls == nil || !read || len(repeated) != 0 {
		out.unread("the stack the session's record links (%s) was not read", link)
		return
	}
	if linked.MergedAt == nil {
		out.fail("#%d of %s, which the session's record links, is not merged on GitHub", number, repo)
		return
	}
	if s.Journal == nil {
		out.unread("the merge journal of %s around the merge of #%d was not read", repo, number)
		return
	}
	var calls []dispatchJournalEntry
	var others []string
	for _, e := range s.Journal {
		if !slices.ContainsFunc(e.Layers, func(l dispatchJournalLayer) bool { return l.Number == number }) {
			continue
		}
		if e.Action == mergebot.MergeSuccessPosted && e.PostedAt != nil && e.ConfirmedAt != nil && e.RefusedAt == nil && e.RefusedKind == "" && e.DrainID == "" {
			calls = append(calls, e)
		} else {
			others = append(others, fmt.Sprintf("entry %d (action %s)", e.ID, e.Action))
		}
	}
	switch {
	case len(calls) == 0 && len(others) == 0:
		out.fail("the merge journal of %s holds no merge call of the bot's own that merged #%d's stack", repo, number)
		return
	case len(calls) == 0:
		out.fail("the merge journal of %s holds no merge call of the bot's own that merged #%d's stack: it names #%d in %s, none of them a confirmed merge call", repo, number, number, strings.Join(others, ", "))
		return
	case len(calls) > 1:
		out.unread("the merge journal of %s holds %d confirmed merge calls of the bot's own that name #%d, not one", repo, len(calls), number)
		return
	}
	call := calls[0]
	if len(call.Layers) < 2 {
		out.fail("merge call %d in %s merged #%d alone, not a stack", call.ID, repo, number)
		return
	}
	at := fmt.Sprintf("merge call %d in %s", call.ID, repo)
	stack := 0
	for i, layer := range call.Layers {
		p, read := pulls[layer.Number]
		switch {
		case !read:
			out.unread("layer #%d of %s was not read on GitHub", layer.Number, at)
			continue
		case p.MergedAt == nil:
			out.fail("layer #%d of %s is not merged on GitHub", layer.Number, at)
		case p.MergeCommitSHA != layer.Commit:
			out.fail("layer #%d of %s merged as %s on GitHub, not as the journal's %s", layer.Number, at, p.MergeCommitSHA, layer.Commit)
		case p.Head != layer.Head:
			out.fail("layer #%d of %s has head %s on GitHub, not the journal's %s", layer.Number, at, p.Head, layer.Head)
		case p.Stack == nil:
			out.fail("#%d is in no GitHub stack, but %s merged it as layer %d of %d", layer.Number, at, i+1, len(call.Layers))
		case p.Stack.Position != i+1 || p.Stack.Size != len(call.Layers):
			out.fail("#%d is layer %d of %d of GitHub stack %d, not layer %d of %d as %s holds", layer.Number, p.Stack.Position, p.Stack.Size, p.Stack.Number, i+1, len(call.Layers), at)
		case stack != 0 && p.Stack.Number != stack:
			out.fail("#%d is in GitHub stack %d, not in stack %d of the layers below it in %s", layer.Number, p.Stack.Number, stack, at)
		}
		if p.Stack != nil && stack == 0 {
			stack = p.Stack.Number
		}
	}
	numbers := make([]int, len(call.Layers))
	for i, layer := range call.Layers {
		numbers[i] = layer.Number
	}
	out.summary = append(out.summary, fmt.Sprintf("%s merged the stack %s of GitHub stack %d as one call of the bot's own", at, listed(numbers), stack))
}

func pullsOf(s *shadowStackRead) []stackPull {
	if s == nil {
		return nil
	}
	return s.Pulls
}
