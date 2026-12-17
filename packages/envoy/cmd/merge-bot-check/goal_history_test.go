package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// goalCommitAt is the squash commit of pull request number, 0 for a direct push, committed at.
func goalCommitAt(number int, at time.Time) goalCommit {
	return goalCommit{SHA: fmt.Sprintf("%040d", number), CommittedAt: at, Number: number}
}

// main's first-parent history holds GitHub's merged searches to the merges main shows. A pull
// request whose squash commit main's history holds, committed in the week before or the window, is
// listed by the merged search of its week, or by the window's when its merge came after a commit
// in the week before (the queue commits a group before main moves to it), or merges after the
// window's end by its own facts; else it is UNKNOWN naming it. So an empty week-before search over
// a week whose history has merges is UNKNOWN, never a floor of 0, while a genuinely empty week, its
// history empty too, keeps R10's floor of 0. History not read, not readable, or whose tip is older
// than the window's end is UNKNOWN. A direct push, a commit with no "(#N)", is listed and counted
// nowhere.
func TestGoalHistoryHoldsTheMergedSearches(t *testing.T) {
	t.Parallel()
	const h = time.Hour
	merged := func() *goalBuild {
		return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1))
	}
	for _, tc := range []struct {
		name         string
		build        func() *goalRecord
		want, absent []string
	}{
		{"an empty week-before search over a week whose history has merges", func() *goalRecord {
			r := merged().record()
			r.MainHistory.Commits = append(r.MainHistory.Commits, goalCommitAt(90, goalAt(-3*24*h)), goalCommitAt(91, goalAt(-2*24*h)))
			return r
		}, []string{
			"UNKNOWN: #90 is on main's first-parent history at origin/main (commit 000000000000, committed 2026-12-06T05:00:00Z) and in neither GitHub merged search",
			"UNKNOWN: #91 is on main's first-parent history",
		}, nil},
		{"a genuinely empty week before", func() *goalRecord { return merged().record() },
			[]string{"the week before's: 0.00", "which cannot fail after a week before with no merges", "main's first-parent history at origin/main: 0 pull requests landed in the week before and 1 in the window"},
			[]string{"is on main's first-parent history", "first-parent history at origin/main ends", "history was not read"}},
		{"a window merge missing from the window's search", func() *goalRecord {
			r := merged().record()
			r.MainHistory.Commits = append(r.MainHistory.Commits, goalCommitAt(7, goalAt(3*h)))
			return r
		}, []string{"UNKNOWN: #7 is on main's first-parent history at origin/main (commit 000000000000, committed 2026-12-09T08:00:00Z) and in neither GitHub merged search"}, nil},
		{"a merge committed in the week before that the window's search lists", func() *goalRecord {
			b := merged()
			b.r.MainHistory = &goalHistory{Ref: "origin/main", Tip: goalAt(8 * 24 * h), Commits: []goalCommit{goalCommitAt(1, goalAt(-20*time.Minute))}}
			return b.record()
		}, nil, []string{"UNKNOWN: #1 is on main's"}},
		{"a merge committed in the window that merged after its end", func() *goalRecord {
			b := merged().pr(5, 5, goalAt(-h), goalAt(7*24*h+2*h))
			b.r.MainHistory = &goalHistory{Ref: "origin/main", Tip: goalAt(8 * 24 * h), Commits: []goalCommit{goalCommitAt(1, goalAt(2*h)), goalCommitAt(5, goalAt(7*24*h-h))}}
			return b.record()
		}, nil, []string{"UNKNOWN: #5 is on main's"}},
		{"a direct push", func() *goalRecord {
			r := merged().record()
			r.MainHistory.Commits = append(r.MainHistory.Commits, goalCommit{SHA: "d1rect" + strings.Repeat("0", 34), CommittedAt: goalAt(4 * h)})
			return r
		}, []string{"direct pushes to main, not counted: d1rect000000 (2026-12-09T09:00:00Z)"}, []string{"UNKNOWN: #0"}},
		{"history not read", func() *goalRecord {
			b := merged()
			b.r.MainHistory = nil
			r := b.record()
			r.MainHistory = nil
			return r
		}, []string{"UNKNOWN: main's first-parent history was not read"}, nil},
		{"history that cannot be read", func() *goalRecord {
			b := merged()
			b.r.MainHistory = &goalHistory{Ref: "origin/main", ReadError: "git log exited 128: fatal: bad revision 'origin/main'"}
			return b.record()
		}, []string{"UNKNOWN: main's first-parent history at origin/main cannot be read: git log exited 128: fatal: bad revision 'origin/main'"}, nil},
		{"a tip older than the window's end", func() *goalRecord {
			b := merged()
			b.r.MainHistory = &goalHistory{Ref: "origin/main", Tip: goalAt(6 * 24 * h), Commits: []goalCommit{goalCommitAt(1, goalAt(2*h))}}
			return b.record()
		}, []string{"UNKNOWN: main's first-parent history at origin/main ends at 2026-12-15T05:00:00Z, before the window's end 2026-12-16T05:00:00Z: fetch it first"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			report := goalReport(tc.build())
			for _, want := range tc.want {
				if !strings.Contains(report, want) {
					t.Errorf("the report omits %q:\n%s", want, report)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(report, absent) {
					t.Errorf("the report gives %q:\n%s", absent, report)
				}
			}
		})
	}
}

