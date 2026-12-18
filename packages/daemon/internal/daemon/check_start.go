package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// stallRead runs a read of GitHub a stall waits on (record.StallRead).
func (r *outbox) stallRead(ctx context.Context, row record.OutboxRow, payload record.StallRead) error {
	switch payload.What {
	case record.StallReadCheckStart, record.StallReadCheckRecheck:
		return r.checkStartRead(ctx, row, payload)
	case record.StallReadAcquire:
		return r.acquire(ctx, row, payload)
	case record.StallReadMergeBound:
		// The bound reads nothing: it applies the moment, and the workflow decides each merge-state
		// stall of the head then (workflow's mergeStateBound), under an event id naming the row.
		_, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-bound:%s:%d", row.Issue, row.ID),
			intake.MergeStateBound{Issue: row.Issue, Number: payload.Number, Head: payload.Head}, r.handlers...)
		return err
	}
	return fmt.Errorf("stall read of %s reads %q, which this daemon does not make", row.Issue, payload.What)
}

// acquisitionBound is how long an acquisition reads before it tells the owning architect: the
// long bound the merge-state reads keep for a null answer (dispatch://INFRA-6565 R4 gaps 3, 4, 11).
const acquisitionBound = 30 * time.Minute

// acquisitionWait is how long an acquisition waits after its attempt-th failed read: the ladder's
// wait for its first mergeStateLadderReads attempts, then twice the wait before it, up to
// mergeStateFollowWaits of the ladder's waits, as the reads that follow GitHub's merge state wait
// (followBase).
func acquisitionWait(attempt int, ladder time.Duration) time.Duration {
	if attempt < mergeStateLadderReads {
		return ladder
	}
	waits := 2
	for i := mergeStateLadderReads; i < attempt && waits < mergeStateFollowWaits; i++ {
		waits *= 2
	}
	return ladder * time.Duration(min(waits, mergeStateFollowWaits))
}

// acquire reads an issue's pull request after a start or handoff read of it failed with no open
// pull request recorded (record.StallReadAcquire, the runtime's oweAcquisition, dispatch://
// INFRA-6565 R4 gap 11, INFRA-3164's handoff ladder): the per-issue read (readIssue), which records
// the pull request GitHub shows open on the issue's branch, or tells the architect none is open.
// A read that answers ends the acquisition, and one that finds GitHub still computing the head's
// merge climbs the ladder (queueMergeStateFollow). A read that fails reads again on the ladder's
// waits (acquisitionWait), never past the bound, and once acquisitionBound has passed since the
// first failure (payload.Since) with no read answering, the owning architect is told, once for this
// acquisition (intake.PullRequestReadUnavailable under an event id naming the issue and Since),
// naming no head, and the reads go on. An issue out of the workflow, or whose record has come to
// hold an open pull request, ends it unread: the reads of that head take over.
func (r *outbox) acquire(ctx context.Context, row record.OutboxRow, payload record.StallRead) error {
	if r.readIssue == nil || r.mergeStateWait == nil {
		return errors.New("acquisition executor has no per-issue read of a pull request")
	}
	issue, pr, err := issueRecord(ctx, r.pool, r.records, row.Issue)
	if err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "since", payload.Since, "attempt", row.Attempts + 1}
	if issue == nil || !record.InWorkflow(*issue) || (pr != nil && pr.State == record.PullRequestOpen) {
		r.log.Info("outbox acquisition finished: the issue left the workflow or its record holds an open pull request", attributes...)
		return nil
	}
	computing, failed := r.readIssue(ctx, row.Issue)
	if failed == nil {
		if computing && r.queueMergeStateFollow != nil {
			r.queueMergeStateFollow(row.Issue, nil)
		}
		r.log.Info("outbox acquisition read the issue's pull request", attributes...)
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	now := r.now().UTC()
	bound := payload.Since.Add(acquisitionBound)
	if !now.Before(bound) {
		fact := intake.PullRequestReadUnavailable{Issue: row.Issue, Since: payload.Since, Error: failed.Error()}
		eventID := fmt.Sprintf("pull-request-read-unavailable:%s:%d", row.Issue, payload.Since.UnixNano())
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", eventID, fact, r.handlers...); err != nil {
			return fmt.Errorf("apply the unavailable read of %s's pull request: %w", row.Issue, err)
		}
	}
	next := now.Add(acquisitionWait(row.Attempts+1, r.mergeStateWait()))
	if now.Before(bound) && next.After(bound) {
		next = bound
	}
	r.log.Warn("outbox acquisition: the read of the issue's pull request failed; it reads again", append(attributes, "next", next, "error", failed)...)
	return wait.Until(next, fmt.Sprintf("the acquisition of %s's pull request reads GitHub again at %s, after attempt %d failed (failing since %s): %v",
		row.Issue, next.Format(time.RFC3339), row.Attempts+1, payload.Since.Format(time.RFC3339), failed))
}

