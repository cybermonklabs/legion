package sim

import (
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// recordedReleases is every rule value the record's releases ran, and `main` the daemon's own
// rule read from record.MainRule: the admission rules a run of a recorded window picks from.
var recordedReleases = []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1", "main"}

// Every rule the record's releases ran is a rule value a caller can pick by name, and so is the
// daemon's own, with the parameters the spec's R1 names on each: the cap, the P0 bound, which
// waits give the slot back, and admission by signals with a limit for each signal.
func TestEveryRecordedReleaseIsARuleValue(t *testing.T) {
	t.Parallel()
	listed := map[string][]string{}
	for _, described := range Rules.Describe(Admission) {
		var params []string
		for _, param := range described.Params {
			params = append(params, param.Name)
		}
		listed[described.Name] = params
	}
	wantParams := []string{"cap", "p0bound", "waits", "signals"}
	for _, name := range signals.Names() {
		wantParams = append(wantParams, "limit."+name)
	}
	for _, name := range recordedReleases {
		params, registered := listed[name]
		if !registered {
			t.Errorf("no admission rule is named %s; the rules are %v", name, slices.Sorted(maps.Keys(listed)))
			continue
		}
		for _, want := range wantParams {
			if !slices.Contains(params, want) {
				t.Errorf("the admission rule %s takes no parameter %s; it takes %v", name, want, params)
			}
		}
		if _, err := Pick[AdmissionRule](Rules, Admission, name+"+cap=1"); err != nil {
			t.Errorf("picking %s+cap=1: %v", name, err)
		}
	}
}

// Each rule value a recorded release ran holds that release's own choices, read field by field
// from the rule the record's own replay kept for it: a reader who names a release gets the
// admission that release ran and not the daemon's of today.
func TestEachRecordedRuleHoldsItsReleasesChoices(t *testing.T) {
	t.Parallel()
	// The phases the daemon keeps a slot in today, those past the review on the binding of an
	// approval alone, and the phases release 19.57.3 kept one in: every phase of the workflow
	// until the merger's ready mark in merging.
	today := []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.Planning, phase.Implementing,
		phase.Testing, phase.Reviewing, phase.Step, phase.Accepting, phase.Retro, phase.Merging, phase.Held}
	beforeStep := []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.Planning, phase.Implementing,
		phase.Testing, phase.Reviewing, phase.Held}
	everyPhase := []phase.Phase{phase.Admitted, phase.AwaitingPerson, phase.Planning, phase.Implementing,
		phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging, phase.Held}
	for _, row := range []struct {
		name string
		want slotRule
	}{
		{
			// Release 19.57.3: a slot kept in every phase until the merger's ready mark in
			// merging, no wait giving it back, red checks for a conflicting head, and none of
			// the choices the releases after it brought.
			name: "legion-v19.57.3",
			want: slotRule{
				name: "legion-v19.57.3", order: lineByRank, keepsSlotIn: everyPhase,
				conflict: conflictChecksRed, releaseAtReady: true,
			},
		},
		{
			// Releases 20.25.1 and 20.42.5: the slot choices the daemon has today, and a
			// conflicting head moved back to implementing.
			name: "legion-v20.42.5",
			want: slotRule{
				name: "legion-v20.42.5", order: lineByRank, keepsSlotIn: beforeStep,
				linkWaitGivesBack: true, childrenWaitGivesBack: true, rootWaitKeepsSlot: true, conflict: conflictMovesBack,
			},
		},
		{
			// Release 22.14.1: those slot choices, and a conflicting head that keeps its phase
			// while the implementer merges the base forward at once, in every phase.
			name: "legion-v22.14.1",
			want: slotRule{
				name: "legion-v22.14.1", order: lineByRank, keepsSlotIn: beforeStep,
				linkWaitGivesBack: true, childrenWaitGivesBack: true, rootWaitKeepsSlot: true, conflict: conflictImplementerMergesForward,
			},
		},
		{
			// The daemon's own rule, read from record.MainRule and the choices the daemon now
			// always makes.
			name: "main",
			want: slotRule{
				name: "main", order: lineByPriorityFirst, keepsSlotIn: today, bindsPastReview: true,
				linkWaitGivesBack: true, childrenWaitGivesBack: true, rootWaitKeepsSlot: true, childrenWaitStopsPhase: true,
				criteriaJoinsGate: true, openChildHoldsAcceptance: true, conflict: conflictMergeForward,
				startsNow: true, retroAfterClose: true, retroBesideMerge: true, conflictDefersForRound: true,
				readmissionReleasesTree: true, verifyingChildClosed: true,
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			picked, err := Pick[AdmissionRule](Rules, Admission, row.name)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := picked.(slotRule)
			if !ok {
				t.Fatalf("the admission rule %s is a %T, not the simulator's own rule value", row.name, picked)
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("the rule %s holds\n  %+v\nwant\n  %+v", row.name, got, row.want)
			}
		})
	}
}