// goalGitRepo makes a git repository with one first-parent commit for each subject, committed at
// its time, in order, and refs/remotes/origin/main at the last; it returns the directory.
func goalGitRepo(t *testing.T, commits []struct {
	subject string
	at      time.Time
}) string {
	t.Helper()
	dir := t.TempDir()
	git := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), append([]string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}, env...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git(nil, "init", "-q", "-b", "main")
	for _, c := range commits {
		date := c.at.UTC().Format(time.RFC3339)
		git([]string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, "commit", "-q", "--allow-empty", "-m", c.subject)
	}
	git(nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	return dir
}

// goalMainHistory reads the first-parent history of the ref, keeping the commits committed from the
// week before's start to the window's end, out of committer-date order as the queue writes it,
// each with the pull request its subject ends with, and the tip's committer date. A ref git cannot
// read, or one that would read as an option, is a read error naming it.
func TestGoalMainHistoryReadsTheFirstParentHistory(t *testing.T) {
	t.Parallel()
	from, end := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	dir := goalGitRepo(t, []struct {
		subject string
		at      time.Time
	}{
		{"old work (#1)", from.Add(-8 * 24 * time.Hour)},
		{"the week before (#2)", from.Add(-24 * time.Hour)},
		{"a direct push", from.Add(time.Hour)},
		{"a group committed late (#4)", from.Add(3 * time.Hour)},
		{"a group committed early (#3)", from.Add(2 * time.Hour)},
		{"fix (#12) and more (#5)", from.Add(4 * time.Hour)},
		{"after the window (#6)", end.Add(time.Hour)},
	})
	h := goalMainHistory(t.Context(), dir, "origin/main", from.Add(-goalWeek), end)
	if h == nil || h.ReadError != "" || !h.Tip.Equal(end.Add(time.Hour)) || h.Ref != "origin/main" {
		t.Fatalf("history %+v; want origin/main read, its tip at %v", h, end.Add(time.Hour))
	}
	var got []string
	for _, c := range h.Commits {
		if len(c.SHA) != 40 {
			t.Errorf("commit %+v has no full sha", c)
		}
		got = append(got, fmt.Sprintf("%d@%s", c.Number, c.CommittedAt.UTC().Format(time.RFC3339)))
	}
	want := []string{"5@2026-12-10T04:00:00Z", "3@2026-12-10T02:00:00Z", "4@2026-12-10T03:00:00Z", "0@2026-12-10T01:00:00Z", "2@2026-12-09T00:00:00Z"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("commits %v; want %v", got, want)
	}
	for _, ref := range []string{"origin/nothing", "--output=" + filepath.Join(dir, "written")} {
		h := goalMainHistory(t.Context(), dir, ref, from.Add(-goalWeek), end)
		if h == nil || h.ReadError == "" || h.Commits != nil || !strings.Contains(h.ReadError, ref) {
			t.Errorf("ref %q read %+v; want a read error naming it and no commits", ref, h)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "written")); !os.IsNotExist(err) {
		t.Errorf("a ref read as git's --output option: %v", err)
	}
}
