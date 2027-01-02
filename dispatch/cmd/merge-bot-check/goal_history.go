package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

type goalHistory struct {
	Ref       string       `json:"ref"`
	Tip       time.Time    `json:"tip_committed_at"`
	Commits   []goalCommit `json:"commits"`
	ReadError string       `json:"read_error,omitempty"`
}

const goalBoundarySlack = time.Minute

// goalWalkFloor bounds the walk down the first-parent history: a commit committed this long
// before the window's start ends it, whatever its pull request.
const goalWalkFloor = 7 * 24 * time.Hour

type goalCommit struct {
	SHA         string           `json:"sha"`
	CommittedAt time.Time        `json:"committed_at"`
	Pulls       []goalCommitPull `json:"pulls,omitempty"`
	PullsRead   bool             `json:"pulls_read,omitempty"`
	PullsError  string           `json:"pulls_error,omitempty"`
}

type goalCommitPull struct {
	Number         int       `json:"number"`
	MergedAt       time.Time `json:"merged_at"`
	Base           string    `json:"base"`
	MergeCommitSHA string    `json:"merge_commit_sha,omitempty"`
}

func goalMainHistory(ctx context.Context, dir, ref string, end time.Time) *goalHistory {
	h := &goalHistory{Ref: ref}
	cmd := exec.CommandContext(ctx, "git", "log", "--first-parent", "--no-show-signature", "--format=%H %cI", "--end-of-options", ref, "--")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			h.ReadError = fmt.Sprintf("git log --first-parent %s exited %d: %s", ref, exit.ExitCode(), strings.TrimSpace(string(exit.Stderr)))
		} else {
			h.ReadError = fmt.Sprintf("git log --first-parent %s did not run: %v", ref, err)
		}
		return h
	}
	commits := []goalCommit{}
	lines := bufio.NewScanner(bytes.NewReader(out))
	lines.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for first := true; lines.Scan(); first = false {
		sha, date, _ := strings.Cut(lines.Text(), " ")
		at, err := time.Parse(time.RFC3339, date)
		if !commitid.Valid(sha) || err != nil {
			h.ReadError = fmt.Sprintf("git log --first-parent %s gave a line that is no commit: %q", ref, lines.Text())
			return h
		}
		if first {
			h.Tip = at.UTC()
		}
		if !at.Before(end.Add(goalBoundarySlack)) {
			continue
		}
		commits = append(commits, goalCommit{SHA: sha, CommittedAt: at.UTC()})
	}
	if err := lines.Err(); err != nil {
		h.ReadError = fmt.Sprintf("git log --first-parent %s: %v", ref, err)
		return h
	}
	h.Commits = commits
	return h
}

func goalWalkStops(r *goalRecord, c goalCommit) bool {
	pull, _ := c.merge()
	return pull != nil && pull.MergedAt.Before(r.From.Add(-goalBoundarySlack))
}

func goalBoundary(r *goalRecord) int {
	return slices.IndexFunc(r.MainHistory.Commits, func(c goalCommit) bool { return goalWalkStops(r, c) })
}

