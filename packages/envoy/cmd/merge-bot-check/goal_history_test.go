package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// goalCommitAt is the squash commit of pull request number, 0 for a direct push, committed at.
func goalCommitAt(number int, at time.Time) goalCommit {
	return goalCommit{SHA: fmt.Sprintf("%040d", number), CommittedAt: at, Number: number}
}

// main's first-parent history holds GitHub's merged searches to the merges main shows. Main moves
// forward through its first-parent commits in order, so a pull request's merge comes no earlier
// than its squash commit's committer date and no later than the merge of every commit main reached
// after it. A pull request whose squash commit main holds, committed in the week before or the
// window, therefore merged in one of the two when main reached it before the newest merge the
// searches list, or when it was committed before the window: it must be listed by a merged search,
// or merge after the window's end by its own facts, else it is UNKNOWN naming it. A pull request
// main reached after the newest merge the searches list may have merged after the window's end (on
// cybermonklabs/legion a merge came up to 9 hours after its commit) and is counted, not judged. So
// an empty week-before search over a week whose history has merges is UNKNOWN, never a floor of 0,
// while a genuinely empty week, its history empty too, keeps R10's floor of 0. History not read, not
// readable, or whose tip is older than the window's end is UNKNOWN. A direct push, a commit with no
// "(#N)", is listed and counted nowhere, and so is a commit outside the two weeks.
func TestGoalHistoryHoldsTheMergedSearches(t *testing.T) {
	t.Parallel()
	const h = time.Hour
	merged := func() *goalBuild {
		return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1))
	}
	// older adds commits main reached before every commit r's history holds; newer, after.
	older := func(r *goalRecord, c ...goalCommit) *goalRecord {
		r.MainHistory.Commits = append(r.MainHistory.Commits, c...)
		return r
	}
	newer := func(r *goalRecord, c ...goalCommit) *goalRecord {
		r.MainHistory.Commits = append(c, r.MainHistory.Commits...)
		return r
	}
	for _, tc := range []struct {
		name         string
		build        func() *goalRecord
		want, absent []string
	}{
		{"an empty week-before search over a week whose history has merges", func() *goalRecord {
			return older(merged().record(), goalCommitAt(91, goalAt(-2*24*h)), goalCommitAt(90, goalAt(-3*24*h)))
		}, []string{
			"UNKNOWN: #90 is on main's first-parent history at origin/main (commit 000000000000, committed 2026-12-06T05:00:00Z) and in neither GitHub merged search",
			"UNKNOWN: #91 is on main's first-parent history",
		}, nil},
		{"both searches empty over a week before whose history has merges", func() *goalRecord {
			b := newGoalBuild()
			r := b.record()
			return older(r, goalCommitAt(90, goalAt(-3*24*h)))
		}, []string{"UNKNOWN: #90 is on main's first-parent history"}, nil},
		{"both searches empty, a commit in the window", func() *goalRecord {
			return older(newGoalBuild().record(), goalCommitAt(9, goalAt(3*h)))
		}, []string{"1 pull requests committed in the week before or the window, 0 judged against the merged searches"}, []string{"UNKNOWN: #9 is on main's"}},
		{"a search that misses a merge half an hour before the window's end", func() *goalRecord {
			r := newGoalBuild().pr(8, 8, goalAt(-2*24*h), goalAt(7*24*h-30*time.Minute)).record()
			r.Merged = []int{}
			r.MainHistory.Commits = []goalCommit{goalCommitAt(8, goalAt(-24*h))}
			return r
		}, []string{"UNKNOWN: #8 is on main's first-parent history"}, nil},
		{"a genuinely empty week before", func() *goalRecord { return merged().record() },
			[]string{"the week before's: 0.00", "which cannot fail after a week before with no merges",
				"main's first-parent history at origin/main: 1 pull requests committed in the week before or the window, 1 judged against the merged searches, 0 reached by main after the newest merge they list"},
			[]string{"is on main's first-parent history", "first-parent history at origin/main ends", "history was not read"}},
		{"a window merge main reached before a merge the window's search lists", func() *goalRecord {
			return older(merged().record(), goalCommitAt(7, goalAt(h)))
		}, []string{"UNKNOWN: #7 is on main's first-parent history at origin/main (commit 000000000000, committed 2026-12-09T06:00:00Z) and in neither GitHub merged search"}, nil},
		{"a pull request main reached after the newest merge the searches list", func() *goalRecord {
			return newer(merged().record(), goalCommitAt(7, goalAt(3*h)))
		}, []string{"1 judged against the merged searches, 1 reached by main after the newest merge they list"}, []string{"UNKNOWN: #7 is on main's"}},
		{"a merge committed in the week before that the window's search lists", func() *goalRecord {
			b := merged()
			b.r.MainHistory = &goalHistory{Ref: "origin/main", Tip: goalAt(8 * 24 * h), Bottom: goalAt(-30 * 24 * h), Commits: []goalCommit{goalCommitAt(1, goalAt(-20*time.Minute))}}
			return b.record()
		}, nil, []string{"UNKNOWN: #1 is on main's"}},
		{"a merge committed in the week before that merged after the window's end by its facts", func() *goalRecord {
			b := newGoalBuild().pr(5, 5, goalAt(-3*24*h), goalAt(7*24*h+2*h))
			b.r.MainHistory = &goalHistory{Ref: "origin/main", Tip: goalAt(8 * 24 * h), Bottom: goalAt(-30 * 24 * h), Commits: []goalCommit{goalCommitAt(5, goalAt(-24*h))}}
			return b.record()
		}, []string{"1 judged against the merged searches"}, []string{"UNKNOWN: #5 is on main's"}},
		{"commits outside the two weeks", func() *goalRecord {
			return older(newer(merged().record(), goalCommitAt(96, goalAt(7*24*h+h))), goalCommitAt(95, goalAt(-8*24*h)))
		}, []string{"main's first-parent history at origin/main: 1 pull requests committed in the week before or the window"}, []string{"UNKNOWN: #95", "UNKNOWN: #96"}},
		{"a direct push", func() *goalRecord {
			return older(merged().record(), goalCommit{SHA: "d1rect" + strings.Repeat("0", 34), CommittedAt: goalAt(h)})
		}, []string{"direct pushes to main, not counted: d1rect000000 (2026-12-09T06:00:00Z)"}, []string{"UNKNOWN: #0"}},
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
		{"a history that stops short, as a shallow clone does, over an empty week-before search", func() *goalRecord {
			b := newGoalBuild()
			r := b.record()
			r.MergedBefore = []int{}
			r.MainHistory = &goalHistory{Ref: "origin/main", Tip: goalAt(8 * 24 * h), Bottom: goalAt(-7*24*h - 23*h), Commits: []goalCommit{}}
			return r
		}, []string{"UNKNOWN: main's first-parent history at origin/main stops at a commit of 2026-12-01T06:00:00Z, not a day before the week before's start 2026-12-02T05:00:00Z: the checkout is shallow or the ref is a range; fetch the whole history"}, nil},
		{"a history recorded with no bottom", func() *goalRecord {
			r := newGoalBuild().record()
			r.MainHistory.Bottom = time.Time{}
			return r
		}, []string{"UNKNOWN: main's first-parent history at origin/main stops at a commit of 0001-01-01T00:00:00Z"}, nil},
		{"a history recorded with no commit list", func() *goalRecord {
			r := newGoalBuild().record()
			r.MainHistory.Commits = nil
			return r
		}, []string{"UNKNOWN: main's first-parent history at origin/main was recorded with no commit list"}, nil},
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

// goalGit runs git in dir with a fixed identity and no user or system configuration; env adds to its
// environment.
func goalGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), append([]string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}, env...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// goalGitDate is the environment that dates a commit at at.
func goalGitDate(at time.Time) []string {
	date := at.UTC().Format(time.RFC3339)
	return []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}
}

