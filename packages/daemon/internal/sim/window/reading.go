package window

import (
	"cmp"
	"fmt"
	"sort"
	"time"
)

// This file holds the readings of a recorded window of one moment that its reader and the
// simulator take: the commit a pull request's head stood on, the commit its base branch stood
// at, and the pull request an issue's work stood on. The reader builds a read of a merge state
// from all three. A run that decides such a read takes the head from here too, of the pull
// request the read names by its number; the commit the base stood at it reads through sim's own
// index of the base branch (baseIndex.at), which reads it as BaseAt does. The newest complete
// read of a repository at a moment (CompleteReadAt) is the read clock the recorded-window
// observer judges R8's give-way by.

// HeadAt is the commit the record shows at the pull request's head at at, "" where it shows
// none by then. The heads stand in the order the record pushed them.
func (p PullRequest) HeadAt(at time.Time) string {
	end := sort.Search(len(p.Heads), func(i int) bool { return p.Heads[i].At.After(at) })
	if end == 0 {
		return ""
	}
	return p.Heads[end-1].SHA
}

// BaseAt is the place in the repository's chain of the first-parent commit of branch that GitHub
// had merged by at, -1 where it had merged none: the last commit of that branch the record's chain
// holds whose merge falls at or before at. A commit of another branch is none of its, though
// GitHub merged it later (BaseCommit.OnBranch).
//
// GitHub's merge time, not the committer's, is what the base stands at (the reading of the
// window's merges).
func (r *Repository) BaseAt(branch string, at time.Time) int {
	found := -1
	if r == nil {
		return found
	}
	for i := range r.BaseCommits {
		commit := &r.BaseCommits[i]
		if !commit.OnBranch(branch) || commit.At.IsZero() || commit.At.After(at) {
			continue
		}
		if found < 0 || !commit.At.Before(r.BaseCommits[found].At) {
			found = i
		}
	}
	return found
}

// BranchOf is the branch the base of the pull request is read on: its own base branch, and the
// repository's base branch for a pull request whose base the record does not name, or for none.
func (r *Repository) BranchOf(pull *PullRequest) string {
	if pull != nil && pull.Base != "" {
		return pull.Base
	}
	if r == nil {
		return ""
	}
	return r.BaseBranch
}

// OnBranch says whether the commit is one of branch's: one the record read on that branch, or one
// that names no branch, as each commit of a window written by hand for its one base branch does.
func (c *BaseCommit) OnBranch(branch string) bool {
	return c.Branch == "" || c.Branch == branch
}

// BaseSHA is the commit at that place of the repository's chain, "" for a place it has none at.
func (r *Repository) BaseSHA(place int) string {
	if r == nil || place < 0 || place >= len(r.BaseCommits) {
		return ""
	}
	return r.BaseCommits[place].SHA
}

// PullNumbered is the first pull request with that number in the repository. A run's own lookup
// reads it the same way (run.pullsByNumber). It is nil where the repository holds none.
func (r *Repository) PullNumbered(number int) *PullRequest {
	if r == nil {
		return nil
	}
	for i := range r.PullRequests {
		if r.PullRequests[i].Number == number {
			return &r.PullRequests[i]
		}
	}
	return nil
}

// IssueKey is the issue the pull request's work stands for: its linked issue, which can name any
// read project, and its own issue where it links none.
func (p *PullRequest) IssueKey() string {
	return cmp.Or(p.LinkedIssue, p.Issue)
}

// PullAt is the pull request of the issue key the record shows at at: the last of its pull
// requests of the repository opened by then, and its first where the record shows none opened.
// It is nil for a repository the record holds no pull request of that issue in.
func (r *Repository) PullAt(key string, at time.Time) *PullRequest {
	if r == nil || key == "" {
		return nil
	}
	var found, first *PullRequest
	for i := range r.PullRequests {
		pull := &r.PullRequests[i]
		if pull.Issue != key {
			continue
		}
		if first == nil {
			first = pull
		}
		if pull.Created.IsZero() || !pull.Created.After(at) {
			found = pull
		}
	}
	if found != nil {
		return found
	}
	return first
}

// CompleteReadAt is the newest moment of the repository's complete reads (CompleteReads) at or
// before at, and false where the record holds none by then: then the repository was not read in
// full yet, as far as the record says. The reads stand in time order (CheckCompleteReads).
func (r *Repository) CompleteReadAt(at time.Time) (time.Time, bool) {
	if r == nil {
		return time.Time{}, false
	}
	end := sort.Search(len(r.CompleteReads), func(i int) bool { return r.CompleteReads[i].After(at) })
	if end == 0 {
		return time.Time{}, false
	}
	return r.CompleteReads[end-1], true
}

