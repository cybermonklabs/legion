package sim

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The repository of these fixtures and the pull request of each merger of it.
const (
	conflictRepo = "acme/repo-1"
	firstPull    = 10
	secondPull   = 20
	thirdPull    = 30
)

// conflictWindow is the window of these tests: the fixtures' day with slots of the cap, a
// repository whose base branch takes four first-parent commits, each at the moment GitHub
// merged it and with an earlier committer's moment, and two paths a commit or a head may
// change. The commit c3 is the one that tells the two moments apart: a committer wrote it at
// 12:08 and GitHub merged it at 13:30, so it is the base of no read before 13:30.
func conflictWindow(t *testing.T, slots int, issues ...*window.Issue) window.Window {
	t.Helper()
	w := fixtureWindow(t, slots, issues...)
	w.Paths = []string{"a.go", "b.go"}
	w.PathSets = [][]int{{0}, {1}}
	w.Repositories = map[string]*window.Repository{conflictRepo: {
		BaseBranch: "main",
		BaseCommits: []window.BaseCommit{
			{SHA: "c0", At: at(t, "09:00"), Committed: at(t, "08:55"), PathSet: 1},
			{SHA: "c1", At: at(t, "11:05"), Committed: at(t, "11:00"), PathSet: 0},
			{SHA: "c2", At: at(t, "12:05"), Committed: at(t, "12:00"), PathSet: 0},
			{SHA: "c3", At: at(t, "13:30"), Committed: at(t, "12:08"), PathSet: 0},
		},
	}}
	return w
}

// merger is one issue of these fixtures whose recorded work implements for an hour from ten
// o'clock and merges for half an hour after it, with its pull request on the fixtures'
// repository: a rule that moves its start moves the read of its merge state with it.
func merger(t *testing.T, key string) *window.Issue {
	t.Helper()
	iss := fixtureIssue(t, key, "10:00",
		work(t, phase.Implementing, "10:00", "11:00"),
		work(t, phase.Merging, "11:00", "11:30"))
	iss.Repo = conflictRepo
	return iss
}

// reads gives the issue the daemon's recorded reads of its pull request's merge state.
func reads(iss *window.Issue, each ...window.MergeStateRead) *window.Issue {
	iss.Timeline.MergeStateReads = append(iss.Timeline.MergeStateReads, each...)
	return iss
}

// stateRead is one recorded read of a pull request's merge state at a moment of the fixtures'
// day, against the head and the base commit the record names, which GitHub answered conflicting
// where conflict says so.
func stateRead(t *testing.T, clock string, pull int, head, base string, conflict bool) window.MergeStateRead {
	t.Helper()
	read := window.MergeStateRead{
		At: at(t, clock), ReadAt: at(t, clock), Repo: conflictRepo, PullRequest: pull,
		HeadSHA: head, Base: "main", BaseSHA: base, Mergeable: "MERGEABLE", MergeState: "clean",
	}
	if conflict {
		read.Mergeable, read.MergeState = "CONFLICTING", "dirty"
	}
	return read
}

// readHead is a head of a pull request that git read: the commit it stands on from 09:30, its
// merge base on the base branch, the paths it changes (a.go alone) and git's verdict of merging
// it with the base at each commit after that merge base that changes a path of its own, oldest
// first.
func readHead(t *testing.T, sha string, verdicts ...window.HeadVerdict) window.PRHead {
	t.Helper()
	return window.PRHead{SHA: sha, At: at(t, "09:30"), MergeBase: "c0", Tip: "c3", PathSet: 0, Verdicts: verdicts}
}

// verdict is git's verdict of a head against the base commit at place of the repository's base
// commits.
func verdict(base int, conflict bool) window.HeadVerdict {
	answer := window.HeadVerdict{Base: base, Conflict: conflict}
	if conflict {
		answer.PathCount = 1
	}
	return answer
}

// pull is one pull request of the fixtures' repository: the issue whose work it is, the heads
// git read of it, and the stays in the merge queue the record shows.
func pull(number int, issue string, heads []window.PRHead, stays ...window.QueueStay) window.PullRequest {
	return window.PullRequest{Number: number, Issue: issue, Base: "main", Heads: heads, QueueStays: stays}
}

// withPulls gives the window's repository its pull requests.
func withPulls(w window.Window, pulls ...window.PullRequest) window.Window {
	w.Repositories[conflictRepo].PullRequests = pulls
	return w
}

// ahead is the issue that stands ahead of the mergers in the line: it reaches todo with them
// and tests until the moment given, holding the cap's one slot until then, so each merger's
// work starts when it gives the slot back. Its recorded stretch ends at that moment, in a
// conflict where conflict says so, which is what the window's own conflict model is fitted on.
func ahead(t *testing.T, until string, conflict bool) *window.Issue {
	t.Helper()
	iss := fixtureIssue(t, "ACME-0", "10:00", work(t, phase.Testing, "10:00", until))
	iss.Repo = conflictRepo
	move := window.PhaseMove{At: at(t, until), From: string(phase.Testing), To: string(phase.Merging), Trigger: "tester_passed"}
	if conflict {
		move = window.PhaseMove{
			At: at(t, until), From: string(phase.Testing), To: string(phase.Implementing),
			Trigger: "conflict", Cause: "conflict",
		}
	}
	iss.Timeline.Moves = []window.PhaseMove{move}
	return iss
}

// twoMergers is the window of two mergers under a cap of two whose pull requests both enter the
// merge queue at 11:10: #10 on the head h1, which leaves it merged at 13:00, and #20 on the head
// second, which leaves it merged at 12:00. The window holds no verdict between the two heads.
func twoMergers(t *testing.T, second window.PRHead) window.Window {
	t.Helper()
	return withPulls(
		conflictWindow(t, 2, merger(t, "ACME-1"), merger(t, "ACME-2")),
		pull(firstPull, "ACME-1", []window.PRHead{readHead(t, "h1")},
			window.QueueStay{Entered: at(t, "11:10"), Exited: at(t, "13:00"), Merged: true, ExitCause: "merged"}),
		pull(secondPull, "ACME-2", []window.PRHead{second},
			window.QueueStay{Entered: at(t, "11:10"), Exited: at(t, "12:00"), Merged: true, ExitCause: "merged"}),
	)
}

// movedRead is the window of one merger under a cap of one whose recorded read of its merge
// state, at 11:10 on the head h1 against c1, moves to 12:10, where the base stands at c2: ACME-0
// holds the slot until 11:00, its stretch ending in a conflict where conflict says so. The
// merger's pull request holds the heads given.
func movedRead(t *testing.T, conflict bool, heads ...window.PRHead) window.Window {
	t.Helper()
	return withPulls(
		conflictWindow(t, 1,
			ahead(t, "11:00", conflict),
			reads(merger(t, "ACME-1"), stateRead(t, "11:10", firstPull, "h1", "c1", true))),
		pull(firstPull, "ACME-1", heads),
	)
}

