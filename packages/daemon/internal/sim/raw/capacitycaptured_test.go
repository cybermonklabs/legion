package raw

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
)

const (
	censusRoute      = "/repos/{owner}/{repo}/pulls?state=all&base={branch}&sort=updated&direction=desc&per_page=100"
	inventoryRoute   = "/repos/{owner}/{repo}/pulls?state=all&sort=created&direction=asc&per_page=100"
	allRunsRoute     = "/repos/{owner}/{repo}/actions/runs?created={range}&per_page=100"
	singleRunRoute   = "/repos/{owner}/{repo}/actions/runs/{run_id}"
	jobsRoute        = "/repos/{owner}/{repo}/actions/runs/{run_id}/jobs?filter=all&per_page=100|50|25"
	activityRoute    = "/repos/{owner}/{repo}/activity?ref={ref}&per_page=100|50|25"
	checksRoute      = "/repos/{owner}/{repo}/commits/{sha}/check-runs?filter=all&per_page=100|50|25"
	pullCommitsRoute = "/repos/{owner}/{repo}/pulls/{number}/commits?per_page=100|50|25"
	workflowsRoute   = "/repos/{owner}/{repo}/actions/workflows?per_page=100|50|25"
	permissionRoute  = "/repos/{owner}/{repo}/collaborators/{login}/permission"
	contentsRoute    = "/repos/{owner}/{repo}/contents/{path}?ref={sha}"
	checkoutRoute    = "/repos/{owner}/{repo}/actions/jobs/{job_id}/logs"
)

type capacityShape struct {
	Pages, Count, Classes, Pending, Ran, Skipped, QueuedCancelled int
	FirstID                                                       int64
	Events, Labels, Samples                                       []string
	Attempts                                                      []int
	Kinds                                                         map[string]int
}

func capturedPages(data []byte, read func([]byte) error) (int, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	pages := 0
	for {
		var page json.RawMessage
		err := decoder.Decode(&page)
		if err == io.EOF {
			return pages, nil
		}
		if err != nil {
			return pages, err
		}
		pages++
		if err := read(page); err != nil {
			return pages, err
		}
	}
}

func capacityCapturedRuns(data []byte) (any, error) {
	var shape capacityShape
	classes, events := map[string]bool{}, map[string]bool{}
	pages, err := capturedPages(data, func(page []byte) error {
		_, runs, err := ParseRuns(page)
		if err != nil {
			return err
		}
		shape.Count += len(runs)
		for _, run := range runs {
			if run.Path == "" {
				return fmt.Errorf("run %d lost its workflow path", run.ID)
			}
			classes[run.Path+"#"+run.Event] = true
			events[run.Event] = true
			if run.Status == "pending" {
				shape.Pending++
			}
		}
		return nil
	})
	shape.Pages, shape.Classes, shape.Events = pages, len(classes), slices.Sorted(maps.Keys(events))
	return shape, err
}

func capacityCapturedJobs(data []byte) (any, error) {
	var shape capacityShape
	labels, attempts := map[string]bool{}, map[int]bool{}
	pages, err := capturedPages(data, func(page []byte) error {
		_, jobs, err := ParseJobs(page)
		if err != nil {
			return err
		}
		for _, job := range jobs {
			if shape.Count == 0 {
				shape.FirstID = job.ID
			}
			shape.Count++
			attempts[job.Attempt] = true
			for _, label := range job.Labels {
				labels[label] = true
			}
			if job.Ran() {
				shape.Ran++
			}
			if job.Conclusion != nil && *job.Conclusion == "skipped" {
				shape.Skipped++
			}
			if job.Conclusion != nil && *job.Conclusion == "cancelled" && !job.Ran() {
				shape.QueuedCancelled++
			}
			for _, step := range job.Steps {
				if step.Name == "Hold a failing verdict until this group is the front of the queue" || step.Name == "Wait for the approval-time run's verdict and conclude as it did" {
					shape.Samples = append(shape.Samples, fmt.Sprintf("%d:%d:%s:%s:%s:%s", job.ID, step.Number, step.Name, deref(step.Conclusion), step.Started.Format("2006-01-02T15:04:05Z"), step.Completed.Format("2006-01-02T15:04:05Z")))
				}
			}
		}
		return nil
	})
	shape.Pages, shape.Labels, shape.Attempts = pages, slices.Sorted(maps.Keys(labels)), slices.Sorted(maps.Keys(attempts))
	return shape, err
}