// The simulator's `main` is a reading of record.MainRule, the value the daemon is built with,
// and not a copy of its choices: a change of a field record.MainRule keeps changes the rule the
// simulator runs, in its fields and in what a pass under it decides.
func TestTheMainRuleReadsTheKeptFieldsOfRecordMainRule(t *testing.T) {
	t.Parallel()
	// A pass with one holder standing in the phase given: reviewing, the phase the rows below
	// take out of the daemon's rule, or accepting with no approval bound to its head, which the
	// daemon's rule keeps a slot in only with one (record.MainRule.BindsPastReview).
	holding := func(stands phase.Phase) Pass {
		return Pass{
			At: at(t, "10:00"), Kind: PassArrival, Cap: 2,
			Holding: []IssueState{{Key: "ACME-1", Phase: stands, Slot: true}},
		}
	}
	for _, row := range []struct {
		name string
		// change is what the test makes of record.MainRule before the simulator reads it.
		change func(record.SlotRule) record.SlotRule
		// reads says what the reading must then hold, and releases whether a pass under it
		// takes back the slot of a holder standing in holder.
		reads    func(slotRule) bool
		holder   phase.Phase
		releases bool
	}{
		{
			name:   "the daemon's own value",
			change: func(r record.SlotRule) record.SlotRule { return r },
			reads: func(r slotRule) bool {
				return slices.Equal(r.keepsSlotIn, record.MainRule.KeepsSlotIn) && r.linkWaitGivesBack &&
					r.startsNow && r.signals == record.MainRule.Signals
			},
			holder: phase.Reviewing,
		},
		{
			name:     "the daemon's own value past the review with no approval",
			change:   func(r record.SlotRule) record.SlotRule { return r },
			reads:    func(r slotRule) bool { return slices.Contains(r.keepsSlotIn, phase.Accepting) },
			holder:   phase.Accepting,
			releases: true,
		},
		{
			name: "a phase the daemon's rule no longer keeps a slot in",
			change: func(r record.SlotRule) record.SlotRule {
				r.KeepsSlotIn = slices.DeleteFunc(slices.Clone(r.KeepsSlotIn), func(at phase.Phase) bool {
					return at == phase.Reviewing
				})
				return r
			},
			reads:    func(r slotRule) bool { return !slices.Contains(r.keepsSlotIn, phase.Reviewing) },
			holder:   phase.Reviewing,
			releases: true,
		},
		{
			name: "a slot kept past the review with no approval bound to it",
			change: func(r record.SlotRule) record.SlotRule {
				r.BindsPastReview = false
				return r
			},
			reads:  func(r slotRule) bool { return !r.bindsPastReview },
			holder: phase.Accepting,
		},
		{
			name: "a link wait that keeps the slot",
			change: func(r record.SlotRule) record.SlotRule {
				r.LinkWaitGivesBack = false
				return r
			},
			reads:  func(r slotRule) bool { return !r.linkWaitGivesBack },
			holder: phase.Reviewing,
		},
		{
			name: "no P0 issue started outside the cap",
			change: func(r record.SlotRule) record.SlotRule {
				r.StartsNow = false
				return r
			},
			reads:  func(r slotRule) bool { return !r.startsNow },
			holder: phase.Reviewing,
		},
		{
			name: "admission by signals turned on in the daemon's own rule",
			change: func(r record.SlotRule) record.SlotRule {
				r.Signals = signals.Ceiling
				return r
			},
			reads:  func(r slotRule) bool { return r.signals == signals.Ceiling },
			holder: phase.Reviewing,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rule := mainRuleFrom(row.change(record.MainRule))
			if !row.reads(rule) {
				t.Errorf("the simulator's main reads %+v, which does not follow the changed record.MainRule", rule)
			}
			released := rule.Pass(holding(row.holder)).Release
			if gave := len(released) > 0; gave != row.releases {
				t.Errorf("a pass under it gives back %v; want the slot of a holder in %s back: %v", released, row.holder, row.releases)
			}
		})
	}
}