// showDecision is one conflict decision of a run on one line: the moment the run answered it,
// the pull request it is of with the base commit it was read against or the pull request its
// merge would add a conflict to, the answer, how it was decided and, where git's verdicts could
// not answer, why.
func showDecision(d ConflictDecision) string {
	what := fmt.Sprintf("#%d base %s", d.PullRequest, d.Base)
	if d.With != 0 {
		what = fmt.Sprintf("#%d+#%d", d.PullRequest, d.With)
	}
	answer := "clean"
	if d.Conflict {
		answer = "conflict"
	}
	line := fmt.Sprintf("%s %s %s %s", clock(d.At), what, answer, d.Source)
	if d.Reason != "" {
		line += " (" + d.Reason + ")"
	}
	return line
}

// requireDecisions fails t where the run did not answer the conflict questions want names, in
// that order, each written as showDecision writes it.
func requireDecisions(t *testing.T, got Result, want []string) {
	t.Helper()
	lines := make([]string, 0, len(got.Conflicts.Decisions))
	for _, decision := range got.Conflicts.Decisions {
		lines = append(lines, showDecision(decision))
	}
	if !slices.Equal(lines, want) {
		t.Errorf("the run decided\n  %s\nwant\n  %s", strings.Join(lines, "\n  "), strings.Join(want, "\n  "))
	}
}

// A read of a head's merge state that the run's rule does not move keeps the time and the
// outcome the record gave it: the head stands on the commit the record's read names and the
// base branch stands at the commit it names, so the run asks git nothing, and the conflict the
// record holds stands although git's verdict of that head against that base is clean.
func TestAConflictKeepsItsRecordedTimeWhereTheRuleDoesNotMoveTheWait(t *testing.T) {
	t.Parallel()
	w := withPulls(
		conflictWindow(t, 2, reads(merger(t, "ACME-1"), stateRead(t, "11:10", firstPull, "h1", "c1", true))),
		pull(firstPull, "ACME-1", []window.PRHead{readHead(t, "h1", verdict(1, false), verdict(2, false), verdict(3, true))}),
	)
	got := runFixture(t, w, Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Seed: 1})
	requireDecisions(t, got, []string{"11:10:00 #10 base c1 conflict kept-as-recorded"})
	if len(got.Conflicts.Decisions) == 1 {
		if kept := got.Conflicts.Decisions[0]; !kept.Recorded.Equal(at(t, "11:10")) || !kept.At.Equal(kept.Recorded) {
			t.Errorf("the kept conflict falls at %s of a read recorded at %s; want both at 11:10:00",
				clock(kept.At), clock(kept.Recorded))
		}
	}
	if counts := got.Conflicts.Counts[FromRecord]; counts != 1 {
		t.Errorf("the run kept %d conflicts as recorded; want 1", counts)
	}
}

// Where the rule moves the wait of a head, git's verdict of that head against the base the
// branch stands at then decides the conflict, and that base is the first-parent commit GitHub
// had merged by the new moment: at 12:10 the branch stands at c2, which GitHub merged at 12:05,
// and not at c3, which its committer wrote at 12:08 and GitHub merged only at 13:30.
func TestGitsVerdictDecidesAConflictWhereTheRuleMovesTheWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		until string
		want  []string
	}{
		{
			// The issue ahead gives the slot back at 11:00, so the merger implements from
			// 11:00 and reads its merge state at 12:10, against c2: git read that merge clean,
			// although the record's read at 11:10 conflicted.
			name: "the base GitHub had merged by then", until: "11:00",
			want: []string{"12:10:00 #10 base c2 clean git-with-the-base"},
		},
		{
			// The issue ahead holds the slot to 12:30, so the read falls at 13:40, against c3,
			// which git read as a conflict.
			name: "a later base that conflicts", until: "12:30",
			want: []string{"13:40:00 #10 base c3 conflict git-with-the-base"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := withPulls(
				conflictWindow(t, 1,
					ahead(t, row.until, false),
					reads(merger(t, "ACME-1"), stateRead(t, "11:10", firstPull, "h1", "c1", true))),
				pull(firstPull, "ACME-1", []window.PRHead{readHead(t, "h1", verdict(1, false), verdict(2, false), verdict(3, true))}),
			)
			got := runFixture(t, w, Options{Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1})
			requireDecisions(t, got, row.want)
			if counts := got.Conflicts.Counts[FromGitBase]; counts != 1 {
				t.Errorf("git decided %d conflicts against the base; want 1", counts)
			}
		})
	}
}

// The base a pull request is read against is its own base branch's: a commit of another branch
// is no commit of it, though GitHub merged it later. The stack branch stack-ACME-7 took s1 at
// 12:07, after main's c2 at 12:05, and #10 is a pull request into main, so its read moved to
// 12:10 stands on c2, as it does in a window that holds main's commits alone, and git's verdict
// there decides it clean.
func TestAPullRequestIntoMainReadsMainsBaseAndNoLaterCommitOfAStackBranch(t *testing.T) {
	t.Parallel()
	w := withPulls(
		conflictWindow(t, 1,
			ahead(t, "11:00", false),
			reads(merger(t, "ACME-1"), stateRead(t, "11:10", firstPull, "h1", "c1", true))),
		pull(firstPull, "ACME-1", []window.PRHead{readHead(t, "h1", verdict(1, false), verdict(2, false), verdict(3, true))}),
	)
	repo := w.Repositories[conflictRepo]
	for i := range repo.BaseCommits {
		repo.BaseCommits[i].Branch = "main"
	}
	repo.BaseCommits = append(repo.BaseCommits, window.BaseCommit{
		SHA: "s1", At: at(t, "12:07"), Committed: at(t, "12:06"), Branch: "stack-ACME-7", PathSet: 0,
	})
	got := runFixture(t, w, Options{Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1})
	requireDecisions(t, got, []string{"12:10:00 #10 base c2 clean git-with-the-base"})
}

// movedMerger is one issue of these fixtures whose recorded work began an hour after it reached
// the line, where the record's own slots held it: it implements from eleven o'clock for an hour
// and merges for half an hour after that. A rule that hands it a slot at its arrival moves its
// work, and every fact of that work, an hour earlier, and one that holds the slot back moves
// them later.
func movedMerger(t *testing.T, key string) *window.Issue {
	t.Helper()
	iss := fixtureIssue(t, key, "10:00",
		work(t, phase.Implementing, "11:00", "12:00"),
		work(t, phase.Merging, "12:00", "12:30"))
	iss.Repo = conflictRepo
	return iss
}

// replaced is a head git read that replaced an earlier one at the moment given, with the merge
// base, the paths and the verdicts readHead gives.
func replaced(t *testing.T, sha, clock string, verdicts ...window.HeadVerdict) window.PRHead {
	t.Helper()
	head := readHead(t, sha, verdicts...)
	head.At = at(t, clock)
	return head
}

// otherProjectPull is a pull request of another project standing in the fixtures' repository's
// queue: the run orders no work of it, so it stands on the head the record shows at the run's
// own moment.
func otherProjectPull(number int, heads []window.PRHead, stays ...window.QueueStay) window.PullRequest {
	return window.PullRequest{Number: number, Base: "main", OtherProject: true, Heads: heads, QueueStays: stays}
}

