package queue

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// pull is one pull request of the merge window's tests: its number, its place in the delivery
// order (the lowest place ranks highest), the head it stands on, the moment an approving review
// came to stand on that head ("" for one no review approved), and the pull requests its issue
// records an explicit merge order behind.
type pull struct {
	number   int
	rank     int
	head     string
	approved string
	after    []int
	// shift is how far the pull request's own work stands from the run's moment: the record's
	// own moment of the work the run stands at, less the run's moment. A rule that moves the
	// work earlier stands it ahead of the run's clock, and one that moves it later behind.
	shift time.Duration
}

// conflicts is the verdict between two heads the tests give the rule: whether merging the one
// pull request would add a conflict to the other.
type conflicts map[[2]int]bool

func (c conflicts) Adds(pull, to int, _ time.Time) bool { return c[[2]int{pull, to}] }

// windowRecord is the repository the merge window's tests give the rule: each pull request with
// the head it stands on and the approving review that stands there, and one recorded group run
// of ten minutes for each, which every group of the queue behind the window takes its length
// and its result from.
func windowRecord(t *testing.T, pulls []pull) *window.Repository {
	t.Helper()
	repo := &window.Repository{BaseBranch: "main"}
	start := at(t, "09:00")
	for _, each := range pulls {
		recorded := window.PullRequest{
			Number: each.number, Issue: fmt.Sprintf("ACME-%d", each.number), Base: "main",
			Heads: []window.PRHead{{SHA: each.head, At: at(t, "08:00"), PathSet: -1}},
		}
		if each.approved != "" {
			recorded.Reviews = []window.Review{
				{At: at(t, each.approved), Actor: "person-1", Head: each.head, State: "approved"},
			}
		}
		repo.PullRequests = append(repo.PullRequests, recorded)
		repo.MergeGroups = append(repo.MergeGroups, window.MergeGroup{
			PullRequest: each.number, Base: "main", Start: start, End: start.Add(10 * time.Minute),
			Conclusion: "success",
		})
	}
	return repo
}

// newWindowDriver is a driver of the merge window over the pull requests given, each of which
// the window reads the delivery order, the readiness and the explicit merge order of, with the
// stays that ask to enter the queue and the verdicts between the heads.
func newWindowDriver(t *testing.T, pulls []pull, verdicts conflicts, stays []stay) *driver {
	t.Helper()
	d := newDriver(t, "merge-window", windowRecord(t, pulls), nil, stays)
	d.conflicts = verdicts
	d.pulls = func() []sim.QueuePull {
		out := make([]sim.QueuePull, 0, len(pulls))
		for _, each := range pulls {
			reading := sim.QueuePull{
				Number:       each.number,
				Issue:        fmt.Sprintf("ACME-%d", each.number),
				Head:         each.head,
				Rank:         each.rank,
				Merged:       d.merged[each.number],
				Predecessors: each.after,
			}
			if each.shift != 0 {
				reading.WorkAt = d.now.Add(each.shift)
			}
			out = append(out, reading)
		}
		return out
	}
	return d
}

// requireEntering fails t for each pull request whose entry into the queue the run does not give
// as want gives it, and for each entry want names none of.
func requireEntering(t *testing.T, got, want map[int]string) {
	t.Helper()
	for _, pull := range slices.Sorted(slices.Values(bothPulls(got, want))) {
		if got[pull] != want[pull] {
			t.Errorf("#%d entered the queue at %s; want %s", pull, orNever(got[pull]), orNever(want[pull]))
		}
	}
}