// capFixture is the window of the cap's tests: two issues that reach todo at 10:00 and plan for
// two hours, the first P1 and the second of the priority given, so that the line stands by
// priority and the cap decides which of them starts.
func capFixture(t *testing.T, second string) window.Window {
	t.Helper()
	first := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "12:00"))
	next := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "12:00"))
	rank(t, first, "P1", "a")
	rank(t, next, second, "b")
	return fixtureWindow(t, 1, first, next)
}

// rank gives an issue its own priority and its board rank from an hour before the fixtures' work
// begins, the moments every rule of a pass reads them at.
func rank(t *testing.T, issue *window.Issue, priority, key string) {
	t.Helper()
	issue.Priority = []window.PriorityAt{{At: at(t, "09:00"), Priority: priority}}
	issue.Rank = []window.RankAt{{At: at(t, "09:00"), Rank: key}}
}

// The cap holds the start of an issue below P0 while the holders it counts fill it, and the
// issue starts at the pass that finds a slot free. It counts no P0 holder under a rule that
// starts a P0 issue outside it, so a P0 issue below a full cap starts all the same.
func TestTheCapHoldsAStartBelowP0(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		second    string
		admission string
		want      map[string]IssueResult
	}{
		{
			// The cap of one holds ACME-2 until ACME-1's work is over and its slot comes back.
			name: "a cap of one holds the second issue", second: "P2", admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "12:00", []string{"12:00-14:00"}, "14:00"),
			},
		},
		{
			// The same window under a cap of two: the cap holds neither.
			name: "a cap of two holds neither", second: "P2", admission: "main+cap=2",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
			},
		},
		{
			// ACME-2 is P0, so it stands first in the line and starts outside the cap; the cap's
			// one slot is left for ACME-1, which the cap would otherwise have held.
			name: "the cap holds no P0 start", second: "P0", admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, capFixture(t, row.second), Options{
				Admission: row.admission, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// p0Fixture is the window of the P0 bound's tests: two P0 issues and one P1, each reaching todo
// at 10:00 and planning for two hours, under a cap of one, with the P0 bound the window holds in
// force where bound is above zero.
func p0Fixture(t *testing.T, bound int) window.Window {
	t.Helper()
	first := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "12:00"))
	second := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "12:00"))
	third := fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "12:00"))
	rank(t, first, "P0", "a")
	rank(t, second, "P0", "b")
	rank(t, third, "P1", "c")
	w := fixtureWindow(t, 1, first, second, third)
	if bound > 0 {
		w.P0Bounds = []window.BoundAt{{At: at(t, "09:00"), Bound: bound}}
	}
	return w
}

// An issue the line reads as P0 starts outside the cap, and as many of them hold a slot at once
// as the P0 bound in force allows: the bound the rule's name gives, or the window's own where its
// name gives none. Under a rule that starts no P0 issue outside the cap, each of them waits for a
// slot of the cap as any issue does.
func TestAP0IssueStartsOutsideTheCapUpToItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		bound     int
		admission string
		want      map[string]IssueResult
	}{
		{
			// No bound is in force, so both P0 issues start outside the cap at once and the
			// cap's one slot goes to the P1 issue: three issues run under a cap of one.
			name: "no bound in force", admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-3": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
			},
		},
		{
			// The rule's name bounds the P0 slots at one: ACME-2 waits until ACME-1's slot comes
			// back at 12:00, while the P1 issue takes the cap's own slot at 10:00.
			name: "the bound the rule's name gives", admission: "main+cap=1+p0bound=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "12:00", []string{"12:00-14:00"}, "14:00"),
				"ACME-3": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
			},
		},
		{
			// The window's own bound, which the rule reads where its name gives none.
			name: "the window's own bound", bound: 1, admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "12:00", []string{"12:00-14:00"}, "14:00"),
				"ACME-3": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
			},
		},
		{
			// The rule of releases 20.25.1 and 20.42.5 starts no issue outside the cap, so the
			// three run one after another on the cap's one slot, in the line's order.
			name: "a rule that starts no P0 outside the cap", admission: "legion-v20.42.5+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-2": ran(t, "12:00", []string{"12:00-14:00"}, "14:00"),
				"ACME-3": ran(t, "14:00", []string{"14:00-16:00"}, "16:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, p0Fixture(t, row.bound), Options{
				Admission: row.admission, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// boundFixture is the window of the line's test at the P0 bound: a P1 issue that holds the cap's
// one slot all day, a P0 issue that starts outside the cap, and a P0 and a P1 issue that both
// reach todo at 11:00 and wait, one for the bound and one for the cap.
func boundFixture(t *testing.T) window.Window {
	t.Helper()
	holder := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "18:00"))
	urgent := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "12:00"))
	waitsForBound := fixtureIssue(t, "ACME-3", "11:00", work(t, phase.Planning, "11:00", "13:00"))
	waitsForCap := fixtureIssue(t, "ACME-4", "11:00", work(t, phase.Planning, "11:00", "12:00"))
	rank(t, holder, "P1", "a")
	rank(t, urgent, "P0", "c")
	rank(t, waitsForBound, "P0", "b")
	rank(t, waitsForCap, "P1", "d")
	return fixtureWindow(t, 1, holder, urgent, waitsForBound, waitsForCap)
}

