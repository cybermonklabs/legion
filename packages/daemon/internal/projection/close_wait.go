package projection

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func closeWaitView(issue record.Issue) (*api.CloseWaitView, []record.IndependentPassRequirement, error) {
	at := record.StandsAt(issue)
	verifying := at == phase.Verifying
	if len(issue.CloseWait) == 0 || !verifying && !record.AcceptedPhase(at) {
		return nil, nil, nil
	}
	var stored record.StoredWait
	if err := json.Unmarshal(issue.CloseWait, &stored); err != nil {
		return nil, nil, fmt.Errorf("read the stored wait of %s: %w", issue.Key, err)
	}
	if !verifying && len(stored.Defects) == 0 {
		return nil, nil, nil
	}
	view := &api.CloseWaitView{NextChanges: issue.NextChanges}
	if since := issue.CloseWaitSince; since != nil {
		at := since.UTC()
		view.Since = &at
	}
	if n := len(stored.Defects); n > 0 {
		view.Defects = make([]api.CloseWaitDefectView, n)
		for i, defect := range stored.Defects {
			view.Defects[i] = api.CloseWaitDefectView{ID: strconv.FormatInt(defect.ID, 10), Kind: string(defect.Kind),
				Role: string(defect.Role), Text: defect.Text, Head: defect.Head, Check: defect.Check, Since: defect.Since}
		}
	}
	if !verifying {
		return view, nil, nil
	}
	view.Beneath = closeWaitIssues(stored.Beneath)
	view.OpenChildren = closeWaitIssues(stored.OpenChildren)
	if n := len(stored.PullRequests); n > 0 {
		view.PullRequests = make([]api.CloseWaitPullRequestView, n)
		for i, held := range stored.PullRequests {
			view.PullRequests[i] = api.CloseWaitPullRequestView{Repo: held.Repo, Number: held.Number, Hold: string(held.Hold), Since: held.Since}
		}
	}
	if n := len(stored.InFlight); n > 0 {
		view.InFlight = make([]api.CloseWaitHeadView, n)
		for i, pending := range stored.InFlight {
			view.InFlight[i] = api.CloseWaitHeadView{Task: pending.Task, Head: pending.Head, Since: pending.Since}
		}
	}
	n := len(stored.Checks)
	if stored.Unlisted != nil {
		n += len(stored.Unlisted.Checks)
	}
	if n > 0 {
		view.Checks = make([]api.CloseWaitCheckView, 0, n)
		for _, check := range stored.Checks {
			view.Checks = append(view.Checks, api.CloseWaitCheckView{ID: check.ID, When: check.When, Answer: check.Answer, Reason: check.Reason, Since: check.Since})
		}
		if unlisted := stored.Unlisted; unlisted != nil {
			for _, id := range unlisted.Checks {
				view.Checks = append(view.Checks, api.CloseWaitCheckView{ID: id, Reason: "Dispatch did not list this approved check", Since: unlisted.Since})
			}
		}
	}
	if production := stored.Production; production != nil {
		v := closeWaitProduction(*production)
		view.Production = &v
	}
	for _, production := range stored.ProductionChecks {
		v := closeWaitProduction(production)
		v.OpenedAt = production.OpenedAt
		view.ProductionChecks = append(view.ProductionChecks, v)
	}
	if unapproved := stored.Unapproved; unapproved != nil {
		view.Unapproved = &api.CloseWaitUnapprovedView{Checks: unapproved.Checks, Since: unapproved.Since}
	}
	if unread := stored.Unread; unread != nil {
		view.Unread = &api.CloseWaitUnreadView{Cause: unread.Cause, Since: unread.Since}
	}
	var owed []record.IndependentPassRequirement
	for _, task := range stored.IndependentPassesOwed {
		owed = append(owed, record.IndependentPassRequirement{Task: task, Head: stored.IndependentPassHeads[task]})
	}
	return view, owed, nil
}