// The head a read is decided on is the head of the read itself, which the issue's work reached,
// and not the head the record shows at the run's own moment (R2): a rule that moves the work
// earlier reaches the read before the push that replaced that head, and one that moves it later
// reaches it after the push that followed it. The base alone stands at the run's moment.
func TestAMovedReadIsDecidedOnTheHeadOfTheReadItself(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		slots int
		ahead []*window.Issue
		want  []string
	}{
		{
			// Two slots start the merger at its arrival, an hour before the record's own
			// work, so it reads its merge state at 11:10, where the record still shows h1 and
			// the branch stands at c1. git read h2 against c1 clean, and h1 against it a
			// conflict.
			name: "work moved earlier", slots: 2,
			want: []string{"11:10:00 #10 base c1 clean git-with-the-base"},
		},
		{
			// The issue ahead holds the one slot to 12:30, so the merger implements from 12:30
			// and reads at 13:40, where the record shows h3 and the branch stands at c3. git
			// read h2 against c3 a conflict, and h3 against it clean.
			name: "work moved later", slots: 1, ahead: []*window.Issue{ahead(t, "12:30", false)},
			want: []string{"13:40:00 #10 base c3 conflict git-with-the-base"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			issues := append(row.ahead,
				reads(movedMerger(t, "ACME-1"), stateRead(t, "12:10", firstPull, "h2", "c2", true)))
			w := withPulls(
				conflictWindow(t, row.slots, issues...),
				pull(firstPull, "ACME-1", []window.PRHead{
					readHead(t, "h1", verdict(1, true), verdict(2, true), verdict(3, true)),
					replaced(t, "h2", "12:05", verdict(1, false), verdict(2, false), verdict(3, true)),
					replaced(t, "h3", "13:00", verdict(1, false), verdict(2, false), verdict(3, false)),
				}),
			)
			got := runFixture(t, w, Options{
				Admission: fmt.Sprintf("test-cap+cap=%d", row.slots),
				Merge:     "recorded", Priority: "test-arrival", Seed: 1,
			})
			requireDecisions(t, got, row.want)
			if len(got.Conflicts.Decisions) == 1 {
				if head := got.Conflicts.Decisions[0].Head; head != "h2" {
					t.Errorf("the run decided the read on head %q; want h2, the head of the read itself", head)
				}
			}
		})
	}
}

// The two heads a question between two pull requests is decided on are the heads the work of
// each has reached (R2): a rule that moves an issue's work moves the head of its pull request
// with it, while a pull request of another project, whose work the run orders none of, stands
// on the head the record shows at the run's own moment.
func TestAPairIsDecidedOnTheHeadTheWorkOfEachReached(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		slots int
		ahead []*window.Issue
		heads []window.PRHead
		want  []string
	}{
		{
			// Two slots start the merger at its arrival, so its pull request asks to enter the
			// queue at 11:10, where its work stands at the recorded 12:10 and so on h2,
			// although the record shows h1 at 11:10.
			name: "work moved earlier", slots: 2,
			heads: []window.PRHead{readHead(t, "h1"), replaced(t, "h2", "12:05")},
			want:  []string{"11:10:00 #20+#10 conflict git-between-two-heads"},
		},
		{
			// The issue ahead holds the one slot to 12:30, so the pull request asks at 13:40,
			// where its work stands at 12:10 and so on h2 still, although the record shows h3
			// from 13:30.
			name: "work moved later", slots: 1, ahead: []*window.Issue{ahead(t, "12:30", false)},
			heads: []window.PRHead{readHead(t, "h1"), replaced(t, "h2", "12:05"), replaced(t, "h3", "13:30")},
			want:  []string{"13:40:00 #20+#10 conflict git-between-two-heads"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := withPulls(
				conflictWindow(t, row.slots, append(row.ahead, movedMerger(t, "ACME-2"))...),
				otherProjectPull(firstPull, []window.PRHead{readHead(t, "g1")},
					window.QueueStay{Entered: at(t, "11:00"), Exited: at(t, "14:30"), Merged: true, ExitCause: "merged"}),
				pull(secondPull, "ACME-2", row.heads,
					window.QueueStay{Entered: at(t, "12:10"), Exited: at(t, "14:45"), Merged: true, ExitCause: "merged"}),
			)
			w.Repositories[conflictRepo].HeadSHAs = []string{"g1", "h1", "h2", "h3"}
			w.Repositories[conflictRepo].PairVerdicts = []window.PairVerdict{
				{PR1: secondPull, Head1: 2, PR2: firstPull, Head2: 0, Conflict: true, PathCount: 1},
			}
			got := runFixture(t, w, Options{
				Admission: fmt.Sprintf("test-cap+cap=%d", row.slots),
				Merge:     "test-conflict-queue", Priority: "test-arrival", Seed: 1,
			})
			requireDecisions(t, got, row.want)
			// The moment the decision stands for is the moment of the work the asking pull
			// request's run stands at, which is the moment its head is read at (R2).
			if len(got.Conflicts.Decisions) == 1 {
				if recorded := got.Conflicts.Decisions[0].Recorded; !recorded.Equal(at(t, "12:10")) {
					t.Errorf("the pair stands at the recorded %s; want 12:10:00, where #20's work stood",
						clock(recorded))
				}
			}
		})
	}
}

// A pull request whose issue the run runs no work of has no moment of the record of its own
// work, so its head is the one the record shows at the run's own moment (run.workHead), and a
// question it asks between two heads stands at that moment, which is the moment that head is
// read at (R2).
func TestAPairAPullRequestWithNoWorkAsksStandsAtTheRunsMoment(t *testing.T) {
	t.Parallel()
	// The record shows no work of ACME-2, so its pull request #20 enters the queue at its
	// recorded 11:20 and asks there whether its merge would add a conflict to #10, which
	// stands in the queue from 11:10.
	idle := fixtureIssue(t, "ACME-2", "10:00")
	idle.Repo = conflictRepo
	w := withPulls(
		conflictWindow(t, 2, merger(t, "ACME-1"), idle),
		pull(firstPull, "ACME-1", []window.PRHead{readHead(t, "h1")},
			window.QueueStay{Entered: at(t, "11:10"), Exited: at(t, "13:00"), Merged: true, ExitCause: "merged"}),
		pull(secondPull, "ACME-2", []window.PRHead{readHead(t, "h2")},
			window.QueueStay{Entered: at(t, "11:20"), Exited: at(t, "12:00"), Merged: true, ExitCause: "merged"}),
	)
	w.Repositories[conflictRepo].HeadSHAs = []string{"h1", "h2"}
	w.Repositories[conflictRepo].PairVerdicts = []window.PairVerdict{
		{PR1: secondPull, Head1: 1, PR2: firstPull, Head2: 0, Conflict: true, PathCount: 1},
	}
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=2", Merge: "test-conflict-queue", Priority: "test-arrival", Seed: 1,
	})
	requireDecisions(t, got, []string{"11:20:00 #20+#10 conflict git-between-two-heads"})
	if len(got.Conflicts.Decisions) == 1 {
		if recorded := got.Conflicts.Decisions[0].Recorded; !recorded.Equal(at(t, "11:20")) {
			t.Errorf("the pair stands at the recorded %s; want 11:20:00, the run's own moment, at which #20's head is read",
				clock(recorded))
		}
	}
}

