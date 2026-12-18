package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// goalHistory is main's first-parent history at Ref, read in the checkout goal ran in: the
// committer date of Ref's tip, the committer date of the last first-parent commit the walk read,
// and each first-parent commit committed from a day before the week before's start to the
// window's end, with the pull request whose merge commit it is; or why it could not be read.
type goalHistory struct {
	Ref string    `json:"ref"`
	Tip time.Time `json:"tip_committed_at"`
	// Bottom is the committer date of the last first-parent commit the walk read: the root for a
	// whole history, the shallow boundary or a range's end otherwise.
	Bottom    time.Time    `json:"bottom_committed_at"`
	Commits   []goalCommit `json:"commits"`
	ReadError string       `json:"read_error,omitempty"`
}

// goalCommit is one commit of main's first-parent history. Number is the pull request its subject
// ends with, "(#N)", as a squash merge writes it, 0 for none: a hint, not the rule. Pulls is each
// merged pull request GitHub's GET /repos/{repo}/commits/{sha}/pulls answers for the commit, as
// read; PullsRead says it was read, and PullsError why the read failed. goalCommit.merge holds that
// answer to the merge commit GitHub gives.
type goalCommit struct {
	SHA         string           `json:"sha"`
	CommittedAt time.Time        `json:"committed_at"`
	Number      int              `json:"number,omitempty"`
	Pulls       []goalCommitPull `json:"pulls,omitempty"`
	PullsRead   bool             `json:"pulls_read,omitempty"`
	PullsError  string           `json:"pulls_error,omitempty"`
}

// goalCommitPull is a merged pull request GitHub associates with a first-parent commit: its number,
// its merge time, its base, whatever that base is, and its merge commit (merge_commit_sha), empty
// where the answer carried none.
type goalCommitPull struct {
	Number         int       `json:"number"`
	MergedAt       time.Time `json:"merged_at"`
	Base           string    `json:"base"`
	MergeCommitSHA string    `json:"merge_commit_sha,omitempty"`
}

// goalSquashSubject is the end of a squash merge's subject, "(#N)".
var goalSquashSubject = regexp.MustCompile(`\(#([0-9]+)\)$`)

// goalMainHistory reads ref's first-parent history with git in dir, the current directory when
// empty, at no GitHub cost: the tip's committer date, and, newest first as main reached them, every
// commit committed from start to end, end excluded. The queue commits a group before main moves to
// it, so committer dates are out of order on main; the whole history is read and each commit kept
// by its own date. A ref git cannot read is a read error naming it, and --end-of-options keeps a
// ref that looks like an option a ref.
func goalMainHistory(ctx context.Context, dir, ref string, start, end time.Time) *goalHistory {
	h := &goalHistory{Ref: ref}
	cmd := exec.CommandContext(ctx, "git", "log", "--first-parent", "--no-show-signature", "--format=%H %cI %s", "--end-of-options", ref, "--")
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
		sha, rest, _ := strings.Cut(lines.Text(), " ")
		date, subject, _ := strings.Cut(rest, " ")
		at, err := time.Parse(time.RFC3339, date)
		if len(sha) != 40 || err != nil {
			h.ReadError = fmt.Sprintf("git log --first-parent %s gave a line that is no commit: %q", ref, lines.Text())
			return h
		}
		if first {
			h.Tip = at.UTC()
		}
		h.Bottom = at.UTC() // the last line read wins
		if at.Before(start) || !at.Before(end) {
			continue
		}
		c := goalCommit{SHA: sha, CommittedAt: at.UTC()}
		if m := goalSquashSubject.FindStringSubmatch(subject); m != nil {
			c.Number, _ = strconv.Atoi(m[1])
		}
		commits = append(commits, c)
	}
	if err := lines.Err(); err != nil {
		h.ReadError = fmt.Sprintf("git log --first-parent %s: %v", ref, err)
		return h
	}
	h.Commits = commits
	return h
}

