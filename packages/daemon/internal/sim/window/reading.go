package window

import (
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