// A P0 issue the bound holds waits first in the line, where its priority places it: the first
// slot a P0 holder gives back is its own, before the work below P0 that has waited as long for
// the cap's slot, which goes on waiting.
func TestAP0IssueWaitsFirstInTheLineAtTheBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		admission string
		want      map[string]IssueResult
	}{
		{
			// The bound of one holds ACME-3 from 11:00; ACME-2's slot comes back at 12:00 and
			// ACME-3 takes it at once, while ACME-4 waits for the cap until 18:00.
			name: "the bound holds the P0 issue first in the line", admission: "main+cap=1+p0bound=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-18:00"}, "18:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-3": ran(t, "12:00", []string{"12:00-14:00"}, "14:00"),
				"ACME-4": ran(t, "18:00", []string{"18:00-19:00"}, "19:00"),
			},
		},
		{
			// With no bound in force the same P0 issue starts the moment it reaches the line.
			name: "no bound holds it", admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-18:00"}, "18:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-12:00"}, "12:00"),
				"ACME-3": ran(t, "11:00", []string{"11:00-13:00"}, "13:00"),
				"ACME-4": ran(t, "18:00", []string{"18:00-19:00"}, "19:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, boundFixture(t), Options{
				Admission: row.admission, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// linkWaitFixture is the window of the link wait's test: an issue that plans for four hours and
// is blocked by an unfinished issue from 11:00 to 13:00, and a second issue that reaches todo at
// 11:00 and can take the slot the wait gives back, under a cap of one.
func linkWaitFixture(t *testing.T) window.Window {
	t.Helper()
	waiter := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "14:00"))
	waiter.BlockedBy = []window.BlockLink{{Blocker: "ACME-2", From: at(t, "11:00"), To: at(t, "13:00")}}
	blocker := fixtureIssue(t, "ACME-2", "09:00")
	next := fixtureIssue(t, "ACME-3", "11:00", work(t, phase.Planning, "11:00", "12:00"))
	return fixtureWindow(t, 1, waiter, blocker, next)
}

// A started issue that waits on an unfinished blocked_by link gives its slot back under a rule
// that says a link wait does, and the waiting line gets it; under a rule that says it does not,
// the issue keeps the slot through the wait.
func TestALinkWaitGivesTheSlotBackUnderARuleThatSaysSo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		admission string
		want      map[string]IssueResult
	}{
		{
			// The daemon's own rule: the slot comes back at the pass that finds the wait and
			// ACME-3 takes it. The planning goes on through the wait, and ACME-1 takes a slot
			// again at 13:00, when the link comes off, with no start of its own.
			name: "the daemon's own rule", admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00", "13:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "", nil, ""),
				"ACME-3": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
		{
			// Release 19.57.3 gave no slot back for a wait and stopped no phase, so ACME-1 runs
			// its four hours through the wait and ACME-3 waits for its slot until 14:00.
			name: "a release that gives none back", admission: "legion-v19.57.3+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "", nil, ""),
				"ACME-3": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
			},
		},
		{
			// The daemon's own rule with the link wait alone taken out of the waits that give
			// the slot back: the planning runs its four hours as it does under every rule, and
			// the slot is held through the wait, so ACME-3 waits for it until 14:00.
			name: "only a children wait gives it back", admission: "main+cap=1+waits=children",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "", nil, ""),
				"ACME-3": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, linkWaitFixture(t), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// childrenWaitFixture is the window of the children wait's test: a parent whose design gate
