package crossneeds

import (
	"reflect"
	"slices"
	"testing"
)

func executable(issue, block string) PlanTask {
	return PlanTask{
		Selected: selected(issue, block), Repository: "owner/app",
		Groups: [][]Report{{{ID: "build"}}},
	}
}

func TestQualifiedInboundNeedControlsDefaultMerge(t *testing.T) {
	t.Parallel()
	source := executable("ACME-2", "build")
	unrelated := executable("ACME-1", "build")
	consumer := executable("ACME-1", "use-build")
	consumer.Needs = []SelectedRef{source.Selected}
	for _, tc := range []struct {
		name     string
		rows     Composition
		explicit bool
		want     bool
	}{
		{name: "top-level source with no inbound need", rows: Composition{source, unrelated}, want: true},
		{name: "qualified inbound need suppresses default", rows: Composition{consumer, source, unrelated}},
		{name: "qualified inbound need does not suppress explicit merge", rows: Composition{consumer, source}, explicit: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := source
			row.ExplicitMerge = tc.explicit
			if got := MergesByItself(tc.rows, row); got != tc.want {
				t.Errorf("merges by itself = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestCompositionRefusesImplicitAttestationMergeCycle(t *testing.T) {
	t.Parallel()
	consumer := executable("ACME-2", "build")
	source := executable("ACME-1", "build")
	attester := executable("ACME-3", "check")
	consumerRef, sourceRef, attesterRef := consumer.Selected.Task, source.Selected.Task, attester.Selected.Task
	consumer.ExplicitMerge, source.ExplicitMerge = true, true
	consumer.Needs = []SelectedRef{source.Selected}
	attester.Needs = []SelectedRef{consumer.Selected, source.Selected}
	attester.Groups = [][]Report{{{ID: "test"}}}
	if got := Validate(Composition{consumer, source, attester}); got.Kind != Accepted {
		t.Fatalf("two qualified needs without the implicit report wait = %+v, want accepted", got)
	}
	attester.Groups[0][0].Attests = []TaskRef{sourceRef}
	root := Event{Kind: EventFinish, Task: sourceRef}
	want := Validation{Kind: Cycle, Root: root, Tail: []Event{
		{Kind: EventReport, Task: attesterRef, Report: "test"},
		{Kind: EventStart, Task: attesterRef},
		{Kind: EventOwnMerge, Task: consumerRef},
		{Kind: EventDone, Task: sourceRef},
		{Kind: EventOwnMerge, Task: sourceRef},
		root,
	}}
	for _, composition := range []Composition{{consumer, source, attester}, {attester, source, consumer}} {
		if got := Validate(composition); !reflect.DeepEqual(got, want) {
			t.Fatalf("implicit cycle = %+v, want %+v", got, want)
		}
	}
}

func TestCompositionWaitsForEachReportAndNeededDone(t *testing.T) {
	t.Parallel()
	parent := executable("ACME-1", "owner")
	part := executable("ACME-2", "build")
	input := executable("ACME-3", "build")
	pr, br, ir := parent.Selected.Task, part.Selected.Task, input.Selected.Task
	parent.Groups = nil
	parent.Parts = &[]TaskRef{br}
	part.ExplicitMerge = true
	part.Groups = [][]Report{{{ID: "build"}, {ID: "check-build"}}, {{ID: "test", Attests: []TaskRef{ir}}, {ID: "review"}}}
	part.Needs = []SelectedRef{input.Selected}
	input.ExplicitMerge = true
	rows := Composition{input, part, parent}
	got := WaitGraph(rows)
	e := func(kind EventKind, task TaskRef) Event { return Event{Kind: kind, Task: task} }
	report := func(name string) Event { return Event{Kind: EventReport, Task: br, Report: name} }
	for _, want := range []Wait{
		{From: e(EventStart, br), To: e(EventStart, pr)},
		{From: e(EventStart, br), To: e(EventLastPass, ir)},
		{From: report("build"), To: e(EventStart, br)},
		{From: report("check-build"), To: e(EventStart, br)},
		{From: report("test"), To: report("build")},
		{From: report("review"), To: report("build")},
		{From: report("test"), To: report("check-build")},
		{From: report("review"), To: report("check-build")},
		{From: e(EventLastPass, br), To: report("test")},
		{From: e(EventLastPass, br), To: report("review")},
		{From: e(EventLastPass, pr), To: e(EventStart, pr)},
		{From: e(EventLastPass, pr), To: e(EventDone, br)},
		{From: e(EventFinish, ir), To: report("test")},
		{From: e(EventFinish, br), To: e(EventDone, ir)},
		{From: e(EventOwnMerge, br), To: e(EventFinish, br)},
		{From: e(EventOwnMerge, br), To: e(EventDone, ir)},
		{From: e(EventDone, ir), To: e(EventOwnMerge, ir)},
	} {
		if !slices.Contains(got, want) {
			t.Errorf("wait graph is missing %+v", want)
		}
	}
	if slices.Contains(got, Wait{From: e(EventStart, br), To: e(EventOwnMerge, ir)}) {
		t.Error("the attesting dependent's start waits on a merge instead of the last pass")
	}
	// Both reports in the second group run together. Neither waits for the other's report.
	if slices.Contains(got, Wait{From: report("review"), To: report("test")}) ||
		slices.Contains(got, Wait{From: report("test"), To: report("review")}) {
		t.Error("one report waits for another report in its own group")
	}
}

func TestSelectionCannotRemoveAReferencedTask(t *testing.T) {
	t.Parallel()
	consumer := executable("ACME-1", "use-build")
	source := executable("ACME-2", "build")
	consumer.Needs = []SelectedRef{source.Selected}
	consumerRef, sourceRef := consumer.Selected.Task, source.Selected.Task
	stored := StoredComposition{Selected: Composition{consumer, source}, Starts: []TaskRef{sourceRef}}
	if got := Validate(stored.Selected); got.Kind != Accepted {
		t.Fatalf("initial selected plan = %+v, want accepted", got)
	}
	wrongVersion, otherDaemon := source, source
	wrongVersion.Selected.Selection.Version++
	otherDaemon.Availability = OtherDaemon
	want := Validation{Kind: InvalidComposition, Invalid: Invalid{Kind: InvalidNeed, Consumer: consumerRef, Need: source.Selected}}
	for name, candidate := range map[string]Composition{
		"removes source": {consumer}, "substitutes an unselected version": {consumer, wrongVersion},
		"moves source to another daemon": {consumer, otherDaemon},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Validate(candidate); !reflect.DeepEqual(got, want) {
				t.Fatalf("selection = %+v, want %+v", got, want)
			}
			if got := Activate(stored, candidate); !reflect.DeepEqual(got, stored) {
				t.Fatalf("refused selection changed selected work or starts: %+v", got)
			}
		})
	}
	newConsumer := consumer
	newConsumer.Needs = nil
	candidate := Composition{newConsumer}
	if got := Activate(stored, candidate); !reflect.DeepEqual(got.Selected, candidate) || !slices.Equal(got.Starts, stored.Starts) {
		t.Fatalf("removing the last inbound need did not select the valid candidate without starting work: %+v", got)
	}
}

func TestCompositionDerivesReportsForInheritedAndTransitiveInputs(t *testing.T) {
	t.Parallel()
	input := executable("ACME-1", "build")
	base := executable("ACME-2", "integrate")
	owner := executable("ACME-3", "owner")
	part := executable("ACME-4", "part")
	tester := executable("ACME-5", "verify")
	inputRef, partRef, testerRef := input.Selected.Task, part.Selected.Task, tester.Selected.Task
	base.Needs = []SelectedRef{input.Selected}
	owner.Needs = []SelectedRef{base.Selected}
	owner.Groups = nil
	owner.Parts = &[]TaskRef{partRef}
	tester.Needs = []SelectedRef{input.Selected}
	tester.Groups = [][]Report{{{ID: "test", Attests: []TaskRef{inputRef}}, {ID: "review"}}}
	graph := WaitGraph(Composition{part, owner, base, tester, input})
	finish := Event{Kind: EventFinish, Task: partRef}
	want := Wait{From: finish, To: Event{Kind: EventReport, Task: testerRef, Report: "test"}}
	notWant := Wait{From: finish, To: Event{Kind: EventReport, Task: testerRef, Report: "review"}}
	if !slices.Contains(graph, want) || slices.Contains(graph, notWant) {
		t.Fatalf("finish waits must include the attesting report for the inherited input, not its peer: %v", graph)
	}
}

func TestCompositionRejectsForeignRepositoryAttestation(t *testing.T) {
	t.Parallel()
	input := executable("ACME-1", "build")
	attester := executable("ACME-2", "test")
	inputRef, attesterRef := input.Selected.Task, attester.Selected.Task
	attester.Needs = []SelectedRef{input.Selected}
	attester.Groups = [][]Report{{{ID: "test", Attests: []TaskRef{inputRef}}}}
	if got := Validate(Composition{input, attester}); got.Kind != Accepted {
		t.Fatalf("same-repository report was refused: %+v", got)
	}
	attester.Repository = "owner/foreign"
	want := Validation{Kind: InvalidComposition, Invalid: Invalid{
		Kind: InvalidAttestedWork, Report: ReportRef{Task: attesterRef, Report: "test"}, Target: inputRef,
	}}
	if got := Validate(Composition{input, attester}); !reflect.DeepEqual(got, want) {
		t.Fatalf("foreign-repository report = %+v, want %+v", got, want)
	}
	// A need in another repository is allowed. Its revision is not this report's evidence.
	attester.Groups[0][0].Attests = nil
	if got := Validate(Composition{input, attester}); got.Kind != Accepted {
		t.Fatalf("foreign-repository need without an attestation was refused: %+v", got)
	}
}