// goalHistoryUnusable is why main's recorded first-parent history cannot place merges into main,
// empty where it can: not read, not readable, a tip older than the window's end, no commit list, or
// a walk that stops short of a day before the week before's start.
func goalHistoryUnusable(r *goalRecord) string {
	h := r.MainHistory
	from, end := r.From, r.end()
	switch {
	case h == nil:
		return "main's first-parent history was not read"
	case h.ReadError != "":
		return fmt.Sprintf("main's first-parent history at %s cannot be read: %s", h.Ref, h.ReadError)
	case h.Tip.Before(end):
		return fmt.Sprintf("main's first-parent history at %s ends at %s, before the window's end %s: fetch it first", h.Ref, h.Tip.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	case h.Commits == nil:
		return fmt.Sprintf("main's first-parent history at %s was recorded with no commit list", h.Ref)
	case h.Bottom.IsZero() || !h.Bottom.Before(from.Add(-goalWeek-24*time.Hour)):
		// A shallow clone or a range stops the walk short with exit 0; a merge can come up to hours
		// after its commit, so the walk must reach a day before the week before's start.
		return fmt.Sprintf("main's first-parent history at %s stops at a commit of %s, not a day before the week before's start %s: the checkout is shallow or the ref is a range; fetch the whole history", h.Ref, h.Bottom.UTC().Format(time.RFC3339), from.Add(-goalWeek).UTC().Format(time.RFC3339))
	}
	return ""
}

// merge is the pull request the first-parent commit c merged into main, as GitHub's commits/pulls
// answer cross-checks it: exactly one merged pull request, whose merge commit (merge_commit_sha) is
// c. It is nil with no reason for an answer that names no merged pull request, a direct push, and
// nil with the reason for anything else: an answer not read, a read that failed, several merged
// pull requests, or one whose merge commit is another commit or not given.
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
		return nil, fmt.Sprintf("GitHub names merged pull requests %s for it, not one", goalNumbers(numbers))
	case c.Pulls[0].MergeCommitSHA == "":
		return nil, fmt.Sprintf("GitHub names merged pull request #%d for it with no merge_commit_sha", c.Pulls[0].Number)
	case c.Pulls[0].MergeCommitSHA != c.SHA:
		return nil, fmt.Sprintf("GitHub names merged pull request #%d for it, whose merge commit is %.12s", c.Pulls[0].Number, c.Pulls[0].MergeCommitSHA)
	}
	return &c.Pulls[0], ""
}

// goalOnMain is, by each recorded first-parent commit, the number of the pull request it merged
// into main (goalCommit.merge), 0 where that cannot be read or none did; nil for a history that
// cannot place merges into main.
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

// goalMergesUnplaced is the line merges a day read when main's history cannot place every merge.
const goalMergesUnplaced = "merges a day: UNKNOWN (main's first-parent history does not place every merge into main)"

// goalCheckHistory counts the merges into main of the week before and of the window from main's
// own first-parent history: each commit committed from a day before the week before's start to the
// window's end, since a merge can come hours after its commit (up to 9 hours on
// cybermonklabs/legion), is the merge of the pull request goalCommit.merge reads, which counts in
// the week its merged_at falls in, whatever its base. A commit whose pull request cannot be read
// that way is UNKNOWN naming it, and so is a direct push committed in the week before or the window;
// either leaves merges a day UNKNOWN. Each counted merge whose GitHub facts the record lacks, as
// the week before's do, must be listed by one of GitHub's merged searches (goalCheckMerged
// holds those with facts to the window's search), so a short or broken search, such as an empty
// week before over merges main shows, is never read as fewer merges. History that cannot place
// merges is UNKNOWN (goalHistoryUnusable).
func goalCheckHistory(r *goalRecord, out *result) (before, window int) {
	if why := goalHistoryUnusable(r); why != "" {
		out.unread("%s", why)
		out.summary = append(out.summary, goalMergesUnplaced)
		return 0, 0
	}
	h := r.MainHistory
	from, end := r.From, r.end()
	// known holds each number a merged search lists or whose GitHub facts the record holds.
	known := map[int]bool{}
	for _, number := range slices.Concat(r.MergedBefore, r.Merged) {
		known[number] = true
	}
	for _, pr := range r.PullRequests {
		known[pr.Number] = true
	}
	placed := true
	for _, c := range h.Commits {
		if c.CommittedAt.Before(from.Add(-goalWeek-24*time.Hour)) || !c.CommittedAt.Before(end) {
			continue
		}
		commit := fmt.Sprintf("commit %.12s (committed %s) on main's first-parent history at %s", c.SHA, c.CommittedAt.UTC().Format(time.RFC3339), h.Ref)
		pull, why := c.merge()
		switch {
		case why != "":
			placed = false
			out.unread("%s: %s", commit, why)
			continue
		case pull == nil:
			if !c.CommittedAt.Before(from.Add(-goalWeek)) {
				placed = false
				out.unread("%s is the merge commit of no pull request: a direct push, which the count of merges into main cannot place", commit)
			}
			continue
		case pull.MergedAt.Before(from.Add(-goalWeek)) || !pull.MergedAt.Before(end):
			continue
		case !known[pull.Number]:
			out.unread("#%d merged into main at %s with its merge commit on main's first-parent history at %s, and neither GitHub merged search lists it", pull.Number, pull.MergedAt.UTC().Format(time.RFC3339), h.Ref)
		}
		if pull.MergedAt.Before(from) {
			before++
		} else {
			window++
		}
	}
	if !placed {
		out.summary = append(out.summary, goalMergesUnplaced)
		return before, window
	}
	out.summary = append(out.summary, fmt.Sprintf("merges into main on main's first-parent history at %s: %d in the week before, %d in the window", h.Ref, before, window))
	return before, window
}