func capacityCapturedActivity(data []byte) (any, error) {
	var shape capacityShape
	kinds := map[string]bool{}
	pages, err := capturedPages(data, func(page []byte) error {
		entries, err := ParseActivity(page)
		if err != nil {
			return err
		}
		shape.Count += len(entries)
		for _, a := range entries {
			kinds[a.Type] = true
		}
		return nil
	})
	shape.Pages, shape.Events = pages, slices.Sorted(maps.Keys(kinds))
	return shape, err
}

func capacityCapturedChecks(data []byte) (any, error) {
	var shape capacityShape
	pages, err := capturedPages(data, func(page []byte) error {
		_, checks, err := ParseCheckRuns(page)
		if err != nil {
			return err
		}
		shape.Count += len(checks)
		for _, c := range checks {
			if c.Name == "CodeQL" || c.Name == "ci-ok" {
				shape.Samples = append(shape.Samples, fmt.Sprintf("%d:%s:%d:%s:%s:%s:%s", c.ID, c.Name, c.App.ID, c.App.Slug, deref(c.Conclusion), c.Started.Format("2006-01-02T15:04:05Z"), c.Completed.Format("2006-01-02T15:04:05Z")))
			}
		}
		return nil
	})
	shape.Pages = pages
	slices.Sort(shape.Samples)
	return shape, err
}

func capacityCapturedTimeline(data []byte) (any, error) {
	shape := capacityShape{Kinds: map[string]int{}}
	pages, err := capturedPages(data, func(page []byte) error {
		events, err := ParseTimeline(page)
		if err != nil {
			return err
		}
		shape.Count += len(events)
		for _, e := range events {
			shape.Kinds[e.Kind]++
		}
		return nil
	})
	shape.Pages = pages
	return shape, err
}