// goalGitRepo makes a git repository with one first-parent commit for each subject, committed at
// its time, in order, and refs/remotes/origin/main at the last; it returns the directory.
func goalGitRepo(t *testing.T, commits []struct {
	subject string
	at      time.Time
}) string {
	t.Helper()
	dir := t.TempDir()
	goalGit(t, dir, nil, "init", "-q", "-b", "main")
	for _, c := range commits {
		goalGit(t, dir, goalGitDate(c.at), "commit", "-q", "--allow-empty", "-m", c.subject)
	}
	goalGit(t, dir, nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	return dir
}

// goalMainHistory reads the first-parent history of the ref, newest first, keeping the commits
// committed from the week before's start to the window's end, out of committer-date order as the
// queue writes it, each with the pull request its subject ends with, and the tip's committer date;
// a commit only a merge's second parent reaches is not main's. A ref git cannot read, or one that
// would read as an option, is a read error naming it.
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
	})
	// A side branch, merged: its commit (#77) is no first-parent commit, and the merge (#78) is.
	goalGit(t, dir, nil, "checkout", "-q", "-b", "side")
	goalGit(t, dir, goalGitDate(from.Add(5*time.Hour)), "commit", "-q", "--allow-empty", "-m", "on a side branch (#77)")
	goalGit(t, dir, nil, "checkout", "-q", "main")
	goalGit(t, dir, goalGitDate(from.Add(6*time.Hour)), "merge", "-q", "--no-ff", "-m", "merge the side branch (#78)", "side")
	goalGit(t, dir, goalGitDate(end.Add(time.Hour)), "commit", "-q", "--allow-empty", "-m", "after the window (#6)")
	goalGit(t, dir, nil, "update-ref", "refs/remotes/origin/main", "HEAD")
	h := goalMainHistory(t.Context(), dir, "origin/main", from.Add(-goalWeek), end)
	if h == nil || h.ReadError != "" || !h.Tip.Equal(end.Add(time.Hour)) || h.Ref != "origin/main" {
		t.Fatalf("history %+v; want origin/main read, its tip at %v", h, end.Add(time.Hour))
	}
	if !h.Bottom.Equal(from.Add(-8 * 24 * time.Hour)) {
		t.Errorf("history's bottom %v; want the root commit's %v", h.Bottom, from.Add(-8*24*time.Hour))
	}
	var got []string
	for _, c := range h.Commits {
		if len(c.SHA) != 40 {
			t.Errorf("commit %+v has no full sha", c)
		}
		got = append(got, fmt.Sprintf("%d@%s", c.Number, c.CommittedAt.UTC().Format(time.RFC3339)))
	}
	want := []string{"78@2026-12-10T06:00:00Z", "5@2026-12-10T04:00:00Z", "3@2026-12-10T02:00:00Z", "4@2026-12-10T03:00:00Z", "0@2026-12-10T01:00:00Z", "2@2026-12-09T00:00:00Z"}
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
	// A shallow clone's walk stops at its boundary with exit 0: its bottom is the boundary, after the
	// week before's start, and the check is UNKNOWN rather than a history that judges nothing.
	shallow := filepath.Join(t.TempDir(), "shallow")
	goalGit(t, filepath.Dir(shallow), nil, "clone", "-q", "--depth", "2", "file://"+dir, shallow)
	sh := goalMainHistory(t.Context(), shallow, "origin/main", from.Add(-goalWeek), end)
	if sh == nil || sh.ReadError != "" || !sh.Bottom.After(from.Add(-goalWeek)) {
		t.Fatalf("shallow history %+v; want a bottom after the week before's start %v", sh, from.Add(-goalWeek))
	}
	r := newGoalBuild().record()
	r.From, r.Days, r.MergedBefore, r.MainHistory = from, 2, []int{}, sh
	var out result
	goalCheckHistory(r, &out)
	if !slices.ContainsFunc(out.unknown, func(u string) bool { return strings.Contains(u, "the checkout is shallow or the ref is a range") }) {
		t.Errorf("a shallow history read %+v; want UNKNOWN naming the short walk", out)
	}
}