// requiredCheck is one check the base's rules require: its context, and the App GitHub holds it to
// (0 for any App).
type requiredCheck struct {
	context string
	app     int64
}

// checkStartRead reads whether every check the base requires has started on the row's head, once
// the check-start deadline after the head was seen has passed (workflow.CheckStartDeadline,
// dispatch://INFRA-6565 R4 gap 1): the base's rules with the App each required check is held to
// (requiredChecks), and every page of the head's check runs and of its commit statuses. A required
// check is started where a check run of its name (of its App, where the rule names one) or a
// commit status of its context stands on the head, whatever its status; the rest are missing.
//
// Each attempt first fences the row against the record and finishes it unread once the record no
// longer holds that head open in the workflow in the life the row was armed for
// (record.CheckStart.Armed: a head the branch left and came back to, and a pull request closed and
// reopened at it, are later lives with reads of their own), as every read row does. A read that
// failed - any list, any page, the rules - is read again after the runtime's wait or GitHub's
// Retry-After (readAgainAfter), up to mergeStateLadderReads attempts, and a failed last attempt
// applies the read as unread: a read that failed is never a missing check. A close or merge
// returned by the PR read goes through the ordinary lifecycle handler, including its head/time
// fences, before this row ends. Another head ends the row; that head has a read of its own.
// The fact's event id names the row, so retry after a lost finish applies none twice.
func (r *outbox) checkStartRead(ctx context.Context, row record.OutboxRow, payload record.StallRead) error {
	if r.readPullRequest == nil || r.mergeStateWait == nil {
		return errors.New("check-start read executor has no read of a pull request from GitHub")
	}
	issue, pr, err := issueRecord(ctx, r.pool, r.records, row.Issue)
	if err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "since", payload.Since}
	if issue == nil || !record.InWorkflow(*issue) || pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != payload.Head || pr.Number != payload.Number ||
		!pr.CheckStart.Armed(payload.Head, payload.Since) {
		r.log.Info("outbox check-start read finished: the record no longer holds that open head in the workflow in the life the read was armed for", attributes...)
		return nil
	}
	attempt := row.Attempts + 1
	fact, moved, failed := r.readCheckStart(ctx, *pr)
	attributes = append(attributes, "attempt", attempt)
	switch {
	case moved != "":
		r.log.Info("outbox check-start read finished: GitHub answered "+moved, attributes...)
		return nil
	case failed != nil && attempt < mergeStateLadderReads:
		delay := r.readAgainAfter(failed)
		r.log.Warn("outbox check-start read: the read of GitHub failed; it reads again", append(attributes, "wait", delay, "error", failed)...)
		return wait.Until(r.now().Add(delay), fmt.Sprintf("the check-start read of %s's pull request #%d reads GitHub again in %s, after attempt %d of %d failed: %v",
			row.Issue, payload.Number, delay, attempt, mergeStateLadderReads, failed))
	}
	if failed != nil {
		fact = intake.CheckStartRead{Unread: failed.Error()}
		r.log.Error("outbox check-start read: every attempt failed; the owner is told the checks could not be read", append(attributes, "error", failed)...)
	} else {
		r.log.Info("outbox check-start read", append(attributes, "required", fact.Required, "missing", fact.Missing,
			"runs", len(fact.Checks), "statuses", len(fact.Statuses))...)
	}
	fact.Issue, fact.Number, fact.Head, fact.Since, fact.Recheck = row.Issue, payload.Number, payload.Head, payload.Since, payload.What == record.StallReadCheckRecheck
	fact.RowID = row.ID
	if fact.Recheck {
		fact.RetryAt = r.now().UTC().Add(r.readAgainAfter(nil))
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("check-start-read:%s:%d", row.Issue, row.ID), fact, r.handlers...); err != nil {
		return fmt.Errorf("apply the check-start read of %s's pull request #%d: %w", row.Issue, payload.Number, err)
	}
	return nil
}