// Two heads that change no path in common are clean with no merge, and that answer is a kind
// of its own, counted apart from the merges git made between two heads (R2): the collection
// merges a pair that shares a path alone, so a pair that shares none needs no merge at all.
func TestTwoHeadsThatChangeNoPathInCommonAreCleanWithNoMerge(t *testing.T) {
	t.Parallel()
	// The second merger's head changes b.go alone, where the first's changes a.go, and the
	// window holds no verdict between the two.
	elsewhere := readHead(t, "h2")
	elsewhere.PathSet = 1
	w := twoMergers(t, elsewhere)
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=2", Merge: "test-conflict-queue", Priority: "test-arrival", Seed: 1,
	})
	requireDecisions(t, got, []string{"11:10:00 #20+#10 clean no-path-in-common"})
	if counts := got.Conflicts.Counts[FromNoSharedPath]; counts != 1 {
		t.Errorf("%d pairs were answered by the paths alone; want 1", counts)
	}
	if counts := got.Conflicts.Counts[FromGitHeads]; counts != 0 {
		t.Errorf("git decided %d pairs between two heads; want none, since it merged neither", counts)
	}
}

// A read the window's git verdicts cannot answer goes to the model fitted on the window's own
// recorded conflicts, which names why git could not answer: the window holds no reading of the
// head, no verdict of it at the base commit the read stands at, a merge landed after the pull
// request's own, or the record holds no pull request of the issue at all.
func TestTheModelDecidesAReadGitCannotAnswer(t *testing.T) {
	t.Parallel()
	unread := window.PRHead{SHA: "h1", At: at(t, "09:30"), PathSet: -1}
	for _, row := range []struct {
		name     string
		heads    []window.PRHead
		conflict bool
		want     []string
	}{
		{
			// No reading of the head: the window holds the head alone, with no merge base, no
			// paths and no verdict.
			name: "git never read the head", heads: []window.PRHead{unread}, conflict: true,
			want: []string{"12:10:00 #10 base c2 conflict the-model (missing)"},
		},
		{
			// A window whose recorded stretches hold no conflict gives a chance of none, so the
			// model reads the moved head as clean.
			name:  "a window that records no conflict",
			heads: []window.PRHead{unread}, conflict: false,
			want: []string{"12:10:00 #10 base c2 clean the-model (missing)"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := movedRead(t, row.conflict, row.heads...)
			got := runFixture(t, w, Options{Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1})
			requireDecisions(t, got, row.want)
			if counts := got.Conflicts.Counts[FromModel]; counts != 1 {
				t.Errorf("the window's model decided %d conflicts; want 1", counts)
			}
		})
	}
}

// Git answers a read of a merge state by its verdict at the last commit of the head's chain, at
// or before the base in force, that touches the head: that verdict is git's merge with the base
// in force, the base the decision names, since every earlier commit of the chain is in it. So a
// window missing the verdict of an earlier touching base — a merge a collection left to a resume,
// or one a cap skipped — is answered by git all the same.
//
// Where the window holds no verdict at that last touching base itself, whether the merges it
// holds stand before it or after it, the model decides the read: the verdict of an earlier
// touching base is the merge with a base the read does not stand at, and no answer to what the
// run asked.
func TestGitAnswersAReadByTheVerdictAtItsLastTouchingBase(t *testing.T) {
	t.Parallel()
	// At 12:10 the base branch stands at c2, and the head's chain touches c1 and c2: c2 is the
	// last touching base at or before it, and c3 is past it.
	for _, row := range []struct {
		name   string
		heads  []window.PRHead
		source ConflictSource
		want   []string
	}{
		{
			name:   "the verdict at the last touching base, with an earlier merge left",
			heads:  []window.PRHead{readHead(t, "h1", verdict(2, true))},
			source: FromGitBase,
			want:   []string{"12:10:00 #10 base c2 conflict git-with-the-base"},
		},
		{
			name:   "the last touching base left, and a later one merged",
			heads:  []window.PRHead{readHead(t, "h1", verdict(3, false))},
			source: FromModel,
			want:   []string{"12:10:00 #10 base c2 conflict the-model (no-verdict)"},
		},
		{
			name:   "the last touching base left, and an earlier one merged",
			heads:  []window.PRHead{readHead(t, "h1", verdict(1, false))},
			source: FromModel,
			want:   []string{"12:10:00 #10 base c2 conflict the-model (no-verdict)"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := movedRead(t, true, row.heads...)
			got := runFixture(t, w, Options{Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1})
			requireDecisions(t, got, row.want)
			if counts := got.Conflicts.Counts[row.source]; counts != 1 {
				t.Errorf("%d conflicts were decided by %s; want the one read of the merge state", counts, row.source)
			}
		})
	}
}

// A read of an issue whose repository holds a merge of its own pull request after the merges
// the run's base took goes to the model as well, and so does one of an issue the record holds
// no pull request of.
func TestTheModelDecidesAReadOfAMergeThatLandedOrOfNoPullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		pulls []window.PullRequest
		reads []window.MergeStateRead
		want  []string
	}{
		{
			// The pull request's own merge is c1, and by 12:10 the base has taken c2 after it.
			name: "a merge after the pull request's own",
			pulls: []window.PullRequest{{
				Number: firstPull, Issue: "ACME-1", Base: "main", MergeCommit: "c1",
				Heads: []window.PRHead{readHead(t, "h1", verdict(2, false), verdict(3, true))},
			}},
			reads: []window.MergeStateRead{stateRead(t, "11:10", firstPull, "h1", "c1", true)},
			want:  []string{"12:10:00 #10 base c2 conflict the-model (after-merge)"},
		},
		{
			// The record holds no pull request numbered 99, so no read of it ever ran.
			name:  "no pull request of the record",
			pulls: nil,
			reads: []window.MergeStateRead{stateRead(t, "11:10", 99, "h9", "c1", true)},
			want:  []string{"12:10:00 #99 base c2 conflict the-model (never-ran)"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := withPulls(
				conflictWindow(t, 1, ahead(t, "11:00", true), reads(merger(t, "ACME-1"), row.reads...)),
				row.pulls...,
			)
			got := runFixture(t, w, Options{Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1})
			requireDecisions(t, got, row.want)
		})
	}
}