// stands open from 10:00 and that plans for four hours, and a child filed under it at 11:00 that
// plans for one, under a cap of two.
func childrenWaitFixture(t *testing.T) window.Window {
	t.Helper()
	parent := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "14:00"))
	parent.Gates = openedGate(t, "10:00")
	child := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "12:00"))
	child.Parents = []window.ParentLink{{Parent: "ACME-1", From: at(t, "11:00")}}
	return fixtureWindow(t, 2, parent, child)
}

// A started parent that waits on an open child gives its slot back under a rule that says a
// children wait does; under a rule that says it does not, it keeps the slot through the wait.
func TestAChildrenWaitGivesTheSlotBackUnderARuleThatSaysSo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		admission string
		want      map[string]IssueResult
	}{
		{
			// The daemon's own rule: the open child moves the parent out of its phase, its slot
			// comes back at 11:00, and the work left starts again when the child closes.
			name: "the daemon's own rule", admission: "main+cap=2",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00", "12:00-15:00"}, "15:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
		{
			// Release 19.57.3 held no started parent for its open children at all: the parent's
			// phase runs on to 14:00 and it keeps its slot throughout.
			name: "a release that gives none back", admission: "legion-v19.57.3+cap=2",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
		{
			// The daemon's own rule with the children wait taken out of the waits that give the
			// slot back: the phase still stops and starts again, and the slot is held throughout.
			name: "only a link wait gives it back", admission: "main+cap=2+waits=link",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-15:00"}, "15:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, childrenWaitFixture(t), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// readyFixture is the window of the ready mark's test: an issue that plans for an hour and then
// stands in merging from 11:00 to 14:00, with the merger's ready mark at 12:00 where marked says
// the record holds one, and a second issue that reaches todo at 10:30 and waits for a slot.
func readyFixture(t *testing.T, marked bool) window.Window {
	t.Helper()
	merger := fixtureIssue(t, "ACME-1", "10:00",
		work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Merging, "11:00", "14:00"))
	if marked {
		merger.Timeline.Ready = []time.Time{at(t, "12:00")}
	}
	next := fixtureIssue(t, "ACME-2", "10:30", work(t, phase.Planning, "10:30", "11:30"))
	return fixtureWindow(t, 1, merger, next)
}

// Under release 19.57.3, which kept a slot in every phase of the workflow, the slot goes back at
// the merger's ready mark inside merging rather than at the end of the phase.
func TestTheSlotGoesBackAtTheReadyMarkUnderLegionV19573(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		marked    bool
		admission string
		want      map[string]IssueResult
	}{
		{
			// The mark at 12:00 gives the slot back two hours before merging ends, and ACME-2,
			// which has waited since 10:30, starts there.
			name: "the slot goes back at the mark", marked: true, admission: "legion-v19.57.3+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-12:00"}, "14:00"),
				"ACME-2": ran(t, "12:00", []string{"12:00-13:00"}, "13:00"),
			},
		},
		{
			// The same window with no mark in the record: the slot is held until the merging work
			// is over at 14:00.
			name: "no mark holds the slot to the end of merging", admission: "legion-v19.57.3+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "14:00", []string{"14:00-15:00"}, "15:00"),
			},
		},
		{
			// The daemon's own rule keeps a slot in merging only on the binding of an approval of
			// the issue's head, which this record holds none of, so the slot comes back when the
			// issue reaches merging and the mark decides nothing.
			name: "the daemon's own rule keeps no slot in merging", marked: true, admission: "main+cap=1",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-11:00"}, "14:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, readyFixture(t, row.marked), Options{
				Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, row.want)
		})
	}
}

// killFixture is the window of the kills signal's test: an issue that holds a slot all afternoon,
// a second of the priority given that reaches todo at 11:00, and one kill of the memory guard at
// 10:30, which the window records the kills signal over its whole span where recorded says so.
func killFixture(t *testing.T, priority string, recorded ...string) window.Window {
	t.Helper()
	first := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "14:00"))
	second := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "12:00"))
	rank(t, first, "P1", "a")
	rank(t, second, priority, "b")
	w := fixtureWindow(t, 2, first, second)
	w.Signals = window.SignalSeries{
		Recorded: recordedSpans(t, recorded...),
		Kills:    []window.GuardKill{{At: at(t, "10:30"), Pod: "pod-1", Role: "implementer", PID: 11, Source: "launcher"}},
	}
	return w
}

