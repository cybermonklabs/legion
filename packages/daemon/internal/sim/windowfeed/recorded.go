package windowfeed

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// factFields separates facts whose collection and failures can be independent.
var factFields = map[string]string{
	"draft_course":                   "draft",
	"head_ref":                       "head",
	"base_ref_course":                "base",
	"stack_course":                   "stack",
	"required_check_context_results": "checks",
	"workflow_status_course":         "statuses",
	"required_check_contexts_course": "required-checks",
	"reviewer_permission":            "reviewer-permission",
}

func repositoryMissing(r *window.Repository, at time.Time, reads bool) []Missing {
	out := unsupported(reads)
	return slices.DeleteFunc(out, func(m Missing) bool {
		if kind := factFields[m.Field]; kind != "" {
			return r.RecordedAt(kind, at)
		}
		return m.Field == "other_project_attribution_rank" && linkedIssues(r)
	})
}

func linkedIssues(r *window.Repository) bool {
	return slices.ContainsFunc(r.PullRequests, func(p window.PullRequest) bool { return p.LinkedIssue != "" })
}

func spanAt(span window.UnreadSpan, at time.Time) bool {
	return (span.From.IsZero() || !at.Before(span.From)) && (span.To.IsZero() || at.Before(span.To))
}

func unreadMissing(span window.UnreadSpan) Missing {
	return Missing{Field: "unread:" + span.Kind + ":" + span.Subject,
		Reason: strings.TrimSpace(span.Kind+" "+span.Subject) + ": " + span.Why}
}

// projectRecorded never interprets a successful empty read as an absent read.
// Generic missing entries control the corresponding input; named span entries
// retain the source's reason without widening a subject's failure to its peers.
func projectRecorded(out *PullRequest, p *window.PullRequest, r *window.Repository, at time.Time, links bool) {
	subject := fmt.Sprintf("#%d", p.Number)
	read := func(kind string) bool { return r.RecordedAt(kind, at) && !r.UnreadAt(kind, subject, at) }
	missing := func(field, why string) { out.Missing = append(out.Missing, Missing{field, why}) }
	if r.RecordedAt("draft", at) {
		if draft, held := p.DraftAt(at); held && read("draft") {
			out.Draft = &draft
		} else {
			missing("draft_course", "the pull request's draft state was not read at this moment")
		}
	}
	if r.RecordedAt("head", at) {
		if read("head") {
			out.HeadRef = p.HeadRef
		} else {
			out.HeadSHA = ""
			missing("head_sha", "the pull request's head is inside an unread span")
		}
		if out.HeadRef == "" {
			missing("head_ref", "the pull request's head branch name was not read")
		}
	}
	if r.RecordedAt("base", at) {
		if name, held := p.BaseNameAt(at); held && name != "" && read("base") {
			out.BaseRef = name
			out.Missing = slices.DeleteFunc(out.Missing, func(m Missing) bool { return m.Field == "base_branch" })
		} else {
			missing("base_ref_course", "the pull request's base branch was not read at this moment")
		}
	}
	if r.RecordedAt("stack", at) {
		if place, held := p.StackAt(at); held && read("stack") {
			out.Stack = &StackPlace{Number: place.Number, Trunk: place.Trunk}
			out.StackKnown = place.Number == 0 || place.Trunk != ""
		}
		if !out.StackKnown {
			missing("stack_course", "the pull request's stack membership or trunk was not read at this moment")
		}
	}
	checks, statuses := read("checks"), read("statuses")
	if checks {
		out.CheckRuns = p.CheckRunsAt(out.HeadSHA, at)
	} else if r.RecordedAt("checks", at) {
		missing("required_check_context_results", "the head's check runs were not read at this moment")
	}
	if statuses {
		out.Statuses = p.StatusesAt(out.HeadSHA, at)
	} else if r.RecordedAt("statuses", at) {
		missing("workflow_status_course", "the head's commit statuses were not read at this moment")
	}
	if checks && statuses && out.HeadSHA != "" {
		out.ChecksHead = out.HeadSHA
		out.Missing = slices.DeleteFunc(out.Missing, func(m Missing) bool { return m.Field == "workflow_observations" })
	}
	if r.RecordedAt("reviewer-permission", at) {
		out.ReviewsRead = !slices.ContainsFunc(out.Missing, func(m Missing) bool { return m.Field == "review_observations" })
		for _, review := range out.Reviews {
			permission := ReviewPermission{ReviewID: review.ID, Reviewer: review.Actor, At: review.At}
			if r.RecordedAt("reviewer-permission", review.At) {
				permission.Level, _ = r.PermissionAt(review.Actor, review.At)
			}
			out.ReviewerPermissions = append(out.ReviewerPermissions, permission)
			if permission.Level == "" {
				// Comments cannot grant or revoke approval. Opinionated reviews can.
				if strings.EqualFold(review.State, "approved") || strings.EqualFold(review.State, "dismissed") {
					missing("reviewer_permission", fmt.Sprintf("review %d by %s at %s has unread permission", review.ID, review.Actor, review.At.Format(time.RFC3339Nano)))
				}
			}
			for _, span := range r.UnreadSpans {
				if span.Kind == "reviewer-permission" && (span.Subject == "" || span.Subject == review.Actor) && spanAt(span, review.At) {
					out.Missing = append(out.Missing, unreadMissing(span))
				}
			}
		}
	}
	for _, span := range r.UnreadSpans {
		if span.Kind != "reviewer-permission" && (span.Subject == "" || span.Subject == subject) && spanAt(span, at) {
			out.Missing = append(out.Missing, unreadMissing(span))
		}
	}
	if links && out.Issue == nil {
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
