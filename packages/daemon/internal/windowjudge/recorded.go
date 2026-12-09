package windowjudge

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/sim/windowfeed"
)

// pullCourse follows a pull's reached work clock, not the repository clock.
func pullCourse(field string) bool {
	switch field {
	case "draft_course", "head_ref", "base_ref_course", "stack_course", "reviewer_permission",
		"required_check_context_results", "workflow_status_course":
		return true
	}
	return false
}

// snapshotFacts adapts only supplied facts. Run-owned heads, queue places and
// issue reads are assigned by snapshot, not inferred from these observations.
func snapshotFacts(p *windowfeed.PullRequest) bridge.PullRequest {
	out := bridge.PullRequest{HeadRef: p.HeadRef, ChecksHead: p.ChecksHead, StackKnown: p.StackKnown}
	if p.Draft != nil {
		out.Draft = *p.Draft
	}
	if p.StackKnown && p.Stack != nil && p.Stack.Number != 0 {
		out.Stack = &bridge.StackPlace{Number: p.Stack.Number, Trunk: p.Stack.Trunk}
	}
	if p.ChecksHead != "" {
		out.FailedChecks, out.PassedChecks, out.RunningChecks = recordedChecks(p.CheckRuns, p.Statuses)
	}
	if p.ReviewsRead {
		var unread bool
		out.Approvals, out.ApprovalReads, out.FirstApproved, unread = recordedApprovals(p)
		if unread {
			out.Unread = []string{bridge.UnreadReviews}
		}
	}
	return out
}

// recordedApprovals mirrors the live loader's latest opinions, complete writer
// approval history, and immutable first-approved boundary. Permissions here are
// historical levels at submission, rather than the live read's current grant.
func recordedApprovals(p *windowfeed.PullRequest) (standing, history []bridge.Approval, first string, unread bool) {
	history = []bridge.Approval{}
	latest := make(map[string]window.Review)
	levels := make(map[int64]string, len(p.ReviewerPermissions))
	for _, permission := range p.ReviewerPermissions {
		levels[permission.ReviewID] = permission.Level
	}
	var earliest *window.Review
	historyRead := true
	for i := range p.Reviews {
		review := &p.Reviews[i]
		approved := strings.EqualFold(review.State, "APPROVED")
		dismissed := strings.EqualFold(review.State, "DISMISSED")
		if !approved && !dismissed && !strings.EqualFold(review.State, "CHANGES_REQUESTED") {
			continue
		}
		if review.Actor == "" || review.Head == "" || review.ID == 0 || review.At.IsZero() {
			continue // GitHub's nullable author, commit, id or time makes this no opinion.
		}
		login := strings.TrimSuffix(strings.ToLower(review.Actor), "[bot]")
		if old, held := latest[login]; !held || cmp.Or(review.At.Compare(old.At), cmp.Compare(review.ID, old.ID)) > 0 {
			latest[login] = *review
		}
		if dismissed {
			// An old dismissed review with no prior state cannot date the first approval.
			historyRead = false
		}
		if !approved {
			continue
		}
		if earliest == nil || cmp.Or(review.At.Compare(earliest.At), cmp.Compare(review.ID, earliest.ID)) < 0 {
			earliest = review
		}
		level := levels[review.ID]
		if level == "" {
			historyRead = false
		}
		if review.Dismissed.IsZero() && writer(level) {
			history = append(history, bridge.Approval{Reviewer: review.Actor, Commit: review.Head, ReviewID: review.ID})
		}
	}
	for _, login := range slices.Sorted(maps.Keys(latest)) {
		review := latest[login]
		if strings.EqualFold(review.State, "APPROVED") && review.Dismissed.IsZero() {
			if levels[review.ID] == "" {
				unread = true
			} else if writer(levels[review.ID]) {
				standing = append(standing, bridge.Approval{Reviewer: review.Actor, Commit: review.Head, ReviewID: review.ID, At: review.At})
			}
		}
	}
	if !historyRead {
		return standing, nil, "", unread
	}
	if earliest != nil {
		first = earliest.Head
	}
	// Both lists came from one immutable review slice; unlike a live paged read,
	// this history cannot race a newer standing approval.
	return standing, history, first, unread
}

func writer(level string) bool {
	return level == "write" || level == "maintain" || level == "admin"
}

// recordedChecks selects the newest reached attempt by id and each context's
// newest reached status by creation time, as the live reduced CI view does.
// A name passes only when every source passes; failure wins over running.
func recordedChecks(runs []window.HeadCheckRun, statuses []window.HeadStatus) (failed, passed, running []string) {
	newest := make(map[string]window.HeadCheckRun)
	for _, run := range runs {
		if old, held := newest[run.Name]; !held || run.ID >= old.ID {
			newest[run.Name] = run
		}
	}
	contexts := make(map[string]window.HeadStatus)
	for _, status := range statuses {
		if old, held := contexts[status.Context]; !held || !status.At.Before(old.At) {
			contexts[status.Context] = status
		}
	}
	type result struct{ failed, notPassed, running bool }
	results := make(map[string]result, len(newest)+len(contexts))
	note := func(name string, fail, pass, active bool) {
		r := results[name]
		r.failed, r.notPassed, r.running = r.failed || fail, r.notPassed || !pass, r.running || active
		results[name] = r
	}
	for _, run := range newest {
		pass := run.Conclusion == "success" || run.Conclusion == "neutral" || run.Conclusion == "skipped"
		// The listener classifies unknown completed conclusions as failed too.
		fail := run.Status == "completed" && run.Conclusion != "" && !pass
		note(run.Name, fail, pass, run.Conclusion == "")
	}
	for _, status := range contexts {
		note(status.Context, status.State == "failure" || status.State == "error", status.State == "success", status.State == "pending")
	}
	for _, name := range slices.Sorted(maps.Keys(results)) {
		switch r := results[name]; {
		case r.failed:
			failed = append(failed, name)
		case r.running:
			running = append(running, name)
		case !r.notPassed:
			passed = append(passed, name)
		}
	}
	return failed, passed, running
}