// Two pull requests standing in one queue conflict by git's merge of their two heads: the rule
// asks the run whether the merge of the one would add a conflict to the other, the window's
// pair verdict answers, and the entry the answer holds waits for the other to leave the queue.
func TestTwoPullRequestsOfOneQueueConflictByTheirHeadsVerdict(t *testing.T) {
	t.Parallel()
	w := twoMergers(t, readHead(t, "h2"))
	w.Repositories[conflictRepo].HeadSHAs = []string{"h1", "h2"}
	w.Repositories[conflictRepo].PairVerdicts = []window.PairVerdict{
		{PR1: secondPull, Head1: 1, PR2: firstPull, Head2: 0, Conflict: true, PathCount: 1},
	}
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=2", Merge: "test-conflict-queue", Priority: "test-arrival", Seed: 1,
	})
	requireDecisions(t, got, []string{"11:10:00 #20+#10 conflict git-between-two-heads"})
	// #10 entered at 11:10 and leaves at the recorded 13:00; #20, whose merge would add a
	// conflict to it, waits for it, enters at 13:00 and leaves at once, since the record ends
	// its stay before then. Its issue is done when its pull request leaves the queue.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
		"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
	})
	if counts := got.Conflicts.Counts[FromGitHeads]; counts != 1 {
		t.Errorf("git decided %d conflicts between two heads; want 1", counts)
	}
}

// Two pull requests of one merge window conflict by git's merge of their two heads as well:
// the window holds the entry of the pull request of lower delivery rank while the one above
// it, whose merge it would add a conflict to, has not merged, although that one stands in no
// queue yet, which is what sets the window's question apart from the queue's.
func TestTwoPullRequestsOfOneMergeWindowConflictByTheirHeadsVerdict(t *testing.T) {
	t.Parallel()
	// The record shows the first merger merging from eleven o'clock and its pull request
	// entering the queue at one, so between the two nothing of it stands in the queue and the
	// window holds the second merger out on its rank alone.
	first := merger(t, "ACME-1")
	first.Timeline.Segments[1] = work(t, phase.Merging, "11:00", "13:30")
	w := withPulls(
		conflictWindow(t, 2, first, merger(t, "ACME-2")),
		pull(firstPull, "ACME-1", []window.PRHead{readHead(t, "h1")},
			window.QueueStay{Entered: at(t, "13:00"), Exited: at(t, "13:30"), Merged: true, ExitCause: "merged"}),
		pull(secondPull, "ACME-2", []window.PRHead{readHead(t, "h2")},
			window.QueueStay{Entered: at(t, "11:10"), Exited: at(t, "12:00"), Merged: true, ExitCause: "merged"}),
	)
	w.Repositories[conflictRepo].HeadSHAs = []string{"h1", "h2"}
	w.Repositories[conflictRepo].PairVerdicts = []window.PairVerdict{
		{PR1: firstPull, Head1: 0, PR2: secondPull, Head2: 1, Conflict: true, PathCount: 2},
	}
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=2", Merge: "test-conflict-window", Priority: "test-arrival", Seed: 1,
	})
	// The window asks of #20 at 11:10, when it asks to enter; from 13:30, when #10 has merged,
	// the answer holds it no longer, and it enters and leaves at once, since the record ends
	// its stay before then.
	requireDecisions(t, got, []string{"11:10:00 #20+#10 conflict git-between-two-heads"})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "13:30"),
		"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "13:30"),
	})
}

// A run's output counts each kind of conflict decision, naming every kind whether the run
// reached it or not: the reads it kept as the record gave them, those git decided against the
// base, those git decided between two heads, those the paths of two heads answered, and those
// the model decided. It names once which model that was: the window's own, fitted on its
// recorded conflicts, or the one the caller gave, which R5's forecast fits on the other
// windows. It counts the reads of the daemon's own log apart from those its reader built.
func TestTheOutputCountsEachKindOfConflictDecision(t *testing.T) {
	t.Parallel()
	build := func() window.Window {
		// Under a cap of one the first merger runs at its recorded times and its read stands as
		// the record gave it; the second starts when the first gives the slot back at 11:00, so
		// its read moves to 12:20 and git decides it against c2; the third starts at 12:00 and
		// its read moves to 13:10, where the window holds no reading of its head, so the model
		// decides it. The first two pull requests enter one queue, and git's verdict between
		// their heads decides whether the one may enter while the other stands in it.
		w := withPulls(
			conflictWindow(t, 1,
				reads(merger(t, "ACME-1"), stateRead(t, "11:10", firstPull, "h1", "c1", true)),
				reads(merger(t, "ACME-2"), stateRead(t, "11:20", secondPull, "h2", "c1", false)),
				reads(merger(t, "ACME-3"), stateRead(t, "11:10", thirdPull, "h3", "c1", false))),
			pull(firstPull, "ACME-1", []window.PRHead{readHead(t, "h1", verdict(1, false), verdict(2, false), verdict(3, true))},
				window.QueueStay{Entered: at(t, "11:15"), Exited: at(t, "13:00"), Merged: true, ExitCause: "merged"}),
			pull(secondPull, "ACME-2", []window.PRHead{readHead(t, "h2", verdict(1, false), verdict(2, true), verdict(3, true))},
				window.QueueStay{Entered: at(t, "11:25"), Exited: at(t, "12:00"), Merged: true, ExitCause: "merged"}),
			pull(thirdPull, "ACME-3", []window.PRHead{{SHA: "h3", At: at(t, "09:30"), PathSet: -1}}),
		)
		w.Repositories[conflictRepo].HeadSHAs = []string{"h1", "h2"}
		w.Repositories[conflictRepo].PairVerdicts = []window.PairVerdict{
			{PR1: firstPull, Head1: 0, PR2: secondPull, Head2: 1, Conflict: false},
		}
		return w
	}
	options := Options{Admission: "test-cap+cap=1", Merge: "test-conflict-queue", Priority: "test-arrival", Seed: 1}
	want := map[ConflictSource]int{
		FromRecord: 1, FromGitBase: 1, FromGitHeads: 1, FromNoSharedPath: 0, FromModel: 1,
	}

	own := runFixture(t, build(), options)
	if !reflect.DeepEqual(own.Conflicts.Counts, want) {
		t.Errorf("the run counted %v; want %v", showCounts(own.Conflicts.Counts), showCounts(want))
	}
	if own.Conflicts.Model != ModelOfWindow {
		t.Errorf("the run drew its conflicts from %q; want %q", own.Conflicts.Model, ModelOfWindow)
	}
	// Every read of this window is one the daemon's log holds, so the reader built none.
	if logged, built := own.Conflicts.ReadsLogged, own.Conflicts.ReadsBuilt; logged != 3 || built != 0 {
		t.Errorf("the run answered %d logged reads and %d built ones; want 3 and 0", logged, built)
	}

	// The same window run with a model of its own gives the same answers, drawn from the model
	// the caller gave: that is what a forecast of R5 gives the run, fitted on the other windows.
	elsewhere := FitConflicts([]ConflictStretch{{Phase: phase.Merging, Conflict: true}, {Phase: phase.Merging}})
	options.Conflicts = &elsewhere
	given := runFixture(t, build(), options)
	if !reflect.DeepEqual(given.Conflicts.Counts, want) {
		t.Errorf("the run under the caller's model counted %v; want %v",
			showCounts(given.Conflicts.Counts), showCounts(want))
	}
	if given.Conflicts.Model != ModelGiven {
		t.Errorf("the run drew its conflicts from %q; want %q", given.Conflicts.Model, ModelGiven)
	}
}