// R3 of the merge window's spec, version 25: a ready pull request whose merge would add a
// conflict to a ready pull request of higher delivery rank waits. It enters once the pull
// request that held it has merged and holds nothing more.
func TestTheMergeWindowHoldsAPullRequestBehindAReadyOneOfHigherRankThatItConflictsWith(t *testing.T) {
	t.Parallel()
	pulls := []pull{
		{number: 1, rank: 0, head: "a1", approved: "09:00"},
		{number: 2, rank: 1, head: "b2", approved: "09:00"},
	}
	verdicts := conflicts{{2, 1}: true}
	stays := []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00"}}
	d := newWindowDriver(t, pulls, verdicts, stays)
	d.run(at(t, "20:00"))
	// #1 enters at once and merges at 10:10:23.5; #2 waits for it, enters in that instant and
	// merges when its own group has passed.
	requireEntering(t, d.entering(), map[int]string{1: "10:00:00", 2: "10:10:23.5"})
	requireLeaving(t, d.leaving(), map[int]string{1: "10:10:23.5 merged", 2: "10:20:47 merged"})
}

// R2 of the merge window's spec, version 25, read at the moment the pull request's own work
// stands at (the simulator's R2): an approving review stands on a head once the work has
// reached the moment the record gave the review, and not once the run's own clock has passed
// it, so a rule that moves the work moves its review with it. #1 asks to enter no queue here,
// so its own approval alone makes it ready and holds #2 back.
func TestTheWindowReadsAnApprovalWhereTheWorkStands(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		approved string
		shift    time.Duration
		want     map[int]string
	}{
		{
			// At 10:00 the work of #1 stands at 11:00, where its review of 10:30 has come, so
			// #1 is ready and #2, which its merge would add a conflict to, waits.
			name: "work that has reached its review", approved: "10:30", shift: time.Hour,
			want: map[int]string{},
		},
		{
			// At 10:00 the work of #1 stands at 09:00, before its review of 09:30, so nothing
			// of #1 is ready yet and #2 enters.
			name: "work that has not reached it", approved: "09:30", shift: -time.Hour,
			want: map[int]string{2: "10:00:00"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pulls := []pull{
				{number: 1, rank: 0, head: "a1", approved: row.approved, shift: row.shift},
				{number: 2, rank: 1, head: "b2"},
			}
			d := newWindowDriver(t, pulls, conflicts{{2, 1}: true}, []stay{{pull: 2, asks: "10:00"}})
			d.run(at(t, "20:00"))
			requireEntering(t, d.entering(), row.want)
		})
	}
}

// R2 of the merge window's spec, version 25: an approving review stands on its head from its
// submission until its dismissal. #1's approval of 09:00 holds #2, which asks to enter at 10:00 and
// whose merge would add a conflict to #1, for as long as it stands: dismissed at 10:30, it makes
// #1 ready to then and not after, so #2 enters at 10:30; never dismissed, it holds #2 to the end.
// A review GitHub calls dismissed with no time of its dismissal, as a window written before that
// time was kept holds it, takes the approval back from its submission, so #2 enters at once.
func TestAnApprovalStandsOnItsHeadUntilItsDismissal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		state     string
		dismissed string
		want      map[int]string
	}{
		{name: "an approval dismissed later", state: "approved", dismissed: "10:30", want: map[int]string{2: "10:30:00"}},
		{name: "an approval never dismissed", state: "approved", want: map[int]string{}},
		{name: "a dismissal of no recorded time", state: "dismissed", want: map[int]string{2: "10:00:00"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pulls := []pull{
				{number: 1, rank: 0, head: "a1", approved: "09:00"},
				{number: 2, rank: 1, head: "b2"},
			}
			d := newWindowDriver(t, pulls, conflicts{{2, 1}: true}, []stay{{pull: 2, asks: "10:00"}})
			review := &d.record.PullRequests[0].Reviews[0]
			review.State = row.state
			if row.dismissed != "" {
				review.Dismissed = at(t, row.dismissed)
			}
			d.run(at(t, "20:00"))
			requireEntering(t, d.entering(), row.want)
		})
	}
}

