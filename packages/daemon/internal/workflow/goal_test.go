package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestGoalOpenNeedsALabelledWorkingRootWhoseDesignOpened(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Status: "in_progress", Phase: phase.Implementing, HandedOver: true}
	for _, tc := range []struct {
		name   string
		change func(*record.Issue)
		opened bool
		want   bool
	}{
		{name: "working root", opened: true, want: true},
		{name: "reparented root", opened: true, change: func(i *record.Issue) { i.Tree = "LEGION-209" }},
		{name: "backlog", opened: true, change: func(i *record.Issue) { i.Status = "backlog" }},
		{name: "icebox", opened: true, change: func(i *record.Issue) { i.Status = "icebox" }},
		{name: "triage", opened: true, change: func(i *record.Issue) { i.Status = "triage" }},
		{name: "closed status", opened: true, change: func(i *record.Issue) { i.Status = "done" }},
		{name: "closed phase", opened: true, change: func(i *record.Issue) { i.Phase = phase.Done }},
		{name: "label removed", opened: true, change: func(i *record.Issue) { i.HandedOver = false }},
		{name: "design never opened"},
		{name: "a next change waiting in todo for admission keeps its goal", opened: true, want: true, change: func(i *record.Issue) {
			i.Status, i.Phase = "todo", phase.Admitted
		}},
		{name: "verifying without a slot", opened: true, want: true, change: func(i *record.Issue) {
			i.Status, i.Phase = "testing", phase.Verifying
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := root
			if tc.change != nil {
				tc.change(&issue)
			}
			if got := goalOpen(issue, tc.opened); got != tc.want {
				t.Fatalf("goal open = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestAGoalOpensOnlyOnceAdmissionStartedTheRootsWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  string
		at      phase.Phase
		slotted bool
		want    bool
	}{
		{name: "waiting in todo for its first slot", status: "todo", at: phase.Admitted},
		{name: "a person's in_progress before admission starts it", status: "in_progress", at: phase.Admitted},
		{name: "a slot carried into a new tree while it waits in todo", status: "todo", at: phase.Implementing, slotted: true},
		{name: "waiting in todo on its children before its work starts", status: "todo", at: phase.AwaitingChildren},
		{name: "first turn after admission", status: "in_progress", at: phase.Admitted, slotted: true, want: true},
		{name: "working", status: "in_progress", at: phase.Implementing, slotted: true, want: true},
		{name: "verifying without a slot", status: "testing", at: phase.Verifying, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Status: tc.status, Phase: tc.at, HandedOver: true}
			if got := goalStarts(issue, tc.slotted); got != tc.want {
				t.Fatalf("goal starts = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestTheGoalReadsTheRootsDesignOpening(t *testing.T) {
	t.Parallel()
	approved := 2
	registered := 1
	opened := record.DesignGate{Step: record.DesignStepSpec, LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true}
	draft := record.DesignGate{Step: record.DesignStepSpec, LatestVersion: 3, ApprovedVersion: &approved, EverOpened: true}
	waiting := record.DesignGate{Step: record.DesignStepSpec, LatestVersion: 1}
	criteria := record.DesignGate{Step: record.DesignStepCriteria, LatestVersion: 1}
	criteriaOpened := record.DesignGate{Step: record.DesignStepCriteria, LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true}
	specOnly := []record.DesignStep{record.DesignStepSpec}
	both := []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}
	for _, tc := range []struct {
		name        string
		steps       []record.DesignStep
		gates       map[record.DesignStep]record.DesignGate
		resumedSpec string
		want        bool
	}{
		{name: "approved spec", steps: specOnly, gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: opened}, want: true},
		{name: "a later draft", steps: specOnly, gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: draft}, want: true},
		{name: "first approval pending", steps: specOnly, gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: waiting}},
		{name: "no spec registered", steps: specOnly},
		{name: "backlog return before registration", steps: specOnly, resumedSpec: "approved-spec", want: true},
		{name: "backlog return registers the same spec", steps: specOnly, resumedSpec: "approved-spec",
			gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: {ArtifactID: "approved-spec", LatestVersion: 2}}, want: true},
		{name: "the new generation registers a different spec", steps: specOnly, resumedSpec: "approved-spec",
			gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: {ArtifactID: "new-spec", LatestVersion: 1}}},
		{name: "the design gate is off after the return", resumedSpec: "approved-spec"},
		{name: "verification still pending", steps: both,
			gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: opened, record.DesignStepCriteria: criteria}, want: true},
		{name: "a Verification document registered under a spec-only gate still waits", steps: specOnly,
			gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: opened, record.DesignStepCriteria: criteria}, want: true},
		{name: "verification approved, spec pending", steps: both,
			gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: waiting, record.DesignStepCriteria: criteriaOpened}},
		{name: "design gate off: a registration opens the row with no person's approval",
			gates: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: {Step: record.DesignStepSpec, LatestVersion: 1,
				ApprovedVersion: &registered, EverOpened: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{cfg: Config{Steps: tc.steps}}
			if got := e.goalSpecOpened(record.Issue{ResumedGoalSpec: tc.resumedSpec}, tc.gates); got != tc.want {
				t.Fatalf("spec opened = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestGoalCheckReasonNamesThePlanInForce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		link string
		want string
	}{
		{"dispatch://LEGION-208/artifact/plan-md@v7", "Run the goal check of LEGION-208 with skill://legion-goal-check: spec dispatch://LEGION-208/spec, plan dispatch://LEGION-208/artifact/plan-md@v7, goal-check document dispatch://LEGION-208/artifact/goal-check-md."},
		{"", "Run the goal check of LEGION-208 with skill://legion-goal-check: spec dispatch://LEGION-208/spec, plan the default task (no plan document), goal-check document dispatch://LEGION-208/artifact/goal-check-md."},
	} {
		if got := GoalCheckReason("LEGION-208", tc.link); got != tc.want {
			t.Errorf("goal check reason = %q, want %q", got, tc.want)
		}
	}
}

func TestGoalOpeningIdentityUsesDatabasePrecision(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 4}
	at := time.Unix(100, 123456789)
	const want = "LEGION-208:4:100123456"
	if a, b := openingID(issue, at), openingID(issue, at.Truncate(time.Microsecond)); a != want || b != want {
		t.Fatalf("opening identities = %q and %q, want both %q", a, b, want)
	}
}