// A read git could not answer falls to the model whatever rule, seed or slowdown a run takes,
// and the window records the input it lacks for it. A run's output names each of those reads
// — the pull request, the head, the base it would have been merged with or the other pull
// request with its own head, and what the window records of the input it lacks — so a reader
// of a forecast sees which decisions rest on no verdict of git's, and why. They stay counted
// under the model that decided them.
func TestTheOutputNamesEachReadGitCouldNotAnswer(t *testing.T) {
	t.Parallel()
	noClone := "no clone of " + conflictRepo + " was given, so git read nothing of it"
	noCommit := "the clone does not hold the commit, and a collection asks the remote for nothing"
	tooMany := "the repository holds more pairs than a collection merges"
	noMerge := "the collection was told to make no merge, and a resume of its directory makes this one"
	// A read of a merge state of a head no clone held: the collection records the input it
	// lacks under that pull request and that head.
	readWindow := func(t *testing.T) window.Window {
		t.Helper()
		return movedRead(t, true, window.PRHead{SHA: "h1", At: at(t, "09:30"), PathSet: -1})
	}
	// A head git read and merged with no base commit of its chain: the collection that read it
	// made no merge, and named each one it left for a resume.
	deferredWindow := func(t *testing.T) window.Window {
		t.Helper()
		return movedRead(t, true, readHead(t, "h1"))
	}
	// Two pull requests of one queue whose heads the window holds no merge of: the rule asks
	// whether the merge of the one would add a conflict to the other, and the model answers.
	pairWindow := func(t *testing.T) window.Window {
		t.Helper()
		return twoMergers(t, readHead(t, "h2"))
	}
	for _, row := range []struct {
		name    string
		build   func(*testing.T) window.Window
		lacking []window.UnreadableInput
		merge   string
		cap     string
		want    []UnansweredRead
	}{
		{
			name:  "a head no clone held",
			build: readWindow,
			lacking: []window.UnreadableInput{{
				Kind: "git", Subject: fmt.Sprintf("%s#%d@h1", conflictRepo, firstPull),
				Reason: "head-unreachable", Detail: noClone,
			}},
			merge: "recorded", cap: "test-cap+cap=1",
			want: []UnansweredRead{{
				Repo: conflictRepo, PullRequest: firstPull, Head: "h1", Base: "c2",
				Reason: "missing", Lacks: "head-unreachable", Detail: noClone,
			}},
		},
		{
			// A base commit belongs to no one pull request, so the collection records it
			// under the repository itself, and the read that wanted it carries that.
			name:  "a base commit the clone does not hold",
			build: readWindow,
			lacking: []window.UnreadableInput{{
				Kind: "git", Subject: conflictRepo, Reason: "base-unreachable", Detail: noCommit,
			}},
			merge: "recorded", cap: "test-cap+cap=1",
			want: []UnansweredRead{{
				Repo: conflictRepo, PullRequest: firstPull, Head: "h1", Base: "c2",
				Reason: "missing", Lacks: "base-unreachable", Detail: noCommit,
			}},
		},
		{
			// A merge the collection left for a resume: git read the head, and the window
			// holds no verdict of it at the base commit the read stands at.
			name:  "a merge the collection left to a resume",
			build: deferredWindow,
			lacking: []window.UnreadableInput{{
				Kind: "git", Subject: fmt.Sprintf("%s#%d@h1", conflictRepo, firstPull),
				Reason: "merge-deferred", Detail: noMerge,
			}},
			merge: "recorded", cap: "test-cap+cap=1",
			want: []UnansweredRead{{
				Repo: conflictRepo, PullRequest: firstPull, Head: "h1", Base: "c2",
				Reason: "no-verdict", Lacks: "merge-deferred", Detail: noMerge,
			}},
		},
		{
			name:  "a pair of heads past the bound the collection merges",
			build: pairWindow,
			lacking: []window.UnreadableInput{{
				Kind:    "git-pair",
				Subject: fmt.Sprintf("%s#%d+#%d", conflictRepo, firstPull, secondPull),
				Reason:  "pair-bound", Detail: tooMany,
			}},
			merge: "test-conflict-queue", cap: "test-cap+cap=2",
			want: []UnansweredRead{{
				Repo: conflictRepo, PullRequest: secondPull, With: firstPull, Head: "h2", OtherHead: "h1",
				Reason: "missing", Lacks: "pair-bound", Detail: tooMany,
			}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := row.build(t)
			w.Unreadable = row.lacking
			got := runFixture(t, w, Options{
				Admission: row.cap, Merge: row.merge, Priority: "test-arrival", Seed: 1,
			})
			if !reflect.DeepEqual(got.Conflicts.Unanswered, row.want) {
				t.Errorf("the run named the reads git could not answer\n  %+v\nwant\n  %+v",
					got.Conflicts.Unanswered, row.want)
			}
			if counted := got.Conflicts.Counts[FromModel]; counted != 1 {
				t.Errorf("the model decided %d conflicts; want the one read git could not answer counted under it",
					counted)
			}
		})
	}
}

// A forecast draws every outcome from the models (R5), so every conflict of it is the model's.
// The reads it names as ones git could not answer are the window's own wants all the same: a
// question the window holds git's merge of is named nowhere, although the model decided it, so
// a reader weighs the model's share of the conflicts by the merges the window really lacks.
func TestAForecastNamesNoQuestionTheWindowHoldsTheMergeOf(t *testing.T) {
	t.Parallel()
	w := twoMergers(t, readHead(t, "h2"))
	w.Repositories[conflictRepo].HeadSHAs = []string{"h1", "h2"}
	w.Repositories[conflictRepo].PairVerdicts = []window.PairVerdict{
		{PR1: secondPull, Head1: 1, PR2: firstPull, Head2: 0, Conflict: true, PathCount: 1},
	}
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=2", Merge: "test-conflict-queue", Priority: "test-arrival",
		Seed: 1, Lengths: drawnLengths{},
	})
	if counted := got.Conflicts.Counts[FromModel]; counted == 0 {
		t.Fatal("the model decided no conflict of this forecast, so it proves nothing of what the window lacks")
	}
	if len(got.Conflicts.Unanswered) > 0 {
		t.Errorf("the forecast named the reads git could not answer %+v; the window holds git's merge of each of them",
			got.Conflicts.Unanswered)
	}
}

// drawnLengths is the models of a forecast as a run reads them (R5): every length and every
// outcome of the work comes from it and none from the window, which is what sets a forecast's
// run apart from a run that keeps the record's own. One fixed answer each is enough: these
// tests read what the run says of git's merges, not the work the models give it.
type drawnLengths struct{}

func (drawnLengths) Segment(phase.Phase, *rand.Rand) Work { return Work{Length: 30 * time.Minute} }

func (drawnLengths) SendBack(phase.Phase, *rand.Rand) (string, phase.Phase) { return "", "" }

func (drawnLengths) Stay(string, bool, *rand.Rand) (time.Duration, bool) {
	return 20 * time.Minute, true
}

func (drawnLengths) GroupRun(string, *rand.Rand) (time.Duration, bool) {
	return 10 * time.Minute, false
}

