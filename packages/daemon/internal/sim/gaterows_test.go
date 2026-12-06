package sim

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The tests of this file hold the design gate of a tree to the daemon's own reading of it
// (record.TreeGate.Open, at each recorded release and today): every step the deployment gates
// needs a row its root's architect registered in the root's current generation, and that row must
// stand open. A root's re-admission clears the rows of the generation before (record.ran: "a
// re-admission clears the gate with the rest of the generation").

// gateRowFixture is a tree root ACME-1 that enters at 09:00, writes its design to 10:00 and plans
// from 10:00 to 11:00, and a member ACME-2 that enters ACME-1's tree at 09:30 and plans from 09:30
// to 10:30, under a deployment that gates steps. registered is the moment ACME-1's architect
// registers its spec open, "" where no architect registers any gate in the window.
func gateRowFixture(t *testing.T, steps []string, registered string) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "09:00",
		work(t, phase.Admitted, "09:00", "10:00"), work(t, phase.Planning, "10:00", "11:00"))
	root.Timeline.Entries = entered(t, "ACME-1", "09:00")
	if registered != "" {
		root.Gates = []window.GateEvent{{At: at(t, registered), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true}}
	}
	member := fixtureIssue(t, "ACME-2", "09:30", work(t, phase.Planning, "09:30", "10:30"))
	member.Timeline.Entries = entered(t, "ACME-1", "09:30")
	w := fixtureWindow(t, 2, root, member)
	w.GateSteps = steps
	return w
}

// A step the gate requires with no row holds the tree's first worker phases: the root's
// architect, the work of a root that has never run, starts at 09:00 on its slot, and then the
// root's planning and the member's wait to the window's end. A deployment that gates no step
// still requires the spec's row, which the architect's registration writes and opens in one act
// (record.TreeGate.Required), so it holds them alike; once the architect registers the spec open
// at 09:45, the member plans from then to 10:45 and the root from 10:00 to 11:00.
func TestARequiredGateStepWithNoRowHoldsTheFirstWorkerPhase(t *testing.T) {
	t.Parallel()
	held := map[string]IssueResult{
		"ACME-1": ran(t, "09:00", []string{"09:00-"}, ""),
		"ACME-2": ran(t, "", nil, ""),
	}
	for _, row := range []struct {
		name       string
		steps      []string
		registered string
		want       map[string]IssueResult
	}{
		{name: "the deployment gates the spec", steps: []string{"spec"}, want: held},
		{name: "the deployment gates no step", want: held},
		{
			name: "the architect registers the spec open", registered: "09:45",
			want: map[string]IssueResult{
				"ACME-1": ran(t, "09:00", []string{"09:00-11:00"}, "11:00"),
				"ACME-2": ran(t, "09:45", []string{"09:45-10:45"}, "10:45"),
			},
		},
	} {
		for _, admission := range []string{"legion-v20.42.5", "main"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, gateRowFixture(t, row.steps, row.registered), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, row.want)
			})
		}
	}
}

// readmittedFixture is a tree root that enters at 09:00, writes its design to 09:30 under a gate
// it registers open at 09:15, plans from 09:30 to 10:30 and is parked then; it is admitted again
// at 12:00, writes its design to 12:30 and plans from 12:30 to 13:30. registered is the moment
// its architect registers the gate open again in the second generation, "" for never.
func readmittedFixture(t *testing.T, registered string) window.Window {
	t.Helper()
	root := fixtureIssue(t, "ACME-1", "09:00",
		work(t, phase.Admitted, "09:00", "09:30"), work(t, phase.Planning, "09:30", "10:30"),
		work(t, phase.Admitted, "12:00", "12:30"), work(t, phase.Planning, "12:30", "13:30"))
	root.Status = append(root.Status, window.StatusAt{At: at(t, "10:30"), Status: "backlog"},
		window.StatusAt{At: at(t, "12:00"), Status: "todo"})
	root.Timeline.Entries = []window.Entry{
		{At: at(t, "09:00"), Tree: "ACME-1", Generation: 1},
		{At: at(t, "12:00"), Tree: "ACME-1", Generation: 2, Reopen: true},
	}
	root.Timeline.Leaves = []window.Leave{{At: at(t, "10:30"), Status: "backlog"}, {At: at(t, "13:30"), Status: "done"}}
	root.Gates = []window.GateEvent{{At: at(t, "09:15"), Kind: "registered", Artifact: "art-1", Step: "spec", Version: 1, Open: true}}
	if registered != "" {
		root.Gates = append(root.Gates,
			window.GateEvent{At: at(t, registered), Kind: "registered", Artifact: "art-2", Step: "spec", Version: 1, Open: true})
	}
	w := fixtureWindow(t, 2, root)
	w.GateSteps = []string{"spec"}
	return w
}

