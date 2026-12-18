package sim

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// fixtureDay is the day every fixture window of these tests stands on, as the record's own
// fixture windows do, with neutral keys.
const fixtureDay = "2001-03-05T"

// at is a moment of the fixtures' day, written as a clock: "10:00" or "10:15:30".
func at(t *testing.T, clock string) time.Time {
	t.Helper()
	if strings.Count(clock, ":") == 1 {
		clock += ":00"
	}
	moment, err := time.Parse(time.RFC3339, fixtureDay+clock+"Z")
	if err != nil {
		t.Fatalf("the fixtures' day has no moment %q: %v", clock, err)
	}
	return moment
}

// moment is at, or the zero time for "": a moment a run may not reach.
func moment(t *testing.T, clock string) time.Time {
	t.Helper()
	if clock == "" {
		return time.Time{}
	}
	return at(t, clock)
}

// work is one recorded work segment of a phase, from one moment of the fixtures' day to another.
func work(t *testing.T, name phase.Phase, from, to string) window.WorkSegment {
	t.Helper()
	return window.WorkSegment{Phase: string(name), Start: at(t, from), End: at(t, to), EndedBy: "move"}
}

// fixtureIssue is an issue of a fixture window: it reaches todo with the project's label at the
// moment todo names, works the given segments, and closes when its last finite segment ends.
// A test of unfinished or parked work supplies its own leaves instead.
func fixtureIssue(t *testing.T, key, todo string, segments ...window.WorkSegment) *window.Issue {
	t.Helper()
	issue := &window.Issue{
		Key:      key,
		Project:  "ACME",
		Status:   []window.StatusAt{{At: at(t, todo), Status: "todo"}},
		Labels:   []window.LabelsAt{{At: at(t, todo), Labels: []string{"legion"}}},
		Timeline: window.IssueTimeline{Segments: segments},
	}
	if len(segments) > 0 {
		if end := segments[len(segments)-1].End; !end.IsZero() {
			issue.Timeline.Leaves = []window.Leave{{At: end, Status: "done"}}
		}
	}
	return issue
}

// fixtureWindow is a window of the fixtures' day: from 08:00 to 20:00, with slots as the cap in
// force from the day's start and a tick every two hours from its start (08:00, 10:00, …), so a
// test can put a moment of its own between two ticks.
func fixtureWindow(t *testing.T, slots int, issues ...*window.Issue) window.Window {
	t.Helper()
	w := window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         at(t, "08:00"),
		To:           at(t, "20:00"),
		Caps:         []window.CapAt{{At: at(t, "00:00"), Cap: slots}},
		TickInterval: window.Duration(2 * time.Hour),
		Issues:       map[string]*window.Issue{},
	}
	for _, issue := range issues {
		w.Issues[issue.Key] = issue
	}
	return w
}

// ran is what a run is expected to give of one issue: its first start, each slot it took and
// gave back as "<taken>-<given>", and its done time, each a moment of the fixtures' day and ""
// for a moment the run never reached.
func ran(t *testing.T, start string, slots []string, done string) IssueResult {
	t.Helper()
	out := IssueResult{FirstStart: moment(t, start), Done: moment(t, done)}
	for _, slot := range slots {
		taken, given, _ := strings.Cut(slot, "-")
		out.Slots = append(out.Slots, SlotSpan{Taken: at(t, taken), Given: moment(t, given)})
	}
	return out
}

// runFixture runs w under opts, failing t for a run that cannot be made.
func runFixture(t *testing.T, w window.Window, opts Options) Result {
	t.Helper()
	out, err := Run(w, opts)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return out
}

// requireIssues fails t for each issue whose first start, slots or done time the run does not
// give as want gives it, and for each issue the run holds that want names none of.
func requireIssues(t *testing.T, got Result, want map[string]IssueResult) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if !reflect.DeepEqual(got.Issues[key], want[key]) {
			t.Errorf("%s ran as %s; want %s", key, showIssue(got.Issues[key]), showIssue(want[key]))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got.Issues)) {
		if _, ok := want[key]; !ok {
			t.Errorf("the run holds %s, which the test names none of: %s", key, showIssue(got.Issues[key]))
		}
	}
}

// showIssue is one issue's run on one line: its first start, its slots and its done time as
// clocks of the fixtures' day.
func showIssue(got IssueResult) string {
	slots := make([]string, len(got.Slots))
	for i, slot := range got.Slots {
		slots[i] = clock(slot.Taken) + "-" + clock(slot.Given)
	}
	return fmt.Sprintf("start %s, slots [%s], done %s", clock(got.FirstStart), strings.Join(slots, " "), clock(got.Done))
}

