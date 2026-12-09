package queue

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// fixtureDay is the day every fixture of these tests stands on, as the simulator's own fixture
// windows do, with neutral keys.
const fixtureDay = "2001-03-05T"

// at is a moment of the fixtures' day, written as a clock: "10:00", "10:15:30" or "10:15:30.5".
func at(t *testing.T, text string) time.Time {
	t.Helper()
	if strings.Count(text, ":") == 1 {
		text += ":00"
	}
	moment, err := time.Parse(time.RFC3339, fixtureDay+text+"Z")
	if err != nil {
		t.Fatalf("the clock %q is no moment of the fixtures' day: %v", text, err)
	}
	return moment.UTC()
}

// moment is at, or the zero time for "": a moment the record does not hold.
func moment(t *testing.T, text string) time.Time {
	t.Helper()
	if text == "" {
		return time.Time{}
	}
	return at(t, text)
}

// clock is a moment of the fixtures' day as its clock, and "never" for a moment nothing reached.
func clock(moment time.Time) string {
	switch {
	case moment.IsZero():
		return "never"
	case moment.Nanosecond() != 0:
		return moment.UTC().Format("15:04:05.9")
	}
	return moment.UTC().Format("15:04:05")
}

// stay is one stay of a pull request in the queue of a test: the pull request, whether it is
// another project's, the moment it asks to enter the queue, and the stay the record holds of it,
// which the model reads a jump and another project's entry and exit from.
type stay struct {
	pull    int
	other   bool
	asks    string
	entered string
	exited  string
	merged  bool
	cause   string
}

// entry is the stay as a merge rule reads it.
func (s stay) entry(t *testing.T) sim.QueueEntry {
	t.Helper()
	return sim.QueueEntry{
		PullRequest:     s.pull,
		OtherProject:    s.other,
		RecordedEntered: moment(t, s.entered),
		RecordedExited:  moment(t, s.exited),
		RecordedMerged:  s.merged,
		RecordedCause:   s.cause,
	}
}

// groupRun is the recorded run of a merge group of one pull request: how long the queue's checks
// took on it and whether they failed.
type groupRun struct {
	pull   int
	length time.Duration
	failed bool
}

// record is the repository a test gives the rule: one recorded group run of each pull request it
// names, which the model takes each group's length and result from.
func record(t *testing.T, runs ...groupRun) *window.Repository {
	t.Helper()
	repo := &window.Repository{BaseBranch: "main"}
	for _, run := range runs {
		conclusion := "success"
		if run.failed {
			conclusion = "failure"
		}
		start := at(t, "09:00")
		repo.MergeGroups = append(repo.MergeGroups, window.MergeGroup{
			PullRequest: run.pull, Base: "main", Start: start, End: start.Add(run.length), Conclusion: conclusion,
		})
		repo.PullRequests = append(repo.PullRequests, window.PullRequest{Number: run.pull, Base: "main"})
	}
	return repo
}

// inForce is one stretch of a queue's settings, in force from the clock it names on.
func inForce(t *testing.T, from string, params window.QueueParams) window.QueueSettings {
	t.Helper()
	return window.QueueSettings{From: moment(t, from), Params: &params, Source: "history"}
}

// exit is one entry leaving the queue: when, which, and how its stay ended.
type exit struct {
	at     time.Time
	pull   int
	merged bool
	cause  string
}

// arrival is one stay asking to enter the queue at a moment.
type arrival struct {
	at    time.Time
	entry sim.QueueEntry
}

// driver plays for a merge rule the part the simulator's run plays: it offers each stay at the
// moment it asks to enter, asks the rule at every change of the queue and at every moment a step
// of the rule named, lets in the pull requests the rule names and takes out the entries it
// names. What entered, what left and when is what a test reads.
type driver struct {
	t         *testing.T
	rule      sim.MergeRule
	repo      string
	record    *window.Repository
	settings  []window.QueueSettings
	pulls     func() []sim.QueuePull
	conflicts sim.Conflicts
	draw      *rand.Rand
	// capacity is what the queue's rule reads under capacity mode at the next step, nil for a
	// queue of any other run (sim.Queue.Capacity).
	capacity *sim.QueueCapacity
	// models is the run of a group the models of R5 give (sim.Queue.Run), nil for a run that
	// keeps the record's own lengths and outcomes.
	models func() (time.Duration, bool)

	arrivals []arrival
	waiting  []sim.QueueEntry
	entries  []sim.QueueEntry
	merged   map[int]bool
	entered  map[int]time.Time
	exits    []exit
	now      time.Time
	wake     time.Time
}