// R3 of the merge window's spec, version 25: a ready pull request of equal or lower effective
// rank that stands outside the merge queue holds nothing for conflict, so the pull request it
// conflicts with enters at once.
func TestTheMergeWindowHoldsNothingForEqualOrLowerRank(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rank int
	}{
		{name: "a ready pull request of equal rank", rank: 1},
		{name: "a ready pull request of lower rank", rank: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pulls := []pull{
				{number: 1, rank: row.rank, head: "a1", approved: "09:00"},
				{number: 2, rank: 1, head: "b2", approved: "09:00"},
			}
			d := newWindowDriver(t, pulls, conflicts{{2, 1}: true}, []stay{{pull: 2, asks: "10:00"}})
			d.run(at(t, "20:00"))
			requireEntering(t, d.entering(), map[int]string{2: "10:00:00"})
			requireLeaving(t, d.leaving(), map[int]string{2: "10:10:23.5 merged"})
		})
	}
}

// R25 of the merge window's spec, version 37: a pull request whose merge would add a conflict to
// an entry already in the merge queue waits, whatever that entry's rank, until the entry leaves
// the queue. #1 enters at 10:00 and merges at 10:10:23.5; #2, which ranks above it and asks at
// 10:05, waits for it, enters in that instant and merges when its own group has passed.
func TestTheMergeWindowHoldsAPullRequestBehindAConflictingEntryInTheQueueAtAnyRank(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rank int
	}{
		{name: "an entry of equal rank", rank: 1},
		{name: "an entry of lower rank", rank: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pulls := []pull{
				{number: 1, rank: row.rank, head: "a1", approved: "09:00"},
				{number: 2, rank: 1, head: "b2", approved: "09:00"},
			}
			stays := []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:05"}}
			d := newWindowDriver(t, pulls, conflicts{{2, 1}: true}, stays)
			d.run(at(t, "20:00"))
			requireEntering(t, d.entering(), map[int]string{1: "10:00:00", 2: "10:10:23.5"})
			requireLeaving(t, d.leaving(), map[int]string{1: "10:10:23.5 merged", 2: "10:20:47 merged"})
		})
	}
}

// R4 of the merge window's spec, version 25: the window holds the entry to the merge queue, and
// a pull request already in the queue lands, also when a conflicting pull request of higher rank
// becomes ready after it entered.
func TestAQueuedPullRequestLandsWhenAConflictingOneOfHigherRankBecomesReady(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		approved string
		entering map[int]string
		leaving  map[int]string
	}{
		{
			// #1 is approved at 10:05, after #2 entered the queue at 10:00: #2 lands.
			name: "it becomes ready after the entry", approved: "10:05",
			entering: map[int]string{2: "10:00:00"},
			leaving:  map[int]string{2: "10:10:23.5 merged"},
		},
		{
			// #1 stands ready before #2 asks, so the window holds #2 out of the queue.
			name: "it was ready before the entry", approved: "09:00",
			entering: map[int]string{},
			leaving:  map[int]string{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pulls := []pull{
				{number: 1, rank: 0, head: "a1", approved: row.approved},
				{number: 2, rank: 1, head: "b2", approved: "09:00"},
			}
			d := newWindowDriver(t, pulls, conflicts{{2, 1}: true}, []stay{{pull: 2, asks: "10:00"}})
			d.run(at(t, "20:00"))
			requireEntering(t, d.entering(), row.entering)
			requireLeaving(t, d.leaving(), row.leaving)
		})
	}
}

// R16 of the merge window's spec, version 25: before a pull request enters the merge queue, the
// window holds it until each explicit predecessor in Dispatch has completed its merge, whatever
// the two rank.
func TestAnExplicitPredecessorHoldsEntryUntilItMerges(t *testing.T) {
	t.Parallel()
	pulls := []pull{
		{number: 1, rank: 1, head: "a1", approved: "09:00"},
		{number: 2, rank: 0, head: "b2", approved: "09:00", after: []int{1}},
	}
	stays := []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00"}}
	d := newWindowDriver(t, pulls, conflicts{}, stays)
	d.run(at(t, "20:00"))
	// #2 ranks above #1 and conflicts with nothing, and still waits for #1's merge at
	// 10:10:23.5 before it enters.
	requireEntering(t, d.entering(), map[int]string{1: "10:00:00", 2: "10:10:23.5"})
	requireLeaving(t, d.leaving(), map[int]string{1: "10:10:23.5 merged", 2: "10:20:47 merged"})
}