// clock is a moment of the fixtures' day as its clock, or "none" for a moment no run reached.
func clock(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format("15:04:05")
}

// The rules these tests register in Rules, the registry a run picks from when its caller names
// none: an admission rule with a cap, one that starts P0 work by the line's order alone, one
// that draws the work it starts, a priority rule that orders the line by arrival, one that
// reverses the board's rank and a merge rule that merges the newest entry of a queue first. No
// file of the package knows them, so a run that picks one by name shows that a rule of its own
// needs no change of the loop (R1).
func init() {
	registerOrPanic(Admission, Rule[AdmissionRule]{
		Name: "test-cap",
		Doc:  "start the issues of the line up to a cap, keeping a slot in every phase but accepting, retro and merging",
		Params: []Param{
			{Name: "cap", Doc: "the most slots the rule gives at once"},
			{Name: "stops", Doc: "yes where a wait stops the phase under way"},
		},
		New: func(given Params) (AdmissionRule, error) {
			slots, err := wholeParam(given, "cap")
			if err != nil {
				return nil, err
			}
			return capRule{slots: slots, stops: given["stops"] == "yes"}, nil
		},
	})
	registerOrPanic(Admission, Rule[AdmissionRule]{
		Name:   "test-p0-rank",
		Doc:    "start the P0 issues of the line alone, in the line's order, up to a cap",
		Params: []Param{{Name: "cap", Doc: "the most slots the rule gives at once"}},
		New: func(given Params) (AdmissionRule, error) {
			slots, err := wholeParam(given, "cap")
			if err != nil {
				return nil, err
			}
			return p0RankRule{slots: slots}, nil
		},
	})
	registerOrPanic(Admission, Rule[AdmissionRule]{
		Name:   "test-draw",
		Doc:    "start the issues of the line drawn at random, up to a cap",
		Params: []Param{{Name: "cap", Doc: "the most slots the rule gives at once"}},
		New: func(given Params) (AdmissionRule, error) {
			slots, err := wholeParam(given, "cap")
			if err != nil {
				return nil, err
			}
			return drawRule{slots: slots}, nil
		},
	})
	registerOrPanic(Priority, Rule[PriorityRule]{
		Name: "test-reverse-rank",
		Doc:  "order the line by board rank, the last rank first",
		New:  func(Params) (PriorityRule, error) { return reverseRankRule{}, nil },
	})
	registerOrPanic(Priority, Rule[PriorityRule]{
		Name: "test-arrival",
		Doc:  "order the line by arrival, the oldest first",
		New:  func(Params) (PriorityRule, error) { return arrivalRule{}, nil },
	})
	registerOrPanic(Merge, Rule[MergeRule]{
		Name: "test-newest-first",
		Doc:  "merge the newest entry of a queue first, each after the stay the record gave it",
		New:  func(Params) (MergeRule, error) { return &newestFirstRule{due: map[string]pendingMerge{}}, nil },
	})
}

// registerOrPanic registers a rule of the tests, as mustRegister does for the simulator's own:
// a refusal is this file's own mistake, which no run could meet.
func registerOrPanic[T any](kind Kind, rule Rule[T]) { mustRegister(kind, rule) }

// wholeParam is the whole number the parameter name was given, or the refusal of a value that is
// none.
func wholeParam(given Params, name string) (int, error) {
	value, ok := given[name]
	if !ok {
		return 0, fmt.Errorf("it needs %s=<whole number>", name)
	}
	whole, err := strconv.Atoi(value)
	if err != nil || whole < 0 {
		return 0, fmt.Errorf("%s is %q, not a whole number", name, value)
	}
	return whole, nil
}

// keepsSlotInTest says whether a phase keeps one of the cap's slots under the test rules: every
// phase but accepting, retro and merging, the three the record's own releases leave out.
func keepsSlotInTest(at phase.Phase) bool {
	return at != phase.Accepting && at != phase.Retro && at != phase.Merging
}

// releaseSlotless is the release part of each test admission rule: the slot of every holder that
// stands in a phase keeping none comes back, and held is how many of the cap's slots the rest
// hold.
func releaseSlotless(p Pass) (release []string, held int) {
	for _, state := range p.Holding {
		if keepsSlotInTest(state.Phase) {
			held++
			continue
		}
		release = append(release, state.Key)
	}
	return release, held
}