func goalHistoryUnusable(r *goalRecord) string {
	h, branch := r.MainHistory, r.Branch
	from, end := r.From, r.end()
	switch {
	case h == nil:
		return branch + "'s first-parent history was not read"
	case h.ReadError != "":
		return fmt.Sprintf("%s's first-parent history at %s cannot be read: %s", branch, h.Ref, h.ReadError)
	case h.Tip.Before(end):
		return fmt.Sprintf("%s's first-parent history at %s ends at %s, before the window's end %s: fetch it first", branch, h.Ref, h.Tip.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	case h.Commits == nil:
		return fmt.Sprintf("%s's first-parent history at %s was recorded with no commit list", branch, h.Ref)
	case goalBoundary(r) < 0:
		return fmt.Sprintf("%s's first-parent history at %s holds no commit whose pull request merged before the window's start %s: the checkout is shallow, the ref is a range, or GitHub's commits/pulls answers were not read; fetch the whole history", branch, h.Ref, from.UTC().Format(time.RFC3339))
	}
	return ""
}

func (c goalCommit) merge() (*goalCommitPull, string) {
	switch {
	case c.PullsError != "":
		return nil, "its pull request could not be read: " + c.PullsError
	case !c.PullsRead:
		return nil, "its pull request was not read"
	case len(c.Pulls) == 0:
		return nil, ""
	case len(c.Pulls) > 1:
		numbers := make([]int, len(c.Pulls))
		for i, p := range c.Pulls {
			numbers[i] = p.Number
		}
		return nil, fmt.Sprintf("GitHub names merged pull requests %s for it, not one", listed(numbers))
	case c.Pulls[0].MergeCommitSHA == "":
		return nil, fmt.Sprintf("GitHub names merged pull request #%d for it with no merge_commit_sha", c.Pulls[0].Number)
	case c.Pulls[0].MergeCommitSHA != c.SHA:
		return nil, fmt.Sprintf("GitHub names merged pull request #%d for it, whose merge commit is %.12s", c.Pulls[0].Number, c.Pulls[0].MergeCommitSHA)
	}
	return &c.Pulls[0], ""
}

func goalOnMain(r *goalRecord) map[string]int {
	if goalHistoryUnusable(r) != "" {
		return nil
	}
	onMain := make(map[string]int, len(r.MainHistory.Commits))
	for _, c := range r.MainHistory.Commits {
		onMain[c.SHA] = 0
		if pull, _ := c.merge(); pull != nil {
			onMain[c.SHA] = pull.Number
		}
	}
	return onMain
}

func goalMergesUnplaced(branch string) string {
	return fmt.Sprintf("merges a day: UNKNOWN (%s's first-parent history does not place every merge into %s)", branch, branch)
}

// goalCheckHistory counts the merges into the branch of each day of the window on its
// first-parent history, and prints them when the history places every merge.
func goalCheckHistory(r *goalRecord, out *result) (days []int, placed bool) {
	if why := goalHistoryUnusable(r); why != "" {
		out.unread("%s", why)
		out.summary = append(out.summary, goalMergesUnplaced(r.Branch))
		return nil, false
	}
	h, branch := r.MainHistory, r.Branch
	from, end := r.From, r.end()
	known := map[int]bool{}
	for _, number := range r.Merged {
		known[number] = true
	}
	for _, pr := range r.PullRequests {
		known[pr.Number] = true
	}
	days = make([]int, r.Days)
	placed = true
	for _, c := range h.Commits[:goalBoundary(r)] {
		if !c.CommittedAt.Before(end.Add(goalBoundarySlack)) {
			continue
		}
		commit := fmt.Sprintf("commit %.12s (committed %s) on %s's first-parent history at %s", c.SHA, c.CommittedAt.UTC().Format(time.RFC3339), branch, h.Ref)
		pull, why := c.merge()
		switch {
		case why != "":
			placed = false
			out.unread("%s: %s", commit, why)
			continue
		case pull == nil:
			if !c.CommittedAt.Before(from) {
				placed = false
				out.unread("%s is the merge commit of no pull request: a direct push, which the count of merges into %s cannot place", commit, branch)
			}
			continue
		case pull.MergedAt.Before(from) || !pull.MergedAt.Before(end):
			continue
		case !known[pull.Number]:
			out.unread("#%d merged into %s at %s with its merge commit on %s's first-parent history at %s, and GitHub's merged search of the window does not list it", pull.Number, branch, pull.MergedAt.UTC().Format(time.RFC3339), branch, h.Ref)
		}
		days[int(pull.MergedAt.Sub(from)/(24*time.Hour))]++
	}
	if !placed {
		out.summary = append(out.summary, goalMergesUnplaced(r.Branch))
		return days, false
	}
	counts := make([]string, len(days))
	for i, n := range days {
		counts[i] = fmt.Sprint(n)
	}
	out.summary = append(out.summary, fmt.Sprintf("merges a day into %s on %s's first-parent history at %s, from %s: %s", branch, branch, h.Ref, from.UTC().Format(time.RFC3339), strings.Join(counts, ", ")))
	return days, true
}