// recordedSpans is the window's record of each named signal over the whole of the fixtures' day:
// a signal the caller does not name is one the window records nowhere.
func recordedSpans(t *testing.T, names ...string) map[string][]window.Span {
	t.Helper()
	spans := make(map[string][]window.Span, len(names))
	for _, name := range names {
		spans[name] = []window.Span{{From: at(t, "08:00"), To: at(t, "20:00")}}
	}
	return spans
}

// idleFixture is the window of the idle signal's test: two issues whose work pauses from 11:00 to
// 13:00 while they keep their slots, one that works throughout, and a fourth that reaches todo at
// 12:30, when two of the three holders have been idle for more than an hour.
func idleFixture(t *testing.T) window.Window {
	t.Helper()
	var issues []*window.Issue
	for _, key := range []string{"ACME-1", "ACME-2"} {
		issues = append(issues, fixtureIssue(t, key, "10:00",
			work(t, phase.Planning, "10:00", "11:00"), work(t, phase.Implementing, "13:00", "16:00")))
	}
	issues = append(issues,
		fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "16:00")),
		fixtureIssue(t, "ACME-4", "12:30", work(t, phase.Planning, "12:30", "13:30")))
	w := fixtureWindow(t, 4, issues...)
	w.Signals = window.SignalSeries{Recorded: recordedSpans(t, signals.Idle)}
	return w
}

// A signal at or above its limit holds the start of an issue below P0 under a rule that admits by
// signals, and the start is made at the pass of the moment the signal falls below it again, which
// the rule asks the run for. A P0 issue, which starts outside the cap, is held by no signal.
func TestASignalOverItsLimitHoldsAStartBelowP0(t *testing.T) {
	t.Parallel()
	t.Run("the kills the window records", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name      string
			priority  string
			admission string
			want      map[string]IssueResult
		}{
			{
				// The kill at 10:30 counts for the hour after it, so the kills signal is at its
				// limit of one when ACME-2 reaches the line at 11:00. The rule asks for a pass at
				// 11:30, where the kill leaves the hour, and ACME-2 starts there.
				name: "a signal at its limit holds the start", priority: "P1",
				admission: "main+cap=2+signals=ceiling+limit.kills=1",
				want: map[string]IssueResult{
					"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
					"ACME-2": ran(t, "11:30", []string{"11:30-12:30"}, "12:30"),
				},
			},
			{
				// The same window and rule with ACME-2 P0: it starts outside the cap, which the
				// signals do not decide, so the kill holds it not at all.
				name: "a signal holds no P0 start", priority: "P0",
				admission: "main+cap=2+signals=ceiling+limit.kills=1",
				want: map[string]IssueResult{
					"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
					"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
				},
			},
			{
				// The same window under a rule that admits by no signal: the cap of two alone
				// decides, and ACME-2 starts when it reaches the line.
				name: "a rule that admits by no signal", priority: "P1", admission: "main+cap=2",
				want: map[string]IssueResult{
					"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
					"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
				},
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, killFixture(t, row.priority, signals.Kills), Options{
					Admission: row.admission, Merge: "recorded", Priority: "priority-first", Seed: 1,
				})
				requireIssues(t, got, row.want)
			})
		}
	})

	// The idle share is read from the run's own holders and their own work, not from the record's:
	// at 12:30 two of the run's three holders have held their slots with no work for more than an
	// hour, so the share is two thirds and the limit of a half holds ACME-4's start until 13:00,
	// where both of them start their next work.
	t.Run("the idle share of the run's own holders", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name      string
			admission string
			want      map[string]IssueResult
		}{
			{
				name: "the idle share at its limit holds the start", admission: "main+cap=4+signals=ceiling+limit.idle=0.5",
				want: map[string]IssueResult{
					"ACME-1": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
					"ACME-2": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
					"ACME-3": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
					"ACME-4": ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
				},
			},
			{
				name: "a rule that admits by no signal", admission: "main+cap=4",
				want: map[string]IssueResult{
					"ACME-1": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
					"ACME-2": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
					"ACME-3": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
					"ACME-4": ran(t, "12:30", []string{"12:30-13:30"}, "13:30"),
				},
			},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, idleFixture(t), Options{
					Admission: row.admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, row.want)
			})
		}
	})
}

