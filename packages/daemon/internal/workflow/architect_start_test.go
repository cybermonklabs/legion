package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const freshLead = "LEGION-208 is yours and its tree is open at generation 2, holding an admission slot while nothing in it runs. " +
	"Take it up in this turn, as your role says: claim it in Dispatch, have its root spec written and the work divided into tasks or necessary independent children, then"

const readmittedLead = "LEGION-208 is yours and its tree ran at an earlier generation and is open again at generation 2, " +
	"holding an admission slot. Re-admission cleared the old generation and its design gate with it. " +
	"Take it up in this turn, as your role says: claim it in Dispatch, then"

const (
	freshClosing         = " Nothing else starts this tree, and no message is coming."
	carriedClosing       = " The daemon starts that phase's own worker itself."
	carriedOwnClosing    = " That phase is your own, so the daemon starts no worker for it."
	carriedHeldClosing   = " No worker works that phase, so the daemon starts none for it."
	carriedMergedClosing = " Its pull request has merged, so the daemon starts no worker for that phase. The root moves into " +
		"verifying, where it waits for its checks and the rest of its tree before the daemon closes it."
	carriedStackedClosing = " Pull request #42 merged into `legion/LEGION-300`, so the daemon starts no worker for that phase. " +
		"This merge closes nothing and moves no phase, so the root stays in merging. " +
		"A person closes the root issue. `close_root` refuses it once its phase has started."
	gateStandingClosing  = " Its own first phase starts only once its design gate opens."
	readmittedClosing    = " Its own first phase starts only once its design gate opens again."
	gateOpenInstructions = "Take it up in this turn, as your role says: claim it in Dispatch and take the tree up from where it stands."
)

var closings = []string{freshClosing, carriedClosing, carriedOwnClosing, carriedHeldClosing, carriedMergedClosing,
	carriedStackedClosing, gateStandingClosing, readmittedClosing}

func openGateClosing(t *testing.T, task string) string {
	t.Helper()
	_, closing, found := strings.Cut(task, gateOpenInstructions)
	if !found || len(closing) < 2 || closing[0] != ' ' || closing[1] == ' ' ||
		strings.Contains(closing, "\n") || !strings.HasSuffix(closing, ".") {
		t.Fatalf("the task %q holds no closing after its instructions %q", task, gateOpenInstructions)
	}
	return closing
}

func shapeClosings(t *testing.T) []string {
	t.Helper()
	open := ArchitectStartTask(ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: approvedSpec()}})
	return append(slices.Clone(closings), openGateClosing(t, open))
}

func assertArchitectTask(t *testing.T, task, want string, gateOpen bool) {
	t.Helper()
	if !gateOpen {
		if task != want {
			t.Fatalf("the architect's start task =\n%q\nwant\n%q", task, want)
		}
		return
	}
	if !strings.HasPrefix(task, want) {
		t.Fatalf("the architect's start task =\n%q\nwant\n%q and then its closing", task, want)
	}
	openGateClosing(t, task)
}

var specGated = []record.DesignStep{record.DesignStepSpec}

func rootAt(p phase.Phase) record.Issue {
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 2, Phase: p}
	root.Running = record.RunningOf(record.PhaseCopy{Phase: p}, false, nil)
	return root
}

func admittedRoot() record.Issue { return rootAt(phase.Admitted) }

func firstGenerationRoot() record.Issue {
	root := admittedRoot()
	root.Generation = 1
	return root
}

func registeredSpec() map[record.DesignStep]record.DesignGate {
	return map[record.DesignStep]record.DesignGate{
		record.DesignStepSpec: {Issue: "LEGION-208", Step: record.DesignStepSpec, LatestVersion: 1}}
}

func approvedSpec() map[record.DesignStep]record.DesignGate {
	return map[record.DesignStep]record.DesignGate{
		record.DesignStepSpec: {Issue: "LEGION-208", Step: record.DesignStepSpec, LatestVersion: 1, ApprovedVersion: new(1)}}
}

const decidedOnTheTree = "While nobody in LEGION-208's tree could hear it, a person decided on the tree: " +
	"dispatch://LEGION-208/spec (design-approved by user:alice). Read each before you continue."

func childDecision() record.KeptDecisions {
	return record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: "dispatch://LEGION-209/ask/ask-1",
		At: time.Unix(0, 0).UTC(), Issue: "LEGION-209", Decision: record.DecisionAskAnswered, Actor: "user:alice"}}}
}