func closeWaitProduction(production record.WaitProduction) api.CloseWaitProductionView {
	return api.CloseWaitProductionView{State: production.State, Generation: production.Generation, Merge: production.MergeSHA,
		Outcome: string(production.Outcome), NextLookAt: production.NextLookAt, Since: production.Since}
}

func closeWaitIssues(issues []record.WaitIssue) []api.CloseWaitIssueView {
	if len(issues) == 0 {
		return nil
	}
	views := make([]api.CloseWaitIssueView, len(issues))
	for i, waiting := range issues {
		views[i] = api.CloseWaitIssueView{Key: waiting.Key, Status: waiting.Status, Since: waiting.Since}
	}
	return views
}

const nextCloseReadReason = "It waits in verifying for the next read of its checks."

func closeWaitReasonWithPasses(wait *api.CloseWaitView, owed []record.IndependentPassRequirement) string {
	reason := closeWaitReason(wait)
	if len(owed) == 0 {
		return reason
	}
	names := make([]string, 0, len(owed))
	for _, item := range owed {
		name := item.Task
		if item.Head != "" {
			name += " at head " + item.Head
		}
		names = append(names, name)
	}
	passes := "a current independent pass for task " + names[0]
	if len(names) > 1 {
		passes = "a current independent pass for each of the tasks " + englishIssues(names)
	}
	if reason == nextCloseReadReason {
		return closeWaitPrefix + passes + "."
	}
	return reason + " It also needs " + passes + "."
}

func closeWaitReason(wait *api.CloseWaitView) string {
	switch {
	case wait == nil:
		return nextCloseReadReason
	case wait.Unread != nil:
		return closeWaitItem("a read of its checks that counts", ": ", wait.Unread.Cause)
	case wait.Unapproved != nil:
		return closeWaitItem("a person's approval of its Verification document", ", since these checks changed: ", strings.Join(wait.Unapproved.Checks, ", "))
	case len(wait.Checks) > 0:
		check := wait.Checks[0]
		if check.Answer == "" {
			return closeWaitItem(fmt.Sprintf("check %s, which has no answer yet", check.ID), ": ", check.Reason)
		}
		answer := check.Answer
		if check.Reason != "" {
			answer += ", " + check.Reason
		}
		return closeWaitItem(fmt.Sprintf("check %s, which Dispatch answers", check.ID), " ", answer)
	case wait.Production != nil:
		return closeWaitItem(fmt.Sprintf("its production check of generation %d", wait.Production.Generation), ", which is ", wait.Production.State)
	case len(wait.Beneath) > 0:
		return closeWaitItem(fmt.Sprintf("%s beneath it", wait.Beneath[0].Key), ", which is ", wait.Beneath[0].Status)
	case len(wait.OpenChildren) > 0:
		return closeWaitItem(fmt.Sprintf("its open child %s", wait.OpenChildren[0].Key), ", which is ", wait.OpenChildren[0].Status)
	case len(wait.PullRequests) > 0:
		held := wait.PullRequests[0]
		return closeWaitItem(fmt.Sprintf("its pull request %s#%d", held.Repo, held.Number), ", which is ", held.Hold)
	case len(wait.InFlight) > 0:
		pending := wait.InFlight[0]
		return closeWaitItem(fmt.Sprintf("head %s", pending.Head), ", which ", "an open pull request of this issue still holds")
	case len(wait.Defects) > 0:
		defect := wait.Defects[0]
		if defect.Role == "" {
			return closeWaitPrefix + fmt.Sprintf("defect %s, which its next change carries.", defect.ID)
		}
		return closeWaitPrefix + fmt.Sprintf("defect %s, which the %s reported and its next change carries.", defect.ID, defect.Role)
	}
	return nextCloseReadReason
}

const closeWaitPrefix = "It waits in verifying, and its close waits for "

func closeWaitItem(subject, connector, value string) string {
	if value == "" {
		return closeWaitPrefix + subject + "."
	}
	return closeWaitPrefix + subject + connector + strings.TrimSuffix(value, ".") + "."
}