func (drawnLengths) Removal(string, *rand.Rand) string { return "failed-checks" }

func (drawnLengths) ReEnter(string, *rand.Rand) time.Duration { return 5 * time.Minute }

func (drawnLengths) Answer(*rand.Rand) time.Duration { return time.Hour }

func (drawnLengths) From(Drawn) string { return "the models of the other windows" }

// A run counts the decisions that answered a read its reader built for a window whose log held
// none apart from those that answered a read the log held (R2): the reader of this window built
// the read at the end of the merger's work, which the rule moved past the next push, so git
// decides it on the head the built read names.
func TestARunCountsTheReadsItsReaderBuiltApart(t *testing.T) {
	t.Parallel()
	built := stateRead(t, "12:10", firstPull, "h2", "c2", false)
	built.ReadAt, built.MergeState, built.Built = time.Time{}, "", true
	w := withPulls(
		conflictWindow(t, 1,
			ahead(t, "12:30", false),
			reads(movedMerger(t, "ACME-1"), built)),
		pull(firstPull, "ACME-1", []window.PRHead{
			readHead(t, "h1", verdict(1, false), verdict(2, false), verdict(3, false)),
			replaced(t, "h2", "12:05", verdict(1, false), verdict(2, false), verdict(3, true)),
			replaced(t, "h3", "13:00", verdict(1, false), verdict(2, false), verdict(3, false)),
		}),
	)
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1,
	})
	requireDecisions(t, got, []string{"13:40:00 #10 base c3 conflict git-with-the-base"})
	if logged, count := got.Conflicts.ReadsLogged, got.Conflicts.ReadsBuilt; logged != 0 || count != 1 {
		t.Errorf("the run answered %d logged reads and %d built ones; want 0 and 1", logged, count)
	}
}

// showCounts is the count of each kind of decision in the fixed order of the kinds.
func showCounts(counts map[ConflictSource]int) string {
	var text []string
	for _, source := range ConflictSources {
		text = append(text, fmt.Sprintf("%s %d", source, counts[source]))
	}
	return strings.Join(text, ", ")
}

// The conflict model is fitted by maximum likelihood on terms that carry from one window to
// another: the phase a stretch ended in, the merges its base took while it stood (log2 of one
// and them), whether those merges change a path its head changes, and whether the daemon came
// up inside it. It holds no term for a release part or a day, so the same recorded work a day
// later and under another release gives the same model, and a model fitted on one window
// decides the reads of another.
func TestTheConflictModelFitsOnTermsThatCarryAcrossWindows(t *testing.T) {
	t.Parallel()
	// merging is the base of the model's phases, so a stretch of merging reads the base term
	// alone. Each row's stretches make a fit whose chances are the rates of the groups the
	// terms set apart, which is what a saturated logistic fit gives.
	for _, row := range []struct {
		name      string
		stretches []ConflictStretch
		want      map[string]float64
	}{
		{
			name:      "no recorded conflict gives a chance of none",
			stretches: conflictRows(phase.Merging, 0, false, false, 4, 0),
			want:      map[string]float64{"merging 0": 0, "merging 3": 0},
		},
		{
			name:      "every recorded stretch a conflict gives a chance of one",
			stretches: conflictRows(phase.Merging, 0, false, false, 4, 4),
			want:      map[string]float64{"merging 0": 1, "merging 3": 1},
		},
		{
			// One of four stretches at no merge conflicted and three of four at three merges,
			// so the base is the logit of 0.25 and the merges term the half of the distance to
			// the logit of 0.75: at one merge, log2(2) of that term, the chance is a half.
			name: "the merges term reads log2 of one and the merges",
			stretches: slices.Concat(
				conflictRows(phase.Merging, 0, false, false, 4, 1),
				conflictRows(phase.Merging, 3, false, false, 4, 3)),
			want: map[string]float64{"merging 0": 0.25, "merging 1": 0.5, "merging 3": 0.75},
		},
		{
			// Two of the four stretches that ended in testing conflicted, so testing takes a
			// term of its own beside the base's merging: at three merges its chance is 0.9.
			name: "a phase takes a term of its own",
			stretches: slices.Concat(
				conflictRows(phase.Merging, 0, false, false, 4, 1),
				conflictRows(phase.Merging, 3, false, false, 4, 3),
				conflictRows(phase.Testing, 0, false, false, 4, 2)),
			want: map[string]float64{"merging 0": 0.25, "testing 0": 0.5, "testing 3": 0.9},
		},
		{
			name: "merges that share a path with the head take a term",
			stretches: slices.Concat(
				conflictRows(phase.Merging, 1, false, false, 4, 1),
				conflictRows(phase.Merging, 1, true, false, 4, 3)),
			want: map[string]float64{"merging 1": 0.25, "merging 1 shares": 0.75},
		},
		{
			name: "a stretch the daemon came up inside takes a term",
			stretches: slices.Concat(
				conflictRows(phase.Merging, 1, false, false, 4, 1),
				conflictRows(phase.Merging, 1, false, true, 4, 3)),
			want: map[string]float64{"merging 1": 0.25, "merging 1 boot": 0.75},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			model := FitConflicts(row.stretches)
			for _, name := range slices.Sorted(maps.Keys(row.want)) {
				in, merges, shares, boot := readChance(t, name)
				if got := model.Chance(in, merges, shares, boot); math.Abs(got-row.want[name]) > 1e-6 {
					t.Errorf("the chance of %s is %.6f; want %.6f", name, got, row.want[name])
				}
			}
		})
	}

	// The same recorded work a day later, under another release, gives the same model: no term
	// of it reads a part of the window or a day.
	first := FitConflicts(WindowStretches(stretchWindow(t, 0, "legion-v1.0.0")))
	later := FitConflicts(WindowStretches(stretchWindow(t, 25*time.Hour, "legion-v2.0.0")))
	if !reflect.DeepEqual(first, later) {
		t.Errorf("the model of the same work a day later differs:\n  %+v\n  %+v", first, later)
	}
	if first.Stretches != 2 || first.Conflicts != 1 {
		t.Errorf("the window's model was fitted on %d stretches, %d of them conflicts; want 2 and 1",
			first.Stretches, first.Conflicts)
	}

	// A model fitted on one window decides the reads of another, which is what R5's forecast
	// gives a run: every term it reads is a fact of the run, not of the window it was fitted on.
	w := withPulls(
		conflictWindow(t, 1,
			ahead(t, "11:00", false),
			reads(merger(t, "ACME-1"), stateRead(t, "11:10", firstPull, "h1", "c1", false))),
		pull(firstPull, "ACME-1", []window.PRHead{{SHA: "h1", At: at(t, "09:30"), PathSet: -1}}),
	)
	certain := FitConflicts(conflictRows(phase.Merging, 0, false, false, 2, 2))
	got := runFixture(t, w, Options{
		Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1, Conflicts: &certain,
	})
	requireDecisions(t, got, []string{"12:10:00 #10 base c2 conflict the-model (missing)"})
	if got.Conflicts.Model != ModelGiven {
		t.Errorf("the run drew its conflicts from %q; want %q", got.Conflicts.Model, ModelGiven)
	}
}