// headCheckRun is one check run of a head as GitHub's check-runs list answers it: its id, its name,
// its status and conclusion, when it started and completed, its link, and the App that made it.
type headCheckRun struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
	URL         string `json:"html_url"`
	App         struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

// headStatus is one commit status of a head as GitHub's statuses list answers it, newest first: its
// context, its state and GitHub's created_at.
type headStatus struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
}

// runFailed says whether a check run of status and conclusion failed, by the listener's rule for a
// failing run (packages/envoy/internal/cistore's classify), which its progress and settlement name
// failures by: a completed run whose conclusion is failure, timed_out, action_required,
// startup_failure, stale, or a word GitHub adds later, and no run that has not completed. The
// shared fixture packages/contracts/fixtures/checks-settlement/listener-rules.json holds the two
// rules together (TestARunFailsByTheListenersRule).
func runFailed(status, conclusion string) bool {
	if status != "completed" {
		return false
	}
	switch conclusion {
	case "cancelled", "skipped", "neutral", "success", "":
		return false
	}
	return true
}

// readCheckStart is checkStartRead's read of GitHub, as the fact it applies without the row's
// identity: the contexts the base requires, those no run or status of the head names (each with the
// App it is held to and the runs of its name the read saw, all of another App), and what the read
// found of each run and status (headObservations); a non-empty moved where GitHub answered the pull
// request closed or at another head; and the error of a read that failed.
func (r *outbox) readCheckStart(ctx context.Context, pr record.PullRequest) (fact intake.CheckStartRead, moved string, failed error) {
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, err := r.readPullRequest(bounded, pr)
	cancel()
	if err != nil {
		return fact, "", err
	}
	if pull.State == "closed" || pull.Merged {
		if !lifecycleKnown(pull) {
			return fact, "", errors.New("the closed pull request has no lifecycle clock or head")
		}
		w := workflowRuntime{pool: r.pool, records: r.records, handlers: r.handlers}
		if err := w.applyLifecycleRead(ctx, pr, pull); err != nil {
			return fact, "", err
		}
		return fact, "a closed or merged pull request whose lifecycle was applied", nil
	}
	if pull.State != "open" || pull.Head.SHA != pr.HeadSHA {
		return fact, fmt.Sprintf("the pull request %s at %s", pull.State, pull.Head.SHA), nil
	}
	checks, unread := requiredChecks(ctx, github, pr.Base)
	if unread != "" {
		return fact, "", errors.New(unread)
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	runs, err := githubrest.GetListPages[headCheckRun](read, github, "/commits/"+pr.HeadSHA+"/check-runs", "check_runs")
	cancel()
	if err != nil {
		return fact, "", err
	}
	read, cancel = context.WithTimeout(ctx, issueRead)
	statuses, err := githubrest.GetPages[headStatus](read, github, "/commits/"+pr.HeadSHA+"/statuses")
	cancel()
	if err != nil {
		return fact, "", err
	}
	for _, check := range checks {
		fact.Required = append(fact.Required, check.context)
		started := slices.ContainsFunc(runs, func(run headCheckRun) bool {
			return run.Name == check.context && (check.app == 0 || run.App.ID == check.app)
		}) || (check.app == 0 && slices.ContainsFunc(statuses, func(status headStatus) bool { return status.Context == check.context }))
		if started {
			continue
		}
		absent := intake.MissingCheck{Context: check.context, App: check.app}
		for _, run := range runs {
			if run.Name == check.context {
				absent.Runs = append(absent.Runs, run.ID)
			}
		}
		fact.Missing = append(fact.Missing, absent)
	}
	fact.Required = slices.Compact(fact.Required)
	fact.Checks, fact.Statuses = headObservations(runs, statuses, r.reviewAppID)
	return fact, "", nil
}

// headObservations is what a read of a head's check runs and commit statuses observed of each, as
// the listener's progress names them (packages/contracts/README.md, "CI check progress"): the run of
// each name with the highest id, observed at its completion or else its start, failed by the
// listener's rule (runFailed), and the newest status of each context in success, failure or error,
// failed in failure or error, in name and context order. A tester or architect run is a verdict the
// listener counts only from the review App, so the read takes a run of either name only from
// reviewApp, the review App's id the daemon is configured with, and none where that is zero.
func headObservations(runs []headCheckRun, statuses []headStatus, reviewApp int64) ([]intake.ProgressCheck, []intake.ProgressStatus) {
	newest := map[string]headCheckRun{}
	for _, run := range runs {
		if run.Name == "" || ((run.Name == "tester" || run.Name == "architect") && (reviewApp == 0 || run.App.ID != reviewApp)) {
			continue
		}
		if kept, ok := newest[run.Name]; !ok || run.ID > kept.ID {
			newest[run.Name] = run
		}
	}
	checks := make([]intake.ProgressCheck, 0, len(newest))
	for _, name := range slices.Sorted(maps.Keys(newest)) {
		run := newest[name]
		observed := run.StartedAt
		if run.Status == "completed" && run.CompletedAt != "" {
			observed = run.CompletedAt
		}
		at, _ := time.Parse(time.RFC3339, observed)
		checks = append(checks, intake.ProgressCheck{Name: name, ID: run.ID, Status: run.Status, Conclusion: run.Conclusion,
			ObservedAt: at.UTC(), URL: run.URL, Failed: runFailed(run.Status, run.Conclusion)})
	}
	latest := map[string]intake.ProgressStatus{}
	for _, status := range statuses {
		if status.Context == "" || (status.State != "success" && status.State != "failure" && status.State != "error") {
			continue
		}
		created, _ := time.Parse(time.RFC3339, status.CreatedAt)
		if kept, ok := latest[status.Context]; ok && !created.After(kept.CreatedAt) {
			continue
		}
		latest[status.Context] = intake.ProgressStatus{Context: status.Context, State: status.State, CreatedAt: created.UTC(),
			Failed: status.State != "success"}
	}
	reported := make([]intake.ProgressStatus, 0, len(latest))
	for _, context := range slices.Sorted(maps.Keys(latest)) {
		reported = append(reported, latest[context])
	}
	return checks, reported
}

// requiredChecks reads the checks base requires, as baseRules reads them, with the App each is held
// to: a ruleset's integration_id and a classic protection check's app_id. Every page of the rulesets
// is read; a read that failed is unread, never no checks, and GitHub's refusal of rulesets to a plan
// that has none is no rules (unreadRules). The checks are sorted by context, each once per App.
func requiredChecks(ctx context.Context, github githubrest.Client, base string) ([]requiredCheck, string) {
	path := ghbranch.RefPath(base)
	read, cancel := context.WithTimeout(ctx, issueRead)
	rulesets, err := githubrest.GetPages[githubBranchRule](read, github, "/rules/branches/"+path)
	cancel()
	if err != nil {
		rules := unreadRules(err)
		return nil, rules.Unread
	}
	var checks []requiredCheck
	for _, rule := range rulesets {
		if rule.Type != "required_status_checks" {
			continue
		}
		var parameters requiredStatusChecks
		if err := json.Unmarshal(rule.Parameters, &parameters); err != nil {
			return nil, fmt.Sprintf("decode a required_status_checks rule of %s: %v", base, err)
		}
		for _, check := range parameters.RequiredStatusChecks {
			checks = append(checks, requiredCheck{context: check.Context, app: check.IntegrationID})
		}
	}
	var branch githubBranch
	read, cancel = context.WithTimeout(ctx, issueRead)
	err = github.Get(read, "/branches/"+path, &branch)
	cancel()
	if err != nil {
		rules := unreadRules(err)
		return nil, rules.Unread
	}
	if protection := branch.Protection; protection.Enabled && protection.RequiredStatusChecks.EnforcementLevel != "off" {
		for _, context := range protection.RequiredStatusChecks.Contexts {
			checks = append(checks, requiredCheck{context: context})
		}
		for _, check := range protection.RequiredStatusChecks.Checks {
			var app int64
			if check.AppID != nil {
				app = *check.AppID
			}
			checks = append(checks, requiredCheck{context: check.Context, app: app})
		}
	}
	slices.SortFunc(checks, func(a, b requiredCheck) int {
		if a.context != b.context {
			if a.context < b.context {
				return -1
			}
			return 1
		}
		return int(a.app - b.app)
	})
	return slices.Compact(checks), ""
}