// startInOrder starts the issues of the line that takes, in the line's own order: one that
// stands in a phase keeping no slot starts at once, one that holds a slot keeps it, and the rest
// start while fewer than slots of the cap's slots are held.
func startInOrder(p Pass, slots int, takes func(IssueState) bool) Decision {
	release, held := releaseSlotless(p)
	decision := Decision{Release: release}
	for _, state := range p.Line {
		switch {
		case takes != nil && !takes(state):
		case !keepsSlotInTest(state.Phase):
			decision.Start = append(decision.Start, Start{Key: state.Key})
		case state.Slot:
			decision.Start = append(decision.Start, Start{Key: state.Key, Slot: true})
		case held < slots:
			held++
			decision.Start = append(decision.Start, Start{Key: state.Key, Slot: true})
		}
	}
	return decision
}

// capRule is a rule no release of the record ran, which these tests keep because they need one:
// it starts the issues of the line up to a cap, every phase but accepting, retro and merging
// keeps its slot, no wait gives a slot back, and whether a wait stops the phase is a parameter
// of its name, which no rule value of the record's releases makes a choice of.
type capRule struct {
	slots int
	stops bool
}

func (r capRule) Pass(p Pass) Decision        { return startInOrder(p, r.slots, nil) }
func (r capRule) WaitStopsPhase(string) bool  { return r.stops }
func (r capRule) NextDeadline(Pass) time.Time { return time.Time{} }

// p0RankRule starts the P0 issues of the line alone, in the line's order, up to a cap: the
// candidate rule of the spec's R7 that runs board rank alone.
type p0RankRule struct{ slots int }

func (r p0RankRule) Pass(p Pass) Decision {
	return startInOrder(p, r.slots, func(state IssueState) bool { return state.Priority == "P0" })
}
func (p0RankRule) WaitStopsPhase(string) bool  { return false }
func (p0RankRule) NextDeadline(Pass) time.Time { return time.Time{} }

// drawRule starts the issues of the line up to a cap, each drawn from the line by the run's
// seed, so that another seed starts another issue and nothing else changes.
type drawRule struct{ slots int }

func (r drawRule) Pass(p Pass) Decision {
	decision := Decision{}
	release, held := releaseSlotless(p)
	decision.Release = release
	var waiting []IssueState
	for _, state := range p.Line {
		switch {
		case !keepsSlotInTest(state.Phase):
			decision.Start = append(decision.Start, Start{Key: state.Key})
		case state.Slot:
			decision.Start = append(decision.Start, Start{Key: state.Key, Slot: true})
		default:
			waiting = append(waiting, state)
		}
	}
	for held < r.slots && len(waiting) > 0 {
		drawn := p.Draw.IntN(len(waiting))
		decision.Start = append(decision.Start, Start{Key: waiting[drawn].Key, Slot: true})
		waiting = slices.Delete(waiting, drawn, drawn+1)
		held++
	}
	return decision
}
func (drawRule) WaitStopsPhase(string) bool  { return false }
func (drawRule) NextDeadline(Pass) time.Time { return time.Time{} }

// arrivalRule orders the line by arrival, the oldest first, and by issue key where two issues
// arrived in the same instant, so one window gives one order.
type arrivalRule struct{}

func (arrivalRule) Order(line []IssueState) []IssueState {
	slices.SortStableFunc(line, func(a, b IssueState) int {
		if arrival := a.Arrived.Compare(b.Arrived); arrival != 0 {
			return arrival
		}
		return strings.Compare(a.Key, b.Key)
	})
	return line
}

// reverseRankRule orders the line by board rank, the last rank first.
type reverseRankRule struct{}

func (reverseRankRule) Order(line []IssueState) []IssueState {
	slices.SortStableFunc(line, func(a, b IssueState) int {
		if a.Rank != b.Rank {
			return strings.Compare(b.Rank, a.Rank)
		}
		return strings.Compare(a.Key, b.Key)
	})
	return line
}

// newestFirstRule merges the entry that entered a queue last first, each after the stay the
// record gave it, so a queue's order is the reverse of the record's. The stay of a queue's
// newest entry begins when that entry becomes the newest, and the rule keeps the moment it
// then set, as a rule that builds groups of its own keeps the state of its groups.
type newestFirstRule struct{ due map[string]pendingMerge }

// pendingMerge is the entry a queue merges next and the moment it merges at.
type pendingMerge struct {
	pull int
	at   time.Time
}