// newDriver is a driver of the merge rule name, picked from the registry by name as a run picks
// it, over the stays given.
func newDriver(t *testing.T, name string, repo *window.Repository, settings []window.QueueSettings, stays []stay) *driver {
	t.Helper()
	rule, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, name)
	if err != nil {
		t.Fatalf("the registry holds no merge rule %q: %v", name, err)
	}
	d := &driver{
		t: t, rule: rule, repo: "acme/repo-1", record: repo, settings: settings,
		draw: rand.New(rand.NewPCG(1, 2)), merged: map[int]bool{}, entered: map[int]time.Time{},
	}
	for _, each := range stays {
		d.arrivals = append(d.arrivals, arrival{at: at(t, each.asks), entry: each.entry(t)})
	}
	slices.SortStableFunc(d.arrivals, func(a, b arrival) int { return a.at.Compare(b.at) })
	return d
}

// run runs the queue to until: at each moment a stay asks to enter or a step of the rule named,
// the stays that have come join those waiting and the rule is asked what the queue does.
func (d *driver) run(until time.Time) {
	for {
		next := d.wake
		if len(d.arrivals) > 0 && (next.IsZero() || d.arrivals[0].at.Before(next)) {
			next = d.arrivals[0].at
		}
		if next.IsZero() || next.After(until) {
			return
		}
		d.now = next
		for len(d.arrivals) > 0 && !d.arrivals[0].at.After(d.now) {
			d.waiting = append(d.waiting, d.arrivals[0].entry)
			d.arrivals = d.arrivals[1:]
		}
		if d.wake.Equal(d.now) {
			d.wake = time.Time{}
		}
		d.step()
	}
}

// step asks the rule what the queue does now and does it, again after a step that moved an
// entry, as the run does.
func (d *driver) step() {
	for asked := 0; ; asked++ {
		if asked > 100 {
			d.t.Fatalf("the rule moved an entry at %s a hundred times over", clock(d.now))
		}
		step := d.rule.Step(d.ask(), d.now)
		moved := false
		for _, number := range step.Enters {
			place := slices.IndexFunc(d.waiting, func(each sim.QueueEntry) bool { return each.PullRequest == number })
			if place < 0 {
				d.t.Fatalf("the rule let in #%d at %s, which no stay waits for", number, clock(d.now))
			}
			entry := d.waiting[place]
			entry.Entered = d.now
			d.waiting = slices.Delete(d.waiting, place, place+1)
			d.entries = append(d.entries, entry)
			d.entered[number] = d.now
			moved = true
		}
		for _, outcome := range step.Leaves {
			place := slices.IndexFunc(d.entries, func(each sim.QueueEntry) bool {
				return each.PullRequest == outcome.PullRequest
			})
			if place < 0 {
				d.t.Fatalf("the rule took out #%d at %s, which stands in no queue", outcome.PullRequest, clock(d.now))
			}
			d.entries = slices.Delete(d.entries, place, place+1)
			if outcome.Merged {
				d.merged[outcome.PullRequest] = true
			}
			d.exits = append(d.exits, exit{at: d.now, pull: outcome.PullRequest, merged: outcome.Merged, cause: outcome.Cause})
			moved = true
		}
		if next := step.Next; next.After(d.now) && (d.wake.IsZero() || next.Before(d.wake)) {
			d.wake = next
		}
		if !moved {
			return
		}
	}
}

// ask is the queue as the rule reads it now.
func (d *driver) ask() sim.Queue {
	var params window.QueueParams
	for _, each := range d.settings {
		if each.From.After(d.now) {
			break
		}
		if each.Params != nil {
			params = *each.Params
		}
	}
	return sim.Queue{
		Repo:      d.repo,
		Entries:   slices.Clone(d.entries),
		Waiting:   slices.Clone(d.waiting),
		Settings:  params,
		Record:    d.record,
		Pulls:     d.pulls,
		Conflicts: d.conflicts,
		Run:       d.models,
		Draw:      d.draw,
		Capacity:  d.capacity,
	}
}