func TestTheArchitectTaskOfEachShape(t *testing.T) {
	t.Parallel()
	two := []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}
	for _, tc := range []struct {
		name     string
		start    ArchitectStart
		want     string
		gateOpen bool
	}{
		{
			name:  "a tree nobody has architected, under a deployment that gates the spec",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}},
			want:  freshLead + " request approval of its primary document and register that step of its design gate." + freshClosing,
		},
		{
			name:  "a tree nobody has architected, under a deployment that gates two steps",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: two}},
			want: freshLead + " request approval of each document this deployment gates and register each of their steps of its design gate: " +
				"its Verification document and its primary document." + freshClosing,
		},
		{
			name:  "a tree nobody has architected, under a deployment that gates no step",
			start: ArchitectStart{Root: admittedRoot()},
			want:  freshLead + " register that spec at its current version, which opens the design gate with no approval." + freshClosing,
		},
		{
			name:  "a tree nobody has architected at generation 1, a member of which runs",
			start: ArchitectStart{Root: firstGenerationRoot(), Gate: record.TreeGate{Steps: specGated}, MembersRun: true},
			want: "LEGION-208 is yours and its tree is open at generation 1, holding an admission slot. " +
				"Take it up in this turn, as your role says: claim it in Dispatch, have its root spec written and the work divided into tasks or necessary independent children, then" +
				" request approval of its primary document and register that step of its design gate." + gateStandingClosing,
		},
		{
			name: "a root a hand-over carried in",
			start: ArchitectStart{Root: rootAt(phase.Implementing),
				Carried: true, GateCarried: true, Gate: record.TreeGate{Steps: specGated}},
			want: "LEGION-208 is yours and stands in implementing, in the run a hand-over carried it into, with the design gate that hand-over brought. " +
				"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. " +
				"Decompose nothing and release no child." + carriedClosing,
		},
		{
			name: "a root a hand-over carried in that brought no design gate",
			start: ArchitectStart{Root: rootAt(phase.Implementing),
				Carried: true, Gate: record.TreeGate{Steps: specGated}},
			want: "LEGION-208 is yours and stands in implementing, in the run a hand-over carried it into, and that hand-over brought no design gate. " +
				"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. " +
				"Decompose nothing and release no child." + carriedClosing,
		},
		{
			name: "a root a hand-over carried in that has moved on to a phase of that run",
			start: ArchitectStart{Root: rootAt(phase.Testing),
				Carried: true, GateCarried: true, Gate: record.TreeGate{Steps: specGated}},
			want: "LEGION-208 is yours and stands in testing, in the run a hand-over carried it into, with the design gate that hand-over brought. " +
				"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. " +
				"Decompose nothing and release no child." + carriedClosing,
		},
		{
			name: "a root a hand-over carried into accepting, the architect's own phase",
			start: ArchitectStart{Root: rootAt(phase.Accepting),
				Carried: true, GateCarried: true, Gate: record.TreeGate{Steps: specGated}},
			want: "LEGION-208 is yours and stands in accepting, in the run a hand-over carried it into, with the design gate that hand-over brought. " +
				"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. " +
				"Decompose nothing and release no child." + carriedOwnClosing,
		},
		{
			name: "a root a hand-over carried in held",
			start: ArchitectStart{Root: rootAt(phase.Held),
				Carried: true, GateCarried: true, Gate: record.TreeGate{Steps: specGated}},
			want: "LEGION-208 is yours and stands in held, in the run a hand-over carried it into, with the design gate that hand-over brought. " +
				"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. " +
				"Decompose nothing and release no child." + carriedHeldClosing,
		},
		{
			name: "a root a hand-over carried into merging whose pull request has merged",
			start: ArchitectStart{Root: rootAt(phase.Merging),
				Carried: true, GateCarried: true, PhaseFinished: true, Gate: record.TreeGate{Steps: specGated}},
			want: "LEGION-208 is yours and stands in merging, in the run a hand-over carried it into, with the design gate that hand-over brought. " +
				"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. " +
				"Decompose nothing and release no child." + carriedMergedClosing,
		},
		{
			name: "a root a hand-over carried into merging whose pull request has not merged",
			start: ArchitectStart{Root: rootAt(phase.Merging),
				Carried: true, GateCarried: true, Gate: record.TreeGate{Steps: specGated}},
			want: "LEGION-208 is yours and stands in merging, in the run a hand-over carried it into, with the design gate that hand-over brought. " +
				"Take it up in this turn, as your role says: claim it in Dispatch and resume the tree from that phase. " +
				"Decompose nothing and release no child." + carriedClosing,
		},
		{
			name: "a root whose one gated step a person has approved, so its gate is open",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: map[record.DesignStep]record.DesignGate{
				record.DesignStepSpec: {Issue: "LEGION-208", Step: record.DesignStepSpec, LatestVersion: 2, ApprovedVersion: new(2)}}}},
			want: "LEGION-208 is yours and its design gate is open: " +
				"its primary document is registered at version 2 and a person has approved that version. " +
				gateOpenInstructions,
			gateOpen: true,
		},
		{
			name: "a root whose two gated steps stand at a changes request and at nothing",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: two, Rows: map[record.DesignStep]record.DesignGate{
				record.DesignStepCriteria: {Issue: "LEGION-208", Step: record.DesignStepCriteria, LatestVersion: 3,
					ToldChangesVersion: new(3), ToldChangesReason: "name the alternative"}}}},
			want: "LEGION-208 is yours and its design gate already stands part way: " +
				"its Verification document is registered at version 3 and a person has asked for changes to it; " +
				"its primary document is not registered. " +
				"Take it up in this turn, as your role says: claim it in Dispatch, carry that gate on from where it stands " +
				"and take the tree up from there." + gateStandingClosing,
		},
		{
			name: "a root whose registered step no person has answered",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: map[record.DesignStep]record.DesignGate{
				record.DesignStepSpec: {Issue: "LEGION-208", Step: record.DesignStepSpec, LatestVersion: 4, ApprovedVersion: new(2)}}}},
			want: "LEGION-208 is yours and its design gate already stands part way: " +
				"its primary document is registered at version 4 and no person has answered it. " +
				"Take it up in this turn, as your role says: claim it in Dispatch, carry that gate on from where it stands " +
				"and take the tree up from there." + gateStandingClosing,
		},
		{
			name: "a root holding a row under a deployment that gates no step, so its gate is open",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Rows: map[record.DesignStep]record.DesignGate{
				record.DesignStepSpec: {Issue: "LEGION-208", Step: record.DesignStepSpec, LatestVersion: 1, ApprovedVersion: new(1)}}}},
			want: "LEGION-208 is yours and its design gate is open: " +
				"its primary document is registered at version 1, which opened the gate with no approval. " +
				gateOpenInstructions,
			gateOpen: true,
		},
		{
			name:  "a tree that ran at an earlier generation, under a deployment that gates the spec",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, Served: 1},
			want:  readmittedLead + " request approval of its primary document and register that step of its design gate again. Decompose nothing anew." + readmittedClosing,
		},
		{
			name:  "a tree that ran at an earlier generation, under a deployment that gates two steps",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: two}, Served: 1},
			want: readmittedLead + " request approval of each document this deployment gates and register each of their steps of its design gate again: " +
				"its Verification document and its primary document. Decompose nothing anew." + readmittedClosing,
		},
		{
			name:  "a tree that ran at an earlier generation, under a deployment that gates no step",
			start: ArchitectStart{Root: admittedRoot(), Served: 1},
			want:  readmittedLead + " register that spec again at its current version, which opens the design gate with no approval. Decompose nothing anew." + readmittedClosing,
		},
		{
			name:  "a tree re-admitted while a member of it runs, whose architect claim served nothing",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, MembersRun: true},
			want:  readmittedLead + " request approval of its primary document and register that step of its design gate again. Decompose nothing anew." + readmittedClosing,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertArchitectTask(t, ArchitectStartTask(tc.start), tc.want, tc.gateOpen)
		})
	}
}