func (r *newestFirstRule) Step(q Queue, at time.Time) MergeStep {
	var step MergeStep
	for _, entry := range q.Waiting {
		step.Enters = append(step.Enters, entry.PullRequest)
	}
	if len(step.Enters) > 0 {
		return step
	}
	var newest *QueueEntry
	for i := range q.Entries {
		entry := &q.Entries[i]
		if newest == nil || entry.Entered.After(newest.Entered) ||
			(entry.Entered.Equal(newest.Entered) && entry.PullRequest > newest.PullRequest) {
			newest = entry
		}
	}
	if newest == nil {
		delete(r.due, q.Repo)
		return step
	}
	due, set := r.due[q.Repo]
	if !set || due.pull != newest.PullRequest {
		stay := newest.RecordedExited.Sub(newest.RecordedEntered)
		if stay < 0 {
			stay = 0
		}
		due = pendingMerge{pull: newest.PullRequest, at: at.Add(stay)}
		r.due[q.Repo] = due
	}
	if due.at.After(at) {
		step.Next = due.at
		return step
	}
	delete(r.due, q.Repo)
	step.Leaves = append(step.Leaves, MergeOutcome{PullRequest: due.pull, Merged: true, Cause: "merged"})
	return step
}

// queueFixture is the window of the merge tests: three issues that reach todo at 10:00 under a
// cap of one, two of them with a pull request whose entry into the queue the record shows
// during its merging work, with the ranks and priorities the line's order reads.
func queueFixture(t *testing.T) window.Window {
	t.Helper()
	first := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Merging, "11:00", "11:30"))
	second := fixtureIssue(t, "ACME-2", "10:00",
		work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Merging, "11:00", "11:30"))
	third := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00"))
	for _, ranked := range []struct {
		issue          *window.Issue
		priority, rank string
		repo           string
	}{
		{first, "P0", "c", "acme/repo-1"},
		{second, "P0", "a", "acme/repo-1"},
		{third, "P1", "b", ""},
	} {
		ranked.issue.Priority = []window.PriorityAt{{At: at(t, "10:00"), Priority: ranked.priority}}
		ranked.issue.Rank = []window.RankAt{{At: at(t, "10:00"), Rank: ranked.rank}}
		ranked.issue.Repo = ranked.repo
	}
	w := fixtureWindow(t, 1, first, second, third)
	w.Repositories = map[string]*window.Repository{"acme/repo-1": {
		BaseBranch: "main",
		PullRequests: []window.PullRequest{
			{Number: 10, Issue: "ACME-1", Base: "main", QueueStays: []window.QueueStay{
				{Entered: at(t, "11:10"), Exited: at(t, "13:00"), Merged: true, ExitCause: "merged"},
			}},
			{Number: 20, Issue: "ACME-2", Base: "main", QueueStays: []window.QueueStay{
				{Entered: at(t, "11:10"), Exited: at(t, "14:00"), Merged: true, ExitCause: "merged"},
			}},
		},
	}}
	return w
}

// A rule of each kind that only a test file registers runs by its name: the run picks each from
// the registry by name, and the work it starts, the order it starts it in and the order its
// queue merges in are the ones those rules imply, beside the same window under the rules the
// simulator's own files register.
func TestARuleRegisteredInATestFileRunsByName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                       string
		admission, merge, priority string
		want                       map[string]IssueResult
	}{
		{
			// The line runs by rank, last first: ACME-1 (rank c), ACME-3 (b), ACME-2 (a). The
			// P0 rule passes over ACME-3, which is P1, and the cap of one holds ACME-2 back
			// until ACME-1 reaches merging, which keeps it no slot with no approval of its head
			// bound to one. ACME-2's work moves with its start, so its pull request enters the
			// queue an hour after the record's 11:10.
			// The queue merges the newest entry first, each after its recorded stay: #20 at
			// 12:10 + 2h50m, then #10 at 15:00 + 1h50m.
			name:      "the rules the test registers",
			admission: "test-p0-rank+cap=1", merge: "test-newest-first", priority: "test-reverse-rank",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "16:50"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "15:00"),
				"ACME-3": ran(t, "", nil, ""),
			},
		},
		{
			// The same window under a rule a release of the record ran, the oldest arrival
			// first and the record's own merges: the three issues start in key order as the
			// cap frees a slot, and each pull request leaves the queue at the moment the
			// record shows. Release 20.42.5 started no P0 issue outside the cap, so the cap of
			// one holds the two P0 issues of the window as it holds any other.
			name:      "a rule the simulator registers",
			admission: "legion-v20.42.5+cap=1", merge: "recorded", priority: "test-arrival",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "13:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "14:00"),
				"ACME-3": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, queueFixture(t), Options{
				Admission: row.admission, Merge: row.merge, Priority: row.priority, Seed: 1,
			})
			requireIssues(t, got, row.want)
			if want := (map[Kind]string{Admission: row.admission, Merge: row.merge, Priority: row.priority}); !reflect.DeepEqual(got.Rules, want) {
				t.Errorf("the run names the rules %v; want %v", got.Rules, want)
			}
		})
	}
}