// idleFixture's gap holders ended planning at 11:00 and next work at 13:00. Without a kept
// link they are idle for more than DefaultIdleAfter at ACME-4's 12:30 arrival: 2/3 >= 0.5
// holds its start until their next work. An unfinished link instead makes both holders issue,
// so the idle share is zero and ACME-4 starts at 12:30 without moving their recorded due times.
func TestAKeptLinkWaitDoesNotCountAsIdleForSignalAdmission(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		linkEnd      string
		blockerState string
		start        string
		done         string
	}{
		{
			name: "the link stands", start: "12:30", done: "13:30",
		},
		{
			name: "the link ends", linkEnd: "12:15", start: "13:00", done: "14:00",
		},
		{
			name: "the unworked blocker closes", blockerState: "done", start: "13:00", done: "14:00",
		},
		{
			name: "the blocker finishes its simulated work", blockerState: "worked", start: "13:00", done: "14:00",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := idleFixture(t)
			blocker := fixtureIssue(t, "ACME-9", "09:00")
			blockerResult := ran(t, "", nil, "")
			switch row.blockerState {
			case "done":
				blocker.Status = append(blocker.Status, window.StatusAt{At: at(t, "12:15"), Status: "done"})
			case "worked":
				blocker = fixtureIssue(t, "ACME-9", "09:00", work(t, phase.Planning, "09:00", "12:15"))
				blockerResult = ran(t, "09:00", []string{"09:00-12:15"}, "12:15")
			}
			w.Issues[blocker.Key] = blocker
			for _, key := range []string{"ACME-1", "ACME-2"} {
				w.Issues[key].BlockedBy = []window.BlockLink{{
					Blocker: blocker.Key, From: at(t, "10:30"), To: moment(t, row.linkEnd),
				}}
			}
			got := runFixture(t, w, Options{
				Admission: "legion-v19.57.3+cap=4+signals=ceiling+limit.idle=0.5",
				Merge:     "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
				"ACME-2": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
				"ACME-3": ran(t, "10:00", []string{"10:00-16:00"}, "16:00"),
				"ACME-4": ran(t, row.start, []string{row.start + "-" + row.done}, row.done),
				"ACME-9": blockerResult,
			})
		})
	}
}

// acceptedParentWindow's ACME-3 holds its slot with no work from 09:30, when its architect's work
// ends and its parent reaches retro, and that accepted parent holds its planning until 12:15.
// The daemon reads such a holder idle, so when ACME-4 reaches the line at 11:00 ACME-3 has been
// idle for DefaultIdleAfter and more: the idle share of the one holder is 1, and the limit of a
// half holds ACME-4's start. The parent's move to done at 12:15 is both its recorded exit and an
// edge of its recorded phases, each a pass of its own: the first starts ACME-3's planning, read
// while ACME-3 is still idle, and the second, with ACME-3 working, starts ACME-4. A holder read
// stopped there would leave the share at zero and start ACME-4 at its arrival.
func TestAHolderWaitingOnAnAcceptedAncestorCountsAsIdleForSignalAdmission(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"legion-v19.57.3", "main"} {
		t.Run(admission, func(t *testing.T) {
			t.Parallel()
			w := acceptedParentWindow(t)
			arriving := fixtureIssue(t, "ACME-4", "11:00", work(t, phase.Planning, "11:00", "12:00"))
			w.Issues[arriving.Key] = arriving
			w.Signals = window.SignalSeries{Recorded: recordedSpans(t, signals.Idle)}
			got := runFixture(t, w, Options{
				Admission: admission + "+cap=3+signals=ceiling+limit.idle=0.5",
				Merge:     "recorded", Priority: "rank", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "", nil, ""),
				"ACME-2": ran(t, "", nil, ""),
				"ACME-3": ran(t, "09:00", []string{"09:00-13:15"}, "13:15"),
				"ACME-4": ran(t, "12:15", []string{"12:15-13:15"}, "13:15"),
			})
		})
	}
}

