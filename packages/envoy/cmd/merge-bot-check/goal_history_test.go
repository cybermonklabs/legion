package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// goalCommitAt is the squash commit of pull request number, committed and merged into main at at,
// with GitHub's GET /repos/{repo}/commits/{sha}/pulls answer read: that pull request, its merge
// commit the commit.
func goalCommitAt(number int, at time.Time) goalCommit {
	return goalMergeAt(number, at, at)
}

// goalMergeAt is the squash commit of pull request number committed at committed, its pull request
// merged into main at merged.
func goalMergeAt(number int, committed, merged time.Time) goalCommit {
	sha := fmt.Sprintf("%040d", number)
	return goalCommit{SHA: sha, CommittedAt: committed,
		Pulls: []goalCommitPull{{Number: number, MergedAt: merged, Base: goalMainBranch, MergeCommitSHA: sha}}, PullsRead: true}
}

// goalPushAt is a direct push committed at at: GitHub's commits/pulls answer for it names no merged
// pull request.
func goalPushAt(sha string, at time.Time) goalCommit {
	return goalCommit{SHA: sha + strings.Repeat("0", 40-len(sha)), CommittedAt: at, PullsRead: true}
}

// Merges into main are read from main's own first-parent history: a pull request merged into main
// when its merge commit (merge_commit_sha) is a first-parent commit, whatever its base, in the
// window its merged_at falls in. GitHub's GET /repos/{repo}/commits/{sha}/pulls answer for each
// commit cross-checks it: it must name exactly one merged pull request, whose merge commit is that
// commit. No merged pull request, a direct push, several, one whose merge commit is another commit
// or that carries no merge_commit_sha, an answer not read, or a read that failed is UNKNOWN for the
// count, which is then not judged. The walk ends at its boundary, the first commit whose pull
// request merged before the week before's start, so a merge counts however long before it its
// commit was made, and a direct push committed before the week before's start counts for neither
// week. Each merge into main must be listed by one of GitHub's merged searches, so an empty
// week-before search over a week whose history has merges is UNKNOWN, never a floor of 0, while a
// genuinely empty week, its history empty too, keeps R10's floor of 0. History not read, not
// readable, whose tip is older than the window's end or with no boundary is UNKNOWN. Each record is
// replayed through goal --from-file.
func TestGoalCountsMergesFromMainsFirstParentHistory(t *testing.T) {
	t.Parallel()
	const h = time.Hour
	merged := func() *goalBuild {
		return newGoalBuild().pr(1, 1, goalAt(-h), goalAt(2*h)).group("ready", goalAt(h), goalIn(1))
	}
	with := func(r *goalRecord, c ...goalCommit) *goalRecord {
		r.MainHistory.Commits = append(r.MainHistory.Commits, c...)
		slices.SortStableFunc(r.MainHistory.Commits, func(a, b goalCommit) int { return b.CommittedAt.Compare(a.CommittedAt) })
		return r
	}
	for _, tc := range []struct {
		name         string
		build        func() *goalRecord
		want, absent []string
	}{
		{"an empty week-before search over a week whose history has merges", func() *goalRecord {
			return with(merged().record(), goalCommitAt(91, goalAt(-2*24*h)), goalCommitAt(90, goalAt(-3*24*h)))
		}, []string{
			"UNKNOWN: #90 merged into main at 2026-12-06T05:00:00Z with its merge commit on main's first-parent history at origin/main, and neither GitHub merged search lists it",
			"UNKNOWN: #91 merged into main at 2026-12-07T05:00:00Z",
		}, nil},
		{"both searches empty over a week before whose history has merges", func() *goalRecord {
			return with(newGoalBuild().record(), goalCommitAt(90, goalAt(-3*24*h)))
		}, []string{"UNKNOWN: #90 merged into main at 2026-12-06T05:00:00Z"}, nil},
		{"a window merge the window's search lacks", func() *goalRecord {
			return with(merged().record(), goalCommitAt(7, goalAt(3*h)))
		}, []string{"UNKNOWN: #7 merged into main at 2026-12-09T08:00:00Z with its merge commit on main's first-parent history at origin/main, and neither GitHub merged search lists it"}, nil},
		{"a genuinely empty week before", func() *goalRecord { return merged().record() },
			[]string{"the week before's: 0.00", "which cannot fail after a week before with no merges",
				"merges into main on main's first-parent history at origin/main: 0 in the week before, 1 in the window"},
			[]string{"neither GitHub merged search", "first-parent history at origin/main ends", "history was not read"}},
		{"a commit of the window whose pull request merged after the window's end", func() *goalRecord {
			return with(merged().record(), goalMergeAt(5, goalAt(7*24*h-h), goalAt(7*24*h+2*h)))
		}, []string{"0 in the week before, 1 in the window"}, []string{"UNKNOWN: #5"}},
		{"a commit of the day before whose pull request merged in the week before", func() *goalRecord {
			r := merged().record()
			r.MergedBefore = []int{92}
			return with(r, goalMergeAt(92, goalAt(-7*24*h-3*h), goalAt(-7*24*h+2*h)))
		}, []string{"1 in the week before, 1 in the window", "the week before's: 0.14"}, []string{"UNKNOWN: #92"}},
		// The merge queue committed a group before main reached it. The walk ends by merged_at, so
		// a week-before merge committed 33 hours earlier counts.
		{"a week-before merge committed 33 hours before it merged", func() *goalRecord {
			r := merged().record()
			r.MergedBefore = []int{93}
			return with(r, goalMergeAt(93, goalAt(-7*24*h-32*h), goalAt(-7*24*h+h)))
		}, []string{"1 in the week before, 1 in the window", "the week before's: 0.14"}, []string{"UNKNOWN: #93", "UNKNOWN: commit"}},
		// The boundary has a minute of slack: #96, merged 30 seconds before the week before's start,
		// is no boundary, so #97 below it, merged 10 seconds after that start by GitHub's clock,
		// still counts in the week before.
		{"a merge within the boundary's minute of slack", func() *goalRecord {
			r := merged().record()
			r.MergedBefore = []int{97}
			return with(r, goalMergeAt(96, goalAt(-7*24*h-30*time.Second), goalAt(-7*24*h-30*time.Second)),
				goalMergeAt(97, goalAt(-7*24*h-40*time.Second), goalAt(-7*24*h+10*time.Second)))
		}, []string{"1 in the week before, 1 in the window", "the week before's: 0.14"}, []string{"UNKNOWN: #97", "UNKNOWN: commit"}},
		// A commit committed after the window's end merged after it: even with its answer unread, it
		// is no merge of the two weeks.
		{"a commit committed after the window's end with its answer unread", func() *goalRecord {
			return with(merged().record(), goalCommit{SHA: strings.Repeat("c", 40), CommittedAt: goalAt(7*24*h + h)})
		}, []string{"0 in the week before, 1 in the window"}, []string{"UNKNOWN: commit cccccccccccc"}},
		{"a window merge the search lists whose facts are missing", func() *goalRecord {
			r := merged().record()
			r.Merged = append(r.Merged, 7)
			return with(r, goalCommitAt(7, goalAt(3*h)))
		}, []string{"UNKNOWN: #7 is in GitHub's merged search of the window and has no GitHub facts"}, []string{"neither GitHub merged search"}},
		{"a merge of the week before into another branch, which its search lists", func() *goalRecord {
			r := merged().record()
			r.MergedBefore = []int{90, 91}
			return with(r, goalCommitAt(90, goalAt(-3*24*h)))
		}, []string{"1 in the week before, 1 in the window", "the week before's: 0.14"}, []string{"UNKNOWN: #91", "UNKNOWN: #90"}},
		{"a merge of the day before the week before", func() *goalRecord {
			return with(merged().record(), goalCommitAt(95, goalAt(-7*24*h-2*h)))
		}, []string{"0 in the week before, 1 in the window"}, []string{"UNKNOWN: #95"}},
		{"a direct push in the window", func() *goalRecord {
			return with(merged().record(), goalPushAt("d1rect", goalAt(h)))
		}, []string{
			"UNKNOWN: commit d1rect000000 (committed 2026-12-09T06:00:00Z) on main's first-parent history at origin/main is the merge commit of no pull request: a direct push, which the count of merges into main cannot place",
			"merges a day: UNKNOWN (main's first-parent history does not place every merge into main)",
		}, []string{"FAIL: merges a day"}},
		{"a direct push of the day before the week before", func() *goalRecord {
			return with(merged().record(), goalPushAt("d1rect", goalAt(-7*24*h-2*h)))
		}, []string{"0 in the week before, 1 in the window"}, []string{"UNKNOWN: commit d1rect"}},
		{"a commit whose pull request could not be read", func() *goalRecord {
			return with(merged().record(), goalCommit{SHA: strings.Repeat("e", 40), CommittedAt: goalAt(h), PullsError: "GitHub GET /repos/acme/widgets/commits/eee/pulls: HTTP 502"})
		}, []string{"UNKNOWN: commit eeeeeeeeeeee (committed 2026-12-09T06:00:00Z) on main's first-parent history at origin/main: its pull request could not be read: GitHub GET /repos/acme/widgets/commits/eee/pulls: HTTP 502"}, nil},
		{"a commit whose pull request was not read", func() *goalRecord {
			return with(merged().record(), goalCommit{SHA: strings.Repeat("f", 40), CommittedAt: goalAt(-7*24*h - 3*h)})
		}, []string{"UNKNOWN: commit ffffffffffff (committed 2026-12-02T02:00:00Z) on main's first-parent history at origin/main: its pull request was not read"}, nil},
		{"a commit GitHub names two merged pull requests for", func() *goalRecord {
			c := goalCommitAt(7, goalAt(3*h))
			c.Pulls = append(c.Pulls, goalCommitPull{Number: 8, MergedAt: goalAt(3 * h), Base: goalMainBranch, MergeCommitSHA: c.SHA})
			return with(merged().record(), c)
		}, []string{"UNKNOWN: commit 000000000000 (committed 2026-12-09T08:00:00Z) on main's first-parent history at origin/main: GitHub names merged pull requests #7, #8 for it, not one",
			"merges a day: UNKNOWN"}, []string{"FAIL: merges a day"}},
		{"a commit whose pull request gives another merge commit", func() *goalRecord {
			c := goalCommitAt(7, goalAt(3*h))
			c.Pulls[0].MergeCommitSHA = strings.Repeat("9", 40)
			return with(merged().record(), c)
		}, []string{"UNKNOWN: commit 000000000000 (committed 2026-12-09T08:00:00Z) on main's first-parent history at origin/main: GitHub names merged pull request #7 for it, whose merge commit is 999999999999"}, nil},
		{"a commit whose pull request carries no merge commit", func() *goalRecord {
			c := goalCommitAt(7, goalAt(3*h))
			c.Pulls[0].MergeCommitSHA = ""
			return with(merged().record(), c)
		}, []string{"UNKNOWN: commit 000000000000 (committed 2026-12-09T08:00:00Z) on main's first-parent history at origin/main: GitHub names merged pull request #7 for it with no merge_commit_sha"}, nil},
		{"history not read", func() *goalRecord {
			r := merged().record()
			r.MainHistory = nil
			return r
		}, []string{"UNKNOWN: main's first-parent history was not read", "merges a day: UNKNOWN"}, nil},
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
		{"a history that stops short of the boundary, as a shallow clone does, over an empty week-before search", func() *goalRecord {
			r := newGoalBuild().record()
			r.MergedBefore = []int{}
			r.MainHistory = &goalHistory{Ref: "origin/main", Tip: goalAt(8 * 24 * h), Commits: []goalCommit{goalCommitAt(94, goalAt(-7*24*h+h))}}
			return r
		}, []string{"UNKNOWN: main's first-parent history at origin/main holds no commit whose pull request merged before the week before's start 2026-12-02T05:00:00Z: the checkout is shallow, the ref is a range, or GitHub's commits/pulls answers were not read; fetch the whole history"}, nil},
		{"a boundary whose answer was not read", func() *goalRecord {
			r := newGoalBuild().record()
			last := &r.MainHistory.Commits[len(r.MainHistory.Commits)-1]
			last.Pulls, last.PullsRead = nil, false
			return r
		}, []string{"UNKNOWN: main's first-parent history at origin/main holds no commit whose pull request merged before the week before's start"}, nil},
		{"a merge older than the boundary is never read", func() *goalRecord {
			r := merged().record()
			r.MainHistory.Commits = append(r.MainHistory.Commits, goalCommit{SHA: strings.Repeat("a", 40), CommittedAt: goalAt(-40 * 24 * h), PullsError: "not read below the boundary"})
			return r
		}, []string{"0 in the week before, 1 in the window"}, []string{"UNKNOWN: commit", "UNKNOWN: main's first-parent"}},
		{"a history recorded with no commit list", func() *goalRecord {
			r := newGoalBuild().record()
			r.MainHistory.Commits = nil
			return r
		}, []string{"UNKNOWN: main's first-parent history at origin/main was recorded with no commit list"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			report := replayGoal(t, tc.build(), nil).report()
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

// goalSquashSubject is the end of a squash merge's subject, "(#N)".
var goalSquashSubject = regexp.MustCompile(`\(#([0-9]+)\)$`)

// goalGitSubjectNumbers is, by sha, the pull request number each commit of dir's origin/main ends
// its subject with, "(#N)"; a commit with none is left out.
func goalGitSubjectNumbers(t *testing.T, dir string) map[string]int {
	t.Helper()
	cmd := exec.Command("git", "log", "--format=%H %s", "origin/main", "--")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git log in %s: %v", dir, err)
	}
	numbers := map[string]int{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		sha, subject, _ := strings.Cut(line, " ")
		if m := goalSquashSubject.FindStringSubmatch(subject); m != nil {
			numbers[sha], _ = strconv.Atoi(m[1])
		}
	}
	return numbers
}

// goalMainHistory reads the first-parent history of the ref, newest first, keeping every commit
// committed before the window's end, out of committer-date order as the queue writes it, and the
// tip's committer date; a commit only a merge's second parent reaches is not main's. A ref git
// cannot read, or one that would read as an option, is a read error naming it.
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
	h := goalMainHistory(t.Context(), dir, "origin/main", end)
	if h == nil || h.ReadError != "" || !h.Tip.Equal(end.Add(time.Hour)) || h.Ref != "origin/main" {
		t.Fatalf("history %+v; want origin/main read, its tip at %v", h, end.Add(time.Hour))
	}
	subjects := goalGitSubjectNumbers(t, dir)
	var got []string
	for _, c := range h.Commits {
		if len(c.SHA) != 40 {
			t.Errorf("commit %+v has no full sha", c)
		}
		got = append(got, fmt.Sprintf("%d@%s", subjects[c.SHA], c.CommittedAt.UTC().Format(time.RFC3339)))
	}
	want := []string{"78@2026-12-10T06:00:00Z", "5@2026-12-10T04:00:00Z", "3@2026-12-10T02:00:00Z", "4@2026-12-10T03:00:00Z", "0@2026-12-10T01:00:00Z", "2@2026-12-09T00:00:00Z", "1@2026-12-02T00:00:00Z"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("commits %v; want %v", got, want)
	}
	for _, ref := range []string{"origin/nothing", "--output=" + filepath.Join(dir, "written")} {
		h := goalMainHistory(t.Context(), dir, ref, end)
		if h == nil || h.ReadError == "" || h.Commits != nil || !strings.Contains(h.ReadError, ref) {
			t.Errorf("ref %q read %+v; want a read error naming it and no commits", ref, h)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "written")); !os.IsNotExist(err) {
		t.Errorf("a ref read as git's --output option: %v", err)
	}
	// A shallow clone's walk stops with exit 0 above the boundary: with every answer read, no commit's
	// pull request merged before the week before's start, and the check is UNKNOWN rather than a
	// history that judges nothing.
	shallow := filepath.Join(t.TempDir(), "shallow")
	goalGit(t, filepath.Dir(shallow), nil, "clone", "-q", "--depth", "2", "file://"+dir, shallow)
	sh := goalMainHistory(t.Context(), shallow, "origin/main", end)
	if sh == nil || sh.ReadError != "" || len(sh.Commits) == 0 {
		t.Fatalf("shallow history %+v; want commits read", sh)
	}
	for i, c := range sh.Commits {
		sh.Commits[i] = goalMergeCommit(subjects[c.SHA], goalMainBranch, c.SHA, c.CommittedAt)
	}
	r := newGoalBuild().record()
	r.From, r.Days, r.MergedBefore, r.MainHistory = from, 2, []int{}, sh
	var out result
	goalCheckHistory(r, &out)
	if !slices.ContainsFunc(out.unknown, func(u string) bool { return strings.Contains(u, "the checkout is shallow, the ref is a range") }) {
		t.Errorf("a shallow history read %+v; want UNKNOWN naming the short walk", out)
	}
}

// GitHub's commits/pulls answer is read as one page of 100: 99 merged pull requests are the whole
// answer, and a full page of 100 may not be, so it is an error naming the commit, never 100 pull
// requests read as all of them.
func TestGoalCommitPullsRefusesAFullPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rows int
		err  string
	}{
		{99, ""},
		{100, "GitHub GET /repos/acme/widgets/commits/abc/pulls answers a full page of 100 pull requests"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rows := make([]map[string]any, tc.rows)
			for i := range rows {
				rows[i] = map[string]any{"number": i + 1, "merged_at": "2026-12-09T07:00:00Z", "merge_commit_sha": "abc", "base": map[string]string{"ref": "main"}}
			}
			_ = json.NewEncoder(w).Encode(rows)
		}))
		client := apiClient{http: server.Client(), github: server.URL}
		pulls, err := client.commitPulls(t.Context(), "acme/widgets", "abc")
		server.Close()
		if tc.err == "" && (err != nil || len(pulls) != tc.rows) || tc.err != "" && (err == nil || err.Error() != tc.err || pulls != nil) {
			t.Errorf("%d rows gave %d pull requests and %v; want %q", tc.rows, len(pulls), err, tc.err)
		}
	}
}