// R17 of the merge window's spec, version 25: while ready work waits for an explicit
// predecessor, that predecessor ranks at least as high as the ready work for conflict
// comparisons, so a pull request between the two ranks holds it no longer.
func TestAPredecessorRanksAtLeastAsHighAsTheWorkThatWaitsOnIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		approved string
		entering map[int]string
		leaving  map[int]string
	}{
		{
			// #3 ranks highest and is ready, and it waits for #1: #1 takes #3's rank, which
			// stands above #2's, so #2's conflict holds it no longer.
			name: "the work that waits is ready", approved: "09:00",
			entering: map[int]string{1: "10:00:00"},
			leaving:  map[int]string{1: "10:10:23.5 merged"},
		},
		{
			// With #3 not ready nothing lends #1 a rank, and #2, which ranks above #1 and
			// conflicts with it, holds it out of the queue.
			name: "the work that waits is not ready", approved: "",
			entering: map[int]string{},
			leaving:  map[int]string{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pulls := []pull{
				{number: 1, rank: 2, head: "a1", approved: "09:00"},
				{number: 2, rank: 1, head: "b2", approved: "09:00"},
				{number: 3, rank: 0, head: "c3", approved: row.approved, after: []int{1}},
			}
			d := newWindowDriver(t, pulls, conflicts{{1, 2}: true}, []stay{{pull: 1, asks: "10:00"}})
			d.run(at(t, "20:00"))
			requireEntering(t, d.entering(), row.entering)
			requireLeaving(t, d.leaving(), row.leaving)
		})
	}
}

// R18 of the merge window's spec, version 25: one check authorizes every pull request that
// shares its head, and it applies the explicit orders of each of them, so one unfinished
// predecessor holds the head even though another pull request at it records no order.
func TestPullRequestsThatShareAHeadEnterUnderOneCheck(t *testing.T) {
	t.Parallel()
	pulls := []pull{
		{number: 1, rank: 1, head: "s1", approved: "09:00", after: []int{3}},
		{number: 2, rank: 2, head: "s1", approved: "09:00"},
		{number: 3, rank: 0, head: "c3", approved: "09:00"},
	}
	stays := []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00"}, {pull: 3, asks: "10:00"}}
	d := newWindowDriver(t, pulls, conflicts{}, stays)
	d.run(at(t, "20:00"))
	// #3 enters at once and merges at 10:10:23.5. #1 waits for it, and #2, which shares #1's
	// head and records no order of its own, waits under the same check and enters with it.
	requireEntering(t, d.entering(), map[int]string{
		1: "10:10:23.5", 2: "10:10:23.5", 3: "10:00:00",
	})
}

