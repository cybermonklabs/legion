package windowfeed

import (
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// factFields separates facts whose collection and failures can be independent.
var factFields = map[string]string{
	"draft_course":                   window.FactDraft,
	"head_ref":                       window.FactHead,
	"base_ref_course":                window.FactBase,
	"stack_course":                   window.FactStack,
	"required_check_context_results": window.FactChecks,
	"workflow_status_course":         window.FactStatuses,
	"required_check_contexts_course": window.FactRequiredChecks,
	"reviewer_permission":            window.FactReviewerPermission,
}

func repositoryMissing(r *window.Repository, at time.Time, reads, linked bool) []Missing {
	out := unsupported(reads)
	return slices.DeleteFunc(out, func(m Missing) bool {
		if kind := factFields[m.Field]; kind != "" {
			return r.RecordedAt(kind, at)
		}
		return m.Field == "other_project_attribution_rank" && linked
	})
}

func linkedIssues(r *window.Repository) bool {
	return slices.ContainsFunc(r.PullRequests, func(p window.PullRequest) bool { return p.LinkedIssue != "" })
}

func unreadMissing(span window.UnreadSpan) Missing {
	return Missing{Field: "unread:" + span.Kind + ":" + span.Subject,
		Reason: strings.TrimSpace(span.Kind+" "+span.Subject) + ": " + span.Why}
}

// spansOf yields the places in r.UnreadSpans of the spans of subject and of the spans of every
// subject, in recorded order: the spans window.Repository.UnreadAt tests for subject.
func (x *viewIndex) spansOf(subject string) iter.Seq[int] {
	return func(yield func(int) bool) {
		own, all := x.spans[subject], x.spans[""]
		if subject == "" {
			own = nil
		}
		for len(own) > 0 || len(all) > 0 {
			var j int
			if len(all) == 0 || len(own) > 0 && own[0] < all[0] {
				j, own = own[0], own[1:]
			} else {
				j, all = all[0], all[1:]
			}
			if !yield(j) {
				return
			}
		}
	}
}

// unreadAt is r.UnreadAt(kind, subject, at), read through the index of r's spans.
func (x *viewIndex) unreadAt(r *window.Repository, kind, subject string, at time.Time) bool {
	for j := range x.spansOf(subject) {
		if span := &r.UnreadSpans[j]; span.Kind == kind && span.Covers(at) {
			return true
		}
	}
	return false
}

// permissionAt is r.PermissionAt(login, at), read through the index of r's spans.
func (x *viewIndex) permissionAt(r *window.Repository, login string, at time.Time) (string, bool) {
	if x.unreadAt(r, window.FactReviewerPermission, login, at) {
		return "", false
	}
	for _, j := range x.permissions[login] {
		if span := &r.Permissions[j]; !at.Before(span.From) && at.Before(span.To) {
			return span.Level, true
		}
	}
	return "", false
}

// projectRecorded never interprets a successful empty read as an absent read.
// Generic missing entries control the corresponding input; named span entries
// retain the source's reason without widening a subject's failure to its peers.
func projectRecorded(out *PullRequest, p *window.PullRequest, r *window.Repository, index *viewIndex, at time.Time) {
	subject := fmt.Sprintf("#%d", p.Number)
	read := func(kind string) bool { return r.RecordedAt(kind, at) && !index.unreadAt(r, kind, subject, at) }
	missing := func(field, why string) { out.Missing = append(out.Missing, Missing{field, why}) }
	if r.RecordedAt(window.FactDraft, at) {
		if draft, held := p.DraftAt(at); held && read(window.FactDraft) {
			out.Draft = &draft
		} else {
			missing("draft_course", "the pull request's draft state was not read at this moment")
		}
	}
	if r.RecordedAt(window.FactHead, at) {
		if read(window.FactHead) {
			out.HeadRef = p.HeadRef
		} else {
			out.HeadSHA = ""
			missing("head_sha", "the pull request's head is inside an unread span")
		}
		if out.HeadRef == "" {
			missing("head_ref", "the pull request's head branch name was not read")
		}
	}
	if r.RecordedAt(window.FactBase, at) {
		if name, held := p.BaseNameAt(at); held && name != "" && read(window.FactBase) {
			out.BaseRef = name
			out.Missing = slices.DeleteFunc(out.Missing, func(m Missing) bool { return m.Field == "base_branch" })
		} else {
			missing("base_ref_course", "the pull request's base branch was not read at this moment")
		}
	}
	if r.RecordedAt(window.FactStack, at) {
		if place, held := p.StackAt(at); held && read(window.FactStack) {
			out.Stack = &StackPlace{Number: place.Number, Trunk: place.Trunk}
			out.StackKnown = place.Number == 0 || place.Trunk != ""
		}
		if !out.StackKnown {
			missing("stack_course", "the pull request's stack membership or trunk was not read at this moment")
		}
	}
	checks, statuses := read(window.FactChecks), read(window.FactStatuses)
	if checks {
		out.CheckRuns = p.CheckRunsAt(out.HeadSHA, at)
	} else if r.RecordedAt(window.FactChecks, at) {
		missing("required_check_context_results", "the head's check runs were not read at this moment")
	}
	if statuses {
		out.Statuses = p.StatusesAt(out.HeadSHA, at)
	} else if r.RecordedAt(window.FactStatuses, at) {
		missing("workflow_status_course", "the head's commit statuses were not read at this moment")
	}
	if checks && statuses && out.HeadSHA != "" {
		out.ChecksHead = out.HeadSHA
		out.Missing = slices.DeleteFunc(out.Missing, func(m Missing) bool { return m.Field == "workflow_observations" })
	}
	if r.RecordedAt(window.FactReviewerPermission, at) {
		out.ReviewsRead = !slices.ContainsFunc(out.Missing, func(m Missing) bool { return m.Field == "review_observations" })
		for _, review := range out.Reviews {
			permission := ReviewPermission{ReviewID: review.ID, Reviewer: review.Actor, At: review.At}
			if r.RecordedAt(window.FactReviewerPermission, review.At) {
				permission.Level, _ = index.permissionAt(r, review.Actor, review.At)
			}
			out.ReviewerPermissions = append(out.ReviewerPermissions, permission)
			if permission.Level == "" {
				// Comments cannot grant or revoke approval. Opinionated reviews can.
				if strings.EqualFold(review.State, "approved") || strings.EqualFold(review.State, "dismissed") {
					missing("reviewer_permission", fmt.Sprintf("review %d by %s at %s has unread permission", review.ID, review.Actor, review.At.Format(time.RFC3339Nano)))
				}
			}
			for j := range index.spansOf(review.Actor) {
				if span := &r.UnreadSpans[j]; span.Kind == window.FactReviewerPermission && span.Covers(review.At) {
					out.Missing = append(out.Missing, unreadMissing(*span))
				}
			}
		}
	}
	for j := range index.spansOf(subject) {
		if span := &r.UnreadSpans[j]; span.Kind != window.FactReviewerPermission && span.Covers(at) {
			out.Missing = append(out.Missing, unreadMissing(*span))
		}
	}
	if index.linked && out.Issue == nil {
		missing("other_project_attribution_rank", "no read linked issue supplies attribution and rank")
	}
}

// recordedMoments extends the index only with times at which a recorded value
// can change. Transitions deliberately remains the replay's merge/read clock.
func recordedMoments(r *window.Repository, add func(time.Time)) {
	for _, fact := range r.RecordedFacts {
		add(fact.From)
		add(fact.To)
	}
	for _, span := range r.UnreadSpans {
		add(span.From)
		add(span.To)
	}
	for _, step := range r.RequiredChecks {
		add(step.From)
	}
	for _, p := range r.PullRequests {
		for _, step := range p.Drafts {
			add(step.At)
		}
		for _, step := range p.Bases {
			add(step.At)
		}
		for _, step := range p.Stacks {
			add(step.At)
		}
		for _, run := range p.CheckRuns {
			add(run.Started)
			add(run.Completed)
		}
		for _, status := range p.Statuses {
			add(status.At)
		}
	}
}
