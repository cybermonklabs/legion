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
// and each first-parent commit committed from the week before's start to the window's end; or why
// it could not be read.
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
// ends with, "(#N)", as the queue's squash merge writes it, and 0 for a direct push.
type goalCommit struct {
	SHA         string    `json:"sha"`
	CommittedAt time.Time `json:"committed_at"`
	Number      int       `json:"number,omitempty"`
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

// goalCheckHistory holds GitHub's two merged searches to main's own first-parent history. Main
// moves forward through its first-parent commits in order, so a pull request merges no earlier
// than its squash commit's committer date and no later than the merge of any commit main reached
// after it. A pull request whose squash commit main holds, committed in the week before or the
// window, therefore merged in one of the two when main reached it no later than the newest merge a
// search lists (the anchor), or, with no anchor, when it was committed before the window: it is
// judged, and must be listed by a merged search or merge after the window's end by its own facts,
// else it is UNKNOWN naming it. So a short or broken search, such as an empty week before over
// merges main shows, is never read as fewer merges. A pull request main reached after the anchor
// may have merged after the window's end (on cybermonklabs/legion a merge came up to 9 hours after
// its commit), and is counted, not judged. History not read, not readable, or whose tip is older
// than the window's end is UNKNOWN. Direct pushes, commits with no "(#N)", are listed in the report
// and counted nowhere.
func goalCheckHistory(r *goalRecord, out *result) {
	h := r.MainHistory
	from, end := r.From, r.end()
	switch {
	case h == nil:
		out.unread("main's first-parent history was not read")
		return
	case h.ReadError != "":
		out.unread("main's first-parent history at %s cannot be read: %s", h.Ref, h.ReadError)
		return
	case h.Tip.Before(end):
		out.unread("main's first-parent history at %s ends at %s, before the window's end %s: fetch it first", h.Ref, h.Tip.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
		return
	case h.Commits == nil:
		out.unread("main's first-parent history at %s was recorded with no commit list", h.Ref)
		return
	case h.Bottom.IsZero() || !h.Bottom.Before(from.Add(-goalWeek-24*time.Hour)):
		// A shallow clone or a range stops the walk short with exit 0; a merge can come up to hours
		// after its commit, so the walk must reach a day before the week before's start.
		out.unread("main's first-parent history at %s stops at a commit of %s, not a day before the week before's start %s: the checkout is shallow or the ref is a range; fetch the whole history", h.Ref, h.Bottom.UTC().Format(time.RFC3339), from.Add(-goalWeek).UTC().Format(time.RFC3339))
		return
	}
	searched := map[int]bool{}
	for _, number := range slices.Concat(r.MergedBefore, r.Merged) {
		searched[number] = true
	}
	mergedLater := map[int]bool{}
	for _, pr := range r.PullRequests {
		if pr.MergedAt != nil && !pr.MergedAt.Before(end) {
			mergedLater[pr.Number] = true
		}
	}
	anchor := slices.IndexFunc(h.Commits, func(c goalCommit) bool { return c.Number != 0 && searched[c.Number] })
	var counted, judged int
	var pushes []string
	for i, c := range h.Commits {
		switch {
		case c.CommittedAt.Before(from.Add(-goalWeek)) || !c.CommittedAt.Before(end):
			continue
		case c.Number == 0:
			pushes = append(pushes, fmt.Sprintf("%.12s (%s)", c.SHA, c.CommittedAt.UTC().Format(time.RFC3339)))
			continue
		}
		counted++
		if judge := anchor >= 0 && i >= anchor || anchor < 0 && c.CommittedAt.Before(from); !judge {
			continue
		}
		judged++
		if !searched[c.Number] && !mergedLater[c.Number] {
			out.unread("#%d is on main's first-parent history at %s (commit %.12s, committed %s) and in neither GitHub merged search", c.Number, h.Ref, c.SHA, c.CommittedAt.UTC().Format(time.RFC3339))
		}
	}
	out.summary = append(out.summary, fmt.Sprintf("main's first-parent history at %s: %d pull requests committed in the week before or the window, %d judged against the merged searches, %d reached by main after the newest merge they list",
		h.Ref, counted, judged, counted-judged))
	if len(pushes) > 0 {
		out.summary = append(out.summary, "direct pushes to main, not counted: "+strings.Join(pushes, ", "))
	}
}