func TestTheArchitectTaskSaysEachStepTheTreeIsGatedOnByWhatOpenedIt(t *testing.T) {
	t.Parallel()
	basis := record.GateBasis{Issue: "LEGION-90", ArtifactID: "artifact-90", Version: 5, Approver: "user:alice", RegisteredAt: time.Unix(0, 0).UTC()}
	for _, tc := range []struct {
		name     string
		start    ArchitectStart
		want     string
		gateOpen bool
	}{
		{
			name: "a root whose one gated step stands open on an ancestor's approval, so its gate is open",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: map[record.DesignStep]record.DesignGate{
				record.DesignStepSpec: record.OpenOnBasis(record.DesignGate{Issue: "LEGION-208", Step: record.DesignStepSpec, ArtifactID: "artifact-208",
					LatestVersion: 2}, basis)}}},
			want: "LEGION-208 is yours and its design gate is open: " +
				"its primary document is registered at version 2, which no person has approved, and its spec step stands open on an " +
				"ancestor's approval, since a person's approval of the primary document of LEGION-90 (dispatch://LEGION-90/spec) stands for its version 5. " +
				gateOpenInstructions,
			gateOpen: true,
		},
		{
			name: "a root whose spec a person approved beside a Verification document it registered under a deployment that gates the spec alone",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: map[record.DesignStep]record.DesignGate{
				record.DesignStepSpec:     {Issue: "LEGION-208", Step: record.DesignStepSpec, LatestVersion: 1, ApprovedVersion: new(1)},
				record.DesignStepCriteria: {Issue: "LEGION-208", Step: record.DesignStepCriteria, LatestVersion: 1}}}},
			want: "LEGION-208 is yours and its design gate already stands part way: " +
				"its primary document is registered at version 1 and a person has approved that version; " +
				"its Verification document is registered at version 1 and no person has answered it. " +
				"Take it up in this turn, as your role says: claim it in Dispatch, carry that gate on from where it stands " +
				"and take the tree up from there." + gateStandingClosing,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertArchitectTask(t, ArchitectStartTask(tc.start), tc.want, tc.gateOpen)
		})
	}
}