// A root's re-admission clears its gate: the gate it registered open at 09:15 lets its first
// planning start at 09:30, and holds nothing of the generation the re-admission at 12:00 opens.
// That generation's architect works from 12:00 to 12:30, the work of a root that has never run in
// it, and its planning waits for a registration of its own: to the window's end where none comes,
// and to 12:45 where one comes then, running to 13:45.
func TestAReadmissionClearsTheGateOfTheGenerationBefore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		registered string
		want       IssueResult
	}{
		{name: "no registration in the new generation", want: ran(t, "09:00", []string{"09:00-10:30", "12:00-"}, "")},
		{
			name: "a registration in the new generation", registered: "12:45",
			want: ran(t, "09:00", []string{"09:00-10:30", "12:00-13:45"}, "13:45"),
		},
	} {
		for _, admission := range []string{"legion-v20.42.5", "main"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				got := runFixture(t, readmittedFixture(t, row.registered), Options{
					Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1,
				})
				requireIssues(t, got, map[string]IssueResult{"ACME-1": row.want})
			})
		}
	}
}

// criteriaRows are the design gate facts of a root whose architect registers its Verification
// document as criteria beside its spec: criteria registered closed at criteria, the spec
// registered open at spec, and, where approved is not "", a daemon line that opens criteria
// then.
func criteriaRows(t *testing.T, criteria, spec, approved string) []window.GateEvent {
	t.Helper()
	gates := []window.GateEvent{
		{At: at(t, criteria), Kind: "registered", Artifact: "art-c", Step: "criteria", Version: 1},
		{At: at(t, spec), Kind: "registered", Artifact: "art-s", Step: "spec", Version: 1, Open: true},
	}
	if approved != "" {
		gates = append(gates, window.GateEvent{At: at(t, approved), Kind: "opened", Artifact: "art-c", Version: 1})
	}
	slices.SortStableFunc(gates, func(a, b window.GateEvent) int { return a.At.Compare(b.At) })
	return gates
}

// Under the daemon's own rule a criteria row the root's architect registered joins the steps a
// tree waits on where the deployment gates spec and not criteria (record.TreeSteps,
// record.JoinsByRegistration): criteria registered closed at 09:15 holds the tree past the spec's
// opening at 09:45, to the criteria's own opening at 10:15, so the member plans from 10:15 to
// 11:15 and the root from 10:15 to 11:15. No recorded release joined it (record.RequiredSteps at
// their tags): under each, the spec alone opens the tree at 09:45. A registration joins only from
// its own moment: criteria registered at 10:30, once both first worker phases have started, holds
// neither of them. A deployment that gates no step joins none, as it gates no spec.
func TestACriteriaRowJoinsTheGateUnderTheDaemonsOwnRule(t *testing.T) {
	t.Parallel()
	specOpens := map[string]IssueResult{
		"ACME-1": ran(t, "09:00", []string{"09:00-11:00"}, "11:00"),
		"ACME-2": ran(t, "09:45", []string{"09:45-10:45"}, "10:45"),
	}
	unheld := map[string]IssueResult{
		"ACME-1": ran(t, "09:00", []string{"09:00-11:00"}, "11:00"),
		"ACME-2": ran(t, "09:30", []string{"09:30-10:30"}, "10:30"),
	}
	for _, row := range []struct {
		name         string
		steps        []string
		gates        func(t *testing.T) []window.GateEvent
		main, frozen map[string]IssueResult
	}{
		{
			name:  "criteria registers closed before the spec opens",
			steps: []string{"spec"},
			gates: func(t *testing.T) []window.GateEvent { return criteriaRows(t, "09:15", "09:45", "10:15") },
			main: map[string]IssueResult{
				"ACME-1": ran(t, "09:00", []string{"09:00-11:15"}, "11:15"),
				"ACME-2": ran(t, "10:15", []string{"10:15-11:15"}, "11:15"),
			},
			frozen: specOpens,
		},
		{
			name:  "criteria registers after both first worker phases start",
			steps: []string{"spec"},
			gates: func(t *testing.T) []window.GateEvent { return criteriaRows(t, "10:30", "09:15", "") },
			main:  unheld, frozen: unheld,
		},
		{
			name:  "the deployment gates no step",
			gates: func(t *testing.T) []window.GateEvent { return criteriaRows(t, "09:15", "09:45", "") },
			main:  specOpens, frozen: specOpens,
		},
	} {
		for _, admission := range []string{"legion-v19.57.3", "legion-v20.42.5", "legion-v22.14.1", "main"} {
			t.Run(row.name+" under "+admission, func(t *testing.T) {
				t.Parallel()
				w := gateRowFixture(t, row.steps, "")
				w.Issues["ACME-1"].Gates = row.gates(t)
				want := row.frozen
				if admission == "main" {
					want = row.main
				}
				got := runFixture(t, w, Options{Admission: admission, Merge: "recorded", Priority: "rank", Seed: 1})
				requireIssues(t, got, want)
			})
		}
	}
}