// leaving is how each entry left the queue, by pull request: its moment, and "merged" or the
// cause that ended its stay. A test writes the same shape by hand.
func (d *driver) leaving() map[int]string {
	out := make(map[int]string, len(d.exits))
	for _, each := range d.exits {
		how := each.cause
		if each.merged {
			how = "merged"
		}
		out[each.pull] = clock(each.at) + " " + how
	}
	return out
}

// entering is the moment each pull request entered the queue, by pull request.
func (d *driver) entering() map[int]string {
	out := make(map[int]string, len(d.entered))
	for pull, moment := range d.entered {
		out[pull] = clock(moment)
	}
	return out
}

// groups is every group the rule built, as "<pull request> on <the entries ahead> <start> to
// <end>", with " rebuilt" for a group that replaced one a change of the queue took back.
func (d *driver) groups() []string {
	rule, ok := d.rule.(*GitHubRule)
	if !ok {
		wrapped, is := d.rule.(*WindowRule)
		if !is {
			d.t.Fatalf("the rule %T builds no groups", d.rule)
		}
		rule = wrapped.queue
	}
	var out []string
	for _, group := range rule.Groups() {
		line := fmt.Sprintf("#%d on %v %s to %s", group.PullRequest, group.Ahead, clock(group.Start), clock(group.End))
		if group.Rebuilt {
			line += " rebuilt"
		}
		out = append(out, line)
	}
	return out
}

// atOnce is the most groups of the rule whose runs overlapped: what the build limit holds.
func (d *driver) atOnce() int {
	rule, ok := d.rule.(*GitHubRule)
	if !ok {
		d.t.Fatalf("the rule %T builds no groups", d.rule)
	}
	most := 0
	for _, group := range rule.Groups() {
		running := 0
		for _, other := range rule.Groups() {
			if !other.Start.After(group.Start) && other.End.After(group.Start) {
				running++
			}
		}
		most = max(most, running)
	}
	return most
}

// requireLeaving fails t for each pull request whose exit the queue does not give as want gives
// it, and for each exit want names none of.
func requireLeaving(t *testing.T, got, want map[int]string) {
	t.Helper()
	for _, pull := range slices.Sorted(slices.Values(bothPulls(got, want))) {
		if got[pull] != want[pull] {
			t.Errorf("#%d left the queue %s; want %s", pull, orNever(got[pull]), orNever(want[pull]))
		}
	}
}