func capturedCapacityRows(t *testing.T) map[string]capturedRow {
	t.Helper()
	ubuntu := []string{"ubuntu-24.04", "ubuntu-24.04-arm"}
	rows := map[string]capturedRow{
		"runs-all-events.json":             {route: allRunsRoute, read: capacityCapturedRuns, want: capacityShape{Pages: 8, Count: 736, Classes: 17, Events: []string{"delete", "merge_group", "pull_request", "pull_request_review", "pull_request_target", "push", "schedule", "workflow_dispatch", "workflow_run"}}},
		"runs-pending.json":                {route: allRunsRoute, read: capacityCapturedRuns, want: capacityShape{Pages: 1, Count: 28, Classes: 7, Pending: 28, Events: []string{"pull_request", "pull_request_target", "push", "workflow_dispatch"}}},
		"runs-oh-my-pi.json":               {route: allRunsRoute, read: capacityCapturedRuns, want: capacityShape{Pages: 1}},
		"runs-oh-my-pi-active.json":        {route: allRunsRoute, read: capacityCapturedRuns, want: capacityShape{Pages: 1, Count: 2, Classes: 2, Events: []string{"push"}}},
		"activity-main.json":               {route: activityRoute, read: capacityCapturedActivity, want: capacityShape{Pages: 51, Count: 5031, Events: []string{"branch_creation", "force_push", "merge_queue_merge", "pr_merge", "push"}}},
		"activity-pr-merge.json":           {route: activityRoute, read: capacityCapturedActivity, want: capacityShape{Pages: 20, Count: 1980, Events: []string{"pr_merge"}}},
		"jobs-legion-47635913693.json":     {route: jobsRoute, read: capacityCapturedJobs, want: capacityShape{Pages: 2, Count: 111, FirstID: 146038939026, Ran: 80, Skipped: 31, Attempts: []int{1}, Labels: ubuntu, Samples: []string{"146055700627:7:Hold a failing verdict until this group is the front of the queue:success:2026-12-06T11:05:02Z:2026-12-06T11:10:06Z"}}},
		"jobs-legion-47635160871.json":     {route: jobsRoute, read: capacityCapturedJobs, want: capacityShape{Pages: 2, Count: 107, FirstID: 146036500479, Ran: 62, Skipped: 32, QueuedCancelled: 13, Attempts: []int{1}, Labels: ubuntu}},
		"jobs-oh-my-pi-47613889484.json":   {route: jobsRoute, read: capacityCapturedJobs, want: capacityShape{Pages: 1, Count: 71, FirstID: 145969513490, Ran: 64, Skipped: 7, Attempts: []int{1}, Labels: []string{"macos-15", "ubuntu-22.04", "ubuntu-24.04", "windows-2025"}}},
		"jobs-large-pr-47635886215.json":   {route: jobsRoute, read: capacityCapturedJobs, want: capacityShape{Pages: 1, Count: 3, FirstID: 146038848647, Skipped: 3, Attempts: []int{1}, Labels: []string{"ubuntu-24.04-arm"}}},
		"jobs-provenance-46195915320.json": {route: jobsRoute, read: capacityCapturedJobs, want: capacityShape{Pages: 1, Count: 3, FirstID: 141136946760, Skipped: 3, Attempts: []int{1}, Labels: []string{"ubuntu-24.04-arm"}}},
		"jobs-checkout-45595123202.json":   {route: jobsRoute, read: capacityCapturedJobs, want: capacityShape{Pages: 1, Count: 1, FirstID: 139139044228, Ran: 1, Attempts: []int{1}, Labels: []string{"ubuntu-24.04-arm"}}},
		"jobs-rerun-47637618811.json":      {route: jobsRoute, read: capacityCapturedJobs, want: capacityShape{Pages: 2, Count: 176, FirstID: 146044336960, Ran: 66, Skipped: 110, Attempts: []int{1, 2}, Labels: ubuntu, Samples: []string{"146060095834:7:Hold a failing verdict until this group is the front of the queue:skipped:2026-12-06T11:24:25Z:2026-12-06T11:24:25Z", "146071381982:7:Hold a failing verdict until this group is the front of the queue:skipped:2026-12-06T12:04:13Z:2026-12-06T12:04:13Z"}}},
		"jobs-large-hold-47679617585.json": {route: jobsRoute, read: capacityCapturedJobs, want: capacityShape{Pages: 1, Count: 85, FirstID: 146177368078, Ran: 43, Skipped: 42, Attempts: []int{1}, Labels: ubuntu, Samples: []string{"146177368442:3:Wait for the approval-time run's verdict and conclude as it did:success:2026-12-06T17:50:58Z:2026-12-06T19:19:18Z", "146205229398:7:Hold a failing verdict until this group is the front of the queue:skipped:2026-12-06T19:18:17Z:2026-12-06T19:18:17Z"}}},
		// Read with GitHub's default filter=latest (CAPTURED.md keeps its command): a sample of
		// the check-runs page the filter=all route returns, read by the same parser.
		"check-runs-codeql.json":      {route: checksRoute, read: capacityCapturedChecks, want: capacityShape{Pages: 1, Count: 65, Samples: []string{"146016644041:ci-ok:15368:github-actions:failure:2026-12-06T08:47:58Z:2026-12-06T08:48:03Z", "146021755420:CodeQL:57789:github-advanced-security:neutral:2026-12-06T08:57:11Z:2026-12-06T08:57:13Z"}}},
		"check-runs-early.json":       {route: checksRoute, read: capacityCapturedChecks, want: capacityShape{Pages: 2, Count: 112, Samples: []string{"146055700627:ci-ok:15368:github-actions:failure:2026-12-06T11:04:57Z:2026-12-06T11:10:08Z"}}},
		"timeline-4910-capacity.json": {route: timelineRoute, read: capacityCapturedTimeline, want: capacityShape{Pages: 2, Count: 81, Kinds: map[string]int{EventAddedToQueue: 2, EventRemovedFromQueue: 2, EventMerged: 1, EventCommitted: 52, EventReviewed: 12, EventLabeled: 5, EventUnlabeled: 5, EventReadyForReview: 1, EventAutomaticBaseChange: 1}}},
		"timeline-6097.json":          {route: timelineRoute, read: capacityCapturedTimeline, want: capacityShape{Pages: 1, Count: 36, Kinds: map[string]int{EventAddedToQueue: 4, EventRemovedFromQueue: 4, EventMerged: 1, EventCommitted: 14, EventReviewed: 11, EventForcePushed: 1, EventBaseChanged: 1}}},
		"timeline-7443-capacity.json": {route: timelineRoute, read: capacityCapturedTimeline, want: capacityShape{Pages: 1, Count: 2, Kinds: map[string]int{EventCommitted: 1, EventConvertToDraft: 1}}},
		"permission.json":             {route: permissionRoute, read: func(data []byte) (any, error) { return ParsePermission(data) }, want: Permission{Permission: "admin", RoleName: "admin", User: CommitAuthor{Login: "person-1", ID: 900000, Type: "User"}}},
		"large-pr-lanes.yaml":         {route: contentsRoute, read: func(data []byte) (any, error) { _, blob := ParseContents(data); return blob, nil }, want: "04b3427cad8a9e0a3a98addc52e9d2d84dcf39f3"},
	}
	rows["pulls-census.json"] = capturedRow{route: censusRoute, read: func(data []byte) (any, error) {
		shape := capacityShape{}
		states := map[string]bool{}
		pages, err := capturedPages(data, func(page []byte) error {
			pulls, err := ParsePulls(page)
			if err != nil {
				return err
			}
			shape.Count += len(pulls)
			for _, p := range pulls {
				state := p.State
				if !p.Merged.IsZero() {
					state = "merged"
				}
				states[state] = true
				if p.Updated.IsZero() {
					return fmt.Errorf("pull %d lost updated_at", p.Number)
				}
			}
			return nil
		})
		shape.Pages, shape.Events = pages, slices.Sorted(maps.Keys(states))
		return shape, err
	}, want: capacityShape{Pages: 1, Count: 100, Events: []string{"closed", "merged", "open"}}}
	rows["pulls-inventory.json"] = capturedRow{route: inventoryRoute, read: rows["pulls-census.json"].read,
		want: capacityShape{Pages: 2, Count: 182, Events: []string{"closed", "merged", "open"}}}
	rows["commits-1230-unlinked.json"] = capturedRow{route: pullCommitsRoute, read: func(data []byte) (any, error) {
		shape := capacityShape{}
		pages, err := capturedPages(data, func(page []byte) error {
			commits, err := ParsePullCommits(page)
			if err != nil {
				return err
			}
			shape.Count += len(commits)
			for _, c := range commits {
				if c.Author != nil {
					shape.Ran++
				}
				verified := "unknown"
				if c.Commit.Verification.Verified != nil {
					verified = fmt.Sprintf("%t", *c.Commit.Verification.Verified)
				}
				shape.Samples = append(shape.Samples, c.SHA+":"+c.Commit.Verification.Reason+":"+verified)
			}
			return nil
		})
		shape.Pages = pages
		return shape, err
	}, want: capacityShape{Pages: 1, Count: 1, Samples: []string{"0691b2534ac14b7e969b613d83b1788c93589cb8:no_user:false"}}}
	rows["timeline-openssl-8479-dismissed.json"] = capturedRow{route: timelineRoute, read: func(data []byte) (any, error) {
		value, err := capacityCapturedTimeline(data)
		if err != nil {
			return nil, err
		}
		shape := value.(capacityShape)
		_, err = capturedPages(data, func(page []byte) error {
			events, err := ParseTimeline(page)
			if err != nil {
				return err
			}
			for _, e := range events {
				if e.Kind == EventReviewDismissed {
					shape.Samples = append(shape.Samples, fmt.Sprintf("%d:%d:%s:%s:%s", e.ID, e.ReviewID, e.State, e.ActorType, e.At.Format("2006-01-02T15:04:05Z")))
				}
			}
			return nil
		})
		return shape, err
	}, want: capacityShape{Pages: 1, Count: 8, Kinds: map[string]int{EventCommitted: 2, EventForcePushed: 1, EventLabeled: 1, EventReviewDismissed: 1, EventReviewed: 3},
		Samples: []string{"2203006110:214425837:approved:User:2019-03-14T10:59:40Z"}}}
	rows["commits-6097.json"] = capturedRow{route: pullCommitsRoute, read: func(data []byte) (any, error) {
		shape := capacityShape{}
		pages, err := capturedPages(data, func(page []byte) error {
			commits, err := ParsePullCommits(page)
			if err != nil {
				return err
			}
			shape.Count += len(commits)
			for _, c := range commits {
				if c.Author != nil {
					shape.Ran++
				}
			}
			return nil
		})
		shape.Pages = pages
		return shape, err
	}, want: capacityShape{Pages: 1, Count: 14, Ran: 14}}
	rows["workflows.json"] = capturedRow{route: workflowsRoute, read: func(data []byte) (any, error) {
		shape := capacityShape{}
		pages, err := capturedPages(data, func(page []byte) error { _, ws, err := ParseWorkflows(page); shape.Count += len(ws); return err })
		shape.Pages = pages
		return shape, err
	}, want: capacityShape{Pages: 3, Count: 263}}
	for name, want := range map[string]capacityShape{
		"run-46195915320.json": {Count: 45, FirstID: 46195915320, Events: []string{"pull_request_review"}, Samples: []string{".github/workflows/large-pr-lanes.yaml", "0fd24ce05888c56880b4d8dcf5f25f0d73135e49"}},
		"run-45595123202.json": {FirstID: 45595123202, Events: []string{"pull_request"}, Samples: []string{".github/workflows/codeql.yaml", "401e2f65ae03bb8b81699780f76b0f67efc68834"}},
	} {
		rows[name] = capturedRow{route: singleRunRoute, read: func(data []byte) (any, error) {
			r, err := ParseRun(data)
			return capacityShape{FirstID: r.ID, Count: len(r.ReferencedWorkflows), Events: []string{r.Event}, Samples: []string{r.Path, r.HeadSHA}}, err
		}, want: want}
	}
	rows["run-oh-my-pi-47613889484.json"] = capturedRow{route: singleRunRoute, read: func(data []byte) (any, error) {
		r, err := ParseRun(data)
		return capacityShape{FirstID: r.ID, Count: len(r.ReferencedWorkflows), Events: []string{r.Event}, Samples: []string{r.Path}}, err
	}, want: capacityShape{FirstID: 47613889484, Count: 4, Events: []string{"push"}, Samples: []string{".github/workflows/sami-checks.yml"}}}
	rows["checkout-139139044228.json"] = capturedRow{route: checkoutRoute, read: func(data []byte) (any, error) {
		log, err := ParseCheckoutLog(data)
		return capacityShape{FirstID: log.JobID, Count: len(log.Lines), Samples: []string{log.Digest}}, err
	}, want: capacityShape{FirstID: 139139044228, Count: 3, Samples: []string{"f0c44ff808ee61f863fbb6d13ced2931499946706d5d315b9b123fe9e7507a61"}}}
	rows["jobs-reported-44994579769.json"] = capturedRow{route: jobsRoute, read: capacityCapturedJobs,
		want: capacityShape{Pages: 1, Count: 80, FirstID: 137122732040, Ran: 34, Skipped: 23, Attempts: []int{1}, Labels: []string{"ubuntu-24.04", "ubuntu-24.04-arm"}}}
	rows["check-runs-reported-44994579769.json"] = capturedRow{route: checksRoute, read: func(data []byte) (any, error) {
		shape := capacityShape{}
		pages, err := capturedPages(data, func(page []byte) error {
			_, checks, err := ParseCheckRuns(page)
			if err != nil {
				return err
			}
			shape.Count += len(checks)
			for _, check := range checks {
				if check.ID != 137122973497 && check.ID != 137127486246 {
					continue
				}
				if check.ExternalID == nil {
					return fmt.Errorf("check %d lost its external_id", check.ID)
				}
				identity := *check.ExternalID
				if !strings.HasPrefix(identity, "ci-ok-post:") {
					identity = "job-check"
				}
				shape.Samples = append(shape.Samples, fmt.Sprintf("%d:%s:%s:%s", check.ID, identity, check.Started.Format("2006-01-02T15:04:05Z"), check.Completed.Format("2006-01-02T15:04:05Z")))
			}
			return nil
		})
		shape.Pages = pages
		return shape, err
	}, want: capacityShape{Pages: 1, Count: 80, Samples: []string{
		"137127486246:job-check:2026-11-22T07:00:39Z:2026-11-22T07:00:51Z",
		"137122973497:ci-ok-post:44994579769:2026-11-22T06:38:51Z:2026-11-22T06:38:51Z",
	}}}
	return rows
}