var shapeLabels = []string{ArchitectFreshTreeLabel, ArchitectCarriedPhaseLabel, ArchitectGateRowsLabel, ArchitectGateOpenLabel,
	ArchitectReadmittedLabel}

func TestTheArchitectTaskLabelsOfEachShape(t *testing.T) {
	t.Parallel()
	for i, label := range shapeLabels {
		for j, other := range shapeLabels {
			if i != j && strings.Contains(label, other) {
				t.Fatalf("the label %q holds the label %q, so a test cannot tell the two shapes apart", label, other)
			}
		}
		if strings.Contains(label, ArchitectDecompositionLabel) || strings.Contains(ArchitectDecompositionLabel, label) {
			t.Fatalf("the label %q and the decomposition label %q hold one another", label, ArchitectDecompositionLabel)
		}
	}
	for _, tc := range []struct {
		name       string
		start      ArchitectStart
		label      string
		closing    string
		decomposes bool
	}{
		{
			name:       "a tree nobody has architected",
			start:      ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}},
			label:      ArchitectFreshTreeLabel,
			closing:    freshClosing,
			decomposes: true,
		},
		{
			name: "a root a hand-over carried in",
			start: ArchitectStart{Root: rootAt(phase.Accepting),
				Carried: true, Gate: record.TreeGate{Steps: specGated}},
			label:   ArchitectCarriedPhaseLabel,
			closing: carriedOwnClosing,
		},
		{
			name:    "a root that holds design gate rows",
			start:   ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: registeredSpec()}},
			label:   ArchitectGateRowsLabel,
			closing: gateStandingClosing,
		},
		{
			name:  "a root whose design gate is open",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: approvedSpec()}},
			label: ArchitectGateOpenLabel,
		},
		{
			name:    "a tree that ran at an earlier generation",
			start:   ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, Served: 1},
			label:   ArchitectReadmittedLabel,
			closing: readmittedClosing,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := ArchitectStartTask(tc.start)
			if !strings.Contains(task, tc.label) {
				t.Fatalf("the task %q does not carry its own label %q", task, tc.label)
			}
			for _, other := range shapeLabels {
				if other != tc.label && strings.Contains(task, other) {
					t.Fatalf("the task %q carries another shape's label %q", task, other)
				}
			}
			if asks := strings.Contains(task, ArchitectDecompositionLabel); asks != tc.decomposes {
				t.Fatalf("the task %q asks for a decomposition = %v, want %v", task, asks, tc.decomposes)
			}
			if tc.closing == "" {
				openGateClosing(t, task)
				for _, other := range closings {
					if strings.HasSuffix(task, other) {
						t.Fatalf("the task %q ends with another shape's closing sentence %q", task, other)
					}
				}
				return
			}
			if !strings.HasSuffix(task, tc.closing) {
				t.Fatalf("the task %q does not end with its shape's closing sentence %q", task, tc.closing)
			}
		})
	}
}