// bothPulls is every pull request either listing names, each once.
func bothPulls(got, want map[int]string) []int {
	seen := map[int]bool{}
	var keys []int
	for _, each := range []map[int]string{got, want} {
		for key := range each {
			if !seen[key] {
				seen[key] = true
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// orNever is a line of a listing, and "never" where the listing holds none.
func orNever(line string) string {
	if line == "" {
		return "never"
	}
	return line
}

// A queue builds no more group runs at once than its build limit: with a limit of one the second
// entry's group starts only once the first group's run has ended, and with a limit of two the
// third and the fourth wait for the first two. It ports the merge-queue simulator's tests "the
// build cap counts runs in flight" and "build five and ten have exactly that many in flight".
func TestTheQueueBuildsAtMostTheBuildLimitOfGroups(t *testing.T) {
	t.Parallel()
	runs := []groupRun{
		{pull: 1, length: 10 * time.Minute}, {pull: 2, length: 10 * time.Minute},
		{pull: 3, length: 10 * time.Minute}, {pull: 4, length: 10 * time.Minute},
	}
	for _, row := range []struct {
		name   string
		rule   string
		stays  []stay
		atOnce int
		want   map[int]string
	}{
		{
			// One group at a time: #1's group runs from 10:00:10 (the queue takes ten seconds
			// to create a group) to 10:10:10 and merges 13.5 seconds later; #2's group starts
			// ten seconds after that slot came free, runs to 10:20:20 and merges at 10:20:33.5.
			name: "one group at a time", rule: "github-queue+build=1",
			stays:  []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00:01"}},
			atOnce: 1,
			want:   map[int]string{1: "10:10:23.5 merged", 2: "10:20:33.5 merged"},
		},
		{
			// Two at a time: both groups run from 10:00:10 to 10:10:10 and merge together.
			name: "two groups at a time", rule: "github-queue+build=2",
			stays:  []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00:01"}},
			atOnce: 2,
			want:   map[int]string{1: "10:10:23.5 merged", 2: "10:10:23.5 merged"},
		},
		{
			// Four entries under a limit of two: #3 and #4 are built only once #1 and #2 have
			// passed, ten seconds after their runs ended, and merge ten minutes after that.
			name: "four entries under a limit of two", rule: "github-queue+build=2",
			stays: []stay{
				{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00"},
				{pull: 3, asks: "10:00"}, {pull: 4, asks: "10:00"},
			},
			atOnce: 2,
			want: map[int]string{
				1: "10:10:23.5 merged", 2: "10:10:23.5 merged",
				3: "10:20:33.5 merged", 4: "10:20:33.5 merged",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newDriver(t, row.rule, record(t, runs...), nil, row.stays)
			d.run(at(t, "20:00"))
			requireLeaving(t, d.leaving(), row.want)
			if got := d.atOnce(); got != row.atOnce {
				t.Errorf("the queue ran %d group runs at once; want %d, its build limit\n%s",
					got, row.atOnce, strings.Join(d.groups(), "\n"))
			}
		})
	}
}

// A queue merges no more entries at once than its group size, and the next batch follows the
// first by the gap between batches. It ports the merge-queue simulator's test "merges respect
// the merge limit and batches follow each other".
func TestTheQueueMergesAtMostTheGroupSizeAtOnce(t *testing.T) {
	t.Parallel()
	var runs []groupRun
	var stays []stay
	for pull := 1; pull <= 8; pull++ {
		runs = append(runs, groupRun{pull: pull, length: 10 * time.Minute})
		stays = append(stays, stay{pull: pull, asks: "10:00"})
	}
	// Eight groups run from 10:00:10 to 10:10:10 and pass together. With a group size of four,
	// the first four merge 13.5 seconds later and the next four two seconds after them.
	want := map[int]string{}
	for pull := 1; pull <= 4; pull++ {
		want[pull] = "10:10:23.5 merged"
	}
	for pull := 5; pull <= 8; pull++ {
		want[pull] = "10:10:25.5 merged"
	}
	d := newDriver(t, "github-queue+build=8+merge=4", record(t, runs...), nil, stays)
	d.run(at(t, "20:00"))
	requireLeaving(t, d.leaving(), want)
}

// A front entry whose group's checks failed leaves the queue, and every group built on it is
// built again without it, twenty seconds later. A failure behind an entry that is still running
// waits for it: the queue takes out the front entry alone. It ports the merge-queue simulator's
// test "a failure behind a running entry waits, then its followers rebuild".
func TestAFailedFrontEntryIsRemovedAndEveryGroupOnItIsRebuilt(t *testing.T) {
	t.Parallel()
	runs := []groupRun{
		{pull: 1, length: 40 * time.Minute},
		{pull: 2, length: 10 * time.Minute, failed: true},
		{pull: 3, length: 10 * time.Minute},
	}
	stays := []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00"}, {pull: 3, asks: "10:00"}}
	d := newDriver(t, "github-queue", record(t, runs...), nil, stays)
	d.run(at(t, "20:00"))
	// #2's group fails at 10:10:10 while #1 still runs, so it waits; #1 passes at 10:40:10 and
	// merges at 10:40:23.5; #2 is then the front and leaves at once; #3, whose group was built
	// on #1 and #2, is built again from 10:40:43.5 and merges at 10:50:57.
	requireLeaving(t, d.leaving(), map[int]string{
		1: "10:40:23.5 merged",
		2: "10:40:23.5 failed-checks",
		3: "10:50:57 merged",
	})
	want := []string{
		"#1 on [] 10:00:10 to 10:40:10",
		"#2 on [1] 10:00:10 to 10:10:10",
		"#3 on [1 2] 10:00:10 to 10:10:10",
		"#3 on [] 10:40:43.5 to 10:50:43.5 rebuilt",
	}
	if got := d.groups(); !slices.Equal(got, want) {
		t.Errorf("the queue built\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An entry the record shows leaving the queue before an entry that already stood in it goes
// ahead of every entry that did not jump, and behind the entries that jumped before it: the
// groups ahead of it stand, and every group behind it is built again. Under the arrival order
// the same stays queue in the order they came, and each entry is built once. It ports the
// merge-queue simulator's tests "a jump goes behind earlier jumps and rebuilds only behind it"
// and "no jumps builds each entry once".
func TestAJumpGoesAheadOfEveryEntryThatDidNotJump(t *testing.T) {
	t.Parallel()
	runs := []groupRun{
		{pull: 1, length: 30 * time.Minute}, {pull: 2, length: 30 * time.Minute}, {pull: 3, length: 30 * time.Minute},
	}
	// The record shows #2 and #3 leaving the queue before #1, which stood in it before them, so
	// each of them jumped; #3 jumped after #2, so it stands behind it.
	stays := []stay{
		{pull: 1, asks: "10:00", entered: "10:00", exited: "13:00", merged: true},
		{pull: 2, asks: "10:01", entered: "10:01", exited: "11:00", merged: true},
		{pull: 3, asks: "10:02", entered: "10:02", exited: "12:00", merged: true},
	}
	for _, row := range []struct {
		name   string
		rule   string
		want   map[int]string
		groups []string
	}{
		{
			// #2 jumps at 10:01 ahead of #1, whose group is built again twenty seconds later;
			// #3 jumps at 10:02 behind #2, and #1 is built again a third time behind both. #2's
			// group ends at 10:31:20 and merges at 10:31:33.5; #3's and #1's end at 10:32:20
			// and merge together.
			name: "the record's jumps", rule: "github-queue",
			want: map[int]string{
				1: "10:32:33.5 merged", 2: "10:31:33.5 merged", 3: "10:32:33.5 merged",
			},
			groups: []string{
				"#1 on [] 10:00:10 to 10:30:10",
				"#2 on [] 10:01:20 to 10:31:20",
				"#1 on [2] 10:01:20 to 10:31:20 rebuilt",
				"#3 on [2] 10:02:20 to 10:32:20",
				"#1 on [2 3] 10:02:20 to 10:32:20 rebuilt",
			},
		},
		{
			// In the order they arrived nothing jumps: each entry is built once, on the entries
			// ahead of it, and they merge in the order they came.
			name: "the order they arrived in", rule: "github-queue+order=arrival",
			want: map[int]string{
				1: "10:30:23.5 merged", 2: "10:31:23.5 merged", 3: "10:32:23.5 merged",
			},
			groups: []string{
				"#1 on [] 10:00:10 to 10:30:10",
				"#2 on [1] 10:01:10 to 10:31:10",
				"#3 on [1 2] 10:02:10 to 10:32:10",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newDriver(t, row.rule, record(t, runs...), nil, stays)
			d.run(at(t, "20:00"))
			requireLeaving(t, d.leaving(), row.want)
			if got := d.groups(); !slices.Equal(got, row.groups) {
				t.Errorf("the queue built\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(row.groups, "\n"))
			}
		})
	}
}

// A pull request of another project stands in the queue from the moment the record shows it
// entering to the moment the record shows it leaving, with the outcome the record gives: the
// rule builds no group of it, gives it no place of its own and never jumps it, and the entries
// behind it wait for it as they wait for any entry ahead.
func TestAnotherProjectsEntryArrivesAsRecordedAndIsNotOrdered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		runs  []groupRun
		stays []stay
		want  map[int]string
	}{
		{
			// The other project's entry comes after #1 and leaves at 10:20, the moment the
			// record shows, while #1's group runs; #1 merges when its own group has passed.
			name: "behind the project's own entry",
			runs: []groupRun{{pull: 1, length: 30 * time.Minute}},
			stays: []stay{
				{pull: 1, asks: "10:00"},
				{pull: 99, other: true, asks: "10:05", entered: "10:05", exited: "10:20", merged: true, cause: "merged"},
			},
			want: map[int]string{1: "10:30:23.5 merged", 99: "10:20:00 merged"},
		},
		{
			// The other project's entry stands at the front until 10:45, the moment the record
			// shows: #1's group passes at 10:11:10 and waits for it, and merges 13.5 seconds
			// after it has gone.
			name: "in front of the project's own entry",
			runs: []groupRun{{pull: 1, length: 10 * time.Minute}},
			stays: []stay{
				{pull: 99, other: true, asks: "10:00", entered: "10:00", exited: "10:45", merged: true, cause: "merged"},
				{pull: 1, asks: "10:01"},
			},
			want: map[int]string{1: "10:45:13.5 merged", 99: "10:45:00 merged"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newDriver(t, "github-queue", record(t, row.runs...), nil, row.stays)
			d.run(at(t, "20:00"))
			requireLeaving(t, d.leaving(), row.want)
			for _, group := range d.groups() {
				if strings.HasPrefix(group, "#99 ") {
					t.Errorf("the queue built %s for another project's entry", group)
				}
			}
		})
	}
}

// Another project's entry holds one of the queue's build slots while the record shows its group
// building, from that group's start to its end, so under a build limit of one the project's own
// entry builds its group only once the other's has ended: GitHub's queue counts every group it
// builds against its limit, whatever project the pull request is of.
func TestAnotherProjectsRecordedGroupHoldsABuildSlot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		start, end string
		want       map[int]string
		groups     []string
	}{
		{
			// #99's recorded group builds from 10:00:30 to 10:20 and holds the one slot: #1,
			// ready at 10:01, builds ten seconds after that slot comes free, from 10:20:10 to
			// 10:30:10, and merges 13.5 seconds after it passed, #99 having left at 10:30.
			name: "the other's group builds when the project's entry is ready", start: "10:00:30", end: "10:20",
			want:   map[int]string{1: "10:30:23.5 merged", 99: "10:30:00 merged"},
			groups: []string{"#1 on [99] 10:20:10 to 10:30:10"},
		},
		{
			// #99's recorded group has ended at 10:00:40, before #1 is ready: #1 builds ten
			// seconds after it enters, from 10:01:10 to 10:11:10, and merges 13.5 seconds after
			// #99 has left.
			name: "the other's group has ended when the project's entry is ready", start: "10:00:10", end: "10:00:40",
			want:   map[int]string{1: "10:30:13.5 merged", 99: "10:30:00 merged"},
			groups: []string{"#1 on [99] 10:01:10 to 10:11:10"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			repo := record(t, groupRun{pull: 1, length: 10 * time.Minute})
			repo.MergeGroups = append(repo.MergeGroups, window.MergeGroup{
				PullRequest: 99, Base: "main", Start: at(t, row.start), End: at(t, row.end), Conclusion: "success",
			})
			stays := []stay{
				{pull: 99, other: true, asks: "10:00", entered: "10:00", exited: "10:30", merged: true, cause: "merged"},
				{pull: 1, asks: "10:01"},
			}
			d := newDriver(t, "github-queue+build=1", repo, nil, stays)
			d.run(at(t, "20:00"))
			requireLeaving(t, d.leaving(), row.want)
			if got := d.groups(); !slices.Equal(got, row.groups) {
				t.Errorf("the queue built\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(row.groups, "\n"))
			}
		})
	}
}

// The settings the window holds in force over a queue drive it: its build limit, its group size
// and the moment each changes. A limit the rule's own name gives wins over the window's.
func TestAWindowsSettingsInForceDriveTheQueue(t *testing.T) {
	t.Parallel()
	runs := []groupRun{{pull: 1, length: 10 * time.Minute}, {pull: 2, length: 10 * time.Minute}}
	stays := []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00"}}
	for _, row := range []struct {
		name     string
		rule     string
		settings []window.QueueSettings
		want     map[int]string
	}{
		{
			// Both groups run from 10:00:10 to 10:10:10, and a group size of one merges them
			// one at a time, the second batch two seconds after the first.
			name: "a group size of one", rule: "github-queue",
			settings: []window.QueueSettings{inForce(t, "08:00", window.QueueParams{
				MaxEntriesToBuild: 2, MaxEntriesToMerge: 1, MinEntriesToMerge: 1,
			})},
			want: map[int]string{1: "10:10:23.5 merged", 2: "10:10:25.5 merged"},
		},
		{
			// The group size the rule's name gives wins over the window's: both merge at once.
			name: "a group size the name gives", rule: "github-queue+merge=2",
			settings: []window.QueueSettings{inForce(t, "08:00", window.QueueParams{
				MaxEntriesToBuild: 2, MaxEntriesToMerge: 1, MinEntriesToMerge: 1,
			})},
			want: map[int]string{1: "10:10:23.5 merged", 2: "10:10:23.5 merged"},
		},
		{
			// The settings in force at the merge are the second stretch's, which the window
			// shows from 10:05 on: both entries merge at once under its group size of two.
			name: "a group size that changed", rule: "github-queue",
			settings: []window.QueueSettings{
				inForce(t, "08:00", window.QueueParams{MaxEntriesToBuild: 2, MaxEntriesToMerge: 1, MinEntriesToMerge: 1}),
				inForce(t, "10:05", window.QueueParams{MaxEntriesToBuild: 2, MaxEntriesToMerge: 2, MinEntriesToMerge: 1}),
			},
			want: map[int]string{1: "10:10:23.5 merged", 2: "10:10:23.5 merged"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newDriver(t, row.rule, record(t, runs...), row.settings, stays)
			d.run(at(t, "20:00"))
			requireLeaving(t, d.leaving(), row.want)
		})
	}
}

// A queue whose settings ask for a minimum number of entries to merge waits for them, and
// merges what it holds once the wait the settings give has run out.
func TestTheQueueWaitsForItsMinimumEntries(t *testing.T) {
	t.Parallel()
	runs := []groupRun{{pull: 1, length: 10 * time.Minute}, {pull: 2, length: 10 * time.Minute}}
	settings := []window.QueueSettings{inForce(t, "08:00", window.QueueParams{
		MaxEntriesToBuild: 5, MaxEntriesToMerge: 5, MinEntriesToMerge: 2, MinEntriesToMergeWaitMinutes: 5,
	})}
	for _, row := range []struct {
		name  string
		stays []stay
		want  map[int]string
	}{
		{
			// #1 passes at 10:10:10 and waits, since the queue merges two entries at least;
			// #2's group, built from 10:01:10, passes at 10:11:10 and both merge 13.5 seconds
			// after the second of them passed.
			name:  "a second entry comes before the wait runs out",
			stays: []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:01"}},
			want:  map[int]string{1: "10:11:23.5 merged", 2: "10:11:23.5 merged"},
		},
		{
			// With no second entry the queue waits the five minutes the settings give and then
			// merges the one entry it holds.
			name:  "no second entry comes",
			stays: []stay{{pull: 1, asks: "10:00"}},
			want:  map[int]string{1: "10:15:10 merged"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newDriver(t, "github-queue", record(t, runs...), settings, row.stays)
			d.run(at(t, "20:00"))
			requireLeaving(t, d.leaving(), row.want)
		})
	}
}

// Under the grouping strategy that reads the head of a group alone, a group that passes merges
// every entry in it, the entries whose own group failed included; under the strategy that reads
// every entry's own group, the failed front entry leaves and the group behind it is built again.
func TestAHeadGreenGroupMergesOnItsHeadsChecks(t *testing.T) {
	t.Parallel()
	runs := []groupRun{
		{pull: 1, length: 10 * time.Minute, failed: true},
		{pull: 2, length: 12 * time.Minute},
	}
	stays := []stay{{pull: 1, asks: "10:00"}, {pull: 2, asks: "10:00:01"}}
	for _, row := range []struct {
		name     string
		strategy string
		want     map[int]string
	}{
		{
			// #1's group fails at 10:10:10, but #2's group, which holds #1's change too, is
			// still running; it passes at 10:12:10 and carries both entries into one merge.
			name: "the head of the group alone", strategy: "HEADGREEN",
			want: map[int]string{1: "10:12:23.5 merged", 2: "10:12:23.5 merged"},
		},
		{
			// Every entry answers for its own group: #1 leaves at 10:10:10, and #2's group,
			// built on it, is built again from 10:10:30 and merges at 10:22:43.5.
			name: "every entry's own group", strategy: "ALLGREEN",
			want: map[int]string{1: "10:10:10 failed-checks", 2: "10:22:43.5 merged"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := []window.QueueSettings{inForce(t, "08:00", window.QueueParams{
				MaxEntriesToBuild: 5, MaxEntriesToMerge: 5, MinEntriesToMerge: 1, GroupingStrategy: row.strategy,
			})}
			d := newDriver(t, "github-queue", record(t, runs...), settings, stays)
			d.run(at(t, "20:00"))
			requireLeaving(t, d.leaving(), row.want)
		})
	}
}