// drawFixture is the window of the seed tests: two issues that reach todo at 10:00 and one that
// reaches it at 14:00, under a cap of one, so that the rule draws which of the first two starts
// and the third starts whatever it drew.
func drawFixture(t *testing.T) window.Window {
	t.Helper()
	return fixtureWindow(t, 1,
		fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00")),
		fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00")),
		fixtureIssue(t, "ACME-3", "14:00", work(t, phase.Planning, "14:00", "15:00")),
	)
}

// The same window, rules and seed give the same result, draws and all.
func TestTheSameSeedGivesTheSameResult(t *testing.T) {
	t.Parallel()
	opts := Options{Admission: "test-draw+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1}
	first := runFixture(t, drawFixture(t), opts)
	second := runFixture(t, drawFixture(t), opts)
	if !reflect.DeepEqual(first, second) {
		t.Errorf("two runs of one seed differ:\n  %+v\n  %+v", first, second)
	}
	// Under seed 1 the draw takes the second issue of the line first, and the first issue waits
	// for the slot it gives back; the third starts at its own arrival whatever the draw took.
	requireIssues(t, first, map[string]IssueResult{
		"ACME-1": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
		"ACME-3": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
	})
}

// Another seed changes what the run draws and nothing else: the drawn start swaps between the
// two issues the rule chooses from, and the issue no draw reaches keeps its times.
func TestAnotherSeedChangesOnlyWhatIsDrawn(t *testing.T) {
	t.Parallel()
	options := func(seed uint64) Options {
		return Options{Admission: "test-draw+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: seed}
	}
	// Seed 1 draws the second issue of the line, seed 5 the first.
	requireIssues(t, runFixture(t, drawFixture(t), options(1)), map[string]IssueResult{
		"ACME-1": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		"ACME-2": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
		"ACME-3": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
	})
	requireIssues(t, runFixture(t, drawFixture(t), options(5)), map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
		"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		"ACME-3": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
	})
}

// An admission rule that asks for a deadline gets a pass of kind deadline at the moment it
// named, as the rule that admits by signals will ask for the next moment a signal would cross
// its limit. The rule here starts its issue at a deadline pass alone, and the window has no
// other event at that moment, so the start is the deadline pass's own.
func TestASignalsDeadlineRunsAPassOfKindDeadline(t *testing.T) {
	t.Parallel()
	deadline := at(t, "11:00")
	var passes []Pass
	registry := NewRegistry()
	if err := Register(registry, Admission, Rule[AdmissionRule]{
		Name: "test-deadline",
		Doc:  "start the line at a pass of kind deadline alone, asking for one deadline",
		New: func(Params) (AdmissionRule, error) {
			return &deadlineRule{deadline: deadline, passes: &passes}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := Register(registry, Priority, Rule[PriorityRule]{
		Name: "test-arrival", Doc: "order the line by arrival",
		New: func(Params) (PriorityRule, error) { return arrivalRule{}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	if err := Register(registry, Merge, Rule[MergeRule]{
		Name: "test-recorded", Doc: "merge at the recorded moment",
		New: func(Params) (MergeRule, error) { return recordedMergeRule{}, nil },
	}); err != nil {
		t.Fatal(err)
	}

	w := fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00")))
	got := runFixture(t, w, Options{
		Rules: registry, Admission: "test-deadline", Merge: "test-recorded", Priority: "test-arrival", Seed: 1,
	})
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
	})
	var deadlines []time.Time
	for _, pass := range passes {
		if pass.Kind == PassDeadline {
			deadlines = append(deadlines, pass.At)
		}
	}
	if len(deadlines) != 1 || !deadlines[0].Equal(deadline) {
		t.Errorf("the run made the passes of kind deadline %v; want one at %s", deadlines, clock(deadline))
	}
}

// deadlineRule asks for one pass of kind deadline and starts the line's issues at a pass of that
// kind alone, keeping every pass it was given.
type deadlineRule struct {
	deadline time.Time
	passes   *[]Pass
}

func (r *deadlineRule) Pass(p Pass) Decision {
	*r.passes = append(*r.passes, p)
	if p.Kind != PassDeadline {
		return Decision{}
	}
	return startInOrder(p, 1, nil)
}

func (*deadlineRule) WaitStopsPhase(string) bool { return false }

func (r *deadlineRule) NextDeadline(p Pass) time.Time {
	if p.At.Before(r.deadline) {
		return r.deadline
	}
	return time.Time{}
}