func TestTheArchitectTaskShapeRule(t *testing.T) {
	t.Parallel()
	registered := registeredSpec()
	carried := func(gate record.TreeGate, taken bool) ArchitectStart {
		root := rootAt(phase.Reviewing)
		root.TakenBack = taken
		return ArchitectStart{Root: root, Carried: true, Gate: gate}
	}
	takenBack := func() record.Issue {
		root := admittedRoot()
		root.TakenBack = true
		return root
	}
	for _, tc := range []struct {
		name  string
		start ArchitectStart
		label string
		also  []string
		never []string
	}{
		{
			name:  "a tree with no architect claim and no gate row",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}},
			label: ArchitectFreshTreeLabel,
		},
		{
			name:  "an architect claim that served the root's own generation and no entry, for a tree that never ran",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, Served: 2},
			label: ArchitectFreshTreeLabel,
		},
		{
			name:  "an architect claim the upgrade settled: served entry 1 and no run",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, ServedEntry: 1},
			label: ArchitectReadmittedLabel,
		},
		{
			name:  "an architect claim that served an earlier entry and a task of the root's own generation",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, Served: 2, ServedEntry: 1},
			label: ArchitectReadmittedLabel,
		},
		{
			name:  "a root re-admitted while a member of its tree runs, whose architect claim served nothing",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, MembersRun: true},
			label: ArchitectReadmittedLabel,
			never: []string{ArchitectFreshTreeLabel, ArchitectDecompositionLabel, "while nothing in it runs", freshClosing},
		},
		{
			name:  "a root at generation 1 while a member of its tree runs, whose architect claim served nothing",
			start: ArchitectStart{Root: firstGenerationRoot(), Gate: record.TreeGate{Steps: specGated}, MembersRun: true},
			label: ArchitectFreshTreeLabel,
			never: []string{"while nothing in it runs", freshClosing},
		},
		{
			name:  "an architect claim that served the generation before",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, Served: 1},
			label: ArchitectReadmittedLabel,
		},
		{
			name:  "a run that stood in a phase of its own, with no architect claim at all",
			start: ArchitectStart{Root: takenBack(), Gate: record.TreeGate{Steps: specGated}},
			label: ArchitectReadmittedLabel,
		},
		{
			name:  "a run that stood in a phase of its own, whose claim served this generation",
			start: ArchitectStart{Root: takenBack(), Gate: record.TreeGate{Steps: specGated}, Served: 2},
			label: ArchitectReadmittedLabel,
		},
		{
			name:  "a gate row beats a tree that ran at an earlier generation",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: registered}, Served: 1},
			label: ArchitectGateRowsLabel,
		},
		{
			name:  "an open gate beats a tree that ran at an earlier generation",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: approvedSpec()}, Served: 1},
			label: ArchitectGateOpenLabel,
		},
		{
			name:  "a carried root whose open gate the carry brought",
			start: carried(record.TreeGate{Steps: specGated, Rows: approvedSpec()}, false),
			label: ArchitectCarriedPhaseLabel,
		},
		{
			name:  "a carried root with no gate row",
			start: carried(record.TreeGate{Steps: specGated}, false),
			label: ArchitectCarriedPhaseLabel,
		},
		{
			name:  "a carried root whose gate rows the carry brought",
			start: carried(record.TreeGate{Steps: specGated, Rows: registered}, false),
			label: ArchitectCarriedPhaseLabel,
		},
		{
			name:  "a carried root whose run stood in a phase of its own",
			start: carried(record.TreeGate{Steps: specGated, Rows: registered}, true),
			label: ArchitectCarriedPhaseLabel,
		},
		{
			name:  "a carried root standing at admitted, with no gate row",
			start: ArchitectStart{Root: admittedRoot(), Carried: true, Gate: record.TreeGate{Steps: specGated}},
			label: ArchitectFreshTreeLabel,
		},
		{
			name:  "a carried root standing at admitted, holding the gate rows the carry brought",
			start: ArchitectStart{Root: admittedRoot(), Carried: true, Gate: record.TreeGate{Steps: specGated, Rows: registered}},
			label: ArchitectGateRowsLabel,
		},
		{
			name:  "a carried root standing at admitted, whose gate the carry brought open",
			start: ArchitectStart{Root: admittedRoot(), Carried: true, Gate: record.TreeGate{Steps: specGated, Rows: approvedSpec()}},
			label: ArchitectGateOpenLabel,
		},
		{
			name: "a requested change of a root a hand-over carried in",
			start: func() ArchitectStart {
				start := carried(record.TreeGate{Steps: specGated, Rows: approvedSpec()}, false)
				start.GateCarried, start.Requested = true, true
				return start
			}(),
			label: RequestInstructionLabel,
			also:  []string{ArchitectCarriedPhaseLabel},
			never: []string{ArchitectDecompositionLabel},
		},
		{
			name:  "a requested change of a root no hand-over carried in",
			start: ArchitectStart{Root: rootAt(phase.Reviewing), Requested: true, Gate: record.TreeGate{Steps: specGated, Rows: approvedSpec()}},
			label: RequestInstructionLabel,
			never: []string{ArchitectCarriedPhaseLabel, ArchitectDecompositionLabel},
		},
		{
			name:  "a requested change of a carried root standing at admitted",
			start: ArchitectStart{Root: admittedRoot(), Carried: true, Requested: true, Gate: record.TreeGate{Steps: specGated}},
			label: RequestInstructionLabel,
			never: []string{ArchitectCarriedPhaseLabel, ArchitectFreshTreeLabel, ArchitectDecompositionLabel},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := ArchitectStartTask(tc.start)
			for _, label := range append([]string{tc.label}, tc.also...) {
				if !strings.Contains(task, label) {
					t.Fatalf("the architect's start task is %q, want the shape labelled %q", task, label)
				}
			}
			for _, untrue := range tc.never {
				if strings.Contains(task, untrue) {
					t.Fatalf("the architect's start task is %q; it says %q, which is false of this root", task, untrue)
				}
			}
		})
	}
}

