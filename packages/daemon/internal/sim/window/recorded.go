package window

import (
	"fmt"
	"time"
)

// CheckRecordedFacts refuses invalid intervals and courses that a moment lookup
// cannot search. It leaves older files, whose optional facts are absent, alone.
func (r *Repository) CheckRecordedFacts() error {
	if r == nil {
		return nil
	}
	for i, fact := range r.RecordedFacts {
		if fact.Kind == "" || fact.From.IsZero() || fact.To.IsZero() || fact.To.Before(fact.From) {
			return fmt.Errorf("recordedFacts has an invalid kind or interval at place %d", i)
		}
	}
	for i, span := range r.UnreadSpans {
		if span.Kind == "" || span.Why == "" || (!span.From.IsZero() && !span.To.IsZero() && !span.From.Before(span.To)) {
			return fmt.Errorf("unreadSpans has an invalid kind, reason or interval at place %d", i)
		}
	}
	lastChecks := make(map[string]time.Time)
	for i, step := range r.RequiredChecks {
		if step.Branch == "" || step.From.IsZero() || step.From.Before(lastChecks[step.Branch]) || (!step.Read && len(step.Contexts) != 0) {
			return fmt.Errorf("requiredChecks has an invalid or out of time order step at place %d", i)
		}
		lastChecks[step.Branch] = step.From
	}
	lastPermission := make(map[string]time.Time)
	for i, span := range r.Permissions {
		if span.Login == "" || span.From.IsZero() || span.To.IsZero() || !span.From.Before(span.To) || span.From.Before(lastPermission[span.Login]) {
			return fmt.Errorf("permissions has an invalid or overlapping span at place %d", i)
		}
		switch span.Level {
		case "none", "read", "triage", "write", "maintain", "admin":
		default:
			return fmt.Errorf("permissions has unknown level %q at place %d", span.Level, i)
		}
		lastPermission[span.Login] = span.To
	}
	for _, pull := range r.PullRequests {
		if len(pull.Drafts) == 0 && len(pull.Bases) == 0 && len(pull.Stacks) == 0 && len(pull.Statuses) == 0 && len(pull.CheckRuns) == 0 {
			continue
		}
		for _, course := range []struct {
			name string
			len  int
			at   func(int) time.Time
		}{
			{"drafts", len(pull.Drafts), func(i int) time.Time { return pull.Drafts[i].At }},
			{"bases", len(pull.Bases), func(i int) time.Time { return pull.Bases[i].At }},
			{"stacks", len(pull.Stacks), func(i int) time.Time { return pull.Stacks[i].At }},
			{"statuses", len(pull.Statuses), func(i int) time.Time { return pull.Statuses[i].At }},
		} {
			var previous time.Time
			for i := range course.len {
				at := course.at(i)
				if at.IsZero() || at.Before(previous) {
					return fmt.Errorf("pull request #%d %s holds zero time or stands out of time order at place %d", pull.Number, course.name, i)
				}
				previous = at
			}
		}
		for i, run := range pull.CheckRuns {
			if run.Head == "" || run.Name == "" || (run.Status == "completed" && run.Completed.IsZero()) {
				return fmt.Errorf("pull request #%d checkRuns has no head, name or completion time at place %d", pull.Number, i)
			}
		}
	}
	return nil
}