// CheckCompleteReads refuses a course of complete reads that holds the zero time, which is no
// moment of a read, or that does not stand in time order, which a reader of the newest read at a
// moment cannot search.
func (r *Repository) CheckCompleteReads() error {
	if r == nil {
		return nil
	}
	for i, at := range r.CompleteReads {
		switch {
		case at.IsZero():
			return fmt.Errorf("completeReads holds no time at place %d", i)
		case i > 0 && at.Before(r.CompleteReads[i-1]):
			return fmt.Errorf("completeReads stands out of time order at place %d: %s comes after %s",
				i, at.UTC().Format(time.RFC3339Nano), r.CompleteReads[i-1].UTC().Format(time.RFC3339Nano))
		}
	}
	return nil
}

// The optional-course lookups report values held by the window. A consumer must
// also check RecordedAt and the subject's UnreadAt before supplying a fact.

// DraftAt returns the last draft state at or before at, false in the second
// result where the course has not begun. It does not infer from today's state.
func (p PullRequest) DraftAt(at time.Time) (bool, bool) {
	end := sort.Search(len(p.Drafts), func(i int) bool { return p.Drafts[i].At.After(at) })
	if end == 0 {
		return false, false
	}
	return p.Drafts[end-1].Draft, true
}

// BaseNameAt returns the recorded base name at at, never today's Base as a fallback.
func (p PullRequest) BaseNameAt(at time.Time) (string, bool) {
	end := sort.Search(len(p.Bases), func(i int) bool { return p.Bases[i].At.After(at) })
	if end == 0 {
		return "", false
	}
	return p.Bases[end-1].Name, true
}

// StackAt returns the stack place at at. Number zero is known nonmembership;
// a nonzero number with an empty trunk has unread placement.
func (p PullRequest) StackAt(at time.Time) (StackAt, bool) {
	end := sort.Search(len(p.Stacks), func(i int) bool { return p.Stacks[i].At.After(at) })
	if end == 0 {
		return StackAt{}, false
	}
	return p.Stacks[end-1], true
}

// RequiredContextsAt returns branch's last step at or before at, read only
// where that step and the branch's unread spans allow it.
// The returned contexts belong to the window and must not be changed.
func (r *Repository) RequiredContextsAt(branch string, at time.Time) ([]string, bool) {
	if r == nil || r.UnreadAt(FactRequiredChecks, branch, at) {
		return nil, false
	}
	var found *RequiredChecksAt
	for i := range r.RequiredChecks {
		step := &r.RequiredChecks[i]
		if step.Branch == branch && !step.From.After(at) {
			found = step
		}
	}
	if found == nil || !found.Read {
		return nil, false
	}
	return found.Contexts, true
}

// PermissionAt returns login's level on its half-open recorded span.
func (r *Repository) PermissionAt(login string, at time.Time) (string, bool) {
	if r == nil || r.UnreadAt(FactReviewerPermission, login, at) {
		return "", false
	}
	for _, span := range r.Permissions {
		if span.Login == login && !at.Before(span.From) && at.Before(span.To) {
			return span.Level, true
		}
	}
	return "", false
}

// CheckRunsAt returns only runs of head observed by at, with a conclusion only
// once Completed is reached. A skipped run may complete before its Started.
// Runs with no Started are not backdated from the collection-time queued state.
func (p PullRequest) CheckRunsAt(head string, at time.Time) []HeadCheckRun {
	var runs []HeadCheckRun
	for _, run := range p.CheckRuns {
		if run.Head != head {
			continue
		}
		complete := !run.Completed.IsZero() && !run.Completed.After(at)
		started := !run.Started.IsZero() && !run.Started.After(at)
		if !complete && !started {
			continue
		}
		if !complete {
			run.Status, run.Conclusion, run.Completed = "in_progress", "", time.Time{}
		} else if run.Started.After(at) {
			run.Started = time.Time{}
		}
		runs = append(runs, run)
	}
	return runs
}

// StatusesAt returns the statuses of head whose creation time has been reached.
func (p PullRequest) StatusesAt(head string, at time.Time) []HeadStatus {
	var statuses []HeadStatus
	for _, status := range p.Statuses {
		if status.Head == head && !status.At.After(at) {
			statuses = append(statuses, status)
		}
	}
	return statuses
}

// RecordedAt says whether the collection read kind over the closed interval
// containing at. A subject's failed read is checked separately with UnreadAt.
func (r *Repository) RecordedAt(kind string, at time.Time) bool {
	if r != nil {
		for _, fact := range r.RecordedFacts {
			if fact.Kind == kind && !at.Before(fact.From) && !at.After(fact.To) {
				return true
			}
		}
	}
	return false
}

// UnreadAt reports whether kind for subject is unread at at.
// An empty subject in a span covers every subject; zero endpoints are open.
func (r *Repository) UnreadAt(kind, subject string, at time.Time) bool {
	if r != nil {
		for _, span := range r.UnreadSpans {
			if span.Kind == kind && (span.Subject == "" || span.Subject == subject) && span.Covers(at) {
				return true
			}
		}
	}
	return false
}

// Covers says whether at falls inside the span's half-open interval [From, To), whose zero
// endpoints are open.
func (s UnreadSpan) Covers(at time.Time) bool {
	return (s.From.IsZero() || !at.Before(s.From)) && (s.To.IsZero() || at.Before(s.To))
}