// The window asks to be read again at the moment a fact of the record comes to it, which is
// the moment a pull request's own work reaches that fact. Work that stands still reaches no
// fact by the clock alone: the window asks for no moment then, and names the pull request whose
// work it waits on, so that the run asks it again when that work moves. #1 is ready and holds
// #2 back, and its record pushes a new head at 10:30, half an hour past where its work stands.
func TestTheWindowWaitsForWorkThatStandsStillToMove(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		still     bool
		stops     string
		wantNext  string
		wantWatch []int
	}{
		{name: "work that runs on with the clock", wantNext: "10:30:00"},
		{name: "work that stands still", still: true, wantWatch: []int{1}},
		{name: "work that stops before the fact", stops: "10:20", wantWatch: []int{1}},
		{name: "work that stops at the fact", stops: "10:30", wantNext: "10:30:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			record := windowRecord(t, []pull{
				{number: 1, rank: 0, head: "a1", approved: "09:00"},
				{number: 2, rank: 1, head: "b2"},
			})
			record.PullRequests[0].Heads = append(record.PullRequests[0].Heads,
				window.PRHead{SHA: "a2", At: at(t, "10:30"), PathSet: -1})
			first := sim.QueuePull{Number: 1, Issue: "ACME-1", Head: "a1", Rank: 0, WorkAt: at(t, "10:00"), WorkStill: row.still}
			if row.stops != "" {
				first.WorkStops = at(t, row.stops)
			}
			rule, err := newGitHub(sim.Params{})
			if err != nil {
				t.Fatalf("newGitHub: %v", err)
			}
			step := (&WindowRule{queue: rule}).Step(sim.Queue{
				Repo:    "acme/repo-1",
				Waiting: []sim.QueueEntry{{PullRequest: 2, Issue: "ACME-2"}},
				Record:  record,
				Pulls: func() []sim.QueuePull {
					return []sim.QueuePull{first, {Number: 2, Issue: "ACME-2", Head: "b2", Rank: 1}}
				},
				Conflicts: conflicts{{2, 1}: true},
			}, at(t, "10:00"))
			if len(step.Enters) != 0 {
				t.Errorf("the window let %v in; want #2 held behind #1", step.Enters)
			}
			gotNext := ""
			if !step.Next.IsZero() {
				gotNext = step.Next.Format("15:04:05")
			}
			if gotNext != row.wantNext || !slices.Equal(step.Watch, row.wantWatch) {
				t.Errorf("the window asks to be read at %q, waiting on the work of %v; want %q and %v",
					gotNext, step.Watch, row.wantNext, row.wantWatch)
			}
		})
	}
}

// A run that keeps an account of what it changed (sim.Queue.PullsChanged) has the window read
// again only the pull requests it names: one it names is read as it stands now, and the window
// decides as a window reading every pull request afresh does, while one it does not name keeps
// the reading the window took of it. #1 is ready and holds #2 back at 10:00; by 10:05 #1 has
// moved to a head no review approves, which makes it no longer ready.
func TestTheWindowReadsAgainThePullRequestsTheRunChanged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		changed []int
		// enters says #2 enters at 10:05, as a window reading every pull request then lets it.
		enters bool
	}{
		{name: "the run names the pull request it changed", changed: []int{0}, enters: true},
		{name: "the run names no pull request", enters: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			record := windowRecord(t, []pull{
				{number: 1, rank: 0, head: "a1", approved: "09:00"},
				{number: 2, rank: 1, head: "b2"},
			})
			pulls := []sim.QueuePull{
				{Number: 1, Issue: "ACME-1", Head: "a1", Rank: 0},
				{Number: 2, Issue: "ACME-2", Head: "b2", Rank: 1},
			}
			changed := []int{0, 1}
			ask := func(rule *WindowRule, account bool, clock string) sim.MergeStep {
				q := sim.Queue{
					Repo:      "acme/repo-1",
					Waiting:   []sim.QueueEntry{{PullRequest: 2, Issue: "ACME-2"}},
					Record:    record,
					Pulls:     func() []sim.QueuePull { return pulls },
					Conflicts: conflicts{{2, 1}: true},
				}
				if account {
					q.PullsChanged = func() []int { return changed }
				}
				return rule.Step(q, at(t, clock))
			}
			newRule := func() *WindowRule {
				github, err := newGitHub(sim.Params{})
				if err != nil {
					t.Fatalf("newGitHub: %v", err)
				}
				return &WindowRule{queue: github}
			}
			kept := newRule()
			if step := ask(kept, true, "10:00"); len(step.Enters) != 0 {
				t.Fatalf("the window let %v in at 10:00; want #2 held behind #1", step.Enters)
			}
			pulls[0].Head = "a2"
			changed = row.changed
			got := ask(kept, true, "10:05").Enters
			fresh := ask(newRule(), false, "10:05").Enters
			if !slices.Equal(fresh, []int{2}) {
				t.Fatalf("a window reading every pull request let %v in at 10:05; want #2", fresh)
			}
			want := []int(nil)
			if row.enters {
				want = fresh
			}
			if !slices.Equal(got, want) {
				t.Errorf("the window that keeps its reading let %v in at 10:05; want %v", got, want)
			}
		})
	}
}