func extendCapturedTimelineFacts(t *testing.T, rows map[string]capturedRow) {
	t.Helper()
	type fact struct {
		kind  string
		id    int64
		stamp string
	}
	facts := map[string][]fact{
		"timeline-4922.json": {{EventLabeled, 36893745451, "2026-11-22T00:17:59Z"}, {EventUnlabeled, 36893765565, "2026-11-22T00:18:26Z"}, {EventLabeled, 36896448759, "2026-11-22T01:25:14Z"}, {EventUnlabeled, 37622492948, "2026-11-29T16:57:11Z"}},
		"timeline-4910.json": {{EventReadyForReview, 36892363842, "2026-11-21T23:47:14Z"}, {EventLabeled, 36892365876, "2026-11-21T23:47:17Z"}, {EventUnlabeled, 36894531772, "2026-11-22T00:36:38Z"}, {EventLabeled, 36902096153, "2026-11-22T03:36:18Z"}, {EventUnlabeled, 36902110998, "2026-11-22T03:36:40Z"}, {EventAutomaticBaseChange, 36927414831, "2026-11-22T14:12:04Z"}, {EventLabeled, 36928773263, "2026-11-22T14:40:04Z"}, {EventUnlabeled, 36929663746, "2026-11-22T14:57:54Z"}, {EventLabeled, 36931855603, "2026-11-22T15:43:38Z"}, {EventUnlabeled, 36932727599, "2026-11-22T16:00:39Z"}, {EventLabeled, 36938820141, "2026-11-22T18:06:08Z"}, {EventUnlabeled, 36940076142, "2026-11-22T18:32:01Z"}},
		"timeline-6469.json": {{EventLabeled, 37700710921, "2026-11-30T13:08:03Z"}},
	}
	for name, extra := range facts {
		key := "github/" + name
		row := rows[key]
		want := row.want.(timelineReading)
		for _, f := range extra {
			e := TimelineEvent{Kind: f.kind, ID: f.id, At: at(t, f.stamp), Actor: "neutralized", ActorType: "neutralized"}
			if f.kind == EventLabeled || f.kind == EventUnlabeled {
				e.Label = "neutralized"
			}
			want.others = append(want.others, e)
		}
		slices.SortStableFunc(want.others, func(a, b TimelineEvent) int { return a.At.Compare(b.At) })
		row.want = want
		rows[key] = row
	}
}