// A signal the window records nowhere gives no reading, and a reading the window does not hold
// holds no start, whatever limit the rule's name sets on it. The run names each such signal, so a
// reader of a window collected where a deployment kept no record of one knows which limits
// decided nothing.
func TestASignalWithNoReadingHoldsNoStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		recorded   []string
		admission  string
		unrecorded []string
	}{
		{
			// The window holds the kill of 10:30 but records the kills signal nowhere, so the
			// limit on it binds nothing and ACME-2 starts when it reaches the line.
			name: "a signal the window records nowhere", admission: "main+cap=2+signals=ceiling+limit.kills=1",
			unrecorded: []string{signals.Idle, signals.Queue, signals.Provider, signals.Kills, signals.Approvals},
		},
		{
			// A window with no provider record, as a window of a span the deployment kept none
			// over is: the provider gives no reading and its limit holds nothing.
			name: "a window with no provider record", recorded: []string{signals.Kills},
			admission:  "main+cap=2+signals=ceiling+limit.provider=0.5",
			unrecorded: []string{signals.Idle, signals.Queue, signals.Provider, signals.Approvals},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := runFixture(t, killFixture(t, "P1", row.recorded...), Options{
				Admission: row.admission, Merge: "recorded", Priority: "priority-first", Seed: 1,
			})
			requireIssues(t, got, map[string]IssueResult{
				"ACME-1": ran(t, "10:00", []string{"10:00-14:00"}, "14:00"),
				"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
			})
			if !slices.Equal(got.UnrecordedSignals, row.unrecorded) {
				t.Errorf("the run says it has no reading of %v; want %v", got.UnrecordedSignals, row.unrecorded)
			}
		})
	}
}

// Under the daemon's own rule a link wait gives the slot back and leaves the phase running: the
// issue goes on working through the wait, as the daemon's own release says it does (admit's
// releaseSlotsForWaits, "an issue this one frees goes on working and keeps its place in the
// line"), and the pass that finds the wait over hands it a slot again with no start of its own.
// Only an open child stops a started issue's phase, by the move into awaiting_children.
func TestALinkWaitLeavesThePhaseRunningAndGivesTheSlotBackToWorkUnderWay(t *testing.T) {
	t.Parallel()
	got := runFixture(t, linkWaitFixture(t), Options{
		Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1,
	})
	// ACME-1's four hours of planning run from 10:00 to 14:00 through the wait. Its slot comes
	// back at 11:00, ACME-3 takes it and is done at 12:00, and ACME-1 takes a slot again at
	// 13:00, when the link comes off, without starting anything.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:00", "13:00-14:00"}, "14:00"),
		"ACME-2": ran(t, "", nil, ""),
		"ACME-3": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
	})
}

// The line offers a slot to work that came back before work that never started, whatever the
// board's rank says: the daemon's line stands in two parts within each priority's band, the
// issues it has already started whose work came back and then the issues whose first phase has
// never started (record.PartReturned, record.PartStarting, record.Waiting). Every rule the
// recorded releases ran reads the two parts the same way; they band no priority before them
// (SlotRule.PriorityFirst at their tags), which the `rank` rule this runs under holds.
func TestTheLineOffersWorkThatCameBackBeforeWorkThatNeverStarted(t *testing.T) {
	t.Parallel()
	// ACME-1 plans for an hour, stands in accepting for half of one, which keeps it no slot with
	// no approval of its head bound to one, and
	// its implementing falls due at 12:00; ACME-2 takes the slot its acceptance freed and is
	// done at 12:00; ACME-3 reaches the line at 11:30 and has never started. Its board rank
	// stands above ACME-1's, so only the line's two parts can decide the slot at 12:00.
	back := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00"),
		work(t, phase.Accepting, "11:00", "11:30"), work(t, phase.Implementing, "12:00", "13:00"))
	back.Rank = []window.RankAt{{At: at(t, "09:00"), Rank: "b0"}}
	holder := fixtureIssue(t, "ACME-2", "11:00", work(t, phase.Planning, "11:00", "12:00"))
	holder.Rank = []window.RankAt{{At: at(t, "09:00"), Rank: "c0"}}
	fresh := fixtureIssue(t, "ACME-3", "11:30", work(t, phase.Planning, "12:00", "13:00"))
	fresh.Rank = []window.RankAt{{At: at(t, "09:00"), Rank: "a0"}}

	got := runFixture(t, fixtureWindow(t, 1, back, holder, fresh), Options{
		Admission: "main+cap=1", Merge: "recorded", Priority: "rank", Seed: 1,
	})

	// The slot ACME-2 gives back at 12:00 goes to ACME-1, whose work came back, and ACME-3
	// waits for the one ACME-1 gives back at 13:00.
	requireIssues(t, got, map[string]IssueResult{
		"ACME-1": ran(t, "10:00", []string{"10:00-11:00", "12:00-13:00"}, "13:00"),
		"ACME-2": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		"ACME-3": ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
	})
}