// conflictRows is count stretches of one phase, merges and kind, conflicts of them conflicts.
func conflictRows(in phase.Phase, merges int, shares, boot bool, count, conflicts int) []ConflictStretch {
	rows := make([]ConflictStretch, count)
	for i := range rows {
		rows[i] = ConflictStretch{Phase: in, Merges: merges, Shares: shares, Boot: boot, Conflict: i < conflicts}
	}
	return rows
}

// readChance reads a name of the chances a fit test names: the phase, the merges and whether
// the merges share a path with the head or the daemon came up inside the stretch.
func readChance(t *testing.T, name string) (in phase.Phase, merges int, shares, boot bool) {
	t.Helper()
	words := strings.Fields(name)
	if len(words) < 2 {
		t.Fatalf("the chance %q names no phase and merges", name)
	}
	count, err := strconv.Atoi(words[1])
	if err != nil {
		t.Fatalf("the chance %q names no number of merges: %v", name, err)
	}
	return phase.Phase(words[0]), count, slices.Contains(words, "shares"), slices.Contains(words, "boot")
}

// A release whose lines told red checks and a conflicting head no better apart wrote
// `red_checks_or_conflict` for the send-back a conflict made. The window's loops and stretches
// read such a send-back as the conflict it may name, as the run that decides a conflict again
// does, so a window recorded under such a release is fitted on its conflicts and not on none.
func TestARedChecksOrConflictSendBackIsOneConflict(t *testing.T) {
	t.Parallel()
	donor := loopDonor(t)
	donor.Timeline.Moves[0].Trigger = string(raw.TriggerChecksRed)
	donor.Timeline.Moves[0].Cause = raw.CauseRedChecksOrConflict
	if loops := WindowLoops(fixtureWindow(t, 2, donor)); len(loops) != 1 || len(loops[0].Rework) != 1 {
		t.Errorf("the window's conflict loops are %+v; want the one the send-back at 10:00 opened", loops)
	}
	w := stretchWindow(t, 0, "legion-v1.0.0")
	moves := w.Issues["ACME-1"].Timeline.Moves
	moves[0].Trigger, moves[0].Cause = string(raw.TriggerChecksRed), raw.CauseRedChecksOrConflict
	stretches := WindowStretches(w)
	conflicts := 0
	for _, stretch := range stretches {
		if stretch.Conflict {
			conflicts++
		}
	}
	if len(stretches) != 2 || conflicts != 1 {
		t.Errorf("the window holds %d stretches, %d of them conflicts; want 2 and 1: %+v", len(stretches), conflicts, stretches)
	}
}

// stretchWindow is a window of two recorded stretches of one issue, the first ended by a
// conflict and the second by its merge, moved on by offset and run under the release given: the
// model fitted on it reads neither.
func stretchWindow(t *testing.T, offset time.Duration, release string) window.Window {
	t.Helper()
	moment := func(clock string) time.Time { return at(t, clock).Add(offset) }
	iss := &window.Issue{
		Key: "ACME-1", Project: "ACME", Repo: conflictRepo,
		Status: []window.StatusAt{{At: moment("09:00"), Status: "todo"}},
		Labels: []window.LabelsAt{{At: moment("09:00"), Labels: []string{"legion"}}},
		Timeline: window.IssueTimeline{
			Segments: []window.WorkSegment{
				{Phase: string(phase.Testing), Start: moment("10:00"), End: moment("10:30"), EndedBy: "move"},
				{Phase: string(phase.Implementing), Start: moment("10:30"), End: moment("11:00"), EndedBy: "move"},
				{Phase: string(phase.Merging), Start: moment("11:00"), End: moment("11:30"), EndedBy: "move"},
			},
			Moves: []window.PhaseMove{
				{At: moment("10:30"), From: string(phase.Testing), To: string(phase.Implementing), Trigger: "conflict", Cause: "conflict"},
				{At: moment("11:00"), From: string(phase.Implementing), To: string(phase.Merging), Trigger: "implementation_ready"},
				{At: moment("11:30"), From: string(phase.Merging), To: string(phase.Done), Trigger: "pull_request_merged"},
			},
		},
	}
	w := conflictWindow(t, 2, iss)
	w.From, w.To = w.From.Add(offset), w.To.Add(offset)
	w.Parts = []window.Part{{From: w.From, Release: release}}
	for i := range w.Repositories[conflictRepo].BaseCommits {
		commit := &w.Repositories[conflictRepo].BaseCommits[i]
		commit.At, commit.Committed = commit.At.Add(offset), commit.Committed.Add(offset)
	}
	return withPulls(w, pull(firstPull, "ACME-1", []window.PRHead{{
		SHA: "h1", At: moment("09:30"), MergeBase: "c0", Tip: "c3", PathSet: 0,
	}}))
}

// conflictHoldRule is the merge rule of the conflict tests: it asks the run's oracle the
// question a merge queue and a merge window each ask of two pull requests, and holds back the
// entry whose answer is a conflict. Where window is false, a pull request waits while its merge
// would add a conflict to an entry standing in the queue; where it is true, it waits while its
// merge would add a conflict to an unmerged pull request of higher delivery rank, which is the
// merge window's own question (R3 of its spec, version 25). Each entry leaves at the moment the
// record shows, as the recorded rule has it.
type conflictHoldRule struct{ window bool }

func (r conflictHoldRule) Step(q Queue, at time.Time) MergeStep {
	step := recordedMergeRule{}.Step(q, at)
	step.Enters = nil
	for _, entry := range q.Waiting {
		if !r.holds(q, entry.PullRequest, at) {
			step.Enters = append(step.Enters, entry.PullRequest)
		}
	}
	return step
}

func (r conflictHoldRule) holds(q Queue, number int, at time.Time) bool {
	if q.Conflicts == nil {
		return false
	}
	if !r.window {
		return slices.ContainsFunc(q.Entries, func(entry QueueEntry) bool {
			return q.Conflicts.Adds(number, entry.PullRequest, at)
		})
	}
	pulls := q.Pulls()
	place := 0
	for _, each := range pulls {
		if each.Number == number {
			place = each.Rank
		}
	}
	for _, other := range pulls {
		if other.Number == number || other.Merged || other.Rank >= place {
			continue
		}
		if q.Conflicts.Adds(number, other.Number, at) {
			return true
		}
	}
	return false
}

func init() {
	registerOrPanic(Merge, Rule[MergeRule]{
		Name: "test-conflict-queue",
		Doc:  "hold a pull request out of a queue while its merge would add a conflict to an entry standing in it",
		New:  func(Params) (MergeRule, error) { return conflictHoldRule{}, nil },
	})
	registerOrPanic(Merge, Rule[MergeRule]{
		Name: "test-conflict-window",
		Doc:  "hold a pull request out of a queue while its merge would add a conflict to unmerged work of higher rank",
		New:  func(Params) (MergeRule, error) { return conflictHoldRule{window: true}, nil },
	})
}
