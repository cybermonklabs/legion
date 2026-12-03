package record

import (
	"cmp"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The first waiter is selected in line order. Holders are compared with it by local priority
// and then board rank, or by board rank alone when the setting is board_rank_alone.
//
// The two holders have no priority, of their own or from a tree root, so they stand in the band
// after P3, behind a first waiting issue at P0 whatever their ranks: the count is both of them.
// With no priority on either side there is one band, and the count falls to the rank.
func TestTheHoldersBelowTheFirstWaitingIssueAreCountedByItsBandFirst(t *testing.T) {
	admitted := time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC)
	// root is a root of a tree of its own under the project ACME, with priority as its own.
	root := func(key, status string, stands phase.Phase, rank string, priority Priority) Issue {
		issue := withPriority(linePartIssue(key, key, status, stands, rank), priority)
		issue.Project = "ACME"
		return issue
	}
	said := func(line []LineEntry) []string {
		keys := make([]string, len(line))
		for i, entry := range line {
			keys[i] = entry.Issue.Key + " at " + cmp.Or(entry.Priority.String(), "no priority")
		}
		return keys
	}
	for _, tc := range []struct {
		name    string
		waiting Priority
		setting RankSetting
		want    int
	}{
		{name: "a P0 first waiting issue ranked between two holders with no priority", waiting: P0, want: 2},
		{name: "a first waiting issue with no priority, so one band on both sides", waiting: NoPriority, want: 1},
		{name: "board rank alone skips the waiting issue's P0", waiting: P0, setting: BoardRankAlone, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A root that never ran, ranked in the middle of the board, waits for a slot, and
			// two roots at work in trees of their own hold one each, one ranked above it and
			// one below.
			waiter := root("ACME-1", "todo", phase.Admitted, "m", tc.waiting)
			above := root("ACME-2", "in_progress", phase.Implementing, "b", NoPriority)
			below := root("ACME-3", "in_progress", phase.Implementing, "y", NoPriority)
			issues := []Issue{waiter, above, below}
			slots := []Slot{{Issue: above.Key, Index: 0, AdmittedAt: admitted}, {Issue: below.Key, Index: 1, AdmittedAt: admitted}}
			facts := LineFacts{Rule: MainRule, Lifecycles: map[string]treelifecycle.Lifecycle{
				above.Key: {Tree: above.Key, Authority: treelifecycle.AuthorityWorkflow},
				below.Key: {Tree: below.Key, Authority: treelifecycle.AuthorityWorkflow},
			}}

			line, _ := Waiting(issues, slots, facts)
			ranks := map[string]string{waiter.Key: waiter.Rank, above.Key: above.Rank, below.Key: below.Rank}
			members := make([]SlotsLineMember, len(line))
			for i, entry := range line {
				members[i] = SlotsLineMember{Entry: entry, Priority: PriorityOf(entry.Issue, waiter), RootRank: ranks[entry.Issue.Tree]}
			}
			holders := []SlotHolder{
				{Issue: above, RootRank: above.Rank, State: HolderWorking},
				{Issue: below, RootRank: below.Rank, State: HolderWorking},
			}
			reading := SlotsReadingOf(4, holders, members, nil, tc.setting)
			if want := (BelowFirstWaiting{Count: tc.want, First: waiter.Key}); reading.BelowFirstWaiting != want {
				t.Errorf("belowFirstWaiting = %+v, want %+v (the line %v, the holders %s ranked %q and %s ranked %q)",
					reading.BelowFirstWaiting, want, said(line), above.Key, above.Rank, below.Key, below.Rank)
			}
		})
	}
}

// The slots reading counts its P0 holders with the count `admission.p0Holders` is: HoldersOf adds
// each slot's issue through SlotHolders.Add, which reads Issue.StartsNow, so a holder is P0 by the
// priority Dispatch resolves for it where Dispatch sent one, and by its own priority otherwise,
// and never by its tree root's. The two counts are read over the same holders in each row. Every
// holder is also a slot in use and is counted in one of the five states, a P0 holder too, so the
// slots in use can be more than the cap, and the line says how many of them are P0.
func TestTheSlotsReadingCountsP0HoldersAsAdmissionP0HoldersDoes(t *testing.T) {
	resolved := func(p Priority, from string) Resolved { return Resolved{Priority: p, From: from, Known: true} }
	holder := func(key string, own Priority, dispatch Resolved) SlotHolder {
		return SlotHolder{Issue: Issue{Key: key, Tree: key, Priority: own, Resolved: dispatch}, RootRank: key, State: HolderIdle}
	}
	for _, tc := range []struct {
		name    string
		cap     int
		holders []SlotHolder
		want    int
	}{
		{name: "no holder", cap: 2},
		{name: "holders with no P0 priority", cap: 2, holders: []SlotHolder{
			holder("ACME-1", NoPriority, Resolved{}), holder("ACME-2", P3, Resolved{}), holder("ACME-3", NoPriority, resolved(P1, "OTHER-5"))}},
		{name: "a P0 of its own priority, with an older Dispatch that resolves none", cap: 2, want: 1, holders: []SlotHolder{
			holder("ACME-1", P0, Resolved{}), holder("ACME-2", NoPriority, Resolved{})}},
		{name: "a P0 that Dispatch resolves from another issue", cap: 2, want: 1, holders: []SlotHolder{
			holder("ACME-1", NoPriority, resolved(P0, "OTHER-5")), holder("ACME-2", NoPriority, Resolved{})}},
		{name: "an own P0 that Dispatch resolves to P1 or to none is no P0", cap: 2, holders: []SlotHolder{
			holder("ACME-1", P0, resolved(P1, "OTHER-5")), holder("ACME-2", P0, Resolved{Known: true})}},
		{name: "more P0 holders than the cap", cap: 1, want: 3, holders: []SlotHolder{
			holder("ACME-1", NoPriority, Resolved{}), holder("ACME-2", P0, Resolved{}),
			holder("ACME-3", NoPriority, resolved(P0, "OTHER-5")), holder("ACME-4", P0, resolved(P0, ""))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := make([]Issue, len(tc.holders))
			slots := make([]Slot, len(tc.holders))
			for i, held := range tc.holders {
				issues[i], slots[i] = held.Issue, Slot{Issue: held.Issue.Key, Index: i}
			}
			reading := SlotsReadingOf(tc.cap, tc.holders, nil, nil, PriorityFirst)
			held := HoldersOf(issues, slots)
			if reading.P0 != tc.want || reading.P0 != held.P0 {
				t.Errorf("the reading says %d P0 holders, HoldersOf %d, want %d", reading.P0, held.P0, tc.want)
			}
			if reading.InUse != len(tc.holders) || reading.InUse != held.Total() || reading.Cap != tc.cap {
				t.Errorf("the reading says %d of %d in use, want %d of %d, the holders HoldersOf counts, %d (%+v)",
					reading.InUse, reading.Cap, len(tc.holders), tc.cap, held.Total(), held)
			}
			if states := reading.Working.Count + reading.Stopped.Count + reading.Person.Count + reading.Issue.Count + reading.Idle.Count; states != reading.InUse {
				t.Errorf("the five states count %d holders and the reading %d slots in use", states, reading.InUse)
			}
			if want := fmt.Sprintf("slots: %d of %d in use (%d P0): ", len(tc.holders), tc.cap, tc.want); !strings.HasPrefix(reading.Line, want) {
				t.Errorf("the reading's line is %q, want it to open %q", reading.Line, want)
			}
		})
	}
}
