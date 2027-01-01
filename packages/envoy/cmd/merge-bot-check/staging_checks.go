package main

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// stagingChecks is what the verdict of a GitHub-tested staging reads at its commit (INFRA-7964
// spec R21): the repository's default branch, its rules (the checks they require and the App each
// takes), and the check runs and commit statuses at the staging commit. ReadError names a read
// that failed; the lists it left are nil.
type stagingChecks struct {
	Branch    string           `json:"branch"`
	Rules     []branchRule     `json:"rules"`
	Runs      []commitCheckRun `json:"check_runs"`
	Statuses  []commitStatus   `json:"statuses"`
	ReadError string           `json:"read_error,omitempty"`
}

type commitCheckRun struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	CompletedAt *time.Time `json:"completed_at"`
	App         struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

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

// readStagingChecks reads the default branch's rules and every check run and status at sha. A read
// that fails is recorded, so the verdict says which evidence it lacks.
func (c *apiClient) readStagingChecks(ctx context.Context, repo, sha string) *stagingChecks {
	out := &stagingChecks{}
	var meta struct {
		DefaultBranch string `json:"default_branch"`
	}
	read := func() error {
		if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
			return err
		}
		if validBranch(meta.DefaultBranch) != nil {
			return fmt.Errorf("GitHub names no default branch of %s", repo)
		}
		out.Branch = meta.DefaultBranch
		rules, err := pageList[branchRule](ctx, c, "/repos/"+repo+"/rules/branches/"+url.PathEscape(out.Branch), "")
		if err != nil {
			return err
		}
		runs, err := pageList[commitCheckRun](ctx, c, "/repos/"+repo+"/commits/"+url.PathEscape(sha)+"/check-runs?filter=all", "check_runs")
		if err != nil {
			return err
		}
		statuses, err := pageList[commitStatus](ctx, c, "/repos/"+repo+"/commits/"+url.PathEscape(sha)+"/statuses", "")
		if err != nil {
			return err
		}
		out.Rules, out.Runs, out.Statuses = rules, runs, statuses
		if out.Rules == nil {
			out.Rules = []branchRule{}
		}
		if out.Runs == nil {
			out.Runs = []commitCheckRun{}
		}
		if out.Statuses == nil {
			out.Statuses = []commitStatus{}
		}
		return nil
	}
	if err := read(); err != nil {
		*out = stagingChecks{Branch: out.Branch, ReadError: err.Error()}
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

// checkStagingChecks judges a GitHub-tested staging by the checks of its list at its commit (spec
// R21), as the merge bot does from #20564. Each listed check is found by name and by the App the
// rules take it from: the newest run of each of those Apps, or, where the rules name no App, the
// newest run of the name from each App; the newest status of the name counts beside its runs. A
// check run whose head_sha is another commit, or a status whose url names another commit or none,
// is no check of the staging commit and counts as absent. A check that failed, is absent or ended
// with no result, or a list none of whose checks ended with success, gives the staging no pass
// (FAIL); a check that still runs leaves the verdict unread. A status's success is the list's
// success only for a name the rules take from no App. A record without the checks can still fail
// by the other rules; it cannot pass.
func checkStagingChecks(out *result, checks *stagingChecks, own []string, sha string) {
	at := "at staging commit " + sha
	switch {
	case checks == nil:
		if len(out.failures) == 0 && len(out.unknown) == 0 {
			out.unread("the checks %s were not read, so the verdict of spec R21 is unread", at)
		}
		return
	case checks.ReadError != "" || checks.Rules == nil || checks.Runs == nil || checks.Statuses == nil:
		if len(out.failures) == 0 && len(out.unknown) == 0 {
			out.unread("the checks %s were not read, so the verdict of spec R21 is unread: %s", at, cmp.Or(checks.ReadError, "the record lacks the rules, the check runs or the statuses"))
		}
		return
	}
	required := requiredChecks(checks.Rules)
	list := stagingCheckList(required, own)
	if len(list) == 0 {
		out.unread("the list of checks %s names no check, so the verdict of spec R21 is unread", at)
		return
	}
	ofCommit := slices.DeleteFunc(slices.Clone(checks.Runs), func(run commitCheckRun) bool { return sha == "" || run.HeadSHA != sha })
	setOn := slices.DeleteFunc(slices.Clone(checks.Statuses), func(status commitStatus) bool { return !status.ofCommit(sha) })
	runs, statuses := newestStagingRuns(ofCommit), newestStagingStatuses(setOn)
	succeeded, faulted := false, false
	for _, name := range list {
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
		if len(absentApps) > 0 || (len(found) == 0 && !hasStatus) {
			faulted = true
			where := ""
			if len(absentApps) > 0 {
				where = " (the rules take it from App " + strings.Join(absentApps, " and ") + ")"
			}
			out.fail("listed check %s is absent %s%s", name, at, where)
		}
		for _, run := range found {
			end, word := run.end()
			switch end {
			case stagingCheckRuns:
				faulted = true
				out.unread("listed check %s still runs %s: check run %d of App %d is %s", name, at, run.ID, run.App.ID, word)
			case stagingCheckUnconcluded:
				faulted = true
				out.unread("listed check %s has no conclusion %s: check run %d of App %d is completed with none", name, at, run.ID, run.App.ID)
			case stagingCheckSucceeded:
				succeeded = true
			case stagingCheckNoResult:
				faulted = true
				out.fail("listed check %s ended with no result %s: check run %d of App %d concluded %s", name, at, run.ID, run.App.ID, word)
			case stagingCheckFailed:
				faulted = true
				out.fail("listed check %s failed %s: check run %d of App %d concluded %s", name, at, run.ID, run.App.ID, word)
			}
		}
		if hasStatus {
			switch status.end() {
			case stagingCheckRuns:
				faulted = true
				out.unread("listed check %s still runs %s: its status is %s", name, at, cmp.Or(status.State, "pending"))
			case stagingCheckSucceeded:
				succeeded = succeeded || len(apps) == 0
			case stagingCheckFailed:
				faulted = true
				out.fail("listed check %s failed %s: its status is %s", name, at, status.State)
			}
		}
	}
	switch {
	case faulted:
	case !succeeded:
		out.fail("no listed check ended with success %s: %s", at, strings.Join(list, ", "))
	case len(out.failures) == 0 && len(out.unknown) == 0:
		out.summary = append(out.summary, fmt.Sprintf("listed checks %s: %s", at, strings.Join(list, ", ")))
	}
}