func TestTheArchitectTaskReadsTheRunItsArchitectServedAndNotItsLaunches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		launches, served uint64
		servedEntry      int64
		label            string
	}{
		{"a claim that launched five times and served generation 2", 5, 2, 0, ArchitectReadmittedLabel},
		{"a claim that launched twice and served nothing", 2, 0, 0, ArchitectFreshTreeLabel},
		{"a claim that launched twice and served generation 3, the run the root stands at, and no entry", 2, 3, 0, ArchitectFreshTreeLabel},
		{"a claim the upgrade settled, served entry 1 and no run", 2, 0, 1, ArchitectReadmittedLabel},
		{"a claim that served entry 1 and then generation 3, the run the root stands at", 2, 3, 1, ArchitectReadmittedLabel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			root := architectEntryRoot()
			root.Generation = 3
			seedIssue(t, pool, root)
			project, err := claim.ProjectToken(root.Project)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, given_entry, served_entry)
				values ($1, $2, $3, $4, 'architect', $5, 'session-architect', '', 'ready', 0, 0, 0, 0, $6, $7, $7)`,
				string(wakeToken(t, claim.RoleArchitect)), project, root.Tree, root.Key, int64(tc.launches), int64(tc.served),
				tc.servedEntry); err != nil {
				t.Fatalf("seed the architect's claim: %v", err)
			}
			var task string
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				start, err := ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, root)
				task = ArchitectStartTask(start)
				return err
			}); err != nil {
				t.Fatalf("read what the architect's first task is derived from: %v", err)
			}
			if !strings.Contains(task, tc.label) {
				t.Fatalf("the architect's start task is %q, want the shape labelled %q", task, tc.label)
			}
			if tc.label != ArchitectReadmittedLabel && strings.Contains(task, ArchitectReadmittedLabel) {
				t.Fatalf("the architect's start task is %q, want no task of the fourth rule's shape: its claim took no task of an earlier run", task)
			}
		})
	}
}

func TestTheArchitectStartReadsWhetherAMemberOfTheTreeRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		tree   string
		stands phase.Phase
		status string
		runs   bool
	}{
		{name: "a child in planning", stands: phase.Planning, status: "in_progress", runs: true},
		{name: "a child at admitted", stands: phase.Admitted, status: "todo"},
		{name: "a child in planning taken out of the workflow", stands: phase.Planning, status: "backlog"},
		{name: "a child whose phase is done", stands: phase.Done, status: "in_progress"},
		{name: "an issue in planning of another tree", tree: "LEGION-300", stands: phase.Planning, status: "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			root := architectEntryRoot()
			root.Generation = 2
			seedIssue(t, pool, root)
			member := architectEntryRoot()
			member.Key, member.Phase, member.Status, member.Generation = "LEGION-209", tc.stands, tc.status, 1
			if tc.tree != "" {
				member.Tree = tc.tree
			}
			parent := member.Tree
			member.Parent = &parent
			seedAt(t, pool, member, member.Phase)
			var start ArchitectStart
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				start, err = ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, root)
				return err
			}); err != nil {
				t.Fatalf("read what the architect's first task is derived from: %v", err)
			}
			if start.MembersRun != tc.runs {
				t.Fatalf("the reader says a member of %s runs = %t beside %s at %s (%s), want %t",
					root.Key, start.MembersRun, member.Key, member.Phase, member.Status, tc.runs)
			}
			want := ArchitectFreshTreeLabel
			if tc.runs {
				want = ArchitectReadmittedLabel
			}
			if task := ArchitectStartTask(start); !strings.Contains(task, want) {
				t.Fatalf("the architect's start task is %q, want the shape labelled %q", task, want)
			}
		})
	}
}

func TestTheArchitectTaskOfACarriedRootInMergingReadsWhetherItsPullRequestMerged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    record.PullRequestState
		stacked  bool
		finished bool
		closing  string
	}{
		{"a pull request that has merged", record.PullRequestMerged, false, true, carriedMergedClosing},
		{"a pull request that merged into another issue's branch", record.PullRequestMerged, true, true, carriedStackedClosing},
		{"a pull request still open", record.PullRequestOpen, false, false, carriedClosing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			root := architectEntryRoot()
			root.Phase, root.Generation, root.Status = phase.Merging, 2, "retro"
			seedAt(t, pool, root, root.Phase)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: root.Key, Generation: root.Generation})
			})
			pr := record.PullRequest{State: tc.state, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/" + root.Key, HeadSHA: "head", Failing: []string{}}
			if tc.stacked {
				pr.Base, pr.MergedIntoIssueBase = "legion/LEGION-300", true
			}
			seedPR(t, pool, pr)
			stored := storedIssue(t, pool, root.Key)
			var start ArchitectStart
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				start, err = ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, stored)
				return err
			}); err != nil {
				t.Fatalf("read what the architect's first task is derived from: %v", err)
			}
			if !start.Carried || start.PhaseFinished != tc.finished {
				t.Fatalf("the carried root's start = carried %t, phase finished %t; want carried, phase finished %t",
					start.Carried, start.PhaseFinished, tc.finished)
			}
			task := ArchitectStartTask(start)
			if !strings.HasSuffix(task, tc.closing) {
				t.Fatalf("the architect's start task = %q, want it to end %q", task, tc.closing)
			}
			if tc.stacked && strings.Contains(task, "verifying") {
				t.Fatalf("the architect's start task = %q; it says the root moves into verifying, which a merge into another issue's "+
					"branch never moves it to", task)
			}
		})
	}
}

func TestTheArchitectTaskOfACarriedRootNamesThePhaseItStandsInAndItsGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		stands      phase.Phase
		gateCarried bool
		says        string
	}{
		{
			name: "the phase that came with it", stands: phase.Implementing, gateCarried: true,
			says: "LEGION-208 is yours and stands in implementing, in the run a hand-over carried it into, " +
				"with the design gate that hand-over brought.",
		},
		{
			name: "a phase of that run it has moved on to", stands: phase.Testing, gateCarried: true,
			says: "LEGION-208 is yours and stands in testing, in the run a hand-over carried it into, " +
				"with the design gate that hand-over brought.",
		},
		{
			name: "a hand-over that brought no design gate", stands: phase.Testing,
			says: "LEGION-208 is yours and stands in testing, in the run a hand-over carried it into, " +
				"and that hand-over brought no design gate.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			root := architectEntryRoot()
			root.Phase, root.Generation = tc.stands, 2
			seedIssue(t, pool, root)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: root.Key,
					Generation: root.Generation, GateCarried: tc.gateCarried})
			})
			var start ArchitectStart
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				start, err = ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, root)
				return err
			}); err != nil {
				t.Fatalf("read what the architect's first task is derived from: %v", err)
			}
			if !start.Carried || start.GateCarried != tc.gateCarried {
				t.Fatalf("the carried root's start = carried %t, gate carried %t; want carried, gate carried %t",
					start.Carried, start.GateCarried, tc.gateCarried)
			}
			task := ArchitectStartTask(start)
			if !strings.HasPrefix(task, tc.says) {
				t.Fatalf("the architect's start task = %q, want it to begin %q", task, tc.says)
			}
			if strings.Contains(task, "the phase a hand-over carried it in at") {
				t.Fatalf("the architect's start task = %q; it names the phase it stands in as the phase the hand-over carried it "+
					"in at, which the record does not say", task)
			}
		})
	}
}

func TestTheArchitectTaskIsNoneForARootPastAdmitted(t *testing.T) {
	t.Parallel()
	registered := registeredSpec()
	for _, tc := range []struct {
		name  string
		stand phase.Phase
	}{
		{"a root past admitted under its own power", phase.Planning},
		{"a root waiting on a person", phase.AwaitingPerson},
		{"a root in accepting", phase.Accepting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := ArchitectStart{Root: rootAt(tc.stand),
				Gate: record.TreeGate{Steps: specGated, Rows: registered}, Served: 1}
			if got := ArchitectStartTask(start); got != "" {
				t.Fatalf("the architect's start task = %q, want none: this root is no root the derivation serves", got)
			}
			start.Decided = decidedOnTheTree
			got := ArchitectStartTask(start)
			if got != decidedOnTheTree {
				t.Fatalf("the architect's start task = %q, want the decided text alone %q", got, decidedOnTheTree)
			}
			for _, closing := range shapeClosings(t) {
				if strings.HasSuffix(got, closing) {
					t.Fatalf("the task %q carries the closing sentence %q of a shape, want none", got, closing)
				}
			}
		})
	}
}

func TestTheArchitectTaskNamesAKeptDecisionFirstInEveryShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start ArchitectStart
	}{
		{"a tree nobody has architected", ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}}},
		{"a root a hand-over carried in", ArchitectStart{Root: rootAt(phase.Planning), Carried: true, Gate: record.TreeGate{Steps: specGated}}},
		{"a root that holds design gate rows", ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: registeredSpec()}}},
		{"a root whose design gate is open", ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: approvedSpec()}}},
		{"a tree that ran at an earlier generation", ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, Served: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bare := ArchitectStartTask(tc.start)
			tc.start.Decided = decidedOnTheTree
			if got, want := ArchitectStartTask(tc.start), decidedOnTheTree+"\n\n"+bare; got != want {
				t.Fatalf("the architect's start task =\n%q\nwant\n%q", got, want)
			}
		})
	}
}

const restingOnTheRoot = "These roots rest on the approval of LEGION-208 and are still in the workflow: LEGION-300 (its spec step, in implementing). " +
	"The daemon refuses the sign-off and the close of LEGION-208, and holds its retro where its task has no acceptance step, while any of them is in the workflow (SIGNOFF_RESTING_ROOT_IN_WORKFLOW). " +
	"Each root's own architect, or a person, moves it."

func TestTheArchitectTaskNamesTheRootsRestingOnItInEveryShape(t *testing.T) {
	t.Parallel()
	for _, label := range append(slices.Clone(shapeLabels), ArchitectDecompositionLabel) {
		if strings.Contains(restingOnTheRoot, label) {
			t.Fatalf("the resting roots' text carries the label %q, so a task would carry a shape's label it is not of", label)
		}
	}
	for _, tc := range []struct {
		name  string
		start ArchitectStart
	}{
		{"a tree nobody has architected", ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}}},
		{"a root a hand-over carried in", ArchitectStart{Root: rootAt(phase.Planning), Carried: true, Gate: record.TreeGate{Steps: specGated}}},
		{"a root that holds design gate rows", ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: registeredSpec()}}},
		{"a root whose design gate is open", ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: approvedSpec()}}},
		{"a tree that ran at an earlier generation", ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, Served: 1}},
		{"a root past admitted under its own power", ArchitectStart{Root: rootAt(phase.Planning), Gate: record.TreeGate{Steps: specGated, Rows: registeredSpec()}, Served: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bare := ArchitectStartTask(tc.start)
			then := func(lead string) string {
				if bare == "" {
					return lead
				}
				return lead + "\n\n" + bare
			}
			tc.start.Resting = restingOnTheRoot
			task := ArchitectStartTask(tc.start)
			if want := then(restingOnTheRoot); task != want {
				t.Fatalf("the architect's start task =\n%q\nwant\n%q", task, want)
			}
			decided := tc.start
			decided.Decided = decidedOnTheTree
			if got, want := ArchitectStartTask(decided), then(decidedOnTheTree+"\n\n"+restingOnTheRoot); got != want {
				t.Fatalf("the architect's start task with a decision =\n%q\nwant\n%q", got, want)
			}
			if got, want := NarrowRootTask(tc.start, heldEntry, ""), then(restingOnTheRoot); got != want {
				t.Fatalf("the held task of an entry narrowed of every decision =\n%q\nwant\n%q", got, want)
			}
		})
	}
	held := ArchitectStart{Root: admittedRoot(), Resting: restingOnTheRoot}
	if got := NarrowRootTask(held, 0, ""); got != restingOnTheRoot {
		t.Fatalf("the held task of no entry narrowed of every decision = %q, want the resting roots alone %q", got, restingOnTheRoot)
	}
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", childDecision())
	if got, want := NarrowRootTask(held, 0, decided), decided+"\n\n"+restingOnTheRoot; got != want {
		t.Fatalf("the held task of no entry narrowed to one decision = %q, want %q", got, want)
	}
}

func TestNarrowingARootsArchitectTaskKeepsItsShape(t *testing.T) {
	t.Parallel()
	stays := childDecision()
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", stays)
	if decided == "" {
		t.Fatal("the kept decisions name nothing, so the narrowing has nothing to pin")
	}
	for _, tc := range []struct {
		name  string
		start ArchitectStart
		label string
	}{
		{
			name:  "a tree nobody has architected",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}},
			label: ArchitectFreshTreeLabel,
		},
		{
			name: "a root a hand-over carried in",
			start: ArchitectStart{Root: rootAt(phase.Testing),
				Carried: true, Gate: record.TreeGate{Steps: specGated}},
			label: ArchitectCarriedPhaseLabel,
		},
		{
			name:  "a root that holds design gate rows",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: registeredSpec()}},
			label: ArchitectGateRowsLabel,
		},
		{
			name:  "a root whose design gate is open",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated, Rows: approvedSpec()}},
			label: ArchitectGateOpenLabel,
		},
		{
			name:  "a tree that ran at an earlier generation",
			start: ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}, Served: 1},
			label: ArchitectReadmittedLabel,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			whole := tc.start
			whole.Decided = decided
			narrowed := NarrowRootTask(tc.start, heldEntry, decided)
			if want := ArchitectStartTask(whole); narrowed != want {
				t.Fatalf("the narrowed task =\n%q\nwant\n%q", narrowed, want)
			}
			if !strings.Contains(narrowed, tc.label) {
				t.Fatalf("the narrowed task lost the shape labelled %q", tc.label)
			}
			if got := NarrowRootTask(tc.start, 0, decided); got != decided {
				t.Fatalf("the narrowed task of a held task of no entry = %q, want the decisions' own text %q", got, decided)
			}
		})
	}
}

const heldEntry int64 = 3

func TestNarrowingARootsArchitectTaskThatMovedOnDropsTheInstruction(t *testing.T) {
	t.Parallel()
	stays := childDecision()
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", stays)
	moved := ArchitectStart{Root: rootAt(phase.Planning), Gate: record.TreeGate{Steps: specGated}}
	if got := NarrowRootTask(moved, heldEntry, decided); got != decided {
		t.Fatalf("the narrowed task of a root now in planning = %q, want the kept decisions' own text %q", got, decided)
	}
}

func TestNarrowingARootsKeptDecisionsToNothingWritesNoTask(t *testing.T) {
	t.Parallel()
	start := ArchitectStart{Root: admittedRoot(), Gate: record.TreeGate{Steps: specGated}}
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", record.KeptDecisions{})
	if got := NarrowRootTask(start, 0, decided); got != "" {
		t.Fatalf("the narrowed task = %q, want the empty task its caller retires", got)
	}
}
