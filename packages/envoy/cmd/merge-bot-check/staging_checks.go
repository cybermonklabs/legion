package main

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// stagingChecks is what the verdict of a GitHub-tested staging reads at its commit (INFRA-7964
// spec R21): the repository's default branch, its rules (the checks they require and the App each
// takes), and the check runs, commit statuses and GitHub Actions runs at the staging commit, with
// the time the read of them began. ReadError names a read that failed; the lists it left are nil.
type stagingChecks struct {
	Branch string       `json:"branch"`
	Rules  []branchRule `json:"rules"`
	// ReadAt is the checker's clock as it began to read the check runs at the commit: a check the
	// read found absent or running was so at that time or later.
	ReadAt   *time.Time       `json:"read_at,omitempty"`
	Runs     []commitCheckRun `json:"check_runs"`
	Statuses []commitStatus   `json:"statuses"`
	// ActionsRuns is each GitHub Actions run at the commit, of any workflow, event and branch: the
	// branch each check suite ran on (#20564 mergebot ActionsSuiteBranches).
	ActionsRuns []actionsRunAt `json:"actions_runs"`
	ReadError   string         `json:"read_error,omitempty"`
}

type commitCheckRun struct {
	ID          int64          `json:"id"`
	Name        string         `json:"name"`
	HeadSHA     string         `json:"head_sha"`
	Status      string         `json:"status"`
	Conclusion  *string        `json:"conclusion"`
	StartedAt   *time.Time     `json:"started_at"`
	CompletedAt *time.Time     `json:"completed_at"`
	CheckSuite  *checkSuiteRef `json:"check_suite"`
	App         struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

// checkSuiteRef is the check suite GitHub names for a check run.
type checkSuiteRef struct {
	ID int64 `json:"id"`
}

// actionsRunAt is a GitHub Actions run as GitHub's list of the runs at a commit gives it: the branch
// and commit it ran on, and its check suite.
type actionsRunAt struct {
	ID           int64  `json:"id"`
	HeadBranch   string `json:"head_branch"`
	HeadSHA      string `json:"head_sha"`
	CheckSuiteID int64  `json:"check_suite_id"`
}

// githubActionsApp is the GitHub App that GitHub Actions runs as, on every repository.
var githubActionsApp, _ = strconv.ParseInt(contracts.GithubActionsAppID, 10, 64)

// commitStatus is a status as GitHub's statuses answer gives it. GitHub names no commit in its
// fields but its url, which ends in /statuses/ and the commit's SHA.
type commitStatus struct {
	ID        int64     `json:"id"`
	Context   string    `json:"context"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	URL       string    `json:"url"`
}

// ofCommit reports whether GitHub set the status on the commit sha, by its url.
func (status commitStatus) ofCommit(sha string) bool {
	return sha != "" && strings.HasSuffix(status.URL, "/statuses/"+sha)
}

// botCheckWait is the merge bot's default wait for a listed check to end (#20564 mergebot.CheckWait,
// DISPATCH_MERGE_BOT_CHECK_WAIT). botStallAfter is the bound after which the bot takes a completed
// staging run for stalled (mergebot.StagingStallAfter): it refuses a wait of half that bound or
// more, so that both waits end before the stall (mergebot.ParseCheckWait).
const (
	botCheckWait  = 10 * time.Minute
	botStallAfter = 30 * time.Minute
)

// parseCheckWait reads a deployment's wait for a listed check as the bot does: a Go duration above
// zero and under half the stall bound.
func parseCheckWait(raw string) (time.Duration, error) {
	wait, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("want a duration such as 10m: %w", err)
	}
	if wait <= 0 || wait >= botStallAfter/2 {
		return 0, fmt.Errorf("the wait must be above zero and shorter than %s", botStallAfter/2)
	}
	return wait, nil
}

// readStagingRules reads the repository's default branch and its rules.
func (c *apiClient) readStagingRules(ctx context.Context, repo string) (string, []branchRule, error) {
	var meta struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
		return "", nil, err
	}
	if validBranch(meta.DefaultBranch) != nil {
		return "", nil, fmt.Errorf("GitHub names no default branch of %s", repo)
	}
	rules, err := pageList[branchRule](ctx, c, "/repos/"+repo+"/rules/branches/"+url.PathEscape(meta.DefaultBranch), "")
	if err != nil {
		return meta.DefaultBranch, nil, err
	}
	if rules == nil {
		rules = []branchRule{}
	}
	return meta.DefaultBranch, rules, nil
}

// readStagingChecks reads the default branch's rules and the checks at sha (readCommitChecks).
func (c *apiClient) readStagingChecks(ctx context.Context, repo, sha string) *stagingChecks {
	branch, rules, err := c.readStagingRules(ctx, repo)
	return c.readCommitChecks(ctx, repo, sha, branch, rules, err)
}

// readCommitChecks reads every check run, status and GitHub Actions run at sha, with the time the
// read began, under the default branch and the rules read before, which rulesErr names a failure
// of. A read that fails is recorded, so the verdict says which evidence it lacks.
func (c *apiClient) readCommitChecks(ctx context.Context, repo, sha, branch string, rules []branchRule, rulesErr error) *stagingChecks {
	out := &stagingChecks{Branch: branch}
	read := func() error {
		if rulesErr != nil {
			return rulesErr
		}
		now := time.Now
		if c.clock != nil {
			now = c.clock.Now
		}
		at := now().UTC()
		runs, err := pageList[commitCheckRun](ctx, c, "/repos/"+repo+"/commits/"+url.PathEscape(sha)+"/check-runs?filter=all", "check_runs")
		if err != nil {
			return err
		}
		statuses, err := pageList[commitStatus](ctx, c, "/repos/"+repo+"/commits/"+url.PathEscape(sha)+"/statuses", "")
		if err != nil {
			return err
		}
		listed, err := c.readListPages(ctx, listRead{source: "the Actions runs at commit " + sha, key: "workflow_runs"},
			"/repos/"+repo+"/actions/runs?head_sha="+url.QueryEscape(sha))
		if err != nil {
			return err
		}
		actions, err := listDecode[actionsRunAt](listed)
		if err != nil {
			return err
		}
		if listed.Total == nil || *listed.Total != len(actions) {
			total := "GitHub gives no total_count"
			if listed.Total != nil {
				total = fmt.Sprintf("its total_count is %d", *listed.Total)
			}
			return fmt.Errorf("GitHub %s: the list holds %d runs, and %s", listed.Source, len(actions), total)
		}
		out.Rules, out.ReadAt, out.Runs, out.Statuses, out.ActionsRuns = rules, &at, runs, statuses, actions
		if out.Runs == nil {
			out.Runs = []commitCheckRun{}
		}
		if out.Statuses == nil {
			out.Statuses = []commitStatus{}
		}
		return nil
	}
	if err := read(); err != nil {
		*out = stagingChecks{Branch: branch, ReadError: err.Error()}
	}
	return out
}

// dispatchPostsCheck reports whether Dispatch posts the check name itself, on pull request heads
// alone: such a check is on no list of a staging's checks.
func dispatchPostsCheck(name string) bool {
	return name == checknames.MergeBotCheck || name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck ||
		name == checknames.DispatchVerificationCheck || name == checknames.LegionVerificationCheck
}

// stagingCheckApps is the Apps the rules take the check name from, none for any App, and whether a
// staging commit owes the check: Dispatch and Legion verification never, merge-bot only from an App
// other than the merge bot's own, and the window's checks never.
func stagingCheckApps(required requiredSet, name string) ([]int64, bool) {
	var apps []int64
	for _, check := range required {
		if check.Context == name && check.IntegrationID != nil && !slices.Contains(apps, *check.IntegrationID) {
			apps = append(apps, *check.IntegrationID)
		}
	}
	switch name {
	case checknames.DispatchVerificationCheck, checknames.LegionVerificationCheck, checknames.MergeWindowCheck, checknames.MergeOrderCheck:
		return nil, false
	case checknames.MergeBotCheck:
		apps = slices.DeleteFunc(apps, func(app int64) bool { return app == mergewindow.MergeBotApp })
		return apps, len(apps) > 0
	}
	return apps, true
}

// stagingCheckList is the list of checks that must pass at a staging commit: the deployment's own
// list where it gives one, else the checks the rules require, ci-ok and then ci first, that the
// commit owes (stagingCheckApps).
func stagingCheckList(required requiredSet, own []string) []string {
	if own != nil {
		return slices.Clone(own)
	}
	var list []string
	for _, gate := range []string{mergebot.CIOKCheck, mergebot.CICheck} {
		if slices.ContainsFunc(required, func(check requiredCheck) bool { return check.Context == gate }) {
			list = append(list, gate)
		}
	}
	for _, check := range required {
		if !slices.Contains(list, check.Context) {
			list = append(list, check.Context)
		}
	}
	return slices.DeleteFunc(list, func(name string) bool {
		_, owed := stagingCheckApps(required, name)
		return !owed
	})
}

type stagingCheckEnd int

const (
	stagingCheckRuns stagingCheckEnd = iota
	stagingCheckUnconcluded
	stagingCheckPassed
	stagingCheckSucceeded
	stagingCheckNoResult
	stagingCheckFailed
)

func (run commitCheckRun) end() (stagingCheckEnd, string) {
	switch {
	case run.Status != "completed":
		return stagingCheckRuns, cmp.Or(run.Status, "no status")
	case run.Conclusion == nil || *run.Conclusion == "":
		return stagingCheckUnconcluded, run.Status
	}
	switch c := cievidence.Conclusion(*run.Conclusion); c {
	case cievidence.ConclusionSuccess:
		return stagingCheckSucceeded, string(c)
	case cievidence.ConclusionNeutral, cievidence.ConclusionSkipped:
		return stagingCheckPassed, string(c)
	case cievidence.ConclusionCancelled, cievidence.ConclusionStale, cievidence.ConclusionStartupFailure:
		return stagingCheckNoResult, string(c)
	default:
		return stagingCheckFailed, string(c)
	}
}

func (status commitStatus) end() stagingCheckEnd {
	switch status.State {
	case "success":
		return stagingCheckSucceeded
	case "pending", "":
		return stagingCheckRuns
	}
	return stagingCheckFailed
}

// newestStagingRuns keeps the newest check run of each name from each App, by GitHub's ID.
func newestStagingRuns(runs []commitCheckRun) []commitCheckRun {
	type key struct {
		name string
		app  int64
	}
	newest := map[key]commitCheckRun{}
	for _, run := range runs {
		k := key{run.Name, run.App.ID}
		if seen, ok := newest[k]; !ok || run.ID > seen.ID {
			newest[k] = run
		}
	}
	out := make([]commitCheckRun, 0, len(newest))
	for _, run := range newest {
		out = append(out, run)
	}
	slices.SortFunc(out, func(a, b commitCheckRun) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// newestStagingStatuses keeps the newest status of each context.
func newestStagingStatuses(statuses []commitStatus) map[string]commitStatus {
	newest := map[string]commitStatus{}
	for _, status := range statuses {
		seen, ok := newest[status.Context]
		if !ok || status.CreatedAt.After(seen.CreatedAt) || (status.CreatedAt.Equal(seen.CreatedAt) && status.ID > seen.ID) {
			newest[status.Context] = status
		}
	}
	return newest
}

// listedKind is what a listed check's sentence in a reading says: it failed; it gives the staging
// no pass without a failure (it ended with no result, or the list has no success); it is absent, or
// still runs, and the bot waits for it; or the reading cannot tell.
type listedKind int

const (
	listedFailed listedKind = iota
	listedNoPass
	listedAbsent
	listedRunning
	listedUnread
)

// listedLine is one sentence of a reading, of the listed check name ("" for a sentence of the
// whole list).
type listedLine struct {
	kind listedKind
	name string
	text string
}

// listedReading is what the checks of a staging's list at its commit say (spec R21), one sentence a
// line in the order the list names the checks. notRead is why the checks could not be read, and
// noList that the list names no check, where either holds.
type listedReading struct {
	list            []string
	lines           []listedLine
	notRead, noList string
}

// unread is why the reading has no verdict at all, or "".
func (r listedReading) unread() string { return cmp.Or(r.notRead, r.noList) }

// of is the sentences of the reading's lines of the kinds given, in order.
func (r listedReading) of(kinds ...listedKind) []string {
	var out []string
	for _, line := range r.lines {
		if slices.Contains(kinds, line.kind) {
			out = append(out, line.text)
		}
	}
	return out
}

// waits reports whether the reading holds listed check name as one the bot waits for: absent, or
// still running.
func (r listedReading) waits(name string) bool {
	return slices.ContainsFunc(r.lines, func(line listedLine) bool {
		return line.name == name && (line.kind == listedAbsent || line.kind == listedRunning)
	})
}

// checksScope is which checks at a staging commit a reading counts, and as of when (#20564
// mergebot.readPushChecks and pushChecks). at, where set, is the journal's time of the bot's
// verdict, or another time of the bot's that when names: the checks count as they stood then, the
// newest run of each name and App that had started by then, and a run that had not completed by
// then still ran; the checks must have been read after it. branch, where set, keeps of GitHub
// Actions' check runs those whose check suite ran on that branch, the push's. since, where set,
// keeps of other Apps' check runs those GitHub neither started nor completed before it, and of
// statuses those GitHub did not set before it: the time the push was intended. sinceUnread, where
// set, is why other Apps' check runs and statuses of the push cannot be told from an earlier
// push's. when is empty for the journal's time of the verdict.
type checksScope struct {
	at          time.Time
	when        string
	branch      string
	since       time.Time
	sinceUnread string
}

// verdictClockSkew is how much later than the journal's time of a verdict GitHub may stamp the end
// of a check run that the bot saw ended: the journal's time is the store's clock as it recorded the
// verdict, after the bot read the checks, and GitHub stamps the end by its own clock.
const verdictClockSkew = time.Second

// pushChecks keeps, of runs and statuses at the commit sha, those of the scope's push (#20564
// mergebot.pushChecks), by actions, the Actions runs at sha.
func (scope checksScope) pushChecks(runs []commitCheckRun, statuses []commitStatus, actions []actionsRunAt, sha string) ([]commitCheckRun, []commitStatus) {
	if scope.branch != "" {
		branches := map[int64]string{}
		for _, run := range actions {
			if run.HeadSHA == sha && run.CheckSuiteID > 0 && run.HeadBranch != "" {
				branches[run.CheckSuiteID] = run.HeadBranch
			}
		}
		runs = slices.DeleteFunc(slices.Clone(runs), func(run commitCheckRun) bool {
			return run.App.ID == githubActionsApp && (run.CheckSuite == nil || branches[run.CheckSuite.ID] != scope.branch)
		})
	}
	if !scope.since.IsZero() {
		before := func(at *time.Time) bool { return at != nil && !at.IsZero() && at.Before(scope.since) }
		runs = slices.DeleteFunc(slices.Clone(runs), func(run commitCheckRun) bool {
			return run.App.ID != githubActionsApp && (before(run.StartedAt) || before(run.CompletedAt))
		})
		statuses = slices.DeleteFunc(slices.Clone(statuses), func(status commitStatus) bool { return before(&status.CreatedAt) })
	}
	return runs, statuses
}

// readListedChecks reads the checks of a GitHub-tested staging's list at its commit (spec R21), as
// the merge bot does from #20564 (mergebot.judgeStagingChecks), of the push and as of the time
// scope gives. Each listed check is found by name and by the App the rules take it from: the newest
// run of each of those Apps, or, where the rules name no App, the newest run of the name from each
// App; the newest status of the name counts beside its runs. A check run whose head_sha is another
// commit, or a status whose url names another commit or none, is no check of the staging commit and
// counts as absent. A check that failed is a failure; one that ended with no result, or a list none
// of whose checks ended with success, gives the staging no pass without a failure; one that is
// absent, still runs or completed with no conclusion is one the bot waits for. A status's success
// is the list's success only for a name the rules take from no App.
//
// As read (scope.at unset), the reading takes the push's checks first and then the newest of each
// name: a later push's run, or main's after a landing, does not hide the push's. At the journal's
// time of a verdict it takes the newest of each name that had started then and then the push's, as
// the bot's reads did (mergebot.readPushChecks).
func readListedChecks(checks *stagingChecks, own []string, sha string, scope checksScope) listedReading {
	at := "at staging commit " + sha
	var r listedReading
	switch {
	case checks == nil:
		r.notRead = fmt.Sprintf("the checks %s were not read, so the verdict of spec R21 is unread", at)
		return r
	case checks.ReadError != "" || checks.Rules == nil || checks.Runs == nil || checks.Statuses == nil || checks.ActionsRuns == nil:
		r.notRead = fmt.Sprintf("the checks %s were not read, so the verdict of spec R21 is unread: %s", at,
			cmp.Or(checks.ReadError, "the record lacks the rules, the check runs, the statuses or the Actions runs"))
		return r
	}
	required := requiredChecks(checks.Rules)
	r.list = stagingCheckList(required, own)
	if len(r.list) == 0 {
		r.noList = fmt.Sprintf("the list of checks %s names no check, so the verdict of spec R21 is unread", at)
		return r
	}
	ofCommit := slices.DeleteFunc(slices.Clone(checks.Runs), func(run commitCheckRun) bool {
		return sha == "" || run.HeadSHA != sha || !slices.Contains(r.list, run.Name)
	})
	setOn := slices.DeleteFunc(slices.Clone(checks.Statuses), func(status commitStatus) bool {
		return !status.ofCommit(sha) || !slices.Contains(r.list, status.Context)
	})
	var runs []commitCheckRun
	var statuses map[string]commitStatus
	by := ""
	if scope.at.IsZero() {
		ofCommit, setOn = scope.pushChecks(ofCommit, setOn, checks.ActionsRuns, sha)
		runs, statuses = newestStagingRuns(ofCommit), newestStagingStatuses(setOn)
	} else {
		by = " by " + stamp(scope.at)
		switch i := slices.IndexFunc(ofCommit, func(run commitCheckRun) bool { return run.StartedAt == nil }); {
		case checks.ReadAt == nil:
			r.notRead = fmt.Sprintf("the record holds no time of the read of the checks %s", at)
		case checks.ReadAt.Before(scope.at):
			r.notRead = fmt.Sprintf("the checks %s were read at %s, before %s %s", at, stamp(*checks.ReadAt), cmp.Or(scope.when, "the journal's time of the verdict"), stamp(scope.at))
		case i >= 0:
			r.notRead = fmt.Sprintf("the checks %s at %s %s are unread: check run %d records no start time", at, cmp.Or(scope.when, "the journal's time of the verdict"), stamp(scope.at), ofCommit[i].ID)
		}
		if r.notRead != "" {
			return r
		}
		ofCommit = slices.DeleteFunc(ofCommit, func(run commitCheckRun) bool { return run.StartedAt.After(scope.at) })
		setOn = slices.DeleteFunc(setOn, func(status commitStatus) bool { return status.CreatedAt.After(scope.at) })
		newest := newestStagingStatuses(setOn)
		var kept []commitStatus
		for _, status := range newest {
			kept = append(kept, status)
		}
		runs, kept = scope.pushChecks(newestStagingRuns(ofCommit), kept, checks.ActionsRuns, sha)
		statuses = newestStagingStatuses(kept)
	}
	// of is the listed check each line is of: the one the loop reads, and none for the whole list.
	of := ""
	line := func(kind listedKind, format string, args ...any) {
		r.lines = append(r.lines, listedLine{kind, of, fmt.Sprintf(format, args...)})
	}
	succeeded := false
	for _, name := range r.list {
		of = name
		apps, _ := stagingCheckApps(required, name)
		var found []commitCheckRun
		var absentApps []string
		if len(apps) > 0 {
			for _, app := range apps {
				i := slices.IndexFunc(runs, func(run commitCheckRun) bool { return run.Name == name && run.App.ID == app })
				if i < 0 {
					absentApps = append(absentApps, fmt.Sprint(app))
					continue
				}
				found = append(found, runs[i])
			}
		} else {
			for _, run := range runs {
				if run.Name == name {
					found = append(found, run)
				}
			}
		}
		status, hasStatus := statuses[name]
		if scope.sinceUnread != "" && (hasStatus || slices.ContainsFunc(found, func(run commitCheckRun) bool { return run.App.ID != githubActionsApp })) {
			line(listedUnread, "listed check %s cannot be told from an earlier push's %s: %s", name, at, scope.sinceUnread)
			found = slices.DeleteFunc(found, func(run commitCheckRun) bool { return run.App.ID != githubActionsApp })
			hasStatus = false
			if len(found) == 0 {
				continue
			}
		}
		if len(absentApps) > 0 || (len(found) == 0 && !hasStatus) {
			where := ""
			if len(absentApps) > 0 {
				where = " (the rules take it from App " + strings.Join(absentApps, " and ") + ")"
			}
			line(listedAbsent, "listed check %s is absent %s%s%s", name, at, by, where)
		}
		for _, run := range found {
			end, word := run.end()
			if !scope.at.IsZero() && end != stagingCheckRuns {
				switch {
				case run.CompletedAt == nil:
					line(listedUnread, "listed check %s ended at no time GitHub gives %s: check run %d of App %d is %s", name, at, run.ID, run.App.ID, run.Status)
					continue
				case run.CompletedAt.After(scope.at.Add(verdictClockSkew)):
					line(listedRunning, "listed check %s had not ended%s %s: check run %d of App %d completed at %s", name, by, at, run.ID, run.App.ID, stamp(*run.CompletedAt))
					continue
				}
			}
			switch end {
			case stagingCheckRuns:
				line(listedRunning, "listed check %s still runs %s: check run %d of App %d is %s", name, at, run.ID, run.App.ID, word)
			case stagingCheckUnconcluded:
				line(listedRunning, "listed check %s has no conclusion %s: check run %d of App %d is completed with none", name, at, run.ID, run.App.ID)
			case stagingCheckSucceeded:
				succeeded = true
			case stagingCheckNoResult:
				line(listedNoPass, "listed check %s ended with no result %s: check run %d of App %d concluded %s", name, at, run.ID, run.App.ID, word)
			case stagingCheckFailed:
				line(listedFailed, "listed check %s failed %s: check run %d of App %d concluded %s", name, at, run.ID, run.App.ID, word)
			}
		}
		if hasStatus {
			switch status.end() {
			case stagingCheckRuns:
				line(listedRunning, "listed check %s still runs %s: its status is %s", name, at, cmp.Or(status.State, "pending"))
			case stagingCheckSucceeded:
				succeeded = succeeded || len(apps) == 0
			case stagingCheckFailed:
				line(listedFailed, "listed check %s failed %s: its status is %s", name, at, status.State)
			}
		}
	}
	of = ""
	if len(r.lines) == 0 && !succeeded {
		line(listedNoPass, "no listed check ended with success %s: %s", at, strings.Join(r.list, ", "))
	}
	return r
}

// stagingWait is the end of the merge bot's wait for a listed check of a push (#20564
// mergebot githubGroupTester.step): both of the deployment's waits from the push run's completion as
// GitHub gives it, the completed run's updated_at. unread is why that end cannot be read, where it
// cannot.
type stagingWait struct {
	run       int64
	completed time.Time
	waits     time.Duration
	unread    string
}

// stagingWaitOf is the end of the bot's wait for a listed check of the push whose run r records:
// the run's completion, of its only attempt, and twice the recorded wait.
func stagingWaitOf(r *stagingRecord) stagingWait {
	w := stagingWait{run: r.Run.ID, completed: r.Run.UpdatedAt}
	switch {
	case r.Run.Status != "completed" || r.Run.UpdatedAt.IsZero():
		w.unread = fmt.Sprintf("run %d records no time it completed", r.Run.ID)
	case r.LatestAttempt != 1:
		w.unread = fmt.Sprintf("run %d's latest attempt is %d, and the bot waits from the latest attempt's completion, which the record does not hold", r.Run.ID, r.LatestAttempt)
	case r.CheckWait == "":
		w.unread = "the record holds no check wait (--check-wait)"
	default:
		wait, err := parseCheckWait(r.CheckWait)
		if err != nil {
			w.unread = fmt.Sprintf("the recorded check wait %q: %v", r.CheckWait, err)
		}
		w.waits = 2 * wait
	}
	return w
}

// judge prints line, a listed check the bot waits for, by the time the checks were read, readAt:
// UNKNOWN before the wait ends, as the bot still waits; FAIL once it ended, as the check has no
// result (spec, what must pass on a test branch).
func (w stagingWait) judge(out *result, line string, readAt *time.Time) {
	end := w.completed.Add(w.waits)
	switch {
	case w.unread != "":
		out.unread("%s; the end of the bot's wait for it is unread: %s", line, w.unread)
	case readAt == nil:
		out.unread("%s; the end of the bot's wait for it is unread: the record holds no time of the read of the checks", line)
	case readAt.Before(end):
		out.unread("%s; the bot waits for it until %s, %s after run %d completed at %s", line, stamp(end), w.waits, w.run, stamp(w.completed))
	default:
		out.fail("%s; the bot's wait for it ended at %s, %s after run %d completed at %s: no result", line, stamp(end), w.waits, w.run, stamp(w.completed))
	}
}

// singleRunScope is the scope of the checks of a single staging run's push: as read, the GitHub
// Actions checks of the run's branch, and, where the branch names a later push of its staging, no
// way to tell another App's check or a status from an earlier push's.
func singleRunScope(run workflowRun) checksScope {
	scope := checksScope{branch: run.HeadBranch}
	if i := strings.LastIndexByte(run.HeadBranch, '/'); i >= 0 {
		if n, err := strconv.Atoi(run.HeadBranch[i+1:]); err == nil && n > 1 {
			scope.sinceUnread = fmt.Sprintf("run %d is push %d of its staging, and a single run's record holds no time of that push; the window (--ref-prefix) reads it from the journal", run.ID, n)
		}
	}
	return scope
}

// checkStagingChecks judges a GitHub-tested staging by the checks of its list at its commit
// (readListedChecks), as they stood when read: a failed check, and one that gives the staging no
// pass, is a FAIL; a check the bot waits for is judged by the end of that wait (stagingWait); a check
// the reading cannot tell leaves the verdict unread. Beside a failed check neither counts, as the bot
// waits for no check once one failed. A record without the checks can still fail by the other rules; it
// cannot pass.
func checkStagingChecks(out *result, checks *stagingChecks, own []string, sha string, scope checksScope, wait stagingWait) {
	r := readListedChecks(checks, own, sha, scope)
	switch {
	case r.noList != "":
		out.unread("%s", r.noList)
		return
	case r.notRead != "":
		if len(out.failures) == 0 && len(out.unknown) == 0 {
			out.unread("%s", r.notRead)
		}
		return
	}
	// A failed listed check decides: the bot waits for no other once one failed, and a check the
	// reading cannot tell cannot undo the failure.
	failed := len(r.of(listedFailed)) > 0
	for _, line := range r.lines {
		switch {
		case line.kind == listedFailed, line.kind == listedNoPass:
			out.fail("%s", line.text)
		case failed:
		case line.kind == listedAbsent, line.kind == listedRunning:
			wait.judge(out, line.text, checks.ReadAt)
		default:
			out.unread("%s", line.text)
		}
	}
	if len(r.lines) == 0 && len(out.failures) == 0 && len(out.unknown) == 0 {
		out.summary = append(out.summary, fmt.Sprintf("listed checks at staging commit %s: %s", sha, strings.Join(r.list, ", ")))
	}
}
